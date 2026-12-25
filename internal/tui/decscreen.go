package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/decisions"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// The decisions screen (^T D): every decision in the record, newest first,
// a line each and the highlighted one in full. Typing searches everything
// they say; Tab goes round everyone's, yours and agents'. The ^O popup's
// decisions tab (dectab.go) draws the same rows for one session.
//
// The record is read off the UI goroutine (decisionsCmd) when either opens,
// and again when its files change while one is open.

// decRecord is the record as last read. Shared between copies of the model,
// so never changed in place.
type decRecord struct {
	all   []decisions.Entry // newest first
	byID  map[string]int    // into all
	stamp string            // decisions.Stamp when it was read
	err   error             // a month that couldn't be read
}

// find is the decision with id.
func (r *decRecord) find(id string) (decisions.Entry, bool) {
	if r == nil || id == "" {
		return decisions.Entry{}, false
	}
	i, ok := r.byID[id]
	if !ok {
		return decisions.Entry{}, false
	}
	return r.all[i], true
}

// decisionsMsg is the record, read afresh.
type decisionsMsg struct{ rec *decRecord }

// decisionsCmd reads the record if it has changed since it was last read.
func (m model) decisionsCmd() tea.Cmd {
	was := m.decRec
	return func() tea.Msg {
		stamp := decisions.Stamp() // before reading, so a write meanwhile is read next time
		if was != nil && was.stamp == stamp {
			return nil
		}
		ds, err := decisions.Load()
		r := &decRecord{all: decisions.Index(ds), byID: make(map[string]int, len(ds)), stamp: stamp, err: err}
		for i, d := range ds {
			r.byID[d.ID] = i
		}
		return decisionsMsg{r}
	}
}

// decisionsTick is decisionsCmd from the live tick, while something shows
// the record.
func (m model) decisionsTick() tea.Cmd {
	if m.decs == nil && !m.linksOpen {
		return nil
	}
	return m.decisionsCmd()
}

func (m *model) applyDecisions(msg decisionsMsg) {
	m.decRec = msg.rec
	if s := m.decs; s != nil {
		at, sub := "", s.sub
		if s.cur < len(s.shown) {
			at = s.shown[s.cur].ID
		}
		m.findDecisions()
		if i := slices.IndexFunc(s.shown, func(e decisions.Entry) bool { return e.ID == at }); i >= 0 { // the cursor stays on its decision
			s.cur, s.sub = i, sub
		}
	}
	m.fillDecisionTab()
}

// Whose decisions the screen shows, in Tab's order.
var decWho = []struct{ label, by string }{{"everyone", ""}, {"you", decisions.ByUser}, {"agents", decisions.ByAgent}}

// decScreen is the screen's state; nil while it's closed.
type decScreen struct {
	input  textinput.Model
	who    int               // into decWho
	shown  []decisions.Entry // what the search found
	hidden int               // go-aheads it left out
	cur    int               // into shown
	top    int               // the first screen row in view
	sub    int               // how far a decision taller than the list is scrolled
	chord  bool              // ^X was pressed
	note   string            // until the next key
}

func (m *model) openDecisions() tea.Cmd {
	stats.Record("tui.decisions", stats.Key)
	in := textinput.New()
	in.Prompt, in.Placeholder = "> ", "search every word they say..."
	in.Cursor.SetMode(cursor.CursorStatic)
	in.Focus()
	m.helpOpen = false
	m.decs = &decScreen{input: in}
	m.findDecisions()
	return m.decisionsCmd()
}

// findDecisions runs the search again, the cursor back at the top.
func (m *model) findDecisions() {
	s := m.decs
	s.cur, s.top, s.sub = 0, 0, 0
	s.shown, s.hidden = nil, 0
	if m.decRec != nil {
		q := decisions.ParseQuery(s.input.Value()).By(decWho[s.who].by)
		s.shown, s.hidden = decisions.Search(m.decRec.all, q, time.Now())
	}
}

// decLayout is the screen's list as drawn. Every decision takes each rows
// but the highlighted one, drawn in full (lines, its link on row link).
type decLayout struct {
	width, rows, each int
	lines             []string
	link              int
	at, start, total  int
}

// decNarrow: a decision's date and who go under its title, and its details'
// labels over their text.
const decNarrow = 60

