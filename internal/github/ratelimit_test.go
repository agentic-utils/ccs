package github

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// limitEnv points the backoff file at a temp folder and stubs gh: refused
// says which resources GitHub refuses, and rateLimit is the rate_limit answer.
func limitEnv(t *testing.T, refused map[string]bool, rateLimit string) (calls *[]string) {
	t.Helper()
	oldSettings, oldGH := state.SettingsPath, RunGH
	state.SettingsPath = t.TempDir() + "/settings.json"
	calls = &[]string{}
	var mu sync.Mutex // prDetailsAll calls gh from parallel workers
	RunGH = func(args ...string) ([]byte, error) {
		mu.Lock()
		*calls = append(*calls, fmt.Sprint(args))
		mu.Unlock()
		if len(args) == 2 && args[1] == "rate_limit" {
			return []byte(rateLimit), nil
		}
		if fmt.Sprint(args) == fmt.Sprint(graphqlProbe) { // GraphQL's own headers, as rate_limit's graphql line has them
			var r struct {
				Resources map[string]allowance `json:"resources"`
			}
			json.Unmarshal([]byte(rateLimit), &r)
			a, ok := r.Resources["graphql"]
			if !ok {
				return nil, errors.New("exit status 1")
			}
			return fmt.Appendf(nil, "HTTP/2.0 200 OK\r\nX-Ratelimit-Limit: %d\r\nX-Ratelimit-Remaining: %d\r\nX-Ratelimit-Reset: %d\r\n\r\n{}", a.Limit, a.Remaining, a.Reset), nil
		}
		if refused[ghResource(args)] {
			return nil, errors.New("exit status 1: gh: API rate limit exceeded for user ID 1. (HTTP 403)")
		}
		return []byte(`{}`), nil
	}
	resetChecked()
	t.Cleanup(func() { state.SettingsPath, RunGH = oldSettings, oldGH; resetChecked() })
	return calls
}

// resetChecked forgets when this process last asked rate_limit.
func resetChecked() {
	checkedMu.Lock()
	checked = map[string]time.Time{}
	checkedMu.Unlock()
}

// GraphQL's allowance is read from a GraphQL answer's own headers, which
// GitHub enforces, not /rate_limit, which has said 0 used while GraphQL
// refused with 5000 used: a spent allowance waits for its reset instead of
// being called a secondary limit and retried every minute.
func TestGraphQLBackoffReadsGraphQLsOwnHeaders(t *testing.T) {
	now := time.Now()
	reset := now.Add(2 * time.Minute).Truncate(time.Second)
	calls := limitEnv(t, nil, `{"resources":{"graphql":{"limit":5000,"remaining":5000,"reset":1}}}`)
	old := RunGH
	t.Cleanup(func() { RunGH = old })
	RunGH = func(args ...string) ([]byte, error) {
		*calls = append(*calls, fmt.Sprint(args))
		if fmt.Sprint(args) == fmt.Sprint(graphqlProbe) {
			return fmt.Appendf(nil, "HTTP/2.0 200 OK\r\nX-Ratelimit-Limit: 5000\r\nX-Ratelimit-Remaining: 0\r\nX-Ratelimit-Used: 5000\r\nX-Ratelimit-Reset: %d\r\n\r\n{\"errors\":[{\"type\":\"RATE_LIMIT\"}]}", reset.Unix()), errors.New("exit status 1")
		}
		return old(args...)
	}
	until, why := limitReset("graphql", now)
	if !until.Equal(reset) {
		t.Errorf("spent per GraphQL's headers: until %v (%s), want the reset %v", until, why, reset)
	}
	for _, c := range *calls {
		if c == "[api rate_limit]" {
			t.Errorf("rate_limit asked though the headers answered: %v", *calls)
		}
	}
}

