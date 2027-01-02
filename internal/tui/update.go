package tui

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/selfupdate"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// How often ccs asks GitHub for a newer release (one ~5KB HEAD request to the
// releases/latest redirect), and how long it waits after a failed check, so
// a throttled or offline check doesn't retry every interval from a shared IP.
const (
	updateCheckInterval = 2 * time.Minute
	updateCheckBackoff  = 10 * time.Minute
)

func updatingTick() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return updatingTickMsg{} })
}

// updateKeyGrace is how long a freshly opened update popup ignores keys.
const updateKeyGrace = time.Second

type updateCheckTickMsg struct{}

type updatingTickMsg struct{}

// updateProgress is what the header shows while an upgrade runs. The upgrade
// runs off the UI goroutine, hence the lock.
type updateProgress struct {
	mu      sync.Mutex
	step    string
	started time.Time
}

func (p *updateProgress) set(step string) {
	p.mu.Lock()
	p.step = step
	p.mu.Unlock()
}

func (p *updateProgress) String() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return fmt.Sprintf("%s (%ds)", p.step, int(time.Since(p.started).Seconds()))
}

type latestMsg struct {
	tag string
	err error
	// installed is the version installed for this ccs (brew may have
	// upgraded it already, by hand or from another ccs) and path its binary.
	installed, path string
	kind            checkKind
}

// checkKind says who asked for an update check: the one chain that runs
// every updateCheckInterval (and alone schedules the next), ^R's extra look,
// or ^T N, which installs what it finds at once.
type checkKind int

const (
	checkChain checkKind = iota
	checkOnce
	checkNow
)

type notesMsg struct {
	lines []string
	err   error
}

type changelogMsg struct {
	tag   string
	lines []string
}

type upgradeDoneMsg struct {
	path string
	err  error
}

// localAddr is this end of a connection in a network error ("read tcp
// 10.0.0.2:53211->20.6.7.17:443: ..."), whose port differs every time.
var localAddr = regexp.MustCompile(`\S+->`)

// noteUpdateCheck keeps whether the last release check failed, for the
// header, and writes why to the update log: once for each error, not at
// every retry, and once more when a check works again.
func (m *model) noteUpdateCheck(err error) {
	m.updateCheckFailed = err != nil
	why := ""
	if err != nil {
		why = localAddr.ReplaceAllString(err.Error(), "")
	}
	if why == m.updateCheckLogged {
		return
	}
	m.updateCheckLogged = why
	if err != nil {
		state.LogUpdate("update check failed: %v", err)
	} else {
		state.LogUpdate("update check works again")
	}
}

func (m model) checkUpdateCmd(kind checkKind) tea.Cmd {
	check, upgrade := m.checkLatest, m.upgrade
	return func() tea.Msg {
		tag, err := check()
		v, path := upgrade.Installed()
		return latestMsg{tag: tag, err: err, installed: v, path: path, kind: kind}
	}
}

// autoRetryDelay is how long ccs waits before trying a failed automatic
// install of the same version again: 10m, 30m, then hourly. A newer release
// is tried at once.
func autoRetryDelay(fails int) time.Duration {
	switch {
	case fails <= 1:
		return 10 * time.Minute
	case fails == 2:
		return 30 * time.Minute
	}
	return time.Hour
}

// readyNow: an installed ccs newer than this one is waiting for a restart,
// and no newer release is known, so restarting into it is the update.
func (m model) readyNow() bool {
	return m.restartReady != "" && !selfupdate.NewerVersion(m.updateTo, m.readyTag)
}

// restartIntoReady quits so cli.go execs the installed ccs.
func (m model) restartIntoReady() (model, tea.Cmd) {
	// A manual check or a previously shown offer may finish after a
	// review starts. Keep the installed binary ready for the next try.
	if why := m.updateBlocker(); why != "" {
		m.note("Update ready · " + why + " · ^T N when finished")
		return m, nil
	}
	m.restart, m.quitting = m.restartReady, true
	logHandBack()
	return m, tea.Quit
}

