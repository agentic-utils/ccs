package github

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// names is a pass's events as "event repo#N".
func names(events []PREvent) []string {
	out := []string{}
	for _, e := range events {
		out = append(out, strings.TrimSpace(e.Event+" "+PRName(e.PR)))
	}
	return out
}

func TestDependsRecordsAndRefuses(t *testing.T) {
	watchWorld(t)
	claimEnv(t)
	run := func(args ...string) (int, string) {
		var out, errs bytes.Buffer
		code := RunDepends(args, &out, &errs)
		return code, out.String() + errs.String()
	}
	if code, out := run(); code != 0 || !strings.Contains(out, "no merge order recorded") {
		t.Errorf("nothing yet: %d %q", code, out)
	}
	a, b, c := "https://github.com/o/r/pull/1", "https://github.com/o/r/pull/2", "https://github.com/o/r/pull/3"
	if code, out := run(b, "--after", a); code != 0 || !strings.Contains(out, "r#2 waits for r#1") {
		t.Errorf("recorded: %d %q", code, out)
	}
	// Flags may come first, a second prerequisite is added beside the first,
	// and owner/repo#N is an address.
	if code, out := run("--after", "o/r#3", b); code != 0 || !strings.Contains(out, "r#2 waits for r#1, r#3") {
		t.Errorf("added: %d %q", code, out)
	}
	if d := LoadDepends().Depends[b]; d == nil || !slices.Equal(d.After, []string{a, c}) || d.By != "alpha" {
		t.Errorf("saved with the session that said so: %+v", d)
	}
	// One spelling per PR: a padded number is the same PR, so it can't wait for itself.
	if code, out := run("o/r#01", "--after", a); code == 0 {
		t.Errorf("o/r#01 is r#1, which can't wait for itself: %q", out)
	}
	// repo#N works once ccs knows one repo of that name.
	if code, out := run("r#3", "--after", "r#1"); code != 0 || !strings.Contains(out, "r#3 waits for r#1") {
		t.Errorf("short names: %d %q", code, out)
	}
	for _, bad := range [][]string{
		{a, "--after", a},           // itself
		{a, "--after", b},           // a circle: b already waits for a
		{a, "--after", c},           // a longer one: c waits for a
		{"nope#1", "--after", a},    // a repo ccs doesn't know
		{"not a pr", "--after", a},  // not a PR
		{a},                         // neither --after nor --drop
		{a, "--after", b, "--drop"}, // both
		{a, b, "--after", c},        // two PRs
	} {
		if code, out := run(bad...); code == 0 {
			t.Errorf("%v should be refused: %q", bad, out)
		}
	}
	if code, out := run(); code != 0 || !strings.Contains(out, "r#2 after r#1, r#3") || !strings.Contains(out, "r#3 after r#1") {
		t.Errorf("listed: %d %q", code, out)
	}
	var rows []DependRow
	if code, out := run("--json"); code != 0 || json.Unmarshal([]byte(out), &rows) != nil || len(rows) != 2 || !slices.Equal(rows[0].Waiting, []string{a, c}) {
		t.Errorf("as JSON: %d %q", code, out)
	}
	if code, out := run(b, "--drop"); code != 0 || !strings.Contains(out, "no longer waits") || LoadDepends().Depends[b] != nil {
		t.Errorf("dropped: %d %q", code, out)
	}
	if code, out := run(b, "--drop"); code != 0 || !strings.Contains(out, "waited for nothing") {
		t.Errorf("dropping nothing says so: %d %q", code, out)
	}
}

