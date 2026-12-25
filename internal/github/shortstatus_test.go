package github

import (
	"testing"
	"unicode/utf8"
)

func TestShortStatus(t *testing.T) {
	threads := func(n int) *int { return &n }
	pr := func(n string) string { return "https://github.com/example/" + n }
	for _, c := range []struct {
		p    PRInfo
		want string
	}{
		{PRInfo{State: "OPEN", Checks: "FAILURE", Failing: []string{"lint"}}, "lint failing"},
		{PRInfo{State: "OPEN", Checks: "FAILURE", Failing: []string{"integration tests: north"}}, "1 check failing"},
		{PRInfo{State: "OPEN", Checks: "FAILURE", Failing: []string{"a", "b", "c", "d"}}, "4 checks failing"},
		{PRInfo{State: "OPEN", Checks: "FAILURE"}, "checks failing"},
		{PRInfo{State: "OPEN", MergeState: "UNSTABLE", Failing: []string{"preview"}}, "1 optional failing"},
		{PRInfo{State: "OPEN", Watched: &WatchedPR{Checks: "failing", Failing: []string{"a", "b"}}}, "2 checks failing"},
		{PRInfo{State: "OPEN", Unresolved: 3, Unanswered: 1}, "1 unanswered thread"},
		{PRInfo{State: "OPEN", Unresolved: 2, Unanswered: 2}, "2 unanswered threads"},
		{PRInfo{State: "OPEN", Unresolved: 1}, "1 thread answered"},
		{PRInfo{State: "OPEN", Unresolved: 3}, "3 threads answered"},
		{PRInfo{State: "OPEN", Watched: &WatchedPR{Threads: threads(4), Unanswered: map[string]int64{"t": 1}}}, "1 unanswered thread"},
		{PRInfo{State: "OPEN", ThreadsUnread: true}, "over 100 threads"},
		{PRInfo{State: "OPEN", BlockedBy: []string{pr("shed/pull/7")}}, "after shed#7"},
		{PRInfo{State: "OPEN", BlockedBy: []string{pr("a-repository-with-a-long-name/pull/7")}}, "blocked"},
		{PRInfo{State: "OPEN", BlockedBy: []string{pr("shed/pull/7"), pr("shed/pull/8")}}, "blocked"},
		{PRInfo{State: "OPEN", BlockedBy: []string{pr("shed/pull/7")}, ClosedAfter: []string{pr("shed/pull/7")}}, "waits on a closed PR"},
		{PRInfo{State: "OPEN", BlockedBy: []string{pr("shed/pull/7")}, Watched: &WatchedPR{AutoMerge: true}}, "auto-merge too soon"},
		{PRInfo{State: "OPEN", MergeState: "UNSTABLE", Checks: "PENDING"}, "ready to merge"},
		{PRInfo{State: "OPEN", MergeState: "BLOCKED", StaleApproval: true}, "approval outdated"},
		{PRInfo{State: "OPEN", MergeState: "UNKNOWN"}, "GitHub is checking"},
		{PRInfo{State: "OPEN", MergeState: "DIRTY"}, "conflicts"},
		{PRInfo{State: "OPEN", Draft: true}, "draft"},
		{PRInfo{State: "GONE"}, "not found"},
		{PRInfo{State: "MERGED"}, "merged"},
		{PRInfo{}, "checking…"},
	} {
		got := c.p.ShortStatus()
		if got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
		if utf8.RuneCountInString(got) > shortStatusMax {
			t.Errorf("%q is over %d columns", got, shortStatusMax)
		}
	}
}
