package tui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// ============================================================================
// Live sessions waiting on the user: their statuses, the header's waiting
// count, the question shown in the bottom pane, and ^T A auto-focus. All
// answering happens in the main view (held prompts in its bottom pane,
// held.go and menu.go; the rest in their own tab). The ^X W overlay that
// used to list waits is gone: see docs/design/input-prompt-overlay.md.
// ============================================================================

// amber marks a live session that's busy, or (as a ?) waiting on you.
const amber = github.Amber

// How a live session waits on the user.
const (
	waitNone   = iota
	waitPrompt // its session file says "waiting": a permission prompt or a question menu
	waitAsked  // idle, and its last message ends in "?": a guess
)

func (m *model) waitSignal(conv transcript.Conversation) int {
	if !m.live[conv.SessionID] {
		return waitNone
	}
	switch m.chatStatus[conv.SessionID].Status {
	case "waiting":
		return waitPrompt
	case "idle":
		if n := lastSaid(conv.Messages); n >= 0 && conv.Messages[n].Role == "assistant" && asks(conv.Messages[n].Text) {
			return waitAsked
		}
	}
	return waitNone
}

// asks: the text ends in a question. Markdown closing it ("(yes?)", "push?**")
// still asks; a bare "?" doesn't.
func asks(text string) bool { return transcript.Asks(text) }

// setStat records a live session's status; it's the only place statuses are
// set. A read without a status says nothing and is skipped.
func (m *model) setStat(id string, st sessions.SessionStat) {
	if st.Status == "" {
		return
	}
	if i, ok := m.itemAt(id); ok {
		st = sessions.StatNow(st, &m.items[i].conv) // busy left in the file after the turn ended reads idle
	}
	if m.chatStatus == nil {
		m.chatStatus = make(map[string]sessions.SessionStat)
	}
	if prev := m.chatStatus[id]; st.Status == "waiting" && (prev.Status != "waiting" || !prev.Since.Equal(st.Since)) {
		// A wait begins: its held copy is due, so ask for it now.
		if m.waitSeen == nil {
			m.waitSeen = make(map[string]time.Time)
		}
		m.waitSeen[id] = heldNow()
		m.heldAt = time.Time{}
	}
	if a, ok := m.heldAnswered[id]; ok && (st.Status != "waiting" || !st.Since.Equal(a.since)) {
		delete(m.heldAnswered, id) // the answered wait ended or changed
	}
	m.chatStatus[id] = st
	// A dispatch can encounter a menu after the last scan. Give it one
	// more try only after a fresh status for that same session.
	if q := m.bangQueue[id]; len(q) > 0 {
		q[0].waitForStatus = false
	}
}

// applyStats takes the live tick's statuses and forgets sessions that are
// gone (the live tick keeps one whose file is briefly unreadable while its
// process runs).
func (m *model) applyStats(stats map[string]sessions.SessionStat) {
	if stats == nil {
		return
	}
	for id, st := range stats {
		m.setStat(id, st)
	}
	for id := range m.chatStatus {
		if !m.live[id] {
			delete(m.chatStatus, id)
		}
	}
	for id := range m.waitSeen {
		if !m.live[id] {
			delete(m.waitSeen, id)
		}
	}
	for id := range m.heldGone {
		if !m.live[id] {
			delete(m.heldGone, id)
		}
	}
	for id := range m.heldAnswered {
		if !m.live[id] {
			delete(m.heldAnswered, id)
		}
	}
	m.dropDrafts()
}

// needsYou: a live session waiting on the user now: a question ccs holds,
// or a menu or prompt in its tab.
func (m model) needsYou(c transcript.Conversation) bool {
	if !m.live[c.SessionID] {
		return false
	}
	_, held := m.heldPrompt[c.SessionID]
	return held || m.waitSignal(c) == waitPrompt
}

// Tab's tiers, most urgent first. attentionNone is not a stop.
const (
	attentionNone   = iota
	attentionWaits  // a question ccs holds, or a menu or prompt in its tab (needsYou)
	attentionAsked  // idle, its last message asks something (the light magenta ?)
	attentionStuck  // stopped by an error, or far too long on one command (the red !, stuck.go)
	attentionUnread // done since you last looked (the cyan ✓)
	attentionReady  // a PR ready to merge (the PRS column's ✓)
	attentionOpenPR // any other open PR: needs you, waiting or draft
	attentionTiers  = attentionOpenPR
)

