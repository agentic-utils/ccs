package tui

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// deliveryPIDAlive is stubbed for synthetic session exits.
var deliveryPIDAlive = proc.PIDAlive

// liveTickMsg starts a live read. gen is the tick chain it belongs to: a
// wake (idle.go) starts a new chain at once, and the old one stops at its
// next step instead of running beside it.
type liveTickMsg struct{ gen int }

type focusDoneMsg struct {
	handbackSession, handbackPrompt string
	kind                            string // the agent whose tab was requested, even if selection changed
	pid                             int
	found                           bool
	gone                            bool                   // the session wasn't running any more, so nothing was opened
	name                            string                 // with gone or starting
	starting                        bool                   // pid is a resume still starting in its tab (sessions.ResumeStart): focused, not opened again
	asks                            sessions.StartQuestion // with starting: what that tab most likely asks
}

// resumeDoneMsg reports how Enter/Ctrl+F opened a conversation: in a new
// tab/window (ccs stays up), or not at all (exec in place after quitting).
type resumeDoneMsg struct {
	fromPage bool
	conv     transcript.Conversation
	fork     bool
	opened   bool
	err      error
	// parent is conv's recorded parent, resumed in a tab of its own as well
	// (parentOpened) or not (parentErr, a note) because it wasn't running.
	parent       *transcript.Conversation
	parentOpened bool
	parentErr    error
}

// Stubbed in tests: how resumeCmd opens a tab and checks liveness and
// whether a parent can be resumed.
var (
	openResumeTab   = sessions.OpenResumeTab
	accountOf       = sessions.AccountOf      // the account a session runs on: small config files, read again only when they change
	onDefaultLogin  = sessions.OnDefaultLogin // a Claude Code session on the default login's account: the preview doesn't name it
	liveSessionPIDs = sessions.LiveSessionPIDs
	resumable       = sessions.Resumable
	resumesStarting = sessions.ResumesStarting
	resumeAsks      = sessions.ResumeAsks // what a resume still starting most likely asks: reads its process, so off the UI goroutine
)

// startingText is what the list and the preview say of a session whose
// resume is still starting in its tab (sessions.ResumeStart): claude is most
// likely stopped at a question there (startingNote names it on Enter).
const startingText = "starting: answer its tab"

// copies is the other processes running live session id, oldest first, when
// it was resumed more than once (sessions.LiveSession.Copies): the list and
// the preview say so, so the user can close the extras. ccs closes none.
func (m model) copies(id string) []int {
	if !m.live[id] {
		return nil
	}
	return m.lastScan[id].Copies
}

// copiesShort is the row's and the preview summary's word for a session
// running in n+1 processes.
func copiesShort(n int) string { return fmt.Sprintf("running %d times", n+1) }

// startingNote is Enter's note on a session still starting: its tab was
// focused (found) and nothing was opened again. asks is what it most likely
// waits on.
func startingNote(name string, found bool, asks sessions.StartQuestion) string {
	if !found {
		return name + " is still starting in another tab, which ccs couldn't find: answer what it asks there, most likely " + asks.String()
	}
	return name + " is still starting in its tab: answer what it asks there, most likely " + asks.String()
}

type liveMsg struct {
	codexKids map[string][]transcript.CodexSubagent

	live       map[string]bool
	pids       map[string]int
	updated    []transcript.Conversation       // live conversations whose transcript grew
	unknown    []string                        // live sessions not in the list yet, or listed from a transcript it no longer writes (movedTranscript)
	stats      map[string]sessions.SessionStat // each live session's status, from its session file
	unverified map[string]bool                 // live sessions whose pid couldn't be checked against the file's procStart
	scan       map[string]sessions.LiveSession // this tick's sessions, the next tick's prev
	hosts      map[string]string               // live sessions run by an app, not in a terminal: the app's name
	bg         map[string]sessions.BgSession   // background sessions (claude --bg); nil when not asked this tick
	gen        int
	tickGen    int // the tick chain that asked (liveTickMsg.gen)
	// The live sessions' subagent rows (subagents.go) and their meta, when
	// subsKnown: read in time this tick, so a missing row was dropped.
	subRows   []transcript.Conversation
	subStats  map[string]transcript.Subagent
	subsKnown bool
	// Sessions recorded earlier that went with their terminal app or
	// tmux server, offered for reopening.
	crashed sessions.Crashed
	// Resumes still starting in a tab, by session id: none of them live.
	starting map[string]sessions.ResumeStart
	// Launches still starting in a tab with no session registered
	// (launching.go), when launchKnown.
	launching   []sessions.StartingTab
	launchKnown bool
	// Rows for the running sessions not in the list (newrows.go), when newKnown.
	newRows  []transcript.Conversation
	newKnown bool
}

// agentsDue: whether this live tick asks claude agents, since ago was the last
// ask: every AgentsInterval, or once AgentsSoon has passed when soon.
func agentsDue(ago time.Duration, soon bool) bool {
	return ago >= sessions.AgentsInterval || soon && ago >= sessions.AgentsSoon
}

