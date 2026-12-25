package tui

import (
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// The list and background preview share immutable expressions. Keep the
// current and previous edits so a finishing preview doesn't evict the list.
type searchPattern struct {
	raw string
	re  *regexp.Regexp
	err error
}

var recentPatterns struct {
	sync.Mutex
	entries [2]*searchPattern
}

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
	re, err := regexp.Compile("(?i)" + raw)
	p := &searchPattern{raw, re, err}
	recentPatterns.entries[1] = recentPatterns.entries[0]
	recentPatterns.entries[0] = p
	return p
}

func (p *searchPattern) matches(s string) bool {
	if p.re == nil || s == "" {
		return false
	}
	// Avoid collecting every occurrence
	// when looking for the first hit in a long message.
	loc := p.re.FindStringIndex(s)
	if loc == nil {
		return false
	}
	if loc[1] > loc[0] {
		return true
	}
	for _, loc := range p.re.FindAllStringIndex(s, -1) {
		if loc[1] > loc[0] {
			return true
		}
	}
	return false
}

func (p *searchPattern) matchItem(it *listItem, name string) bool {
	c := it.conv
	it.rank = 0
	if p.matches(c.Title) || p.matches(name) {
		return true
	}
	it.rank = 1
	if p.matches(c.SessionID) || p.matches(c.Kind) || p.matches(c.Cwd) || p.matches(transcript.FormatTimestamp(c.FirstTimestamp)) || p.matches(transcript.FormatTimestamp(c.LastTimestamp)) {
		return true
	}
	for _, msg := range c.Messages {
		if p.matches(transcript.StripArtifactNotice(msg.Text)) {
			return true
		}
	}
	return false
}

func (p *searchPattern) highlight(s string) string {
	if p.re == nil {
		return s
	}
	var b strings.Builder
	last := 0
	for _, loc := range p.re.FindAllStringIndex(s, -1) {
		if loc[0] == loc[1] {
			continue
		}
		b.WriteString(s[last:loc[0]])
		b.WriteString("\033[43;30m")
		b.WriteString(s[loc[0]:loc[1]])
		b.WriteString("\033[49;39m")
		last = loc[1]
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

// sessionQuery removes recognised filters without folding case or
// normalising spaces inside the expression. Keep each free run verbatim.
func sessionQuery(raw string) transcript.Query {
	var q transcript.Query
	start, end := -1, 0
	for _, word := range strings.Fields(raw) {
		i := end + strings.Index(raw[end:], word)
		if strings.Contains(word, ":") {
			token := transcript.ParseQuery(word)
			if len(token.Words) == 0 {
				if start >= 0 {
					q.Words = append(q.Words, raw[start:end])
					start = -1
				}
				q.Filters = append(q.Filters, token.Filters...)
				end = i + len(word)
				continue
			}
		}
		if start < 0 {
			start = i
		}
		end = i + len(word)
	}
	if start >= 0 {
		q.Words = append(q.Words, raw[start:end])
	}
	return q
}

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
	if words := strings.Fields(q.Free()); !unknown && len(words) > 1 && regexp.QuoteMeta(q.Free()) == q.Free() {
		add("\033[90m", "Words are looked for side by side, as typed. To allow anything between them on a line, search for "+strings.Join(words, ".*"))
	}
	add("\033[90m", keyEsc+" clears the search.")
	return out[:min(len(out), max(h, 0))]
}
