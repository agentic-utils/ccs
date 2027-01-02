package tui

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
	"github.com/agentic-utils/ccs/internal/usage"
)

// The usage popup (^T E, "expensive"): whether the Claude allowance lasts to
// its resets, by Claude's own figures, and which sessions used the most, by
// ccs's estimate (internal/usage, mcp.BuildUsage). Orchestrators open to show
// the sessions under them; the pane under the list says what made the
// selected one expensive and what would make it cheaper. It changes nothing:
// Enter goes to the session, where ^X K stops it.

// usageState is the popup's part of the model.
type usageState struct {
	open     bool
	loading  bool
	stale    bool // the login changed while this report was loading
	loaded   bool
	err      string
	report   mcp.UsageReport
	period   mcp.UsagePeriod
	flat     bool            // each session by itself, no trees
	expanded map[string]bool // orchestrators opened or closed by hand
	sel      string          // the row under the cursor, by key
	top      int
}

type usageMsg struct {
	report mcp.UsageReport
	err    error
}

// Stubbed in tests.
var (
	readUsage   = usage.Read
	usageReport = mcp.CurrentUsage
)

// keepUsage adds up what the transcripts gained since the last run, from the
// list and from ccs watch, whichever gets there first.
func keepUsage(stop func() bool) {
	r, err := readUsage(sessions.RunningAccounts, stop)
	switch {
	case err != nil:
		state.LogActivity("usage: %v", err)
	case r.First && r.Replies > 0:
		state.LogActivity("usage: the last two weeks' use added up from %d transcripts in %.1fs", r.Files, r.Took.Seconds())
	}
}

// refreshAllowance asks Claude for the limits unless a running ccs just did.
func refreshAllowance() {
	h := usage.Readings(sessions.AccountKey(sessions.DefaultClaudeJSON()))
	if len(h) > 0 && time.Since(h[len(h)-1].At) < 2*allowanceRefresh {
		return
	}
	if err := readAllowance(claudeLogin, fetchAllowance).err; err != nil {
		state.LogActivity("usage: no figures for the limits: %v", err)
	}
}

func (m *model) openUsage() tea.Cmd {
	m.usage.open = true
	m.readings = readingsOf(m.items)
	return m.usageCmd()
}

// usageCmd works the report out off the UI goroutine.
func (m *model) usageCmd() tea.Cmd {
	if m.usage.loading {
		return nil
	}
	m.usage.loading = true
	// Snapshot the same turn evidence as the session list. The live
	// command still owns the raw scan and may read it concurrently.
	live := maps.Clone(m.lastScan)
	for id, s := range live {
		if s.Stat.Status != "busy" || s.Codex || s.Agy {
			continue
		}
		if i, ok := m.itemAt(id); ok {
			s.Stat = sessions.StatNow(s.Stat, &m.items[i].conv)
			live[id] = s
		}
	}
	return func() (msg tea.Msg) {
		defer func() {
			if r := recover(); r != nil {
				transcript.RecoverWorkerValue(r)
				msg = usageMsg{err: fmt.Errorf("internal error, logged to %s", transcript.WorkerPanicLog())}
			}
		}()
		r, err := usageReport(live)
		return usageMsg{r, err}
	}
}

func (m *model) applyUsage(msg usageMsg) {
	u := &m.usage
	u.loading, u.err = false, ""
	if msg.err != nil {
		u.err = msg.err.Error()
		return
	}
	u.report, u.loaded = msg.report, true
	m.usageMove(0)
}

// usageRow is one line of the list.
type usageRow struct {
	s     *mcp.UsageSession
	depth int
	below int // sessions under it with use in the period
	open  bool
}

func (u usageState) isOpen(s *mcp.UsageSession) bool {
	if o, ok := u.expanded[s.Key]; ok {
		return o
	}
	// One that holds most of the use says nothing closed.
	return u.report.Share(u.period, s.Tree[u.period].Cost) >= 50
}

func (u usageState) rows() []usageRow {
	var out []usageRow
	if u.flat {
		for _, s := range mcp.SortUsage(u.report.All, u.period, false) {
			out = append(out, usageRow{s: s})
		}
		return out
	}
	var walk func(list []*mcp.UsageSession, depth int)
	walk = func(list []*mcp.UsageSession, depth int) {
		for _, s := range mcp.SortUsage(list, u.period, true) {
			n, _ := s.Below(u.period)
			r := usageRow{s: s, depth: depth, below: n, open: n > 0 && u.isOpen(s)}
			out = append(out, r)
			if r.open {
				walk(s.Children, depth+1)
			}
		}
	}
	walk(u.report.Top, 0)
	return out
}