// attention is c's tier for Tab. Done-unread is the cyan ✓ exactly: a live,
// idle session (liveGroup 2) whose last message you haven't looked at, and
// not the one being read now; an exited session shows no tick, so it
// isn't a stop. The PR tiers count PRs as the PRS column does (prCounts:
// not looked up yet or not found doesn't count; merged and closed aren't
// open), live or not.
func (m model) attention(c transcript.Conversation) int {
	if a := m.liveAttention(c); a != attentionNone {
		return a
	}
	return m.prAttention(c)
}

// liveAttention is c's tier among the first four, attentionNone for none:
// only a running session, or one starting in its tab, can have one
// (liveNeeds relies on it).
func (m *model) liveAttention(c transcript.Conversation) int {
	switch m.needGroup(c) { // ^Y's rule, and ccs serve's page's
	case needsQuestion:
		return attentionWaits
	case needsAsked:
		return attentionAsked
	case needsLogin, needsHalted:
		return attentionStuck
	}
	if m.live[c.SessionID] && m.liveGroup(c) == 2 && m.unseen(c) && c.SessionID != m.viewing {
		return attentionUnread
	}
	return attentionNone
}

// prAttention is c's tier among the PR ones, attentionNone for none.
func (m *model) prAttention(c transcript.Conversation) int {
	switch n := m.prCounts(c); {
	case n[github.PRReady] > 0:
		return attentionReady
	case n[github.PRFix]+n[github.PRWaiting]+n[prDraft] > 0:
		return attentionOpenPR
	}
	return attentionNone
}

// tabPast is a session Tab has gone past, and what it needed then (stopSig):
// once that changes, a new question say, it's a stop again.
type tabPast struct{ id, sig string }

// tabRoundMax is how long Tab remembers what it went past: a press after a
// longer break starts again at the most urgent.
const tabRoundMax = 10 * time.Minute

// stopSig is what c needs the user for, "" when it's no stop of Tab's.
func (m model) stopSig(c transcript.Conversation) string {
	switch tier := m.attention(c); tier {
	case attentionNone:
		return ""
	case attentionWaits:
		if p, held := m.heldPrompt[c.SessionID]; held {
			return "held " + p.ID
		}
		return "waits " + m.chatStatus[c.SessionID].Since.String()
	case attentionAsked:
		return "asked " + c.LastTimestamp
	case attentionStuck:
		return "stuck " + c.LastErrorTs
	default:
		return strconv.Itoa(tier)
	}
}

// startTab drops what Tab went past that needs nothing now, or something
// else, or all of it after a long break.
func (m *model) startTab() {
	now := time.Now()
	if now.Sub(m.tabPressed) > tabRoundMax {
		m.tabPassed = nil
	}
	m.tabPressed = now
	m.tabPassed = slices.DeleteFunc(m.tabPassed, func(s tabPast) bool {
		i, ok := m.itemAt(s.id)
		return !ok || m.stopSig(m.items[i].conv) != s.sig
	})
}

// tabArrives: Tab stops at the session already selected, for one ccs put you
// on (it was selected as ccs opened, or ccs selected it itself) that needs
// you as much as any other. You haven't been there, so going past it would
// leave it until after all the others. It counts as been to from then on.
func (m *model) tabArrives() bool {
	m.startTab()
	here := m.selectedSession()
	i, found := m.itemAt(here)
	if !found || here == m.beenOn {
		return false
	}
	at := m.attention(m.items[i].conv)
	if at == attentionNone || at >= attentionReady {
		return false
	}
	if _, tier, ok := m.stepWaiting(1, m.tabPassed); ok && tier < at {
		return false // something more urgent first
	}
	m.beenOn = here
	return true
}

