package tui

import (
	"cmp"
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
// without any, one popup says what needs you now, what got stuck and what got
// done, an entry a piece of work (mcp.AwayWork: a session and its PRs). Each
// row can be gone to. It only reports, from what ccs already has: the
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
	sel     string // the row the cursor is on (awayTarget.key), "" for the first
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
				a.shown, a.scroll, a.sel = &s, 0, ""
			} else if !a.off {
				a.ready, a.readyAt = &s, time.Now()
			}
		}
		state.LogActivity("away: %s, %d pieces of work, %d merged, %d reasons stuck", mcp.AwayFor(s.To.Sub(s.From)), len(s.Works()), len(s.Merged), len(s.Stuck))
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
	a.open, a.shown, a.shownAt, a.ready, a.all, a.scroll, a.sel = true, s, time.Now(), nil, false, 0, ""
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
func (m *model) awayKey(k string) (cmd tea.Cmd, done bool) {
	a := &m.away
	if time.Since(a.shownAt) < updateKeyGrace && k != "ctrl+c" {
		return nil, true
	}
	page := max(m.awayRoom()-1, 1)
	switch k {
	case "enter":
		return m.awayGo(), true
	case "esc", "^t h":
		a.open = false
	case "ctrl+l", needsChord, "ctrl+c":
		a.open = false
		return nil, k == needsChord && m.needs != nil // over that screen already: just leave
	case "up", "ctrl+p", "k":
		m.moveAway(-1)
	case "down", "ctrl+n", "j":
		m.moveAway(1)
	case "pgup":
		m.scrollAway(-page)
	case "pgdown", " ":
		m.scrollAway(page)
	case "a":
		a.all, a.scroll, a.sel = !a.all, 0, ""
	case "s":
		a.off = !a.off
		stats.Record("tui.away_auto", stats.Key)
		saveSettings(m.settings())
	}
	return nil, true
}

// awayGo goes to the row under the cursor: what needs you on the ^Y
// screen, a piece of work's session in the list, its one PR in the browser.
// With several PRs and no session it shows them.
func (m *model) awayGo() tea.Cmd {
	t, ok := m.awayAt()
	if !ok {
		m.away.open = false
		return nil
	}
	does := m.awayDoes(t)
	if does != awayExpands {
		m.away.open = false
	}
	switch does {
	case awayNeed:
		var cmd tea.Cmd
		if m.needs == nil {
			cmd = m.openNeeds()
		}
		m.prScr.filter.SetValue("")
		rows := m.screenRows()
		if i := slices.IndexFunc(rows, func(r screenRow) bool { return r.key == t.need }); i >= 0 {
			cmd = tea.Batch(cmd, m.selectRow(rows[i]))
		}
		return cmd
	case awaySelects:
		m.closeNeeds(true)
		m.selectSession(t.work.ID)
	case awayOpens:
		return openLinkCmd(t.work.PRs[0].URL)
	case awayExpands:
		m.away.all = !m.away.all
		m.showAwaySel()
	}
	return nil
}

// What Enter does on a row, in the hint row's words.
const (
	awayNeed    = "go to it"
	awaySelects = "go to the session"
	awayOpens   = "open the PR"
	awayExpands = "show its PRs"
	awayNoGo    = "close" // its session isn't listed any more
)

