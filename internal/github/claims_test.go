package github

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
)

const (
	claimA = "https://github.com/o/r/pull/1"
	claimB = "https://github.com/o/r/pull/2"
	claimC = "https://github.com/o/r/pull/3"
)

// claimEnv points the claims and watcher state at a temp folder and stubs
// the process tree: the test's parent pid runs under session "alpha".
func claimEnv(t *testing.T) (live map[int]PRClaim) {
	t.Helper()
	oldSettings, oldLive, oldParent, oldFetch, oldEnd := state.SettingsPath, LiveByPID, ParentPID, FetchOpenPRs, EndState
	state.SettingsPath = t.TempDir() + "/settings.json"
	live = map[int]PRClaim{
		os.Getppid(): {Session: "s-alpha", Name: "alpha", PID: os.Getppid(), ProcStart: "Tue Nov  3 07:00:00 2026"},
	}
	LiveByPID = func() map[int]PRClaim { return live }
	ParentPID = func(int) int { return 0 }
	FetchOpenPRs = func(string, string) (map[string]*WatchedPR, error) {
		return nil, errors.New("no network in tests")
	}
	EndState = func(string) (string, error) { return "", errors.New("no network in tests") }
	ResetClaimedPRs() // PRsOf's claims were another test's file
	t.Cleanup(func() {
		state.SettingsPath, LiveByPID, ParentPID, FetchOpenPRs, EndState = oldSettings, oldLive, oldParent, oldFetch, oldEnd
		ResetClaimedPRs()
	})
	return live
}

// asSession makes the claiming process run under the session at pid.
func asSession(pid int) {
	ParentPID = func(p int) int {
		if p == os.Getppid() {
			return pid
		}
		return 0
	}
}

func TestClaimRecordsTheCallingSession(t *testing.T) {
	claimEnv(t)
	msg, err := Claim(claimA, false, time.Now())
	if err != nil || msg != "alpha owns "+claimA {
		t.Fatalf("claim: %q %v", msg, err)
	}
	c := LoadClaims().Claims[claimA]
	if len(c) != 1 || c[0].Session != "s-alpha" || c[0].Name != "alpha" || c[0].PID != os.Getppid() || c[0].ProcStart == "" {
		t.Errorf("recorded %+v", c)
	}
	Claim(claimA, false, time.Now()) // again: still one claim
	if n := len(LoadClaims().Claims[claimA]); n != 1 {
		t.Errorf("a session claiming twice has one claim, got %d", n)
	}
	if msg, _ := Claim(claimA, true, time.Now()); msg != "alpha released "+claimA || len(LoadClaims().Claims) != 0 {
		t.Errorf("release: %q, left %v", msg, LoadClaims().Claims)
	}
}

func TestClaimRefusals(t *testing.T) {
	live := claimEnv(t)
	if _, err := Claim("https://gitlab.com/o/r/pull/1", false, time.Now()); err == nil {
		t.Error("a non-GitHub address is refused")
	}
	delete(live, os.Getppid())
	if _, err := Claim(claimA, false, time.Now()); err == nil || !strings.Contains(err.Error(), "not run from a Claude Code, Codex or agy session") {
		t.Errorf("outside a session: %v", err)
	}
	if _, err := os.Stat(ClaimsPath()); err == nil {
		t.Error("nothing is written when refused")
	}
}

func TestClaimFindsAnAncestorSession(t *testing.T) {
	live := claimEnv(t)
	delete(live, os.Getppid()) // the shell between ccs and claude
	live[4242] = PRClaim{Session: "s-beta", Name: "beta", PID: 4242, ProcStart: "x"}
	asSession(4242)
	if msg, err := Claim(claimA, false, time.Now()); err != nil || !strings.HasPrefix(msg, "beta owns") {
		t.Errorf("the nearest live claude ancestor owns it: %q %v", msg, err)
	}
}

// asNamed makes c a running session that claim_pr can claim for by name.
func asNamed(t *testing.T, live map[int]PRClaim, c PRClaim) {
	t.Helper()
	live[c.PID] = c
	old := LiveNamed
	LiveNamed = func(name string) []PRClaim {
		if name == c.Name {
			return []PRClaim{c}
		}
		return nil
	}
	t.Cleanup(func() { LiveNamed = old })
}

