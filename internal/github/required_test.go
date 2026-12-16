package github

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRequiredState(t *testing.T) {
	all := []checkState{{name: "test"}, {name: "deepsource", failed: true}, {name: "lint", pending: true}}
	if got, opt := requiredState(all, []string{"test"}); got != "success" || !slices.Equal(opt, []string{"deepsource"}) {
		t.Errorf("only an optional check fails: %s %v", got, opt)
	}
	if got, _ := requiredState(all, []string{"test", "lint"}); got != "pending" {
		t.Errorf("a required check running: %s", got)
	}
	if got, _ := requiredState(all, []string{"test", "build"}); got != "pending" {
		t.Errorf("a required check that hasn't reported is expected, so pending: %s", got)
	}
	if got, opt := requiredState(all, []string{"deepsource"}); got != "failing" || len(opt) != 0 {
		t.Errorf("a required check failing: %s %v", got, opt)
	}
	if got, opt := requiredState(all, nil); got != "none" || !slices.Equal(opt, []string{"deepsource"}) {
		t.Errorf("nothing required: none, every failure optional: %s %v", got, opt)
	}
	if got, _ := requiredState(nil, nil); got != "none" {
		t.Errorf("no checks: %s", got)
	}
}

// stubRequired makes requiredChecks answer checks, or err, for the test.
func stubRequired(t *testing.T, checks []string, err error) {
	t.Helper()
	old := requiredChecks
	requiredChecks = func(string, string) ([]string, error) { return checks, err }
	t.Cleanup(func() { requiredChecks = old })
}

func TestFetchRequiredChecks(t *testing.T) {
	old := RunGH
	t.Cleanup(func() { RunGH = old })
	answers := map[string]string{}
	RunGH = func(a ...string) ([]byte, error) {
		if s, ok := answers[a[1]]; ok {
			return []byte(s), nil
		}
		return nil, errors.New("404")
	}
	answers["repos/o/r/rules/branches/release/x"] = "[]" // its branch summary missing: unknown
	answers["repos/o/r/rules/branches/main"] = `[{"type":"pull_request"},{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"test"},{"context":"build"}]}}]`
	answers["repos/o/r/branches/main"] = `{"protected":true,"protection":{"enabled":true,"required_status_checks":{"contexts":["legacy","test"],"checks":[{"context":"legacy"}]}}}`
	got, err := fetchRequiredChecks("o/r", "main")
	if err != nil || !slices.Equal(got, []string{"build", "legacy", "test"}) {
		t.Errorf("rulesets and classic protection, merged: %v %v", got, err)
	}
	answers["repos/o/r/branches/main"] = `{"protected":true}`
	if _, err := fetchRequiredChecks("o/r", "main"); err == nil {
		t.Error("protected with its rules hidden could require anything: an error")
	}
	answers["repos/o/r/branches/main"] = `{"protected":false}`
	if got, err := fetchRequiredChecks("o/r", "main"); err != nil || len(got) != 2 {
		t.Errorf("rulesets only: %v %v", got, err)
	}
	if _, err := fetchRequiredChecks("o/r", "release/x"); err == nil {
		t.Error("an unreadable branch: an error")
	}
}

func TestOptionalFailingCheckLeavesThePRWaitingForTriage(t *testing.T) {
	g := watchWorld(t)
	stubRequired(t, []string{"test"}, nil)
	g.prs = []*fakePR{{repo: "o/r", number: 1, state: "open", head: "a", base: "staging",
		runs: [][3]string{{"test", "completed", "success"}, {"DeepSource: Coverage", "completed", "failure"}}}}
	p, err := PRDetails(WatchedPR{URL: "https://github.com/o/r/pull/1", Repo: "o/r", Number: 1})
	if err != nil {
		t.Fatal(err)
	}
	if p.Checks != "failing" || p.RequiredChecks != "success" || !slices.Equal(p.Optional, []string{"DeepSource: Coverage"}) || p.Base != "staging" {
		t.Fatalf("checks failing, only optionally: %+v", p)
	}
	if p.Threads == nil {
		t.Error("its review threads are counted, as for a green PR")
	}
	if g, why := p.status(); g != PRFix {
		t.Errorf("the list still shows a failed check: %d %s", g, why)
	}
	g2, why := p.triageStatus()
	if g2 != PRWaiting || !strings.HasPrefix(why, "review required") || !strings.Contains(why, "optional checks failing: DeepSource: Coverage") {
		t.Errorf("triage sees it waiting on review: %d %q", g2, why)
	}
	if txt := nudgeText(p, []string{"checks"}); !strings.Contains(txt, "optional checks failing (staging requires none of them)") {
		t.Errorf("the nudge says the checks are optional: %s", txt)
	}

	stubRequired(t, []string{"test", "DeepSource: Coverage"}, nil)
	p, _ = PRDetails(WatchedPR{URL: "https://github.com/o/r/pull/1", Repo: "o/r", Number: 1})
	if g, _ := p.triageStatus(); g != PRFix || len(p.Optional) != 0 {
		t.Errorf("a required check failing still needs you: %d %+v", g, p)
	}

	stubRequired(t, nil, errors.New("403"))
	p, _ = PRDetails(WatchedPR{URL: "https://github.com/o/r/pull/1", Repo: "o/r", Number: 1})
	if g, _ := p.triageStatus(); g != PRFix || p.RequiredChecks != "" {
		t.Errorf("required checks unknown: every failure counts, as before: %d %+v", g, p)
	}
}