// armAutoTick starts autoUpdateTick unless one is already on its way, so
// there's only ever one.
func (m *model) armAutoTick() tea.Cmd {
	if m.autoTickArmed {
		return nil
	}
	m.autoTickArmed = true
	return autoUpdateTick()
}

// noteInstalled takes in a ccs newer than this one that's installed
// already: brew upgraded by hand, or by another ccs. Restarting into it is
// all the update needs.
func (m *model) noteInstalled(msg latestMsg) {
	if msg.path == "" || !selfupdate.NewerVersion("v"+msg.installed, state.Version) {
		return
	}
	tag := "v" + msg.installed
	if m.restartReady != "" && !selfupdate.NewerVersion(tag, m.readyTag) {
		return // known already
	}
	m.restartReady, m.readyTag = msg.path, tag
	if !selfupdate.NewerVersion(m.updateTo, tag) {
		m.updateTo = tag
	}
	state.LogUpdate("%s is installed already (this is v%s): restarting into it", tag, state.Version)
}

// reasonActive is waitReason's answer while you're using ccs: an update
// waits for it without saying so in the header.
const reasonActive = "you're using ccs"

// draftCarryMax caps the unsent text a restart carries to the new ccs (in
// an environment variable); more than that holds the update instead.
const draftCarryMax = 32 << 10

// draftsText is all unsent message-box text, the open box's included.
func (m model) draftsText() map[string]string {
	out := make(map[string]string, len(m.chatDrafts)+1)
	for id, d := range m.chatDrafts {
		if strings.TrimSpace(d) != "" {
			out[id] = d
		}
	}
	if v := m.chatInput.Value(); strings.TrimSpace(v) != "" && m.chatFor != "" {
		out[m.chatFor] = joinDraft(out[m.chatFor], v)
	}
	return out
}

// restoreEnv carries uiState across the restart after a self-update.
const restoreEnv = "CCS_RESTORE_STATE"

// uiState is where the user was: which screen, the search text and cursor
// position within it, the selected conversation and the preview scroll.
// Screen is a name, so a screen added later only needs a case in
// screenName and restore.
// reportPopups is how many of overPopups' first don't hold up an automatic
// update: the offer, the updated note and the while-you-were-away summary,
// which the restart carries over.
const reportPopups = 3

type uiState struct {
	Screen        string `json:"screen"`
	Query         string `json:"query"`
	QueryCursor   int    `json:"query_cursor"`
	Selected      string `json:"selected"` // SessionID, so it survives a reordered list
	PreviewScroll int    `json:"preview_scroll"`
	// table, grouped and headless, from a ccs with ^T T, ^T G and ^T H, aren't
	// fields: an older ccs's restore state loads with them ignored.
	// Drafts is unsent text in message boxes by session, so an update never
	// waits on a forgotten draft (draftCarryMax caps it).
	Drafts        map[string]string      `json:"drafts,omitempty"`
	ReturnedInBox map[string]bool        `json:"returned_in_box,omitempty"`
	Returned      map[string][]string    `json:"returned,omitempty"`
	Images        map[string]savedImages `json:"images,omitempty"`
	// A session restart can finish before the new process registers.
	Restarting map[string]int `json:"restarting,omitempty"`
	// Carry saved text and commit only. Never restore a confirmation or submission.
	Reviews map[string][]reviewDraft `json:"reviews,omitempty"`
	// WebAddr and WebToken are the web UI's address and secret, so an open
	// page reconnects to the new ccs (^T B).
	WebAddr       string `json:"web_addr,omitempty"`
	WebToken      string `json:"web_token,omitempty"`
	DocumentAddr  string `json:"document_addr,omitempty"`
	DocumentToken string `json:"document_token,omitempty"`
	// Away: a while-you-were-away summary still unread (awayUnread).
	Away string `json:"away,omitempty"`
}

// screenName is the screen to restore after an update. The list is the only
// one now: an older ccs's "usage" restores onto the list.
func (m model) screenName() string { return "list" }

