package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// The needs-you screen (^Y, "you"): everything waiting on you in one list,
// most pressing first (needsRows): questions and permission prompts, then
// sessions whose last message asks something, then those a lapsed login
// stopped (login.go) and the other stuck ones (stuck.go), all by Tab's own
// rule (liveAttention), then PRs ready to merge and PRs that need work with no
// running session on them. The list takes the sidebar's place, across the top
// (listLayout, sidebarWidth), and what is under it is the list's own pane for
// the row's session: its conversation and its held menu, read-only question
// or message box, drawn and answered by the code that always does
// (held.go, menu.go, chat.go), because moving to a session's row selects that
// session. A PR's row shows its details and takes ^X M/D/C/O/S as ^G does
// (practions.go); no session is selected as far as the pane and the keys go
// (needsNoSession), and PRs are marked and merged together as there
// (prbatch.go). They are the ones ccs watch's file already gave the PR screen
// (m.board), so the screen asks GitHub nothing.
//
// The rows are worked out in Update (syncNeeds), only while the screen is
// open, and never while drawing. A new one takes its place in the order, but
// the row under the cursor stays on its line: the list scrolls instead. Once
// the row under the cursor is dealt with, the next one is selected behind
// heldGuard, so a key still being typed never answers it; while you are in
// the middle of something on it (needsHold) it stays, marked done.

// needsScreen is the screen's state; nil while it's closed.
type needsScreen struct {
	rows    []needsRow
	sel     string    // the row under the cursor, by key
	top     int       // the first row in view
	back    string    // the session selected when it opened: Esc goes back to it
	movedAt time.Time // when ccs, not you, last moved the cursor: keys wait (needsGuard)
	minute  int64     // the minute the rows were last worked out in
	note    string    // what became of the last row, until the next key
}

// The groups, in order, and what is in each are mcp's (needsyou.go), shared
// with ccs serve's page.
const (
	needsQuestion = mcp.NeedQuestion
	needsAsked    = mcp.NeedAsked
	needsLogin    = mcp.NeedLogin
	needsHalted   = mcp.NeedHalted
	needsMerge    = mcp.NeedMerge
	needsStuck    = mcp.NeedNoOwner
	needsGroups   = mcp.NeedGroups
)

// needsRow is one thing waiting on you, as the screen draws it.
type needsRow struct {
	mcp.Need
	mark, colour string // its glyph
	done         bool   // dealt with, kept while you're in the middle of something on it
}

// eachRunning calls look for each listed session that is running or still
// starting in its tab, a few dozen at most: the only ones that can be in
// Tab's first four tiers (liveAttention).
func (m *model) eachRunning(look func(transcript.Conversation)) {
	visit := func(id string) {
		if i, ok := m.itemAt(id); ok { // else running, but not listed
			look(m.items[i].conv)
		}
	}
	for id, live := range m.live {
		if live {
			visit(id)
		}
	}
	for id := range m.launching {
		if !m.live[id] {
			visit(id)
		}
	}
	for id := range m.starting {
		if _, launch := m.launching[id]; !launch && !m.live[id] {
			visit(id)
		}
	}
}

// needSession is what the list knows of c, for the shared rule.
func (m *model) needSession(c transcript.Conversation) mcp.NeedSession {
	id := c.SessionID
	s := mcp.NeedSession{Conv: c, Live: m.live[id], Stat: m.chatStatus[id], Start: m.procStart(c), Answered: m.heldAnswered[id].since}
	s.Held, s.IsHeld = m.heldPrompt[id]
	if t, ok := m.launching[id]; ok {
		s.Starting = t.Since
	} else if r, ok := m.starting[id]; ok {
		s.Starting = r.Since
	}
	return s
}

// needGroup is c's group, mcp.NeedNone for nothing.
func (m *model) needGroup(c transcript.Conversation) int {
	s := m.needSession(c)
	return s.Group(time.Now(), func() (int, int) { return len(m.runningTasks(c)), m.runningSubagents(c) })
}

