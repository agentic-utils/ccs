package github

import (
	"errors"
	"slices"
	"strings"
	"testing"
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
	if got, _ := requiredState(all, nil); got != "success" {
		t.Errorf("nothing required: %s", got)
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