func (u usageState) at(rows []usageRow) int {
	return slices.IndexFunc(rows, func(r usageRow) bool { return r.s.Key == u.sel })
}

// usageMove moves the cursor by rows, keeping it in view.
func (m *model) usageMove(by int) {
	u := &m.usage
	rows := u.rows()
	if len(rows) == 0 {
		u.sel, u.top = "", 0
		return
	}
	i := min(max(max(u.at(rows), 0)+by, 0), len(rows)-1)
	u.sel = rows[i].s.Key
	h := m.usageLayout().list
	u.top = max(min(u.top, i, len(rows)-h), 0)
	u.top = max(u.top, i-h+1)
}

// usageKey owns the keyboard while the popup is open.
func (m model) usageKey(k string) (tea.Model, tea.Cmd) {
	u := &m.usage
	rows := u.rows()
	i := u.at(rows)
	expand := func(open bool) {
		e := make(map[string]bool, len(u.expanded)+1)
		for key, v := range u.expanded {
			e[key] = v
		}
		e[rows[i].s.Key] = open
		u.expanded = e
		m.usageMove(0)
	}
	page := max(m.usageLayout().list-1, 1)
	switch k {
	case "esc", "^t e", "q":
		u.open = false
	case "ctrl+c":
		m.quitting = true
		return m, tea.Quit
	case "up", "k", "ctrl+p":
		m.usageMove(-1)
	case "down", "j", "ctrl+n":
		m.usageMove(1)
	case "pgup":
		m.usageMove(-page)
	case "pgdown":
		m.usageMove(page)
	case "tab", "shift+tab":
		step := 1
		if k == "shift+tab" {
			step = len(mcp.UsagePeriods) - 1
		}
		u.period = mcp.UsagePeriods[(int(u.period)+step)%len(mcp.UsagePeriods)]
		m.usageMove(0)
	case "s":
		u.flat = !u.flat
		m.usageMove(0)
	case "r", "ctrl+r":
		return m, m.usageCmd()
	case "right", "l":
		if i >= 0 && rows[i].below > 0 && !rows[i].open {
			expand(true)
		}
	case "left", "h":
		if i < 0 || u.flat {
			break
		}
		if rows[i].open {
			expand(false)
		} else if p := rows[i].s.Parent; p != nil && rows[i].depth > 0 {
			u.sel = p.Key
			m.usageMove(0)
		}
	case "enter":
		if i < 0 {
			break
		}
		for _, id := range rows[i].s.ConversationIDs(u.period, m.live) {
			if _, ok := m.itemAt(id); ok {
				u.open = false
				m.closeNeeds(true)
				m.selectSession(id)
				return m, nil
			}
		}
		u.err = rows[i].s.Name + " isn't in the list"
		return m, nil
	}
	u.err = ""
	return m, nil
}

func (m model) usageMouse(msg tea.MouseMsg) model {
	switch msg.Button {
	case tea.MouseButtonWheelUp:
		m.usageMove(-1)
	case tea.MouseButtonWheelDown:
		m.usageMove(1)
	case tea.MouseButtonLeft:
		box := m.usagePopup()
		if m.clickedOutside(msg, box) {
			m.usage.open = false
			return m
		}
		top, left := overlayOrigin(lipgloss.Height(box), lipgloss.Width(box), m.width, m.height)
		if msg.Action != tea.MouseActionPress || msg.Y != top+1 { // the periods are on the title's row, under the border
			return m
		}
		title := ansi.Strip(m.usageHead(m.usageLayout().width)[0])
		for i, name := range usagePeriodNames {
			at := strings.Index(title, name)
			if at < 0 {
				continue
			}
			start := left + 3 + ansi.StringWidth(title[:at])
			if msg.X >= start && msg.X < start+len(name) {
				m.usage.period = mcp.UsagePeriods[i]
				m.usageMove(0)
			}
		}
	}
	return m
}

// usagePeriodNames are the popup's tabs, in mcp.UsagePeriods' order.
var usagePeriodNames = []string{"this week", "5 hours", "today"}