func (m model) decLayout() decLayout {
	s := m.decs
	l := decLayout{width: min(max(m.width-4, 20), linksMaxWidth), rows: max(m.height-10, 3), each: 1, link: -1}
	if l.width < decNarrow {
		l.each = 2
	}
	if len(s.shown) == 0 {
		return l
	}
	l.lines, l.link = m.decisionFull(s.shown[s.cur], l.width, decisions.ParseQuery(s.input.Value()).Words())
	l.at, l.total = s.cur*l.each, (len(s.shown)-1)*l.each+len(l.lines)
	l.start = max(min(s.top, l.total-l.rows), 0)
	switch end := l.at + len(l.lines); {
	case len(l.lines) > l.rows:
		l.start = l.at + min(max(s.sub, 0), len(l.lines)-l.rows)
	case l.at < l.start:
		l.start = l.at
	case end > l.start+l.rows:
		l.start = end - l.rows
	}
	return l
}

// item is the decision drawn on the list's row r, and which of its rows
// that is.
func (l decLayout) item(r, cur int) (i, line int) {
	switch {
	case r < l.at:
		return r / l.each, r % l.each
	case r < l.at+len(l.lines):
		return cur, r - l.at
	}
	r -= l.at + len(l.lines)
	return cur + 1 + r/l.each, r % l.each
}

// decMove moves the cursor n decisions, one taller than the list scrolling
// within itself first, a row at a time.
func (m *model) decMove(n int) {
	s, l := m.decs, m.decLayout()
	if over := len(l.lines) - l.rows; over > 0 && (n == 1 || n == -1) {
		if to := min(max(s.sub, 0), over) + n; to >= 0 && to <= over {
			s.sub, s.top = to, l.at+to
			return
		}
	}
	s.cur, s.sub = max(min(s.cur+n, len(s.shown)-1), 0), 0
	s.top = m.decLayout().start
}

// decPage moves a screenful, first within a decision taller than the list.
func (m *model) decPage(dir int) {
	s, l := m.decs, m.decLayout()
	if over := len(l.lines) - l.rows; over > 0 {
		at := min(max(s.sub, 0), over)
		if to := min(max(at+dir*l.rows, 0), over); to != at {
			s.sub, s.top = to, l.at+to
			return
		}
	}
	m.decMove(dir * max(l.rows/l.each-1, 2))
}

// decKey is a key while the screen is open: it owns the keyboard.
func (m model) decKey(k string, msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	s := m.decs
	s.note = ""
	if s.chord {
		s.chord = false
		if k == "o" || k == "ctrl+o" {
			if s.cur < len(s.shown) && s.shown[s.cur].Link != "" {
				stats.Record("tui.link_open", stats.Key)
				return m, openLinkCmd(s.shown[s.cur].Link)
			}
			s.note = "this one has no link"
		}
		if (k == "b" || k == "ctrl+b") && s.cur < len(s.shown) {
			s.note = m.startBack(s.shown[s.cur].Decision)
		}
		return m, nil
	}
	switch k {
	case "ctrl+c":
		m.quitting = true
		return m, tea.Quit
	case "esc", "^t d":
		m.decs = nil
	case "ctrl+x":
		s.chord = true
	case "up", "ctrl+p":
		m.decMove(-1)
	case "down", "ctrl+n":
		m.decMove(1)
	case "pgup":
		m.decPage(-1)
	case "pgdown":
		m.decPage(1)
	case "tab":
		m.decTab(s.who + 1)
	case "shift+tab":
		m.decTab(s.who + len(decWho) - 1)
	case "enter":
		if s.cur < len(s.shown) {
			if why := m.goToDecision(s.shown[s.cur].Decision); why != "" {
				s.note = why
			} else {
				stats.Record("tui.decision_session", stats.Key)
			}
		}
	default:
		if strings.HasPrefix(k, "^") {
			return m, nil // another chord: nothing here
		}
		before := s.input.Value()
		var cmd tea.Cmd
		s.input, cmd = editKey(s.input, msg)
		if s.input.Value() != before {
			m.findDecisions()
		}
		return m, cmd
	}
	return m, nil
}

func (m *model) decTab(who int) {
	m.decs.who = who % len(decWho)
	m.findDecisions()
}

