package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
)

// While you were away: at the first use of ccs after awayAfter or more
// without any, one popup says what merged, what finished, what got stuck and
// how much needs you now. It only reports, from what ccs already has: the
// end of pr-events.jsonl (ccs watch's record), when ccs watch ran
// (github.WatchRuns) and the sessions loaded here. No GitHub, no model call.
//
// A use is a key, the mouse, ccs's terminal getting the focus, or a key,
// click or message from the web page (awayUse); a page left open is none.
// The time of the last one is in away.json, shared by every ccs: the first
// to be used after a spell takes it (claimAway, under a flock), so one
// window shows it and the others nothing. Starting ccs by hand is a use; an
// update's restart isn't.
//
// The file is read off the UI goroutine; the summary is put together in
// Update (awayStep), once the live sessions are known, and opens only when
// nothing else has the keyboard (awayBlocked).

const (
	awaySaveEvery = time.Minute      // how often a use is written down, while in use
	awayGiveUp    = 10 * time.Minute // a summary that couldn't open for this long waits for ^T H
	awayRestart   = 3 * time.Second  // after an update's restart, a focus report is the terminal's, not you
)

// What a summary is and how it's put together is mcp's (internal/mcp/away.go),
// which ccs serve's page shows too.
type (
	awaySpell   = mcp.AwaySpell
	awaySummary = mcp.AwaySummary
	awayRow     = mcp.AwayRow
	awayRaw     = mcp.AwayRaw
)

// awayState is the model's part.
type awayState struct {
	off     bool // never opens by itself (s in the popup); ^T H still does
	startAt time.Time
	restart bool // this ccs is an update's restart

	savedAt  time.Time // when a use was last written down
	claiming bool
	claimed  *awayClaimedMsg // a spell whose summary waits for the first live scan
	claimAt  time.Time

	ready   *awaySummary // waiting for a moment to open
	readyAt time.Time

	open    bool
	shown   *awaySummary
	shownAt time.Time
	all     bool // every row, in full
	scroll  int
}

type awayClaimedMsg struct {
	spell *awaySpell // nil: no spell, or another ccs took it
	raw   awayRaw
}

// awayUse: msg is you using ccs.
func awayUse(msg tea.Msg) bool {
	switch msg.(type) {
	case tea.KeyMsg, tea.MouseMsg, tea.FocusMsg, webSelectMsg, webFoldMsg, webSendMsg, webImageMsg, webDraftMsg:
		return true
	}
	return false
}

// noteAwayUse writes a use down, at most every awaySaveEvery, and with it
// ends a spell. Off the UI goroutine: it reads the events file.
func (m *model) noteAwayUse(msg tea.Msg) tea.Cmd {
	a := &m.away
	if a.startAt.IsZero() || a.claiming || !awayUse(msg) || time.Since(a.savedAt.Round(0)) < awaySaveEvery {
		return nil // startAt: only Main's model keeps the file
	}
	if _, focus := msg.(tea.FocusMsg); focus && a.restart && time.Since(a.startAt) < awayRestart {
		return nil
	}
	return m.awayClaimCmd()
}

func (m *model) awayClaimCmd() tea.Cmd {
	now := time.Now().Round(0)
	m.away.claiming, m.away.savedAt = true, now
	// One still unread carries over: the new spell starts where it did.
	var unread *awaySpell
	if m.away.open {
		unread = &m.away.shown.AwaySpell
	} else if m.away.ready != nil {
		unread = &m.away.ready.AwaySpell
	}
	return func() tea.Msg {
		s, err := mcp.ClaimAway(now)
		if err != nil {
			state.LogActivity("away: %v", err)
		}
		if s == nil {
			return awayClaimedMsg{}
		}
		if unread != nil && unread.From.Before(s.From) {
			s.From, s.Version = unread.From, unread.Version
		}
		return awayClaimedMsg{s, mcp.ReadAway(*s)}
	}
}

// startAway begins keeping away.json, from Main: a ccs started by hand is a
// use (Init asks); an update's restart isn't, and one that cut off an unread
// summary shows it again (restoreAway).
func (m *model) startAway(off, restart bool) {
	m.away.off, m.away.restart, m.away.startAt = off, restart, time.Now()
}

func (m *model) applyAwayClaimed(msg awayClaimedMsg) {
	m.away.claiming = false
	if msg.spell != nil {
		m.away.claimed, m.away.claimAt = &msg, time.Now()
	}
}