// usageParts is the popup's height shared out. It stays the same whatever is
// selected, so the popup doesn't jump.
type usageParts struct {
	width      int
	head, foot []string
	list, why  int
}

const usageWhyRows = 7 // two reasons, each with what to do, at most widths

func (m model) usageLayout() usageParts {
	p := usageParts{width: min(max(m.width-8, 20), 116)}
	p.head, p.foot = m.usageHead(p.width), m.usageFoot(p.width)
	room := m.height - 4 - len(p.head) - len(p.foot) // the border and the title row over the popup
	p.why = min(usageWhyRows, max(room-4, 0))
	p.list = max(min(room-p.why, max(len(m.usage.report.All), 5)), 1)
	return p
}

// usageHead is the periods and the limits.
func (m model) usageHead(width int) []string {
	u := m.usage
	var tabs []string
	for i, name := range usagePeriodNames {
		if mcp.UsagePeriods[i] == u.period {
			tabs = append(tabs, "\033[1;4m"+name+"\033[0m")
		} else {
			tabs = append(tabs, "\033[90m"+name+"\033[0m")
		}
	}
	title, bar := "\033[1mAgent use · Claude\033[0m", strings.Join(tabs, "  ")
	if gap := width - ansi.StringWidth(title) - ansi.StringWidth(bar); gap >= 2 {
		title += strings.Repeat(" ", gap) + bar
	} else {
		title = bar
	}
	out := []string{ansi.Truncate(title, width, "…"), ""}
	for _, l := range u.report.Limits {
		used, ahead := l.Text(u.report.At)
		colour, _ := gaugeColour(l.Percent)
		style := "\033[" + colour + "m"
		if l.Over {
			style = "\033[90m"
		}
		out = append(out, wrapIndent("", style, used, width)...)
		if ahead != "" {
			c := "\033[90m"
			if !l.RunsOut.IsZero() {
				c = "\033[33m"
			}
			out = append(out, wrapIndent("  ", c, ahead, width)...)
		}
	}
	if u.loaded && len(u.report.Limits) == 0 {
		out = append(out, wrapIndent("", "\033[90m", "No figures for the limits yet: ccs asks Claude for them each minute.", width)...)
	}
	r := m.codexReading()
	for _, line := range append(r.Lines(time.Now()), transcript.GeminiUnknown) {
		out = append(out, ansi.Truncate(line, width, "…"))
	}
	what := "What used the most Claude allowance " + u.period.String() + ", as a rough share of the use ccs can see (not of the allowance):"
	if r != nil {
		what = "Claude · " + what
	}
	if m.usageShort() {
		what = "Most Agent use · Claude " + u.period.String() + ", a rough share of what ccs can see:"
		return append(slices.DeleteFunc(out, func(l string) bool { return l == "" }), wrapIndent("", "\033[1m", what, width)...)
	}
	return append(append(append(out, ""), wrapIndent("", "", what, width)...), "")
}

// usageShort: too few rows for blank ones and long notes, so the reasons stay.
func (m model) usageShort() bool { return m.height < 34 }

func (m model) usageFoot(width int) []string {
	u, unseen := m.usage, m.usage.report.Unseen(m.usage.period)
	if m.usageShort() {
		unseen = mcp.UsageUnseen
	}
	view := "each by itself"
	if u.flat {
		view = "by orchestrator"
	}
	out := append([]string{""}, wrapIndent("", "\033[90m", unseen, width)...)
	switch {
	case u.err != "":
		out = append(out, wrapIndent("", "\033[31m", u.err, width)...)
	case u.loading && !u.loaded:
		out = append(out, "\033[90madding it up…\033[0m")
	}
	pairs := []string{"↑↓", "move", keyTab, "period", "s", view}
	if !u.flat {
		pairs = append(pairs, "→←", "open, close")
	}
	pairs = append(pairs, keyEnter, "go to it", keyEsc, "close")
	row := ""
	for i := 0; i < len(pairs); i += 2 {
		h := hints(pairs[i], pairs[i+1])
		if row != "" && ansi.StringWidth(row)+2+ansi.StringWidth(h) > width {
			out = append(out, "\033[90m"+row+"\033[0m")
			row = ""
		}
		if row != "" {
			row += "  "
		}
		row += h
	}
	return append(out, "\033[90m"+row+"\033[0m")
}