func (m model) awayDoes(t awayTarget) string {
	if t.need != "" {
		return awayNeed
	}
	if _, listed := m.itemAt(t.work.ID); listed && t.work.ID != "" {
		return awaySelects
	}
	switch prs := t.work.PRs; {
	case len(prs) == 1 && prs[0].URL != "":
		return awayOpens
	case len(prs) > 1 && !m.away.all:
		return awayExpands
	}
	return awayNoGo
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
	if len(s.Works())+len(s.Stuck) > 0 || s.Unwatched > 0 && raw.Watched {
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

const (
	awayNeedRows  = 5 // rows of what needs you before a shows them all
	awayStuckRows = 3
	awayMinWorks  = 3 // entries shown however short the screen is
)

func (m model) awayWidth() int { return min(max(m.width-8, 20), 100) }

// awayRoom is how many of awayLines show at once: the screen less the title
// row, the border, the popup's title and its hints, which count as if each
// were offered so that a row more or less never moves the rest.
func (m model) awayRoom() int {
	return max(m.height-6-len(awayHintRows(m.awayWidth(), awaySelects, "show less", "open by itself again")), 3)
}

// awayTarget is a row the cursor can be on: something that needs you, or a
// piece of work.
type awayTarget struct {
	need       string // needsRow.Key
	work       mcp.AwayWork
	first, end int // its lines
}

func (t awayTarget) key() string { return t.need + "\n" + t.work.Name + "\n" + t.work.Project }

// awayAt is the row the cursor is on, the first when the one it was on has
// gone; false with no rows.
func (m model) awayAt() (awayTarget, bool) {
	_, rows := m.awayDrawn(m.awayWidth())
	if len(rows) == 0 {
		return awayTarget{}, false
	}
	return rows[max(slices.IndexFunc(rows, func(t awayTarget) bool { return t.key() == m.away.sel }), 0)], true
}

func (m *model) scrollAway(by int) {
	m.away.scroll = min(max(m.away.scroll+by, 0), max(len(m.awayLines(m.awayWidth()))-m.awayRoom(), 0))
}

// moveAway moves the cursor a row; past either end it scrolls, so what is
// above the first row and below the last can be read.
func (m *model) moveAway(dir int) {
	_, rows := m.awayDrawn(m.awayWidth())
	i := max(slices.IndexFunc(rows, func(t awayTarget) bool { return t.key() == m.away.sel }), 0) + dir
	if i < 0 || i >= len(rows) {
		m.scrollAway(dir)
		return
	}
	m.away.sel = rows[i].key()
	m.showAwaySel()
}

// showAwaySel scrolls only as far as the cursor's row needs.
func (m *model) showAwaySel() {
	if t, ok := m.awayAt(); ok {
		m.away.scroll = max(min(m.away.scroll, t.first), t.end-m.awayRoom())
	}
	m.scrollAway(0)
}

// clickAway puts the cursor on the row at screen line y.
func (m *model) clickAway(x, y int) {
	box := m.awayPopup()
	top, left := overlayOrigin(lipgloss.Height(box), lipgloss.Width(box), m.width, m.height)
	line := y - top - 3 + m.away.scroll // under the border, the title and a blank row
	if x < left || x >= left+lipgloss.Width(box) || y-top-3 < 0 || y-top-3 >= m.awayRoom() {
		return
	}
	_, rows := m.awayDrawn(m.awayWidth())
	for _, t := range rows {
		if line >= t.first && line < t.end {
			m.away.sel = t.key()
		}
	}
}

func (m model) awayLines(width int) []string {
	lines, _ := m.awayDrawn(width)
	return lines
}

// awayDrawn is the popup's text, no line wider than width, and its rows.
// Unless all is asked for it fits the screen: what needs you, then as many
// pieces of work as there's room for, the rest named on one line.
func (m model) awayDrawn(width int) (lines []string, rows []awayTarget) {
	works := m.away.shown.Works()
	if m.away.all {
		return m.awayDraw(width, len(works), 0)
	}
	for _, text := range []int{2, 1} { // whole outcomes when there's room for them
		if lines, rows = m.awayDraw(width, len(works), text); len(lines) <= m.awayRoom() {
			return lines, rows
		}
	}
	for n := len(works) - 1; n >= min(awayMinWorks, len(works)); n-- {
		if lines, rows = m.awayDraw(width, n, 1); len(lines) <= m.awayRoom() {
			break
		}
	}
	return lines, rows
}

// awayDraw draws n pieces of work, each outcome on at most text rows (0: in
// full, with every PR).
func (m model) awayDraw(width, n, text int) (out []string, rows []awayTarget) {
	s, all := m.away.shown, m.away.all
	head := func(title, more string) {
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, ansi.Truncate("\033[1;90m"+title+"\033[0m  \033[90m"+more, width, "…")+"\033[0m")
	}
	add := func(t awayTarget, lines ...string) {
		t.first, t.end = len(out), len(out)+len(lines)
		rows, out = append(rows, t), append(out, lines...)
	}

	needs := m.needsRows()
	waiting := map[string]bool{}
	for _, r := range needs {
		waiting[r.Name] = true
	}
	if len(needs) > 0 {
		show := needs
		if !all && len(needs) > awayNeedRows+1 { // never one fewer than there are
			show = needs[:awayNeedRows]
		}
		if len(show) < len(needs) {
			head("needs you", fmt.Sprintf("%d of %d · ^Y lists them all", len(show), len(needs)))
		} else {
			head("needs you", fmt.Sprint(len(needs)))
		}
		col := 0
		for _, r := range show {
			col = max(col, ansi.StringWidth(r.Name))
		}
		col = min(col, max(width/3, 10))
		for _, r := range show {
			name := ansi.Truncate(r.Name, col, "…")
			if r.URL != "" {
				name = github.ShortName(r.Name, col)
			}
			l := "  \033[" + r.colour + "m" + r.mark + "\033[0m " + github.PadTo(name, col) + "  \033[90m" + r.Text
			add(awayTarget{need: r.Key()}, ansi.Truncate(l, width, "…")+"\033[0m")
		}
	}

	var stuck []mcp.AwayStuck // but what is above already
	total := 0
	for _, g := range s.Stuck {
		names := slices.DeleteFunc(slices.Clone(g.Names), func(n string) bool { return waiting[n] })
		if len(names) > 0 {
			stuck, total = append(stuck, mcp.AwayStuck{Why: g.Why, Names: names}), total+len(names)
		}
	}
	if len(stuck) > 0 {
		head("stuck", fmt.Sprint(total))
		for i, g := range stuck {
			if !all && i == awayStuckRows && len(stuck) > awayStuckRows+1 {
				out = append(out, fmt.Sprintf("  \033[90m+ %d more\033[0m", len(stuck)-i))
				break
			}
			names := strings.Join(g.Names, ", ")
			if !all && len(g.Names) > 3 {
				names = fmt.Sprintf("%s and %d more", strings.Join(g.Names[:3], ", "), len(g.Names)-3)
			}
			if l := "  " + g.Why + "  \033[90m" + names + "\033[0m"; all {
				out = append(out, wrapIndent("  ", "", g.Why+": "+names, width)...)
			} else {
				out = append(out, ansi.Truncate(l, width, "…")+"\033[0m")
			}
		}
	}

	if works := s.Works(); len(works) > 0 {
		more := fmt.Sprint(len(works))
		if n := len(s.Merged); n > 0 {
			more += " · " + plural(n, "PR") + " merged"
		}
		head("done", more)
		shown, rest := mcp.AwayPick(works, n)
		for i, w := range shown {
			if i > 0 {
				out = append(out, "")
			}
			add(awayTarget{work: w}, awayEntry(w, width, text)...)
		}
		if len(rest) > 0 {
			var names []string
			for _, w := range rest {
				names = append(names, w.Subject())
			}
			out = append(out, "", ansi.Truncate(fmt.Sprintf("  \033[90m+ %d more: %s", len(rest), strings.Join(names, ", ")), width, "…")+"\033[0m")
		}
	}

	note := func(style, text string) {
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, wrapIndent("", style, text, width)...)
	}
	if s.Quiet > 0 {
		note("\033[90m", plural(s.Quiet, "other session")+" finished without saying what came of it")
	}
	if s.Updated() {
		note("", fmt.Sprintf("ccs updated from v%s to v%s  \033[90m^L says what changed\033[0m", s.Version, state.Version))
	}
	if s.Unwatched > 0 {
		t := "ccs watch wasn't running for " + mcp.AwayFor(s.Unwatched) + " of this, so some of what happened may be missing"
		if s.Stopped {
			t += ". It had stopped when you came back"
		}
		note("\033[33m", t)
	}
	if s.Cut {
		note("\033[33m", "too much happened to read it all: the oldest is left out")
	}
	if len(out) == 0 {
		note("", "Nothing is left to tell.")
	}
	for _, t := range rows {
		if sel := m.away.sel; t.key() == sel || t.key() == rows[0].key() && !slices.ContainsFunc(rows, func(t awayTarget) bool { return t.key() == sel }) {
			out[t.first] = cursorFill("› "+strings.TrimPrefix(ansi.Strip(out[t.first]), "  "), width, true)
			break
		}
	}
	return out, rows
}