func (m model) uiState() uiState {
	s := uiState{
		Screen:        m.screenName(),
		Query:         m.textInput.Value(),
		QueryCursor:   m.textInput.Position(),
		PreviewScroll: m.previewScroll,
		Away:          m.awayUnread(),
	}
	if d := m.draftsText(); len(d) > 0 {
		s.Drafts = d
		for id, pid := range m.restartDraftPID {
			if d[id] != "" {
				if s.Restarting == nil {
					s.Restarting = make(map[string]int)
				}
				s.Restarting[id] = pid
			}
		}
	}
	s.Reviews = m.prUnsent
	s.ReturnedInBox = m.returnedInBox
	s.Returned = m.returnedDrafts
	s.Images = m.draftImages(s.Drafts)
	if len(m.filtered) > 0 {
		s.Selected = m.filtered[m.cursor].conv.SessionID
	}
	return s
}

// restore puts the user back where uiState says; anything that no longer
// applies (a conversation that's gone) is skipped.
func (m *model) restore(s uiState) {
	webResume.addr, webResume.token = s.WebAddr, s.WebToken
	m.restoreAway(s.Away)
	m.textInput.SetValue(s.Query)
	m.textInput.SetCursor(s.QueryCursor)
	m.updateFilter()
	found := false
	for i, item := range m.filtered {
		if item.conv.SessionID == s.Selected {
			m.cursor, found = i, true
			break
		}
	}
	if !found && s.Selected != "" && m.restPending > 0 { // perhaps among those the first load left
		m.restoreSel = s.Selected
		if len(m.filtered) > 0 {
			m.restoreFrom = m.filtered[m.cursor].conv.SessionID
		}
	}
	// Not clamped here: the window size isn't known yet at startup; the
	// preview clamps it when drawing.
	m.previewScroll = max(0, s.PreviewScroll)
	m.restartDraftPID = s.Restarting
	m.prUnsent = s.Reviews
	m.returnedInBox = s.ReturnedInBox
	m.returnedDrafts = s.Returned
	m.restoreImages(s.Images)
	for id, d := range s.Drafts { // the selected one's goes into the box at the next syncChatDraft
		if m.chatDrafts == nil {
			m.chatDrafts = make(map[string]string)
		}
		m.chatDrafts[id] = joinDraft(m.chatDrafts[id], d)
		// A missing history folder can outlast live registration checks.
		// Keep each restored draft with its own ID until it registers.
		if m.partial != nil {
			if m.restartDraftPID == nil {
				m.restartDraftPID = make(map[string]int)
			}
			if _, exists := m.restartDraftPID[id]; !exists {
				m.restartDraftPID[id] = 0
			}
		}
	}
}

// notesCmd fetches the changelog off the UI goroutine.
func (m *model) notesCmd() tea.Cmd {
	m.notesFetching = true
	f := m.fetchNotes
	return func() tea.Msg { lines, err := f(); return notesMsg{lines, err} }
}

// notesRows is how many changelog lines the popup shows at once.
func (m model) notesRows() int { return max(m.height-10, 3) }

func (m *model) scrollNotes(by int) {
	m.notesScroll = min(max(m.notesScroll+by, 0), max(len(m.notes)-m.notesRows(), 0))
}

// notesPopup is the Ctrl+L changelog: every release in the feed, newest first,
// the installed one and any newer marked, scrolled by notesScroll.
func (m model) notesPopup() string {
	width := min(max(m.width-12, 30), 90)
	var body []string
	switch {
	case m.notesErr != "":
		body = []string{"couldn't fetch the changelog: " + transcript.Truncate(m.notesErr, width-30), "", "\033[90m" + hints(keyEnter, "retry") + "\033[0m"}
	case m.notes == nil:
		body = []string{"fetching…"}
	default:
		end := min(m.notesScroll+m.notesRows(), len(m.notes))
		for _, l := range m.notes[m.notesScroll:end] {
			if strings.HasPrefix(l, " ") {
				body = append(body, ansi.Truncate(l, width, "…"))
				continue
			}
			mark := ""
			if selfupdate.NewerVersion(l, state.Version) {
				mark = " \033[32m(new)\033[0m"
			} else if strings.TrimPrefix(l, "v") == state.Version {
				mark = " \033[90m(installed)\033[0m"
			}
			body = append(body, ansi.Truncate("\033[1m"+l+"\033[22m"+mark, width, "…"))
		}
	}
	for len(body) < min(m.notesRows(), max(len(m.notes), 1)) {
		body = append(body, "") // a steady height while scrolling
	}
	pos, keys := "", hints("^L/"+keyEsc, "close")
	if len(m.notes) > m.notesRows() {
		keys = hints("↑↓", "scroll", "^L/"+keyEsc, "close")
		pos = fmt.Sprintf("  %d–%d of %d", m.notesScroll+1, min(m.notesScroll+m.notesRows(), len(m.notes)), len(m.notes))
	}
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(palAccent).
		Padding(1, 3).
		Width(width + 6). // fixed, so scrolling past longer or shorter lines doesn't resize it
		Render("\033[1mchangelog\033[0m\n\n" + strings.Join(body, "\n") +
			"\n\n\033[90m" + keys + pos + "\033[0m")
}