// usageMark is s's state, in the list's own symbols.
func usageMark(s *mcp.UsageSession) (glyph, colour string) {
	switch {
	case !s.Running:
		return closedGlyph, closedColour
	case s.Status == "busy":
		return busyGlyph, "38;5;214" // palAmber, as the list has it
	case s.Status == "waiting":
		return waitGlyph, waitColour
	}
	return idleGlyph, idleColour
}

func (m model) usageLine(r usageRow, width int) string {
	u := m.usage
	cost := r.s.Own[u.period].Cost
	fold := ""
	if !u.flat {
		cost = r.s.Tree[u.period].Cost
		fold = strings.Repeat("  ", r.depth) + map[bool]string{true: foldedGlyph + " ", false: "  "}[r.below > 0]
		if r.open {
			fold = strings.Repeat("  ", r.depth) + openGlyph + " "
		}
	}
	var facts []string
	if r.below > 0 {
		own := u.report.ShareText(u.period, r.s.Own[u.period].Cost)
		if own == "" {
			own = "0%"
		}
		facts = append(facts, own+" its own", countOf(r.below, "session", "sessions")+" below")
	}
	if w := r.s.Why(u.period); len(w) > 0 {
		facts = append(facts, w[0].Short)
	}
	glyph, colour := usageMark(r.s)
	share := fmt.Sprintf("%4s", u.report.ShareText(u.period, cost))
	lead := 2 + 4 + 2 + ansi.StringWidth(fold) + 2
	name := r.s.Name
	most := max(width-lead, 4)
	if len(facts) > 0 && width >= 70 {
		most = max(min(most, width*2/5-ansi.StringWidth(fold)), 12)
	}
	name = ansi.Truncate(name, most, "…")
	tail := ""
	if room := width - lead - ansi.StringWidth(name) - 2; room >= 12 && len(facts) > 0 {
		tail = ansi.Truncate(strings.Join(facts, " · "), room, "…")
	}
	if r.s.Key == u.sel {
		return cursorFill("› "+share+"  "+fold+glyph+" "+name+"  "+tail, width, true)
	}
	return "  " + share + "  \033[90m" + fold + "\033[0m\033[" + colour + "m" + glyph + "\033[0m " + name + "  \033[90m" + tail + "\033[0m"
}

// usageWhy is what the pane says of the selected session: its own use, not
// its tree's.
func (m model) usageWhy(r usageRow, width int) []string {
	u, s := m.usage, r.s
	is := "closed"
	if s.Running {
		is = "running"
		if s.Status != "" {
			is += ", " + s.Status
		}
	}
	head := "\033[1m" + s.Name + "\033[0m \033[90m" + is
	if f := s.Folder(); f != "" {
		head += " · " + f
	}
	out := []string{"", ansi.Truncate(head, width, "…") + "\033[0m"}
	why := s.Why(u.period)
	for _, w := range why {
		out = append(out, wrapIndent("  ", "", w.Text, width)...)
		if s.Running {
			out = append(out, wrapIndent("  → ", "\033[36m", w.Do, width)...)
		}
	}
	switch {
	case s.Own[u.period].Cost == 0:
		out = append(out, wrapIndent("  ", "\033[90m", "It used nothing itself "+u.period.String()+": this is all the sessions below it.", width)...)
	case len(why) == 0:
		out = append(out, wrapIndent("  ", "\033[90m", "Nothing stands out.", width)...)
	}
	return out
}

func (m model) usagePopup() string {
	p, u := m.usageLayout(), m.usage
	rows := u.rows()
	b := slices.Clone(p.head)
	for i := range p.list {
		line := ""
		if at := u.top + i; at < len(rows) {
			line = m.usageLine(rows[at], p.width)
		} else if i == 0 && u.loaded {
			line = "  Nothing yet."
		}
		b = append(b, padRight(line, p.width))
	}
	var why []string
	if i := u.at(rows); i >= 0 {
		why = m.usageWhy(rows[i], p.width)
	}
	for i := range p.why {
		if i < len(why) {
			b = append(b, why[i])
		} else {
			b = append(b, "")
		}
	}
	b = append(b, p.foot...)
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(palAccent).
		Padding(0, 1, 0, 2).
		Render(strings.Join(b, "\n"))
	return borderBar(box, 1+len(p.head), len(rows), u.top, p.list)
}
