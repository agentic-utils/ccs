package tui

import (
	"errors"
	"fmt"
	"hash/maphash"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// ============================================================================
// transcript.Message box: talk to the selected live session from ccs
// ============================================================================

// chatFastRefresh is how often the selected live session's transcript and
// busy/idle status are checked (one stat and one small file read).
const chatFastRefresh = 250 * time.Millisecond

// chatTickMsg starts the fast read; gen is its chain, as liveTickMsg's.
type chatTickMsg struct{ gen int }

type chatTickResult struct {
	id      string
	conv    *transcript.Conversation // set when the transcript grew
	stat    sessions.SessionStat
	gen     int
	tickGen int // the fast tick's chain (chatTickMsg.gen)
}

type sendDoneMsg struct {
	fromBox bool
	msgID   string        // non-empty for a send that may use the message socket
	images  []pastedImage // attachments on the outgoing message
	id      string
	note    string
	err     error
	text    string // what was sent, given back to its box when nothing was (errUnsent)
	// keepDraft: the text wasn't typed in the box (a command's result, ^S), so
	// a failure puts nothing back there.
	keepDraft bool
	about     string // the PR it was about, from the PR screen (prtell.go), "" for none
}

func (m model) selectedLive() bool {
	return len(m.filtered) > 0 && !m.needsNoSession() && m.live[m.filtered[m.cursor].conv.SessionID]
}

// selectionMoved runs when the user moves the selection (keys, wheel,
// click): landing on a live session puts typing in its message box, and
// anywhere else (no box, or one hidden behind its question) in the search.
// A question there only shows; landOn is what goes into it.
// Never called for list changes caused by typing a search, so a search can't
// end up in the message box; the search gets typing back only when asked
// (Esc in the box, or a click on the search row).
func (m *model) selectionMoved() {
	m.chatFocus = m.selectedLive() && !m.boxHidden()
	m.heldFocus, m.heldAutoAt, m.menuLeft, m.landed, m.boxTakenAt = false, time.Time{}, "", "", time.Time{}
	// A held prompt's outcome belongs to its session: it goes with the selection.
	if m.heldNoteFor != "" && (len(m.filtered) == 0 || m.filtered[m.cursor].conv.SessionID != m.heldNoteFor) {
		if m.heldNoteShown && m.errorMsg == m.heldNote {
			m.errorMsg, m.noteMsg = "", ""
		}
		m.heldNote, m.heldErr, m.heldNoteFor, m.heldNoteShown = "", "", "", false
	}
}

// resetMessageWalk also covers mouse, search and browser selection changes.
// A history jump records its destination before moving the selection.
func (m *model) resetMessageWalk() {
	if m.messageIndex != 0 && m.selectedSession() != m.messageAt {
		m.messageIndex, m.messageAt = 0, ""
	}
}

// syncChatDraft gives the message box the selected session's draft, keeping
// the one it held with its own session.
func (m *model) syncChatDraft() {
	if m.chatInput.Value() == "" {
		delete(m.returnedInBox, m.chatFor)
	}
	m.resetMessageWalk()
	id := ""
	if len(m.filtered) > 0 {
		id = m.filtered[m.cursor].conv.SessionID
	}
	if id == m.chatFor {
		return
	}
	if v := m.chatInput.Value(); v != "" && m.chatFor != "" {
		if m.chatDrafts == nil {
			m.chatDrafts = make(map[string]string)
		}
		m.chatDrafts[m.chatFor] = joinDraft(m.chatDrafts[m.chatFor], v)
		m.chatInput.SetValue("")
	}
	if d, ok := m.chatDrafts[id]; ok {
		m.chatInput.SetValue(joinDraft(m.chatInput.Value(), d))
		m.chatInput.CursorEnd()
		delete(m.chatDrafts, id)
	}
	m.chatFor = id
}

// chatRows is the height the message area takes under the preview: what a
// waiting session asks, a status line and the bordered box (hidden while it
// waits). Zero unless a live session is selected.
// It is never more than paneRoom, so the preview's share is never negative.
func (m model) chatRows() int {
	if !m.selectedLive() || m.listOnly() {
		return 0
	}
	status := len(m.statusLines(m.filtered[m.cursor].conv, m.paneWidth()))
	n := status + 3 + len(m.runLines())
	if m.boxHidden() {
		n = status + len(m.chatAsk())
	}
	return min(n, m.paneRoom())
}

// paneRoom is the rows under the list (the sidebar: under the search) that
// the preview and the bottom pane share. A short terminal can leave none.
func (m model) paneRoom() int {
	_, _, top := m.listLayout()
	return max(m.paneEnd()-top, 0)
}

// fitPane cuts the bottom pane's lines to n rows from the top, so what's
// cut first is what sits highest (a command's output, the status line, a
// question's header) and the message box's input line or a held box's
// footer stays. With one row left that row is the input line (or the
// footer's last row), not the box's bottom border.
func fitPane(lines []string, n int) []string {
	switch {
	case len(lines) <= n:
		return lines
	case n <= 0:
		return nil
	case n == 1 && len(lines) >= 2:
		return lines[len(lines)-2 : len(lines)-1]
	}
	return lines[len(lines)-n:]
}

// boxHidden: the selected session waits on a menu or prompt, which holds any
// message until it's answered, so the bottom pane shows the question instead.
func (m model) boxHidden() bool {
	return !m.editingDraft() && m.questionWaiting()
}

func (m model) editingDraft() bool {
	return m.chatFocus && m.chatFor == m.selectedSession() && m.chatInput.Value() != ""
}

func (m model) questionWaiting() bool {
	if !m.selectedLive() {
		return false
	}
	conv := m.filtered[m.cursor].conv
	// A guessed approval with nothing to show still allows drafting.
	// Keep waitSignal intact for notifications and delivery safeguards.
	return m.waitSignal(conv) == waitPrompt && !m.possibleApproval(conv)
}

// mayBeWaiting: the selected session may be waiting for an approval in its
// tab, which ccs only guesses at (possibleApproval).
func (m model) mayBeWaiting() bool {
	conv := m.filtered[m.cursor].conv
	return m.waitSignal(conv) == waitPrompt && m.possibleApproval(conv)
}

func (m model) possibleApproval(conv transcript.Conversation) bool {
	id := conv.SessionID
	return m.chatStatus[id].WaitingFor == sessions.ApprovalProbably &&
		m.heldPrompt[id].ID == "" && conv.Pending == nil && len(conv.Questions()) == 0
}

// chatAsk is the selected session's question menu (or permission request)
// while it waits, at most a third of the screen.
func (m model) chatAsk() []string {
	conv := m.filtered[m.cursor].conv
	if m.waitSignal(conv) != waitPrompt {
		return nil
	}
	if h, _, held := m.heldOnPane(); held {
		if m.heldTooShort() {
			return heldBox([]string{ansi.Truncate("Resize to answer · esc list · ^X O open tab", max(m.heldInner(), 1), "…")}, m.paneWidth(), m.heldKeysActive())
		}
		inner, bar := m.heldInside(h)
		box := heldBox(inner, m.paneWidth(), m.heldKeysActive())
		return strings.Split(borderBar(strings.Join(box, "\n"), 1+bar.from, bar.total, bar.start, bar.rows), "\n")
	}
	if m.heldPending(conv.SessionID) { // its held copy is due, or was just answered: never the transcript's view meanwhile
		return nil
	}
	// Not held: the same box as a held menu, read-only (grey border), so
	// every question looks alike; its footer says to answer it in its tab.
	lines := askLines(conv, m.heldInner(), m.notHeldWhy(conv))
	if len(lines) == 0 {
		return nil
	}
	return heldBox(cutAsk(lines, max(m.askLimit()-2, 3)), m.paneWidth(), false)
}

// paneBar is the scrolling part of a held prompt's box, for the scrollbar on
// its border: rows rows from row from inside the box, showing total lines
// from start. With all of them showing there is no bar.
type paneBar struct{ from, total, start, rows int }

// heldInside is what a held prompt's box holds, and where it scrolls.
func (m model) heldInside(h mcp.HeldPrompt) ([]string, paneBar) {
	body, tail, room, review := m.heldParts(h)
	mnu, active := mn(m, h), m.heldKeysActive()
	if review {
		out, _ := reviewWindow(body, mnu.revTop, room)
		return append(out, tail...), paneBar{0, len(body), min(max(mnu.revTop, 0), max(len(body)-(room-1), 0)), min(room-1, len(out))}.fit(len(body) > room)
	}
	if mnu.readAt > 0 && room >= 3 && len(body) > room {
		start := min(mnu.readAt, len(body)-(room-1))
		end := start + room - 1
		inner := append([]string{body[0]}, body[start:end]...)
		bar := paneBar{1, len(body) - 1, start - 1, room - 1}
		if !active { // scrolled by the wheel: its footer still says how to answer
			return append(inner, tail...), bar
		}
		more := ""
		if n := len(body) - end; n > 0 {
			more = moreBar("↓", n) + " "
		}
		span := fmt.Sprintf("%d–%d/%d", start, end-1, len(body)-1)
		pairs := []string{keyEsc, "choices", "pgup/dn", span}
		if m.choiceInView(h) {
			pairs = append([]string{keyEnter, "select"}, pairs...)
		}
		return append(inner, more+paneHintsFit(max(m.heldInner()-ansi.StringWidth(more), 1), pairs...)), bar
	}
	end := -1
	if len(body) > room {
		end = m.optionEnd(h)
	}
	out, bar := cursorView(body, 1+m.questionRows(h), room, end, mnu.editing != boxNone)
	return append(out, tail...), bar
}

// choiceInView: a question scrolled by hand (readAt) still shows all of its
// highlighted option, so a key can act on it where it is. Never for a
// permission prompt, whose choices are always gone back to first.
func (m model) choiceInView(h mcp.HeldPrompt) bool {
	mnu := mn(m, h)
	if mnu.step >= len(h.Questions) || mnu.readAt == 0 {
		return false
	}
	body, _, room, _ := m.heldParts(h)
	start := min(mnu.readAt, len(body)-(room-1))
	end := start + room - 1
	at := pointerRow(body)
	return at >= start && max(at, m.optionEnd(h)) < end
}

// pointerRow is the row ❯ is on, -1 without one.
func pointerRow(lines []string) int {
	at := -1
	for i, l := range lines {
		if strings.HasPrefix(l, "\033[1;"+amber+"m❯") || strings.HasPrefix(l, "\033[90m❯") {
			at = i
		}
	}
	return at
}

// fit is the bar when what it is for overflows, else none.
func (b paneBar) fit(over bool) paneBar {
	if !over {
		return paneBar{}
	}
	return b
}

// moreBar says n lines are out of view, up or down, in reverse video so it
// isn't read past.
func moreBar(arrow string, n int) string {
	return fmt.Sprintf("\033[1;7;%sm %s more · %s \033[0m", amber, arrow, plural(n, "line"))
}

// overHeldPane says screen cell (x, y) is on a held prompt's box that has
// more than it shows, so the wheel there scrolls it (scrollHeld).
func (m model) overHeldPane(x, y int) bool {
	h, conv, ok := m.heldDrawn()
	if !ok || m.heldTooShort() {
		return false
	}
	paneX := 0
	if sw := m.sidebarWidth(); sw > 0 {
		paneX = sw + 1
	}
	top := m.paneEnd() - m.chatRows() + len(m.statusLines(conv, m.paneWidth())) // the status is above the box
	if x < paneX || y < top || y >= m.paneEnd() {
		return false
	}
	body, _, room, _ := m.heldParts(h)
	return room >= 3 && len(body) > room && mn(m, h).editing == boxNone
}

// scrollHeld moves a held prompt's box by delta lines: the review, or the
// question and its choices, read as PgUp/PgDn read them (readAt).
func (m *model) scrollHeld(h mcp.HeldPrompt, delta int) {
	body, _, room, review := m.heldParts(h)
	mnu := m.menuFor(h)
	if review {
		mnu.revTop += delta // clamped by noteReview
		return
	}
	last, at := len(body)-(room-1), mnu.readAt
	if at == 0 { // from what the choices' view shows
		at = 1
		// A question cut in its middle reads on from its first lines.
		if _, bar := m.heldInside(h); bar.start > 0 && bar.from > m.questionRows(h) {
			at = bar.from + bar.start
		}
	}
	if to := min(max(at+delta, 1), last); to != at {
		mnu.readAt = to
	}
}

// askLimit is how many rows the bottom pane gives a question ccs doesn't
// hold (only its tab can answer it): half the screen.
func (m model) askLimit() int { return min(max(m.height/2, 3), max(m.paneRoom()-1, 0)) }

// heldLimit is how many rows a held prompt's box takes at most, borders
// included: it grows to the menu, but the transcript above keeps at least
// a third of the pane. On a short screen it still never takes more than
// the pane less the status line above it, so heldParts lays the menu out
// in what is really there, footer first. heldRoom is what's inside the
// borders (negative when not even they fit).
func (m model) heldLimit() int {
	room := m.paneRoom()
	most := max(room*2/3-1, 7)
	return min(most, max(room-1, 0))
}

func (m model) heldRoom() int { return m.heldLimit() - 2 }

// cursorWindow needs four rows to keep the highlighted choice visible,
// plus the hint row. Never accept an answer when only the header fits.
func (m model) heldTooShort() bool { return m.heldRoom() < 5 }

// heldInner is the text width inside a held prompt's box: the pane less the
// border and one column of padding each side.
func (m model) heldInner() int { return m.paneWidth() - 4 }

// heldBox draws a held prompt inside the message box's own frame: the same
// rounded border, purple while it has the keys (as the message box is when
// focused), grey otherwise, the full pane wide.
func heldBox(inner []string, width int, active bool) []string {
	border := palBorder
	if active {
		border = palIndigo
	}
	box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(border).
		Padding(0, 1).Width(max(width-2, 1)).Render(strings.Join(inner, "\n"))
	return strings.Split(box, "\n")
}

// cutAsk cuts a question taller than the pane; its tab shows the rest.
func cutAsk(lines []string, limit int) []string {
	if limit < 1 {
		return nil
	}
	if len(lines) > limit {
		return append(lines[:limit-1], "  \033[90m… its tab shows the rest\033[0m")
	}
	return lines
}

// reviewWindow is the part of a held menu's review on screen from line top:
// all of it when it fits, else limit-1 lines and a "↓ more" while the end
// isn't shown. atEnd says the last line is on screen, which is what lets
// Enter send it (noteReview records it).
func reviewWindow(lines []string, top, limit int) (out []string, atEnd bool) {
	if len(lines) <= limit {
		return lines, true
	}
	if limit < 2 { // no room for a line and "↓ more": nothing shows, so the end isn't seen
		return nil, false
	}
	room := limit - 1
	top = min(max(top, 0), len(lines)-room)
	if top+room >= len(lines) {
		return lines[top:], true
	}
	return append(append([]string{}, lines[top:top+room]...), moreBar("↓", len(lines)-top-room)+"\033[90m enter sends once you've seen the end\033[0m"), false
}

// noteReview clamps a held menu's review scroll to what the pane shows and
// marks it seen once its last line has been drawn. From Update, after
// every message, so it reflects what is on screen when the next key comes.
func (m *model) noteReview() {
	h, _, ok := m.heldDrawn()
	if !ok || len(h.Questions) == 0 {
		return
	}
	mn := m.menus[h.ID]
	if mn == nil || mn.step < len(h.Questions) {
		return
	}
	body, _, limit, _ := m.heldParts(h)
	if len(body) > limit {
		mn.revTop = min(max(mn.revTop, 0), len(body)-(limit-1))
	} else {
		mn.revTop = 0
	}
	if _, atEnd := reviewWindow(body, mn.revTop, limit); atEnd {
		mn.revSeen = true
		if strings.HasPrefix(m.heldNote, "scroll to the end first") {
			m.heldNote = "" // seen now: the refusal no longer applies
		}
	}
}

// heldParts is a held prompt's box contents split as heldSplit does, with
// room, the rows its body gets. A short screen gives the body the room
// first: the footer's rule and "enter sends" go before the hint row does,
// and an open note box keeps its hint row. chatAsk draws by
// it and noteReview scrolls by it, so both agree on what's on screen.
func (m model) heldParts(h mcp.HeldPrompt) (body, tail []string, room int, review bool) {
	body, tail, review = m.heldSplit(h, m.heldPaneLines(h))
	room = m.heldRoom() - len(tail)
	for room < 5 && len(tail) > 1 && (mn(m, h).editing != boxNote || ansi.Strip(tail[0]) == "") {
		tail, room = tail[1:], room+1
	}
	return body, tail, room, review
}

// heldSplit splits a held prompt's pane into its body (header, question,
// options; or the review), which scrolls when the pane is short, and its
// footer (what Enter sends, a permission prompt's open No box, the hint
// row, the outcome note), which always stays on screen. A question's note
// box is drawn under its option, so it is body, kept on screen by
// cursorWindow. review says the menu is at its review.
func (m model) heldSplit(h mcp.HeldPrompt, pane []string) (body, tail []string, review bool) {
	mnu := mn(m, h)
	if len(h.Questions) == 0 { // a permission prompt: its rows scroll, No's box and the hints stay
		n := len(m.permLines(h, m.heldInner(), false))
		if mnu.editing != boxNone {
			n -= 2 + len(menuBoxLines(mnu, m.heldInner()))
		}
		n = min(max(n, 0), len(pane))
		return pane[:n], pane[n:], false
	}
	n := len(m.menuLines(h, m.heldInner(), false)) // the menu without its footer; an open note box or the Other… field is rows of the body
	n = min(max(n, 0), len(pane))
	return pane[:n], pane[n:], mnu.step >= len(h.Questions)
}

// optionEnd keeps a wrapped label or its open editor in the window.
func (m model) optionEnd(h mcp.HeldPrompt) int {
	mnu := mn(m, h)
	if len(h.Questions) == 0 {
		_, end, _ := permBody(h, max(m.heldInner(), 20), mnu)
		return end
	}
	if mnu.step >= len(h.Questions) {
		return -1
	}
	q := h.Questions[mnu.step]
	width := max(m.heldInner(), 20)
	ow := width
	if len(q.Previews) > 0 {
		ow, _ = previewColumns(width)
	}
	_, end := mnu.optionRows(q, ow, false)
	if end < 0 {
		return -1
	}
	return 2 + m.questionRows(h) + end // the header, the question, a blank
}

// questionRows is how many body rows the question on show takes under its
// header line; 0 at the review and for a permission prompt.
func (m model) questionRows(h mcp.HeldPrompt) int {
	mnu := mn(m, h)
	if mnu.step >= len(h.Questions) {
		return 0
	}
	return len(questionLines(h.Questions[mnu.step], max(m.heldInner(), 20)))
}

// cursorRoom is the rows cursorWindow leaves the options before it keeps the
// question on screen: an editor at its tallest and the more lines.
const cursorRoom = menuBoxMaxLines + 2

// cursorWindow fits a question's body into room lines, keeping its first
// head rows (its header line, then the question, as much of it as leaves the
// options cursorRoom) and the highlighted "❯" row on screen (a row starting with it: a
// preview beside the options can hold a ❯ of its own),
// and, when boxEnd is a row (not -1), the rows down to it: the note box
// or wrapped Other field. "↑ more" or "↓ more" where options are out of view.
func cursorWindow(body []string, headRows, room, boxEnd int, editing bool) []string {
	out, _ := cursorView(body, headRows, room, boxEnd, editing)
	return out
}

// cursorView is cursorWindow with where its rows scroll.
func cursorView(body []string, headRows, room, boxEnd int, editing bool) ([]string, paneBar) {
	if room <= 0 {
		return nil, paneBar{}
	}
	if len(body) <= room || room < 4 {
		return body[:min(room, len(body))], paneBar{}
	}
	headRows = min(max(min(headRows, room-cursorRoom), 1), len(body))
	head, rest := body[:headRows], body[headRows:]
	at := max(pointerRow(rest), 0)
	space := room - len(head)
	last := at // the lowest row that must show
	if boxEnd-len(head) > at && boxEnd < len(body) {
		last = boxEnd - len(head)
		// Keep the pointer for a label longer than the entire window.
		// The rest is readable with PgUp/PgDn. An editor needs its caret.
		if !editing && last-at >= space-2 {
			last = at
		}
	}
	top := 0
	if last >= space-1 {
		// The box's last row wins over ❯ when both don't fit: it holds
		// what is being typed. The box is at most menuBoxMaxLines rows, so
		// on any but the shortest pane ❯ shows too.
		top = last - (space - 2)
	}
	top = min(top, max(len(rest)-space, 0))
	out := append([]string{}, head...)
	bar := paneBar{len(head), len(rest), top, space}
	view := rest[top:]
	if top > 0 {
		out = append(out, "  "+moreBar("↑", top+1))
		space--
		view = view[1:]
	}
	if len(view) > space {
		view = append(append([]string{}, view[:space-1]...), "  "+moreBar("↓", len(view)-space+1))
	}
	return append(out, view...), bar
}

// mn is a held prompt's menu, or a fresh one (for drawing).
func mn(m model, h mcp.HeldPrompt) *heldMenu {
	if x := m.menus[h.ID]; x != nil {
		return x
	}
	return newHeldMenu(h.ID)
}

// chatTarget is the live session the fast refresh follows: the selected one.
func (m model) chatTarget() (transcript.Conversation, bool) {
	if !m.selectedLive() {
		return transcript.Conversation{}, false
	}
	return m.filtered[m.cursor].conv, true
}

var chatTimer = tea.Tick

// ensureChatTick starts the fast refresh while there's a chatTarget. Each
// tick reschedules through Update, so it stops by itself otherwise.
func (m *model) ensureChatTick() tea.Cmd {
	if _, ok := m.chatTarget(); m.chatTickOn || m.quitting || !ok {
		return nil
	}
	m.chatTickOn = true
	every, gen := chatFastRefresh, m.chatGen
	if m.idle() {
		every = chatIdleRefresh
	}
	return chatTimer(every, func(time.Time) tea.Msg { return chatTickMsg{gen} })
}

// chatTickCmd reads the chatTarget's status and any new transcript lines
// off the UI goroutine.
func (m model) chatTickCmd() tea.Cmd {
	conv, ok := m.chatTarget()
	gen, tickGen := m.gen, m.chatGen
	if !ok {
		// Still this chain's result: without its tickGen, Update would never
		// clear chatTickOn once a wake had moved chatGen past 0, and the fast
		// tick would stay stopped for good.
		return func() tea.Msg { return chatTickResult{tickGen: tickGen} }
	}
	pid := m.livePIDs[conv.SessionID]
	return func() (msg tea.Msg) {
		res := chatTickResult{id: conv.SessionID, gen: gen, tickGen: tickGen}
		defer func() {
			if r := recover(); r != nil {
				transcript.RecoverWorkerValue(r)
				msg = res
			}
		}()
		switch conv.Kind {
		case transcript.KindCodex:
			res.stat = sessions.GuessApproval(sessions.CodexStat(conv.FilePath), pid, time.Now())
		case transcript.KindAgy:
			res.stat = sessions.GuessApproval(sessions.AgyStat(conv.SessionID, conv.FilePath), pid, time.Now())
		default:
			if f, err := sessions.ReadSessionFile(pid); err == nil && f.SessionID == conv.SessionID {
				res.stat = f.Stat()
			}
		}
		if _, busy := sessions.LiveReads.LoadOrStore(conv.FilePath, true); !busy {
			defer sessions.LiveReads.Delete(conv.FilePath)
			if c, err := transcript.ParseAppended(&conv); err == nil && c != nil && c.Size != conv.Size {
				res.conv = c
			}
		}
		return res
	}
}

// sessionName is how the status line names a session: its Claude Code name,
// else its title, else its topic.
func (m model) sessionName(conv transcript.Conversation) string {
	return mcp.SessionLabel(conv, m.chatStatus[conv.SessionID].Name)
}

// waitingLine says what a waiting session asks, why ccs can't answer it
// (notHeldWhy), and where to answer it.
func waitingLine(conv transcript.Conversation, why string) string {
	// The question itself is drawn just above (askLines). What to do comes
	// first, so a narrow pane cuts the reason, never the action.
	if why != "" {
		why = " · " + why
	}
	switch {
	case len(conv.Questions()) > 0:
		return "waiting on you · answer it in its tab: " + keyEnter + " opens it" + why
	case conv.Pending != nil:
		return "waiting on you · approve it in its tab: " + keyEnter + " opens it" + why
	}
	return "its question is only shown in its own tab: " + keyEnter + " opens it" + why
}

// notHeldWhy is why ccs holds no copy of a waiting session's question, so
// only its tab can answer it: agy's or Codex's question hook isn't
// installed, no held prompt is visible, Claude Code stopped its hook at its limit (the
// timeout its settings give the hook, permHookLimit, else mcp.HookTimeout;
// an older ccs installed it with 31 minutes, and `ccs hook install` gives
// it the current one), nothing in ccs is holding questions, or else what
// the hook's own record of its last call says (hookCallWhy): Claude Code
// never ran it for this prompt, or how far it got.
func (m model) notHeldWhy(conv transcript.Conversation) string {
	switch {
	case conv.Kind == transcript.KindAgy && m.agyHookOff:
		return "ccs can answer agy's questions: run ccs hook install --agy"
	case conv.Kind == transcript.KindCodex && m.codexHookOff:
		return "ccs can answer codex's questions: run ccs hook install --codex"
	case (conv.Kind == transcript.KindAgy || conv.Kind == transcript.KindCodex) && m.heldPrompt == nil:
		return "nothing in ccs is holding questions"
	case conv.Kind == transcript.KindAgy || conv.Kind == transcript.KindCodex:
		// Absence alone cannot establish that a hook ever held it.
		return "ccs has no held prompt for this session"
	case m.permHookOff:
		return "ccs can't answer it: run ccs hook install"
	}
	limit := mcp.HookTimeout
	if m.permHookLimit > 0 {
		limit = m.permHookLimit
	}
	if since := m.chatStatus[conv.SessionID].Since; !since.IsZero() && heldNow().Sub(since) >= limit {
		why := "Claude Code stopped ccs's hook after " + hookLimitText(limit)
		if limit < mcp.HookTimeout {
			why += ", an older ccs's limit: run ccs hook install"
		}
		return why
	}
	if m.heldPrompt == nil {
		return "nothing in ccs is holding questions"
	}
	return m.hookCallWhy(conv.SessionID)
}

// hookCallGrace is how long after a wait begins its hook's call may not
// have been read yet (heldCmd reads them every heldEvery).
const hookCallGrace = 5 * time.Second

// hookCallWhy says why a waiting session's prompt isn't held, from the
// hook's record of its last call (mcp.HookCall): none for this wait means
// Claude Code never ran the hook for it (as seen for some Bash prompts in
// auto mode), else how far the hook got. No record read yet says only
// that the hook hasn't reached ccs.
func (m model) hookCallWhy(id string) string {
	if m.hookCalls == nil {
		return "its hook hasn't reached ccs"
	}
	since := m.chatStatus[id].Since
	call, ok := m.hookCalls[id]
	if !ok || !call.ForWait(since) {
		if since.IsZero() || heldNow().Sub(since) < hookCallGrace {
			return "its hook hasn't reached ccs yet"
		}
		return "Claude Code didn't run ccs's hook for this prompt"
	}
	switch call.Outcome {
	case mcp.CallStarted:
		return "its hook hasn't reached ccs yet"
	case mcp.CallNoHolder:
		return "ccs wasn't open to take it when it came up"
	case mcp.CallUntrusted:
		return "its hook refused ccs's socket, which isn't this user's own"
	case mcp.CallNoAck:
		return "ccs didn't answer its hook in time"
	case mcp.CallTimedOut:
		return "its hook gave up waiting"
	}
	return "ccs let it go to its tab" // held, then let go, settled or over
}

// hookLimitText says a hook's limit in whole days, hours or minutes.
func hookLimitText(d time.Duration) string {
	unit := func(n int, one string) string {
		if n == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %ss", n, one)
	}
	switch {
	case d >= 24*time.Hour:
		return unit(int(d.Hours()/24), "day")
	case d >= time.Hour:
		return unit(int(d.Hours()), "hour")
	}
	return unit(int(d.Minutes()), "minute")
}

// chatView draws the status line and message box for the selected session.
func (m model) chatView() string {
	conv, width := m.filtered[m.cursor].conv, m.paneWidth()
	if m.boxHidden() {
		// The question in the message box's place, under its status line:
		// held or not, it's the same box.
		return strings.Join(fitPane(append(m.statusLines(conv, width), m.chatAsk()...), m.paneRoom()), "\n")
	}
	lines := append(m.runLines(), strings.Split(m.chatBox(conv, m.chatInput, m.chatFocus && !m.popupOver(), width), "\n")...) // a ! command's output, above the box
	return strings.Join(fitPane(lines, m.paneRoom()), "\n")
}

// spinnerFrames are the working line's glyph, out and back as Claude Code's is.
var spinnerFrames = []string{"·", "✢", "✳", "✶", "✻", "✽", "✻", "✶", "✳", "✢"}

// workingLine is what a busy session is doing, drawn as Claude Code's terminal
// does: its glyph and word in the agent's colour, then how long this turn has
// run, its output tokens so far and keys, the hints for the keys that work
// now ("esc to interrupt"). Claude Code keeps its verb and tip to itself, so
// the word is always the same and there's no tip.
func workingLine(conv transcript.Conversation, st sessions.SessionStat, now time.Time, keys ...string) string {
	_, colour := transcript.AgentGlyph(conv)
	frame := spinnerFrames[int(now.UnixMilli()/int64(chatFastRefresh/time.Millisecond))%len(spinnerFrames)]
	var facts []string
	// The status clock starts with the turn and steps don't reset it, but
	// Claude Code doesn't always reset it between turns either.
	if start := conv.TurnStart(st.Since); !start.IsZero() {
		facts = append(facts, formatTook(now.Sub(start)))
		if n := conv.OutputSince(start); n > 0 {
			count := transcript.FormatTokens(int(n))
			if n >= 1000 && n < 10000 { // the 2.5k Claude Code would say, not 2k
				count = fmt.Sprintf("%.1fk", float64(n)/1000)
			}
			facts = append(facts, "↓ "+count+" tokens")
		}
	}
	facts = append(facts, keys...)
	line := "\033[" + colour + "m" + frame + " Working…\033[0m"
	if len(facts) > 0 {
		line += " \033[90m(" + strings.Join(facts, " · ") + ")\033[0m"
	}
	return line
}

// failNoteMax bounds the rows for delivery warnings and queue status.
const failNoteMax = 4

// statusLines is what sits over conv's message box or question, width wide:
// let failures and queue notes wrap up to failNoteMax so the working
// clock cannot hide the delivery state or the advice about retrying.
func (m model) statusLines(conv transcript.Conversation, width int) []string {
	lines := m.deliveryLines(conv, width)
	if n := len(m.returnedDrafts[conv.SessionID]); n > 0 {
		hint := fmt.Sprintf("  %d unsent · Esc in empty box to recover", n)
		if width < 42 {
			hint = fmt.Sprintf("  Esc in empty box · %d unsent", n)
		}
		lines = append(lines, ansi.Truncate(hint, max(width, 1), "…"))
	}
	return lines
}
func (m model) deliveryLines(conv transcript.Conversation, width int) []string {
	if m.editingDraft() && m.questionWaiting() {
		return []string{" Question waiting · esc to answer"}
	}
	id, name := conv.SessionID, m.sessionName(conv)
	working, st := "", m.chatStatus[id]
	keys := m.turnHints(conv)
	if st.Status == "busy" {
		working = workingLine(conv, st, frameNow(), keys...) // the clock frames are keyed by (frame.go)
	}
	full := width
	width = max(width-lipgloss.Width(working), 0) // what's left for a note beside it
	left, wrapNote := "", ""
	codexStatus := func(timing string) {
		snippet := chatSnippet(m.pending[id], width-lipgloss.Width(timing)-4)
		wrapNote = "\033[90m" + timing + ": " + snippet + "\033[0m"
		left = "  " + wrapNote
	}
	note := m.sendNote[id]
	if q := m.codexPending[id]; note == "" && len(q) > 0 {
		note = q[len(q)-1].note
	}
	summary := m.codexQueueSummary(id, st.Status == "busy")
	switch {
	case summary != "":
		wrapNote = summary
		left = "  " + summary
	case m.pending[id] != "" && m.sending && note == "":
		left = "\033[90m  sending: " + chatSnippet(m.pending[id], width-40) + "\033[0m"
	case m.pending[id] != "" && conv.Kind == transcript.KindCodex && strings.HasPrefix(note, "✓ Queued for "):
		timing := "queued"
		if st.Status == "busy" {
			timing = "queued until the current turn ends"
		}
		codexStatus(timing)
	case m.pending[id] != "" && conv.Kind == transcript.KindCodex && (note == sessions.CodexQueueUnconfirmed || note == sessions.CodexTypingUnconfirmed):
		wrapNote = "\033[33m" + note + "\033[0m"
		left = "  " + wrapNote
	case m.pending[id] != "" && conv.Kind == transcript.KindCodex && m.typed[id]:
		// A busy Codex tab can keep typed input until its next tool call.
		// No transcript entry yet is not a reason to press Enter again.
		timing := "awaiting confirmation"
		if st.Status == "busy" {
			timing = "may be queued in Codex"
		} else if at := m.sentAt[id]; !at.IsZero() && time.Since(at) > heldTimeout {
			timing = "unconfirmed · check Codex tab"
		}
		codexStatus(timing)
	case m.pending[id] != "" && m.held[id]:
		left = "\033[33m  ⏸ held: approve it in " + name + " · " + chatSnippet(m.pending[id], width-50-len(name)) + "\033[0m"
	case m.pending[id] != "" && m.typed[id] && !m.sentAt[id].IsZero() && time.Since(m.sentAt[id]) > heldTimeout:
		// What to do comes first, so a narrow line cuts the message instead.
		left = "\033[31m  ✗ not arrived: press Enter in its tab · " + chatSnippet(m.pending[id], width-45) + "\033[0m"
	case m.pending[id] != "" && !m.sentAt[id].IsZero() && time.Since(m.sentAt[id]) > heldTimeout:
		why := " · if it runs with bypass permissions, approve it in that session"
		if m.chatStatus[id].Status == "waiting" {
			why = " · it may wait until its menu is answered"
		}
		left = "\033[33m  ⚠ not picked up yet: " + chatSnippet(m.pending[id], width-25-len(why)) + why + "\033[0m"
	case m.pending[id] != "" && (conv.Kind == transcript.KindCodex || conv.Kind == transcript.KindAgy):
		left = "\033[90m  awaiting confirmation: " + chatSnippet(m.pending[id], width-26) + "\033[0m"
	case m.pending[id] != "" && m.chatStatus[id].Status == "busy":
		left = "\033[90m  sent: " + chatSnippet(m.pending[id], width-48) + " · Claude sees it after its current step\033[0m"
	case m.pending[id] != "":
		left = "\033[90m  sent: " + chatSnippet(m.pending[id], width-40) + "\033[0m"
	case st.Status == "waiting" && m.possibleApproval(conv):
		open := keyEnter
		if m.chatFocus && strings.TrimSpace(m.chatInput.Value()) != "" {
			open = "Esc then " + keyEnter
		}
		left = "\033[1;" + amber + "m  ? possible approval · draft only · " + open + " opens its tab to check\033[0m"
	case m.chatStatus[id].Status == "waiting" && m.heldPrompt[id].ID == "" && m.heldPending(id): // its held copy is due, or was just answered (heldGrace)
		left = heldPendingLine
	case m.chatStatus[id].Status == "waiting" && m.heldPrompt[id].ID == "" && len(conv.Questions()) == 0 && conv.Pending == nil:
		// Nothing to draw (menus and prompts never reach the transcript, and
		// this one isn't in it yet): the line says where it is. A question
		// that is drawn says it in its box's footer (askLines).
		left = "\033[1;" + amber + "m  ? " + waitingLine(conv, m.notHeldWhy(conv)) + "\033[0m"
	case m.sendNote[id] != "":
		left = "  " + m.sendNote[id]
		if strings.Contains(m.sendNote[id], "✗") || strings.HasPrefix(m.sendNote[id], "⚠") {
			wrapNote = m.sendNote[id]
		}
	case m.starting[id] != (sessions.ResumeStart{}):
		left = "\033[" + amber + "m  " + startingText + ": " + keyEnter + " opens it\033[0m"
	}
	width = full
	// The key hints go before a note beside the line is cut for them.
	if len(keys) > 0 && working != "" && lipgloss.Width(working+left) > width {
		working = workingLine(conv, st, frameNow())
	}
	pad := func(s string) string { return s + strings.Repeat(" ", max(width-lipgloss.Width(s), 0)) }
	if wrapNote != "" && lipgloss.Width(working+left) > width {
		var rows []string
		for _, l := range carryStyles(strings.Split(ansi.Wrap(strings.TrimSpace(wrapNote), max(width-2, 1), ""), "\n")) {
			rows = append(rows, pad("  "+l+"\033[0m"))
		}
		if len(rows) > failNoteMax {
			rows = rows[:failNoteMax]
			rows[failNoteMax-1] = ansi.Truncate(strings.TrimRight(ansi.Strip(rows[failNoteMax-1]), " "), max(width-1, 1), "") + "…"
		}
		if working != "" { // its own row, over the note
			rows = append([]string{pad(ansi.Truncate(working, max(width, 1), "…") + "\033[0m")}, rows...)
		}
		return rows
	}
	return []string{pad(ansi.Truncate(working+left, max(width, 1), "…") + "\033[0m")}
}

// chatBox draws conv's status lines and the message box in, width wide.
func (m model) chatBox(conv transcript.Conversation, in textinput.Model, focus bool, width int) string {
	name, full := m.sessionName(conv), width
	rows := m.statusLines(conv, width)
	status := strings.Join(rows, "\n")

	in.Placeholder = "message " + name + "…  · !cmd or /cmd runs in it"
	if conv.Kind == transcript.KindCodex || conv.Kind == transcript.KindAgy {
		in.Placeholder = "message " + name + "…  · !cmd runs a shell command"
	}
	in.Width = chatInputWidth(width)
	if !focus {
		in.Blur() // no cursor while typing goes to the search
	}
	var border lipgloss.TerminalColor = palBorder
	if focus {
		border = palIndigo
	}
	if bashMode(in.Value()) {
		in = asBashMode(in)
		border = bashColour
		if strings.TrimSpace(ansi.Strip(status)) == "" { // a note, a warning or the working line keeps its place
			hint := "  ! runs a command in " + name + "'s tab, as its own shell mode"
			if why := m.bangInCCS(conv, in.Value()); why != "" {
				hint = "  ! runs a command here in ccs, in " + tildePath(conv.Cwd) + ": " + why
			} else if m.bangHeldBack(conv) {
				hint = "  ! waits for " + name + "'s menu to clear, then runs in its tab"
			}
			status = lipgloss.NewStyle().Foreground(bashColour).Render(ansi.Truncate(hint, max(full, 1), "…"))
			status += strings.Repeat(" ", max(full-lipgloss.Width(status), 0))
		}
	}
	box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(border).
		Width(max(width-2, 1)).Render(in.View())
	hint := paneHints(keyEsc, "list")
	if focus && m.questionWaiting() {
		hint = paneHints(keyEsc, "question")
	}
	if !focus {
		hint = paneHints(keyEnter, "to type")
		if m.waitSignal(conv) == waitPrompt && m.possibleApproval(conv) {
			hint = paneHints(keyEnter, "its tab")
		}
	}
	return status + "\n" + borderHint(box, hint, border)
}

// borderHint puts hint in the bottom border of box, near its right end, where
// it takes no room from the text; a box too narrow for it stays as it is.
func borderHint(box, hint string, border lipgloss.TerminalColor) string {
	i := strings.LastIndex(box, "\n") + 1
	edge := []rune(ansi.Strip(box[i:]))
	left := len(edge) - ansi.StringWidth(hint) - 5 // a space each side of it, two of the border and the corner
	if left < 3 {
		return box
	}
	line := lipgloss.NewStyle().Foreground(border)
	return box[:i] + line.Render(string(edge[:left])) + " " + hint + " " + line.Render(string(edge[len(edge)-3:]))
}

// bashMode says whether the message box's text would run as a command, in
// the session or in ccs: a single leading "!" ("!!" sends a literal "!" message), with
// commandLine's own trimming.
func bashMode(text string) bool {
	t := strings.TrimLeft(text, " \t")
	return strings.HasPrefix(t, "!") && !strings.HasPrefix(t, "!!")
}

// asBashMode is the box drawn as Claude Code draws bash mode: its "›" becomes
// a pink "!" and the text's own leading "!" is left out, so it shows once.
// in is a copy, so the draft itself is untouched.
func asBashMode(in textinput.Model) textinput.Model {
	v := in.Value()
	cut := strings.Index(v, "!") + 1
	pos := in.Position()
	in.Prompt = "! "
	in.PromptStyle = lipgloss.NewStyle().Foreground(bashColour).Bold(true)
	in.SetValue(v[cut:])
	in.SetCursor(max(pos-cut, 0))
	return in
}

// tildePath is path with the home folder shown as ~.
func tildePath(path string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if path == home {
			return "~"
		}
		if strings.HasPrefix(path, home+"/") {
			return "~" + path[len(home):]
		}
	}
	return path
}