func TestLimitResetCountsNearlySpentAsSpent(t *testing.T) {
	now := time.Now()
	reset := now.Add(30 * time.Minute).Truncate(time.Second)
	for _, c := range []struct {
		remaining int
		long      bool
	}{{0, true}, {12, true}, {50, true}, {51, false}, {4600, false}} {
		limitEnv(t, nil, fmt.Sprintf(`{"resources":{"graphql":{"limit":5000,"remaining":%d,"reset":%d}}}`, c.remaining, reset.Unix()))
		until, why := limitReset("graphql", now)
		if got := until.Equal(reset); got != c.long {
			t.Errorf("%d left: until %v (%s), want the reset %v", c.remaining, until, why, c.long)
		}
		if !c.long && !until.Equal(now.Add(limitFallback)) {
			t.Errorf("%d left: backs off limitFallback, got %v", c.remaining, until)
		}
	}
}

func TestLongBackoffIsCheckedAgain(t *testing.T) {
	// A backoff recorded until the hourly reset while GitHub (now) says
	// there's allowance left: the first call after limitRecheck asks
	// rate_limit, drops the backoff for every process, and goes ahead.
	reset := time.Now().Add(50 * time.Minute)
	calls := limitEnv(t, nil, fmt.Sprintf(`{"resources":{"graphql":{"limit":5000,"remaining":4600,"reset":%d}}}`, reset.Unix()))
	WriteJSON(ghLimitPath(), map[string]time.Time{"graphql": reset})
	if _, err := ghCall("api", "graphql", "-f", "query=x"); err != nil {
		t.Fatalf("allowance left: the call is made: %v", err)
	}
	if fmt.Sprint(*calls) != fmt.Sprint([][]string{graphqlProbe, {"api", "graphql", "-f", "query=x"}}) {
		t.Errorf("rate_limit, then the call: %v", *calls)
	}
	if _, ok := loadGHLimits()["graphql"]; ok {
		t.Errorf("the backoff is dropped from the shared file: %v", loadGHLimits())
	}
}

func TestSpentBackoffIsCheckedAtMostEveryRecheck(t *testing.T) {
	reset := time.Now().Add(50 * time.Minute).Truncate(time.Second)
	calls := limitEnv(t, nil, fmt.Sprintf(`{"resources":{"graphql":{"limit":5000,"remaining":0,"reset":%d}}}`, reset.Unix()))
	WriteJSON(ghLimitPath(), map[string]time.Time{"graphql": reset})
	now := time.Now()
	for range 5 {
		if _, ok := limitedUntil("graphql", now); !ok {
			t.Fatal("still spent: still limited")
		}
	}
	if len(*calls) != 1 {
		t.Errorf("one rate_limit a limitRecheck: %v", *calls)
	}
	if _, ok := limitedUntil("graphql", now.Add(limitRecheck)); !ok || len(*calls) != 2 {
		t.Errorf("asked again limitRecheck later: %v", *calls)
	}
	// A short backoff (a secondary limit's) is never checked: it ends soon.
	resetChecked()
	*calls = nil
	WriteJSON(ghLimitPath(), map[string]time.Time{"graphql": now.Add(limitFallback)})
	if _, ok := limitedUntil("graphql", now); !ok || len(*calls) != 0 {
		t.Errorf("a short backoff holds without asking: %v", *calls)
	}
}

func TestClearRateLimitKeepsALaterBackoff(t *testing.T) {
	limitEnv(t, nil, `{}`)
	now := time.Now().Truncate(time.Second)
	WriteJSON(ghLimitPath(), map[string]time.Time{"graphql": now.Add(time.Hour)})
	clearRateLimit("graphql", now.Add(30*time.Minute))
	if until := loadGHLimits()["graphql"]; !until.Equal(now.Add(time.Hour)) {
		t.Errorf("another process's later backoff stands: %v", until)
	}
}