// goToDecision selects the session d was made in and closes whatever showed
// d, or says why it can't. A session /clear'd or restarted since is the
// newest one of its name.
func (m *model) goToDecision(d decisions.Decision) string {
	id := d.SessionID
	if _, ok := m.itemAt(id); !ok || id == "" {
		id = ""
		var last string
		for _, it := range m.items {
			if d.Session != "" && it.conv.IsCustomTitle && it.conv.Title == d.Session && it.conv.LastTimestamp > last {
				id, last = it.conv.SessionID, it.conv.LastTimestamp
			}
		}
	}
	if id == "" {
		return cmp.Or(d.Session, "its session") + " isn't in the list: it's gone, or older than the list goes back (ccs --all)"
	}
	m.decs = nil
	if m.linksOpen {
		m.closePopup()
	}
	m.selectSession(id)
	return ""
}

// decTabs is the row naming whose decisions are shown, and where each name
// starts and ends.
func (m model) decTabs() (row string, spans [][2]int) {
	row = "\033[1mdecisions\033[0m"
	x := len("decisions")
	for i, w := range decWho {
		row += tabSep
		x += len(tabSep)
		spans = append(spans, [2]int{x, x + len(w.label)})
		x += len(w.label)
		if i == m.decs.who {
			row += "\033[1;4m" + w.label + "\033[0m"
		} else {
			row += "\033[90m" + w.label + "\033[0m"
		}
	}
	return row, spans
}

// The screen's rows inside its border, as ^O's: the tabs, the search box, a
// blank, then the list.
func (m model) decPopup() string {
	s, l := m.decs, m.decLayout()
	var b strings.Builder
	tabs, _ := m.decTabs()
	if m.decRec != nil {
		count := thousands(len(s.shown))
		if n := len(s.shown) + s.hidden; n != len(m.decRec.all) {
			count += " of " + thousands(len(m.decRec.all))
		}
		if gap := l.width - ansi.StringWidth(tabs) - len(count); gap >= 2 {
			tabs += strings.Repeat(" ", gap) + "\033[90m" + count + "\033[0m"
		}
	}
	b.WriteString(ansi.Truncate(tabs, l.width, "…") + "\033[0m\n")
	in := s.input
	in.Width = l.width - 4
	b.WriteString(in.View() + "\n\n")
	words := decisions.ParseQuery(s.input.Value()).Words()
	head, headOf := []string(nil), -1
	for r := range l.rows {
		if at := l.start + r; at < l.total {
			i, line := l.item(at, s.cur)
			if i == s.cur {
				b.WriteString(l.lines[line])
			} else {
				if i != headOf {
					head, headOf = decisionHead(s.shown[i].Decision, l.width, false, words), i
				}
				b.WriteString(head[line])
			}
		} else if r == 0 && len(s.shown) == 0 {
			b.WriteString("\033[90m" + ansi.Truncate(m.decNone(), l.width, "…") + "\033[0m")
		}
		b.WriteString("\n")
	}
	b.WriteString("\n\033[90m" + ansi.Truncate(m.decNote(), l.width, "…") + "\033[0m\n")
	b.WriteString(m.decHints(l.width))
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(palAccent).
		Padding(0, 1).
		Width(l.width + 2).
		Render(b.String())
	return borderBar(box, linksPadTop+linksListRow, l.total, l.start, min(l.rows, l.total-l.start))
}

// decNone is why the list is empty.
func (m model) decNone() string {
	switch {
	case m.decRec == nil:
		return "reading them…"
	case len(m.decRec.all) == 0:
		return "none yet: answers to sessions' questions are saved here by themselves"
	case m.decs.hidden > 0:
		return "only go-aheads"
	}
	return "nothing matches"
}

// decNote is the line over the keys: the last key's outcome, else what the
// list leaves out.
func (m model) decNote() string {
	switch s := m.decs; {
	case s.note != "":
		return s.note
	case m.backNote != "":
		return m.backNote
	case m.decRec != nil && m.decRec.err != nil:
		return "some of the record can't be read: " + transcript.CleanText(m.decRec.err.Error())
	case s.hidden > 0:
		return goAheadNote(s.hidden)
	}
	return ""
}

// goAheadNote says how many go-aheads aren't listed, and how to see them.
func goAheadNote(n int) string {
	return countOf(n, "go-ahead", "go-aheads") + " not listed (is:goahead shows them)"
}

