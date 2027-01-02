package github

import (
	"os"
	"path/filepath"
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

// An approval counts only on the head: in a repo that keeps reviews after a
// push (GitHub still says APPROVED), one on an older commit leaves the PR
// waiting, "approved on an older commit", and needs_review asks again at
// the new head, naming who approved before. Approving the new head makes it
// ready again.
func TestWatchApprovalOnAnOlderCommitIsStale(t *testing.T) {
	g := watchWorld(t)
	pr := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean",
		reviews: [][2]string{{"rev", "APPROVED"}}, reviewOn: []string{"h1"}, decision: "APPROVED"}
	pending(pr)
	g.prs = []*fakePR{pr}
	now := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	passEvents(t, now) // seeds
	green(pr)
	if got := passEvents(t, now.Add(3*time.Minute)); !slices.Contains(got, "ready "+pr.url()) {
		t.Errorf("approved at its head: want ready, got %v", got)
	}

	pr.head = "h2" // pushed; the approval stays, on h1
	got := passEvents(t, now.Add(6*time.Minute))
	if slices.Contains(got, "ready "+pr.url()) || !slices.Contains(got, "needs_review "+pr.url()) {
		t.Errorf("approval on an older commit: want needs_review and no ready, got %v", got)
	}
	s, _ := LoadPRWatchState()
	p := s.PRs[pr.url()]
	if g, why := p.status(); p.ready() || p.Review != "required" || !slices.Equal(p.StaleBy, []string{"rev"}) || g != PRWaiting || why != StaleApproval {
		t.Errorf("stale approval: review %q stale %v ready %v status %d %q", p.Review, p.StaleBy, p.ready(), g, why)
	}
	if got := passEvents(t, now.Add(9*time.Minute)); len(got) != 0 {
		t.Errorf("needs_review once per head: %v", got)
	}

	pr.reviews = append(pr.reviews, [2]string{"rev", "APPROVED"})
	pr.reviewOn = append(pr.reviewOn, "h2")
	got = passEvents(t, now.Add(12*time.Minute))
	if !slices.Contains(got, "approved "+pr.url()) || !slices.Contains(got, "ready "+pr.url()) {
		t.Errorf("approved again at the new head: want approved and ready, got %v", got)
	}
}

func TestReviewVerdict(t *testing.T) {
	for _, c := range []struct {
		name   string
		latest map[string]reviewOf
		head   string
		review string
		by     []string
		stale  []string
	}{
		{"approved at head", map[string]reviewOf{"a": {"APPROVED", "h2"}}, "h2", "approved", []string{"a"}, nil},
		{"approved on an older commit", map[string]reviewOf{"a": {"APPROVED", "h1"}}, "h2", "required", nil, []string{"a"}},
		{"one at head is enough", map[string]reviewOf{"a": {"APPROVED", "h1"}, "b": {"APPROVED", "h2"}}, "h2", "approved", []string{"b"}, nil},
		{"changes requested outweighs", map[string]reviewOf{"a": {"APPROVED", "h2"}, "b": {"CHANGES_REQUESTED", "h1"}}, "h2", "changes_requested", []string{"b"}, nil},
		{"commit unknown counts", map[string]reviewOf{"a": {"APPROVED", ""}}, "h2", "approved", []string{"a"}, nil},
		{"head unknown counts", map[string]reviewOf{"a": {"APPROVED", "h1"}}, "", "approved", []string{"a"}, nil},
		{"dismissed", map[string]reviewOf{"a": {"DISMISSED", "h1"}}, "h2", "required", nil, nil},
	} {
		review, by, stale := reviewVerdict(c.latest, c.head)
		if review != c.review || !slices.Equal(by, c.by) || !slices.Equal(stale, c.stale) {
			t.Errorf("%s: %s %v %v, want %s %v %v", c.name, review, by, stale, c.review, c.by, c.stale)
		}
	}
}