// needsRows is everything waiting on you, in order (mcp.CompareNeeds).
func (m *model) needsRows() []needsRow {
	var out []needsRow
	m.eachRunning(func(c transcript.Conversation) {
		s := m.needSession(c)
		n, ok := s.Need(time.Now(), func() (int, int) { return len(m.runningTasks(c)), m.runningSubagents(c) }, m.loginLapses)
		if !ok {
			return
		}
		r := needsRow{Need: n, mark: stuckGlyph, colour: stuckColour}
		switch n.Group {
		case needsQuestion:
			r.mark, r.colour = waitGlyph, waitColour
		case needsAsked:
			r.mark, r.colour = askedGlyph, askedColour
		}
		out = append(out, r)
	})
	repeats := m.boardRepeats()
	for i, pr := range m.board {
		if repeats[i] {
			continue
		}
		p := m.prs[pr.PR]
		if n, ok := mcp.NeedPR(pr, p, m.sessionRuns); ok {
			r := needsRow{Need: n}
			r.mark, r.colour = prLook(p)
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b needsRow) int { return mcp.CompareNeeds(a.Need, b.Need) })
	return out
}

// needsPRs is the rows that are PRs, for marking.
func (m model) needsPRs() []linkItem {
	var out []linkItem
	if m.needs != nil {
		for _, r := range m.needs.rows {
			if r.URL != "" && !r.done {
				out = append(out, linkItem{url: r.URL})
			}
		}
	}
	return out
}

// needsAt is the index of the row under the cursor, -1 for none.
func (m model) needsAt() int {
	return slices.IndexFunc(m.needs.rows, func(r needsRow) bool { return r.Key() == m.needs.sel })
}

// needsSel is the row under the cursor.
func (m model) needsSel() (needsRow, bool) {
	if i := m.needsAt(); i >= 0 {
		return m.needs.rows[i], true
	}
	return needsRow{}, false
}

// needsNoSession: the needs-you screen is open and the row under its cursor
// isn't a session's (a PR's, or there is none), so nothing may act on or draw
// the list's selection.
func (m model) needsNoSession() bool {
	if m.needs == nil {
		return false
	}
	r, ok := m.needsSel()
	return !ok || r.ID == ""
}

// openNeeds opens the screen on its first row, with the search cleared:
// it filters the list, and what it hides may need you too.
func (m *model) openNeeds() {
	if m.textInput.Value() != "" {
		m.clearSearchKeepingSelection()
	}
	m.searchPending = false
	m.needs = &needsScreen{back: m.selectedSession(), minute: time.Now().Unix() / 60}
	m.needs.rows = m.needsRows()
	m.needsSelect(0)
}

// closeNeeds closes the screen: back to the session selected before it
// opened, or, with stay, on the row's own.
func (m *model) closeNeeds(stay bool) {
	s := m.needs
	if s == nil {
		return
	}
	m.needs = nil
	m.dropMarks()
	m.popChord, m.prAsk, m.prActNote, m.prActBad, m.prMergesWait = false, nil, "", false, nil
	if _, listed := m.itemAt(s.back); !stay && listed && s.back != m.selectedSession() {
		m.selectSession(s.back)
	}
}

// needsSelect puts the cursor on row i (none when there is no such row),
// selecting its session.
func (m *model) needsSelect(i int) {
	s := m.needs
	if i < 0 || i >= len(s.rows) {
		s.sel, s.top = "", 0
		m.chatFocus, m.heldFocus = false, false
		return
	}
	r := s.rows[i]
	s.sel = r.Key()
	if r.ID != "" {
		m.selectSession(r.ID)
	} else {
		m.chatFocus, m.heldFocus = false, false
	}
	m.needsScroll(i)
}

// needsScroll keeps row i in view, with no blank rows under the last one.
func (m *model) needsScroll(i int) {
	s, h := m.needs, m.needsHeight()
	s.top = max(min(s.top, i, len(s.rows)-h), 0)
	s.top = max(s.top, i-h+1)
}

// needsMove moves the cursor dir rows, dropping a row that is done with.
func (m *model) needsMove(dir int) {
	s := m.needs
	i := m.needsAt()
	if i < 0 {
		m.needsSelect(0)
		return
	}
	if s.rows[i].done {
		s.rows = slices.Delete(slices.Clone(s.rows), i, i+1)
		if dir > 0 {
			dir--
		}
	}
	m.needsSelect(min(max(i+dir, 0), len(s.rows)-1))
}

