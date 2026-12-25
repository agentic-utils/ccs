package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// The needs-you screen (^T Y, "you"): everything waiting on you in one list,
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

// The groups, most pressing first.
const (
	needsQuestion = iota // attentionWaits
	needsAsked           // attentionAsked
	needsLogin           // attentionStuck, by a login that lapsed: only the user can fix it
	needsHalted          // attentionStuck, by anything else
	needsMerge           // a PR ready to merge
	needsStuck           // a PR that needs work, with no running session on it
	needsGroups
)

// needsRow is one thing waiting on you: a session's (id) or a PR's (url).
type needsRow struct {
	id, url    string
	group      int
	since      time.Time
	name, text string
	mark       string // its glyph
	colour     string
	done       bool // dealt with, kept while you're in the middle of something on it
}

func (r needsRow) key() string { return cmp.Or(r.url, r.id) }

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

// needsRows is everything waiting on you, in order: by group, the longest
// waiting first in each.
func (m *model) needsRows() []needsRow {
	var out []needsRow
	m.eachRunning(func(c transcript.Conversation) {
		id := c.SessionID
		r := needsRow{id: id, name: m.sessionName(c), since: m.chatStatus[id].Since}
		switch m.liveAttention(c) {
		case attentionWaits:
			if a, ok := m.heldAnswered[id]; ok && a.since.Equal(r.since) {
				return // answered from here: its status is yet to say so
			}
			r.group, r.mark, r.colour = needsQuestion, waitGlyph, waitColour
			switch h, held := m.heldPrompt[id]; {
			case held:
				r.since = h.At
			case m.launching[id].Name != "":
				r.since = m.launching[id].Since
			case !m.live[id]:
				r.since = m.starting[id].Since
			}
		case attentionAsked:
			r.group, r.mark, r.colour = needsAsked, askedGlyph, askedColour
		case attentionStuck:
			t := m.stuckTurn(c)
			r.group, r.mark, r.colour = needsHalted, stuckGlyph, stuckColour
			if t.Kind == mcp.StuckLogin {
				r.group = needsLogin
			}
			r.since = time.Now().Add(-t.For).Truncate(time.Minute)
		default: // done but unread is Tab's alone: it asks nothing of you
			return
		}
		r.text = notifyLine(m.needsText(c), 500)
		out = append(out, r)
	})
	repeats := m.boardRepeats()
	for i, pr := range m.board {
		if repeats[i] {
			continue
		}
		if r, ok := m.needsPR(pr); ok {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b needsRow) int {
		return cmp.Or(cmp.Compare(a.group, b.group), a.since.Compare(b.since), strings.Compare(a.key(), b.key()))
	})
	return out
}

// needsText is what c wants, in its own words: its question, what it wants
// to run, or the sentence its last message asks with.
func (m *model) needsText(c transcript.Conversation) string {
	id := c.SessionID
	if h, ok := m.heldPrompt[id]; ok {
		switch n := len(h.Questions); {
		case n == 1:
			return h.Questions[0].Question
		case n > 1:
			return fmt.Sprintf("%s (and %d more)", h.Questions[0].Question, n-1)
		}
		return h.Tool + ": " + h.Summary
	}
	switch {
	case m.launchStuck(c):
		return github.Capitalised(m.launchText(c))
	case m.waitSignal(c) == waitPrompt:
		return cmp.Or(firstLine(c.PendingAsk()), m.chatStatus[id].WaitingFor, "a menu or prompt in its tab")
	}
	if s := m.stuckText(c); s != "" {
		return s
	}
	if n := lastSaid(c.Messages); n >= 0 {
		return lastQuestion(c.Messages[n].Text)
	}
	return ""
}

// lastQuestion is the sentence text ends by asking, without its markdown. A
// very short one ("OK?") keeps the rest of its line.
func lastQuestion(text string) string {
	l := strings.NewReplacer("**", "", "`", "").Replace(lastLine(text))
	l = strings.TrimLeft(l, "#>-* ")
	from := 0
	for i := 0; i+2 < len(l); i++ {
		if strings.IndexByte(".!?", l[i]) >= 0 && l[i+1] == ' ' && len(l)-i-2 >= 12 {
			from = i + 2
		}
	}
	return l[from:]
}

// needsPR is pr's row, when it waits on you: ready to merge and not about to
// merge by itself, or in need of work with no running session on it.
func (m *model) needsPR(pr github.PRRow) (needsRow, bool) {
	p := m.prs[pr.PR]
	if p.State != "OPEN" || p.Draft {
		return needsRow{}, false
	}
	r := needsRow{url: pr.PR, name: github.PRName(pr.PR)}
	r.mark, r.colour = prLook(p)
	r.since, _ = time.Parse(time.RFC3339, cmp.Or(p.UpdatedAt, p.CreatedAt, pr.CreatedAt))
	switch g, _ := p.Status(); {
	case g == github.PRReady: // never one GitHub will merge by itself
		r.group, r.text = needsMerge, "Ready to merge: "+github.ShortTitle(p)
	case g == github.PRFix && len(pr.Owners) == 0 && (pr.OpenedBy == nil || !m.live[pr.OpenedBy.Session]):
		r.group, r.text = needsStuck, github.Capitalised(p.ShortStatus())+", no session on it: "+github.ShortTitle(p)
	default:
		return needsRow{}, false
	}
	return r, true
}