// The replay judges an approval against the head the PR had then.
func TestReplayReviewAtHead(t *testing.T) {
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	r := &replay{verdicts: []verdict{{at: at, login: "rev", state: "APPROVED", commit: "h1"}}}
	if review, by, _ := r.reviewAt(at, "h1", ""); review != "approved" || !slices.Equal(by, []string{"rev"}) {
		t.Errorf("approved at its head then: %s %v", review, by)
	}
	if review, _, stale := r.reviewAt(at, "h2", "APPROVED"); review != "required" || !slices.Equal(stale, []string{"rev"}) {
		t.Errorf("approved on an older head: %s %v", review, stale)
	}
}

// The list's lookup (GraphQL) reads each reviewer's latest review with its
// commit: an approval on an older commit than the head is never ready, even
// when GitHub says APPROVED and CLEAN.
func TestListApprovalOnAnOlderCommitIsStale(t *testing.T) {
	for _, c := range []struct {
		name, commit string
		group        int
		why          string
	}{
		{"approved at head", "h2", PRReady, "ready to merge"},
		{"approved on an older commit", "h1", PRWaiting, StaleApproval},
	} {
		dir := t.TempDir()
		gh := filepath.Join(dir, "gh")
		os.WriteFile(gh, []byte(`#!/bin/sh
echo '{"data":{"p0":{"pullRequest":{"number":1,"title":"t","state":"OPEN","isDraft":false,"mergeStateStatus":"CLEAN","reviewDecision":"APPROVED","headRefOid":"h2","latestOpinionatedReviews":{"nodes":[{"state":"APPROVED","author":{"login":"rev"},"commit":{"oid":"`+c.commit+`"}}]},"commits":{"nodes":[{"commit":{"statusCheckRollup":{"state":"SUCCESS","contexts":{"nodes":[{"name":"test","conclusion":"SUCCESS"}]}}}}]}}}}}'
`), 0o755)
		got, err := QueryPRs(gh, []string{prA})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		wantLabel := "approved"
		if c.commit != "h2" {
			wantLabel += ", older commit"
		}
		if got[prA].HumanApproval != wantLabel {
			t.Errorf("got %q, want %q", got[prA].HumanApproval, wantLabel)
		}
		if g, why := got[prA].Status(); g != c.group || why != c.why {
			t.Errorf("%s: %d %q, want %d %q", c.name, g, why, c.group, c.why)
		}
	}
	p := PRInfo{State: "OPEN", MergeState: "CLEAN", Checks: "SUCCESS", Review: "", StaleApproval: true}
	if g, why := p.Status(); g != PRWaiting || why != StaleApproval {
		t.Errorf("no review required, stale approval: %d %q", g, why)
	}
}

func TestWatchApprovalLabel(t *testing.T) {
	g := watchWorld(t)
	pr := &fakePR{repo: "o/a", number: 1, state: "open", head: "new", mergeable: "clean",
		reviews:  [][2]string{{"checks[bot]", "APPROVED"}, {"one", "APPROVED"}, {"one", "DISMISSED"}, {"two", "APPROVED"}, {"two", "CHANGES_REQUESTED"}, {"three", "APPROVED"}, {"three", "COMMENTED"}},
		reviewOn: []string{"new", "new", "", "new", "", "old", ""}}
	green(pr)
	g.prs = []*fakePR{pr}
	now := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	for i, want := range []string{"approved, older commit", "approved", ""} {
		passEvents(t, now.Add(time.Duration(i)*3*time.Minute))
		s, ok := LoadPRWatchState()
		if !ok || s.PRs[pr.url()] == nil || s.PRs[pr.url()].HumanApproval != want {
			t.Fatalf("round %d: want %q, got %+v", i, want, s.PRs[pr.url()])
		}
		pr.reviews = append(pr.reviews, [2]string{"three", []string{"APPROVED", "DISMISSED", ""}[i]})
		pr.reviewOn = append(pr.reviewOn, "new")
	}
}

func TestApprovalLabelNeedsKnownCommits(t *testing.T) {
	for _, ids := range [][2]string{{"", "h"}, {"h", ""}, {"", ""}} {
		if got := humanApproval(map[string]reviewOf{"rev": {"APPROVED", ids[0]}}, nil, ids[1]); got != "" {
			t.Errorf("%v: %q", ids, got)
		}
	}
}
