package transcript

import (
	"slices"
	"strconv"
	"strings"
	"time"
)

// Search filters: GitHub-style key:value words mixed with free text in the
// list's search and search_sessions. ParseQuery splits them from the free
// words, so HITS, highlighting and the preview's matches see only the free
// words. A word that isn't a known key with a valid value stays free text,
// so "is:wai" while it's being typed, "re:fix" or "-foo" search as before.

// Filter keys.
const (
	FilterIs   = "is"
	FilterPR   = "pr"
	FilterIn   = "in"
	FilterAge  = "age"
	FilterKind = "kind"
)

// FilterKeys are the keys in the order help lists them.
var FilterKeys = []string{FilterIs, FilterPR, FilterIn, FilterAge, FilterKind}

// filterValues are the values each key with a fixed set takes.
var filterValues = map[string][]string{
	FilterIs:   {"waiting", "asked", "busy", "done", "idle", "live", "closed", "pinned", "snoozed", "settled", "headless", "unread"},
	FilterPR:   {"any", "ready", "failing", "open", "merged"},
	FilterKind: {"claude", "codex", "agy", "subagent"},
}

// FilterValues are the values key takes, nil for a free-form one (in:, age:).
func FilterValues(key string) []string { return filterValues[key] }

// Filter is one key:value word. For age: Age is the duration and Older says
// ">" (longer ago than Age) rather than "<" (within Age).
type Filter struct {
	Key, Value string
	Neg        bool // written -key:value
	Age        time.Duration
	Older      bool
}

// Query is a parsed search: the free words (lowercase) and the filters.
type Query struct {
	Words   []string
	Filters []Filter
}

// Empty is a query with nothing in it.
func (q Query) Empty() bool { return len(q.Words) == 0 && len(q.Filters) == 0 }

// Free is the free words as one string, for the hit count, highlighting and
// the preview's matches.
func (q Query) Free() string { return strings.Join(q.Words, " ") }

// Has reports whether q has the filter key:value, not negated.
func (q Query) Has(key, value string) bool {
	return slices.ContainsFunc(q.Filters, func(f Filter) bool { return f.Key == key && f.Value == value && !f.Neg })
}

// Narrows reports whether every session matching q also matched prev, so
// the list can filter prev's results instead of every session: prev's free
// words lead q's (a word typed further starts fewer words) and every
// filter of prev's is one of q's. A filter changing value (age:<1d to
// age:<10d widens) or going away fails it.
func (q Query) Narrows(prev Query) bool {
	if !strings.HasPrefix(q.Free(), prev.Free()) {
		return false
	}
	for _, f := range prev.Filters {
		if !slices.Contains(q.Filters, f) {
			return false
		}
	}
	return true
}

// ParseQuery splits a search into free words and filters. "is:" with
// nothing after it (being typed, see PendingFilter) is neither.
func ParseQuery(s string) Query {
	var q Query
	for _, w := range strings.Fields(strings.ToLower(s)) {
		if f, ok := parseFilter(w); ok {
			q.Filters = append(q.Filters, f)
			continue
		}
		if key, ok := strings.CutSuffix(strings.TrimPrefix(w, "-"), ":"); ok && slices.Contains(FilterKeys, key) {
			continue // a key with no value yet
		}
		q.Words = append(q.Words, w)
	}
	return q
}

// parseFilter reads one lowercase word as a filter.
func parseFilter(w string) (Filter, bool) {
	var f Filter
	if rest, ok := strings.CutPrefix(w, "-"); ok {
		f.Neg, w = true, rest
	}
	key, value, ok := strings.Cut(w, ":")
	if !ok || value == "" || !slices.Contains(FilterKeys, key) {
		return f, false
	}
	f.Key, f.Value = key, value
	switch key {
	case FilterIn:
		return f, true
	case FilterAge:
		d, older, ok := parseAge(value)
		f.Age, f.Older = d, older
		return f, ok
	}
	return f, slices.Contains(filterValues[key], value)
}

// parseAge reads "<1d", ">7d", "12h", "2w": a number of hours, days or
// weeks, within it ("<", the default) or longer ago (">").
func parseAge(v string) (time.Duration, bool, bool) {
	older := false
	switch {
	case strings.HasPrefix(v, ">"):
		older, v = true, v[1:]
	case strings.HasPrefix(v, "<"):
		v = v[1:]
	}
	if len(v) < 2 {
		return 0, false, false
	}
	n, err := strconv.Atoi(v[:len(v)-1])
	if err != nil || n <= 0 {
		return 0, false, false
	}
	unit := map[byte]time.Duration{'h': time.Hour, 'd': 24 * time.Hour, 'w': 7 * 24 * time.Hour}[v[len(v)-1]]
	if unit == 0 {
		return 0, false, false
	}
	return time.Duration(n) * unit, older, true
}

// PendingFilter is the key of the search's last word when it is a key with a
// fixed set of values and a value still being typed ("is:", "-pr:re"), and
// the values that start with what's typed, for the search row's hints.
func PendingFilter(s string) (key string, values []string) {
	if s == "" || strings.HasSuffix(s, " ") {
		return "", nil
	}
	fields := strings.Fields(strings.ToLower(s))
	if len(fields) == 0 {
		return "", nil
	}
	key, typed, ok := strings.Cut(strings.TrimPrefix(fields[len(fields)-1], "-"), ":")
	if !ok {
		return "", nil
	}
	for _, v := range filterValues[key] {
		if strings.HasPrefix(v, typed) && v != typed {
			values = append(values, v)
		}
	}
	if len(values) == 0 {
		return "", nil
	}
	return key, values
}

// GroupFolder is the folder a session is grouped under: its working
// directory, with a worktree under .claude/worktrees counted as its repo.
func GroupFolder(cwd string) string {
	if i := strings.Index(cwd, "/.claude/worktrees/"); i >= 0 {
		return cwd[:i]
	}
	return cwd
}

// KindName is c's agent for kind: claude, codex, agy or subagent.
func KindName(c Conversation) string {
	if c.Kind == "" {
		return "claude"
	}
	return c.Kind
}

// MatchConv applies a filter that needs only the conversation (in:, age:,
// kind:, is:headless). known is false for one that needs more (a session's
// state, pins, PRs), which the caller decides.
func (f Filter) MatchConv(c Conversation, now time.Time) (match, known bool) {
	switch {
	case f.Key == FilterIn:
		match = wordStartIndex(strings.ToLower(GroupFolder(c.Cwd)), f.Value, 0) >= 0
	case f.Key == FilterAge:
		t, err := time.Parse(time.RFC3339, c.LastTimestamp)
		if err != nil {
			match = false
		} else if f.Older {
			match = now.Sub(t) > f.Age
		} else {
			match = now.Sub(t) < f.Age
		}
	case f.Key == FilterKind:
		match = KindName(c) == f.Value
	case f.Key == FilterIs && f.Value == "headless":
		match = c.Headless()
	default:
		return false, false
	}
	return match != f.Neg, true
}