// decHints is the screen's keys, the ones that matter least dropped first
// on a narrow one.
func (m model) decHints(width int) string {
	s := m.decs
	if s.chord {
		return "\033[90m" + hints("B", "send it back", "O", "its link", keyEsc, "never mind") + "\033[0m"
	}
	pairs := []string{keyEsc, "close"}
	if s.cur < len(s.shown) {
		pairs = append(pairs, keyEnter, "its session", "^X B", "send it back")
		if s.shown[s.cur].Link != "" {
			pairs = append(pairs, "^X O", "its link")
		}
	}
	pairs = append(pairs, keyTab, "whose", "↑↓", "move")
	for len(pairs) > 2 && ansi.StringWidth(hints(pairs...)) > width {
		pairs = pairs[:len(pairs)-2]
	}
	return "\033[90m" + hints(pairs...) + "\033[0m"
}

// decMouse is the mouse on the screen: the wheel moves the cursor, a click
// takes it to a row, opens the link it's on, or shows whose it names; one
// outside closes the screen.
func (m model) decMouse(msg tea.MouseMsg) model {
	if msg.Action != tea.MouseActionPress {
		return m
	}
	s := m.decs
	switch msg.Button {
	case tea.MouseButtonWheelUp:
		m.decMove(-1)
		return m
	case tea.MouseButtonWheelDown:
		m.decMove(1)
		return m
	case tea.MouseButtonLeft:
	default:
		return m
	}
	l := m.decLayout()
	boxH, boxW := strings.Count(m.decPopup(), "\n")+1, l.width+4
	top, left := overlayOrigin(boxH, boxW, m.width, m.height)
	if msg.Y < top || msg.Y >= top+boxH || msg.X < left || msg.X >= left+boxW {
		m.decs = nil
		return m
	}
	row, col := msg.Y-top-linksPadTop, msg.X-left-2
	switch {
	case row == linksTabRow:
		_, spans := m.decTabs()
		for i, sp := range spans {
			if col >= sp[0] && col < sp[1] {
				m.decTab(i)
			}
		}
	case row >= linksListRow && row < linksListRow+l.rows && l.start+row-linksListRow < l.total:
		i, line := l.item(l.start+row-linksListRow, s.cur)
		if i != s.cur {
			s.cur, s.sub = i, 0
			s.top = m.decLayout().start
		} else if line == l.link {
			stats.Record("tui.link_open", stats.Mouse)
			m.linkPending = s.shown[i].Link
		}
	}
	return m
}

// decisionHead is a decision's own row: its title, and at the right when and
// whose it is, or under it on a narrow screen. The highlighted one's title
// is wrapped, any other's cut.
func decisionHead(d decisions.Decision, width int, sel bool, words []string) []string {
	when := humanWhen(d.At.Local().Format("2006-01-02"), "2 Jan")
	narrow := width < decNarrow
	who := d.Who()
	if !narrow {
		who = ansi.Truncate(who, max(width/4, 12), "…")
	}
	meta := when + " · " + who
	if d.ChangedBy != "" {
		meta = "changed · " + meta
	}
	room := width - 2
	if !narrow {
		room = max(room-ansi.StringWidth(meta)-2, 10)
	}
	mark, on := "  ", ""
	if sel {
		mark, on = "\033[1m› ", "\033[1m"
	} else if d.ChangedBy != "" {
		on = "\033[90m"
	}
	titles := []string{ansi.Truncate(d.Title, room, "…")}
	if sel {
		titles = wrapPlain(d.Title, room)
	}
	var out []string
	for i, t := range titles {
		line := "  "
		if i == 0 {
			line = mark
		}
		line += on + markWords(t, words)
		if i == 0 && !narrow {
			line += "\033[0m" + strings.Repeat(" ", max(width-2-ansi.StringWidth(t)-ansi.StringWidth(meta), 1)) + "\033[90m" + meta
		}
		out = append(out, line+"\033[0m")
	}
	if narrow {
		out = append(out, "  \033[90m"+ansi.Truncate(meta, room, "…")+"\033[0m")
	}
	return out
}