// updatePopup renders the update offer; View overlays it on any screen.
func (m model) updatePopup() string {
	body := fmt.Sprintf("ccs %s is available (you have v%s).\n\n", m.updateTo, state.Version)
	if m.readyNow() && m.updateErr == "" {
		body = fmt.Sprintf("ccs %s is installed (this one is v%s).\n\n", m.readyTag, state.Version) +
			m.heldUpdateNote() + hints(keyEnter, "restart into it", keyEsc, "later")
		return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(palAmber).Padding(1, 3).Render(body)
	}
	if len(m.changelog) > 0 {
		body += m.changelogBlock() + "\n\n"
	}
	if m.updateErr != "" {
		body = fmt.Sprintf("Updating to %s failed:\n%s\nDetails: %s\n\n", m.updateTo, transcript.Truncate(m.updateErr, 60), state.UpdateLogPath)
	}
	if m.upgrade != nil && m.updateErr != "" {
		body += m.heldUpdateNote()
		body += hints(keyEnter, "retry", keyEsc, "later")
	} else if m.upgrade != nil {
		body += m.heldUpdateNote()
		body += hints(keyEnter, "update and restart", keyEsc, "later", "^L", "changelog")
	} else {
		body += "Update with your package manager.    " + hints(keyEsc, "close")
	}
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(palAmber).
		Padding(1, 3).
		Render(body)
	return box
}

// sessionCmd reserves a place before the command can run. A launch,
// switch or close can overlap another, and the result may restore a
// draft or start an undo. Nothing is left running after its result.
func (m *model) sessionCmd(cmd tea.Cmd) tea.Cmd {
	if cmd != nil {
		m.sessionJobs++
	}
	return cmd
}

// updateBlocker is why an automatic update can't restart ccs now, "" when
// nothing stops it: a ! command running (bounded by its deadline), or a
// held question half answered, whose progress the restart would lose (the
// question itself comes back; what was picked or typed doesn't), or a PR
// action GitHub hasn't answered (prActionBlocker).
func (m model) updateBlocker() string {
	// A socket may never acknowledge a successful send. Wait only for
	// the dispatch result, not the delivery history or a future receipt.
	if m.sending {
		return "a message being sent"
	}
	if m.sessionJobs > 0 {
		return "a session command running"
	}
	for _, q := range m.bangQueue {
		if len(q) != 0 {
			return "a ! command waiting to be typed"
		}
	}
	for _, c := range m.backWaiting {
		if c.saving {
			return "a decision correction being saved"
		}
	}
	if len(m.restoring) > 0 {
		return "a conversation being restored"
	}
	if len(m.shrinking) > 0 {
		return "a conversation being shrunk"
	}
	if runActive() {
		return "a ! command running"
	}
	if m.menuInProgress() {
		return "a question half answered"
	}
	if m.outGuard != nil && m.outGuard.Busy() != "" {
		return "a session is being restarted"
	}
	if m.reorgBusy != "" { // planning's claude -p dies with ccs, and applying stops half done
		return "a reorg is running"
	}
	if why := m.prActionBlocker(); why != "" {
		return why
	}
	return m.batchBlocker()
}