// noticesTo records the claim notices sent, by the session told.
func noticesTo(t *testing.T) map[string][]string {
	t.Helper()
	got := map[string][]string{}
	old := SendClaimNotice
	SendClaimNotice = func(c PRClaim, text string) error {
		got[c.Name] = append(got[c.Name], text)
		return nil
	}
	t.Cleanup(func() { SendClaimNotice = old })
	return got
}

func TestALiveOwnersClaimIsRefusedUnlessTaken(t *testing.T) {
	live := claimEnv(t)
	told := noticesTo(t)
	now := time.Now()
	Claim(claimA, false, now)
	asNamed(t, live, PRClaim{Session: "s-beta", Name: "beta", PID: 4242, ProcStart: "x"})
	_, err := ClaimAs(claimA, "beta", false, false, now)
	if err == nil || !strings.Contains(err.Error(), "owned by the running session alpha") || !strings.Contains(err.Error(), "--take") {
		t.Fatalf("refused, naming the owner: %v", err)
	}
	if c := LoadClaims().Claims[claimA]; len(c) != 1 || c[0].Name != "alpha" {
		t.Errorf("the owner's claim stays alone: %+v", c)
	}
	if len(told) != 0 {
		t.Errorf("a refusal tells nobody: %v", told)
	}

	msg, err := ClaimAs(claimA, "beta", false, true, now)
	if err != nil || msg != "beta owns "+claimA+" (taken from alpha, who was told)" {
		t.Fatalf("take: %q %v", msg, err)
	}
	if c := LoadClaims().Claims[claimA]; len(c) != 1 || c[0].Name != "beta" {
		t.Errorf("the claim moved: %+v", c)
	}
	if n := told["alpha"]; len(n) != 1 || !strings.Contains(n[0], "beta took over "+claimA) || !strings.Contains(n[0], "with ccs claim --take") {
		t.Errorf("the old owner is told who took it: %v", told)
	}
	b, _ := os.ReadFile(PREventsPath())
	if !strings.Contains(string(b), `"taken_from":"alpha"`) {
		t.Errorf("the claimed event says whom from:\n%s", b)
	}
}

func TestADeadOwnersClaimIsReplacedQuietly(t *testing.T) {
	live := claimEnv(t)
	told := noticesTo(t)
	Claim(claimA, false, time.Now())
	delete(live, os.Getppid()) // alpha stopped
	live[4242] = PRClaim{Session: "s-beta", Name: "beta", PID: 4242, ProcStart: "x"}
	asSession(4242)
	if msg, err := Claim(claimA, false, time.Now()); err != nil || msg != "beta owns "+claimA {
		t.Fatalf("claim: %q %v", msg, err)
	}
	if c := LoadClaims().Claims[claimA]; len(c) != 1 || c[0].Name != "beta" {
		t.Errorf("the dead claim went: %+v", c)
	}
	if len(told) != 0 {
		t.Errorf("nobody running to tell: %v", told)
	}
}

func TestAnAncestorTakesWithoutAsking(t *testing.T) {
	live := claimEnv(t)
	told := noticesTo(t)
	now := time.Now()
	Claim(claimA, false, now) // alpha, a worker
	// beta launched mid, which launched alpha
	if err := sessions.SetParents([]sessions.ParentRec{
		{Child: "alpha", Parent: "mid", ParentID: "s-mid"},
		{Child: "mid", Parent: "beta", ParentID: "s-beta"},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(sessions.ParentsPath()) })
	asNamed(t, live, PRClaim{Session: "s-beta", Name: "beta", PID: 4242, ProcStart: "x"})
	msg, err := ClaimAs(claimA, "beta", false, false, now)
	if err != nil || !strings.Contains(msg, "taken from alpha") {
		t.Fatalf("an ancestor takes it: %q %v", msg, err)
	}
	if n := told["alpha"]; len(n) != 1 || !strings.Contains(n[0], "as its orchestrator") {
		t.Errorf("told: %v", told)
	}
	// alpha, under beta, can't take it back without --take
	if _, err := Claim(claimA, false, now); err == nil || !strings.Contains(err.Error(), "owned by the running session beta") {
		t.Errorf("a child doesn't take from its parent: %v", err)
	}
}