// tabNext is the session Tab selects: the most urgent tier's that Tab hasn't
// gone past already, the first after the selection in list order, wrapping
// round; failing that, one the search hides (selectSession clears the search
// for it). Pressing Tab on a session goes past it, so one unanswered question
// never keeps the rest out of reach, and a new one is always the very next
// stop. Once it has been past them all it starts again (again). Other open
// PRs are stops only while nothing more urgent is one, past or not. tier is
// the one it came from; ok is false when no tier has any.
//
// It reads every session's PRs, so it runs on the key press only: the header
// says whether there is a stop without looking for it (tabHint).
func (m *model) tabNext() (id string, tier int, again, ok bool) {
	m.startTab()
	here := m.selectedSession()
	if i, found := m.itemAt(here); found {
		c := m.items[i].conv
		if sig := m.stopSig(c); sig != "" && (here == m.beenOn || m.attention(c) >= attentionReady) {
			m.tabPassed = append(slices.DeleteFunc(m.tabPassed, func(s tabPast) bool { return s.id == here }), tabPast{here, sig})
		}
	}
	id, tier, ok = m.stepWaiting(1, m.tabPassed)
	if len(m.tabPassed) > 0 && (!ok || tier == attentionOpenPR) {
		m.tabPassed = nil
		id, tier, ok = m.nextWaiting()
		again = ok && id != here && tier < attentionOpenPR
	}
	return id, tier, again, ok
}

// tabPrev is the session Shift+Tab selects: the one Tab last went past, else
// the most urgent tier's first before the selection, wrapping round.
func (m *model) tabPrev() (id string, tier int, ok bool) {
	m.startTab()
	here := m.selectedSession()
	for n := len(m.tabPassed) - 1; n >= 0; n-- {
		id := m.tabPassed[n].id
		m.tabPassed = m.tabPassed[:n]
		if i, found := m.itemAt(id); found && id != here {
			return id, m.attention(m.items[i].conv), true
		}
	}
	return m.stepWaiting(-1, nil)
}

// nextWaiting is the most urgent stop there is, gone past or not.
func (m model) nextWaiting() (id string, tier int, ok bool) {
	return m.stepWaiting(1, nil)
}

// stepWaiting walks the list from the selection, one way (dir 1) or the
// other (dir -1), for the first session of the most urgent tier that has one
// not in passed.
func (m model) stepWaiting(dir int, passed []tabPast) (id string, tier int, ok bool) {
	tier = attentionTiers + 1
	// note keeps the first session met in the most urgent tier so far, and
	// says when nothing can beat it.
	note := func(c transcript.Conversation) bool {
		if slices.ContainsFunc(passed, func(s tabPast) bool { return s.id == c.SessionID }) {
			return false
		}
		if a := m.attention(c); a != attentionNone && a < tier {
			id, tier = c.SessionID, a
		}
		return tier == attentionWaits
	}
	shown := make(map[string]bool, len(m.filtered))
	if n := len(m.filtered); n > 0 {
		cur := min(m.cursor, n-1)
		for k := 1; k <= n; k++ {
			c := m.filtered[((cur+dir*k)%n+n)%n].conv
			shown[c.SessionID] = true
			if note(c) {
				return id, tier, true
			}
		}
	}
	for _, it := range m.items { // hidden by the search: only a more urgent tier
		if !shown[it.conv.SessionID] && note(it.conv) {
			break
		}
	}
	if id == "" {
		return "", attentionNone, false
	}
	return id, tier, true
}

// tabHint is the header's word for where Tab goes next: "needs you" for
// the first four tiers, "PRs" once only the PR tiers are left, "" for none.
// It is nextWaiting's tier without its walk of every session: which session
// Tab would pick doesn't matter here, only whether any has a tier.
func (m *model) tabHint() string {
	needs, _, _, _ := m.liveNeeds()
	return m.tabHintFor(needs)
}

func (m *model) tabHintFor(needs bool) string {
	switch {
	case needs:
		return "needs you"
	case m.anyOpenPR():
		return "PRs"
	}
	return ""
}

// liveNeeds is whether any listed session is in Tab's first four tiers
// (liveAttention), how many wait on a menu or prompt, and how many asked
// something in their last message, and how many are stuck. Only running
// sessions and those starting in their tab can be either, so it looks at
// those alone, a few dozen at most, never the whole list.
func (m *model) liveNeeds() (needs bool, waiting, asked, stuck int) {
	m.eachRunning(func(c transcript.Conversation) {
		if m.waitSignal(c) == waitPrompt || m.launchStuck(c) {
			waiting++
		}
		a := m.liveAttention(c)
		switch a {
		case attentionAsked:
			asked++
		case attentionStuck:
			stuck++
		}
		needs = needs || a != attentionNone
	})
	return needs, waiting, asked, stuck
}

