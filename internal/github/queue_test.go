package github

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// watchedStatus is the watcher's saved status for url, and ccs prs's group.
func watchedStatus(t *testing.T, url string) (int, string) {
	t.Helper()
	s, ok := LoadPRWatchState()
	if !ok || s.PRs[url] == nil {
		t.Fatalf("no state for %s", url)
	}
	return s.PRs[url].status()
}

// A green PR nobody has reviewed, on a base that requires no review, is
// ready to merge, not waiting for a review: nobody is asked for one.
func TestWatchNoReviewRequired(t *testing.T) {
	g := watchWorld(t)
	pr := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean", noReview: true}
	pr.runs = [][3]string{{"test", "in_progress", ""}}
	g.prs = []*fakePR{pr}
	now := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	passEvents(t, now) // seeds
	green(pr)
	got := passEvents(t, now.Add(3*time.Minute))
	if !slices.Contains(got, "ready "+pr.url()) {
		t.Errorf("want ready, got %v", got)
	}
	if slices.Contains(got, "needs_review "+pr.url()) {
		t.Errorf("nobody has to review it: %v", got)
	}
	if group, why := watchedStatus(t, pr.url()); group != PRReady || why != "ready to merge" {
		t.Errorf("status %d %q, want ready to merge", group, why)
	}
}

// A base that requires a review still says so, and the approval it wants
// makes the PR ready as before.
func TestWatchReviewStillRequired(t *testing.T) {
	g := watchWorld(t)
	pr := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "blocked"}
	green(pr)
	g.prs = []*fakePR{pr}
	if got := passEvents(t, time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)); !slices.Contains(got, "needs_review "+pr.url()) {
		t.Errorf("GitHub requires a review: %v", got)
	}
	if group, why := watchedStatus(t, pr.url()); group != PRWaiting || why != "review required" {
		t.Errorf("status %d %q, want review required", group, why)
	}
}

// A PR joins, sticks in and leaves a merge queue without its updatedAt
// moving: each pass still says where it stands, with one query for all of
// them, and it is ready only outside the queue.
func TestWatchFollowsTheMergeQueue(t *testing.T) {
	g := watchWorld(t)
	at := "2026-11-03T08:00:00Z"
	pr := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean", noReview: true, hasQueue: true, updatedAt: at}
	other := &fakePR{repo: "o/a", number: 2, state: "open", head: "h2", mergeable: "clean", noReview: true, hasQueue: true, updatedAt: at}
	green(pr)
	green(other)
	g.prs = []*fakePR{pr, other}
	now := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	passEvents(t, now)
	for i, c := range []struct {
		queue, dequeued string
		group           int
		why, event      string
	}{
		{"AWAITING_CHECKS", "", PRWaiting, QueuedToMerge, ""},
		{"UNMERGEABLE", "", PRFix, QueueStuck, ""},
		{"", "merge_conflict", PRFix, "removed from the merge queue: merge conflict", ""},
		{"QUEUED", "", PRWaiting, QueuedToMerge, ""},
		{"", "manual", PRReady, "ready to merge", "ready " + pr.url()},
	} {
		pr.queue, pr.dequeued = c.queue, c.dequeued
		asks := g.queueAsks
		got := passEvents(t, now.Add(time.Duration(i+1)*time.Minute))
		if group, why := watchedStatus(t, pr.url()); group != c.group || why != c.why {
			t.Errorf("%s%s: status %d %q, want %d %q", c.queue, c.dequeued, group, why, c.group, c.why)
		}
		if strings.Join(got, ",") != c.event {
			t.Errorf("%s%s: events %v, want %q", c.queue, c.dequeued, got, c.event)
		}
		if g.queueAsks != asks+1 {
			t.Errorf("%s%s: %d queue queries, want one for both PRs", c.queue, c.dequeued, g.queueAsks-asks)
		}
	}
	// A push takes it out of the queue; its checks run again.
	pr.queue = "QUEUED"
	passEvents(t, now.Add(6*time.Minute))
	pr.queue, pr.head, pr.updatedAt = "", "h3", "2026-11-03T09:07:00Z"
	pr.runs = [][3]string{{"test", "in_progress", ""}}
	passEvents(t, now.Add(8*time.Minute))
	if _, why := watchedStatus(t, pr.url()); why != "checks running" {
		t.Errorf("after a push: %q, want checks running", why)
	}
}

// With no merge queue and nothing unsettled, a pass makes no such query.
func TestWatchAsksOfNoQueueWithoutOne(t *testing.T) {
	g := watchWorld(t)
	pr := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean", noReview: true, updatedAt: "2026-11-03T08:00:00Z"}
	green(pr)
	g.prs = []*fakePR{pr}
	now := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	passEvents(t, now)
	passEvents(t, now.Add(time.Minute))
	if g.queueAsks != 0 {
		t.Errorf("%d queue queries, want none", g.queueAsks)
	}
}