// needs_review asks for a review of a PR whose required checks pass and
// that has no conflicts, with only optional checks failing, and names them;
// a base that requires no check, a required check failing, unreadable rules
// or a conflict keep it strict.
func TestNeedsReviewWithOnlyOptionalChecksFailing(t *testing.T) {
	g := watchWorld(t)
	stubRequired(t, []string{"test"}, nil)
	now := time.Now()
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", base: "main", mergeable: "blocked",
		runs: [][3]string{{"test", "completed", "success"}, {"coverage", "completed", "failure"}}}
	g.prs = []*fakePR{a}
	if got := passEvents(t, now); !slices.Equal(got, []string{"watch_started", "needs_review " + a.url()}) {
		t.Fatalf("only an optional check failing: still awaits review: %v", got)
	}
	var e PREvent
	raw, _ := os.ReadFile(PREventsPath())
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &e); err != nil || e.Event != "needs_review" || !slices.Equal(e.OptionalFailing, []string{"coverage"}) {
		t.Errorf("needs_review names the optional checks failing: %+v %v", e, err)
	}
	s, _ := LoadPRWatchState()
	if p := s.PRs[a.url()]; p.ready() || !p.Awaiting {
		t.Errorf("awaiting review, never ready with a failed check: %+v", p)
	}

	// A conflict: no longer awaited.
	a.mergeable = "dirty"
	if got := passEvents(t, now.Add(3*time.Minute)); !slices.Equal(got, []string{"review_not_needed " + a.url(), "conflicts " + a.url()}) {
		t.Errorf("a conflict ends the wait: %v", got)
	}

	for _, c := range []struct {
		name     string
		required []string
		err      error
		runs     [][3]string
	}{
		{"nothing required", nil, nil, [][3]string{{"test", "completed", "success"}, {"coverage", "completed", "failure"}}},
		{"rules unreadable", nil, errors.New("403"), [][3]string{{"test", "completed", "success"}, {"coverage", "completed", "failure"}}},
		{"required failing", []string{"test"}, nil, [][3]string{{"test", "completed", "failure"}, {"coverage", "completed", "success"}}},
		{"required running", []string{"test"}, nil, [][3]string{{"test", "in_progress", ""}, {"coverage", "completed", "failure"}}},
	} {
		stubRequired(t, c.required, c.err)
		pr := &fakePR{repo: "o/b", number: 2, state: "open", head: "b1", base: "main", mergeable: "blocked", runs: c.runs}
		g.prs = []*fakePR{pr}
		p, err := PRDetails(WatchedPR{URL: pr.url(), Repo: "o/b", Number: 2, State: "open"})
		if err != nil {
			t.Fatal(err)
		}
		p.Threads, p.Unanswered = new(int), nil // threads clear: only the checks decide
		if p.NeedsReview() {
			t.Errorf("%s: never needs_review: %+v", c.name, p)
		}
	}
}

// A base that requires only a check that runs before the tests (a build
// job, say) leaves the test shards optional, as GitHub has them: with the
// build green and two shards red, GitHub calls the PR mergeable, so
// needs_review asks for its review and names the shards under
// optional_failing. Making a shard required is what holds it back.
func TestNeedsReviewFollowsTheBasesRequiredChecksOnly(t *testing.T) {
	g := watchWorld(t)
	stubRequired(t, []string{"build"}, nil)
	now := time.Now()
	runs := [][3]string{
		{"setup", "completed", "success"}, {"build", "completed", "success"},
		{"pytest (1)", "completed", "success"}, {"pytest (2)", "completed", "failure"},
		{"pytest (3)", "completed", "failure"}, {"pytest (4)", "completed", "success"},
		{"coverage", "completed", "skipped"}, {"deploy", "completed", "skipped"},
	}
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", base: "main", mergeable: "blocked", runs: runs}
	g.prs = []*fakePR{a}
	if got := passEvents(t, now); !slices.Equal(got, []string{"watch_started", "needs_review " + a.url()}) {
		t.Fatalf("GitHub requires only build: %v", got)
	}
	s, _ := LoadPRWatchState()
	if p := s.PRs[a.url()]; p.Checks != "failing" || !slices.Equal(p.Optional, []string{"pytest (2)", "pytest (3)"}) || !slices.Equal(p.reviewOptional(), []string{"pytest (2)", "pytest (3)"}) {
		t.Errorf("the red shards are named as optional: %+v", p)
	}

	stubRequired(t, []string{"build", "pytest (2)"}, nil)
	p, err := PRDetails(WatchedPR{URL: a.url(), Repo: "o/a", Number: 1, State: "open"})
	if err != nil {
		t.Fatal(err)
	}
	p.Threads, p.Unanswered = new(int), nil
	if p.NeedsReview() {
		t.Errorf("a required shard failing: never needs_review: %+v", p)
	}
}