// How a decision came to ccs, for the line naming its session.
var decVia = map[string]string{
	decisions.ViaTab:       "answered in its tab",
	decisions.ViaCCS:       "answered in ccs",
	decisions.ViaLogged:    "logged as it was made",
	decisions.ViaSentBack:  "sent back from ccs",
	decisions.ViaRecovered: "found in what it wrote",
}

// decisionFull is a highlighted decision in full: its row, then why it came
// up, the options with the chosen ones marked, the reason, its session, and
// its link on line link (-1 for none).
func (m model) decisionFull(e decisions.Entry, width int, words []string) (lines []string, link int) {
	d := e.Decision
	lines, link = decisionHead(d, width, true, words), -1
	const pad, labelW = "    ", 17
	narrow := width < decNarrow
	textW := width - len(pad) - labelW
	if narrow {
		textW = width - len(pad) - 2
	}
	// wrap is text in at most textW columns less in, each line in style.
	wrap := func(text, style string, in int) []string {
		var out []string
		for _, l := range wrapPlain(text, textW-in) {
			out = append(out, strings.Repeat(" ", in)+style+markWords(l, words)+"\033[0m")
		}
		return out
	}
	add := func(label string, body []string) {
		if narrow {
			lines = append(lines, pad+detailDim+label+"\033[0m")
		}
		for i, l := range body {
			lead := strings.Repeat(" ", labelW)
			switch {
			case narrow:
				lead = "  "
			case i == 0:
				lead = detailDim + padRight(label, labelW) + "\033[0m"
			}
			lines = append(lines, pad+lead+l)
		}
	}
	if d.Context != "" {
		add("Why it came up", wrap(d.Context, "", 0))
	}
	if d.Question != "" {
		add("The question", wrap(d.Question, "", 0))
	}
	var opts []string
	option := func(o decisions.Option) {
		mark, style := "\033[90m○\033[0m ", ""
		if o.Chosen {
			mark, style = "\033[32m●\033[0m ", "\033[1m"
		}
		label := wrap(o.Label, style, 2)
		label[0] = mark + strings.TrimPrefix(label[0], "  ")
		if last := label[len(label)-1]; o.Recommended && ansi.StringWidth(last)+len(" · recommended") <= textW {
			label[len(label)-1] = last + " \033[90m· recommended\033[0m"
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
	if len(opts) > 0 {
		add("Options", opts)
	}
	if d.Why != "" {
		add("Why this one", wrap(d.Why, "", 0))
	}
	if r, ok := m.decRec.find(d.Replaces); ok {
		add("Instead of", wrap(r.Title, "", 0))
	}
	if r, ok := m.decRec.find(d.ChangedBy); ok {
		add("Changed to", wrap(r.Title, "", 0))
	}
	who := d.Session
	if d.By != decisions.ByUser { // the row may have cut it
		who = d.Who()
	}
	parts := slices.DeleteFunc([]string{who, d.Repo(), decVia[d.Via], rfcWhen(d.At.UTC().Format(time.RFC3339))}, func(s string) bool { return s == "" })
	add("Session", wrap(strings.Join(parts, " · "), "", 0))
	if d.Link != "" {
		add("Link", []string{linkOn + hyperlink(d.Link, ansi.Truncate(d.Link, textW, "…")) + linkOff + "\033[0m"})
		link = len(lines) - 1
	}
	return lines, link
}

// markWords marks where any of words (lower case) starts a word of s, as the
// search's rule finds them.
func markWords(s string, words []string) string {
	if len(words) == 0 {
		return s
	}
	var b strings.Builder
	inWord := false
	for i := 0; i < len(s); {
		if !inWord {
			n := 0
			for _, w := range words {
				if len(w) > n && len(s)-i >= len(w) && strings.EqualFold(s[i:i+len(w)], w) {
					n = len(w)
				}
			}
			if n > 0 {
				b.WriteString("\033[43;30m" + s[i:i+n] + "\033[49;39m")
				i += n
				r, _ := utf8.DecodeLastRuneInString(s[:i])
				inWord = unicode.IsLetter(r) || unicode.IsDigit(r)
				continue
			}
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		b.WriteString(s[i : i+size])
		inWord = unicode.IsLetter(r) || unicode.IsDigit(r)
		i += size
	}
	return b.String()
}

// thousands is n with a comma between thousands.
func thousands(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
