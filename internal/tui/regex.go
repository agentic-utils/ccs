package tui

import (
	"regexp"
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