// needsHold: you're in the middle of something on the row under the cursor,
// so it stays there though it is dealt with: a message being written, a
// PR's question or action, a chord, or a popup or prompt over the screen.
func (m model) needsHold(r needsRow) bool {
	if m.chording() || m.popChord || m.prompting() || m.popupOpen() || m.prScr != nil {
		return true
	}
	if r.URL != "" {
		_, acting := m.prActing[r.URL]
		return acting || m.prAsk != nil || m.prMergesWait != nil
	}
	return m.selectedSession() == r.ID && strings.TrimSpace(m.chatInput.Value()) != ""
}

// syncNeeds brings the rows up to date, from Update. The row under the
// cursor keeps its line on screen, so an arrival above it scrolls the list
// rather than move it. One that is dealt with gives way to the next.
func (m *model) syncNeeds() {
	s := m.needs
	was, rows := m.needsAt(), m.needsRows()
	find := func(key string) int {
		return slices.IndexFunc(rows, func(r needsRow) bool { return r.Key() == key })
	}
	at, moved := find(s.sel), false
	switch {
	case at >= 0:
	case was < 0: // an empty screen: its first arrival, if there is one
		if len(rows) > 0 {
			at, moved = 0, true
		}
	case m.needsHold(s.rows[was]):
		r := s.rows[was]
		r.done = true
		at = 0
		for i := was - 1; i >= 0; i-- { // after the nearest row above it still there
			if j := find(s.rows[i].Key()); j >= 0 {
				at = j + 1
				break
			}
		}
		rows = slices.Insert(rows, at, r)
	default:
		s.note = m.needsOutcome(s.rows[was])
		at, moved = len(rows)-1, true
		for _, r := range s.rows[was+1:] {
			if j := find(r.Key()); j >= 0 {
				at = j
				break
			}
		}
	}
	line := max(was-s.top, 0)
	s.rows = rows
	if moved {
		m.needsSelect(at)
		s.movedAt = heldNow()
		m.heldAutoAt = s.movedAt // selecting it cleared this: a held menu keeps its own guard
	} else if at >= 0 && rows[at].ID != "" && rows[at].ID != m.selectedSession() {
		m.needsSelect(at) // something else moved the list's selection
	}
	if at >= 0 && len(rows) > 0 {
		s.top = max(at-line, at-m.needsHeight()+1, 0)
	}
}

// needsOutcome is what to say of a row that has just gone: the answer or PR
// action that dealt with it, "" when it went by itself.
func (m model) needsOutcome(r needsRow) string {
	if o, ok := m.prDone[r.URL]; ok && r.URL != "" {
		return o.note
	}
	if r.ID != "" && m.heldNoteFor == r.ID && m.heldNoteAt == "" {
		return m.heldNote
	}
	return ""
}

// needsGuard drops a key pressed just after ccs moved the cursor, as
// heldPaneKey does on a held menu: it was meant for the row before (Esc too:
// it would have left that row's menu, not the screen). Moving and quitting
// still work, and text goes into the row's message box, where it is seen and
// can be taken back: only the Enter that would send it is dropped.
func (m *model) needsGuard(msg tea.KeyMsg, prevKey time.Time) bool {
	s, k := m.needs, msg.String()
	if s == nil || s.movedAt.IsZero() || m.popupOpen() || m.prompting() || m.prScr != nil {
		return false
	}
	switch k {
	case "ctrl+p", "ctrl+n", "tab", "shift+tab", "ctrl+c", "ctrl+y":
		s.movedAt = time.Time{}
		return false
	}
	if m.needsTypes(msg) {
		return false
	}
	now := heldNow()
	if now.Sub(s.movedAt) < heldGuard || now.Sub(prevKey) < heldGuardGap {
		s.note = "paused: ccs just moved to this one, so that key was dropped; press it again"
		return true
	}
	s.movedAt = time.Time{}
	return false
}

// needsTypes says msg is text for the row's message box: the row is a
// session's whose box is on screen, focused or not. ? on an empty box is help.
func (m model) needsTypes(msg tea.KeyMsg) bool {
	if msg.Type != tea.KeyRunes && msg.Type != tea.KeySpace || msg.Alt || m.chording() {
		return false
	}
	if m.run != nil && m.run.asking || !m.selectedLive() || m.boxHidden() {
		return false
	}
	return msg.String() != "?" || m.chatFocus && m.chatInput.Value() != ""
}