// newUnknownLive: a session live now that wasn't last tick and isn't known
// as a background one, which a claude --bg just started would be.
func (m model) newUnknownLive(live map[string]bool) bool {
	for id := range live {
		if _, bg := m.bg[id]; !m.live[id] && !bg {
			return true
		}
	}
	return false
}

func liveTick() tea.Cmd {
	return tea.Tick(sessions.LiveInterval, func(time.Time) tea.Msg { return liveTickMsg{} })
}

// nextLiveTick schedules the chain's next live read: every LiveInterval,
// or liveIdleInterval while nobody is using ccs.
func (m model) nextLiveTick() tea.Cmd {
	every, gen := sessions.LiveInterval, m.liveGen
	if m.idle() {
		every = liveIdleInterval
	}
	return tea.Tick(every, func(time.Time) tea.Msg { return liveTickMsg{gen} })
}

// liveCmd refreshes liveness and the content of live sessions off the UI
// goroutine. Sessions that were live last tick are checked too, so a
// session's final lines land promptly after claude exits.
func (m model) liveCmd(askAgents bool) tea.Cmd {
	items := m.items // immutable until replaced; index the snapshot on the worker
	wasLive, prev, gen, record, tickGen := maps.Clone(m.live), m.lastScan, m.gen, m.reopenChecked, m.liveGen
	return func() tea.Msg {
		byID := make(map[string]*transcript.Conversation, len(items))
		for i := range items {
			c := &items[i].conv
			if !isNewRow(*c) {
				byID[c.SessionID] = c
			}
		}
		warm := make([]transcript.Conversation, 0, len(byID))
		for _, c := range byID {
			warm = append(warm, *c)
		}
		state.NoteSleep(time.Now())
		scanned := sessions.ScanSessions(prev)
		live := make(map[string]bool, len(scanned))
		msg := liveMsg{tickGen: tickGen, live: live, pids: make(map[string]int, len(scanned)), gen: gen, stats: make(map[string]sessions.SessionStat, len(scanned)), unverified: make(map[string]bool), scan: scanned}
		switch {
		case askAgents && sessions.MayHaveBackground(scanned):
			msg.bg, _ = sessions.ListAgents() // nil on failure (no claude, or too old): the last answer stands
		case askAgents:
			msg.bg = map[string]sessions.BgSession{} // every live session file says interactive: none runs in the background
		}
		msg.hosts = map[string]string{}
		for id, s := range scanned {
			live[id], msg.pids[id] = true, s.PID
			msg.stats[id] = s.Stat
			if h := sessions.HostOf(s.PID, s.Start); h != "" {
				msg.hosts[id] = h
			}
			if s.Unverified {
				msg.unverified[id] = true
			}
		}
		sessions.NoteExecs(scanned)
		msg.starting = resumesStarting()
		for id := range msg.starting {
			if live[id] {
				delete(msg.starting, id)
			}
		}
		// A launch that resumes (^X R, ccs restart) shows on the resumed
		// session's own row, as any resume still starting does.
		msg.launching, msg.launchKnown = sessions.WithoutResumed(startingLaunches(scanned), msg.starting), true
		if record { // only once the last boot's record has been read
			msg.crashed = sessions.RecordOpen(msg.pids)
		}
		check := make(map[string]bool, len(live)+len(wasLive))
		for id := range live {
			check[id] = true
		}
		for id := range wasLive {
			check[id] = true
		}
		var mu sync.Mutex
		var wg sync.WaitGroup
		// The live sessions' subagent rows, beside the transcript reads
		// and under the same deadline; one still stuck from an earlier
		// tick isn't started again, and its rows stand meanwhile.
		if _, busy := sessions.LiveReads.LoadOrStore(subagentRowsKey, true); !busy {
			starts := make(map[string]string, len(scanned))
			for id, s := range scanned {
				starts[id] = s.Start
			}
			parents, since, prevSubs := subagentParents(byID, live, starts)
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer sessions.LiveReads.Delete(subagentRowsKey)
				defer transcript.RecoverWorker()
				rows, subs := subagentRowsFor(parents, since, prevSubs, time.Now())
				mu.Lock()
				msg.subRows, msg.subStats, msg.subsKnown = rows, subs, true
				mu.Unlock()
			}()
		}
		// Every listed session's subagents, read here and not by the frames
		// that ask for their PRs (github.BackgroundSubagentPRs): past
		// github's TTL that read goes to disk for each session, and on the
		// UI goroutine it stalled a frame for tens of milliseconds every 10s.
		// Not waited for: a slow read carries on into the next tick, which
		// doesn't start another.
		if _, busy := sessions.LiveReads.LoadOrStore(warmPRsKey, true); !busy {
			go func() {
				defer sessions.LiveReads.Delete(warmPRsKey)
				defer transcript.RecoverWorker()
				github.WarmPRs(warm)
			}()
		}
		var unlisted []string
		for id := range check {
			conv, ok := byID[id]
			if !ok {
				if live[id] {
					unlisted = append(unlisted, id)
				}
				continue
			}
			// A read still stuck from an earlier tick (e.g. a hung mount)
			// isn't started again; the rest carry on.
			if _, busy := sessions.LiveReads.LoadOrStore(conv.FilePath, true); busy {
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer sessions.LiveReads.Delete(conv.FilePath)
				defer transcript.RecoverWorker()
				if c, err := transcript.ParseAppended(conv); err == nil && c != nil && (c.Size != conv.Size || c.AgyPrint != conv.AgyPrint) {
					mu.Lock()
					msg.updated = append(msg.updated, *c)
					mu.Unlock()
				} else if live[id] && movedTranscript(id, conv.FilePath, time.Now()) {
					mu.Lock()
					msg.unknown = append(msg.unknown, id)
					mu.Unlock()
				}
			}()
		}
		if _, busy := sessions.LiveReads.LoadOrStore("\x00codex-preview", true); !busy {
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer sessions.LiveReads.Delete("\x00codex-preview")
				defer transcript.RecoverWorker()
				kids := previewKids(warm)
				mu.Lock()
				msg.codexKids = kids
				mu.Unlock()
			}()
		}
		newRows := newRowsFor(unlisted, scanned)
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(sessions.LiveInterval): // deliver what's ready; a straggler's cached result is picked up next tick
		}
		mu.Lock()
		defer mu.Unlock()
		msg.updated = slices.Clone(msg.updated)
		msg.unknown = append(msg.unknown, unlisted...)
		msg.newRows, msg.newKnown = newRows, true
		return msg
	}
}