// chatInputWidth is the text width of a message box width wide.
func chatInputWidth(width int) int { return max(width-8, 1) }

// chatSnippet is a pending message on one line, cut to width with a single "…".
func chatSnippet(s string, width int) string {
	return ansi.Truncate(strings.Join(strings.Fields(s), " "), max(width, 10), "…")
}

// sendCmd sends the message box's text to the selected live session.
func (m *model) sendCmd() tea.Cmd {
	if !m.selectedLive() {
		return nil
	}
	return m.sendTo(m.filtered[m.cursor].conv)
}

// sendTo sends the text in the message box to conv, a live session, and
// empties the box.
func (m *model) sendTo(conv transcript.Conversation) tea.Cmd {
	text := strings.TrimSpace(m.chatInput.Value())
	return m.sendLine(conv, text, text)
}

// beginSend starts tracking a send before the command can reach the agent.
func (m *model) beginSend(id, kind, text string) {
	m.beginSendWithWire(id, kind, text, text)
}

func (m *model) beginSendWithWire(id, kind, text, wire string) {
	if m.pending == nil {
		m.pending = make(map[string]string)
	}
	if kind == transcript.KindCodex {
		text = codexPendingPreview(text)
	}
	m.pending[id] = text
	delete(m.latestSocket, id)
	delete(m.held, id)
	delete(m.sendNote, id)
	delete(m.typed, id)
	delete(m.typedAt, id)
	delete(m.sentAt, id)
	if kind == transcript.KindCodex {
		m.startCodexDelivery(id, text, wire)
	}
	m.sending = true
}

