package decisions

import (
	"regexp"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// Entry is a decision with its search text: everything it says, lower case.
type Entry struct {
	Decision
	lower string
}

// Index is ds ready to search, in the same order. Building it reads every
// text, so callers keep it until Stamp changes.
func Index(ds []Decision) []Entry {
	out := make([]Entry, len(ds))
	for i, d := range ds {
		parts := []string{d.Title, d.Subject, d.Context, d.Question, d.Other, d.Why, d.Session, d.Repo(), d.Agent, d.Link, d.ID}
		for _, o := range d.Options {
			parts = append(parts, o.Label, o.Description)
		}
		out[i] = Entry{d, strings.ToLower(strings.Join(parts, "\n"))}
	}
	return out
}

// goAhead is how an answer that only lets a step go on starts.
var goAhead = regexp.MustCompile(`(?i)^(?:yes|ok|go|approve|merge|post|send|proceed|do it|confirm|publish|apply|deploy|release|push|close|delete it|resume|continue|start)\b`)

// GoAhead: the user only let a step go on ("Merge now"): one option picked
// as it was offered, nothing written, its label short and starting with such
// a word. Worked out when shown, never kept, so the rule can change.
func (d Decision) GoAhead() bool {
	c := d.Chosen()
	return d.By == ByUser && d.Other == "" && d.Why == "" && len(c) == 1 &&
		len(strings.Fields(c[0])) <= 5 && goAhead.MatchString(c[0])
}

// Query is a parsed decisions search: free words, the session search's own
// in:, age: and kind: filters, and by:, session: and is:goahead.
type Query struct {
	words    []string
	filters  []transcript.Filter
	by       []match
	session  []match
	goAheads []match
}

type match struct {
	value string
	neg   bool
}

// byValues are the words by: takes, and who each means.
var byValues = map[string]string{"you": ByUser, "me": ByUser, "user": ByUser, "agents": ByAgent, "agent": ByAgent}

// ParseQuery splits a search into its words and filters. As in the session
// search, a word that isn't a known filter with a valid value is a word to
// look for, and a filter with no value yet is neither.
func ParseQuery(s string) Query {
	var q Query
	for _, w := range strings.Fields(strings.ToLower(s)) {
		bare, neg := strings.CutPrefix(w, "-")
		switch key, value, ok := strings.Cut(bare, ":"); {
		case !ok:
		case (key == "by" || key == "session") && value == "":
			continue
		case key == "session":
			q.session = append(q.session, match{value, neg})
			continue
		case key == "is" && value == "goahead":
			q.goAheads = append(q.goAheads, match{"", neg})
			continue
		case key == "by" && byValues[value] != "":
			q.by = append(q.by, match{byValues[value], neg})
			continue
		}
		one := transcript.ParseQuery(w)
		for _, f := range one.Filters {
			switch f.Key {
			case transcript.FilterIn, transcript.FilterAge, transcript.FilterKind:
				q.filters = append(q.filters, f)
			default: // is: and pr: are a session's
				q.words = append(q.words, w)
			}
		}
		q.words = append(q.words, one.Words...)
	}
	return q
}

// Matches: e has every word of q, each starting a word anywhere in it, and
// passes its filters.
func (q Query) Matches(e Entry, now time.Time) bool {
	for _, b := range q.by {
		if (e.By == b.value) == b.neg {
			return false
		}
	}
	for _, s := range q.session {
		name := strings.ToLower(e.Session)
		if (transcript.ContainsAll(name, []string{s.value}) || s.value == strings.ToLower(e.SessionID)) == s.neg {
			return false
		}
	}
	for _, g := range q.goAheads {
		if e.GoAhead() == g.neg {
			return false
		}
	}
	for _, f := range q.filters {
		// The same rules as for a session: its folder, its time, its agent.
		c := transcript.Conversation{Cwd: e.Cwd, LastTimestamp: e.At.UTC().Format(time.RFC3339), Kind: e.Agent}
		if ok, _ := f.MatchConv(c, now); !ok {
			return false
		}
	}
	return transcript.ContainsAll(e.lower, q.words)
}

// By is q kept to who's decisions (ByUser, ByAgent; "" for everyone's).
func (q Query) By(who string) Query {
	if who != "" {
		q.by = append(q.by[:len(q.by):len(q.by)], match{who, false})
	}
	return q
}

// Words are q's free words, for highlighting.
func (q Query) Words() []string { return q.words }

// Search is the entries q matches, in the order given, and how many
// go-aheads it left out: they'd bury the real choices, so they show only for a
// search with a word in it, or is:goahead.
func Search(all []Entry, q Query, now time.Time) (found []Entry, goAheads int) {
	hide := len(q.words)+len(q.goAheads) == 0
	for _, e := range all {
		switch {
		case !q.Matches(e, now):
		case hide && e.GoAhead():
			goAheads++
		default:
			found = append(found, e)
		}
	}
	return found, goAheads
}
