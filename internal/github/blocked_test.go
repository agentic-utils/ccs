package github

import "testing"

func TestApprovedMergeState(t *testing.T) {
	p := WatchedPR{State: "open", Review: "approved", Checks: "success", Threads: new(int)}
	for _, tc := range []struct {
		state string
		group int
		why   string
	}{
		{"BLOCKED", PRWaiting, "blocked"},
		{"CLEAN", PRReady, "ready to merge"},
		{"BEHIND", PRFix, "behind its base"},
		{"DIRTY", PRFix, "conflicts"},
		{"UNKNOWN", PRReady, "ready to merge"},
		{"", PRReady, "ready to merge"},
	} {
		p.MergeState = tc.state
		if g, w := p.status(); g != tc.group || w != tc.why || p.ready() != (tc.group == PRReady) {
			t.Errorf("%q: group %d, %s, ready %v", tc.state, g, w, p.ready())
		}
	}
}