// openPRCache is what anyOpenPR found last: a session with an open PR, or
// that there was none and what that was worked out from.
type openPRCache struct {
	id   string // a session that had one, looked at again each time
	none bool   // no session had one, while key stands
	key  openPRKey
}

// openPRKey is everything whether a session has an open PR depends on: the
// rows (their own PRs), what github.PRsOf adds to them, and GitHub's answers.
type openPRKey struct {
	items itemsKey
	prs   int    // m.prsGen
	added uint64 // github.PRsGen
}

// anyOpenPR: some listed session is in one of Tab's PR tiers. The one found
// last nearly always still is, and is looked at afresh each time, so a
// merge or a dropped claim is never missed; only when it no longer has an
// open PR are the rest looked through, and finding none stands until a row,
// a claim or an answer changes.
func (m *model) anyOpenPR() bool {
	c := m.openPR
	if c == nil { // a model not built by initialModel
		c = &openPRCache{}
	}
	if c.id != "" {
		if i, ok := m.itemAt(c.id); ok && m.prAttention(m.items[i].conv) != attentionNone {
			return true
		}
	}
	key := openPRKey{m.itemsKey(), m.prsGen, github.PRsGen()}
	if c.none && c.key == key {
		return false
	}
	*c = openPRCache{}
	for i := range m.items {
		if m.prAttention(m.items[i].conv) != attentionNone {
			c.id = m.items[i].conv.SessionID
			return true
		}
	}
	c.none, c.key = true, key
	return false
}

// headerCounts is what the header says about sessions needing you, worked
// out once per Update that can change it (noteHeader) rather than on every
// frame.
type headerCounts struct {
	valid   bool
	hint    string // tabHint
	waiting int    // waitingCount
	asked   int    // sessions whose last message asks something
	stuck   int    // sessions stopped by an error or stuck (stuck.go)
	prs     int    // PRs ^Y lists, worked out only while no session needs you
	login   string // loginNote
}

// noteHeader works out the header's counts for the model as it is now.
func (m *model) noteHeader() {
	needs, waiting, asked, stuck := m.liveNeeds()
	m.hdr = headerCounts{valid: true, hint: m.tabHintFor(needs), waiting: waiting, asked: asked, stuck: stuck, login: m.loginNote()}
	if waiting+asked+stuck == 0 {
		m.hdr.prs = m.needsPRs()
	}
}

// needsPRs is how many PRs need you, as ^Y lists them.
func (m model) needsPRs() int {
	n, repeats := 0, m.boardRepeats()
	for i, pr := range m.board {
		if _, ok := mcp.NeedPR(pr, m.prs[pr.PR], m.sessionRuns); ok && !repeats[i] {
			n++
		}
	}
	return n
}

// headerPRs is needsPRs as of the last Update, or now before any.
func (m model) headerPRs() int {
	if m.hdr.valid {
		return m.hdr.prs
	}
	return m.needsPRs()
}

// headerHint is tabHint as of the last Update, or now before any.
func (m model) headerHint() string {
	if m.hdr.valid {
		return m.hdr.hint
	}
	return m.tabHint()
}

// headerWaiting is waitingCount as of the last Update, or now before any.
func (m model) headerWaiting() int {
	if m.hdr.valid {
		return m.hdr.waiting
	}
	return m.waitingCount()
}

// headerAsked is how many sessions asked something, as of the last Update, or
// now before any.
func (m model) headerAsked() int {
	if m.hdr.valid {
		return m.hdr.asked
	}
	_, _, n, _ := m.liveNeeds()
	return n
}

// headerStuck is how many sessions are stuck, as of the last Update, or now
// before any.
func (m model) headerStuck() int {
	if m.hdr.valid {
		return m.hdr.stuck
	}
	_, _, _, n := m.liveNeeds()
	return n
}

// anyWaiting: something needs the user (the first four tiers, not the PR
// ones), as the header's "needs you" says.
func (m model) anyWaiting() bool {
	_, tier, ok := m.nextWaiting()
	return ok && tier < attentionReady
}

// waitingCount is how many live sessions wait on a menu or prompt, for the
// header (a dim ? guess isn't counted).
func (m *model) waitingCount() int {
	_, n, _, _ := m.liveNeeds()
	return n
}

