package github

import (
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// Each event names the parts a quick pass reads: a check suite only the
// checks, a review the pull and reviews, a state change or conflict only the
// pull, a new head (or anything unknown) everything.
func TestEventParts(t *testing.T) {
	for event, want := range map[string]readParts{
		"com.github.pull_request.check_suite.status.changed.v1": partChecks,
		"com.github.pull_request.review.submitted.v1":           partPull | partReviews,
		"com.github.pull_request.state.changed.v1":              partPull,
		"com.github.pull_request.merge_conflict.v1":             partPull,
		"com.github.pull_request.head.changed.v1":               partAll,
		"com.github.pull_request.something_new.v1":              partAll,
	} {
		if got := eventParts(event); got != want {
			t.Errorf("%s: %b, want %b", event, got, want)
		}
	}
}

// readsOf records the REST paths read of one repo.
func readsOf(t *testing.T, repo string) func() []string {
	t.Helper()
	var mu sync.Mutex
	var paths []string
	run := RunGH
	RunGH = func(a ...string) ([]byte, error) {
		if a[0] == "api" && strings.HasPrefix(a[1], "repos/"+repo+"/") {
			mu.Lock()
			paths = append(paths, strings.TrimPrefix(a[1], "repos/"+repo+"/"))
			mu.Unlock()
		}
		return run(a...)
	}
	t.Cleanup(func() { RunGH = run })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := paths
		paths = nil
		return out
	}
}

func partsPass(t *testing.T, now time.Time, pr string, parts readParts) {
	t.Helper()
	if err := watchPass("me", "o", now, passOpts{quick: []string{pr}, parts: map[string]readParts{pr: parts}}); err != nil {
		t.Fatal(err)
	}
}

// eventsSoFar is how much pr-events.jsonl holds; eventsSince what came after.
func eventsSoFar() int {
	b, _ := os.ReadFile(PREventsPath())
	return len(b)
}

func eventsAfter(n int) string {
	b, _ := os.ReadFile(PREventsPath())
	return string(b[n:])
}

func anyHas(paths []string, part string) bool {
	for _, p := range paths {
		if strings.Contains(p, part) {
			return true
		}
	}
	return false
}

// A check suite's event reads the head's checks and nothing else, reports
// what changed as a full read would, and leaves the full-read clock alone,
// so the reconciliation still comes.
func TestCheckSuiteEventReadsOnlyTheChecks(t *testing.T) {
	g := watchWorld(t)
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean", updatedAt: "2026-12-01T08:00:00Z"}
	pending(a)
	g.prs = []*fakePR{a}
	passEvents(t, now)
	st, _ := LoadPRWatchState()
	fullAt := st.PRs[a.url()].FullAt
	a.runs = [][3]string{{"test", "completed", "failure"}}
	reads := readsOf(t, "o/a")
	before := eventsSoFar()
	partsPass(t, now.Add(time.Minute), a.url(), partChecks)
	got := reads()
	if anyHas(got, "pulls/") {
		t.Errorf("a check suite's event read the pull or its reviews: %v", got)
	}
	if !anyHas(got, "commits/h1/check-runs") {
		t.Errorf("the checks weren't read: %v", got)
	}
	if ev := eventsAfter(before); !strings.Contains(ev, `"checks_failing"`) {
		t.Errorf("the failure is reported as a full read would: %s", ev)
	}
	st, _ = LoadPRWatchState()
	if p := st.PRs[a.url()]; p.Checks != "failing" || !p.FullAt.Equal(fullAt) || p.Head != "h1" {
		t.Errorf("checks updated in place, FullAt and the rest as they were: %+v", p)
	}
}

// A review reads the pull (its updated_at moved) and the reviews, never the
// checks; a state change only the pull, and when the pull shows a new head
// its checks are read too, since the old ones were another commit's.
func TestReviewAndStateEventsReadWhatTheyName(t *testing.T) {
	g := watchWorld(t)
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean", updatedAt: "2026-12-01T08:00:00Z"}
	a.runs = [][3]string{{"test", "completed", "success"}}
	g.prs = []*fakePR{a}
	passEvents(t, now)
	reads := readsOf(t, "o/a")

	a.reviews = [][2]string{{"rev", "CHANGES_REQUESTED"}}
	a.updatedAt = "2026-12-01T09:00:30Z"
	before := eventsSoFar()
	partsPass(t, now.Add(time.Minute), a.url(), eventParts("com.github.pull_request.review.submitted.v1"))
	got := reads()
	if anyHas(got, "check-runs") || !anyHas(got, "/reviews") || !anyHas(got, "pulls/1") {
		t.Errorf("a review reads the pull and reviews only: %v", got)
	}
	if ev := eventsAfter(before); !strings.Contains(ev, `"changes_requested"`) {
		t.Errorf("the review is reported: %s", ev)
	}

	partsPass(t, now.Add(2*time.Minute), a.url(), partPull)
	if got := reads(); anyHas(got, "check-runs") || anyHas(got, "/reviews") {
		t.Errorf("an unchanged head reads no checks or reviews: %v", got)
	}
	a.head = "h2"
	a.runs = [][3]string{{"test", "completed", "failure"}}
	partsPass(t, now.Add(3*time.Minute), a.url(), partPull)
	if got := reads(); !anyHas(got, "commits/h2/check-runs") {
		t.Errorf("a new head found by the pull reads its checks: %v", got)
	}
	st, _ := LoadPRWatchState()
	if p := st.PRs[a.url()]; p.Head != "h2" || p.Checks != "failing" {
		t.Errorf("the new head's checks: %+v", p)
	}
}

func TestPullOnlyClearsHumanApprovalOnHeadChange(t *testing.T) {
	g := watchWorld(t)
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean", reviews: [][2]string{{"rev", "APPROVED"}}, reviewOn: []string{"h1"}}
	green(a)
	g.prs = []*fakePR{a}
	passEvents(t, now)
	partsPass(t, now.Add(time.Minute), a.url(), partPull)
	st, _ := LoadPRWatchState()
	if st.PRs[a.url()].HumanApproval != "approved" {
		t.Fatal("unchanged head must retain approval")
	}
	a.head = "h2"
	a.runs = [][3]string{{"test", "completed", "failure"}}
	partsPass(t, now.Add(2*time.Minute), a.url(), partPull)
	st, _ = LoadPRWatchState()
	if p := st.PRs[a.url()]; p.Head != "h2" || p.HumanApproval != "" {
		t.Fatalf("head %q label %q", p.Head, p.HumanApproval)
	}
}