func TestWatchHoldsAPRThatMustMergeAfterAnother(t *testing.T) {
	g := watchWorld(t)
	claimEnv(t)
	localWorld(t)
	now := time.Now().Truncate(time.Second)
	first := &fakePR{repo: "o/infra", number: 1, state: "open", head: "h1", mergeable: "clean"}
	second := &fakePR{repo: "o/infra", number: 2, state: "open", head: "h2", mergeable: "clean"}
	pending(first)
	pending(second)
	g.prs = []*fakePR{first, second}
	passEvents(t, now)
	step := func(want ...string) []PREvent {
		t.Helper()
		now = now.Add(3 * time.Minute)
		got := eventsSince(t, now)
		if !slices.Equal(names(got), want) {
			t.Errorf("got %v, want %v", names(got), want)
		}
		return got
	}
	if _, err := Depend(second.url(), []string{first.url()}, now); err != nil {
		t.Fatal(err)
	}
	if got := step("blocked infra#2"); len(got) == 1 && !slices.Equal(got[0].After, []string{first.url()}) {
		t.Errorf("blocked says what it waits for: %+v", got[0])
	}
	// Approved and green, it still isn't ready: only its verdict is said.
	green(second)
	second.reviews = [][2]string{{"rev", "APPROVED"}}
	step("checks_passed infra#2", "approved infra#2")
	row := func() PRRow {
		t.Helper()
		rep, err := PRsList("me", "o", true, now)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rep.PRs {
			if r.PR == second.url() {
				return r
			}
		}
		t.Fatalf("ccs prs doesn't list %s: %+v", second.url(), rep.PRs)
		return PRRow{}
	}
	if r := row(); r.Group != "waiting" || r.Status != "blocked: after infra#1" || !slices.Equal(r.BlockedBy, []string{first.url()}) {
		t.Errorf("ccs prs shows it blocked, not ready: %+v", r)
	}
	// The list, which asks GitHub itself, never calls it ready either.
	blockedBy, closed := BlockedNow(second.url())
	if g, why := (PRInfo{State: "OPEN", MergeState: "CLEAN", BlockedBy: blockedBy, ClosedAfter: closed}).Status(); g != PRWaiting || why != "blocked: after infra#1" {
		t.Errorf("the list shows it blocked: %d %q", g, why)
	}
	// Auto-merge turned on for it: said at once, and its owner is told.
	var told []string
	oldSend := SendNudge
	SendNudge = func(c PRClaim, text string) error { told = append(told, text); return nil }
	t.Cleanup(func() { SendNudge = oldSend })
	if _, err := Claim(second.url(), false, now); err != nil {
		t.Fatal(err)
	}
	second.autoMerge = true
	step("blocked_automerge infra#2")
	if err := NudgeTick(now); err != nil || len(told) != 1 || !strings.Contains(told[0], "auto-merge on, though it must not merge before infra#1 has") || !strings.Contains(told[0], "gh pr merge --disable-auto "+second.url()) {
		t.Errorf("the owner is told how to stop it: %v %q", err, told)
	}
	NudgeTick(now)
	if len(told) != 1 {
		t.Errorf("told once: %q", told)
	}
	if r := row(); r.Group != "needs_you" || !strings.Contains(r.Status, "auto-merge is on") {
		t.Errorf("auto-merge on a blocked PR needs you: %+v", r)
	}
	step() // said once
	second.autoMerge = false
	// The prerequisite merges: the dependent is free, and ready at last.
	first.state, first.mergedAt = "merged", now.Add(time.Minute)
	if got := step("unblocked infra#2", "ready infra#2", "merged infra#1"); len(got) == 3 && !slices.Equal(got[0].After, []string{first.url()}) {
		t.Errorf("unblocked says what it waited for: %+v", got[0])
	}
	second.state, second.mergedAt = "merged", now.Add(time.Minute)
	step("merged infra#2") // in order: nothing more to say
	if d := LoadDepends().Depends; len(d) != 0 {
		t.Errorf("a merged PR's dependency is forgotten: %+v", d)
	}
}

func TestWatchSaysWhenAPRMergedBeforeWhatItWaitedFor(t *testing.T) {
	g := watchWorld(t)
	claimEnv(t)
	localWorld(t)
	now := time.Now().Truncate(time.Second)
	first := &fakePR{repo: "o/infra", number: 1, state: "open", head: "h1", mergeable: "clean"}
	second := &fakePR{repo: "o/infra", number: 2, state: "open", head: "h2", mergeable: "clean"}
	third := &fakePR{repo: "o/infra", number: 3, state: "open", head: "h3", mergeable: "clean"}
	g.prs = []*fakePR{first, second, third}
	passEvents(t, now)
	Depend(second.url(), []string{first.url()}, now)
	Depend(third.url(), []string{first.url()}, now)
	eventsSince(t, now.Add(3*time.Minute)) // both blocked

	// Both merge between two passes, the dependent 12 seconds before its
	// prerequisite; the third merges after it, as it should.
	at := now.Add(4 * time.Minute)
	second.state, second.mergedAt = "merged", at
	first.state, first.mergedAt = "merged", at.Add(12*time.Second)
	third.state, third.mergedAt = "merged", at.Add(time.Minute)
	got := eventsSince(t, now.Add(6*time.Minute))
	early := 0
	for _, e := range got {
		if e.Event == "merged_early" {
			early++
			if e.PR != second.url() || !slices.Equal(e.After, []string{first.url()}) {
				t.Errorf("merged_early names the PR and what it skipped: %+v", e)
			}
		}
	}
	if early != 1 {
		t.Errorf("one PR merged early: %v", names(got))
	}
}