func TestGraphQLRefusal(t *testing.T) {
	for _, c := range []struct {
		raw     string
		refused bool
	}{
		{`{"errors":[{"type":"RATE_LIMITED","message":"API rate limit already exceeded for user ID 1."}]}`, true},
		{`{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`, true},
		{`{"message":"API rate limit exceeded for user ID 1."}`, true},
		// A PR whose title says it, in an answer that failed only because
		// another PR is gone: not a refusal.
		{`{"data":{"p0":{"pullRequest":{"title":"fix: retry when the API rate limit exceeded"}},"p1":null},"errors":[{"type":"NOT_FOUND","message":"Could not resolve to a Repository with the name 'o/gone'."}]}`, false},
		{`not json`, false},
	} {
		if got := graphqlRefusal([]byte(c.raw)) != ""; got != c.refused {
			t.Errorf("graphqlRefusal(%s) = %v, want %v", c.raw, got, c.refused)
		}
	}
}

func TestGHResource(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"search", "prs", "--author", "me"}, "search"},
		{[]string{"api", "search/issues?q=x"}, "search"},
		{[]string{"api", "graphql", "-f", "query=x"}, "graphql"},
		{[]string{"api", "repos/o/r/pulls/1"}, "core"},
		{[]string{"api", "user", "--jq", ".login"}, "core"},
	} {
		if got := ghResource(c.args); got != c.want {
			t.Errorf("ghResource(%v) = %s, want %s", c.args, got, c.want)
		}
	}
}

func TestGHCallBacksOffUntilTheReset(t *testing.T) {
	reset := time.Now().Add(20 * time.Minute).Truncate(time.Second)
	calls := limitEnv(t, map[string]bool{"core": true}, fmt.Sprintf(`{"resources":{"core":{"remaining":0,"reset":%d},"search":{"remaining":30,"reset":%d}}}`, reset.Unix(), reset.Unix()))

	_, err := ghCall("api", "repos/o/r/pulls/1")
	var rl *RateLimitedError
	if !errors.As(err, &rl) || rl.Resource != "core" || !rl.Until.Equal(reset) || rl.Err == nil {
		t.Fatalf("a refusal backs off until GitHub's reset: %v", err)
	}
	if len(*calls) != 2 {
		t.Fatalf("the call, then rate_limit: %v", *calls)
	}
	// Every later core call, from any ccs process, fails without running gh.
	for range 5 {
		if _, err := ghCall("api", "repos/o/r/pulls/2"); !IsRateLimited(err) {
			t.Fatalf("still limited: %v", err)
		}
	}
	if len(*calls) != 2 {
		t.Errorf("no gh while backing off: %v", *calls)
	}
	if until, ok := loadGHLimits()["core"]; !ok || !until.Equal(reset) {
		t.Errorf("the backoff is shared through the file: %v", loadGHLimits())
	}
	// Another resource isn't held back.
	if _, err := ghCall("search", "prs"); err != nil {
		t.Errorf("search has its own allowance: %v", err)
	}
	// Past the reset, it asks again.
	WriteJSON(ghLimitPath(), map[string]time.Time{"core": time.Now().Add(-time.Second)})
	if _, ok := limitedUntil("core", time.Now()); ok {
		t.Error("a backoff in the past doesn't hold")
	}
}

func TestGHCallSecondaryLimitBacksOffAMinute(t *testing.T) {
	// A secondary limit leaves the primary allowance: no reset to wait for.
	limitEnv(t, map[string]bool{"core": true}, `{"resources":{"core":{"remaining":4000,"reset":1}}}`)
	before := time.Now()
	_, err := ghCall("api", "repos/o/r/pulls/1")
	var rl *RateLimitedError
	if !errors.As(err, &rl) || rl.Until.Before(before.Add(limitFallback)) || rl.Until.After(time.Now().Add(limitFallback)) {
		t.Errorf("backs off limitFallback: %v", err)
	}
	// An unreadable rate_limit answer does the same.
	limitEnv(t, map[string]bool{"core": true}, `not json`)
	if _, err := ghCall("api", "repos/o/r/pulls/1"); !errors.As(err, &rl) || rl.Until.After(time.Now().Add(limitFallback)) {
		t.Errorf("no reset known: %v", err)
	}
}