// giveBack returns a refused send to its own session. Never join it to
// later typing: that can silently truncate the text or change a command.
func (m *model) giveBack(id, text string) string {
	m.syncChatDraft()
	occupied := m.chatDrafts[id] != ""
	if m.chatFor == id {
		occupied = m.chatInput.Value() != ""
	}
	if occupied {
		if m.returnedDrafts == nil {
			m.returnedDrafts = make(map[string][]string)
		}
		m.returnedDrafts[id] = append(m.returnedDrafts[id], text)
		return "unsent text kept separately"
	}
	if m.chatFor == id {
		m.webBoxReturn++
		m.chatInput.SetValue(text)
		m.chatInput.CursorEnd()
		return "unsent text put back in the box"
	}
	if m.chatDrafts == nil {
		m.chatDrafts = make(map[string]string)
	}
	m.chatDrafts[id] = text
	return "unsent text kept in its message box: select it to see it"
}

// recoverReturned only runs when leaving an empty box. Never insert
// text while the user is typing or when the next key could submit it.
func (m *model) recoverReturned() {
	id := m.chatFor
	q := m.returnedDrafts[id]
	if len(q) == 0 || m.chatInput.Value() != "" || m.selectedSession() != id || m.questionWaiting() {
		return
	}
	m.chatInput.SetValue(q[0])
	m.chatInput.CursorEnd()
	m.webBoxReturn++
	if len(q) == 1 {
		delete(m.returnedDrafts, id)
	} else {
		q[0] = ""
		m.returnedDrafts[id] = q[1:]
	}
}

// Keep a newer message separate from any refused sends through a gap in registration.
func (m model) keepOfflineDraft(id string) bool {
	_, restarting := m.restartDraftPID[id]
	return restarting || len(m.returnedDrafts[id]) > 0
}

// Report ordinary drafts discarded on exit.
func (m *model) dropDrafts() {
	// A restart can span several scans without a registered process.
	for id, old := range m.restartDraftPID {
		if pid := m.livePIDs[id]; m.live[id] && pid != 0 && pid != old {
			delete(m.restartDraftPID, id)
		}
	}
	for id, d := range m.chatDrafts {
		if m.live[id] || m.keepOfflineDraft(id) {
			continue
		}
		delete(m.chatDrafts, id)
		if strings.TrimSpace(d) != "" {
			name := id
			for _, item := range m.items {
				if item.conv.SessionID == id {
					name = m.sessionName(item.conv)
				}
			}
			m.errorMsg = "Unsent text to " + name + " discarded: it has exited"
		}
	}
}

func joinDraft(draft, text string) string {
	if draft == "" {
		return text
	}
	return draft + " " + text
}

// askLines is a waiting session's question ccs doesn't hold, inside the
// held menu's box (chatAsk adds the frame): the same header, numbered
// options and dim descriptions, read-only, since only its tab can answer
// it. Every question shows at once, descriptions in full (there's no
// stepping through them here); a permission prompt shows the tool call it
// is about. The footer says where to answer it and why ccs can't (why,
// notHeldWhy). Neither is in the transcript as text until answered.
func askLines(conv transcript.Conversation, width int, why string) []string {
	width = max(width, 20)
	prose := min(width, proseWidth)
	header := func(left string) string {
		right := "\033[90monly in its tab\033[0m"
		if gap := width - ansi.StringWidth(left) - ansi.StringWidth(right); gap >= 2 {
			return left + strings.Repeat(" ", gap) + right
		}
		return ansi.Truncate(left, width, "…") + "\033[0m"
	}
	var out []string
	qs := conv.Questions()
	for i, q := range qs {
		if i > 0 {
			out = append(out, "")
		}
		head := fmt.Sprintf("%d of %d", i+1, len(qs))
		if h := transcript.CleanText(q.Header); h != "" {
			head = h + " · " + head
		}
		out = append(out, header("\033[1;"+amber+"m"+head+"\033[0m"))
		question := transcript.CleanText(q.Question)
		if q.MultiSelect {
			question += "  (pick any)"
		}
		out = append(append(out, wrapIndent("", "\033[1m", question, prose)...), "")
		for j, o := range q.Options {
			out = append(out, wrapIndent(fmt.Sprintf("  %d. ", j+1), "", transcript.CleanText(o.Label), prose)...)
			if o.Description != "" {
				out = append(out, wrapIndent("     ", "\033[90m", transcript.CleanText(o.Description), prose)...)
			}
		}
	}
	if len(qs) == 0 {
		if conv.Pending == nil {
			return nil
		}
		out = append(out, header("\033[1;"+amber+"mPermission\033[0m"))
		out = append(out, wrapIndent("", "", "wants to use \033[1m"+conv.Pending.Name+"\033[0m "+toolSummary(conv.Pending.Input), width)...)
	}
	return append(append(out, paneRule(width)), wrapIndent("", "\033[90m", waitingLine(conv, why), prose)...)
}

