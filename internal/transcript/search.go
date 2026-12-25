package transcript

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// The free words of a search (what filters.go leaves), read by one rule for
// the list, HITS, highlighting, the preview and ccs mcp: plain words, all of
// them in any order, each from the start of a word; "in quotes", exactly as
// written; and, only when it has a pattern symbol (patternSigns), one Go
// regular expression. docs/internals/search.md has the rule in full.

// Search is a parsed search: words or a pattern.
type Search struct {
	terms []searchTerm   // nil for a pattern
	re    *regexp.Regexp // nil for words
	apart bool           // Apart: the words may be in different messages
	whole string         // the words as a name reads (nameWords), "" for a pattern
}

// searchTerm is one word, or one quoted phrase.
type searchTerm struct {
	lower  string
	phrase bool
	re     *regexp.Regexp // it, whatever its case, a phrase's spaces matching any
}

// patternSigns are the signs that a search is a regular expression. Ordinary
// text must not have one: main.go, foo(), arr[0], C++, why?, $HOME, a || b
// and ^X (a key) are words.
var patternSigns = regexp.MustCompile(strings.Join([]string{
	`\.[*+]`,                         // .* .+
	`(?:^|[^|])\|(?:[^|]|$)`,         // a|b
	`\(\?[imsUP<:-]`,                 // (?-i) (?:
	`\[[^\]]+\](?:[*+{]|\?\S)`,       // [a-z]+
	`\[\^?[A-Za-z0-9]-[A-Za-z0-9]`,   // [a-z]
	`\([^()]+\)(?:[*+{]|\?\S)`,       // (ab)+ (the )?cat
	`\\[bBdDwWsSAz.()\[\]{}|*+?^$/]`, // \b \.
	`^\^[^\s]{2}`,                    // ^build
	`[\pL)\]]\$$`,                    // test$
}, "|"))

// searchToken is one word of a search as typed, or a quoted phrase.
type searchToken struct {
	start, end int
	text       string // without its quotes
	quoted     bool
}

// searchTokens splits s at spaces, keeping what is in double quotes
// together. A quote inside a word is part of it, and one never closed runs to
// the end, as it is while being typed.
func searchTokens(s string) []searchToken {
	var out []searchToken
	for i := 0; i < len(s); {
		if n := len(s[i:]) - len(strings.TrimLeftFunc(s[i:], unicode.IsSpace)); n > 0 {
			i += n
			continue
		}
		if s[i] == '"' {
			end, text := len(s), s[i+1:]
			if n := strings.IndexByte(text, '"'); n >= 0 {
				end, text = i+1+n+1, text[:n]
			}
			out = append(out, searchToken{i, end, strings.TrimSpace(text), true})
			i = end
			continue
		}
		end := len(s)
		if n := strings.IndexFunc(s[i:], unicode.IsSpace); n >= 0 {
			end = i + n
		}
		out = append(out, searchToken{i, end, s[i:end], false})
		i = end
	}
	return out
}

// SplitQuery is ParseQuery keeping the free words as typed, case and spaces
// included, each run of them one of Words: ParseSearch reads them. A filter
// in quotes is text.
func SplitQuery(raw string) Query {
	var q Query
	start, end := -1, 0
	flush := func() {
		if start >= 0 {
			q.Words = append(q.Words, raw[start:end])
			start = -1
		}
	}
	for _, t := range searchTokens(raw) {
		if !t.quoted && strings.Contains(t.text, ":") {
			if f := ParseQuery(t.text); len(f.Words) == 0 {
				flush()
				q.Filters = append(q.Filters, f.Filters...)
				end = t.end
				continue
			}
		}
		if start < 0 {
			start = t.start
		}
		end = t.end
	}
	flush()
	return q
}

// ParseSearch reads the free words of a search: nil for none, an error for a
// pattern that doesn't compile.
func ParseSearch(free string) (*Search, error) {
	var plain []string
	s := &Search{}
	for _, t := range searchTokens(free) {
		if !t.quoted {
			plain = append(plain, t.text)
		}
		if t.text == "" {
			continue
		}
		words := strings.Fields(t.text)
		for i, w := range words {
			words[i] = regexp.QuoteMeta(w)
		}
		s.terms = append(s.terms, searchTerm{strings.ToLower(strings.Join(strings.Fields(t.text), " ")), t.quoted, regexp.MustCompile("(?i)" + strings.Join(words, `\s+`))})
	}
	if patternSigns.MatchString(strings.Join(plain, " ")) {
		re, err := regexp.Compile("(?i)" + free)
		if err != nil {
			return nil, err
		}
		return &Search{re: re}, nil
	}
	if len(s.terms) == 0 {
		return nil, nil
	}
	var whole []string
	for _, t := range s.terms {
		whole = append(whole, t.lower)
	}
	s.whole = nameWords(strings.Join(whole, " "))
	return s, nil
}