func TestGHCallOtherErrorsDontBackOff(t *testing.T) {
	calls := limitEnv(t, nil, `{}`)
	RunGH = func(args ...string) ([]byte, error) {
		*calls = append(*calls, fmt.Sprint(args))
		return nil, errors.New("exit status 1: gh: Not Found (HTTP 404)")
	}
	for range 2 {
		if _, err := ghCall("api", "repos/o/r/pulls/1"); err == nil || IsRateLimited(err) {
			t.Errorf("a 404 is only a 404: %v", err)
		}
	}
	if len(*calls) != 2 || len(loadGHLimits()) != 0 {
		t.Errorf("asked each time, nothing recorded: %v %v", *calls, loadGHLimits())
	}
}

func TestLimitedUntilIsCapped(t *testing.T) {
	limitEnv(t, nil, `{}`)
	now := time.Now()
	WriteJSON(ghLimitPath(), map[string]time.Time{"core": now.Add(24 * time.Hour)})
	if until, ok := limitedUntil("core", now); ok {
		t.Errorf("a reset beyond limitMax is ignored, never waited for: %v", until)
	}
}

func TestPRDetailsAllStopsAtTheLimit(t *testing.T) {
	reset := time.Now().Add(10 * time.Minute)
	calls := limitEnv(t, map[string]bool{"core": true}, fmt.Sprintf(`{"resources":{"core":{"remaining":0,"reset":%d}}}`, reset.Unix()))
	var open []WatchedPR
	for i := range 20 {
		open = append(open, WatchedPR{URL: fmt.Sprintf("https://github.com/o/r/pull/%d", i), Repo: "o/r", Number: i})
	}
	for _, d := range prDetailsAll(open) {
		if d != nil {
			t.Fatal("no PR could be read")
		}
	}
	// At most the PRs already in flight when the first refusal landed ask gh.
	asked := 0
	for _, c := range *calls {
		if c != "[api rate_limit]" {
			asked++
		}
	}
	if asked > prWatchParallel {
		t.Errorf("%d calls after the limit was hit, want at most %d", asked, prWatchParallel)
	}
}

// sharedEnv is claimEnv with a stale watcher state and a counted fetch.
func sharedEnv(t *testing.T, now time.Time) (asked *int) {
	t.Helper()
	claimEnv(t)
	oldRunning := PRWatchRunning
	PRWatchRunning = func() bool { return false }
	t.Cleanup(func() { PRWatchRunning = oldRunning })
	asked = new(int)
	FetchOpenPRs = func(string, string) (map[string]*WatchedPR, error) {
		*asked++
		return map[string]*WatchedPR{claimA: {URL: claimA, Repo: "o/r", Number: 1, State: "open", Checks: "success", Review: "approved"}}, nil
	}
	writeWatchState(t, now.Add(-time.Hour), &WatchedPR{URL: claimB, Repo: "o/r", Number: 2, State: "open", Checks: "success", Review: "approved"})
	return asked
}

func TestPRsSharesOneFetchAcrossCallers(t *testing.T) {
	now := time.Now()
	asked := sharedEnv(t, now)
	// Ten sessions' status lines in the same minute: one fetch.
	for i := range 10 {
		rep, err := PRsList("me", "o", false, now.Add(time.Duration(i)*time.Second))
		if err != nil || len(rep.PRs) != 1 || rep.PRs[0].PR != claimA {
			t.Fatalf("call %d: %v %+v", i, err, rep.PRs)
		}
	}
	if *asked != 1 {
		t.Errorf("one fetch for every caller, asked %d", *asked)
	}
	// prsFresh later, the next caller asks again.
	if _, err := PRsList("me", "o", false, now.Add(prsFresh+time.Second)); err != nil || *asked != 2 {
		t.Errorf("a stale fetch is redone: asked %d, %v", *asked, err)
	}
	// Another author's answer isn't this one's.
	if f, ok := loadPRsFetch("someone", "o"); ok {
		t.Errorf("fetch is per author: %+v", f)
	}
}