// toolSummary is the part of a tool call's input a person would check first.
func toolSummary(input json.RawMessage) string { return transcript.ToolSummary(input) }

// autoFocusIdle is how long since the last key press before auto-focus
// switches tabs, so keystrokes meant for another window never land in a
// waiting session's menu, where a digit or Enter would answer it. The mouse
// doesn't count: moving it can't answer anything, and it's rarely still.
const autoFocusIdle = 2 * time.Second

// userIdle is how long since the last key press (macOS, through CoreGraphics:
// kCGEventSourceStateHIDSystemState, kCGEventKeyDown); not ok when unknown,
// and then auto-focus never switches.
var userIdle = sessions.KeyIdle

// autoFocusTab selects a session's tab or pane without bringing iTerm in front.
var autoFocusTab = func(pid int) bool { return sessions.FocusSession(pid, false) }

type autoFocusMsg struct {
	id      string
	since   time.Time
	idle    time.Duration
	idleOK  bool // the idle time could be read
	tried   bool // false: the user was busy, so try again on a later tick
	focused bool
}

// Auto-focus targets (^T A): where a session that starts waiting on you is
// brought up. Off, nothing selects or switches to one.
const (
	focusCCS  = "ccs"  // select it in ccs's list (autoSelect), a held question's menu focused
	focusTab  = "tab"  // switch to its iTerm tab or tmux pane (autoFocusCmd)
	focusBoth = "both" // both: a held question is selected in ccs only, since its menu is answered there
)

// focusTargets are the picker's rows that turn auto-focus on, in order.
var focusTargets = []string{focusCCS, focusTab, focusBoth}

// focusOff is the picker's last row, after focusTargets: auto-focus off.
const focusOff = "off"

// focusRows are every row of the picker: the targets, then off.
var focusRows = append(slices.Clone(focusTargets), focusOff)

// focusFeatures count each focusTargets entry, in its order.
var focusFeatures = []stats.Feature{"tui.auto_focus_ccs", "tui.auto_focus_tab", "tui.auto_focus_both"}

// focusTargetText says what each target does, for the picker.
var focusTargetText = map[string]string{
	focusCCS:  "select it in ccs's list",
	focusTab:  "switch to its tab or pane",
	focusBoth: "select it in ccs and switch to its tab",
	focusOff:  "nothing selects or switches to a session for you",
}

// focusTarget is the chosen target; "" (saved before there was a choice,
// when auto-focus did both) is focusBoth.
func (m model) focusTarget() string {
	if slices.Contains(focusTargets, m.autoFocusTarget) {
		return m.autoFocusTarget
	}
	return focusBoth
}

// focusInCCS: auto-focus is on and selects sessions in ccs's list.
func (m model) focusInCCS() bool {
	return m.autoFocus && m.focusTarget() != focusTab
}

// focusTabs: auto-focus is on and switches terminal tabs.
func (m model) focusTabs() bool {
	return m.autoFocus && m.focusTarget() != focusCCS
}

// focusToggle is the header's word on auto-focus while it's on: its target.
func (m model) focusToggle() string {
	return "\033[1m^T A\033[22m auto-focus: \033[32m" + m.focusTarget() + "\033[90m"
}

// focusNow is the picker's row for the setting as it is.
func (m model) focusNow() string {
	if !m.autoFocus {
		return focusOff
	}
	return m.focusTarget()
}