// sendLine sends payload to conv and empties the box; draft is the box's
// text as typed, which a failure puts back (an escaped "!!x" stays "!!x").
func (m *model) sendLine(conv transcript.Conversation, draft, payload string) tea.Cmd {
	in := &m.chatInput
	text := payload
	if text == "" {
		return nil
	}
	if m.sending {
		m.errorMsg = "Still sending the last message…"
		return nil
	}
	id, name, kind := conv.SessionID, m.sessionName(conv), conv.Kind
	target := m.messageTarget(id)
	wire := text
	var images []pastedImage
	if box := m.pasted[id]; box != nil {
		wire, images = imageDelivery(text, box.images)
	}
	m.beginSendWithWire(id, conv.Kind, text, wire)
	msgID := m.startSocketSend(id, kind)
	in.SetValue("")
	return func() (msg tea.Msg) {
		defer func() {
			if r := recover(); r != nil {
				transcript.RecoverWorkerValue(r)
				msg = sendDoneMsg{id: id, msgID: msgID, note: "✗ Internal error, logged to " + transcript.WorkerPanicLog(), err: errors.New("panic"), text: draft}
			}
		}()
		note, err := deliverTo(kind, target, id, name, wire, msgID)
		return sendDoneMsg{fromBox: true, id: id, msgID: msgID, note: note, err: err, text: draft, images: images}
	}
}

