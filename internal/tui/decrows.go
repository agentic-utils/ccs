package tui

import (
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/decisions"
)

// How a decision is drawn, on the decisions screen (decscreen.go) and in the
// ^O popup's tab (dectab.go) alike: what it was about, then the answer under
// it, a gap between two, a heading over each day. Weight is only ever what
// it was about, green only ever what was chosen, and the rest is grey.

const (
	decSubject = "\033[1m"
	decChosen  = "\033[32m"
)

// decDrawn is a decision's rows before colour, as wide as they were wrapped
// for.
type decDrawn struct {
	subject, answer []string
	session         string
	day             string // its local date, for the headings
}

// decCache is every decision's rows at one width, kept with the record: a
// layout needs all their heights. Only the UI goroutine touches one once
// it's been handed over.
type decCache struct {
	width int
	rows  map[string]decDrawn
	found [2]tabFound // the ^O tab's last searches
}

func (c *decCache) of(d decisions.Decision, width int) decDrawn {
	if c == nil {
		return drawDecision(d, width)
	}
	if c.width != width || c.rows == nil {
		c.width, c.rows = width, map[string]decDrawn{}
	}
	r, ok := c.rows[d.ID]
	if !ok {
		r = drawDecision(d, width)
		c.rows[d.ID] = r
	}
	return r
}

// decWidth is how wide the text of either is on a screen of width columns.
func decWidth(width int) int { return min(max(width-8, 30), linksMaxWidth) }

const (
	decPad     = "    " // before an answer and everything in an opened one
	decArrow   = "→ "
	decLongest = 112 // characters of what it was about
	decOneLine = 90  // columns from which that takes one row, not two
)

func drawDecision(d decisions.Decision, width int) decDrawn {
	r := decDrawn{day: decDay(d)}
	room, rows := width-2, 1
	limit := min(room, decLongest)
	if room < decOneLine {
		rows, limit = 2, min(2*room-10, decLongest) // the words don't fill the first row
	}
	r.subject = clampLines(d.About(limit), room, rows)
	room = width - len(decPad) - ansi.StringWidth(decArrow)
	changed := ""
	if d.ChangedBy != "" {
		changed = "changed · " // said in words too, for a terminal with no colour
	}
	if d.By != decisions.ByAgent {
		if d.By == decisions.ByUser && d.Session != "" {
			r.session = " · " + ansi.Truncate(d.Session, max(room/3, 10), "…")
		}
		r.answer = clampLines(changed+d.Answer(), room, 2)
		if last := len(r.answer) - 1; last >= 0 && ansi.StringWidth(r.answer[last]+r.session) > room {
			r.answer = clampLines(changed+d.Answer(), room-ansi.StringWidth(r.session), 2)
		}
		return r
	}
	name := ansi.Truncate(decBy(d), max(room/3, 10), "…")
	why := strings.Join(strings.Fields(d.Why), " ")
	if d.Subject != "" {
		why = d.Answer()
	}
	if why == "" {
		var not []string
		for _, o := range d.Options {
			if !o.Chosen {
				not = append(not, o.Label)
			}
		}
		if len(not) > 0 {
			why = "passed over: " + strings.Join(not, ", ")
		}
	}
	if why != "" {
		name = clampLines(why, room+2-ansi.StringWidth(name)-3, 1)[0] + " · " + name
	}
	r.answer = clampLines(changed+name, room, 1)
	return r
}

// decDay is the local date d was made on.
func decDay(d decisions.Decision) string { return d.At.Local().Format("2006-01-02") }

// sameDay: a and b are on one local date, told without writing either out.
func sameDay(a, b time.Time) bool {
	ay, am, ad := a.Local().Date()
	by, bm, bd := b.Local().Date()
	return ad == bd && am == bm && ay == by
}

// decBy is the name of the session an agent's decision was made in.
func decBy(d decisions.Decision) string {
	if d.Session != "" {
		return d.Session
	}
	return d.Who()
}

// clampLines is s wrapped to width, at most n rows, the last ending … when
// there's more.
func clampLines(s string, width, n int) []string {
	out := wrapPlain(s, width)
	if len(out) <= n {
		return out
	}
	out = out[:n:n]
	last := out[n-1]
	for ansi.StringWidth(last)+1 > width {
		i := strings.LastIndexByte(last, ' ')
		if i < 0 {
			last = ansi.Truncate(last, max(width-1, 1), "")
			break
		}
		last = last[:i]
	}
	out[n-1] = strings.TrimRight(last, " ,;:.…") + "…"
	return out
}

// decisionRows is d in a list: r in colour, the words searched for marked.
func decisionRows(d decisions.Decision, r decDrawn, words []string) []string {
	on, chosen := decSubject, decChosen
	if d.ChangedBy != "" { // it no longer holds
		on, chosen = detailDim, detailDim
	}
	var out []string
	for _, l := range r.subject {
		out = append(out, "  "+on+markWords(l, words)+"\033[0m")
	}
	return append(out, answerRows(d, r, chosen, words)...)
}

func answerRows(d decisions.Decision, r decDrawn, chosen string, words []string) (out []string) {
	for i, l := range r.answer {
		switch {
		case d.By == decisions.ByAgent && d.Subject != "":
			said, who, _ := cutLast(l, " · ")
			l = decPad + detailDim + decArrow + "\033[0m" + chosen + markWords(said, words) + detailDim + " · " + who
		case d.By == decisions.ByAgent:
			l = decPad + detailDim + markWords(l, words)
		case i == 0:
			l = decPad + detailDim + decArrow + "\033[0m" + chosen + markWords(l, words)
		default:
			l = decPad + "  " + chosen + markWords(l, words)
		}
		if i == len(r.answer)-1 && r.session != "" {
			l += detailDim + r.session
		}
		out = append(out, l+"\033[0m")
	}
	return out
}