// focusPopup is ^T A's picker, every time ^T A is pressed, on or off: the
// targets, then off. The current setting is marked "(now)".
func (m model) focusPopup() string {
	now := m.focusNow()
	var b strings.Builder
	b.WriteString("\033[1mAuto-focus a session that waits on you\033[0m\n\n")
	var rows []string
	for i, t := range focusRows {
		row := fmt.Sprintf("%d %-4s  %s", i+1, t, focusTargetText[t])
		if t == now {
			row += " (now)"
		}
		rows = append(rows, row)
	}
	b.WriteString(pickRows(rows, m.autoFocusCursor))
	b.WriteString("\n\033[90monce you've stopped typing for 2s\033[0m\n")
	b.WriteString("\n\033[90m" + hints("↑↓", "move", keyEnter, "choose", fmt.Sprintf("1-%d", len(focusRows)), "pick", keyEsc, "leave it as it is") + "\033[0m")
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(palAccent).
		Padding(1, 3).
		Render(b.String())
}

// focusPickKey handles a key while ^T A's picker is open.
func (m model) focusPickKey(k string) (tea.Model, tea.Cmd) {
	pick := -1
	switch k {
	case "esc", "^t a":
		m.autoFocusOpen = false
	case "ctrl+c":
		m.quitting = true
		return m, tea.Quit
	case "up", "ctrl+p", "k":
		m.autoFocusCursor = max(m.autoFocusCursor-1, 0)
	case "down", "ctrl+n", "j":
		m.autoFocusCursor = min(m.autoFocusCursor+1, len(focusRows)-1)
	case "enter":
		pick = m.autoFocusCursor
	default:
		if len(k) == 1 && k[0] >= '1' && int(k[0]-'1') < len(focusRows) {
			pick = int(k[0] - '1')
		}
	}
	if pick == len(focusTargets) { // off, keeping the target for next time
		m.autoFocusOpen = false
		m.autoFocus, m.focusHeld = false, ""
		stats.Record("tui.auto_focus_off", stats.Key)
		state.LogActivity("auto-focus: off")
		m.note("Auto-focus off")
		saveSettings(m.settings())
	} else if pick >= 0 {
		m.autoFocusOpen = false
		m.autoFocus, m.autoFocusTarget, m.focusHeld = true, focusTargets[pick], ""
		stats.Record(focusFeatures[pick], stats.Key)
		state.LogActivity("auto-focus: on, target %s", focusTargets[pick])
		m.note("Auto-focus on: " + focusTargets[pick])
		saveSettings(m.settings())
	}
	return m, nil
}

// autoFocusCmd (^T A) switches to a session that starts waiting on a menu or
// prompt: once per wait, after autoFocusIdle without input, and not again
// until the question it switched to is answered (focusHeld). That includes
// waits already there when it starts; the waits it has dealt with are kept
// across restarts (focusRecordPath), so a restart doesn't switch to them
// again. Each step goes to the activity log once per wait (focusNoted).
func (m *model) autoFocusCmd() tea.Cmd {
	if !m.focusTabs() || m.focusBusy {
		return nil
	}
	if m.focusHandled == nil {
		m.focusHandled, m.focusNoted = map[string]time.Time{}, map[string]bool{}
	}
	if held := m.focusHeld; held != "" {
		if m.chatStatus[held].Status == "waiting" {
			for sid, st := range m.chatStatus {
				if h, ok := m.focusHandled[sid]; sid != held && st.Status == "waiting" && !(ok && h.Equal(st.Since)) {
					m.noteFocus(sid, "held", "auto-focus: %s is waiting too; holding on %s until it's answered", m.focusName(sid), m.focusName(held))
				}
			}
			return nil
		}
		state.LogActivity("auto-focus: %s answered, free to switch again", m.focusName(held))
		m.focusHeld = ""
	}
	id := ""
	for sid, st := range m.chatStatus {
		if h, ok := m.focusHandled[sid]; st.Status != "waiting" || ok && h.Equal(st.Since) {
			continue
		}
		if _, held := m.heldPrompt[sid]; held && m.focusInCCS() { // ccs selects it instead (autoSelect), its menu answered here
			continue
		}
		id = sid // ponytail: any one of several waits; the rest follow once it's answered
	}
	pid, ok := m.livePIDs[id]
	if id == "" || !ok {
		return nil
	}
	if !m.blurred && m.selectionNeedsYou() { // you're in ccs, maybe reading its question: no switching away
		m.noteFocus(id, "reading", "auto-focus: %s is waiting; not switching while ccs is on a session waiting on you", m.focusName(id))
		return nil
	}
	if ago, held := m.pickHeld(); !m.blurred && held && m.userPick != id { // you're in ccs on a session you just picked
		m.noteFocus(id, "picked", "auto-focus held: you picked %s %ds ago; switching to %s once %v has passed", m.focusName(m.userPick), int(ago.Seconds()), m.focusName(id), userSelectHold)
		return nil
	}
	if h := m.hosts[id]; h != "" { // no terminal to switch to (a background one too: attach is your call)
		m.focusHandled[id] = m.chatStatus[id].Since
		m.noteFocus(id, "hosted", "auto-focus: %s is waiting in %s, which ccs can't switch to", m.focusName(id), h)
		return nil
	}
	why := ""
	if w := m.chatStatus[id].WaitingFor; w != "" {
		why = " (" + w + ")"
	}
	m.noteFocus(id, "waiting", "auto-focus: %s is waiting%s", m.focusName(id), why)
	m.focusBusy = true
	since := m.chatStatus[id].Since
	return func() tea.Msg {
		idle, ok := userIdle()
		if !ok || idle < autoFocusIdle {
			return autoFocusMsg{id: id, since: since, idle: idle, idleOK: ok}
		}
		return autoFocusMsg{id: id, since: since, idle: idle, idleOK: true, tried: true, focused: autoFocusTab(pid)}
	}
}