func (m model) messageTarget(id string) sessions.LiveSession {
	return sessions.LiveSession{PID: m.livePIDs[id], Start: m.lastScan[id].Start, Unverified: m.unverified[id]}
}

func deliverTo(kind string, target sessions.LiveSession, id, name, text, msgID string) (string, error) {
	switch kind {
	case transcript.KindCodex:
		return sessions.DeliverCodexTo(target, id, name, text)
	case transcript.KindAgy:
		return sessions.DeliverAgy(target.PID, id, name, text, !target.Unverified)
	}
	return deliverMessage(target.PID, id, name, text, !target.Unverified, msgID)
}

// deliverMessage sends text to a live Claude Code session: typed into its
// terminal (iTerm tab / tmux pane) first when safe, else through its message
// socket as a fallback (for apps without a terminal, menus, slash/shell
// commands, or multi-line/control text). Never both: once typing or the socket
// attempted delivery, a later error isn't retried the other way.
// Typing needs a verified pid: keys typed into a recycled one reach a stranger.
func deliverMessage(pid int, id, name, text string, verified bool, msgID string) (string, error) {
	changed := func(err error) (string, error) {
		return "✗ Couldn't reach " + name + ": its session has changed", fmt.Errorf("%w: session file: %v", sessions.ErrUnsent, err)
	}
	f, err := sessions.ReadSessionFile(pid)
	if err != nil || f.SessionID != id {
		return changed(err)
	}
	t := strings.TrimSpace(text)
	isCmd := strings.HasPrefix(t, "/") || strings.HasPrefix(t, "!")
	if verified && f.Status != "waiting" && !isCmd && !hasControl(text) {
		where, err := typeIntoSession(pid, text)
		switch {
		case where != "" && err == nil:
			return "✓ Typed into " + name + "'s " + where + " (as you)", nil
		case where != "" && errors.Is(err, proc.ErrTimedOut):
			return "⚠ Typing into " + name + "'s " + where + " timed out; it may have been typed", err
		case where != "":
			return "✗ Couldn't type into " + name + "'s " + where + ": " + err.Error(), err
		}
	}
	if f.Socket != "" {
		err := sendViaSocket(f.Socket, sessions.PeerToken(pid, f.Socket), text, id, msgID)
		if err == nil {
			return "✓ Sent to " + name + " via its message socket (as a message from ccs)", nil
		}
		if !errors.Is(err, sessions.ErrNotConnected) {
			return "✗ Sending to " + name + " may have failed: " + err.Error(), err
		}
	}
	switch {
	case f.Status == "waiting":
		return "✗ Not typed into " + name + ": it's showing a menu, answer it in its tab", fmt.Errorf("%w: on a menu", sessions.ErrUnsent)
	case !verified:
		return "✗ Not typed into " + name + ": its process couldn't be checked against its session file", fmt.Errorf("%w: unverified pid", sessions.ErrUnsent)
	case isCmd:
		return "✗ Not typed into " + name + ": its message socket isn't reachable, and typed, a line starting " + t[:1] + " would run as a command", fmt.Errorf("%w: a command if typed", sessions.ErrUnsent)
	case hasControl(text):
		return "✗ Couldn't type into " + name + "'s terminal: the message contains control characters", fmt.Errorf("%w: control characters", sessions.ErrUnsent)
	}
	return "✗ Couldn't reach " + name + ": it isn't in iTerm or tmux and its message socket isn't reachable", fmt.Errorf("%w: unreachable", sessions.ErrUnsent)
}