func TestDependsOnAPRTheWatchDoesNotCover(t *testing.T) {
	g := watchWorld(t)
	claimEnv(t)
	localWorld(t)
	now := time.Now().Truncate(time.Second)
	mine := &fakePR{repo: "o/app", number: 5, state: "open", head: "h5", mergeable: "clean"}
	g.prs = []*fakePR{mine}
	passEvents(t, now)
	theirs := "https://github.com/other/lib/pull/9" // someone else's PR: not in the watcher's searches
	Depend(mine.url(), []string{theirs}, now)
	state, at := "open", ""
	fail := false
	oldEnd := PREnd
	t.Cleanup(func() { PREnd = oldEnd })
	PREnd = func(u string) (string, string, error) {
		if fail || u != theirs {
			return "", "", errors.New("rate limited")
		}
		return state, at, nil
	}
	if got := names(eventsSince(t, now.Add(3*time.Minute))); !slices.Equal(got, []string{"blocked app#5"}) {
		t.Errorf("GitHub is asked about a prerequisite the watch doesn't list: %v", got)
	}
	fail = true // not knowing isn't merged: it stays blocked
	if got := names(eventsSince(t, now.Add(6*time.Minute))); len(got) != 0 {
		t.Errorf("an unknown prerequisite keeps it blocked: %v", got)
	}
	// A declaration made a moment ago holds the PR in ccs prs at once, and
	// one the watcher has judged isn't asked about again offline.
	rep, _ := PRsList("me", "o", true, now.Add(7*time.Minute))
	if len(rep.PRs) != 1 || !slices.Equal(rep.PRs[0].BlockedBy, []string{theirs}) {
		t.Errorf("blocked in the list: %+v", rep.PRs)
	}
	// It merges, but 12 seconds after mine did: mine merged early, though
	// both had merged by the time anyone looked.
	mergedAt := now.Add(8 * time.Minute)
	fail, state, at = false, "merged", mergedAt.Add(12*time.Second).UTC().Format(time.RFC3339)
	mine.state, mine.mergedAt = "merged", mergedAt
	if got := names(eventsSince(t, now.Add(9*time.Minute))); !slices.Equal(got, []string{"merged app#5", "merged_early app#5"}) {
		t.Errorf("merge times decide it for a prerequisite the watch doesn't cover: %v", got)
	}
	if d := LoadDepends().Depends; len(d) != 0 {
		t.Errorf("forgotten once said and saved: %+v", d)
	}
}

