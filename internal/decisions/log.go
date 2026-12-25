package decisions

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// What an agent may write when it logs a choice of its own, in characters.
// Over is refused, never cut, so it says so in fewer words itself.
const (
	logTextMax  = 600 // context, why
	logLabelMax = 120
	logDescMax  = 300
	logOptsMax  = 10
	linkMax     = 2048
)

var (
	// refs are what a title may mention but can't stand on: a PR, a ticket,
	// an address.
	refs = regexp.MustCompile(`https?://\S+|\b[\w./-]*#\d+\b|\b[A-Z][A-Z0-9]+-\d+\b`)
	uuid = regexp.MustCompile(`\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	hex  = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)
)

// checkTitle refuses a title nobody could skim.
func checkTitle(s string) error {
	const how = `: say what you chose in one plain sentence, such as "Kept retries in the job queue, not the caller"`
	if n := utf8.RuneCountInString(s); n > TitleMax {
		return fmt.Errorf("title is %d characters, over %d%s", n, TitleMax, how)
	}
	if strings.HasSuffix(s, "?") {
		return errors.New("title is a question" + how)
	}
	if uuid.MatchString(s) {
		return errors.New("title has an id in it, which means nothing to a reader" + how)
	}
	for _, h := range hex.FindAllString(s, -1) {
		if strings.ContainsAny(h, "0123456789") && strings.ContainsAny(h, "abcdef") {
			return fmt.Errorf("title has the commit %s in it, which means nothing to a reader%s", h, how)
		}
	}
	if len(strings.Fields(refs.ReplaceAllString(s, " "))) < 3 {
		return errors.New("title names a topic or a reference, not a choice" + how)
	}
	return nil
}

// Log keeps a choice an agent made itself and says so: d's session, agent,
// model, folder and time are what ccs knows of the caller, never what it
// claims. added is false when that session logged the same title that day.
func Log(d Decision, chosen string) (kept Decision, added bool, err error) {
	d.By, d.Via, d.Question, d.Other = ByAgent, ViaLogged, "", ""
	d.Title = oneLine(d.Title)
	if err := checkTitle(d.Title); err != nil {
		return d, false, err
	}
	for _, f := range []struct{ name, text string }{{"context", d.Context}, {"why", d.Why}} {
		switch n := utf8.RuneCountInString(f.text); {
		case strings.TrimSpace(f.text) == "":
			return d, false, fmt.Errorf("%s is required", f.name)
		case n > logTextMax:
			return d, false, fmt.Errorf("%s is %d characters, over %d: a sentence or two is enough", f.name, n, logTextMax)
		}
	}
	if d.Options, err = logOptions(d.Options, chosen); err != nil {
		return d, false, err
	}
	if d.Link = strings.TrimSpace(d.Link); d.Link != "" {
		u, err := url.Parse(d.Link)
		if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || strings.ContainsAny(d.Link, " \t\n") || len(d.Link) > linkMax {
			return d, false, fmt.Errorf("link %q: give an http or https address (a PR or ticket)", transcript.CleanText(d.Link))
		}
	}
	if d.Replaces = strings.ToLower(strings.TrimSpace(d.Replaces)); d.Replaces != "" {
		switch old, ok := Find(d.Replaces); {
		case !ok:
			return d, false, fmt.Errorf("replaces %q: there is no such decision; give the id log_decision returned", transcript.CleanText(d.Replaces))
		case old.By == ByUser:
			return d, false, fmt.Errorf("replaces %s: that one is the user's (%q), and only they can change it: ask them", old.ID, old.Title)
		}
	}
	d.ID = NewID("logged", d.Agent, d.SessionID, strings.ToLower(d.Title), d.At.Local().Format("2006-01-02"))
	n, err := Add(d)
	if err != nil {
		return d, false, err
	}
	if kept, ok := Find(d.ID); ok {
		d = kept
	}
	return d, n > 0, nil
}

func logOptions(opts []Option, chosen string) ([]Option, error) {
	chosen = oneLine(chosen)
	if chosen == "" {
		return nil, errors.New("chosen is required: the label of the option you took")
	}
	if len(opts) < 2 {
		return nil, errors.New("options needs every option you weighed, the chosen one and at least one other")
	}
	if len(opts) > logOptsMax {
		return nil, fmt.Errorf("%d options, over %d: keep the ones you seriously weighed", len(opts), logOptsMax)
	}
	out, found := make([]Option, len(opts)), false
	var labels []string
	for i, o := range opts {
		o = Option{Label: oneLine(o.Label), Description: strings.TrimSpace(o.Description)}
		if o.Label == "" {
			return nil, fmt.Errorf("option %d has no label", i+1)
		}
		if n := utf8.RuneCountInString(o.Label); n > logLabelMax {
			return nil, fmt.Errorf("option %d's label is %d characters, over %d: put the detail in its description", i+1, n, logLabelMax)
		}
		if n := utf8.RuneCountInString(o.Description); n > logDescMax {
			return nil, fmt.Errorf("option %d's description is %d characters, over %d", i+1, n, logDescMax)
		}
		if !found && strings.EqualFold(o.Label, chosen) {
			o.Chosen, found = true, true
		}
		out[i] = o
		labels = append(labels, fmt.Sprintf("%q", o.Label))
	}
	if !found {
		return nil, fmt.Errorf("chosen %q is none of the options: %s", chosen, strings.Join(labels, ", "))
	}
	return out, nil
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(transcript.CleanText(s)), " ")
}
