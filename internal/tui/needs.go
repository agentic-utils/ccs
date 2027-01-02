package tui

import (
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

// The needs-you screen (^Y): everything waiting on you in one list, most
// pressing first (needsRows): questions and permission prompts, then
// sessions whose last message asks something, then those a lapsed login
// stopped (login.go) and the other stuck ones (stuck.go), all by Tab's own
// rule (liveAttention), then PRs ready to merge and PRs that need work with no
// running session on them.
//
// It is the PR screen (prscreen.go) with other rows: m.prScr is open, and
// m.needs beside it gives the list its rows (needsScreenRows). So the list,
// its filter, its scrolling and the mouse, a PR's pane and all of its keys are
// that screen's own. What is here is the rows, and the session rows' right
// side, which is the main view's own pane (sessionPane): selecting such a row
// selects its session, and the geometry the pane is drawn, clicked and
// scrolled by (listLayout, sidebarWidth, paneEnd) says it is beside this list.
// A session's pane has the keys once Enter or → gives them to it
// (enterSession), as a PR's does; its keys are then the main view's
// (needsPasses, held.go, menu.go, chat.go).
//
// The rows are worked out in Update (syncNeeds), only while the screen is
// open, and never while drawing. A new one takes its place in the order, but
// the row under the cursor stays on its line: the list scrolls instead. Once
// the row under the cursor is dealt with, the next one is selected, the list
// has the keys, and heldGuard drops a key still being typed; while you are in
// the middle of something on it (needsHold) it stays, marked done.

// needsScreen is what the screen has beyond the PR screen's own state; nil
// while it's closed.
type needsScreen struct {
	usagePause string // one line shared by all sessions waiting for a limit reset

	rows    []needsRow
	sel     string    // the row under the cursor, by key
	back    string    // the session selected when it opened: Esc goes back to it
	inFor   string    // the held prompt whose menu was given the keys, "" for the message box
	movedAt time.Time // when ccs, not you, last moved the cursor or the keys: keys wait (needsGuard)
	minute  int64     // the minute the rows were last worked out in
	noteBad bool
	note    string // what became of the last row, until the next key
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
	opened       time.Time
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
	return s.Group(frameNow(), func() (int, int) { return len(m.runningTasks(c)), m.runningSubagents(c) })
}

// needsRows is everything waiting on you, in order (mcp.CompareNeeds).
func (m *model) needsRows() []needsRow {
	var out []needsRow
	var soonest time.Time
	paused := 0
	now := frameNow()
	m.eachRunning(func(c transcript.Conversation) {
		s := m.needSession(c)
		if s.Live && c.UsagePaused(now) && !s.IsHeld && s.Stat.Status != "waiting" {
			paused++
			if soonest.IsZero() || c.UsageReset.Before(soonest) {
				soonest = c.UsageReset
			}
			return
		}
		n, ok := s.Need(now, func() (int, int) { return len(m.runningTasks(c)), m.runningSubagents(c) }, m.loginLapses)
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
	if m.needs != nil {
		m.needs.usagePause = ""
		if paused > 0 {
			m.needs.usagePause = plural(paused, "session") + " " + transcript.UsagePauseText(soonest, now)
			if paused > 1 && soonest.After(now) {
				m.needs.usagePause = plural(paused, "session") + " paused by the usage limit · first reset " + soonest.Local().Format("Mon 2 Jan 15:04")
			}
		}
	}
	repeats := m.boardRepeats()
	for i, pr := range m.board {
		if repeats[i] {
			continue
		}
		p := m.prs[pr.PR]
		if m.asides[pr.PR].Set != 0 {
			continue
		}
		if n, ok := mcp.NeedPR(pr, p, m.sessionRuns); ok {
			r := needsRow{Need: n}
			r.opened, _ = time.Parse(time.RFC3339, pr.CreatedAt)
			r.mark, r.colour = prLook(p)
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b needsRow) int {
		if m.prOldest && a.Group == b.Group && a.URL != "" && b.URL != "" {
			if order := compareOpened(a.opened, b.opened); order != 0 {
				return order
			}
		}
		return mcp.CompareNeeds(a.Need, b.Need)
	})
	return out
}

// needsHeads are the groups' headings in the list, and needsSays what a
// session's row says before how long.
var (
	needsHeads = [needsGroups]string{needsQuestion: "waiting", needsAsked: "asked you", needsLogin: "login lapsed", needsHalted: "stuck",
		needsMerge: "PRs to merge", needsStuck: "PRs with no session"}
	needsSays = [needsGroups]string{needsQuestion: "waiting", needsAsked: "asked", needsLogin: "stopped", needsHalted: "stuck"}
)

// needsScreenRows is the screen's rows (allScreenRows).
func (m model) needsScreenRows() []screenRow {
	out := make([]screenRow, len(m.needs.rows))
	for i := range m.needs.rows {
		r := &m.needs.rows[i]
		out[i] = screenRow{key: r.Key(), url: r.URL, section: needsHeads[r.Group], needs: r}
	}
	return out
}

// needsLines returns the full request for wrapping, then a detail line
// naming the session and how long it has waited.
func needsLines(r needsRow, now time.Time, width int) (string, string) {
	mark, colour, text := r.mark, r.colour, r.Text
	if r.done {
		mark, colour, text = "·", "90", "dealt with · "+text
	}
	says := needsSays[r.Group]
	if !r.Since.IsZero() {
		if age := strings.TrimSuffix(transcript.FormatAgo(r.Since.UTC().Format(time.RFC3339), now), " ago"); age == "now" {
			says = "just now" // the heading says what
		} else {
			says = strings.TrimSpace(says + " " + age)
		}
	}
	room := max(width-ansi.StringWidth(says)-1, 8) // at the right edge as a PR's age is, and never what's cut
	return "\033[" + colour + "m" + mark + "\033[0m " + text,
		ansi.Truncate(github.PadTo(ansi.Truncate("  \033[90m"+r.Name, room, "…"), room)+" \033["+strings.TrimPrefix(colour, "1;")+"m"+says, width, "…") + "\033[0m"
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

// needsSession: the row under the needs-you screen's cursor is a session's,
// so the right side is the main view's pane for it.
func (m model) needsSession() bool { return m.needs != nil && !m.needsNoSession() }

// screenCovers: the PR screen, or a PR's row on the needs-you screen, is in
// the place of the selected session's pane.
func (m model) screenCovers() bool { return m.prScr != nil && !m.needsSession() }

// chordOver: a pending chord's keys are drawn over the title and what is under
// it, as over the list. A PR has its own overlay in boardChordRows.
func (m model) chordOver() bool {
	return m.prScr == nil || m.chordT || m.needsSession()
}

// sessionMouse: the mouse is on a session's pane on the needs-you screen, or
// dragging a selection from it, so it is the main view's (handleMouse).
func (m model) sessionMouse(msg tea.MouseMsg) bool {
	return m.needs != nil && m.prompting() || m.needsSession() &&
		(m.sel.pressed || msg.X > m.prListWidth() && msg.Y >= sideHead && msg.Y < m.paneEnd())
}

// onScreen: the PR screen or the needs-you screen is what the keys act on,
// not ^O's popup, which a session's row can open over the latter.
func (m model) onScreen() bool { return m.prScr != nil && (!m.linksOpen || m.sessionScreen()) }

// openNeeds opens the screen on its first row, with the search cleared:
// it filters the list, and what it hides may need you too.
func (m *model) openNeeds() tea.Cmd {
	if m.textInput.Value() != "" {
		m.clearSearchKeepingSelection()
	}
	m.searchPending = false
	m.prScr = newPRScreen()
	m.needs = &needsScreen{back: m.selectedSession(), minute: frameNow().Unix() / 60}
	m.needs.rows = m.needsRows()
	m.chatInput.Width = chatInputWidth(m.paneWidth())
	m.releaseSession()
	return m.moveScreen(0)
}

// closeNeeds closes the screen: back to the session selected before it
// opened, or, with stay, on the row's own.
func (m *model) closeNeeds(stay bool) {
	s := m.needs
	if s == nil {
		return
	}
	m.needs = nil
	m.closePRScreen()
	m.chatInput.Width = chatInputWidth(m.paneWidth())
	if _, listed := m.itemAt(s.back); !stay && listed && s.back != m.selectedSession() {
		m.selectSession(s.back)
	}
}

// selectNeed puts the cursor on r (selectRow), none for the zero row: the
// session of a session's row is selected and the list has the keys; a PR's is
// the PR screen's selected PR, its pane keeping the keys it had. A row left
// that is done with goes.
func (m *model) selectNeed(r screenRow) tea.Cmd {
	s := m.needs
	if r.key != s.sel {
		if i := m.needsAt(); i >= 0 && s.rows[i].done {
			s.rows = slices.Delete(slices.Clone(s.rows), i, i+1)
		}
	}
	s.sel = r.key
	if r.url == "" {
		m.prScr.pane = false
		m.selectPR("")
	}
	if r.key != "" && r.url == "" {
		m.selectSession(r.key)
	}
	m.releaseSession()
	return m.selectPR(r.url)
}

// releaseSession takes the keys from the selected session's box or menu.
func (m *model) releaseSession() {
	m.chatFocus, m.heldFocus, m.heldAutoAt, m.menuLeft = false, false, time.Time{}, ""
}

// enterSession gives the row's session the keys: its held prompt's menu, or
// its message box. False when it has neither (its tab has the question).
func (m *model) enterSession() bool {
	if h, _, ok := m.heldOnPane(); ok {
		stats.Record("tui.held_pane", stats.Key)
		m.focusHeldPane(h)
		return true
	}
	if !m.selectedLive() || m.boxHidden() {
		return false
	}
	stats.Record("tui.box", stats.Key)
	m.focusChat()
	return true
}

// focusChat gives the message box the keys.
func (m *model) focusChat() {
	m.chatFocus = true
	if m.needs != nil {
		m.prScr.pane, m.needs.inFor = true, ""
	}
}

// syncSession keeps the keys in one place, from Update: with a session's
// pane as long as what was given them is there, else with the list. When ccs
// took them (the question was answered, or a new one hid the box), keys
// wait as they do when ccs moves the cursor (needsGuard).
func (m *model) syncSession() {
	if !m.needsSession() {
		return
	}
	s := m.needs
	if m.prScr.pane {
		h, _, held := m.heldOnPane()
		left := held && m.menuLeft == h.ID || !held && s.inFor == "" && !m.boxHidden() // Esc, or Enter went to its tab
		if held && s.inFor == h.ID && !left || !held && s.inFor == "" && m.chatFocus {
			return
		}
		m.prScr.pane = false
		if !left {
			s.movedAt = heldNow()
		}
	}
	m.releaseSession()
}

// needsHold: you're in the middle of something on the row under the cursor,
// so it stays there though it is dealt with: a message being written, a PR
// being read or reviewed, its question or action, a chord, or a popup or
// prompt over the screen. A PR you acted on here, or that has ended, goes.
func (m model) needsHold(r needsRow) bool {
	if r.URL != "" && m.asides[r.URL].Set != 0 {
		return false
	}
	if m.chording() || m.popChord || m.prompting() || m.popupOpen() {
		return true
	}
	if r.URL != "" {
		_, acting := m.prActing[r.URL]
		_, acted := m.prDone[r.URL]
		return acting || m.prAsk != nil || m.prMergeWaits[r.URL] != nil || m.prScr.review != nil ||
			m.prScr.pane && !acted && m.prs[r.URL].State == "OPEN"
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
	case was < 0:
		// Only a visible arrival moves the cursor. Selecting a hidden row
		// every refresh would keep dropping Esc on an empty filter.
		s.rows = rows
		shown := m.screenRows()
		if len(shown) == 0 {
			s.movedAt = time.Time{}
			return
		}
		at, moved = find(shown[0].key), true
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
		s.noteBad = m.prDone[s.rows[was].URL].bad
		at, moved = len(rows)-1, true
		for _, r := range s.rows[was+1:] {
			if j := find(r.Key()); j >= 0 {
				at = j
				break
			}
		}
	}
	place := func(key string) int { // its first row in the list, headings and the filter counted
		shown := m.screenRows()
		return sideRowOf(m.prList().layout(m.prListWidth()).items, slices.IndexFunc(shown, func(r screenRow) bool { return r.key == key }))
	}
	sc := m.prScr
	line := max(place(s.sel)-sc.top, 0)
	s.rows = rows
	switch {
	case moved && at >= 0:
		sc.settle = tea.Batch(sc.settle, m.selectNeed(m.needsScreenRows()[at]))
		sc.pane = false
		s.movedAt = heldNow()
	case moved:
		m.selectNeed(screenRow{})
	case at >= 0 && rows[at].ID != "" && rows[at].ID != m.selectedSession(): // something else moved the list's selection
		m.selectNeed(m.needsScreenRows()[at])
	}
	if now := place(s.sel); now >= 0 {
		sc.top = max(now-line, 0)
	} else { // the filter hides it: onto a row it shows
		wasVisible := s.sel
		sc.settle = tea.Batch(sc.settle, m.moveScreen(0))
		// A title or owner change can move the highlight even when
		// the previous PR remains ready in the unfiltered list.
		if s.sel != "" && s.sel != wasVisible {
			s.movedAt = heldNow()
		}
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

// needsGuard drops a key pressed just after ccs moved the cursor or took the
// keys back to the list, as heldPaneKey does on a held menu: it was meant for
// what was there before. Moving, leaving with ^Y and quitting still work.
func (m *model) needsGuard(msg tea.KeyMsg, prevKey time.Time) bool {
	s := m.needs
	if s == nil || s.movedAt.IsZero() || m.popupOpen() || m.prompting() || m.prScr.filtering {
		return false
	}
	switch msg.String() {
	case "up", "down", "ctrl+p", "ctrl+n", "ctrl+c", "ctrl+y":
		s.movedAt = time.Time{}
		return false
	}
	now := heldNow()
	if now.Sub(s.movedAt) < heldGuard || now.Sub(prevKey) < heldGuardGap {
		s.noteBad = true
		s.note = "paused: ccs just moved to this one, so that key was dropped; press it again"
		return true
	}
	s.movedAt = time.Time{}
	return false
}

// needsPasses: k is for the main view's own handling (Update), which acts on
// the row's session, or on ccs itself. Every other key is prScreenKey's.
func (m *model) needsPasses(k string) bool {
	s, sc := m.needs, m.prScr
	if s != nil && m.needsSession() && m.run != nil && m.run.asking {
		return true // where its result goes: the choice has the keys
	}
	if s == nil || sc.review != nil || sc.parkedReview != nil || sc.filtering && k != "ctrl+c" || m.prAsk != nil || m.mergeWaitHere() != nil && k == "esc" {
		return false
	}
	s.note, s.noteBad, m.errorMsg = "", false, ""
	switch k {
	case "ctrl+c", "ctrl+l", "ctrl+r":
		return true
	case needsChord, "ctrl+g":
		return false
	}
	session := m.needsSession()
	if strings.HasPrefix(k, "^t ") {
		return true
	}
	if !session {
		return false
	}
	if isChord(k) {
		return k != "^x m" || len(m.prMarks) == 0 // the marked PRs are merged from any row
	}
	switch k {
	case "ctrl+o", "ctrl+f", "ctrl+s", "ctrl+z", "shift+up", "shift+down":
		return true
	case "up", "down", "ctrl+p", "ctrl+n", "tab", "shift+tab":
		return false
	case "left":
		return m.chatFocus && m.chatInput.Value() != ""
	case "?":
		return m.chatFocus
	case "enter": // with nothing here to give the keys to, its tab
		_, _, held := m.heldOnPane()
		return sc.pane || !held && (!m.selectedLive() || m.boxHidden())
	}
	return sc.pane
}

// needsSessionKey is a key on a session's row that isn't the main view's
// (needsPasses): the list's own, or reading its conversation from there.
func (m model) needsSessionKey(k string, msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	page := max(m.previewRenderHeight()-4, 1)
	scroll := func(n int) { m.previewScroll = min(max(m.previewScroll+n, 0), m.maxPreviewScroll()) }
	switch k {
	case "up", "ctrl+p", "down", "ctrl+n":
		m.errorMsg = ""
		return m, m.moveScreen(map[bool]int{true: -1, false: 1}[k == "up" || k == "ctrl+p"])
	case "left":
		m.prScr.pane = false
		m.releaseSession()
	case "enter", "right", "l":
		m.enterSession()
	case "b":
		scroll(page)
	case " ":
		scroll(-page)
	case "ctrl+u":
		scroll(page / 2)
	case "ctrl+d":
		scroll(-page / 2)
	case "M":
		m.markAllReady()
	case "tab", "shift+tab":
	default:
		if types(msg) && !slices.Contains([]string{"j", "k", "g", "G", "/", "r", "s"}, k) {
			m.needs.note = "that key does nothing on a session's row: " + keyEnter + " first, to answer it or write to it"
			return m, nil
		}
		return m.prListKey(k)
	}
	return m, nil
}

// needsChord is ^Y as the key handling sees it: ^T Y, its key before, which
// still works and is shown nowhere.
const needsChord = "^t y"

// toggleNeeds is ^Y: open the screen, or close it on its row's session.
func (m *model) toggleNeeds() tea.Cmd {
	if m.needs != nil {
		m.closeNeeds(true)
		return nil
	}
	stats.Record("tui.needs_you", stats.Key)
	return m.openNeeds()
}

// needsTitle is the title row: how many of each wait on you.
func (m model) needsTitle() string {
	return m.prListTitle("needs you", m.needsCounts(), m.questionPR(frameNow()))
}
func (m model) needsCounts() string {
	s := m.needs
	var n [needsGroups]int
	for _, r := range s.rows {
		if !r.done {
			n[r.Group]++
		}
	}
	var parts []string
	for g, words := range [needsGroups][2]string{
		needsQuestion: {"waiting", "waiting"}, needsAsked: {"asked", "asked"}, needsLogin: {"login lapsed", "logins lapsed"}, needsHalted: {"stuck", "stuck"},
		needsMerge: {"PR to merge", "PRs to merge"}, needsStuck: {"PR with no session", "PRs with no session"},
	} {
		if n[g] > 0 {
			parts = append(parts, countOf(n[g], words[0], words[1]))
		}
	}
	what := ""
	if len(parts) > 0 {
		what = " " + strings.Join(parts, " · ")
	}
	if m.prScr.filter.Value() != "" {
		what += " · " + m.prScreenCount() + " shown"
	}
	return what
}

// Only a held question positively distinguishes a question from a permission
// menu in the tab. A transcript can still describe an earlier question.
func (m model) questionPR(now time.Time) string {
	r, ok := m.needsSel()
	if !ok || r.done || r.Group != needsQuestion || r.ID == "" || !m.live[r.ID] || len(m.heldPrompt[r.ID].Questions) == 0 {
		return ""
	}
	fresh := func(t time.Time) bool { return !t.After(now) && now.Sub(t) < 5*time.Minute }
	i, ok := m.itemAt(r.ID)
	if !ok || m.boardErr != "" || !fresh(m.boardAt) {
		return ""
	}
	kind := m.items[i].conv.Kind
	if kind == "" {
		kind = "claude"
	}
	// Count claims before checking freshness: a stale second row still
	// makes it unclear which PR the question concerns.
	owned := (github.PRsReport{PRs: m.board}).OwnedBy(kind, r.ID).PRs
	if len(owned) != 1 {
		return ""
	}
	row := owned[0]
	p := m.prs[row.PR]
	if len(row.OwnersDetail) != 1 || row.Unowned || row.Outside || row.Repo == "" || row.Number <= 0 ||
		p.State != "OPEN" || !p.AsOf.IsZero() || !fresh(p.Read) || p.Head == "" || p.Head != row.Head {
		return ""
	}
	return fmt.Sprintf("%s#%d · %s · checked %s", row.Repo, row.Number, strings.Join(strings.Fields(p.ShortStatus()), " "), agoText(p.Read, now))
}

// countOf is n and the word for that many.
func countOf(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// needsNoteLines is what the last key or ccs itself has to say, over the
// hint row.
func (m model) needsNoteLines(width int) []string {
	if m.needs == nil {
		return nil
	}
	var out []string
	if pause := m.needs.usagePause; pause != "" {
		out = append(out, ansi.Truncate(pause, width, "…"))
	}
	if u := m.undoHint(); u != "" && m.needsSession() && !m.prScr.pane {
		out = append(out, ansi.Truncate("^Z "+u, width, "…"))
	}
	if m.needs.note != "" {
		out = append(out, "\033[90m"+ansi.Truncate(m.needs.note, width, "…")+"\033[0m")
	}
	if m.errorMsg != "" {
		for _, l := range m.errorLines(width + 3) {
			out = append(out, strings.TrimPrefix(l, "  "))
		}
	}
	return out
}

// needsSessionHints is the hint row on a session's row, but for the ends
// every row has.
func (m model) needsSessionHints() []string {
	h, _, held := m.heldOnPane()
	if m.prScr.pane {
		if mn := m.menus[h.ID]; held && mn != nil && mn.editing == boxNote {
			return []string{keyEnter, "save note", "^P/^N", "move", keyEsc, "cancel"}
		}
		if m.heldKeysActive() {
			// The menu says whether Enter picks, reviews or sends.
			return []string{"^P/^N", "move", keyEsc, "list"}
		}
		do := []string{keyEnter, "answer"}
		if !held && strings.TrimSpace(m.chatInput.Value()) != "" {
			do[1] = "send"
		} else if !held {
			do[1] = "its tab"
		}
		return append(do, "^P/^N", "move", keyEsc, "list")
	}
	do := "its tab"
	if held {
		do = "answer"
	} else if m.selectedLive() && !m.boxHidden() {
		do = "write to it"
	}
	pairs := []string{"↑↓", "move", keyEnter, do, "^U/^D", "scroll it", "/", "filter"}
	if u := m.undoHint(); u != "" {
		pairs = append(pairs, "^Z", u)
	}
	return append(pairs, keyEsc, "back")
}

// needsShortcuts is the ? help on a session's row; a PR's is the PR
// screen's (prScreenShortcuts).
func (m model) needsShortcuts() [][2]string {
	out := [][2]string{{"", "PR list and pane"}}
	add := func(k, what string) { out = append(out, [2]string{k, what}) }
	_, _, held := m.heldOnPane()
	do := "go to its tab, to answer it there"
	if held {
		do = "answer its prompt here, in the same menu as in the list"
	} else if m.selectedLive() && !m.boxHidden() {
		do = "write to it in its message box (again on an empty box: go to its tab)"
	}
	if m.prScr.pane {
		add(keyEsc+" ←", "back to the list, keeping your answers or your text")
		add("^P ^N", "the previous / next one")
	} else {
		add("↑↓ j k", "move through the list; the right pane follows")
		add("g G", "the first / last item")
		add("pgup pgdn", "move a page through the list")
		add("s", prSortHelp)
		add("r", "refresh PRs")
		add(keyEnter+" →", do)
		add("/", "filter the list (esc clears the filter, then closes the screen)")
		add("space b", "a page of its conversation down / up")
		add("^D ^U", "half a page down / up")
	}
	add("shift+↑↓", "its oldest / newest message")
	add("^X O", "go to its tab")
	if what := m.closeShortcut(); what != "" {
		add("^X K", what)
	}
	add("^O", "its PRs, lists, links and artifacts")
	add("^T C", "settings including list width")
	if !m.prScr.pane {
		add(keyEsc, "back to the session you were on")
	}
	add("^Y", "close it, staying on this one's session")
	add("^G", "every open PR of yours")
	add("?", "this help")
	add("^C", "quit")
	return out
}