func TestWatchMergeOrderHoldsThroughTheQuietPaths(t *testing.T) {
	g := watchWorld(t)
	claimEnv(t)
	localWorld(t)
	now := time.Now().Truncate(time.Second)
	first := &fakePR{repo: "o/infra", number: 1, state: "open", head: "h1", mergeable: "clean", updatedAt: "u1"}
	second := &fakePR{repo: "o/infra", number: 2, state: "open", head: "h2", mergeable: "clean", updatedAt: "u2", autoMerge: true}
	green(first)
	green(second)
	second.reviews = [][2]string{{"rev", "APPROVED"}}
	g.prs = []*fakePR{first, second}
	// Declared, with auto-merge already on, before the watch ever ran: the
	// first pass is otherwise quiet, but never about this.
	Depend(second.url(), []string{first.url()}, now)
	if got := names(eventsSince(t, now)); !slices.Contains(got, "blocked_automerge infra#2") || slices.Contains(got, "ready infra#2") {
		t.Errorf("the first pass warns of auto-merge on a waiting PR: %v", got)
	}
	if got := names(eventsSince(t, now.Add(3*time.Minute))); len(got) != 0 {
		t.Errorf("said once: %v", got)
	}
	// Dropped and declared again while nothing on GitHub changes (the PR's
	// details aren't read again: its updatedAt is the same).
	Undepend(second.url())
	if got := names(eventsSince(t, now.Add(6*time.Minute))); !slices.Equal(got, []string{"unblocked infra#2"}) {
		t.Errorf("free, through the unchanged-PR path, and not ready, since auto-merge is on: %v", got)
	}
	Depend(second.url(), []string{first.url()}, now.Add(7*time.Minute))
	if got := names(eventsSince(t, now.Add(9*time.Minute))); !slices.Equal(got, []string{"blocked infra#2", "blocked_automerge infra#2"}) {
		t.Errorf("held again, through the unchanged-PR path: %v", got)
	}
	// Its details can't be read: a dependency declared since still holds it.
	Undepend(second.url())
	eventsSince(t, now.Add(12*time.Minute))
	Depend(second.url(), []string{first.url()}, now.Add(13*time.Minute))
	second.failDetails, second.updatedAt = true, "u3"
	if got := names(eventsSince(t, now.Add(15*time.Minute))); !slices.Equal(got, []string{"blocked infra#2", "blocked_automerge infra#2"}) {
		t.Errorf("held though GitHub couldn't be read: %v", got)
	}
	if s, _ := LoadPRWatchState(); s.PRs[second.url()].ready() {
		t.Error("and never saved as ready")
	}
	second.failDetails = false

	// The prerequisite merges first, but the merged search hasn't caught up
	// when the dependent merges too: GitHub is asked, and nothing is early.
	at := now.Add(16 * time.Minute)
	first.state, first.mergedAt = "merged", at
	second.state, second.mergedAt = "merged", at.Add(12*time.Second)
	g.hideMerged = first.url()
	got := names(eventsSince(t, now.Add(18*time.Minute)))
	if slices.Contains(got, "merged_early infra#2") || !slices.Contains(got, "merged infra#2") || !slices.Contains(got, "merged infra#1") {
		t.Errorf("merged in order, whatever the search shows: %v", got)
	}
}

func TestWatchDropsAWaitOnAPRClosedWithoutMerging(t *testing.T) {
	g := watchWorld(t)
	claimEnv(t)
	localWorld(t)
	now := time.Now().Truncate(time.Second)
	first := &fakePR{repo: "o/risk", number: 1, state: "open", head: "h1", mergeable: "clean"}
	second := &fakePR{repo: "o/risk", number: 2, state: "open", head: "h2", mergeable: "clean"}
	third := &fakePR{repo: "o/risk", number: 3, state: "open", head: "h3", mergeable: "clean"}
	green(second)
	second.reviews = [][2]string{{"rev", "APPROVED"}}
	g.prs = []*fakePR{first, second, third}
	passEvents(t, now)
	// second waits for first alone; third for first and second.
	Depend(second.url(), []string{first.url()}, now)
	Depend(third.url(), []string{first.url(), second.url()}, now)
	eventsSince(t, now.Add(3*time.Minute)) // both blocked

	// first closes unmerged: its waits are dropped and said so, second is
	// free at once, and third still waits for second.
	first.state = "closed"
	got := eventsSince(t, now.Add(6*time.Minute))
	want := []string{"dependency_dropped risk#2", "dependency_dropped risk#3", "unblocked risk#2", "ready risk#2", "closed risk#1"}
	if !slices.Equal(names(got), want) {
		t.Errorf("got %v, want %v", names(got), want)
	}
	for _, e := range got {
		if e.Event == "dependency_dropped" && (!slices.Equal(e.After, []string{first.url()}) || e.Reason != "closed without merging") {
			t.Errorf("dependency_dropped names the closed PR and why: %+v", e)
		}
	}
	d := LoadDepends().Depends
	if d[second.url()] != nil || d[third.url()] == nil || !slices.Equal(d[third.url()].After, []string{second.url()}) {
		t.Errorf("only the waits on the closed PR are forgotten: %+v", d)
	}
	if got := names(eventsSince(t, now.Add(9*time.Minute))); len(got) != 0 {
		t.Errorf("said once: %v", got)
	}
}

