package github

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// A failed check the base doesn't require is named, and never changes where
// the PR stands, whether ccs watch or a lookup answered.
func TestOptionalFailuresKeepTheRealState(t *testing.T) {
	names := []string{"DeepSource: Python", "DeepSource: Test coverage"}
	const note = "; optional checks failing: DeepSource: Python, DeepSource: Test coverage"
	zero := 0
	for _, c := range []struct {
		review, decision, merge string
		required                string
		group                   int
		want                    string
	}{
		{"approved", "APPROVED", "UNSTABLE", "success", PRReady, "ready to merge"},
		{"required", "REVIEW_REQUIRED", "BLOCKED", "success", PRWaiting, "review required"},
		{"changes_requested", "CHANGES_REQUESTED", "BLOCKED", "success", PRFix, "changes requested"},
		{"approved", "APPROVED", "BLOCKED", "success", PRWaiting, "blocked"},
		{"required", "REVIEW_REQUIRED", "BLOCKED", "pending", PRWaiting, "checks running"},
	} {
		w := &WatchedPR{State: "open", Checks: "failing", Failing: names, Optional: names, RequiredChecks: c.required, Review: c.review, MergeState: c.merge, Threads: &zero}
		looked := PRInfo{State: "OPEN", MergeState: c.merge, Review: c.decision, Checks: "FAILURE", Failing: names, Optional: names, RequiredPending: c.required == "pending"}
		for from, p := range map[string]PRInfo{"watcher": watchedInfo(w), "lookup": looked} {
			g, why := p.Status()
			if g != c.group || why != c.want+note || StatusBase(why) != c.want {
				t.Errorf("%s: %d %q, want %d %q", from, g, why, c.group, c.want+note)
			}
			if p.ShortStatus() != c.want || p.OptionalNote() != "optional failing: "+strings.Join(names, ", ") {
				t.Errorf("%s: a row says both: %q %q", from, p.ShortStatus(), p.OptionalNote())
			}
			if OrderRank(g, why) != OrderRank(g, c.want) {
				t.Errorf("%s: sorts as it would without them", from)
			}
		}
	}
	mixed := PRInfo{State: "OPEN", MergeState: "BLOCKED", Checks: "FAILURE", Failing: []string{"test", "size"}, Optional: []string{"size"}}
	if g, why := mixed.Status(); g != PRFix || why != "checks failing: test, size" {
		t.Errorf("a required one failing needs you: %d %q", g, why)
	}
	if j := mixed.FailedJobs(); len(j) != 2 || j[0].Optional || !j[1].Optional {
		t.Errorf("which is which: %+v", j)
	}
	unknown := PRInfo{State: "OPEN", MergeState: "BLOCKED", Checks: "FAILURE", Failing: names}
	if g, _ := unknown.Status(); g != PRFix {
		t.Errorf("not known to be optional: needs you: %d", g)
	}
}

func TestLookupReadsWhichChecksAreRequired(t *testing.T) {
	gh := t.TempDir() + "/gh"
	os.WriteFile(gh, []byte(`#!/bin/sh
case "$*" in *"isRequired(pullRequestNumber:1)"*) ;; *) exit 1;; esac
echo '{"data":{"p0":{"pullRequest":{"number":1,"title":"t","state":"OPEN","mergeStateStatus":"BLOCKED","reviewDecision":"REVIEW_REQUIRED","commits":{"nodes":[{"commit":{"statusCheckRollup":{"state":"FAILURE","contexts":{"nodes":[{"name":"test","conclusion":"SUCCESS","isRequired":true},{"name":"lint","conclusion":"FAILURE","isRequired":false},{"context":"size","state":"FAILURE","isRequired":false}]}}}}]}}}}}'
`), 0o755)
	u := "https://github.com/o/r/pull/1"
	got, err := QueryPRs(gh, []string{u})
	if err != nil {
		t.Fatal(err)
	}
	if p := got[u]; !slices.Equal(p.Optional, []string{"lint", "size"}) || p.RequiredPending {
		t.Fatalf("optional ones read: %+v", p)
	}
	if g, why := got[u].Status(); g != PRWaiting || why != "review required; optional checks failing: lint, size" {
		t.Errorf("%d %q", g, why)
	}
}

func TestTableNamesOptionalFailures(t *testing.T) {
	p := PRInfo{State: "OPEN", Title: "a change", MergeState: "UNSTABLE", Checks: "FAILURE", Failing: []string{"DeepSource: Python", "DeepSource: Test coverage"}}
	r := PRsReport{PRs: []PRRow{{PR: "https://github.com/o/r/pull/1", Info: p}}}
	for _, width := range []int{40, 140} {
		out := strings.Join(strings.Fields(colours.ReplaceAllString(r.Table(width), "")), " ")
		if !strings.Contains(out, "ready to merge") || !strings.Contains(out, "optional failing: DeepSource: Python, DeepSource: Test coverage") {
			t.Errorf("%d columns: %s", width, out)
		}
	}
}