func TestConcurrentClaimsAllLand(t *testing.T) {
	claimEnv(t)
	if _, err := Claim(claimA, false, time.Now()); err != nil {
		t.Fatal(err)
	}

	// Many claims at once through the lock: none lost.
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := WithClaims(func(c *ClaimsFile) bool {
				u := "https://github.com/o/r/pull/" + string(rune('a'+i))
				c.Claims[u] = append(c.Claims[u], PRClaim{Session: "s"})
				return true
			}); err != nil {
				t.Errorf("claim %d: %v", i, err)
			}
		}()
	}
	wg.Wait()
	if n := len(LoadClaims().Claims); n != 21 {
		t.Errorf("concurrent claims: %d PRs, want 21", n)
	}
}

// writeWatchState saves a watcher state for o's PRs by the author me.
func writeWatchState(t *testing.T, updated time.Time, prs ...*WatchedPR) {
	t.Helper()
	st := PRWatchState{Author: "me", Owner: "o", Started: updated, Updated: updated, PRs: map[string]*WatchedPR{}}
	for _, p := range prs {
		st.PRs[p.URL] = p
	}
	if err := SavePRWatchState(st); err != nil {
		t.Fatal(err)
	}
}

func TestPRsListsOwnersAndFlags(t *testing.T) {
	live := claimEnv(t)
	now := time.Now()
	writeWatchState(t, now.Add(-time.Minute),
		&WatchedPR{URL: claimA, Repo: "o/r", Number: 1, Title: "ready one", State: "open", Checks: "success", Review: "approved"},
		&WatchedPR{URL: claimB, Repo: "o/r", Number: 2, Title: "failing", State: "open", Checks: "failing", Failing: []string{"setup"}, Review: "approved"},
		&WatchedPR{URL: claimC, Repo: "o/r", Number: 3, Title: "nobody's", State: "open", Checks: "pending", Review: "required"},
		&WatchedPR{URL: "https://github.com/o/r/pull/9", Repo: "o/r", Number: 9, State: "merged"},
	)
	Claim(claimA, false, now)
	Claim(claimB, false, now)
	Claim("https://github.com/o/r/pull/9", false, now) // merged: dropped on read
	oldLog := state.ActivityLogPath
	state.ActivityLogPath = t.TempDir() + "/activity.log"
	t.Cleanup(func() { state.ActivityLogPath = oldLog })
	// A file from before one owner per PR: beta's claim beside alpha's older one.
	live[4242] = PRClaim{Session: "s-beta", Name: "beta", PID: 4242, ProcStart: "x"}
	WithClaims(func(c *ClaimsFile) bool {
		beta := live[4242]
		beta.ClaimedAt = now.Add(time.Second)
		c.Claims[claimB] = append(c.Claims[claimB], beta)
		return true
	})

	rep, err := PRsList("me", "o", false, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.PRs) != 3 {
		t.Fatalf("open PRs only: %+v", rep.PRs)
	}
	got := map[string]PRRow{}
	for _, r := range rep.PRs {
		got[r.PR] = r
	}
	if r := got[claimB]; r.Group != "needs_you" || r.Status != "checks failing: setup" || strings.Join(r.Owners, ",") != "alpha" {
		t.Errorf("a failed check nobody calls optional needs you, the oldest live claim its owner: %+v", r)
	}
	if r := got[claimA]; r.Group != "ready" || r.Unowned || r.Owners[0] != "alpha" {
		t.Errorf("owned and ready: %+v", r)
	}
	if r := got[claimC]; !r.Unowned || r.Group != "waiting" {
		t.Errorf("unowned: %+v", r)
	}
	if rep.PRs[0].PR != claimB {
		t.Errorf("needing you first: %v", rep.PRs[0].PR)
	}
	if _, ok := LoadClaims().Claims["https://github.com/o/r/pull/9"]; ok {
		t.Error("a merged PR's claim is dropped")
	}
	if s := rep.StatusLine(); s != "PRs 1 ready · 1 need you · 1 unowned" {
		t.Errorf("statusline %q", s)
	}
	if txt := rep.Text(); !strings.Contains(txt, "UNOWNED") || !strings.Contains(txt, "[alpha]") {
		t.Errorf("text flags them:\n%s", txt)
	}
	if c := LoadClaims().Claims[claimB]; len(c) != 1 || c[0].Name != "alpha" {
		t.Errorf("the extra live claim is dropped on disk: %+v", c)
	}
	logged, _ := os.ReadFile(state.ActivityLogPath)
	if n := strings.Count(string(logged), claimB+" had 2 running owners; kept the oldest, alpha, and dropped beta"); n != 1 {
		t.Errorf("logged %d times, want once:\n%s", n, logged)
	}
	PRsList("me", "o", true, now)
	logged, _ = os.ReadFile(state.ActivityLogPath)
	if n := strings.Count(string(logged), claimB+" had 2 running owners"); n != 1 {
		t.Errorf("a second read logs nothing more: %d", n)
	}
}

