package transcript

import (
	"slices"
	"testing"
	"time"
)

func TestParseQuery(t *testing.T) {
	for _, tc := range []struct {
		in      string
		words   []string
		filters []Filter
	}{
		{"fix login", []string{"fix", "login"}, nil},
		{"is:busy", nil, []Filter{{Key: "is", Value: "busy"}}},
		{"Fix IS:Busy login", []string{"fix", "login"}, []Filter{{Key: "is", Value: "busy"}}},
		{"-is:closed pr:failing", nil, []Filter{{Key: "is", Value: "closed", Neg: true}, {Key: "pr", Value: "failing"}}},
		{"in:agentic-utils kind:codex", nil, []Filter{{Key: "in", Value: "agentic-utils"}, {Key: "kind", Value: "codex"}}},
		{"age:<1d", nil, []Filter{{Key: "age", Value: "<1d", Age: 24 * time.Hour}}},
		{"age:>2w", nil, []Filter{{Key: "age", Value: ">2w", Age: 14 * 24 * time.Hour, Older: true}}},
		{"age:12h", nil, []Filter{{Key: "age", Value: "12h", Age: 12 * time.Hour}}},
		// Not filters: unknown keys, unknown values, bad ages, a bare minus.
		{"re:fix is:wai age:1x age:<d -foo", []string{"re:fix", "is:wai", "age:1x", "age:<d", "-foo"}, nil},
		// A key with no value yet is neither a word nor a filter.
		{"login is:", []string{"login"}, nil},
		{"-pr:", nil, nil},
	} {
		q := ParseQuery(tc.in)
		if !slices.Equal(q.Words, tc.words) || !slices.Equal(q.Filters, tc.filters) {
			t.Errorf("ParseQuery(%q) = %q %+v, want %q %+v", tc.in, q.Words, q.Filters, tc.words, tc.filters)
		}
	}
	if !ParseQuery("is:").Empty() || ParseQuery("is:busy").Empty() {
		t.Error("a bare key is an empty query; a filter isn't")
	}
	if got := ParseQuery("is:busy fix  login").Free(); got != "fix login" {
		t.Errorf("Free = %q", got)
	}
}

func TestQueryNarrows(t *testing.T) {
	for _, tc := range []struct {
		prev, next string
		want       bool
	}{
		{"fix", "fix login", true},
		{"fi", "fix", true},
		{"is:busy", "is:busy fix", true},
		{"fix", "fix is:busy", true},
		{"is:busy fix", "is:busy", false}, // fewer words: wider
		{"is:busy", "is:idle", false},     // a filter changed value
		{"age:<1d", "age:<10d", false},    // and widened
		{"is:busy", "-is:busy", false},
		{"is:wai", "is:waiting", false}, // the free word became a filter
		{"is:busy pr:ready", "pr:ready", false},
	} {
		if got := ParseQuery(tc.next).Narrows(ParseQuery(tc.prev)); got != tc.want {
			t.Errorf("%q after %q: Narrows = %v, want %v", tc.next, tc.prev, got, tc.want)
		}
	}
}

func TestPendingFilter(t *testing.T) {
	for _, tc := range []struct {
		in, key string
		first   string
		n       int
	}{
		{"is:", "is", "waiting", len(FilterValues("is"))},
		{"login -is:", "is", "waiting", len(FilterValues("is"))},
		{"pr:re", "pr", "ready", 1},
		{"kind:c", "kind", "claude", 2},
		{"is:busy", "", "", 0}, // complete: nothing left to offer
		{"is: ", "", "", 0},    // the word is over
		{"in:", "", "", 0},     // free-form
		{"is:zzz", "", "", 0},  // nothing starts so
		{"login", "", "", 0},   // no key
		{"", "", "", 0},
	} {
		key, values := PendingFilter(tc.in)
		if key != tc.key || len(values) != tc.n || tc.n > 0 && values[0] != tc.first {
			t.Errorf("PendingFilter(%q) = %q %q, want %q with %d starting %q", tc.in, key, values, tc.key, tc.n, tc.first)
		}
	}
}

func TestFilterMatchConv(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	repo := Conversation{Cwd: "/home/u/code/agentic-utils/ccs/.claude/worktrees/x", LastTimestamp: "2026-12-14T06:00:00Z"}
	old := Conversation{Cwd: "/home/u/notes", Kind: KindCodex, CodexExec: true, LastTimestamp: "2026-11-01T06:00:00Z"}
	for _, tc := range []struct {
		filter string
		c      Conversation
		want   bool
	}{
		{"in:ccs", repo, true},
		{"in:utils", repo, true},      // a word after a dash
		{"in:worktrees", repo, false}, // the worktree counts as its repo
		{"in:otes", old, false},       // word starts only
		{"-in:notes", old, false},
		{"age:<1d", repo, true},
		{"age:<1d", old, false},
		{"age:>7d", old, true},
		{"age:>7d", repo, false},
		{"age:<5h", repo, false},
		{"kind:claude", repo, true},
		{"kind:codex", old, true},
		{"-kind:codex", old, false},
		{"is:headless", old, true},
		{"is:headless", repo, false},
		{"-is:headless", repo, true},
	} {
		f := ParseQuery(tc.filter).Filters[0]
		got, known := f.MatchConv(tc.c, now)
		if !known || got != tc.want {
			t.Errorf("%s on %s: %v (known %v), want %v", tc.filter, tc.c.Cwd, got, known, tc.want)
		}
	}
	for _, s := range []string{"is:busy", "pr:any", "is:pinned"} {
		if _, known := ParseQuery(s).Filters[0].MatchConv(repo, now); known {
			t.Errorf("%s needs the list's state", s)
		}
	}
}