// menuInProgress: a menu of a question still held has work the restart
// would lose: an answer picked, your own text or a note, a box open, or
// past its first question. The highlighted option alone doesn't count.
func (m model) menuInProgress() bool {
	for id, mn := range m.menus {
		if _, held := m.heldByID(id); held && mn.inProgress() {
			return true
		}
	}
	return false
}

func (mn *heldMenu) inProgress() bool {
	if mn.step > 0 || mn.editing == boxNote { // the Other… field counts by its text, below
		return true
	}
	for _, p := range mn.picks {
		if len(p) > 0 {
			return true
		}
	}
	for _, texts := range []map[int]string{mn.other, mn.drafts, mn.notes} {
		for _, s := range texts {
			if strings.TrimSpace(s) != "" {
				return true
			}
		}
	}
	return false
}

// logHandBack notes, once per restart into an update, the held questions
// it hands back to their hooks.
func logHandBack() {
	if n := heldCount(); n > 0 {
		state.LogActivity("update: restarting with %d held question(s) handed back; they come back after the restart", n)
	}
}

// heldUpdateNote tells the offer's reader that questions held now survive the
// restart: each hook dials the new ccs, which holds it again.
// It also warns that a reorg running now is cut off by the restart: an
// automatic update waits for it, Enter on the offer doesn't.
func (m model) heldUpdateNote() string {
	var s string
	switch m.reorgBusy {
	case "planning":
		s = "A reorg is planning: restarting now cuts it off, and nothing moves (run ^T M again after).\n\n"
	case "":
	default:
		s = "A reorg is " + m.reorgBusy + ": restarting now stops it part way (ccs reorg --undo puts the old parents back).\n\n"
	}
	if n := heldCount(); n > 0 {
		s += fmt.Sprintf("%d held question(s) come back once ccs restarts.\n\n", n)
	}
	return s
}

// changelogBlock fits the changelog into the popup: lines cut to the popup's
// width, and at most maxChangelogLines of them, then how many more.
func (m model) changelogBlock() string {
	width := min(max(m.width-12, 30), 80)
	lines := m.changelog
	var more string
	if len(lines) > selfupdate.MaxChangelogLines {
		more = fmt.Sprintf("\n  … and %d more", len(lines)-selfupdate.MaxChangelogLines+1)
		lines = lines[:selfupdate.MaxChangelogLines-1]
	}
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = ansi.Truncate(l, width, "…")
		if !strings.HasPrefix(l, " ") {
			out[i] = "\033[1m" + out[i] + "\033[22m"
		}
	}
	return strings.Join(out, "\n") + more
}

// A window can withdraw its own permission on any automatic step.
// Only an explicit local choice turns automatic updates on here.
func (m *model) automaticUpdates() bool {
	if m.autoUpdate && !loadSettings().autoUpdateOn() {
		m.autoUpdate = false
		m.updateWaitWhy, m.autoFailTag, m.autoFailErr = "", "", ""
		m.autoFails, m.autoRetryAt = 0, time.Time{}
	}
	return m.autoUpdate
}

// autoUpdateTickMsg checks whether you're away, so a prepared update can
// install without interrupting you.
type autoUpdateTickMsg struct{}

type updatedChangelogMsg struct{ lines []string }

func autoUpdateTick() tea.Cmd {
	return tea.Tick(30*time.Second, func(time.Time) tea.Msg { return autoUpdateTickMsg{} })
}

// autoUpdateIdle is how long without a key press counts as away, when the
// terminal doesn't say ccs lost focus.
const autoUpdateIdle = 3 * time.Minute

// updatedEnv tells the ccs started after an automatic update which version
// it updated from, so it can say so.
const updatedEnv = "CCS_UPDATED_FROM"

// awayForUpdate: an automatic update may restart ccs now (waitReason is "").
func (m model) awayForUpdate() bool { return m.waitReason() == "" }