// applyAutoFocus records an attempt: a tried wait isn't tried again, and one
// it switched to holds auto-focus until it's answered.
func (m *model) applyAutoFocus(msg autoFocusMsg) {
	m.focusBusy = false
	name := m.focusName(msg.id)
	switch {
	case !msg.idleOK:
		m.noteFocus(msg.id, "noidle", "auto-focus: can't read when a key was last pressed, so not switching to %s", name)
	case !msg.tried:
		m.noteFocus(msg.id, "busy", "auto-focus: you're typing (last key %.1fs ago); switching to %s once you've stopped for %v", msg.idle.Seconds(), name, autoFocusIdle)
	case msg.focused:
		stats.Record("tui.auto_focus_switch", stats.Auto)
		state.LogActivity("auto-focus: switched to %s", name)
	default:
		state.LogActivity("auto-focus: couldn't find %s's tab or pane", name)
	}
	if msg.tried {
		m.focusHandled[msg.id] = msg.since
		m.saveFocusRecord()
	}
	if msg.focused {
		m.focusHeld = msg.id
	}
}

// noteFocus logs a step of a wait once (by kind), not on every tick it lasts.
func (m *model) noteFocus(id, kind, format string, args ...any) {
	key := id + " " + kind + " " + m.chatStatus[id].Since.String()
	if m.focusNoted[key] {
		return
	}
	m.focusNoted[key] = true
	state.LogActivity(format, args...)
}

// focusName names a session for the log.
func (m model) focusName(id string) string {
	if n := m.chatStatus[id].Name; n != "" {
		return n
	}
	return id[:min(8, len(id))]
}

// focusRecordPath keeps the waits auto-focus has dealt with, so after a
// restart (an update, a crash) a question that came up meanwhile is still
// news and one already dealt with isn't.
var focusRecordPath = func() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "ccs", "auto-focus.json")
}()

// loadFocusRecord reads it; ok is false when there's none yet.
func loadFocusRecord() (handled map[string]time.Time, ok bool) {
	data, err := os.ReadFile(focusRecordPath)
	if err != nil || json.Unmarshal(data, &handled) != nil {
		return nil, false
	}
	return handled, true
}

// saveFocusRecord writes the waits still open that auto-focus has dealt
// with (the rest can't come back: a new wait has a new statusUpdatedAt).
func (m *model) saveFocusRecord() {
	open := map[string]time.Time{}
	for id, since := range m.focusHandled {
		if m.chatStatus[id].Status == "waiting" {
			open[id] = since
		}
	}
	data, _ := json.Marshal(open)
	if os.MkdirAll(filepath.Dir(focusRecordPath), 0o700) != nil {
		return
	}
	tmp := focusRecordPath + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		os.Rename(tmp, focusRecordPath)
	}
}

// lastSaid is the index of the last message said in the session itself, past
// any it sent to other sessions and any channel events; -1 if none.
func lastSaid(msgs []transcript.Message) int { return transcript.LastSaid(msgs) }