// needsKey takes the keys the screen has for itself: moving, leaving and a
// PR's. done is false for a key that goes on to the list's own handling, which
// acts on the row's session. Text goes to the row's message box, focusing it
// (it isn't after a visit to the session's tab); a key with nothing to do here
// is dropped: there is no search to type into.
func (m model) needsKey(k string, msg tea.KeyMsg) (model, tea.Cmd, bool) {
	s := m.needs
	s.note = ""
	if m.prAsk != nil || (m.prMergesWait != nil && k == "esc") {
		if k == "ctrl+c" {
			return m, nil, false
		}
		return m.prPopKey(k)
	}
	switch k {
	case needsChord:
		m.toggleNeeds()
		return m, nil, true
	case "ctrl+c", "ctrl+g", "ctrl+l", "ctrl+r", "ctrl+z":
		return m, nil, false
	case "ctrl+p", "ctrl+n", "up", "down", "tab", "shift+tab":
		m.errorMsg = ""
		m.keySeen()
		m.needsMove(map[bool]int{true: -1, false: 1}[k == "ctrl+p" || k == "up" || k == "shift+tab"])
		return m, nil, true
	}
	if m.needsNoSession() {
		return m.needsPRKey(k)
	}
	switch {
	case m.chatFocus, m.run != nil && m.run.asking, isChord(k):
		return m, nil, false // the message box's, a command's result's, or a chord
	case k == "esc":
		m.closeNeeds(false)
		return m, nil, true
	case m.needsTypes(msg):
		m.chatFocus = true
		return m, nil, false
	}
	switch k {
	case "enter", "pgup", "pgdown", "shift+up", "shift+down", "ctrl+o", "ctrl+f", "ctrl+s", "?":
		return m, nil, false
	}
	return m, nil, true
}

// needsPRKey is a key on a PR's row, or on an empty screen.
func (m model) needsPRKey(k string) (model, tea.Cmd, bool) {
	m.keySeen()
	u := m.prRow()
	if letter, ok := strings.CutPrefix(k, "^x "); ok {
		if u != "" && len(letter) == 1 && strings.Contains("mdcosa", letter) {
			m.popChord = true
			return m.prPopKey(letter)
		}
		return m, nil, true // the session chords have no session here
	}
	switch k {
	case "esc":
		m.closeNeeds(false)
		return m, nil, true
	case "enter":
		if u == "" {
			return m, nil, true
		}
		stats.Record("tui.all_prs", stats.Key)
		open := m.openPRScreen()
		return m, tea.Batch(open, m.selectPR(u)), true
	case " ":
		m.markPR()
		return m, nil, true
	case "?":
		return m, nil, false
	case "^t c": // copies the selected session's reply, and none is shown
		return m, nil, true
	}
	return m, nil, !strings.HasPrefix(k, "^t ")
}

// needsMouse is the mouse over the list: the wheel moves the cursor a row, a
// click puts it on the row under the pointer.
func (m model) needsMouse(msg tea.MouseMsg, listTop, listHeight int) model {
	if m.prAsk != nil {
		return m // the question is about this row
	}
	switch msg.Button {
	case tea.MouseButtonWheelUp:
		m.needsMove(-1)
	case tea.MouseButtonWheelDown:
		m.needsMove(1)
	case tea.MouseButtonLeft:
		i := msg.Y - listTop + m.needs.top
		if msg.Y >= listTop && msg.Y < listTop+listHeight && i < len(m.needs.rows) && m.needs.rows[i].Key() != m.needs.sel {
			m.needsMove(i - m.needsAt())
		}
	}
	return m
}

// needsPaneMin is the rows the pane under the list keeps while the list still
// has more than its least 3: enough for a permission prompt's command and all
// its answers on a terminal of 24 rows.
const needsPaneMin = 17

// needsHeight is the rows the list takes: as many as it has, from 3 to two
// fifths of the screen under the header, at most 14, leaving needsPaneMin.
func (m model) needsHeight() int {
	head := 3 // the title, the counts, a rule
	if m.errorMsg != "" {
		head++
	}
	under := max(m.height-head-1, 1) // less the rule under the list
	return min(max(min(len(m.needs.rows), under*2/5, 14, under-needsPaneMin), 3), under)
}