func cutLast(s, sep string) (before, after string, ok bool) {
	if i := strings.LastIndex(s, sep); i >= 0 {
		return s[:i], s[i+len(sep):], true
	}
	return s, "", false
}

// decLead is the rows over a decision made on day: a gap, unless it's the
// first, then its day when that isn't the one of the decision before (prev,
// "" for none), and its group's heading over that.
func decLead(day, prev, group string, first bool) []string {
	var out []string
	if !first {
		out = append(out, "")
	}
	if group != "" {
		out = append(out, group)
	}
	if day != prev {
		out = append(out, detailDim+dayName(day), "")
	}
	return out
}

// dayName is a date (2006-01-02) as a person says it.
func dayName(day string) string {
	now := frameNow().Local()
	switch day {
	case now.Format("2006-01-02"):
		return "Today"
	case now.AddDate(0, 0, -1).Format("2006-01-02"):
		return "Yesterday"
	}
	return humanWhen(day, "2 January")
}

// decisionFull is the highlighted decision, opened: what it was about, the
// question in full, the options with the chosen ones marked, the reason,
// then its session and time, a gap between each. Its link is on line link
// (-1 for none).
func (m model) decisionFull(d decisions.Decision, r decDrawn, width int, words []string) (lines []string, link int) {
	link = -1
	for i, l := range r.subject {
		mark := "  "
		if i == 0 {
			mark = "› "
		}
		lines = append(lines, cursorFill(mark+l, width, true))
	}
	textW := max(width-len(decPad), 10)
	wrap := func(text, style string, in int) (out []string) {
		for _, para := range strings.Split(text, "\n") {
			for _, l := range wrapPlain(para, textW-in) {
				out = append(out, strings.TrimRight(decPad+strings.Repeat(" ", in)+style+markWords(l, words)+"\033[0m", " "))
			}
		}
		return out
	}
	part := func(body []string) {
		if len(body) > 0 {
			lines = append(append(lines, ""), body...)
		}
	}
	if d.Subject != "" && d.By == decisions.ByAgent && !slices.Contains(d.Chosen(), d.Title) {
		part(wrap(d.Title, decChosen, 0))
	}
	head := strings.ToLower(strings.Join(r.subject, " "))
	if b := d.Background(); !strings.Contains(head, strings.ToLower(strings.TrimRight(b, ".!"))) {
		part(wrap(b, "", 0))
	}
	if q := d.Paragraphs(); len(q) > 1 || len(q) == 1 && !strings.HasSuffix(head, strings.ToLower(q[0])) {
		part(wrap(strings.Join(q, "\n"), "", 0))
	}
	var opts []string
	option := func(o decisions.Option) {
		mark, style := "\033[90m○\033[0m ", ""
		if o.Chosen {
			mark, style = decChosen+"●\033[0m ", decChosen
		}
		label := wrap(o.Label, style, 2)
		label[0] = decPad + mark + strings.TrimPrefix(label[0], decPad+"  ")
		if last := label[len(label)-1]; o.Recommended && ansi.StringWidth(last)+len(" · recommended") <= width {
			label[len(label)-1] = last + detailDim + " · recommended\033[0m"
		}
		opts = append(opts, label...)
		if o.Description != "" {
			opts = append(opts, wrap(o.Description, detailDim, 2)...)
		}
	}
	for _, o := range d.Options {
		option(o)
	}
	if d.Other != "" {
		option(decisions.Option{Label: d.Other, Chosen: true})
	}
	part(opts)
	if d.Why != "" {
		part(wrap(d.Why, "", 0))
	}
	var foot []string
	if old, ok := m.decRec.find(d.Replaces); ok {
		foot = append(foot, wrap("Instead of: "+old.Title, detailDim, 0)...)
	}
	if to, ok := m.decRec.find(d.ChangedBy); ok {
		foot = append(foot, wrap("Changed to: "+to.Title, detailDim, 0)...)
	}
	who := d.Session
	if d.By != decisions.ByUser {
		who = d.Who()
	}
	last := slices.DeleteFunc([]string{who, dayName(decDay(d)) + d.At.Local().Format(" 15:04")}, func(s string) bool { return s == "" })
	foot = append(foot, wrap(strings.Join(last, " · "), detailDim, 0)...)
	if d.Link != "" {
		foot = append(foot, decPad+linkOn+hyperlink(d.Link, ansi.Truncate(d.Link, textW, "…"))+linkOff+"\033[0m")
	}
	part(foot)
	if d.Link != "" {
		link = len(lines) - 1
	}
	return lines, link
}

// warmDecisions works out all's rows for a screen of width columns, off the UI
// goroutine, so the first frame doesn't have to.
func warmDecisions(all []decisions.Entry, width int) *decCache {
	c := &decCache{width: decWidth(width), rows: make(map[string]decDrawn, len(all))}
	now := time.Now()
	for _, e := range all {
		if time.Since(now) > 2*time.Second {
			break // the rest as they're needed
		}
		c.of(e.Decision, c.width)
	}
	return c
}