// sendViaSocket writes one message to a Claude Code session's message
// socket: newline-delimited JSON, an auth line with the session's peer token
// first, then the message wrapped so the session sees it came from ccs.
func sendViaSocket(path, token, text, id, msgID string) error {
	return sessions.SendWithReceipt(path, token, ccsSender, transcript.CcsNote, text, id, msgID)
}

// waitReceipt delivers the next receipt to Update; it blocks, so an idle
// screen stays still.
func waitReceipt() tea.Msg { return <-sessions.ReceiptsCh }

// typeIntoSession types text into the terminal running pid and presses
// Enter on its own a moment later (sessions.SubmitDelay): its tmux pane, else
// its iTerm tab. where names what it used ("" if neither found it). A timeout
// may still have typed it, so it's not retried. Typing gives no receipt, so
// checkDelivered watches the transcript and the status line says when a typed
// message hasn't arrived.
func typeIntoSession(pid int, text string) (where string, err error) {
	return typeKeys(pid, text, true)
}

// typedNote: a send's note says the message was typed into its terminal.
func typedNote(note string) bool { return strings.HasPrefix(note, "✓ Typed into ") }

// typeKeys is typeIntoSession with Enter optional: a digit alone picks a
// question menu's option.
func typeKeys(pid int, text string, enter bool) (where string, err error) {
	return sessions.TypeKeys(pid, text, enter)
}