// waitReason is why an automatic update can't restart ccs now, "" when it
// can: you're away (ccs isn't focused, or no key for autoUpdateIdle) and
// nothing would be lost or cut short: no prompt or popup open, no session or
// orchestrator opening, and nothing updateBlocker names. The update offer
// and the "ccs updated itself" note don't count: neither loses anything,
// and the second waited for a key after every update, so the next release
// never installed while you were away. Unsent text in message boxes goes
// across the restart (uiState.Drafts) up to draftCarryMax. Held questions
// don't stop it: the restart hands each back to its hook (releaseHold,
// Handoff with retry), which dials the new ccs and is held again, bound to
// the same wait. The restart keeps the screen, search and selection.
func (m model) waitReason() string {
	if why := m.updateBlocker(); why != "" {
		return why
	}
	switch {
	case m.prompting():
		return "a prompt open"
	case m.resuming || m.orchBusy || len(m.reopen) > 0:
		return "a session opening"
	case m.linksOpen || m.autoFocusOpen ||
		slices.ContainsFunc(m.overPopups()[reportPopups:], func(p popup) bool { return p.open }): // the offer and what only reports
		return "a popup open"
	}
	n := 0
	drafts := m.draftsText()
	if images := m.draftImages(drafts); len(images) > 0 {
		data, _ := json.Marshal(images)
		n += len(data)
	}
	for _, d := range drafts {
		n += len(d)
	}
	for _, q := range m.returnedDrafts {
		for _, d := range q {
			n += len(d)
		}
	}
	if n > draftCarryMax {
		return "unsent text in a message box"
	}
	if len(m.prUnsent) > 0 {
		data, _ := json.Marshal(m.prUnsent)
		if n+len(data) > draftCarryMax {
			return "unsent text in a PR review"
		}
	}
	if !m.blurred && time.Since(m.lastKeyAt) < autoUpdateIdle {
		return reasonActive
	}
	return ""
}

// startInstall installs m.updateTo (Enter on the offer, or automatically),
// showing its progress in the header.
func (m *model) startInstall() tea.Cmd {
	m.updating = true
	m.updateErr = ""
	m.progress = &updateProgress{step: "starting", started: time.Now()}
	upgrade, tag, progress, automatic := m.upgrade, m.updateTo, m.progress, m.autoInstalling
	return tea.Batch(func() tea.Msg {
		path, err := upgrade.InstallWhen(tag, progress.set, func() bool { return !automatic || loadSettings().autoUpdateOn() })
		return upgradeDoneMsg{path, err}
	}, updatingTick())
}

// updatedPopup says ccs updated itself while you were away, and what changed.
func (m model) updatedPopup() string {
	body := fmt.Sprintf("\033[1mccs updated itself\033[0m from v%s to v%s while you were away.\n\n", strings.TrimPrefix(m.updatedFrom, "v"), state.Version)
	if len(m.changelog) > 0 {
		body += m.changelogBlock() + "\n\n"
	}
	body += "\033[90m" + hints(keyEnter+"/"+keyEsc, "close", "^T C", "update settings") + "\033[0m"
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(palAccent).
		Padding(1, 3).
		Render(body)
}

// humanWait says how long until a retry, in whole minutes ("1m" at least).
func humanWait(d time.Duration) string {
	if d >= time.Hour {
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dm", max(1, int((d+time.Minute-1)/time.Minute)))
}

// reapInherited waits, in the background, for every child this process has
// as it starts. An update's restart execs the new ccs in place, keeping the
// pid, so the old one's children (a reorg's planning call, a helper) are
// now children nobody waits for: each stayed a zombie under ccs once it
// ended, and a zombie answers kill -0, which kept a dead session looking
// live. Only called right after that restart, before this ccs starts
// anything, so every child it finds is inherited.
func reapInherited() {
	out, err := proc.PsTree()
	if err != nil {
		return
	}
	for _, pid := range childrenIn(out, os.Getpid()) {
		go func() {
			var ws syscall.WaitStatus
			syscall.Wait4(pid, &ws, 0, nil)
		}()
	}
}

// childrenIn is the pids whose parent is self in a PsTree listing ("pid
// ppid command" lines).
func childrenIn(listing string, self int) []int {
	var pids []int
	parent := strconv.Itoa(self)
	for _, line := range strings.Split(listing, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || f[1] != parent {
			continue
		}
		if pid, err := strconv.Atoi(f[0]); err == nil && pid != self {
			pids = append(pids, pid)
		}
	}
	return pids
}