// warmPRsKey marks the live tick's read of every listed session's
// subagents (github.WarmPRs) in sessions.LiveReads, so one still running
// isn't started again.
const warmPRsKey = "\x00warm-prs"

// applyLive swaps updated conversations into the list, re-sorted by last
// activity, keeping the cursor on the same conversation. Unlike a full
// refresh it only re-matches and re-counts the changed rows, so a streaming
// session doesn't rebuild every cache on the UI goroutine each tick.
func (m *model) applyLive(updated []transcript.Conversation) {
	m.listGen++
	byID := make(map[string]listItem, len(updated))
	for _, item := range buildItems(updated) {
		byID[item.conv.SessionID] = item
	}
	items := make([]listItem, len(m.items))
	newMessages := make(map[string]bool, len(updated))
	for i, item := range m.items {
		// A full scan may have read this file after the live tick did.
		if u, ok := byID[item.conv.SessionID]; ok && !item.conv.ReadAt.After(u.conv.ReadAt) {
			newMessages[item.conv.SessionID] = len(u.conv.Messages) != len(item.conv.Messages)
			u.rank = item.rank
			item = u
		} else {
			delete(byID, item.conv.SessionID)
		}
		items[i] = item
	}
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].conv.LastTimestamp > items[j].conv.LastTimestamp
	})

	var selectedID string
	oldLines, oldRank := 0, 0
	if len(m.filtered) > 0 {
		selectedID, oldRank = m.filtered[m.cursor].conv.SessionID, m.filtered[m.cursor].rank
		oldLines = len(m.previewLines())
	}
	shown := make(map[string]bool, len(m.filtered))
	for _, item := range m.filtered {
		shown[item.conv.SessionID] = true
	}
	q := m.query()
	filtered := make([]listItem, 0, len(m.filtered)+len(m.foldedAway)+len(updated)) // room for sortList to put the folded ones back
	// Folded away, but changed and matching, so back in filtered now.
	var back map[string]bool
	for _, item := range items {
		match := shown[item.conv.SessionID]
		if _, changed := byID[item.conv.SessionID]; changed {
			match = q.Empty() || m.matchItem(&item, q)                           // updateFilter's rule, its rank afresh
			if !match && item.conv.SessionID == selectedID && !m.searchPending { // as keepSelected
				match, item.rank, m.keptMatch = true, oldRank, selectedID
			}
			// Most appends are tool calls: HITS only moves with new messages.
			if m.hits != nil && newMessages[item.conv.SessionID] {
				delete(m.hits.byID, item.conv.SessionID)
			}
		}
		if match {
			filtered = append(filtered, item)
			if !shown[item.conv.SessionID] && len(m.foldedAway) > 0 {
				if back == nil {
					back = map[string]bool{}
				}
				back[item.conv.SessionID] = true
			}
		}
	}
	if len(back) > 0 { // sortList's restoreFolded mustn't list it twice
		m.foldedAway = slices.DeleteFunc(slices.Clone(m.foldedAway), func(id string) bool { return back[id] })
	}
	m.items, m.filtered = items, filtered
	m.prefixHits = prefixHits{}
	if len(byID) > 0 {
		m.readings = readingsOf(m.items)
	}
	m.hideHeadless(q) // a hidden run that wrote a line is still hidden
	filtered = m.filtered
	m.cursor = min(m.cursor, max(0, len(filtered)-1))
	found := false
	for i, item := range filtered {
		if item.conv.SessionID == selectedID {
			m.cursor, found = i, true
			break
		}
	}
	// The selected preview can shrink (or be a different conversation), so a
	// stored scroll offset past its end would make Ctrl+K seem stuck.
	if _, changed := byID[selectedID]; changed && found && m.previewScroll > 0 {
		// Scrolled back reading: new lines arrive at the bottom, so move the
		// offset by as much, keeping the same lines on screen.
		lines := m.previewLines()
		if lines == nil && m.previewQuery() != "" && oldLines > 0 {
			// The placeholder has no height. Measure growth once the search lands.
			m.pendingScroll = &searchScroll{selectedID, m.previewQuery(), oldLines - m.previewScroll}
		}
		m.previewScroll += len(lines) - oldLines
	}
	if _, changed := byID[selectedID]; changed || !found {
		m.previewScroll = max(0, min(m.previewScroll, m.maxPreviewScroll()))
	}
}