func TestPRsFailedFetchIsntRetriedEachCall(t *testing.T) {
	now := time.Now()
	asked := sharedEnv(t, now)
	FetchOpenPRs = func(string, string) (map[string]*WatchedPR, error) {
		*asked++
		return nil, &RateLimitedError{Resource: "core", Until: now.Add(time.Hour)}
	}
	for i := range 5 {
		rep, err := PRsList("me", "o", false, now.Add(time.Duration(i)*time.Second))
		if err != nil || len(rep.PRs) != 1 || rep.PRs[0].PR != claimB || !rep.Stale {
			t.Fatalf("falls back to the watcher's stale state: %v %+v", err, rep)
		}
	}
	if *asked != 1 {
		t.Errorf("one try each prsFresh, failed or not: asked %d", *asked)
	}
	// With no watcher state at all, the failure is reported.
	os.Remove(PRWatchStatePath())
	os.Remove(prsFetchPath())
	if _, err := PRsList("me", "o", false, now); err == nil {
		t.Error("nothing to show: an error")
	}
}

func TestPRsWithWatcherRunningNeverFetch(t *testing.T) {
	now := time.Now()
	asked := sharedEnv(t, now)
	PRWatchRunning = func() bool { return true }
	rep, err := PRsList("me", "o", false, now)
	if err != nil || *asked != 0 || !rep.Stale || len(rep.PRs) != 1 || rep.PRs[0].PR != claimB {
		t.Errorf("a running watcher's state stands, stale or not: asked %d, %v %+v", *asked, err, rep)
	}
}

func TestPRsPrefersTheNewerOfWatcherAndFetch(t *testing.T) {
	now := time.Now()
	asked := sharedEnv(t, now)
	// A week-old shared answer, then a watcher that ran until 15 minutes ago.
	WriteJSON(prsFetchPath(), prsFetch{Author: "me", Owner: "o", Tried: now.Add(-time.Minute), Updated: now.Add(-7 * 24 * time.Hour),
		PRs: map[string]*WatchedPR{claimA: {URL: claimA, Repo: "o/r", Number: 1, State: "open"}}})
	writeWatchState(t, now.Add(-15*time.Minute), &WatchedPR{URL: claimB, Repo: "o/r", Number: 2, State: "open", Checks: "success", Review: "approved"})
	rep, err := PRsList("me", "o", false, now)
	if err != nil || *asked != 0 || len(rep.PRs) != 1 || rep.PRs[0].PR != claimB {
		t.Errorf("the watcher's newer state wins: asked %d, %v %+v", *asked, err, rep.PRs)
	}
}

func TestPRsDistrustsALongStaleRunningWatcher(t *testing.T) {
	now := time.Now()
	asked := sharedEnv(t, now)
	PRWatchRunning = func() bool { return true }
	writeWatchState(t, now.Add(-watchTrust-time.Minute), &WatchedPR{URL: claimB, Repo: "o/r", Number: 2, State: "open"})
	if _, err := PRsList("me", "o", false, now); err != nil || *asked != 1 {
		t.Errorf("a watcher with no pass in watchTrust doesn't stop the fetch: asked %d, %v", *asked, err)
	}
}

