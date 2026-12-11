package github

import (
	"encoding/json"
	"errors"
	"fmt"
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