func TestClaimOfARecycledPIDIsDropped(t *testing.T) {
	live := claimEnv(t)
	Claim(claimA, false, time.Now())
	live[os.Getppid()] = PRClaim{Session: "s-alpha", Name: "alpha", PID: os.Getppid(), ProcStart: "another start"}
	writeWatchState(t, time.Now(), &WatchedPR{URL: claimA, Repo: "o/r", Number: 1, State: "open"})
	rep, _ := PRsList("me", "o", true, time.Now())
	if len(rep.PRs) != 1 || !rep.PRs[0].Unowned {
		t.Errorf("same pid, different process: not the owner: %+v", rep.PRs)
	}
}

func TestClaimFollowsARename(t *testing.T) {
	live := claimEnv(t)
	Claim(claimA, false, time.Now())
	live[os.Getppid()] = PRClaim{Session: "s-alpha", Name: "alpha-renamed", PID: os.Getppid(), ProcStart: "Tue Nov  3 07:00:00 2026"}
	writeWatchState(t, time.Now(), &WatchedPR{URL: claimA, Repo: "o/r", Number: 1, State: "open"})
	rep, _ := PRsList("me", "o", true, time.Now())
	if len(rep.PRs) != 1 || !slices.Equal(rep.PRs[0].Owners, []string{"alpha-renamed"}) {
		t.Errorf("a /rename after the claim: still its owner, under its new name: %+v", rep.PRs)
	}
	if c := LoadClaims().Claims[claimA]; len(c) != 1 || c[0].Name != "alpha-renamed" {
		t.Errorf("the stored claim takes the new name: %+v", c)
	}
}

func TestPRsFreshnessAndStatusline(t *testing.T) {
	claimEnv(t)
	now := time.Now()
	asked := 0
	FetchOpenPRs = func(string, string) (map[string]*WatchedPR, error) {
		asked++
		return map[string]*WatchedPR{claimA: {URL: claimA, Repo: "o/r", Number: 1, State: "open", Checks: "success", Review: "approved"}}, nil
	}
	// No watcher state: statusline prints nothing and asks nobody.
	if rep, _ := PRsList("me", "o", true, now); rep.StatusLine() != "" || asked != 0 {
		t.Errorf("offline with no state: %q, asked %d", rep.StatusLine(), asked)
	}
	// Stale state: ccs prs asks GitHub; the statusline uses it and says so.
	writeWatchState(t, now.Add(-time.Hour), &WatchedPR{URL: claimB, Repo: "o/r", Number: 2, State: "open", Checks: "success", Review: "approved"})
	rep, _ := PRsList("me", "o", false, now)
	if asked != 1 || len(rep.PRs) != 1 || rep.PRs[0].PR != claimA {
		t.Errorf("stale state: asked %d, %+v", asked, rep.PRs)
	}
	rep, _ = PRsList("me", "o", true, now)
	if s := rep.StatusLine(); s != "PRs 1 ready · 1 unowned (stale)" || asked != 1 {
		t.Errorf("statusline from stale state: %q (asked %d)", s, asked)
	}
	// Fresh state: no GitHub call.
	writeWatchState(t, now.Add(-time.Minute))
	if _, err := PRsList("me", "o", false, now); err != nil || asked != 1 {
		t.Errorf("fresh state is used: asked %d, %v", asked, err)
	}
}