func (m *model) trackTyped(id string, at time.Time) {
	if m.sentAt == nil {
		m.sentAt = make(map[string]time.Time)
	}
	if m.typed == nil {
		m.typed = make(map[string]bool)
	}
	if m.typedAt == nil {
		m.typedAt = make(map[string]time.Time)
	}
	m.sentAt[id], m.typedAt[id], m.typed[id] = at, at, true
}

// checkDelivered clears a pending message once it shows up in the session's
// transcript, sent through the socket (wrapped) or typed.
func (m *model) checkDelivered(id string) {
	text := m.pending[id]
	// Codex can record input before its queue command returns. Save the
	// receipt now, since the next read may show another transcript segment.
	// checkCodexDelivered waits for the transport before reporting success.
	if text == "" || m.sending && m.sendNote[id] == "" && len(m.codexPending[id]) == 0 {
		return
	}
	for _, item := range m.items {
		if item.conv.SessionID != id {
			continue
		}
		if len(m.codexPending[id]) > 0 {
			m.checkCodexDelivered(item.conv)
			return
		}
		msgs := item.conv.Messages
		from := 0
		if a := m.socketSends[m.latestSocket[id]]; a != nil {
			if m.held[id] {
				return
			}
			from = a.prior
		}
		for i := len(msgs) - 1; i >= max(from, len(msgs)-20); i-- {
			if msgs[i].Role != "user" {
				continue
			}
			exact := sentText(msgs[i].Text) == text
			if exact || m.joinedTo(id, msgs[i].Text, msgs[i].Ts) {
				m.confirmDelivery(item.conv, exact)
				return
			}
		}
		// Claude Code logs a message as queued the moment it arrives while
		// it's busy (over the socket, or typed and submitted), then hands it
		// to Claude at the next step.
		for _, q := range item.conv.Queued {
			if sentText(q) == text || m.joinedTo(id, q, "") {
				delete(m.sentAt, id)
			}
		}
	}
}