func TestPRsFetchInFlightElsewhere(t *testing.T) {
	now := time.Now()
	asked := sharedEnv(t, now)
	f, err := os.OpenFile(prsFetchLock(), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	rep, err := PRsList("me", "o", false, now)
	if err != nil || *asked != 0 || rep.PRs[0].PR != claimB {
		t.Errorf("another process is asking: use what there is: asked %d, %v %+v", *asked, err, rep)
	}
}

func TestPRWatchRunning(t *testing.T) {
	limitEnv(t, nil, `{}`)
	if PRWatchRunning() {
		t.Error("no lock file: not running")
	}
	lock, err := LockPRWatch()
	if err != nil {
		t.Fatal(err)
	}
	if !PRWatchRunning() {
		t.Error("lock held: running")
	}
	lock.Close()
	os.WriteFile(prWatchLockPath(), []byte("999999999\n"), 0o600)
	if PRWatchRunning() {
		t.Error("the pid it names has exited: not running")
	}
}

// secondaryEnv stubs gh as limitEnv does, with GitHub refusing every core
// call for its secondary limit while answer is "refuse"; rate_limit shows
// core allowance left.
func secondaryEnv(t *testing.T, answer *string) (calls *[]string) {
	t.Helper()
	calls = limitEnv(t, nil, `{"resources":{"core":{"limit":5000,"remaining":4000,"reset":1}}}`)
	RunGH = func(args ...string) ([]byte, error) {
		*calls = append(*calls, fmt.Sprint(args))
		if len(args) == 2 && args[1] == "rate_limit" {
			return []byte(`{"resources":{"core":{"limit":5000,"remaining":4000,"reset":1}}}`), nil
		}
		if *answer == "refuse" {
			return nil, errors.New("exit status 1: gh: You have exceeded a secondary rate limit. Please wait a few minutes before you try again. (HTTP 403)")
		}
		return []byte(`{}`), nil
	}
	return calls
}

// endBackoff moves resource's backoff into the past, as if it had run out,
// keeping its run of refusals.
func endBackoff(resource string) {
	past := time.Now().Add(-time.Second)
	withGHLimits(func(l *ghLimits) bool {
		l.until[resource] = past
		if s, ok := l.strikes[resource]; ok {
			s.Until = past
			l.strikes[resource] = s
		}
		return true
	})
}

// wantWait checks a refusal backed off want from when it was made.
func wantWait(t *testing.T, err error, before time.Time, want time.Duration, what string) {
	t.Helper()
	var rl *RateLimitedError
	if !errors.As(err, &rl) {
		t.Fatalf("%s: not a rate-limit refusal: %v", what, err)
	}
	if rl.Until.Before(before.Add(want)) || rl.Until.After(time.Now().Add(want)) {
		t.Errorf("%s: backs off until %v, want %s from %v", what, rl.Until, want, before)
	}
}

func TestSecondaryBackoffDoublesToTheCap(t *testing.T) {
	answer := "refuse"
	calls := secondaryEnv(t, &answer)
	for i, want := range []time.Duration{1, 2, 4, 8, 16, 30, 30} {
		want *= time.Minute
		before := time.Now()
		_, err := ghCall("api", "repos/o/r/pulls/1")
		wantWait(t, err, before, want, fmt.Sprintf("refusal %d", i+1))
		if s := loadGHState().strikes["core"]; s.N != i+1 {
			t.Errorf("refusal %d: the shared count is %d", i+1, s.N)
		}
		// While it stands, nothing runs gh.
		n := len(*calls)
		if _, err := ghCall("api", "repos/o/r/pulls/2"); !IsRateLimited(err) || len(*calls) != n {
			t.Errorf("refusal %d: the backoff holds without gh: %v %v", i+1, err, *calls)
		}
		endBackoff("core")
	}
	for _, c := range *calls {
		if c == "[api rate_limit]" {
			t.Errorf("GitHub named its secondary limit: rate_limit isn't asked: %v", *calls)
		}
	}
}

func TestSecondaryBackoffWithAllowanceLeftDoublesToo(t *testing.T) {
	// A refusal that doesn't name the secondary limit, with core allowance
	// left, is one as well.
	limitEnv(t, map[string]bool{"core": true}, `{"resources":{"core":{"limit":5000,"remaining":4000,"reset":1}}}`)
	for _, want := range []time.Duration{time.Minute, 2 * time.Minute} {
		before := time.Now()
		_, err := ghCall("api", "repos/o/r/pulls/1")
		wantWait(t, err, before, want, "allowance left")
		endBackoff("core")
	}
}

func TestSecondaryBackoffResetsAfterASuccess(t *testing.T) {
	answer := "refuse"
	secondaryEnv(t, &answer)
	for range 3 {
		ghCall("api", "repos/o/r/pulls/1")
		endBackoff("core")
	}
	answer = "ok"
	if _, err := ghCall("api", "repos/o/r/pulls/1"); err != nil {
		t.Fatalf("answered: %v", err)
	}
	if s, ok := loadGHState().strikes["core"]; ok {
		t.Errorf("a success ends the run: %+v", s)
	}
	answer = "refuse"
	before := time.Now()
	_, err := ghCall("api", "repos/o/r/pulls/1")
	wantWait(t, err, before, limitFallback, "first refusal after a success")
}

func TestSecondaryBackoffForgetsAnOldRun(t *testing.T) {
	answer := "refuse"
	secondaryEnv(t, &answer)
	old := time.Now().Add(-strikeForget - time.Minute)
	WriteJSON(ghLimitPath(), ghLimits{strikes: map[string]limitStrike{"core": {N: 5, At: old, Until: old.Add(16 * time.Minute)}}})
	before := time.Now()
	_, err := ghCall("api", "repos/o/r/pulls/1")
	wantWait(t, err, before, limitFallback, "a run over strikeForget old")
}

// gh api -i output of a secondary-limit refusal, with a Retry-After.
func secondaryRefusal(retry string) []byte {
	return []byte("HTTP/2.0 403 Forbidden\r\nContent-Type: application/json\r\nRetry-After: " + retry + "\r\n\r\n{\"message\":\"You have exceeded a secondary rate limit. Please wait a few minutes before you try again.\"}")
}

func TestRetryAfterWins(t *testing.T) {
	for _, c := range []struct {
		retry string
		prior int // refusals in a row before this one
		want  time.Duration
	}{
		{"300", 0, 5 * time.Minute},
		{"300", 4, 5 * time.Minute},          // shorter than the doubled 16m: still Retry-After
		{"7200", 0, secondaryMax},            // capped
		{"0", 2, 4 * time.Minute},            // none asked for: doubled
		{"not a number", 1, 2 * time.Minute}, // unreadable: doubled
	} {
		calls := limitEnv(t, nil, `{}`)
		RunGH = func(args ...string) ([]byte, error) {
			*calls = append(*calls, fmt.Sprint(args))
			// gh's error doesn't say why; the body does.
			return secondaryRefusal(c.retry), errors.New("exit status 1")
		}
		if c.prior > 0 {
			at := time.Now().Add(-time.Minute)
			WriteJSON(ghLimitPath(), ghLimits{strikes: map[string]limitStrike{"core": {N: c.prior, At: at, Until: at}}})
		}
		before := time.Now()
		_, err := ghGet("repos/o/r/pulls/1")
		wantWait(t, err, before, c.want, "Retry-After "+c.retry)
		if s := loadGHState().strikes["core"]; s.N != c.prior+1 {
			t.Errorf("Retry-After %s: still counted, %d", c.retry, s.N)
		}
	}
}

func TestRetryAfterHeaderAsADate(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	out := secondaryRefusal(now.Add(3 * time.Minute).UTC().Format(http.TimeFormat))
	if got := retryAfterHeader(out, now); got != 3*time.Minute {
		t.Errorf("an HTTP date: %v", got)
	}
	if got := retryAfterHeader([]byte(`{"message":"Retry-After: 300"}`), now); got != 0 {
		t.Errorf("no headers, nothing read from the body: %v", got)
	}
}

func TestSecondaryCountIsSharedThroughTheFile(t *testing.T) {
	answer := "refuse"
	secondaryEnv(t, &answer)
	// Another process was refused three times in a row; its backoff has
	// run out. This one's first refusal is the fourth.
	at := time.Now().Add(-time.Minute)
	WriteJSON(ghLimitPath(), ghLimits{strikes: map[string]limitStrike{"core": {N: 3, At: at, Until: at}}})
	before := time.Now()
	_, err := ghCall("api", "repos/o/r/pulls/1")
	wantWait(t, err, before, 8*time.Minute, "the fourth refusal across processes")

	// Two processes refused at once (both asked before either wrote) count
	// once: the second keeps the first's backoff.
	endBackoff("core")
	now := time.Now()
	first, fresh1 := noteSecondary("core", now, 0)
	second, fresh2 := noteSecondary("core", now, 0)
	if !fresh1 || fresh2 || second.N != first.N || !second.Until.Equal(first.Until) {
		t.Errorf("one refusal, counted once: %+v %v, %+v %v", first, fresh1, second, fresh2)
	}

	// Many processes at once, under the lock: every fresh refusal counts.
	endBackoff("core")
	start := loadGHState().strikes["core"].N
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			noteSecondary("core", time.Now(), 0)
		}()
	}
	wg.Wait()
	if n := loadGHState().strikes["core"].N; n != start+1 {
		t.Errorf("refusals while the first's backoff stands count once: %d, want %d", n, start+1)
	}
}