func TestPRsForOneSession(t *testing.T) {
	live := claimEnv(t)
	now := time.Now()
	writeWatchState(t, now,
		&WatchedPR{URL: claimA, Repo: "o/r", Number: 1, Title: "a", State: "open", Checks: "success", Review: "approved"},
		&WatchedPR{URL: claimB, Repo: "o/r", Number: 2, Title: "b", State: "open", Checks: "failing", Failing: []string{"x"}},
		&WatchedPR{URL: claimC, Repo: "o/r", Number: 3, Title: "c", State: "open", Checks: "pending"},
	)
	Claim(claimA, false, now)
	Claim(claimB, false, now)
	alpha := live[os.Getppid()]
	live[4242] = PRClaim{Session: "s-beta", Name: "beta", PID: 4242, ProcStart: "x"}
	delete(live, os.Getppid())
	asSession(4242)
	Claim(claimC, false, now)
	live[os.Getppid()] = alpha

	var out, errs strings.Builder
	if code := RunPRs([]string{"--json", "--claude-session-id", "s-alpha"}, &out, &errs); code != 0 {
		t.Fatalf("exit %d: %s", code, errs.String())
	}
	var rep PRsReport
	json.Unmarshal([]byte(out.String()), &rep)
	if len(rep.PRs) != 2 || rep.PRs[0].PR != claimB || rep.PRs[1].PR != claimA {
		t.Errorf("only alpha's PRs, needing you first: %s", out.String())
	}
	if d := rep.PRs[0].OwnersDetail; len(d) != 1 || d[0] != (PROwner{Name: "alpha", Kind: "claude", Session: "s-alpha"}) {
		t.Errorf("owners_detail: %+v", d)
	}
	out.Reset()
	if code := RunPRs([]string{"--statusline", "--claude-session-id", "s-alpha"}, &out, &errs); code != 0 || out.String() != "PRs ✓1 ✗1\n" {
		t.Errorf("statusline for one session: %d %q", code, out.String())
	}
	out.Reset()
	if RunPRs([]string{"--statusline", "--claude-session-id", "nobody"}, &out, &errs); out.Len() != 0 {
		t.Errorf("a session with no claims prints nothing: %q", out.String())
	}

	// A Codex claim is found by its thread id.
	cx := PROwner{Name: "cx", Kind: "codex", Session: "th-1"}
	if o := OwnerOf(PRClaim{Session: "th-1", Kind: "codex", Thread: "th-1", Name: "cx"}, live); o != cx {
		t.Errorf("codex owner: %+v", o)
	}
	r := PRsReport{PRs: []PRRow{{PR: claimC, OwnersDetail: []PROwner{cx}}}}
	if got := r.OwnedBy("codex", "th-1"); len(got.PRs) != 1 {
		t.Errorf("by codex thread: %+v", got)
	}
	if got := r.OwnedBy("claude", "th-1"); len(got.PRs) != 0 {
		t.Errorf("--claude-session-id never matches a Codex claim: %+v", got)
	}
	out.Reset()
	if RunPRs([]string{"--json", "--codex-session-id", "s-alpha"}, &out, &errs); strings.Contains(out.String(), claimA) {
		t.Errorf("--codex-session-id never matches a Claude claim: %s", out.String())
	}
	if code := RunPRs([]string{"--session-id", "s-alpha"}, &out, &errs); code != 2 {
		t.Errorf("no bare --session-id: exit %d", code)
	}
}

func TestPrsListAsksAboutUnknownClaimsAtMostEveryInterval(t *testing.T) {
	claimEnv(t)
	now := time.Now()
	if _, err := Claim(claimA, false, now); err != nil {
		t.Fatal(err)
	}
	FetchOpenPRs = func(string, string) (map[string]*WatchedPR, error) { return map[string]*WatchedPR{}, nil }
	asked := 0
	EndState = func(string) (string, error) { asked++; return "open", nil }
	list := func(at time.Time) {
		t.Helper()
		if _, err := PRsList("a", "o", false, at); err != nil {
			t.Fatal(err)
		}
	}
	list(now)
	list(now.Add(time.Minute)) // another session's status line, a minute on
	if asked != 1 {
		t.Errorf("asked %d times within the interval, want 1", asked)
	}
	list(now.Add(EndCheckEvery))
	if asked != 2 {
		t.Errorf("asked %d times once the interval passed, want 2", asked)
	}
}