// awayStep, after every message: puts a claimed spell's summary together once
// the running sessions are known, then opens it when nothing is in the way.
// The live tick calls it at least every few seconds.
func (m *model) awayStep() tea.Cmd {
	a := &m.away
	var cmd tea.Cmd
	if c := a.claimed; c != nil && (m.lastScan != nil && m.restPending == 0 || time.Since(a.claimAt) > 10*time.Second) {
		a.claimed = nil
		s := m.summariseAway(*c.spell, c.raw)
		if m.worthTelling(s, c.raw) {
			cmd = saveAwayCmd(s)
			if a.open { // left open last time: it now covers both
				a.shown, a.scroll = &s, 0
			} else if !a.off {
				a.ready, a.readyAt = &s, time.Now()
			}
		}
		state.LogActivity("away: %s, %d merged, %d finished, %d reasons stuck", mcp.AwayFor(s.To.Sub(s.From)), len(s.Merged), len(s.Finished), len(s.Stuck))
	}
	if a.ready == nil {
		return cmd
	}
	if m.awayBlocked() {
		if time.Since(a.readyAt) > awayGiveUp {
			a.ready = nil
			if m.errorMsg == "" {
				m.note("^T H says what happened while you were away")
			}
		}
		return cmd
	}
	stats.Record("tui.away_shown", stats.Auto)
	m.showAway(a.ready)
	return cmd
}

func saveAwayCmd(s awaySummary) tea.Cmd {
	return func() tea.Msg {
		if err := mcp.WithAway(func(a *mcp.AwayFile) bool { a.Last = &s; return true }); err != nil {
			state.LogActivity("away: the summary isn't kept: %v", err)
		}
		return nil
	}
}

func (m *model) showAway(s *awaySummary) {
	a := &m.away
	a.open, a.shown, a.shownAt, a.ready, a.all, a.scroll = true, s, time.Now(), nil, false, 0
	if s.Updated() {
		m.updatedOpen = false // it says so itself: one popup, not two
	}
}

// awayBlocked: something else has the keyboard or may be about to: typing
// just now, text in the search or the box on screen, a question part
// answered, a prompt, a chord, a drag, another popup or screen.
func (m *model) awayBlocked() bool {
	return time.Since(m.lastKeyAt) < reorgTypingPause || m.prompting() || m.chording() || m.resizing || m.sel.pressed ||
		strings.TrimSpace(m.chatInput.Value()) != "" || m.textInput.Value() != "" ||
		m.menuInProgress() || m.keyboardBox() != nil || m.prScr != nil || m.needs != nil ||
		m.run != nil && m.run.asking || m.width == 0 ||
		slices.ContainsFunc(m.withoutUpdated().overPopups(), func(p popup) bool { return p.open })
}

// withoutUpdated is m as it would be with "ccs updated itself" closed, which
// the summary takes the place of.
func (m model) withoutUpdated() model { m.updatedOpen = false; return m }

// awayKey is a key while the popup is open; it has them all. done false: the
// key goes on to what it always does, the popup closed.
func (m *model) awayKey(k string) (done bool) {
	a := &m.away
	if time.Since(a.shownAt) < updateKeyGrace && k != "ctrl+c" {
		return true
	}
	page := max(m.awayRoom()-1, 1)
	switch k {
	case "enter", "esc", "^t h":
		a.open = false
	case "ctrl+l", "^t y", "ctrl+c":
		a.open = false
		return k == "^t y" && m.needs != nil // over that screen already: just leave
	case "up", "ctrl+p", "k":
		m.scrollAway(-1)
	case "down", "ctrl+n", "j":
		m.scrollAway(1)
	case "pgup":
		m.scrollAway(-page)
	case "pgdown", " ":
		m.scrollAway(page)
	case "a":
		a.all, a.scroll = !a.all, 0
	case "s":
		a.off = !a.off
		stats.Record("tui.away_auto", stats.Key)
		saveSettings(m.settings())
	}
	return true
}

// openAway is ^T H: the last summary there was, this run's or an earlier's.
func (m *model) openAway() {
	stats.Record("tui.away_open", stats.Key)
	s := m.away.ready
	if s == nil {
		s = mcp.LoadAway().Last
	}
	if s == nil {
		m.note("Nothing to show yet: ccs keeps what happened when you've been away an hour or more")
		return
	}
	m.showAway(s)
	m.away.shownAt = time.Time{} // you asked for it: no wait for keys
}

// restoreAway puts back a summary an update's restart cut off.
func (m *model) restoreAway(was string) {
	if was == "" {
		return
	}
	if s := mcp.LoadAway().Last; s != nil && was == awayWasOpen {
		m.showAway(s)
	} else if s != nil {
		m.away.ready, m.away.readyAt = s, time.Now()
	}
}

const (
	awayWasOpen  = "open"
	awayWasReady = "ready"
)

// awayUnread is what an update's restart carries over.
func (m model) awayUnread() string {
	switch {
	case m.away.open:
		return awayWasOpen
	case m.away.ready != nil:
		return awayWasReady
	}
	return ""
}