// awayEntry is a piece of work as a decision is drawn (decrows.go): what it
// was in bold, how it ended under it on at most text rows, or, with 0, in
// full with each PR.
func awayEntry(w mcp.AwayWork, width, text int) []string {
	out := []string{ansi.Truncate("  "+decSubject+w.Subject()+"\033[0m  "+detailDim+w.Facts(), width, "…") + "\033[0m"}
	room := max(width-len(decPad)-ansi.StringWidth(decArrow), 4)
	put := func(lead, s string, rows int) {
		for i, l := range clampLines(s, room, rows) {
			if i > 0 {
				lead = "  "
			}
			out = append(out, decPad+detailDim+lead+"\033[0m"+l)
		}
	}
	list := text == 0 && len(w.PRs) > 1
	if !list || !w.Titled() {
		put(decArrow, w.Text, cmp.Or(text, 100))
	}
	if list {
		for _, p := range w.PRs {
			put("· ", strings.TrimSpace(p.Name+"  "+p.Text), 100)
		}
	}
	return out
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
	all, auto, does := "", "don't open by itself", ""
	if m.awayHasMore(width) {
		all = "show all"
		if m.away.all {
			all = "show less"
		}
	}
	if m.away.off {
		auto = "open by itself again"
	}
	if t, ok := m.awayAt(); ok {
		does = m.awayDoes(t)
	}
	return awayHintRows(width, does, all, auto)
}

// awayHintRows is the hints with what Enter, a and s do; "" leaves a key out.
func awayHintRows(width int, does, all, auto string) []string {
	var pairs []string
	if does != "" {
		pairs = append(pairs, "↑↓", "choose", keyEnter, does)
	}
	if all != "" {
		pairs = append(pairs, "a", all)
	}
	pairs = append(pairs, "s", auto, keyEsc, "close")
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