// needsHeading is the counts row, in the search row's place.
func (m model) needsHeading(width int) string {
	s := m.needs
	if s.note != "" {
		return "  \033[90m" + ansi.Truncate(s.note, max(width-3, 1), "…") + "\033[0m"
	}
	var n [needsGroups]int
	for _, r := range s.rows {
		if !r.done {
			n[r.Group]++
		}
	}
	var parts []string
	marked := m.markedText()
	for g, words := range [needsGroups][2]string{
		needsQuestion: {"question", "questions"}, needsAsked: {"asked", "asked"}, needsLogin: {"login lapsed", "logins lapsed"}, needsHalted: {"stuck", "stuck"},
		needsMerge: {"PR to merge", "PRs to merge"}, needsStuck: {"PR with no session", "PRs with no session"},
	} {
		if n[g] > 0 {
			parts = append(parts, countOf(n[g], words[0], words[1]))
			if g == needsMerge {
				parts[len(parts)-1] += marked
				marked = ""
			}
		}
	}
	what := "nothing"
	if len(parts) > 0 {
		what = strings.Join(parts, " · ")
	}
	what += marked // on others, or gone from the list since
	if len(m.board) == 0 && !m.boardWatching {
		what += " \033[90m· no PRs here without ccs watch"
	}
	return ansi.Truncate("  \033[1mneeds you\033[0m "+what, max(width-1, 1), "…") + "\033[0m"
}