// isLive re-reads the session files so a prune/rename decision never trusts a
// liveness snapshot up to a refresh interval old. A session already marked live
// (e.g. one ccs just opened, before claude writes its session file) stays live
// until the next refresh replaces m.live.
func (m *model) isLive(id string) bool {
	fresh := sessions.ReadLiveSessions()
	if m.live[id] {
		fresh[id] = true
	}
	m.live = fresh
	return fresh[id]
}

// opening reports (and says why) when id mustn't be opened now: one at a
// time, so a double Enter can't open two tabs, and not while a tab ccs just
// opened is still starting (resuming again would start a second copy). A
// fork is a new session, so only the first applies.
func (m *model) opening(id string, fork bool) bool {
	if m.resuming {
		m.errorMsg = "Still opening the last one..."
		return true
	}
	if _, ok := m.starting[id]; ok && !fork {
		return false // the open focuses its tab (resumeCmd, focusCmd)
	}
	if t, ok := m.opened[id]; ok && !fork && time.Since(t) < sessions.OpenedGrace {
		m.errorMsg = "Already opening in another tab"
		return true
	}
	return false
}

// focusCmd brings a live session's terminal to the front (Enter on an empty
// message box). Unlike resumeCmd it never starts claude: a session that just
// exited, or whose file can't be read right now, is reported instead of
// resumed a second time.
func (m *model) focusCmd(conv transcript.Conversation) tea.Cmd {
	if isCloudRow(conv) {
		return m.cloudOpenCmd(conv)
	}
	if isLaunchRow(conv) {
		return m.launchFocusCmd(conv)
	}
	if conv.Kind == transcript.KindSubagent { // it runs inside its session: that's what opens
		p, ok := m.subagentParentOf(conv)
		if !ok {
			m.note(subagentNote)
			return nil
		}
		conv = p
	}
	if m.inT3(conv.SessionID) {
		return m.openT3Cmd(conv)
	}
	if m.hostedElsewhere(conv.SessionID) || m.opening(conv.SessionID, false) {
		return nil
	}
	if b, ok := m.bg[conv.SessionID]; ok {
		return m.attachCmd(conv, b)
	}
	m.resuming = true
	m.markSeen(conv.SessionID) // you're going to look at it
	name := m.sessionName(conv)
	return func() tea.Msg {
		pid, ok := sessions.LiveSessionPIDs()[conv.SessionID]
		if !ok {
			proc.Fresh() // a resume opened moments ago must show
			if s, ok := resumesStarting()[conv.SessionID]; ok {
				return focusDoneMsg{pid: s.PID, found: focusPID(s.PID, true), starting: true, asks: resumeAsks(s.PID, conv, conv.Cwd), name: name}
			}
			return focusDoneMsg{gone: true, name: name}
		}
		return focusDoneMsg{kind: conv.Kind, pid: pid, found: focusPID(pid, true)}
	}
}

