package tui

// Prompts held by `ccs hook permission` (docs/remote.md): by ccs serve for
// its page, or, when no ccs serve --allow-write runs, by this ccs itself
// (tuiHold) for this list. Answered from here by their id (the owner's
// holder directly, or the control socket: mcp.HeldPrompts, mcp.AnswerHeld),
// never by typing into a terminal. Claude Code shows the same menu in the
// session's own tab meanwhile, and the first answer wins: one given in the
// tab drops ccs's copy on the next live tick (mcp.Holder.Reconcile). The
// selected session's held prompt is answered in the bottom pane: a
// question's menu (menu.go), or A allows and D denies a permission prompt
// (each asks y/n).

import (
	"errors"
	"fmt"
	"github.com/charmbracelet/x/ansi"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// heldEvery is the least time between asks for the held prompts;
// heldQuick while a wait's held copy is due (heldPending).
const (
	heldEvery = 2 * time.Second
	heldQuick = 250 * time.Millisecond
)

// heldGrace is how long the bottom pane holds back the transcript's view of
// a question (askLines) while something holds prompts: after a wait begins,
// since its held copy usually lands a moment after the status says waiting,
// and after a held prompt leaves the list (answered, sent back), since the
// status still says waiting until Claude Code moves on. Within it the pane
// shows only a dim "waiting on you…" status line (heldPendingLine), so the
// question only ever appears in the held menu; a question nothing holds
// (no hook, an older one, sent back to its tab) shows its transcript view
// once it has passed.
const heldGrace = time.Second

// heldClaimGrace is how long after this ccs takes the hold (startup, or the
// restart into an update) the pane waits for a waiting session's held copy
// rather than draw its question from the transcript. Prompts the last
// holder handed back come back only when their hooks dial again (every
// mcp hookRedial, a second) and the next ask lists them, so heldGrace from
// the wait's first sighting in this process is too short: without it, a
// question held before the restart flashed as the transcript's view.
const heldClaimGrace = 3 * time.Second

// answeredWait is the wait a held prompt ccs answered belonged to: its
// statusUpdatedAt (since) and when the answer was sent (at). While the
// session still reports that same wait, the answer just hasn't reached
// its status yet, so the transcript's view stays hidden however long that
// takes, up to heldAnsweredMax. setStat drops it when the wait ends or
// changes.
type answeredWait struct{ since, at time.Time }

// heldAnsweredMax bounds that: a session still on the same wait this long
// after its answer is waiting on something else, so its view shows.
const heldAnsweredMax = 30 * time.Second

// heldPendingLine is the status line while heldPending holds the
// transcript's view back: neutral, never the question itself.
const heldPendingLine = "\033[90m  waiting on you…\033[0m"

// paneNow is the bottom pane's clock: the time Update last finished (paneAt),
// so chatRows and chatView agree on heldPending within one frame; heldNow
// when nothing has set it (a test drawing the model directly).
func (m model) paneNow() time.Time {
	if !m.paneAt.IsZero() {
		return m.paneAt
	}
	return heldNow()
}

// heldPending: the selected pane should wait for session id's held copy
// rather than draw its question from the transcript: within heldGrace of
// its held prompt leaving the list (answered, sent back, or the holder
// gone), or, while something holds prompts (the last ask answered, or one
// is on its way), of its wait beginning. Without a holder only its tab can
// answer a new question, so its view shows at once.
func (m model) heldPending(id string) bool {
	if _, held := m.heldPrompt[id]; held {
		return false
	}
	now := m.paneNow()
	if a, ok := m.heldAnswered[id]; ok && m.chatStatus[id].Status == "waiting" && m.chatStatus[id].Since.Equal(a.since) && now.Sub(a.at) < heldAnsweredMax {
		return true // answered from ccs: its status and transcript lag behind, however long
	}
	if now.Sub(m.heldGone[id]) < heldGrace {
		return true
	}
	if m.claimGrace(now) {
		return true // this ccs has just taken the hold: handed-back prompts are on their way
	}
	if m.heldPrompt == nil && !m.heldBusy {
		return false
	}
	return now.Sub(m.waitSeen[id]) < heldGrace
}

// claimGrace: this ccs took the hold within heldClaimGrace of now.
func (m model) claimGrace(now time.Time) bool {
	return !m.holdTaken.IsZero() && now.Sub(m.holdTaken) < heldClaimGrace
}

// heldDue: some wait began within heldGrace (or this ccs has just taken the
// hold) and its held copy hasn't come.
func (m model) heldDue() bool {
	now := heldNow()
	for id, t := range m.waitSeen {
		if _, held := m.heldPrompt[id]; !held && (now.Sub(t) < heldGrace || m.claimGrace(now)) && m.chatStatus[id].Status == "waiting" {
			return true
		}
	}
	return false
}

// heldRetryMsg asks for the held prompts again while one is due.
type heldRetryMsg struct{}

// heldRetry keeps asking every heldQuick while a wait's held copy is due,
// whatever is selected (the chat tick runs only for a live selection).
func (m model) heldRetry() tea.Cmd {
	if !m.heldDue() {
		return nil
	}
	return tea.Tick(heldQuick, func(time.Time) tea.Msg { return heldRetryMsg{} })
}

// dropHeld forgets every held prompt (an error, or nothing holds any more),
// marking each gone so its question isn't drawn from the transcript at once.
func (m *model) dropHeld() {
	m.noteGone(nil)
	m.heldPrompt = nil
}

// noteGone marks gone each held prompt that held no longer has.
func (m *model) noteGone(held map[string]mcp.HeldPrompt) {
	for id, p := range m.heldPrompt {
		if q, ok := held[id]; !ok || q.ID != p.ID { // answered or sent back: its status may still say waiting
			if m.heldGone == nil {
				m.heldGone = make(map[string]time.Time)
			}
			m.heldGone[id] = heldNow()
		}
	}
}

// heldGuard and heldGuardGap pause the answer pane when ccs focused it by
// itself (auto-select, or a cleared search handing the keys back): keys in
// its first heldGuard, or while keys still come less than heldGuardGap
// apart, were meant for the search or a message box, so they're dropped
// with a note rather than answering the prompt.
const (
	heldGuard    = time.Second
	heldGuardGap = 600 * time.Millisecond
)

// heldNow is the clock the pane's guard and auto-select read; stubbed in tests.
var heldNow = time.Now

// The held prompts and their answers: this ccs's own holder when it owns
// the hold, else the owner's control socket; stubbed in tests.
var (
	heldPrompts = func() ([]mcp.HeldPrompt, error) {
		if h := ownHold(); h != nil {
			return h.List(), nil
		}
		return mcp.HeldPrompts()
	}
	answerHeld = func(id, choice string, labels map[int][]string, other map[int]bool, notes map[int]string) (string, error) {
		if h := ownHold(); h != nil {
			return h.Answer(id, choice, labels, other, notes)
		}
		return mcp.AnswerHeld(id, choice, labels, other, notes)
	}
	controlSock = func() bool {
		if ownHold() != nil {
			return true
		}
		_, err := os.Lstat(mcp.ControlSockPath())
		return err == nil
	}
)

// tuiHold is this ccs's holder while it owns the hold: when no ccs serve
// --allow-write (or another ccs) does, every prompt from the hook is held
// for this list, whatever the focus, since questions arrive while you're
// in another window, until it's answered (here or on the page), sent
// back, or ccs quits or yields to ccs serve (both hand it on to the next
// holder); none of those but an answer decides anything. There is no time
// limit: only Claude Code's own limit on the hook (mcp.HookTimeout) or the
// session ending lets it go. With ^T A on in ccs,
// ccs selects the session holding it (autoSelect), so the question is in
// front of you when you come back.
var tuiHold struct {
	sync.Mutex
	h *mcp.Holder
}

// tuiHoldConfig is how this ccs holds: every prompt (no MayHold: focus
// doesn't matter), no time limit (no Wait), and it yields to ccs serve.
func tuiHoldConfig() mcp.HoldConfig {
	return mcp.HoldConfig{Who: "tui", Yields: true}
}

// newTUIHolder makes this ccs's holder; stubbed in tests.
var newTUIHolder = func() *mcp.Holder { return mcp.NewHolder(tuiHoldConfig()) }

// ownHold is this ccs's holder while it owns the hold, else nil (never
// owned, or yielded to ccs serve).
func ownHold() *mcp.Holder {
	tuiHold.Lock()
	defer tuiHold.Unlock()
	if tuiHold.h != nil && !tuiHold.h.Owns() {
		tuiHold.h = nil
	}
	return tuiHold.h
}

// claimHold makes this ccs the owner when nothing else holds (the lock is
// free): at startup and from the live tick, at heldCmd's pace. A var:
// tests must never take the real lock.
var claimHold = claimHoldReal

func claimHoldReal() {
	tuiHold.Lock()
	defer tuiHold.Unlock()
	if tuiHold.h != nil && tuiHold.h.Owns() {
		return
	}
	tuiHold.h = nil
	if h := newTUIHolder(); h.Listen(false) == nil {
		tuiHold.h = h
	}
}

// holdsNow: this ccs owns the hold; a var for tests, which never take it.
var holdsNow = func() bool { return ownHold() != nil }

// releaseHold gives the hold up on the way out (quit, an error, or the
// restart into an update), handing every held prompt back with retry:
// each hook dials the next holder, so its question isn't lost, dropped or
// answered. Never a final release (Close), which would send them to their
// tabs for good.
func releaseHold(why string) {
	tuiHold.Lock()
	h := tuiHold.h
	tuiHold.h = nil
	tuiHold.Unlock()
	if h != nil {
		handBack(h, why)
	}
}

// handBack hands h's prompts back with retry; a var so tests can see it.
var handBack = func(h *mcp.Holder, why string) { h.Handoff(why) }

type heldMsg struct {
	prompts []mcp.HeldPrompt
	err     error
	calls   map[string]mcp.HookCall // the hook's last call for each waiting session (notHeldWhy)
}

// lastHookCall reads a session's last permission hook call; stubbed in tests.
var lastHookCall = mcp.LastHookCall

// hookCallsOf reads the last hook call of each session given, off the UI
// goroutine.
func hookCallsOf(ids []string) map[string]mcp.HookCall {
	calls := map[string]mcp.HookCall{}
	for _, id := range ids {
		if c, ok := lastHookCall(id); ok {
			calls[id] = c
		}
	}
	return calls
}

type heldDoneMsg struct {
	name, text string
	answers    int    // number of questions answered, independent of multi-select
	session    string // the session the answer was for: its outcome shows only there
	prompt     string // the held prompt answered
	err        error
}

// heldCmd asks ccs serve for its held prompts off the UI goroutine, at most
// every heldEvery and only while its control socket exists.
func (m *model) heldCmd() tea.Cmd {
	every := heldEvery
	if m.heldDue() {
		every = heldQuick
	}
	if m.heldBusy || time.Since(m.heldAt) < every {
		return nil
	}
	m.heldAt = time.Now()
	had := holdsNow()
	claimHold()
	if !had && holdsNow() {
		m.holdTaken = heldNow() // prompts handed back by the last holder dial this one now
	}
	if !controlSock() {
		m.dropHeld()
		return nil
	}
	m.heldBusy = true
	// Waiting sessions' hook calls come with the list, so notHeldWhy can
	// say why one isn't held without reading anything while drawing.
	var waiting []string
	for id, st := range m.chatStatus {
		if st.Status == "waiting" {
			waiting = append(waiting, id)
		}
	}
	return func() tea.Msg {
		p, err := heldPrompts()
		return heldMsg{prompts: p, err: err, calls: hookCallsOf(waiting)}
	}
}

func (m *model) applyHeld(msg heldMsg) {
	m.heldBusy = false
	m.hookCalls = msg.calls
	if msg.err != nil {
		m.dropHeld()
		return
	}
	held := map[string]mcp.HeldPrompt{}
	for _, p := range msg.prompts {
		if _, ok := held[p.Session]; !ok { // the oldest per session first
			held[p.Session] = p
		}
	}
	m.noteGone(held)
	m.heldPrompt = held
}

func (m model) heldByID(id string) (mcp.HeldPrompt, bool) {
	for _, p := range m.heldPrompt {
		if p.ID == id {
			return p, true
		}
	}
	return mcp.HeldPrompt{}, false
}

// heldLines shows a held prompt with its keys: a question's menu
// (menu.go), or a permission prompt's (permmenu.go).
func (m model) heldLines(h mcp.HeldPrompt, width int, active bool) []string {
	if len(h.Questions) > 0 {
		return m.menuLines(h, width, active)
	}
	return m.permLines(h, width, active)
}

// paneHeader is a held prompt's one header line: left on the left, a dim
// "also in its tab" on the right, padded to width.
func paneHeader(left string, width int) string {
	// Claude Code shows it there too, and ^X O goes there (the menu has
	// Enter); the key gives way first when narrow.
	for _, right := range []string{
		"\033[90malso in its tab · \033[1m" + openTabKey + "\033[22m go there\033[0m",
		"\033[90malso in its tab\033[0m",
	} {
		if gap := width - ansi.StringWidth(left) - ansi.StringWidth(right); gap >= 2 {
			return left + strings.Repeat(" ", gap) + right
		}
	}
	return ansi.Truncate(left, max(width, 10), "…")
}

// paneHeaderFor is paneHeader for h: an agy question isn't in its tab
// while ccs holds it (agy shows it only once it's let go), so its right
// side says ^X O sends it there instead.
func paneHeaderFor(h mcp.HeldPrompt, left string, width int) string {
	if h.Agent != transcript.KindAgy && h.Agent != transcript.KindCodex {
		return paneHeader(left, width)
	}
	for _, right := range []string{
		"\033[90mheld here · \033[1m" + openTabKey + "\033[22m sends it to its tab\033[0m",
		"\033[90mheld here\033[0m",
	} {
		if gap := width - ansi.StringWidth(left) - ansi.StringWidth(right); gap >= 2 {
			return left + strings.Repeat(" ", gap) + right
		}
	}
	return ansi.Truncate(left, max(width, 10), "…")
}

// openTabKey goes to the selected session's tab from anywhere, a held
// question's menu included.
const openTabKey = "^X O"

// paneHints is the pane's one dim hint row: keys bold, pairs joined by " · ".
func paneHints(pairs ...string) string { return paneHintsFit(0, pairs...) }

// paneHintsFit is paneHints within width (0: any). When the row is too
// wide, the obvious ↑↓ pair goes first, then pairs from the end, so it's
// never cut mid-word and Esc's way out stays as long as it can.
func paneHintsFit(width int, pairs ...string) string {
	row := func(ps []string) string {
		parts := make([]string, 0, len(ps)/2)
		for i := 0; i+1 < len(ps); i += 2 {
			parts = append(parts, "\033[1m"+ps[i]+"\033[22m "+ps[i+1])
		}
		return "\033[90m" + strings.Join(parts, " · ") + "\033[0m"
	}
	if width <= 0 || ansi.StringWidth(row(pairs)) <= width {
		return row(pairs)
	}
	if len(pairs) >= 4 && pairs[0] == "↑↓" {
		pairs = pairs[2:]
	}
	for len(pairs) > 2 && ansi.StringWidth(row(pairs)) > width {
		pairs = pairs[:len(pairs)-2]
	}
	return row(pairs)
}

// heldKey handles a key for its session's held prompt, in the bottom
// pane: a question's menu (menuKey) or a permission prompt's (permKey).
// done is false when the key isn't the prompt's.
func (m *model) heldKey(k string, msg tea.KeyMsg, conv transcript.Conversation) (cmd tea.Cmd, done bool) {
	h, ok := m.heldPrompt[conv.SessionID]
	if !ok {
		return nil, false
	}
	if mn := m.menus[h.ID]; mn != nil && mn.sent {
		return nil, k != "esc" // still allow leaving the pane
	}
	name := m.sessionName(conv)
	if len(h.Questions) > 0 {
		return m.menuKey(h, name, k, msg)
	}
	return m.permKey(h, name, k, msg)
}

func (m model) sessionNameByID(id string) string {
	for _, it := range m.items {
		if it.conv.SessionID == id {
			return m.sessionName(it.conv)
		}
	}
	return id
}

func (m *model) answerHeldCmd(h mcp.HeldPrompt, name, choice string, labels map[int][]string, other map[int]bool, notes map[int]string) tea.Cmd {
	// Commands run independently. Claim this prompt before dispatch so
	// a second key cannot race the first decision to the holder.
	mn := m.menuFor(h)
	if mn.sent {
		return nil
	}
	mn.sent = true
	m.sessionJobs++
	m.heldAt = time.Time{} // ask again straight after
	if choice != "mac" {   // until applyHeldDone, the prompt still being there
		m.setHeldNote("sending to " + name + "…")
		m.heldNoteFor = h.Session
	}
	return func() tea.Msg {
		text, err := answerHeld(h.ID, choice, labels, other, notes)
		done := heldDoneMsg{name: name, session: h.Session, prompt: h.ID, text: text, err: err}
		if choice == "answer" && err == nil {
			// The holder also supplies the phone confirmation, which repeats
			// every question, answer and note. We only need a receipt here.
			done.answers, done.text = len(labels), ""
		}
		return done
	}
}

func (m *model) applyHeldDone(msg heldDoneMsg) {
	// Only a definite failure permits a retry. The holder may still
	// list an answered prompt until the next poll.
	if mn := m.menus[msg.prompt]; mn != nil && msg.err != nil && !errors.Is(msg.err, mcp.ErrOutcomeUnknown) {
		mn.sent = false
	}
	m.heldErr = ""
	m.heldNoteFor = msg.session
	switch {
	case errors.Is(msg.err, mcp.ErrNoServe):
		m.heldErr = "Nothing holds prompts now: the prompt is in " + msg.name + "'s tab"
	case errors.Is(msg.err, mcp.ErrOutcomeUnknown):
		m.heldErr = "Sent to " + msg.name + ", but the reply never came: check its tab"
	case msg.err != nil:
		m.heldErr = "Couldn't answer " + msg.name + ": " + msg.err.Error()
	default:
		if msg.answers > 0 {
			m.setHeldNote("✓ " + countOf(msg.answers, "answer sent", "answers sent") + " · " + msg.name)
		} else {
			m.setHeldNote("✓ " + msg.name + ": " + strings.ReplaceAll(msg.text, "\n", " · "))
		}
		m.chatAfter, m.chatAfterID = msg.session, msg.prompt // keepChatAfterAnswer gives it the keys
		if m.heldAnswered == nil {
			m.heldAnswered = make(map[string]answeredWait)
		}
		m.heldAnswered[msg.session] = answeredWait{since: m.chatStatus[msg.session].Since, at: heldNow()}
		return
	}
	m.heldNote = ""
}

// setHeldNote says how a held-prompt key went, in the pane.
func (m *model) setHeldNote(s string) { m.heldNote, m.heldErr, m.heldNoteAt = s, "", "" }

// setMenuNote is setHeldNote for what is wrong with a key on h's menu: it
// shows only where it was said, on that prompt's question and row
// (menuPlace), so it never reads as being about another.
func (m *model) setMenuNote(h mcp.HeldPrompt, s string) {
	m.setHeldNote(s)
	m.heldNoteAt = m.menuPlace(h)
}

// menuPlace is where h's menu is: the prompt, its question and row.
func (m model) menuPlace(h mcp.HeldPrompt) string {
	mn := mn(m, h)
	return fmt.Sprintf("%s %d %d", h.ID, mn.step, mn.cursor)
}

// selectedHeld is the selected session's held prompt, if ccs serve holds one.
func (m model) selectedHeld() (mcp.HeldPrompt, transcript.Conversation, bool) {
	if len(m.filtered) == 0 || m.cursor >= len(m.filtered) || m.needsNoSession() {
		return mcp.HeldPrompt{}, transcript.Conversation{}, false
	}
	conv := m.filtered[m.cursor].conv
	h, ok := m.heldPrompt[conv.SessionID]
	return h, conv, ok && m.live[conv.SessionID]
}

// heldPaneLines is the bottom pane's held prompt: the prompt and its keys,
// then the last outcome; while the menu doesn't have the keys,
// how to give them to it.
func (m model) heldPaneLines(h mcp.HeldPrompt) []string {
	active := m.heldKeysActive()
	lines := m.heldLines(h, m.heldInner(), active)
	if !active { // as tall as with the keys, so going in moves nothing, and its ❯ as grey as the frame
		for i, l := range lines {
			lines[i] = strings.Replace(l, "\033[1;"+amber+"m❯", "\033[90m❯", 1)
		}
		for n := len(m.heldLines(h, m.heldInner(), true)) - 1; len(lines) < n; {
			lines = append(lines, "")
		}
	}
	switch {
	case m.heldErr != "" && (m.heldNoteFor == "" || m.heldNoteFor == h.Session):
		lines = append(lines, "\033[31m"+m.heldErr+"\033[0m")
	case m.heldNoteAt != "" && m.heldNoteAt != m.menuPlace(h): // said of another prompt, question or option
	case m.heldNote != "" && (m.heldNoteAt != "" || m.heldNoteFor == "" || m.heldNoteFor == h.Session):
		lines = append(lines, "\033[90m"+m.heldNote+"\033[0m")
	}
	if !active {
		lines = append(lines, paneHints(keyEnter, "answer", openTabKey, "its tab"))
	}
	return lines
}

// heldHere: the bottom pane has the selected session's held prompt, so Enter
// gives it the keys rather than going to its tab.
func (m model) heldHere() bool {
	_, _, ok := m.heldOnPane()
	return ok
}

// heldPermissionShown: the held prompt on screen is a permission prompt.
func (m model) heldPermissionShown() bool {
	h, ok := m.heldShown()
	return ok && len(h.Questions) == 0
}

// Only an explicit click or Enter can transfer a search to this question.
func (m *model) focusHeldPane(h mcp.HeldPrompt) {
	m.heldFocus, m.heldAutoAt, m.menuLeft, m.chatFocus = true, time.Time{}, "", false
	if len(h.Questions) > 0 && m.textInput.Value() != "" {
		m.searchQuestion = h.ID
	}
	if m.needs != nil {
		m.prScr.pane, m.needs.inFor = true, h.ID
	}
}

// heldKeysActive: the menu (or a permission prompt's keys) takes keys now:
// it was given them (heldFocus: Enter, → or a click on it, Tab or
// auto-select landing there) and nothing covers it or has them instead. ↑/↓
// only show it, so going through the list never answers anything.
func (m model) heldKeysActive() bool {
	// Only while it's drawn (heldDrawn: the same rule chatAsk draws by), and
	// never with a pending chord or a prompt open, focused or not.
	if m.chording() || m.prompting() || m.listOnly() || m.screenCovers() || m.needs != nil && !m.prScr.pane { // listOnly: the menu is in the session's own pane
		return false
	}
	h, _, ok := m.heldDrawn()
	if !ok {
		return false
	}
	if m.textInput.Value() != "" {
		return m.heldFocus && m.searchQuestion != "" && m.searchQuestion == h.ID
	}
	return m.heldFocus
}

// heldEnterable: → gives the held prompt on screen the keys. With a search
// typed it moves in the search, and Enter is the way in.
func (m model) heldEnterable() (mcp.HeldPrompt, bool) {
	if m.chording() || m.prompting() || m.listOnly() || m.prScr != nil || m.chatFocus || m.heldFocus || m.textInput.Value() != "" {
		return mcp.HeldPrompt{}, false
	}
	h, _, ok := m.heldDrawn()
	return h, ok
}

// heldDrawn is the held prompt the bottom pane draws right now: the
// selected session's, held and live, while it waits on its menu or prompt
// (waitSignal, chatAsk's own rule) and nothing covers the pane (the usage
// screen, help, a popup). Drawing, key routing and the menu's appearance
// clock all go by it, so the menu never takes a key it isn't showing.
func (m model) heldDrawn() (mcp.HeldPrompt, transcript.Conversation, bool) {
	if m.helpOpen || m.popupOpen() {
		return mcp.HeldPrompt{}, transcript.Conversation{}, false
	}
	return m.heldOnPane()
}

// heldOnPane is the held prompt the bottom pane draws, covered or not: under
// help or a popup (an update's "ccs updated itself" among them) it stays the
// held menu, inactive, rather than fall back to the transcript's view of a
// question ccs holds. heldDrawn adds "and nothing covers it", for the keys
// and for what counts as seen.
func (m model) heldOnPane() (mcp.HeldPrompt, transcript.Conversation, bool) {
	h, conv, ok := m.selectedHeld()
	if !ok || m.editingDraft() || m.waitSignal(conv) != waitPrompt {
		return mcp.HeldPrompt{}, transcript.Conversation{}, false
	}
	return h, conv, true
}

// revealQuestion gives the prompt a fresh guard against keys already in flight.
func (m *model) revealQuestion() {
	m.chatFocus = false
	m.landed = m.selectedSession()
	m.chatAfter, m.chatAfterID = m.landed, m.heldPrompt[m.landed].ID
	if h, _, ok := m.heldOnPane(); ok {
		m.focusHeldPane(h)
		m.searchQuestion = h.ID
		m.heldAutoAt = heldNow()
	}
}

// heldPaneKey handles a key while the held prompt has the keys
// (heldKeysActive): a question's menu (menu.go), or a permission prompt's
// (permmenu.go: ↑/↓, Enter or a digit sends the row, A yes, D no).
// Esc, or ← at its start, leaves it for the list: then ↑/↓ move the list,
// and → or Enter give it the keys again (Tab is never the menu's: it goes to the next session that needs you). ^P/^N and ^X chords
// always fall through, PgUp/PgDn too unless they scroll the review or a
// preview taller than its box, and so do keys with a job of their own
// (elsewhere). Any other key the prompt doesn't use does nothing. Right after an auto-select the guard drops keys still
// being typed.
func (m *model) heldPaneKey(msg tea.KeyMsg, prevKey time.Time) (tea.Cmd, bool) {
	h, conv, ok := m.selectedHeld()
	if !ok {
		m.heldFocus = false
		return nil, false
	}
	k := msg.String()
	menu := len(h.Questions) > 0
	boxOpen := m.menus[h.ID] != nil && m.menus[h.ID].editing != boxNone
	review := menu && m.menus[h.ID] != nil && m.menus[h.ID].step >= len(h.Questions)
	switch {
	case (k == "pgup" || k == "pgdown") && review && !boxOpen:
		// the review scrolls with them (menuKey)
	case (k == "pgup" || k == "pgdown") && menu && m.previewScrolls(h):
		// so does a preview taller than its box (menuKey)
	case (k == "pgup" || k == "pgdown") && !boxOpen:
		body, _, room, _ := m.heldParts(h)
		if room < 3 || len(body) <= room {
			return nil, false
		}
		mn := m.menuFor(h)
		last := len(body) - (room - 1)
		step := max(1, room-2)
		switch {
		case mn.readAt == 0 && k == "pgdown":
			mn.readAt = last
		case k == "pgup":
			mn.readAt = min(last, max(1, mn.readAt-step))
		default:
			mn.readAt = min(last, mn.readAt+step)
		}
		return nil, true
	case k == "ctrl+p", k == "ctrl+n", k == "pgup", k == "pgdown", k == "shift+up", k == "shift+down", k == "ctrl+c", k == "tab", k == "shift+tab", k == "ctrl+x", k == "ctrl+t":
		return nil, false
	case (strings.HasPrefix(k, "ctrl+") || strings.HasPrefix(k, "alt+")) && !boxOpen:
		return nil, !m.elsewhere(k) // the search's editing keys do nothing; an open box edits with them
	}
	leave := func() (tea.Cmd, bool) {
		m.chatAfter, m.chatAfterID = "", ""
		m.heldFocus, m.menuLeft, m.landed = false, h.ID, ""
		if m.selectHandled == nil {
			m.selectHandled = map[string]string{}
		}
		m.selectHandled[conv.SessionID] = "held " + h.ID // auto-select doesn't go back in
		return nil, true
	}
	if !m.heldAutoAt.IsZero() {
		now := heldNow()
		if now.Sub(m.heldAutoAt) < heldGuard || now.Sub(prevKey) < heldGuardGap {
			m.setMenuNote(h, "paused: ccs just brought this up, so that key was dropped; press it again")
			return nil, true
		}
		m.heldAutoAt = time.Time{}
	}
	if mn := m.menus[h.ID]; mn != nil && mn.readAt != 0 {
		shown := k != "esc" && m.choiceInView(h)
		mn.readAt = 0
		// Return to the choices before acting on any of them, unless the
		// highlighted one is on screen already. A resize may already have
		// made the whole menu visible.
		if body, _, room, _ := m.heldParts(h); !shown && room >= 3 && len(body) > room {
			if k == "enter" { // say so: a silent Enter reads as stuck
				m.setMenuNote(h, "back at the choices: press "+keyEnter+" again to answer")
			}
			return nil, true
		}
	}
	if k == "left" && !boxOpen && (!menu || m.menuFor(h).step == 0) { // as from a PR's pane
		return leave()
	}
	if k != "esc" && m.heldTooShort() {
		return nil, true
	}
	if boxOpen && (msg.Type == tea.KeyCtrlV || msg.Type == tea.KeyEnter) {
		if m.clipPending != nil {
			m.setMenuNote(h, pasteWaiting)
			return nil, true
		}
		if msg.Type == tea.KeyCtrlV {
			m.clipSerial++
			target := m.menuPasteTarget(m.menus[h.ID])
			m.clipPending = &target
			return clipTextCmd(target), true
		}
	}
	cmd, done := m.heldKey(k, msg, conv)
	if !done && k == "esc" { // Esc with no box open: back to the list, progress kept
		return leave()
	}
	if !done && !m.elsewhere(k) {
		// Only where nothing worth keeping is shown, and not on ^Y, which has no search.
		if types(msg) && m.needs == nil && m.heldErr == "" && (m.heldNote == "" || m.heldNoteAt != "") {
			m.setMenuNote(h, searchHint)
		}
		return nil, true
	}
	return cmd, done
}

// autoSelect: with ^T A on and its target ccs or both (focusInCCS), once
// you've stopped typing in ccs for autoFocusIdle, select a session whose
// prompt ccs holds, the oldest first, and focus its answer pane behind the
// guard, else a session waiting in its tab. Off, it does nothing: the held
// question waits in the list for Tab. One at a time: never off a held
// prompt that's still waiting (the next comes once it's answered or sent
// back). Never while a popup or prompt is open, the search holds text or
// any box holds unsent text. Once per wait. A deliberate exception to "the
// selection never changes without the user".
func (m *model) autoSelect() {
	if m.needs != nil || !m.focusInCCS() || m.chording() || m.prompting() || m.heldFocus || m.textInput.Value() != "" || m.hasDraft() ||
		heldNow().Sub(m.lastActive()) < autoFocusIdle ||
		slices.ContainsFunc(m.overPopups(), func(p popup) bool { return p.open }) {
		return
	}
	if m.selectHandled == nil {
		m.selectHandled = map[string]string{}
	}
	if h, conv, ok := m.heldOnPane(); ok && h.At.After(m.userPickAt) && m.selectHandled[conv.SessionID] != "held "+h.ID {
		// It came up on the session you were already on, not one you moved to.
		m.selectHandled[conv.SessionID] = "held " + h.ID
		m.heldFocus, m.heldAutoAt, m.autoSelectAt = true, heldNow(), heldNow()
		return
	}
	if m.selectionNeedsYou() {
		return // you may be reading its question: stay until it's answered (Tab moves on)
	}
	pick, mark, held := "", "", false
	ids := make([]string, 0, len(m.heldPrompt))
	for id := range m.heldPrompt {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { // the oldest held first
		a, b := m.heldPrompt[ids[i]], m.heldPrompt[ids[j]]
		if !a.At.Equal(b.At) {
			return a.At.Before(b.At)
		}
		return ids[i] < ids[j]
	})
	for _, id := range ids {
		if m.live[id] && m.selectHandled[id] != "held "+m.heldPrompt[id].ID {
			pick, mark, held = id, "held "+m.heldPrompt[id].ID, true
			break
		}
	}
	if pick == "" {
		ids = ids[:0]
		for id, st := range m.chatStatus {
			if _, held := m.heldPrompt[id]; st.Status == "waiting" && m.live[id] && !held { // a held one is the branch above's
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		for _, id := range ids {
			if mk := "wait " + m.chatStatus[id].Since.String(); m.selectHandled[id] != mk {
				pick, mark = id, mk
				break
			}
		}
	}
	if pick == "" {
		return
	}
	if ago, held := m.pickHeld(); held && m.selectedSession() != pick {
		if k := pick + " " + mark; m.pickNoted != k { // once per wait; it moves there once the hold ends
			m.pickNoted = k
			state.LogActivity("auto-select held: you picked %s %ds ago", m.focusName(m.userPick), int(ago.Seconds()))
		}
		return
	}
	m.selectHandled[pick] = mark
	if len(m.filtered) > 0 && m.filtered[m.cursor].conv.SessionID == pick && (!held || m.heldFocus) {
		return
	}
	if slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == pick }) < 0 {
		return // not in the list (filtered out): nothing to select
	}
	m.landOn(pick)
	m.autoSelectAt = heldNow()
	if held {
		m.heldFocus, m.heldAutoAt = true, heldNow()
	}
	state.LogActivity("auto-select: selected %s in ccs (%s)", m.focusName(pick), map[bool]string{true: "held in ccs too", false: "waiting in its tab"}[held])
}

// userSelectHold is how long a session you selected yourself stays
// selected: auto-select doesn't move off it, and auto-focus doesn't switch
// the terminal away from ccs, until this long after your last pick of it.
const userSelectHold = 60 * time.Second

// noteUserPick records a selection you made: a key or a click that moved
// it (arrows, Tab, a link in ^O, a search), or Enter on the selected
// session. Only input counts, so auto-select's own move (after this, in
// Update) and a refresh that drops a session never start the hold.
func (m *model) noteUserPick(msg tea.Msg, before string) {
	var input, enter bool
	switch k := msg.(type) {
	case tea.KeyMsg:
		input, enter = true, k.String() == "enter"
	case tea.MouseMsg:
		input = true
	}
	if input && (m.selectedSession() != before || enter) {
		m.markUserPick()
	} else if k, ok := msg.(tea.KeyMsg); ok && k.Type != tea.KeyTab && k.Type != tea.KeyShiftTab {
		m.beenOn = m.selectedSession() // Tab itself says nothing of the session it is pressed on
	}
}

// markUserPick starts (or restarts) the hold on the selected session.
func (m *model) markUserPick() {
	if id := m.selectedSession(); id != "" {
		m.userPick, m.userPickAt, m.beenOn = id, heldNow(), id
	}
}

// pickHeld: the selection is still the session you picked, under
// userSelectHold ago; and how long ago that was.
func (m model) pickHeld() (time.Duration, bool) {
	ago := heldNow().Sub(m.userPickAt)
	return ago, m.userPick != "" && m.selectedSession() == m.userPick && ago < userSelectHold
}

// lastActive is when you last did anything in ccs that auto-select must
// wait out: a key, the mouse (a click or the wheel moves the selection
// too), or ccs's own last auto-select, so two never land back to back.
func (m model) lastActive() time.Time {
	t := m.lastKeyAt
	for _, u := range []time.Time{m.lastMouse, m.autoSelectAt} {
		if u.After(t) {
			t = u
		}
	}
	return t
}

// selectionNeedsYou: the selected session itself waits on you (a question
// ccs holds for it, or a menu or prompt in its tab) or its message box
// holds unsent text. Auto-select and auto-focus never take you away from
// it, since you may be reading it; Tab moves on by hand.
func (m model) selectionNeedsYou() bool {
	if len(m.filtered) == 0 || m.cursor >= len(m.filtered) {
		return false
	}
	c := m.filtered[m.cursor].conv
	if _, held := m.heldPrompt[c.SessionID]; held {
		return true
	}
	return m.waitSignal(c) == waitPrompt || m.activeChatDraft()
}

// keepChatAfterAnswer: once a question answered from ccs has gone from the
// pane, the same session's message box takes the keys, as ^S would give
// them. Another question of that session's drawn first keeps them for its
// menu; moving the selection drops it.
func (m *model) keepChatAfterAnswer() {
	id := m.chatAfter
	if id == "" {
		return
	}
	if len(m.filtered) == 0 || m.cursor >= len(m.filtered) || m.filtered[m.cursor].conv.SessionID != id {
		m.chatAfter, m.chatAfterID = "", ""
		return
	}
	if h, _, drawn := m.heldDrawn(); drawn && h.ID != m.chatAfterID {
		m.chatAfterID = h.ID // keep the draft until the last question goes
		if m.chatInput.Value() == "" {
			m.chatAfter, m.chatAfterID = "", ""
		}
		m.focusHeldPane(h)
		m.searchQuestion = h.ID
		m.heldAutoAt = heldNow()
		return
	}
	if h, held := m.heldPrompt[id]; held && h.ID == m.chatAfterID || m.boxHidden() {
		return // the answered one still showing: wait for it to go
	}
	if !m.selectedLive() || m.popupOpen() || m.prompting() || m.textInput.Value() != "" && m.chatInput.Value() == "" {
		return
	}
	if m.needsSession() {
		m.prScr.pane, m.needs.inFor = true, ""
	}
	m.chatFocus, m.heldFocus, m.heldAutoAt = true, false, time.Time{}
	m.chatAfter, m.chatAfterID = "", ""
}

// heldCount is how many prompts this ccs holds now, an answer on its way
// included; stubbed in tests.
var heldCount = func() int {
	if h := ownHold(); h != nil {
		return h.Active()
	}
	return 0
}

// heldPaging lets a browser keep local conversation scrolling except
// when the held menu, its review or its preview owns the page keys.
func (m model) heldPaging() bool {
	if !m.heldKeysActive() || m.heldTooShort() {
		return false
	}
	h, _, ok := m.selectedHeld()
	if !ok {
		return false
	}
	mnu := mn(m, h)
	if mnu.editing != boxNone {
		return false
	}
	if len(h.Questions) > 0 && (mnu.step >= len(h.Questions) || m.previewScrolls(h)) {
		return true
	}
	body, _, room, _ := m.heldParts(h)
	return room >= 3 && len(body) > room
}