func TestPrsListWaitsAfterAFailedEndCheck(t *testing.T) {
	claimEnv(t)
	now := time.Now()
	if _, err := Claim(claimA, false, now); err != nil {
		t.Fatal(err)
	}
	FetchOpenPRs = func(string, string) (map[string]*WatchedPR, error) { return map[string]*WatchedPR{}, nil }
	asked := 0
	EndState = func(string) (string, error) { asked++; return "", errors.New("rate limited") }
	for _, at := range []time.Time{now, now.Add(time.Minute)} {
		if _, err := PRsList("a", "o", false, at); err != nil {
			t.Fatal(err)
		}
	}
	if asked != 1 {
		t.Errorf("asked %d times after a failure, want 1", asked)
	}
	if got := LoadClaims().Claims[claimA]; len(got) != 1 {
		t.Errorf("a failed check must keep the claim, got %+v", got)
	}
}

func TestPrsListDropsAnEndedClaimAndItsCheck(t *testing.T) {
	claimEnv(t)
	now := time.Now()
	if _, err := Claim(claimA, false, now); err != nil {
		t.Fatal(err)
	}
	FetchOpenPRs = func(string, string) (map[string]*WatchedPR, error) { return map[string]*WatchedPR{}, nil }
	EndState = func(string) (string, error) { return "merged", nil }
	if _, err := PRsList("a", "o", false, now); err != nil {
		t.Fatal(err)
	}
	c := LoadClaims()
	if _, ok := c.Claims[claimA]; ok {
		t.Errorf("merged PR's claim kept: %+v", c.Claims)
	}
	if _, ok := c.Checked[claimA]; ok {
		t.Errorf("merged PR's check kept: %+v", c.Checked)
	}
}

func TestOpenPRsByOwnerReadsOnly(t *testing.T) {
	claimEnv(t)
	if _, ok := OpenPRsByOwner(); ok {
		t.Error("no saved state: nothing to say")
	}
	now := time.Now()
	writeWatchState(t, now.Add(-time.Hour),
		&WatchedPR{URL: claimA, Repo: "o/r", Number: 1, State: "open", Checks: "pending", Review: "required"},
		&WatchedPR{URL: claimB, Repo: "o/r", Number: 2, State: "open", Checks: "success", Review: "approved"},
		&WatchedPR{URL: claimC, Repo: "o/r", Number: 3, State: "merged"},
	)
	// A claim by a session no live scan knows, and one in Codex: both kept as they stand.
	WithClaims(func(c *ClaimsFile) bool {
		c.Claims[claimA] = []PRClaim{{Session: "s-gone", PID: 99999}}
		c.Claims[claimB] = []PRClaim{{Session: "s-gone", PID: 99999}, {Kind: "codex", Thread: "th-1"}}
		c.Claims[claimC] = []PRClaim{{Session: "s-gone", PID: 99999}}
		return true
	})
	before, _ := os.ReadFile(ClaimsPath())
	m, ok := OpenPRsByOwner()
	if !ok {
		t.Fatal("saved state not read")
	}
	if r := m[OwnerKey("claude", "s-gone")]; len(r) != 2 || r[0].PR != claimA || r[0].Status != "checks running" || r[1].Group != "ready" {
		t.Errorf("its open PRs, the merged one left out: %+v", r)
	}
	if r := m[OwnerKey("codex", "th-1")]; len(r) != 1 || r[0].PR != claimB {
		t.Errorf("a Codex claim is keyed by its thread: %+v", r)
	}
	if after, _ := os.ReadFile(ClaimsPath()); string(after) != string(before) {
		t.Error("claims.json was written: the lookup must never prune")
	}
}