// resumeCmd opens conv off the UI goroutine. Liveness is checked afresh, so
// a session resumed elsewhere since the last live tick is focused, not
// resumed a second time. Forks always open a new session.
func (m *model) resumeCmd(conv transcript.Conversation, fork bool) tea.Cmd {
	if isCloudRow(conv) {
		if fork {
			m.note(cloudNote)
			return nil
		}
		return m.cloudOpenCmd(conv)
	}
	if fork && isNewRow(conv) {
		m.note(newRowNote)
		return nil
	}
	if isLaunchRow(conv) {
		if fork {
			m.note(launchNote)
			return nil
		}
		return m.launchFocusCmd(conv)
	}
	if conv.Kind == transcript.KindSubagent { // Enter opens its session; there's nothing of its own to fork
		p, ok := m.subagentParentOf(conv)
		if fork || !ok {
			m.note(subagentNote)
			return nil
		}
		conv = p
	}
	if !fork && m.inT3(conv.SessionID) {
		return m.openT3Cmd(conv)
	}
	if !fork && m.hostedElsewhere(conv.SessionID) || m.opening(conv.SessionID, fork) {
		return nil
	}
	if b, ok := m.bg[conv.SessionID]; ok && !fork && m.live[conv.SessionID] {
		return m.attachCmd(conv, b)
	}
	m.resuming = true
	if !fork {
		m.markSeen(conv.SessionID) // you're going to look at it
	}
	var parent *transcript.Conversation
	if !fork {
		parent = m.closedParent(conv)
	}
	parentFlags := slices.Clone(m.claudeFlags)
	flags := slices.Clone(m.claudeFlags)
	if fork {
		flags = append(flags, "--fork-session")
	}
	fromPage := m.fromPage
	name := m.sessionName(conv)
	return func() tea.Msg {
		if !fork {
			if pid, ok := liveSessionPIDs()[conv.SessionID]; ok {
				return focusDoneMsg{kind: conv.Kind, pid: pid, found: focusPID(pid, true)}
			}
			// A resume of it still starting in a tab (stopped at folder
			// trust, say) has no session file yet: focus that tab rather
			// than start another copy. The process listing is read
			// afresh: a shared one can be a second old, from before a
			// resume opened moments ago had started.
			proc.Fresh()
			if s, ok := resumesStarting()[conv.SessionID]; ok {
				return focusDoneMsg{pid: s.PID, found: focusPID(s.PID, true), starting: true, asks: resumeAsks(s.PID, conv, conv.Cwd), name: name}
			}
		}
		opened, err := openResumeTab(conv, flags)
		done := resumeDoneMsg{fromPage: fromPage, conv: conv, fork: fork, opened: opened, err: err}
		if opened && err == nil && parent != nil {
			done.parent = parent
			done.parentOpened, done.parentErr = resumeParent(*parent, parentFlags)
		}
		return done
	}
}

// openFromList wraps an open (Enter, ^X O, ^F) from the list: once cmd opens or
// focuses the session, searchAfterOpen clears the search typed now. A nil
// cmd opened nothing (a note said why), so the search stays.
func (m *model) openFromList(cmd tea.Cmd) tea.Cmd {
	m.openQuery = ""
	if cmd != nil {
		m.openQuery = m.textInput.Value()
	}
	return cmd
}

// searchAfterOpen runs when an open finishes: the search found the session,
// so once it opened (ok) the search is cleared and the list is whole again,
// the selection kept on the same session. Not when the open failed, nor when
// the search was changed while it ran.
func (m *model) searchAfterOpen(ok bool) {
	q := m.openQuery
	m.openQuery = ""
	if !ok || q == "" || m.textInput.Value() != q {
		return
	}
	m.clearSearchKeepingSelection()
}

// clearSearchKeepingSelection empties the search so the whole list is back,
// with the selection still on the session it was on (its folds opened if it
// went behind one) and scrolled into view. Focus is left as it was.
func (m *model) clearSearchKeepingSelection() {
	id := m.selectedSession()
	// Leaving an is:headless search can hide the very row about to
	// receive the next keystroke. Keep just this run, as for a link.
	if id != "" && m.filtered[m.cursor].conv.Headless() {
		m.revealSession(id)
	}
	m.textInput.SetValue("")
	m.updateFilter()
	if id == "" {
		return
	}
	find := func() int {
		return slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == id })
	}
	m.openFoldsOf(id, find)
	if i := find(); i >= 0 {
		m.cursor = i
	}
	m.listFree = false
}

// closedParent is conv's recorded parent when it is listed, not running and
// not headless: resuming conv resumes it too, so the child has its parent
// to report to. One level only; nil otherwise.
func (m *model) closedParent(conv transcript.Conversation) *transcript.Conversation {
	pid := m.launchParents()[conv.SessionID]
	if pid == "" || m.live[pid] {
		return nil
	}
	for i := range m.items {
		if p := m.items[i].conv; p.SessionID == pid {
			if p.Headless() {
				return nil
			}
			return &p
		}
	}
	return nil
}

// resumeParent opens parent in a tab of its own, after its child opened in
// one, unless it has started meanwhile (checked afresh, so never a second
// copy) or can't be resumed. Opened is false with no error when it was
// running already. Off the UI goroutine.
func resumeParent(parent transcript.Conversation, flags []string) (bool, error) {
	if _, ok := liveSessionPIDs()[parent.SessionID]; ok {
		return false, nil
	}
	proc.Fresh()
	if _, starting := resumesStarting()[parent.SessionID]; starting {
		return false, nil
	}
	if parent.Kind == transcript.KindAgy {
		if !sessions.ResumableKind(parent.SessionID, transcript.KindAgy) {
			return false, fmt.Errorf("its transcript is gone")
		}
	} else if !resumable(parent.SessionID, parent.Kind == transcript.KindCodex) {
		return false, fmt.Errorf("its transcript is gone")
	}
	opened, err := openResumeTab(parent, flags)
	if err == nil && !opened {
		err = fmt.Errorf("no tmux or iTerm to open it in")
	}
	return opened && err == nil, err
}