func TestSecondaryBackoffIsNeverRechecked(t *testing.T) {
	// rate_limit shows allowance left all through a secondary limit: a
	// long secondary backoff isn't dropped on its word.
	answer := "refuse"
	calls := secondaryEnv(t, &answer)
	now := time.Now()
	until := now.Add(8 * time.Minute)
	WriteJSON(ghLimitPath(), ghLimits{
		until:   map[string]time.Time{"core": until},
		strikes: map[string]limitStrike{"core": {N: 4, At: now, Until: until}},
	})
	if got, ok := limitedUntil("core", now); !ok || !got.Equal(until) || len(*calls) != 0 {
		t.Errorf("held, rate_limit not asked: %v %v %v", got, ok, *calls)
	}
}

func TestHourlyBackoffIsUnchangedByARun(t *testing.T) {
	// A spent allowance waits for its reset whatever run of secondary
	// refusals stands, and adds nothing to it.
	reset := time.Now().Add(20 * time.Minute).Truncate(time.Second)
	limitEnv(t, map[string]bool{"core": true}, fmt.Sprintf(`{"resources":{"core":{"limit":5000,"remaining":0,"reset":%d}}}`, reset.Unix()))
	at := time.Now().Add(-time.Minute)
	WriteJSON(ghLimitPath(), ghLimits{strikes: map[string]limitStrike{"core": {N: 2, At: at, Until: at}}})
	_, err := ghCall("api", "repos/o/r/pulls/1")
	var rl *RateLimitedError
	if !errors.As(err, &rl) || !rl.Until.Equal(reset) {
		t.Fatalf("until GitHub's reset: %v", err)
	}
	if s := loadGHState().strikes["core"]; s.N != 2 {
		t.Errorf("the run isn't counted on: %+v", s)
	}
}