func TestAWaitOnAClosedPRThatCantBeDroppedIsSaidSo(t *testing.T) {
	g := watchWorld(t)
	claimEnv(t)
	localWorld(t)
	now := time.Now().Truncate(time.Second)
	first := &fakePR{repo: "o/risk", number: 1, state: "open", head: "h1", mergeable: "clean"}
	second := &fakePR{repo: "o/risk", number: 2, state: "open", head: "h2", mergeable: "clean", autoMerge: true}
	g.prs = []*fakePR{first, second}
	passEvents(t, now)
	Depend(second.url(), []string{first.url()}, now)
	eventsSince(t, now.Add(3*time.Minute)) // blocked, blocked_automerge

	// The dependency file can't be locked (its lock is a folder): the wait
	// stays, called what it is.
	os.Remove(dependsLockPath())
	if err := os.Mkdir(dependsLockPath(), 0o700); err != nil {
		t.Fatal(err)
	}
	first.state = "closed"
	got := eventsSince(t, now.Add(6*time.Minute))
	if !slices.Equal(names(got), []string{"waits_on_closed risk#2", "closed risk#1"}) {
		t.Fatalf("got %v", names(got))
	}
	if e := got[0]; !slices.Equal(e.After, []string{first.url()}) || e.Reason != "closed without merging" {
		t.Errorf("waits_on_closed names the closed PR: %+v", e)
	}
	wantStatus := "waits on a closed PR: risk#1 (closed without merging; ccs depends --drop to free it)"
	rep, err := PRsList("me", "o", true, now.Add(7*time.Minute))
	if err != nil || len(rep.PRs) != 1 || rep.PRs[0].Status != wantStatus || !slices.Equal(rep.PRs[0].WaitsOnClosed, []string{first.url()}) {
		t.Errorf("ccs prs says it waits on a closed PR, not blocked, and auto-merge doesn't need you: %v %+v", err, rep.PRs)
	}
	blockedBy, closed := BlockedNow(second.url())
	if g, why := (PRInfo{State: "OPEN", MergeState: "CLEAN", BlockedBy: blockedBy, ClosedAfter: closed}).Status(); g != PRWaiting || why != wantStatus {
		t.Errorf("the list says it too: %d %q", g, why)
	}
	if rows := DependsList(); len(rows) != 1 || !slices.Equal(rows[0].Closed, []string{first.url()}) {
		t.Errorf("ccs depends lists it closed: %+v", rows)
	}
	if got := names(eventsSince(t, now.Add(9*time.Minute))); len(got) != 0 {
		t.Errorf("said once: %v", got)
	}
	// Once the file can be written again, the next pass drops it.
	os.Remove(dependsLockPath())
	if got := names(eventsSince(t, now.Add(12*time.Minute))); !slices.Equal(got, []string{"dependency_dropped risk#2", "unblocked risk#2"}) {
		t.Errorf("dropped once it can be: %v", got)
	}
}

func TestAWaitIsDroppedOnlyWhenGitHubSaysItsPRIsClosedNow(t *testing.T) {
	watchWorld(t)
	claimEnv(t)
	a, b, c := "https://github.com/o/r/pull/1", "https://github.com/o/r/pull/2", "https://github.com/o/r/pull/3"
	now := time.Now()
	Depend(b, []string{a}, now)
	ends := map[string]string{a: "open"} // the state says closed, but it has been reopened
	oldEnd := PREnd
	t.Cleanup(func() { PREnd = oldEnd })
	PREnd = func(u string) (string, string, error) {
		if e, ok := ends[u]; ok {
			return e, "", nil
		}
		return "", "", errors.New("unknown")
	}
	known := map[string]*WatchedPR{a: {URL: a, State: "closed"}, b: {URL: b, State: "open"}}
	open := []WatchedPR{{URL: b}}
	q := newMergeOrder(LoadDepends(), known, open, nil, now)
	if dropped, err := q.dropClosed(); err != nil || len(dropped) != 0 || LoadDepends().Depends[b] == nil {
		t.Errorf("a reopened PR's wait is kept: %v %v %+v", dropped, err, LoadDepends().Depends)
	}
	// Closed now: dropped, and a wait declared meanwhile by someone else
	// holds this pass, since it judges by the file as saved.
	ends[a] = "closed"
	q = newMergeOrder(LoadDepends(), known, open, nil, now)
	q.closedAfter(b) // judged from the snapshot before the declaration
	Depend(b, []string{c}, now)
	dropped, err := q.dropClosed()
	if err != nil || !slices.Equal(dropped[b], []string{a}) {
		t.Fatalf("dropped: %v %v", dropped, err)
	}
	if got := q.unmet(b); !slices.Equal(got, []string{c}) {
		t.Errorf("the new declaration holds it: %v", got)
	}
	if d := LoadDepends().Depends[b]; d == nil || !slices.Equal(d.After, []string{c}) || !slices.Equal(d.Dropped, []string{a}) {
		t.Errorf("kept as dropped until told: %+v", d)
	}
	clearDropped(dropped)
	if d := LoadDepends().Depends[b]; d == nil || !slices.Equal(d.After, []string{c}) || len(d.Dropped) != 0 {
		t.Errorf("cleared once told: %+v", d)
	}
}