// applyParentResume is resumeDoneMsg's parent part: a parent opened counts
// as live at once, as its child does; one that couldn't be opened is a grey
// note, never an error, since the child opened all the same.
func (m *model) applyParentResume(msg resumeDoneMsg) {
	if msg.parent == nil {
		return
	}
	name, child := m.sessionName(*msg.parent), m.sessionName(msg.conv)
	switch {
	case msg.parentOpened:
		live := maps.Clone(m.live)
		if live == nil {
			live = make(map[string]bool)
		}
		live[msg.parent.SessionID] = true
		m.live = live
		m.opened[msg.parent.SessionID] = time.Now()
		state.LogActivity("resumed %s too, as %s's parent", name, child)
		m.note(fmt.Sprintf("resumed %s too, as %s's parent", name, child))
	case msg.parentErr != nil:
		state.LogActivity("couldn't resume %s, %s's parent: %v", name, child, msg.parentErr)
		m.note(fmt.Sprintf("couldn't resume %s, its parent: %v", name, msg.parentErr))
	}
}

type reopenMsg struct {
	ids  []string
	host string // the terminal app or tmux server they went with; "" after a restart
}

// reopenCheckCmd reads the record the last ccs left: after a restart, its
// sessions that aren't open again already are offered for reopening; on the
// same boot, only those that went with their terminal app or tmux server
// (sessions.CrashedSince), never one ended on its own or by ccs close.
// Nothing with no record. Runs before the first RecordOpen overwrites it.
func reopenCheckCmd() tea.Msg {
	data, err := os.ReadFile(sessions.OpenRecordPath)
	var rec sessions.OpenRecord
	if err != nil || json.Unmarshal(data, &rec) != nil {
		return reopenMsg{}
	}
	boot := sessions.BootID()
	if boot == "" {
		return reopenMsg{}
	}
	live := sessions.LiveSessionPIDs()
	if rec.Boot == boot {
		c := sessions.CrashedSince(rec, live)
		if len(c.IDs) > 0 {
			state.LogActivity("reopen: %d session(s) went with %s since the last record", len(c.IDs), c.Host)
		}
		return reopenMsg{ids: c.IDs, host: c.Host}
	}
	var ids []string
	for _, id := range rec.Sessions {
		if _, ok := live[id]; !ok {
			ids = append(ids, id)
		}
	}
	return reopenMsg{ids: ids}
}

type reopenDoneMsg struct {
	opened []string
	err    error // a tab may or may not have opened: stopped there
	noTabs bool  // neither tmux nor iTerm: nothing opened
}

// reopenCmd resumes each session in its own tab, skipping any open again by
// now. It stops at the first failure rather than resuming in place.
func (m *model) reopenCmd(convs []transcript.Conversation) tea.Cmd {
	m.resuming = true
	flags := slices.Clone(m.claudeFlags)
	return func() tea.Msg {
		var done reopenDoneMsg
		live := liveSessionPIDs()
		for _, conv := range convs {
			if _, ok := live[conv.SessionID]; ok {
				continue
			}
			if sessions.ClosedID(conv.SessionID) { // closed since the offer was answered
				continue
			}
			opened, err := openResumeTab(conv, flags)
			if err != nil {
				done.err = err
				break
			}
			if !opened {
				done.noTabs = true
				break
			}
			done.opened = append(done.opened, conv.SessionID)
		}
		return done
	}
}

// offerReopen adds the listed sessions among ids to the reopen offer, each
// once. Sessions no longer listed, or closed with ccs close (reopenClosed),
// aren't offered.
func (m *model) offerReopen(ids []string) {
	for _, id := range ids {
		if slices.ContainsFunc(m.reopen, func(c transcript.Conversation) bool { return c.SessionID == id }) {
			continue
		}
		for _, item := range m.items {
			if item.conv.SessionID == id {
				if item.conv.Headless() {
					break // a one-shot run: there's no session to go back to
				}
				if why := m.reopenClosed(item.conv); why != "" {
					state.LogActivity("reopen: not offering %s: %s", id, why)
					break
				}
				m.reopen = append(m.reopen, item.conv)
				break
			}
		}
	}
}

// reopenClosed says why conv isn't to be reopened, "" when it may be: ccs
// close (or ^X K, close_session) set out to stop it, or was asked to close
// it by name after its last message, when it had already gone (its tmux
// server killed first, say).
func (m model) reopenClosed(conv transcript.Conversation) string {
	if sessions.ClosedID(conv.SessionID) {
		return "ccs close stopped it"
	}
	last, _ := time.Parse(time.RFC3339Nano, conv.LastTimestamp)
	names := []string{conv.Title}
	if st, ok := m.chatStatus[conv.SessionID]; ok {
		names = append(names, st.Name)
	}
	for _, n := range names {
		if sessions.ClosedByName(n, last) {
			return fmt.Sprintf("ccs close was asked to close %s after it went", n)
		}
	}
	return ""
}

