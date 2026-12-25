package tui

import (
	"slices"
	"strings"
	"sync"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// searchPattern is a search's free words as patternFor read them. The list
// and background preview share immutable ones; the current and previous edits
// are kept so a finishing preview doesn't evict the list's.
type searchPattern struct {
	raw string
	s   *transcript.Search // nil when err is set, or for no words
	err error
}

var recentPatterns struct {
	sync.Mutex
	entries [2]*searchPattern
}

// apartMark before a query's free words (freeQuery) has them read as
// Search.Apart: no message has them all, so conversations with them in
// different messages are listed. In the query itself, so whatever is kept by
// query (hits, previews) is kept apart too.
const apartMark = "\x00"

func patternFor(raw string) *searchPattern {
	if raw == "" {
		return nil
	}
	recentPatterns.Lock()
	defer recentPatterns.Unlock()
	for _, p := range recentPatterns.entries {
		if p != nil && p.raw == raw {
			return p
		}
	}
	free, apart := strings.CutPrefix(raw, apartMark)
	s, err := transcript.ParseSearch(free)
	if apart && s != nil {
		if a := s.Apart(); a != nil {
			s = a
		}
	}
	p := &searchPattern{raw, s, err}
	recentPatterns.entries[1] = recentPatterns.entries[0]
	recentPatterns.entries[0] = p
	return p
}

func (p *searchPattern) matches(s string) bool { return p.s != nil && s != "" && p.s.Match(s) }

// named reports whether a session's name matches.
func (p *searchPattern) exact(name string) bool { return p.s != nil && p.s.ExactName(name) }
func (p *searchPattern) named(name string) bool { return p.s != nil && p.s.MatchName(name) }

// matchItem applies the words to it, whose running session is called name,
// and sets its rank.
func (p *searchPattern) matchItem(it *listItem, name string) bool {
	it.rank = 2
	if p.s == nil {
		return p.err == nil // a lone quote: nothing to look for yet
	}
	lower := it.searchLower
	if lower == "" && !p.s.Pattern() { // not from buildItems (e.g. tests)
		lower = transcript.SearchLowerOf(it.conv)
	}
	rank, ok := p.s.MatchSession(it.conv, lower, name)
	it.rank = rank
	return ok
}

func (p *searchPattern) highlight(s string) string {
	if p.s == nil {
		return s
	}
	spans := p.s.Spans(s)
	if len(spans) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, loc := range spans {
		b.WriteString(s[last:loc[0]])
		b.WriteString("\033[43;30m")
		b.WriteString(s[loc[0]:loc[1]])
		b.WriteString("\033[49;39m")
		last = loc[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

// sessionQuery is the search split into filters and free words as typed.
func sessionQuery(raw string) transcript.Query { return transcript.SplitQuery(raw) }

// noMatchLines is what the preview's place says, h rows at most, when the
// search leaves the list empty: that nothing matches, and why a search that
// looks right may not. Nothing while the pattern is invalid (the search row
// says so) or no session is loaded.
func (m model) noMatchLines(width, h int) []string {
	raw := strings.TrimSpace(m.searchQuery())
	q := sessionQuery(raw)
	if p := patternFor(q.Free()); raw == "" || len(m.items) == 0 || p != nil && p.err != nil {
		return nil
	}
	var out []string
	add := func(style, text string) {
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, wrapIndent("  ", style, text, max(width-2, 1))...)
	}
	add("\033[1m", "Nothing matches "+raw)
	unknown := false
	for _, w := range strings.Fields(strings.ToLower(raw)) {
		key, value, ok := strings.Cut(strings.TrimPrefix(w, "-"), ":")
		if !ok || value == "" || !slices.Contains(transcript.FilterKeys, key) || len(transcript.ParseQuery(w).Words) == 0 {
			continue
		}
		unknown = true
		takes := strings.Join(transcript.FilterValues(key), ", ")
		if key == transcript.FilterAge {
			takes = "a time, such as <1d or >2w"
		}
		add("\033[90m", w+" isn't a filter, so it was looked for as text. "+key+": takes "+takes+".")
	}
	if p := patternFor(q.Free()); !unknown && p != nil && p.s != nil {
		switch {
		case p.s.Pattern():
			add("\033[90m", "Its symbols make it a pattern (a Go regular expression). To look for them as typed, put it in quotes.")
		case strings.Contains(raw, `"`):
			add("\033[90m", "What is in quotes is looked for exactly as written. Without them, the words can be anywhere in a conversation.")
		default:
			add("\033[90m", "Each word is looked for from its start: repo finds report, port doesn't.")
		}
	}
	add("\033[90m", keyEsc+" clears the search.")
	return out[:min(len(out), max(h, 0))]
}