// stubEnds answers PREnd from ends (a missing PR is an error) and counts
// the questions per PR.
func stubEnds(t *testing.T, ends map[string][2]string) map[string]int {
	t.Helper()
	asked := map[string]int{}
	oldEnd := PREnd
	t.Cleanup(func() { PREnd = oldEnd })
	PREnd = func(u string) (string, string, error) {
		asked[u]++
		e, ok := ends[u]
		if !ok {
			return "", "", errors.New("unknown")
		}
		return e[0], e[1], nil
	}
	return asked
}

func stubWatchRunning(t *testing.T, running bool) {
	t.Helper()
	old := PRWatchRunning
	PRWatchRunning = func() bool { return running }
	t.Cleanup(func() { PRWatchRunning = old })
}

func TestWatchForgetsSettledWaitsItDoesNotCover(t *testing.T) {
	g := watchWorld(t)
	claimEnv(t)
	localWorld(t)
	now := time.Now().Truncate(time.Second)
	mine := &fakePR{repo: "o/app", number: 5, state: "open", head: "h5", mergeable: "clean"}
	green(mine)
	mine.reviews = [][2]string{{"rev", "APPROVED"}}
	g.prs = []*fakePR{mine}
	passEvents(t, now)
	// None of these is in the watcher's searches: a colleague's PRs, another
	// owner's, and merges from before the watch kept them.
	long := now.Add(-20 * 24 * time.Hour).UTC().Format(time.RFC3339)
	colleague, colleagueBase := "https://github.com/o/lib/pull/1", "https://github.com/o/lib/pull/2"
	other, otherBase := "https://github.com/x/svc/pull/3", "https://github.com/x/svc/pull/4"
	waiting, waitingBase := "https://github.com/x/svc/pull/6", "https://github.com/x/svc/pull/7"
	oldBase := "https://github.com/o/app/pull/1"
	asked := stubEnds(t, map[string][2]string{
		colleague: {"merged", long}, colleagueBase: {"merged", long}, // both merged long ago
		other: {"open", ""}, otherBase: {"merged", long}, // open, but all it waits for merged
		waiting: {"open", ""}, waitingBase: {"open", ""}, // a real wait
		oldBase: {"merged", long}, // mine waits on a merge the state no longer keeps
	})
	for _, d := range [][2]string{{colleague, colleagueBase}, {other, otherBase}, {waiting, waitingBase}, {mine.url(), oldBase}} {
		if _, err := Depend(d[0], []string{d[1]}, now); err != nil {
			t.Fatal(err)
		}
	}
	// The watch's own PR isn't held by a prerequisite that merged long ago.
	if got := names(eventsSince(t, now.Add(3*time.Minute))); len(got) != 0 {
		t.Errorf("not blocked: %v", got)
	}
	if st, _ := LoadPRWatchState(); !st.PRs[mine.url()].ready() {
		t.Errorf("still ready: %+v", st.PRs[mine.url()])
	}
	d := LoadDepends()
	if len(d.Depends) != 1 || d.Depends[waiting] == nil {
		t.Errorf("only the real wait is kept: %+v", d.Depends)
	}
	if len(d.Ends) != 2 || d.Ends[waiting] == nil || d.Ends[waitingBase] == nil || d.Ends[waitingBase].State != "open" {
		t.Errorf("answers kept only for what a record names: %+v", d.Ends)
	}
	// Open answers are trusted for a while, then asked again; nothing is
	// asked about once its record has gone.
	eventsSince(t, now.Add(6*time.Minute))
	if asked[waitingBase] != 1 || asked[colleague] != 1 || asked[oldBase] != 1 {
		t.Errorf("asked once each: %v", asked)
	}
	eventsSince(t, now.Add(3*time.Minute+endRecheck+time.Minute))
	if asked[waitingBase] != 2 {
		t.Errorf("an open answer is asked again after endRecheck: %v", asked)
	}
}