func (m *model) confirmDelivery(conv transcript.Conversation, exact bool) {
	id := conv.SessionID
	m.forgetSocket(m.latestSocket[id])
	delete(m.codexPending, id)
	delete(m.pending, id)
	delete(m.sentAt, id)
	delete(m.held, id)
	name := m.sessionName(conv)
	switch {
	case !exact:
		m.sendNote[id] = "✓ Arrived in " + name + ", joined to text already in its box (typed, as you)"
	case m.typed[id]:
		m.sendNote[id] = "✓ Delivered to " + name + " (typed, as you)"
	case conv.Kind == transcript.KindCodex:
		m.sendNote[id] = "✓ Delivered to " + name + " (via codex queue)"
	case strings.Contains(m.sendNote[id], "socket"):
		m.sendNote[id] = "✓ Delivered to " + name + " (as a message from ccs)"
	}
	delete(m.typed, id)
	delete(m.typedAt, id)
}

// joinedSlack is how far before a typed send finished its joined line may be
// stamped: the line is written when Enter lands, a moment before the send
// reports back.
const joinedSlack = 30 * time.Second

// joinedTo says whether line (a user line stamped ts, or a queued message
// with no stamp, "") is the pending typed message joined to text that was
// already in the session's input box: typed after a draft, or after the text
// an interrupt put back, the two go in as one line ending with it. Only for
// a typed send (a socket message can't join anything), and only a line
// stamped no earlier than the send, so an old line that happens to end the
// same way doesn't count.
func (m model) joinedTo(id, line, ts string) bool {
	text, at := m.pending[id], m.typedAt[id]
	if !m.typed[id] || text == "" || at.IsZero() {
		return false
	}
	if ts != "" {
		t, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil || t.Before(at.Add(-joinedSlack)) {
			return false
		}
	}
	got := sentText(line)
	return len(got) > len(text) && strings.HasSuffix(got, text)
}

// sentText is a user line or queued message as ccs sent it: the body of one
// sent over the socket, a long typed one without its paste wrapping, and
// without an image note's paths.
func sentText(line string) string {
	if _, b, ok := transcript.PeerParts(line); ok {
		line = b
	}
	return strings.TrimSpace(transcript.StripImageNote(transcript.UnwrapPasted(line)))
}

// applyReceipt updates the status line from a session's delivery receipt.
func (m *model) applyReceipt(r sessions.ReceiptMsg) {
	a := m.socketSends[r.MsgID]
	if a == nil || a.session != r.ID {
		return
	}
	if !a.finished {
		// An early terminal outcome wins even if another held notice follows.
		if a.early.Status == "" || a.early.Status == "held" {
			a.early = r
		}
		return
	}
	current := m.latestSocket[r.ID] == r.MsgID
	if r.Status != "held" {
		m.forgetSocket(r.MsgID)
	}
	if !current {
		if r.Status != "held" && r.Status != "delivered" {
			m.recoverSocketDraft(a)
		}
		return
	}
	name := r.ID
	for _, item := range m.items {
		if item.conv.SessionID == r.ID {
			name = m.sessionName(item.conv)
		}
	}
	if m.sendNote == nil {
		m.sendNote = make(map[string]string)
	}
	if m.held == nil {
		m.held = make(map[string]bool)
	}
	delete(m.sentAt, r.ID) // a receipt beats the guess
	switch r.Status {
	case "held":
		m.held[r.ID] = true
	case "delivered":
		delete(m.held, r.ID)
		delete(m.pending, r.ID)
		m.sendNote[r.ID] = "✓ Delivered to " + name + " (as a message from ccs)"
	default:
		why := map[string]string{
			"denied":  "declined in that session",
			"expired": "it was held and expired without approval",
			"refused": "that session isn't accepting messages",
			"dropped": "dropped at its inbox",
		}[r.Status]
		if why == "" {
			why = r.Status
		}
		if r.Status == "dropped" && r.Reason != "" {
			why += " (" + r.Reason + ")"
		}
		delete(m.held, r.ID)
		delete(m.pending, r.ID)
		m.sendNote[r.ID] = "✗ " + name + " didn't take it: " + why
		if note := m.recoverSocketDraft(a); note != "" {
			m.sendNote[r.ID] += " · " + note
		}
	}
}

// heldTimeout is how long a socket message may go unqueued before ccs says
// the session may be holding it.
const heldTimeout = 5 * time.Second

// Claude Code frames socket messages as coming from a peer session, so a
// recipient can take one from ccs for another Claude and try to answer it
// there. The sender name and a leading note say it's the user; peerParts
// drops the note again for the preview.
const ccsSender = "the user, via ccs"

// peerEnds finds the other end of a peer message: which listed session's
// transcript holds a message, by its key (transcript.PeerRef.Key), kept in
// m.peerNotes. Peers are only ever added to a transcript, so once built it
// takes in just the new ones (update), whoever they are between.
type peerEnds struct {
	ids   []string       // the listed sessions, in order
	at    map[string]int // each one's place
	read  []peerRead     // what has been taken in of each
	index transcript.PeerIndex
	taken int // peers taken in, for tests
}

// peerRead is how many of a session's peers are taken in, and the last of
// them: another there means the transcript was replaced, not added to.
type peerRead struct {
	n    int
	last transcript.PeerRef
}

// update brings e up to date with items: from the start when the sessions
// listed, or their order, changed or one's peers aren't those it had with
// more after them.
func (e *peerEnds) update(items []listItem, cached map[string]peerLabelEntry) {
	same := len(e.ids) == len(items) && e.at != nil
	for i := 0; same && i < len(items); i++ {
		c, r := &items[i].conv, e.read[i]
		same = e.ids[i] == c.SessionID && len(c.Peers) >= r.n && (r.n == 0 || c.Peers[r.n-1] == r.last)
	}
	if !same {
		clear(cached)
		*e = peerEnds{ids: make([]string, len(items)), at: make(map[string]int, len(items)), read: make([]peerRead, len(items)),
			index: make(transcript.PeerIndex), taken: e.taken}
		for i := range items {
			e.ids[i] = items[i].conv.SessionID
			e.at[e.ids[i]] = i
		}
	}
	for i := range items {
		peers := items[i].conv.Peers
		n := len(peers)
		if n == e.read[i].n {
			continue
		}
		for _, p := range peers[e.read[i].n:] {
			// A new copy can prove delivery or make a match ambiguous.
			// Only cached views containing this text can change.
			for id, entry := range cached {
				if _, uses := entry.bodies[p.Key]; uses {
					delete(cached, id)
				}
			}
			e.index.Add(e.ids[i], p)
			e.taken++
		}
		e.read[i] = peerRead{n, peers[n-1]}
	}
}