// worthTelling: something happened. A new ccs alone has its own popup, and a
// gap in ccs watch alone only counts for someone who runs it.
func (m *model) worthTelling(s awaySummary, raw awayRaw) bool {
	if len(s.Merged)+len(s.Finished)+len(s.Stuck) > 0 || s.Unwatched > 0 && raw.Watched {
		return true
	}
	return slices.ContainsFunc(m.needsRows(), func(r needsRow) bool { // asked while you were away
		return (r.Group == needsQuestion || r.Group == needsAsked) && r.Since.After(s.From)
	})
}

// summariseAway is what the events and the loaded sessions say of s.
func (m *model) summariseAway(s awaySpell, raw awayRaw) awaySummary {
	look := mcp.AwayLook{
		Session: func(id string) (mcp.AwaySession, bool) {
			x := mcp.AwaySession{Name: id, Live: m.live[id], Status: m.chatStatus[id].Status}
			i, ok := m.itemAt(id)
			if ok {
				x.Conv = m.items[i].conv
				x.Name = m.sessionName(x.Conv)
			}
			return x, ok
		},
		PR: func(url string) github.PRInfo { return m.prs[url] },
	}
	for id, live := range m.live {
		if live {
			look.Live = append(look.Live, id)
		}
	}
	return mcp.SummariseAway(s, raw, look)
}

// Rows of each kind shown before "+ N more" (a shows them all).
const (
	awayStuckRows    = 5
	awayMergedRows   = 6
	awayFinishedRows = 5
)

// awayStacked: narrower than this, a row's text goes under its name.
const awayStacked = 56

func (m model) awayWidth() int { return min(max(m.width-8, 20), 100) }

// awayRoom is how many of awayLines show at once: the screen less the title
// row, the border, the popup's title and its hints.
func (m model) awayRoom() int {
	return max(m.height-6-len(m.awayHints(m.awayWidth())), 3)
}

func (m *model) scrollAway(by int) {
	m.away.scroll = min(max(m.away.scroll+by, 0), max(len(m.awayLines(m.awayWidth()))-m.awayRoom(), 0))
}

// awayNeeds counts what needs you now by kind, as ^T Y lists it.
func (m *model) awayNeeds() string {
	var n [needsGroups]int
	for _, r := range m.needsRows() {
		n[r.Group]++
	}
	var parts []string
	add := func(n int, one, many string) {
		if n == 1 {
			parts = append(parts, "1 "+one)
		} else if n > 1 {
			parts = append(parts, fmt.Sprintf("%d %s", n, many))
		}
	}
	add(n[needsQuestion], "question", "questions")
	add(n[needsAsked], "session asked you something", "sessions asked you something")
	add(n[needsLogin], "session with a lapsed login", "sessions with a lapsed login")
	add(n[needsHalted], "session stuck", "sessions stuck")
	add(n[needsMerge], "PR to merge", "PRs to merge")
	add(n[needsStuck], "PR in trouble", "PRs in trouble")
	return strings.Join(parts, " · ")
}

// awayLines is the popup's text, no line wider than width.
func (m model) awayLines(width int) []string {
	s := m.away.shown
	var out []string
	para := func(style, text string) { out = append(out, wrapIndent("", style, text, width)...) }
	head := func(title string, n int) {
		out = append(out, "", fmt.Sprintf("\033[1m%s\033[0m \033[90m%d\033[0m", title, n))
	}
	if n := m.awayNeeds(); n != "" {
		out = append(out, "", "\033[1mneeds you now\033[0m  \033[90m^T Y lists them\033[0m")
		out = append(out, wrapIndent("  ", "\033["+waitColour+"m", n, width)...)
	}
	if len(s.Stuck) > 0 {
		var rows []awayRow
		total := 0
		for _, g := range s.Stuck {
			total += len(g.Names)
			names := g.Names
			more := ""
			if !m.away.all && len(names) > 3 {
				more = fmt.Sprintf(" and %d more", len(names)-3)
				names = names[:3]
			}
			rows = append(rows, awayRow{Name: g.Why, Text: strings.Join(names, ", ") + more})
		}
		head("stuck", total)
		out = append(out, m.awayRows(rows, awayStuckRows, width)...)
	}
	if len(s.Merged) > 0 {
		head("merged", len(s.Merged))
		out = append(out, m.awayRows(s.Merged, awayMergedRows, width)...)
	}
	if len(s.Finished) > 0 {
		head("finished", len(s.Finished))
		out = append(out, m.awayRows(s.Finished, awayFinishedRows, width)...)
	}
	if s.Updated() {
		out = append(out, "")
		para("", fmt.Sprintf("ccs updated from v%s to v%s  \033[90m^L says what changed\033[0m", s.Version, state.Version))
	}
	if s.Unwatched > 0 {
		t := "ccs watch wasn't running for " + mcp.AwayFor(s.Unwatched) + " of this, so some of what happened may be missing"
		if s.Stopped {
			t += ". It had stopped when you came back"
		}
		out = append(out, "")
		para("\033[33m", t)
	}
	if s.Cut {
		out = append(out, "")
		para("\033[33m", "too much happened to read it all: the oldest is left out")
	}
	if len(out) > 0 {
		out = out[1:] // the blank row before the first part
	}
	if len(out) == 0 {
		para("", "Nothing is left to tell.")
	}
	return out
}