// pruneReopen drops from an open reopen offer the sessions closed since it
// was raised (reopenClosed), so a ccs close after a session went takes it
// out of the offer; an offer left empty closes.
func (m *model) pruneReopen() {
	if len(m.reopen) == 0 {
		return
	}
	m.reopen = slices.DeleteFunc(m.reopen, func(c transcript.Conversation) bool {
		why := m.reopenClosed(c)
		if why != "" {
			state.LogActivity("reopen: dropped %s from the offer: %s", c.SessionID, why)
		}
		return why != ""
	})
}

func (m model) reopenPopup() string {
	var b strings.Builder
	n := len(m.reopen)
	what := "the session"
	if n > 1 {
		what = fmt.Sprintf("the %d sessions", n)
	}
	if m.reopenHost != "" {
		fmt.Fprintf(&b, "\033[1mReopen %s that stopped when %s quit?\033[0m\n\n", what, m.reopenHost)
	} else {
		fmt.Fprintf(&b, "\033[1mReopen %s open before the restart?\033[0m\n\n", what)
	}
	nameW := 0
	for _, c := range m.reopen[:min(n, sessions.MaxReopenRows)] {
		nameW = max(nameW, ansi.StringWidth(transcript.Truncate(m.sessionName(c), 40)))
	}
	for _, c := range m.reopen[:min(n, sessions.MaxReopenRows)] {
		b.WriteString(padRight(transcript.Truncate(m.sessionName(c), 40), nameW) + "  \033[90m" + filepath.Base(c.Cwd) + "\033[0m\n")
	}
	if n > sessions.MaxReopenRows {
		fmt.Fprintf(&b, "\033[90m+%d more\033[0m\n", n-sessions.MaxReopenRows)
	}
	b.WriteString("\n\033[90m" + hints(keyEnter, "reopen all in new tabs", keyEsc, "not now") + "\033[0m")
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(palAccent).
		Padding(1, 3).
		Render(b.String())
}

// hostedApp is the app session id runs in when ccs can't open it: no
// terminal, and not a background session (those open with claude attach).
func (m model) hostedApp(id string) string {
	if _, bg := m.bg[id]; bg {
		return ""
	}
	return m.hosts[id]
}

// tabPIDs is the pid of each live session in a terminal, in list order as
// shown (pinned first, put-away last, children after their parent; with a
// search typed, the matches only), for ^T J. Background sessions and those in
// an app have no tab of their own to move.
func (m model) tabPIDs() []int {
	var pids []int
	for _, it := range m.filtered {
		id := it.conv.SessionID
		pid, ok := m.livePIDs[id]
		if _, bg := m.bg[id]; ok && !bg && m.hostedApp(id) == "" {
			pids = append(pids, pid)
		}
	}
	return pids
}

// tabsOrderedMsg is ^T J's result: how many tabs moved, or why it failed.
type tabsOrderedMsg struct {
	moved int
	err   error
}

// orderTabsCmd puts the tabs of pids' sessions in that order, off the UI
// goroutine: each pid's tty, then sessions.OrderTabs.
func orderTabsCmd(pids []int, b paneBorrower) tea.Cmd {
	return func() tea.Msg {
		ttys := make([]string, 0, len(pids))
		for _, pid := range pids {
			if tty := proc.TTYOf(pid); tty != "" {
				ttys = append(ttys, tty)
			}
		}
		releaseBorrow(b) // a borrowed pane would make ccs's window look like that session's
		moved, err := sessions.OrderTabs(ttys)
		return tabsOrderedMsg{moved, err}
	}
}

// inT3 reports session id live in T3 Code, which Enter opens there.
func (m model) inT3(id string) bool { return m.live[id] && m.hostedApp(id) == sessions.T3App }

// openT3Cmd opens a session's thread in T3 Code, off the UI goroutine;
// without a link it says to open it there, as for other apps.
func (m *model) openT3Cmd(conv transcript.Conversation) tea.Cmd {
	m.resuming = true
	m.markSeen(conv.SessionID) // you're going to look at it
	name := m.sessionName(conv)
	return func() tea.Msg {
		pid, ok := sessions.LiveSessionPIDs()[conv.SessionID]
		if !ok {
			return focusDoneMsg{gone: true, name: name}
		}
		link, err := sessions.T3Link(pid)
		if err == nil {
			err = sessions.OpenApp(link)
		}
		return t3DoneMsg{err}
	}
}

// t3DoneMsg reports openT3Cmd: nil once T3 Code was asked to show the thread.
type t3DoneMsg struct{ err error }

// hostedElsewhere: session id is live in an app ccs can't switch to; says so.
func (m *model) hostedElsewhere(id string) bool {
	h := m.hostedApp(id)
	if h == "" || !m.live[id] {
		return false
	}
	m.note("In " + h + ": open it there, or message it from its box here")
	return true
}

type attachDoneMsg struct {
	id     string
	opened bool
	err    error
}