func TestWatchAsksAboutAMergedPrerequisiteOnce(t *testing.T) {
	g := watchWorld(t)
	claimEnv(t)
	localWorld(t)
	now := time.Now().Truncate(time.Second)
	first := &fakePR{repo: "o/app", number: 1, state: "open", head: "h1", mergeable: "clean"}
	second := &fakePR{repo: "o/app", number: 2, state: "open", head: "h2", mergeable: "clean"}
	theirs := "https://github.com/x/lib/pull/9" // not in the searches
	g.prs = []*fakePR{first, second}
	passEvents(t, now)
	asked := stubEnds(t, map[string][2]string{theirs: {"merged", now.UTC().Format(time.RFC3339)}})
	Depend(first.url(), []string{theirs}, now)
	Depend(second.url(), []string{theirs, "https://github.com/x/lib/pull/10"}, now) // 10 can't be read
	for i := 1; i <= 4; i++ {
		eventsSince(t, now.Add(time.Duration(i)*3*time.Minute))
	}
	if asked[theirs] != 1 {
		t.Errorf("merged is final: asked %d times", asked[theirs])
	}
	if d := LoadDepends().Depends; d[first.url()] != nil || d[second.url()] == nil {
		t.Errorf("the satisfied wait goes, the unknown one stays: %+v", d)
	}
	// What is shown as satisfied, and what not yet known.
	stubWatchRunning(t, true)
	rows := DependsList()
	if len(rows) != 1 || !slices.Equal(rows[0].Waiting, []string{"https://github.com/x/lib/pull/10"}) || !slices.Equal(rows[0].Unchecked, rows[0].Waiting) {
		t.Errorf("only the unknown one is waited for: %+v", rows)
	}
}

func TestDependsListJudgesAndBoundsItsLookups(t *testing.T) {
	watchWorld(t)
	claimEnv(t)
	now := time.Now()
	ends := map[string][2]string{}
	n := dependsLookups + 10
	for i := range n {
		pr, base := fmt.Sprintf("https://github.com/o/r/pull/%d", 100+i), fmt.Sprintf("https://github.com/o/r/pull/%d", 200+i)
		Depend(pr, []string{base}, now)
		ends[pr], ends[base] = [2]string{"open", ""}, [2]string{"merged", "2026-11-01T00:00:00Z"}
	}
	merged := "https://github.com/o/r/pull/1"
	ends[merged] = [2]string{"merged", "2026-11-01T00:00:00Z"}
	Depend(merged, []string{"https://github.com/o/r/pull/2"}, now) // its own PR merged: not listed
	asked := stubEnds(t, ends)
	count := func() int {
		c := 0
		for _, v := range asked {
			c += v
		}
		return c
	}

	// A ccs watch is running: the listing prunes nothing, but asks at most
	// dependsLookups and says what it couldn't check yet.
	stubWatchRunning(t, true)
	rows := DependsList()
	if count() != dependsLookups {
		t.Errorf("asked %d, want %d", count(), dependsLookups)
	}
	unchecked := 0
	for _, r := range rows {
		unchecked += len(r.Unchecked)
	}
	if unchecked == 0 || len(LoadDepends().Depends) != n+1 {
		t.Errorf("some not checked yet, nothing pruned: %d unchecked, %d records", unchecked, len(LoadDepends().Depends))
	}
	for range 5 {
		DependsList()
	}
	rows = DependsList()
	for _, r := range rows {
		if len(r.Waiting) != 0 || r.PR == merged {
			t.Errorf("once known, every wait is satisfied and the merged PR isn't listed: %+v", r)
		}
	}
	before := count()
	DependsList()
	if count() != before {
		t.Errorf("answers are kept: asked %d more", count()-before)
	}
	var out bytes.Buffer
	RunDepends(nil, &out, &out)
	if !strings.Contains(out.String(), "all merged: free to merge") {
		t.Errorf("shown satisfied: %q", out.String())
	}

	// With no ccs watch to do it, the listing forgets the settled records.
	stubWatchRunning(t, false)
	if rows := DependsList(); len(rows) != 0 || len(LoadDepends().Depends) != 0 || len(LoadDepends().Ends) != 0 {
		t.Errorf("settled records and their answers go: %+v %+v", rows, LoadDepends())
	}
}