// needsPRs is the rows that are PRs, for marking.
func (m model) needsPRs() []linkItem {
	var out []linkItem
	if m.needs != nil {
		for _, r := range m.needs.rows {
			if r.url != "" && !r.done {
				out = append(out, linkItem{url: r.url})
			}
		}
	}
	return out
}

// needsAt is the index of the row under the cursor, -1 for none.
func (m model) needsAt() int {
	return slices.IndexFunc(m.needs.rows, func(r needsRow) bool { return r.key() == m.needs.sel })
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
	return !ok || r.id == ""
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
	s.sel = r.key()
	if r.id != "" {
		m.selectSession(r.id)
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
	if r.url != "" {
		_, acting := m.prActing[r.url]
		return acting || m.prAsk != nil || m.prMergesWait != nil
	}
	return m.selectedSession() == r.id && strings.TrimSpace(m.chatInput.Value()) != ""
}

// syncNeeds brings the rows up to date, from Update. The row under the
// cursor keeps its line on screen, so an arrival above it scrolls the list
// rather than move it. One that is dealt with gives way to the next.
func (m *model) syncNeeds() {
	s := m.needs
	was, rows := m.needsAt(), m.needsRows()
	find := func(key string) int {
		return slices.IndexFunc(rows, func(r needsRow) bool { return r.key() == key })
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
			if j := find(s.rows[i].key()); j >= 0 {
				at = j + 1
				break
			}
		}
		rows = slices.Insert(rows, at, r)
	default:
		s.note = m.needsOutcome(s.rows[was])
		at, moved = len(rows)-1, true
		for _, r := range s.rows[was+1:] {
			if j := find(r.key()); j >= 0 {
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
	} else if at >= 0 && rows[at].id != "" && rows[at].id != m.selectedSession() {
		m.needsSelect(at) // something else moved the list's selection
	}
	if at >= 0 && len(rows) > 0 {
		s.top = max(at-line, at-m.needsHeight()+1, 0)
	}
}

// needsOutcome is what to say of a row that has just gone: the answer or PR
// action that dealt with it, "" when it went by itself.
func (m model) needsOutcome(r needsRow) string {
	if o, ok := m.prDone[r.url]; ok && r.url != "" {
		return o.note
	}
	if r.id != "" && m.heldNoteFor == r.id {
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
	case "ctrl+p", "ctrl+n", "tab", "shift+tab", "ctrl+c":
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
	case "^t y":
		m.closeNeeds(true)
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
	case m.chatFocus, m.run != nil && m.run.asking, strings.HasPrefix(k, "^"):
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
		if msg.Y >= listTop && msg.Y < listTop+listHeight && i < len(m.needs.rows) && m.needs.rows[i].key() != m.needs.sel {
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
			n[r.group]++
		}
	}
	var parts []string
	marked := m.markedText()
	for g, words := range [needsGroups][2]string{
		{"question", "questions"}, {"asked", "asked"}, {"login lapsed", "logins lapsed"}, {"stuck", "stuck"},
		{"PR to merge", "PRs to merge"}, {"PR with no session", "PRs with no session"},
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
		nameW = max(nameW, ansi.StringWidth(r.name))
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
	if !r.since.IsZero() {
		age = strings.TrimSuffix(transcript.FormatAgo(r.since.UTC().Format(time.RFC3339), now), " ago")
	}
	name := r.name
	if r.url != "" {
		name = github.ShortName(name, nameW)
	} else if ansi.StringWidth(name) > nameW {
		name = ansi.Truncate(name, nameW, "…")
	}
	mark, text := r.mark, r.text
	if r.done {
		mark, text = "·", "dealt with · "+text
	}
	room := max(m.width-nameW-13, 1)
	age, name, text = fmt.Sprintf("%4s", age), github.PadTo(name, nameW), ansi.Truncate(text, room, "…")
	if r.key() == m.needs.sel {
		return "\033[1;7m " + padRight("›"+m.markCell(r.url)+mark+" "+age+"  "+name+"  "+text, m.width-1) + "\033[0m"
	}
	return "  " + m.markCell(r.url) + "\033[" + r.colour + "m" + mark + "\033[0m \033[90m" + age + "\033[0m  " + name + "  " + text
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
	case !m.needsNoSession():
		own = []string{keyEnter, "its tab"}
	}
	return slices.Insert(pairs, 2, own...)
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
		add(keyEnter, "read it on the PR screen: its conversation and diff")
		if merge != "" {
			add("^X M", merge+" (asks first when something holds it back)")
		}
		if m.markHints() != "" {
			add("space", "mark or unmark a PR to merge with others; ^X A every ready one")
			add("^X M", "with PRs marked: merge them, after one question listing them all")
		}
		if draft != "" {
			add("^X D", "turn it to a draft, or back to ready")
		}
		if closing != "" {
			add("^X C", closing+" it; ^Z takes it back")
		}
		add("^X O", "open it in the browser")
		add("^X S", "go to the session that owns it")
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
	add("^T Y", "close it, staying on this one's session")
	add("^G", "every open PR of yours")
	add("?", "this help")
	add("^C", "quit")
	return out
}

// needsWebNote is what the web page shows while the screen is open.
var needsWebNote = []string{"", "  The needs-you screen is open in the terminal; this page doesn't have it.  ", "  \033[90m" + hints(keyEsc, "close it there", keyTab, "then goes through what needs you here") + "\033[0m  ", ""}