// peerLabels is what the preview says about each of conv's peer messages'
// other ends, by message index: "To name ✓ arrived" or "From name". The
// other end is the session whose transcript holds the same message, else
// (live) the one on its socket. Without either, the preview keeps the name
// recorded in the envelope. Only a unique pair earns an arrival tick.
func (m model) peerLabels(conv transcript.Conversation) map[int]string {
	if len(conv.Peers) == 0 {
		return nil
	}
	e := &peerEnds{}
	if m.peerNotes != nil {
		m.peerRowsHash()
		e = &m.peerNotes.ends
	} else {
		e.update(m.items, nil)
	}

	names, ticked := map[string]string{}, map[string]string{}
	sockets := make(transcript.PeerSockets, len(m.livePIDs))
	for id, pid := range m.livePIDs {
		l := m.lastScan[id]
		sockets.Add(pid, id, l.Start, m.unverified[id] || l.Unverified || len(l.Copies) > 0)
	}
	peerName := func(id string) string {
		if n := m.chatStatus[id].Name; n != "" {
			return n
		}
		if i, ok := e.at[id]; ok {
			return m.items[i].conv.Title
		}
		return ""
	}
	nameOf := func(id string) string {
		name, ok := names[id]
		if i, listed := e.at[id]; !ok && listed {
			name = m.sessionName(m.items[i].conv)
			names[id] = name
		}
		return name
	}
	out := make(map[int]string, len(conv.Peers))
	for _, p := range conv.Peers {
		if p.MessageID != "" {
			out[p.Idx] = transcript.CleanText(p.Addr)
			if label := m.sentLabels[p.MessageID]; label != "" {
				out[p.Idx] += " · " + label
			}
			continue
		}
		id := e.index.Other(conv.SessionID, p, sockets, peerName)
		arrived := id != ""
		if id == "" {
			id = sockets.LabelID(p, peerName)
		}
		name := nameOf(id)
		switch {
		case p.Sent && name != "" && arrived:
			if ticked[name] == "" {
				ticked[name] = name + " \033[32m✓ arrived\033[0m"
			}
			out[p.Idx] = ticked[name]
		case p.Sent && name != "":
			out[p.Idx] = name
		case p.Sent:
			out[p.Idx] = transcript.ShortAddr(p.Addr)
		case name != "":
			out[p.Idx] = name
		}
	}
	return out
}

// peerLabelCache memoises peerLabels for the last few sessions selected.
// Working them out walks every session's peer messages, and the preview asks
// on every frame and every scroll step, so it's done again only when
// something it reads has changed (peerLabelKey). Kept per session, so
// selecting the orchestrator again after a worker finds its labels ready.
type peerLabelCache struct {
	bySession map[string]peerLabelEntry
	builds    int // how often peerLabels ran, for tests
	ends      peerEnds
	// topics is a hash of each untitled session's topic once a message has
	// given it (transcript.MessageTopic), which no later message changes:
	// finding it can walk every message of a long session.
	topics map[string]uint64
	// rowsHash is peerLabelKey's part for the listed sessions, worked out
	// for rowsFor: it reads every one, and the preview asks a few times an
	// Update.
	rowsFor  peerRowsKey
	rowsHash uint64
	rowsRead int // how often it was worked out, for tests
}

// peerRowsKey is what rowsHash depends on: the rows, and the names the live
// sessions' statuses give them. Never zero once worked out (made).
type peerRowsKey struct {
	items itemsKey
	names uint64
	made  bool
}

var topicSeed = maphash.MakeSeed()

// topicKey stands for what an untitled session's name falls back to (its
// topic), for peerLabelKey: the topic's hash once a message has given it,
// kept by session; until then its message count, since any message may.
func (c *peerLabelCache) topicKey(conv *transcript.Conversation) uint64 {
	if c == nil {
		return uint64(len(conv.Messages))
	}
	if k, ok := c.topics[conv.SessionID]; ok {
		return k
	}
	t, ok := transcript.MessageTopic(conv)
	if !ok {
		return uint64(len(conv.Messages))
	}
	if c.topics == nil {
		c.topics = map[string]uint64{}
	}
	k := maphash.String(topicSeed, t)
	c.topics[conv.SessionID] = k
	return k
}

// cachedPeerLabels is peerLabels through m.peerNotes.
func (m model) cachedPeerLabels(conv transcript.Conversation) map[int]string {
	c := m.peerNotes
	if c == nil || len(conv.Peers) == 0 {
		return m.peerLabels(conv)
	}
	k := m.peerLabelKey(conv)
	if e, ok := c.bySession[conv.SessionID]; ok && e.key == k {
		return e.notes
	}
	notes := m.peerLabels(conv)
	c.builds++
	if _, kept := c.bySession[conv.SessionID]; c.bySession == nil || (!kept && len(c.bySession) >= peerLabelSessions) {
		c.bySession = map[string]peerLabelEntry{}
	}
	bodies := make(map[string]struct{}, len(conv.Peers))
	for _, p := range conv.Peers {
		bodies[p.Key] = struct{}{}
	}
	c.bySession[conv.SessionID] = peerLabelEntry{key: k, notes: notes, bodies: bodies}
	return notes
}

// peerLabelEntry is one session's peer labels and the key they were worked
// out for.
type peerLabelEntry struct {
	bodies map[string]struct{}
	key    uint64
	notes  map[int]string
}

// peerLabelSessions is how many sessions' labels are kept.
const peerLabelSessions = 8

// peerLabelKey hashes what peerLabels reads: conv's peers, and for every
// listed session its id, its
// title, the name its status gives it and, with neither, its topic
// (what sessionName falls back to), plus the live sessions' pids. Not their
// messages: peerEnds.update drops just the cached labels affected by an
// append. It reads the items in place, never copying a conversation.
func (m model) peerLabelKey(conv transcript.Conversation) uint64 {
	h := fnvStart
	h.str(conv.SessionID)
	hashPeerTail(&h, conv.Peers)
	h.num(int(m.peerRowsHash()))
	var live uint64 // the map's order is random: sum each entry's own hash
	for id, pid := range m.livePIDs {
		e := fnvStart
		e.str(id)
		e.num(pid)
		l := m.lastScan[id]
		e.str(l.Start)
		if m.unverified[id] || l.Unverified || len(l.Copies) > 0 {
			e.num(-1)
		}
		live += uint64(e)
	}
	h.num(int(live))
	return uint64(h)
}

func hashPeerTail(h *fnv, peers []transcript.PeerRef) {
	h.num(len(peers))
	if len(peers) > 0 {
		h.num(int(maphash.Comparable(topicSeed, peers[len(peers)-1])))
	}
}

// peerRowsHash hashes the listed sessions for peerLabelKey, kept in
// m.peerNotes until the rows or a status's name change.
func (m *model) peerRowsHash() uint64 {
	key := peerRowsKey{items: m.itemsKey(), made: true}
	for id, st := range m.chatStatus { // summed, as the live pids are
		if st.Name != "" {
			e := fnvStart
			e.str(id)
			e.str(st.Name)
			key.names += uint64(e)
		}
	}
	c := m.peerNotes
	if c != nil && c.rowsFor == key {
		return c.rowsHash
	}
	h := fnvStart
	for i := range m.items {
		it := &m.items[i].conv
		h.str(it.SessionID)
		h.str(it.Title)
		name := m.chatStatus[it.SessionID].Name
		h.str(name)
		if name == "" && it.Title == "" {
			h.num(int(c.topicKey(it)))
		}
	}
	if c != nil {
		c.ends.update(m.items, c.bySession)
		c.rowsFor, c.rowsHash = key, uint64(h)
		c.rowsRead++
	}
	return uint64(h)
}

// fnv is an FNV-1a hash as peerLabelKey builds it.
type fnv uint64

const fnvStart fnv = 14695981039346656037

func (h *fnv) str(s string) {
	x := *h
	for i := 0; i < len(s); i++ {
		x = (x ^ fnv(s[i])) * 1099511628211
	}
	*h = (x ^ 0xff) * 1099511628211 // separator
}

func (h *fnv) num(n int) { *h = (*h ^ fnv(n)) * 1099511628211 }

// convByID indexes the listed sessions.
func (m model) convByID() map[string]transcript.Conversation {
	out := make(map[string]transcript.Conversation, len(m.items))
	for _, it := range m.items {
		out[it.conv.SessionID] = it.conv
	}
	return out
}

func (m *model) revealSession(id string) {
	if m.revealed == nil {
		m.revealed = map[string]bool{}
	}
	m.revealed[id] = true
}

// selectSession puts the cursor on session id, clearing the search if it
// hides it, and scrolls a wheel-scrolled list back to it (listFree).
func (m *model) selectSession(id string) {
	find := func() int {
		return slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == id })
	}
	if find() < 0 {
		m.revealSession(id)
		m.textInput.SetValue("")
		m.updateFilter()
	}
	m.openFoldsOf(id, find)
	if i := find(); i >= 0 {
		m.cursor = i
		m.previewScroll = 0
		m.listFree = false // auto-select, Tab or a link chose it: scroll it into view, as a key move does
		m.selectionMoved()
	} else {
		m.errorMsg = "That session isn't in the list (older than --max-age, or filtered out)"
	}
}
