package github

import (
	"slices"
	"testing"
	"time"
)

// watchedReview is the watcher's saved Review and ready() for url.
func watchedReview(t *testing.T, url string) (string, bool) {
	t.Helper()
	s, ok := LoadPRWatchState()
	if !ok || s.PRs[url] == nil {
		t.Fatalf("no state for %s", url)
	}
	return s.PRs[url].Review, s.PRs[url].ready()
}

// An approval GitHub doesn't count (REVIEW_REQUIRED: too few, no code
// owner, not after the last push) is never approved or ready; with no
// requirement ("") the reviewers' latest reviews stand.
func TestWatchReviewDecisionOverrulesStaleApproval(t *testing.T) {
	g := watchWorld(t)
	pr := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean",
		reviews: [][2]string{{"rev", "APPROVED"}}, decision: "REVIEW_REQUIRED"}
	green(pr)
	g.prs = []*fakePR{pr}
	now := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	passEvents(t, now) // seeds
	if review, ready := watchedReview(t, pr.url()); review != "required" || ready {
		t.Fatalf("REVIEW_REQUIRED with an approval: review %q ready %v, want required and not ready", review, ready)
	}

	// The thread query fails: the last decision stands, so still not ready.
	pr.threadsFail, pr.decision = true, ""
	got := passEvents(t, now.Add(3*time.Minute))
	if slices.Contains(got, "ready "+pr.url()) || slices.Contains(got, "approved "+pr.url()) {
		t.Errorf("an unread decision keeps the last one: %v", got)
	}
	if review, ready := watchedReview(t, pr.url()); review != "required" || ready {
		t.Errorf("after a failed read: review %q ready %v, want required and not ready", review, ready)
	}

	// The base requires no review: the standing approval counts.
	pr.threadsFail = false
	got = passEvents(t, now.Add(6*time.Minute))
	if !slices.Contains(got, "approved "+pr.url()) || !slices.Contains(got, "ready "+pr.url()) {
		t.Errorf("no requirement: want approved and ready, got %v", got)
	}
}

func TestWatchReviewDecisionChangesRequested(t *testing.T) {
	g := watchWorld(t)
	pr := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean",
		reviews: [][2]string{{"rev", "APPROVED"}}, decision: "CHANGES_REQUESTED"}
	green(pr)
	g.prs = []*fakePR{pr}
	passEvents(t, time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC))
	if review, ready := watchedReview(t, pr.url()); review != "changes_requested" || ready {
		t.Errorf("CHANGES_REQUESTED: review %q ready %v, want changes_requested and not ready", review, ready)
	}
}

func TestRestrictReview(t *testing.T) {
	for _, c := range []struct{ review, decision, want string }{
		{"approved", "REVIEW_REQUIRED", "required"},
		{"approved", "CHANGES_REQUESTED", "changes_requested"},
		{"approved", "APPROVED", "approved"},
		{"approved", "", "approved"},
		{"required", "APPROVED", "required"}, // GitHub's word only ever holds a PR back
		{"changes_requested", "REVIEW_REQUIRED", "changes_requested"},
	} {
		p := WatchedPR{Review: c.review, ReviewBy: []string{"rev"}, ReviewDecision: c.decision}
		p.restrictReview()
		if p.Review != c.want {
			t.Errorf("%s with %q: %s, want %s", c.review, c.decision, p.Review, c.want)
		}
	}
}

// The list: a required approval that doesn't stand is never ready, even
// when mergeStateStatus says CLEAN.
func TestStatusReviewDecisionNeverReady(t *testing.T) {
	for _, c := range []struct {
		p     PRInfo
		group int
		want  string
	}{
		{PRInfo{State: "OPEN", MergeState: "CLEAN", Checks: "SUCCESS", Review: "REVIEW_REQUIRED"}, PRWaiting, "review required"},
		{PRInfo{State: "OPEN", MergeState: "HAS_HOOKS", Checks: "SUCCESS", Review: "REVIEW_REQUIRED"}, PRWaiting, "review required"},
		{PRInfo{State: "OPEN", MergeState: "UNSTABLE", Checks: "PENDING", Review: "REVIEW_REQUIRED"}, PRWaiting, "checks running"},
		{PRInfo{State: "OPEN", MergeState: "CLEAN", Checks: "SUCCESS", Review: "CHANGES_REQUESTED"}, PRFix, "changes requested"},
		{PRInfo{State: "OPEN", MergeState: "CLEAN", Checks: "SUCCESS", Review: "APPROVED"}, PRReady, "ready to merge"},
		{PRInfo{State: "OPEN", MergeState: "CLEAN", Checks: "SUCCESS"}, PRReady, "ready to merge"}, // no review required
	} {
		if g, why := c.p.Status(); g != c.group || why != c.want {
			t.Errorf("%+v: %d %q, want %d %q", c.p, g, why, c.group, c.want)
		}
	}
}