// A PR an older ccs asked a review for, on a base that requires none, is
// read again and no longer awaits one.
func TestWatchTakesBackAReviewNobodyRequires(t *testing.T) {
	g := watchWorld(t)
	pr := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean", updatedAt: "2026-11-03T08:00:00Z"}
	green(pr)
	g.prs = []*fakePR{pr}
	now := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	passEvents(t, now)
	s, _ := LoadPRWatchState()
	s.PRs[pr.url()].ReviewDecision = "" // as an older ccs kept it
	if err := WriteJSON(PRWatchStatePath(), s); err != nil {
		t.Fatal(err)
	}
	pr.noReview = true
	got := passEvents(t, now.Add(time.Minute))
	if want := []string{"review_not_needed " + pr.url(), "ready " + pr.url()}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// The watcher and the list give a PR the same group and words.
func TestQueueStatusAgrees(t *testing.T) {
	zero := 0
	for _, c := range []struct {
		state            string
		queued, stuck    bool
		dequeued, status string
		auto             bool
		group            int
	}{
		{"CLEAN", false, false, "", "ready to merge", false, PRReady},
		{"BLOCKED", false, false, "", "blocked", false, PRWaiting},
		{"BEHIND", false, false, "", "behind its base", false, PRFix},
		{"DIRTY", false, false, "", "conflicts", false, PRFix},
		{"UNKNOWN", false, false, "", "github is checking it", false, PRWaiting},
		{"CLEAN", true, false, "", QueuedToMerge, false, PRWaiting},
		{"CLEAN", true, true, "", QueueStuck, false, PRFix},
		{"CLEAN", false, false, "failed checks", "removed from the merge queue: failed checks", false, PRFix},
		{"CLEAN", false, false, "", SetToAutoMerge, true, PRWaiting}, // GitHub merges it: nobody's go is needed
		{"DIRTY", false, false, "", "conflicts", true, PRFix},
		{"CLEAN", false, false, "failed checks", "removed from the merge queue: failed checks", true, PRFix},
	} {
		w := WatchedPR{State: "open", Checks: "success", Threads: &zero, Review: ReviewNotRequired, MergeState: c.state, AutoMerge: c.auto, Queued: c.queued, QueueStuck: c.stuck, Dequeued: c.dequeued}
		i := PRInfo{State: "OPEN", Checks: "SUCCESS", MergeState: c.state, AutoMerge: c.auto, Queued: c.queued, QueueStuck: c.stuck, Dequeued: c.dequeued}
		if g, why := w.status(); g != c.group || why != c.status {
			t.Errorf("watcher, %+v: %d %q", c, g, why)
		}
		if g, why := i.Status(); g != c.group || why != c.status {
			t.Errorf("list, %+v: %d %q", c, g, why)
		}
		if w.ready() != (c.group == PRReady) {
			t.Errorf("%+v: ready() %v", c, w.ready())
		}
		if short := i.ShortStatus(); len([]rune(short)) > shortStatusMax {
			t.Errorf("%q is over %d", short, shortStatusMax)
		}
	}
}

// PRsNow is one query for them all: where each stands, those GitHub doesn't
// answer for left out, and what it did answer read even when gh failed over
// another.
func TestPRsNow(t *testing.T) {
	old := RunGH
	t.Cleanup(func() { RunGH = old })
	calls := 0
	RunGH = func(args ...string) ([]byte, error) {
		calls++
		return []byte(`{"data":{
			"p0":{"pullRequest":{"state":"MERGED"}},
			"p1":{"pullRequest":{"state":"CLOSED"}},
			"p2":{"pullRequest":{"state":"OPEN","isInMergeQueue":true}},
			"p3":{"pullRequest":{"state":"OPEN","autoMergeRequest":{"enabledAt":"2026-01-02T03:04:05Z"}}},
			"p4":{"pullRequest":{"state":"OPEN","isInMergeQueue":true,"mergeQueueEntry":{"state":"UNMERGEABLE"}}},
			"p5":{"pullRequest":{"state":"OPEN"}},
			"p6":null}}`), errors.New("gh: Could not resolve to a PullRequest")
	}
	var urls []string
	for _, n := range []string{"1", "2", "3", "4", "5", "6", "7"} {
		urls = append(urls, "https://github.com/o/r/pull/"+n)
	}
	got := PRsNow(append(urls, "not a PR"))
	want := map[string]string{urls[0]: "merged", urls[1]: "closed", urls[2]: QueuedToMerge, urls[3]: SetToAutoMerge, urls[4]: "open", urls[5]: "open"}
	if !maps.Equal(got, want) || calls != 1 {
		t.Errorf("got %v in %d calls, want %v", got, calls, want)
	}
}

func TestWatchApprovedUnblockedWithoutUpdate(t *testing.T) {
	g := watchWorld(t)
	pr := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "blocked", reviews: [][2]string{{"rev", "APPROVED"}}, updatedAt: "2026-11-03T08:00:00Z"}
	green(pr)
	g.prs = []*fakePR{pr}
	now := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	ready := "ready " + pr.url()
	if got := passEvents(t, now); slices.Contains(got, ready) {
		t.Errorf("blocked: %v", got)
	}
	pr.mergeable = "clean"
	if got := passEvents(t, now.Add(time.Minute)); !slices.Contains(got, ready) {
		t.Errorf("unblocked: %v", got)
	}
}