// countOf is n and the word for that many.
func countOf(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// needsView is the screen under the title rows: the list, a rule saying what
// is out of view, and the row's pane.
func (m model) needsView() string {
	_, h, top := m.listLayout()
	s := m.needs
	nameW := 0
	for _, r := range s.rows {
		nameW = max(nameW, ansi.StringWidth(r.Name))
	}
	nameW = min(nameW, max(m.width/4, 12))
	now := frameNow()
	lines := make([]string, h, m.height)
	for i := range lines {
		if at := s.top + i; at < len(s.rows) {
			lines[i] = m.needsLine(s.rows[at], nameW, now)
		}
	}
	if len(s.rows) == 0 {
		lines[0] = "  Nothing needs you."
	}
	rule := ""
	if s.top > 0 {
		rule += fmt.Sprintf(" ↑ %d more ", s.top)
	}
	if below := len(s.rows) - s.top - h; below > 0 {
		rule += fmt.Sprintf(" ↓ %d more ", below)
	}
	if rule != "" {
		rule = "──" + rule
	}
	lines = append(lines, "\033[90m"+rule+strings.Repeat("─", max(m.width-ansi.StringWidth(rule), 0))+"\033[0m")
	return strings.Join(append(lines, m.needsPane(max(m.height-top, 0))...), "\n")
}

// needsLine is one row: its mark, how long it has waited, whose it is and
// what is wanted, which gets the room left.
func (m model) needsLine(r needsRow, nameW int, now time.Time) string {
	age := ""
	if !r.Since.IsZero() {
		age = strings.TrimSuffix(transcript.FormatAgo(r.Since.UTC().Format(time.RFC3339), now), " ago")
	}
	name := r.Name
	if r.URL != "" {
		name = github.ShortName(name, nameW)
	} else if ansi.StringWidth(name) > nameW {
		name = ansi.Truncate(name, nameW, "…")
	}
	mark, text := r.mark, r.Text
	if r.done {
		mark, text = "·", "dealt with · "+text
	}
	room := max(m.width-nameW-13, 1)
	age, name, text = fmt.Sprintf("%4s", age), github.PadTo(name, nameW), ansi.Truncate(text, room, "…")
	if r.Key() == m.needs.sel {
		return "\033[1;7m " + padRight("›"+m.markCell(r.URL)+mark+" "+age+"  "+name+"  "+text, m.width-1) + "\033[0m"
	}
	return "  " + m.markCell(r.URL) + "\033[" + r.colour + "m" + mark + "\033[0m \033[90m" + age + "\033[0m  " + name + "  " + text
}

// needsPane is the pane under the list, h rows: the session's own, or the
// PR's details with its keys at the bottom.
func (m model) needsPane(h int) []string {
	if !m.needsNoSession() {
		return m.sessionPane(h)
	}
	u := m.prRow()
	if u == "" {
		return make([]string, h)
	}
	p := m.prs[u]
	width := max(m.width-4, 10)
	var lines []string
	for _, n := range m.prNotes(linkItem{url: u}, p) {
		if n.label == "title" {
			for _, l := range wrapPlain(n.value, width) {
				lines = append(lines, "  \033[1m"+l+"\033[0m")
			}
			continue
		}
		lines = append(lines, n.lines("  ", width, true)...)
	}
	foot := m.prActLines(width)
	room := max(h-len(foot)-1, 0)
	for len(lines) < room {
		lines = append(lines, "")
	}
	lines = append(lines[:room], "")
	for _, l := range foot {
		lines = append(lines, "  "+l)
	}
	return lines[max(len(lines)-h, 0):]
}

// needsHints is the title row's keys while the screen is open.
func (m model) needsHints() []string {
	pairs := []string{"^P/N", "move", keyEsc, "back", "?", "help"}
	var own []string
	switch {
	case m.heldKeysActive():
		pairs[3], own = "leave the menu", []string{keyEnter, "answer"}
	case m.chatFocus && strings.TrimSpace(m.chatInput.Value()) != "":
		pairs[3], own = "leave the box", []string{keyEnter, "send"}
	case m.chatFocus:
		pairs[3], own = "leave the box", []string{keyEnter, "its tab"}
	case m.prRow() != "":
		own = []string{keyEnter, "read it"}
	case m.selectedLive() && !m.boxHidden():
		own = []string{keyEnter, "write to it"}
	case m.heldHere():
		own = []string{keyEnter, "answer it here"} // as the pane's own hint row says
	case !m.needsNoSession():
		own = []string{keyEnter, "its tab"}
	}
	return slices.Insert(pairs, 2, own...)
}

// needsChord is ^Y as the key handling sees it: ^T Y, its key before, which
// still works and is shown nowhere.
const needsChord = "^t y"

// toggleNeeds is ^Y: open the screen, or close it on its row's session.
func (m *model) toggleNeeds() {
	if m.needs != nil {
		m.closeNeeds(true)
		return
	}
	stats.Record("tui.needs_you", stats.Key)
	m.openNeeds()
}

// needsShortcuts is the ? help while the screen is open.
func (m model) needsShortcuts() [][2]string {
	out := [][2]string{{"", "needs you"},
		{"^P/N tab", "the next or previous one (↑↓ too, unless a question's menu has them)"}}
	add := func(k, what string) { out = append(out, [2]string{k, what}) }
	_, _, held := m.selectedHeld()
	switch {
	case m.needsNoSession() && m.prRow() != "":
		merge, draft, closing := prKeys(m.prs[m.prRow()])
		name := github.PRName(m.prRow()) // the palette lists these over the row they act on
		add(keyEnter, "read it on the PR screen: its conversation and diff")
		if n := len(m.prMarks); n > 0 {
			add("^X M", "merge the "+strconv.Itoa(n)+" marked: lists them and asks first")
		} else if merge != "" {
			add("^X M", merge+" "+name+" (asks first when something holds it back)")
		}
		if m.markHints() != "" {
			add("space", "mark or unmark a PR to merge with others; ^X A every ready one; ^X M merges the marked")
		}
		if draft != "" {
			add("^X D", "turn "+name+" to a draft, or back to ready")
		}
		if closing != "" {
			add("^X C", closing+" "+name+"; ^Z takes it back")
		}
		add("^X O", "open "+name+" in the browser")
		add("^X S", "go to the session that owns "+name)
	case m.needsNoSession():
	case held:
		add("→ "+keyEnter, "answer its prompt here, in the same menu as in the list")
		add("^X O", "go to its tab")
	default:
		add(keyEnter, "message it from its box; on an empty box, or a question only its tab has, go to its tab")
		add("^X O", "go to its tab")
	}
	if !m.needsNoSession() {
		add("pgup/dn", "scroll its conversation")
	}
	add(keyEsc, "leave the box or menu, then the screen, back to the session you were on")
	add("^Y", "close it, staying on this one's session")
	add("^G", "every open PR of yours")
	add("?", "this help")
	add("^C", "quit")
	return out
}

// needsWebNote is what the web page shows while the screen is open.
var needsWebNote = []string{"", "  The needs-you screen is open in the terminal; this page doesn't have it.  ", "  \033[90m" + hints(keyEsc, "close it there", keyTab, "then goes through what needs you here") + "\033[0m  ", ""}