// Pattern: s is a regular expression, not words.
func (s *Search) Pattern() bool { return s.re != nil }

// Apart is s with its words anywhere in a conversation rather than all in one
// message, for when no message has them all; nil when that is no different.
// Match then takes a message with any of them.
func (s *Search) Apart() *Search {
	if s.Pattern() || len(s.terms) < 2 {
		return nil
	}
	return &Search{terms: s.terms, apart: true, whole: s.whole}
}

// in reports whether t is in lower, which is lower-cased.
func (t searchTerm) in(lower string) bool {
	if !t.phrase {
		return wordStartIndex(lower, t.lower, 0) >= 0
	}
	return strings.Contains(lower, t.lower) || strings.Contains(t.lower, " ") && t.re.MatchString(lower)
}

// Match reports whether one message (or any one text) matches.
func (s *Search) Match(text string) bool {
	if s.Pattern() {
		// Avoid collecting every occurrence when looking for the first one
		// in a long message. One that matches nothing (^, a|) doesn't count.
		loc := s.re.FindStringIndex(text)
		return loc != nil && (loc[1] > loc[0] || len(s.Spans(text)) > 0)
	}
	lower := strings.ToLower(text)
	if s.apart {
		return slices.ContainsFunc(s.terms, func(t searchTerm) bool { return t.in(lower) })
	}
	return !slices.ContainsFunc(s.terms, func(t searchTerm) bool { return !t.in(lower) })
}

// MatchName reports whether a session's name matches: a name hit, which ranks
// first. Its dashes also read as spaces.
func (s *Search) MatchName(name string) bool {
	if name == "" {
		return false
	}
	if s.Pattern() {
		return s.Match(name)
	}
	lower, words := strings.ToLower(name), nameWords(name)
	return !slices.ContainsFunc(s.terms, func(t searchTerm) bool { return !t.in(lower) && !t.in(words) })
}

// RankExact is the rank of a session whose whole name is the search: it goes
// above every other, running or not.
const RankExact = -1

// ExactName reports whether name is the whole search, whatever its case, its
// dashes also reading as spaces.
func (s *Search) ExactName(name string) bool {
	return s.whole != "" && nameWords(strings.TrimSpace(name)) == s.whole
}

// MatchSession reports whether c matches, and its rank: RankExact its title or
// name is the search, 0 its title or name
// (the running session's own) does, 1 the words are together as a phrase, 2
// the rest. lower is c's SearchLower.
func (s *Search) MatchSession(c Conversation, lower, name string) (rank int, ok bool) {
	if s.ExactName(c.Title) || s.ExactName(name) {
		return RankExact, true
	}
	if s.MatchName(c.Title) || s.MatchName(name) {
		return 0, true
	}
	if s.Pattern() {
		if slices.ContainsFunc([]string{c.SessionID, c.Kind, c.Cwd, FormatTimestamp(c.FirstTimestamp), FormatTimestamp(c.LastTimestamp)}, s.Match) {
			return 1, true
		}
		return 1, slices.ContainsFunc(c.Messages, func(m Message) bool { return s.Match(StripArtifactNotice(m.Text)) })
	}
	words := nameWords(name)
	terms := make([]string, len(s.terms))
	for i, t := range s.terms {
		if !t.in(lower) && !(s.apart && t.in(words)) { // fast reject: some word appears nowhere
			return 0, false
		}
		terms[i] = t.lower
	}
	if s.apart || len(terms) == 1 {
		return 2, true
	}
	for part := range strings.SplitSeq(lower, SearchSep) {
		if !slices.ContainsFunc(s.terms, func(t searchTerm) bool { return !t.in(part) }) {
			if hasPhrase(lower, terms) {
				return 1, true
			}
			return 2, true
		}
	}
	return 0, false
}

// Spans are the parts of text to highlight, in order, none touching another.
func (s *Search) Spans(text string) [][]int {
	var out [][]int
	if s.Pattern() {
		for _, loc := range s.re.FindAllStringIndex(text, -1) {
			if loc[1] > loc[0] {
				out = append(out, loc)
			}
		}
		return out
	}
	for _, t := range s.terms {
		for _, loc := range t.re.FindAllStringIndex(text, -1) {
			if t.phrase || startsWord(text, loc[0]) {
				out = append(out, loc)
			}
		}
	}
	slices.SortFunc(out, func(a, b []int) int { return a[0] - b[0] })
	merged := out[:0]
	for _, loc := range out {
		if n := len(merged); n > 0 && loc[0] <= merged[n-1][1] {
			merged[n-1][1] = max(merged[n-1][1], loc[1])
			continue
		}
		merged = append(merged, loc)
	}
	return merged
}