func TestPRsChecksOnlyClaimedPIDs(t *testing.T) {
	live := claimEnv(t)
	now := time.Now()
	writeWatchState(t, now.Add(-time.Minute), &WatchedPR{URL: claimA, Repo: "o/r", Number: 1, State: "open", Checks: "success", Review: "approved"})
	Claim(claimA, false, now)
	oldAmong := LiveAmong
	t.Cleanup(func() { LiveAmong = oldAmong })
	var asked []int
	LiveAmong = func(pids []int) map[int]PRClaim {
		asked = pids
		return map[int]PRClaim{os.Getppid(): live[os.Getppid()]}
	}
	LiveByPID = func() map[int]PRClaim { t.Fatal("ccs prs listed every session"); return nil }
	rep, err := PRsList("me", "o", true, now)
	if err != nil || len(rep.PRs) != 1 || rep.PRs[0].Unowned {
		t.Fatalf("still owned: %+v %v", rep.PRs, err)
	}
	if !slices.Equal(asked, []int{os.Getppid()}) {
		t.Errorf("only the claimant's pid is checked: %v", asked)
	}
}

func TestPRsListsReviewRequiredBeforeDraft(t *testing.T) {
	claimEnv(t)
	now := time.Now()
	writeWatchState(t, now.Add(-time.Minute),
		&WatchedPR{URL: claimA, Repo: "o/r", Number: 1, Title: "a draft", State: "open", Draft: true, Checks: "success"},
		&WatchedPR{URL: claimB, Repo: "o/r", Number: 2, Title: "checks", State: "open", Checks: "pending", Review: "required"},
		&WatchedPR{URL: claimC, Repo: "o/r", Number: 3, Title: "review", State: "open", Checks: "success", Review: "required"},
	)
	rep, err := PRsList("me", "o", false, now)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range rep.PRs {
		got = append(got, r.Status)
	}
	if want := []string{"review required", "checks running", "draft"}; !slices.Equal(got, want) {
		t.Errorf("waiting PRs: review required first, drafts last: %v", got)
	}
}

func TestOrderRank(t *testing.T) {
	order := []struct {
		g   int
		why string
	}{
		{PRReady, "ready to merge"},
		{PRFix, "checks failing"},
		{PRWaiting, "review required"},
		{PRWaiting, "checks running"},
		{PRWaiting, "draft"},
		{PRMerged, "merged"},
		{PRClosed, "closed"},
	}
	for i := 1; i < len(order); i++ {
		a, b := order[i-1], order[i]
		if OrderRank(a.g, a.why) >= OrderRank(b.g, b.why) {
			t.Errorf("%q should sort before %q", a.why, b.why)
		}
	}
}

func TestLossConcurrentClaim(t *testing.T) {
	live := claimEnv(t)
	now := time.Now()
	if _, err := Claim(claimA, false, now); err != nil {
		t.Fatal(err)
	}
	FetchOpenPRs = func(string, string) (map[string]*WatchedPR, error) { return map[string]*WatchedPR{}, nil }
	EndState = func(string) (string, error) {
		x := PRClaim{Session: "new", Name: "beta", PID: 999, ProcStart: newStart}
		LiveByPID = func() map[int]PRClaim { return map[int]PRClaim{999: x, os.Getppid(): live[os.Getppid()]} }
		if err := WithClaims(func(c *ClaimsFile) bool { c.Claims[claimB] = []PRClaim{x}; return true }); err != nil {
			t.Fatal(err)
		}
		return "merged", nil
	}
	if _, err := PRsList("a", "o", false, now); err != nil {
		t.Fatal(err)
	}
	if len(LoadClaims().Claims[claimB]) != 1 {
		t.Fatal("lost concurrent claim")
	}
}

func TestLossFailedCarry(t *testing.T) {
	live := carryEnv(t)
	if err := sessions.HoldClaims("s-worker", 501); err != nil {
		t.Fatal(err)
	}
	resumeWorker(live)
	old := saveClaimsRecord
	defer func() { saveClaimsRecord = old }()
	saveClaimsRecord = func(string, any) error { return errors.New("disk full") }
	if CarryClaims() == nil || len(loadHeldClaims()) != 1 {
		t.Fatal("lost held claims on failed save")
	}
	saveClaimsRecord = old
	if err := CarryClaims(); err != nil || len(loadHeldClaims()) != 0 || LoadClaims().Claims[claimA][0].PID != 502 {
		t.Fatal("retry", err)
	}
}