// awayRows is rows in two lined-up columns, at most limit of them unless all
// are asked for; then each text is whole too.
func (m model) awayRows(rows []awayRow, limit, width int) []string {
	hidden := 0
	if !m.away.all && len(rows) > limit+1 { // never "+ 1 more" in place of the one
		rows, hidden = rows[:limit], len(rows)-limit
	}
	col := 0
	for _, r := range rows {
		col = max(col, ansi.StringWidth(r.Name))
	}
	col = min(col, max(width*2/5, 12))
	var out []string
	for _, r := range rows {
		switch {
		case r.Text == "":
			out = append(out, ansi.Truncate("  "+r.Name, width, "…"))
		case width < awayStacked:
			out = append(out, ansi.Truncate("  "+r.Name, width, "…"))
			if m.away.all {
				out = append(out, wrapIndent("    ", "\033[90m", r.Text, width)...)
			} else {
				out = append(out, "    \033[90m"+ansi.Truncate(r.Text, width-4, "…")+"\033[0m")
			}
		case m.away.all:
			out = append(out, wrapIndent("  "+awayCell(r.Name, col)+"  ", "\033[90m", r.Text, width)...)
		default:
			out = append(out, "  "+awayCell(r.Name, col)+"  \033[90m"+ansi.Truncate(r.Text, width-col-4, "…")+"\033[0m")
		}
	}
	if hidden > 0 {
		out = append(out, fmt.Sprintf("  \033[90m+ %d more\033[0m", hidden))
	}
	return out
}

func awayCell(name string, col int) string {
	return github.PadTo(ansi.Truncate(name, col, "…"), col)
}

// awayHasMore: a would change what is shown: rows or names are left out, or
// a text is cut short.
func (m model) awayHasMore(width int) bool {
	other := m
	other.away.all = !m.away.all
	return !slices.Equal(m.awayLines(width), other.awayLines(width))
}

// awayHints is the popup's keys, on as many rows as width needs.
func (m model) awayHints(width int) []string {
	all, auto := "show all", "don't open by itself"
	if m.away.all {
		all = "show less"
	}
	if m.away.off {
		auto = "open by itself again"
	}
	pairs := []string{keyEnter + "/" + keyEsc, "close"}
	if m.awayHasMore(width) {
		pairs = append(pairs, "a", all)
	}
	pairs = append(pairs, "s", auto)
	if len(m.awayLines(width)) > m.height-8 {
		pairs = append(pairs, "↑↓", "scroll")
	}
	var out []string
	row := ""
	for i := 0; i < len(pairs); i += 2 {
		h := hints(pairs[i], pairs[i+1])
		if row != "" && ansi.StringWidth(row)+2+ansi.StringWidth(h) > width {
			out = append(out, row)
			row = ""
		}
		if row != "" {
			row += "  "
		}
		row += h
	}
	return append(out, row)
}

func (m model) awayPopup() string {
	s, width := m.away.shown, m.awayWidth()
	room, lines, foot := m.awayRoom(), m.awayLines(width), m.awayHints(width)
	from := min(m.away.scroll, max(len(lines)-room, 0))
	end := min(from+room, len(lines))
	since := s.From.Local().Format("Mon 15:04")
	if s.To.Sub(s.From) > 6*24*time.Hour {
		since = s.From.Local().Format("Mon 2 Jan 15:04")
	}
	title := "\033[1mwhile you were away\033[0m \033[90m" + mcp.AwayFor(s.To.Sub(s.From))
	if full := title + ", since " + since; ansi.StringWidth(full) <= width {
		title = full
	}
	title += "\033[0m"
	b := []string{ansi.Truncate(title, width, "…"), ""}
	for _, l := range lines[from:end] {
		b = append(b, padRight(l, width)) // a steady width while scrolling
	}
	b = append(b, "")
	for _, h := range foot {
		b = append(b, "\033[90m"+h+"\033[0m")
	}
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(palAccent).
		Padding(0, 1, 0, 2).
		Render(strings.Join(b, "\n"))
	return borderBar(box, 3, len(lines), from, room) // under the border, the title and a blank row
}