func TestRefusalOf(t *testing.T) {
	exit := errors.New("exit status 1")
	for _, c := range []struct {
		out     string
		err     error
		refused bool
	}{
		{"", errors.New("exit status 1: gh: You have exceeded a secondary rate limit. (HTTP 403)"), true},
		{"", errors.New("exit status 1: gh: You have triggered an abuse detection mechanism. (HTTP 403)"), true},
		{"", errors.New("exit status 1: gh: Too Many Requests (HTTP 429)"), true},
		{string(secondaryRefusal("60")), exit, true},
		{"HTTP/2.0 429 Too Many Requests\r\n\r\n{}", exit, true},
		// A 403 for something else, and a body that only quotes the words.
		{"HTTP/2.0 403 Forbidden\r\n\r\n{\"message\":\"Resource not accessible by integration\"}", exit, false},
		{"HTTP/2.0 404 Not Found\r\n\r\n{\"title\":\"secondary rate limit\"}", exit, false},
		{"", errors.New("exit status 1: gh: Not Found (HTTP 404)"), false},
		{string(secondaryRefusal("60")), nil, false},
	} {
		if _, got := refusalOf([]byte(c.out), c.err); got != c.refused {
			t.Errorf("refusalOf(%q, %v) = %v, want %v", c.out, c.err, got, c.refused)
		}
	}
}

func TestGHLimitsReadsTheOldFile(t *testing.T) {
	limitEnv(t, nil, `{}`)
	until := time.Now().Add(time.Hour).Truncate(time.Second)
	WriteJSON(ghLimitPath(), map[string]time.Time{"graphql": until})
	noteSecondary("core", time.Now(), 0)
	l := loadGHState()
	if !l.until["graphql"].Equal(until) || l.strikes["core"].N != 1 || l.until["core"].IsZero() {
		t.Errorf("an older ccs's backoff kept beside the run: %+v", l)
	}
}