// attachCmd opens a background session with claude attach in a new tmux
// window or iTerm tab. Never in place: ccs would be gone.
func (m *model) attachCmd(conv transcript.Conversation, b sessions.BgSession) tea.Cmd {
	m.resuming = true
	m.markSeen(conv.SessionID)
	cwd := conv.Cwd
	if cwd == "" || cwd == "unknown" {
		cwd = "."
	}
	return func() tea.Msg {
		claudePath, err := exec.LookPath("claude")
		if err != nil {
			return attachDoneMsg{id: b.ID}
		}
		args := []string{claudePath, "attach", b.ID}
		if handled, err := sessions.ResumeInTmuxWindow(cwd, transcript.GetTopic(conv), args); handled {
			return attachDoneMsg{b.ID, true, err}
		}
		opened, err := sessions.ResumeInITermTab(cwd, args)
		return attachDoneMsg{b.ID, opened, err}
	}
}

type stopDoneMsg struct {
	name string
	err  error
	conv transcript.Conversation
	undo int // beginUndoable's id
}

// stopCmd stops a background session (^X K): claude stop.
// claude attach with its id restarts it.
func stopCmd(name string, b sessions.BgSession, conv transcript.Conversation, undo int) tea.Cmd {
	return func() tea.Msg {
		_, err := proc.RunBounded(10*time.Second, nil, "claude", "stop", b.ID)
		return stopDoneMsg{name, err, conv, undo}
	}
}

// movedChecks: when each live session's transcript was last looked for in
// other project folders (movedTranscript), so an idle one is looked for at
// most every movedCheckEvery.
var movedChecks sync.Map

const movedCheckEvery = 15 * time.Second

// projectMods is every project folder's modification time, listed at most
// every movedCheckEvery and shared by every session's check: a transcript
// that moves is a new file in another folder, which changes that folder's
// time, so after its first look a session only looks in folders changed
// since its last, not in every one (hundreds, for each live session).
var projectMods struct {
	sync.Mutex
	at   time.Time
	mods map[string]time.Time
}

// movedSlack allows for a folder time coarser than the clock.
const movedSlack = 2 * time.Second

// changedProjects is the project folders modified since since.
func changedProjects(since, now time.Time) []string {
	projectMods.Lock()
	defer projectMods.Unlock()
	if projectMods.mods == nil || now.Sub(projectMods.at) >= movedCheckEvery || now.Before(projectMods.at) {
		root := transcript.GetProjectsDir()
		entries, _ := os.ReadDir(root)
		mods := make(map[string]time.Time, len(entries))
		for _, e := range entries {
			if !e.IsDir() || transcript.HiddenProjectDir(e.Name()) {
				continue
			}
			if info, err := e.Info(); err == nil {
				mods[filepath.Join(root, e.Name())] = info.ModTime()
			}
		}
		projectMods.at, projectMods.mods = now, mods
		movedChecks.Range(func(id, last any) bool { // sessions long gone
			if now.Sub(last.(time.Time)) > time.Hour {
				movedChecks.Delete(id)
			}
			return true
		})
	}
	var dirs []string
	for d, mod := range projectMods.mods {
		if !mod.Before(since.Add(-movedSlack)) {
			dirs = append(dirs, d)
		}
	}
	return dirs
}

// movedTranscript: live session id writes a transcript other than path, the
// one it's listed from (its folder moved, say), so a full scan should pick
// the newest copy up. At most every movedCheckEvery per session; its first
// look is in every project folder, later ones only in folders changed since.
func movedTranscript(id, path string, now time.Time) bool {
	last, seen := movedChecks.Load(id)
	if seen && now.Sub(last.(time.Time)) < movedCheckEvery {
		return false
	}
	movedChecks.Store(id, now)
	if !seen {
		newest := transcript.TranscriptPath(id)
		return newest != "" && newest != path
	}
	if strings.ContainsAny(id, `/\*?[`) {
		return false
	}
	var pathMod time.Time
	if info, err := os.Stat(path); err == nil {
		pathMod = info.ModTime()
	}
	for _, d := range changedProjects(last.(time.Time), now) {
		p := filepath.Join(d, id+".jsonl")
		if p == path {
			continue
		}
		if info, err := os.Stat(p); err == nil && (pathMod.IsZero() || info.ModTime().After(pathMod)) {
			return true
		}
	}
	return false
}

// previewKids runs on the live worker. Keep only what the header draws.
func previewKids(convs []transcript.Conversation) map[string][]transcript.CodexSubagent {
	out := make(map[string][]transcript.CodexSubagent)
	for i := range convs {
		c := &convs[i]
		if c.Kind != transcript.KindCodex {
			continue
		}
		subs := transcript.CodexSubagentsOf(*c)
		for j := range subs {
			s := &subs[j].Conv
			*s = transcript.Conversation{FirstTimestamp: s.FirstTimestamp, CodexBusy: s.CodexBusy}
		}
		if len(subs) > 0 {
			out[c.SessionID] = subs
		}
	}
	return out
}
