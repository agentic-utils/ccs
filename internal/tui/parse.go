package tui

import (
	"cmp"
	"fmt"
	"sort"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

type refreshMsg struct {
	items   []listItem
	partial bool  // still missing the Claude projects folder
	err     error // scan failed: keep the current list
	live    map[string]bool
	gen     int  // m.gen when the scan started
	early   bool // started by the live tick, outside the one-minute schedule
}

// refreshStalled reports a scan running far longer than normal (e.g. blocked
// on a hung network mount under ~/.claude/projects). It can't be cancelled,
// so the header just says so rather than showing a silently frozen list.
// refreshNote says what the background refresh is doing, for the header:
// "refreshing…", "refreshed 20s ago", "refresh failed 3m ago". Empty when
// auto-refresh is off, or when a stall is reported instead.
func (m model) refreshNote() string {
	switch {
	case m.reload == nil || m.refreshStalled():
		return ""
	case m.restPending > 0:
		return fmt.Sprintf(" · loading %d more", m.restPending)
	case !m.refreshStarted.IsZero():
		return " · refreshing…"
	case m.lastRefresh.IsZero():
		return ""
	}
	// Minute granularity: a note that changes every second would make an
	// idle ccs redraw constantly (terminals show that as tab activity).
	when := "just now"
	if ago := time.Since(m.lastRefresh); ago >= time.Minute {
		when = fmt.Sprintf("%dm ago", int(ago.Minutes()))
	}
	if m.refreshFailed {
		return " · refresh failed, list from " + when
	}
	return " · refreshed " + when
}

func (m model) refreshStalled() bool {
	return !m.refreshStarted.IsZero() && time.Since(m.refreshStarted) > 5*time.Minute
}

// keepNewer returns scanned, but where the list holds a copy of a
// conversation read from disk after the scan read it (the live tick got
// there later), keeps that copy, so a slow scan can't roll it back.
func keepNewer(current, scanned []listItem) []listItem {
	have := make(map[string]listItem, len(current))
	for _, item := range current {
		have[item.conv.SessionID] = item
	}
	out := make([]listItem, len(scanned))
	for i, item := range scanned {
		if cur, ok := have[item.conv.SessionID]; ok && cur.conv.FilePath == item.conv.FilePath && cur.conv.ReadAt.After(item.conv.ReadAt) {
			item = cur
		}
		out[i] = item
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].conv.LastTimestamp > out[j].conv.LastTimestamp
	})
	return out
}

// firstLoadDays is how far back the list's first load reads before it draws,
// running sessions aside: the rest of the window comes from a background
// scan straight after (loadRestMsg), so the list draws in a second or two.
const firstLoadDays = 7

// loadRestMsg starts the scan that brings in what the first load left.
type loadRestMsg struct{}

// restRetry: how soon a background scan that didn't land is tried again
// while the rest is still to come.
const restRetry = 2 * time.Second

func loadRestCmd(after time.Duration) tea.Cmd {
	if after == 0 {
		return func() tea.Msg { return loadRestMsg{} }
	}
	return tea.Tick(after, func(time.Time) tea.Msg { return loadRestMsg{} })
}

// restLoaded: a full scan has landed, so the whole window is listed. A
// restore whose session was among the rest selects it now, unless the
// selection moved meanwhile; a reopen offer is matched now.
func (m *model) restLoaded() {
	if m.restPending == 0 {
		return
	}
	m.restPending = 0
	if sel, from := m.restoreSel, m.restoreFrom; sel != "" {
		m.restoreSel, m.restoreFrom = "", ""
		if len(m.filtered) > 0 && m.filtered[m.cursor].conv.SessionID == from {
			for i, item := range m.filtered {
				if item.conv.SessionID == sel {
					m.cursor = i
					break
				}
			}
		}
	}
	m.offerReopen(m.reopenWait)
	m.reopenWait = nil
}

// startRefresh begins a full scan off the UI goroutine.
func (m *model) startRefresh(early bool) tea.Cmd {
	m.refreshStarted = time.Now()
	reload, gen, history := m.reload, m.gen, m.partial
	return func() tea.Msg {
		sweepBin(time.Now())
		items, err := reload()
		partial := false
		if history != nil && err != nil {
			if files := otherHistory(err); len(files) > 0 {
				items, err = history.scan(files)
				partial = true
			}
		}
		if err == nil {
			recordBranchParents(items) // first: a branch's copied brief may name an older parent
			recordBriefParents(items)
			recordTranscriptClouds(items)
		}
		return refreshMsg{items: items, partial: partial, err: err, live: sessions.ReadLiveSessions(), gen: gen, early: early}
	}
}

// recordBranchParents puts each listed session branched from one with a
// parent under the same parent (sessions.RecordBranchParents, which logs
// each); the next live tick's reloadParents shows it. Off the UI goroutine.
func recordBranchParents(items []listItem) {
	convs := make([]transcript.Conversation, len(items))
	for i := range items {
		convs[i] = items[i].conv
	}
	if _, err := sessions.RecordBranchParents(convs); err != nil {
		state.LogActivity("branch parents: couldn't record: %v", err)
	}
}

// recordBriefParents gives each listed session started by a handoff brief
// ("Parent session: `<name>`." first, as session-handoff writes) its
// parent, when nothing recorded one; the next live tick's reloadParents
// shows it. Off the UI goroutine, from each scan.
func recordBriefParents(items []listItem) {
	convs := make([]transcript.Conversation, len(items))
	for i := range items {
		convs[i] = items[i].conv
	}
	added, err := sessions.RecordBriefParents(convs)
	if err != nil {
		state.LogActivity("brief parents: couldn't record: %v", err)
		return
	}
	for _, r := range added {
		state.LogActivity("brief parents: %s is under %s (its brief names it)", cmp.Or(r.Child, r.ChildID), r.Parent)
	}
}

// recordTranscriptClouds records the cloud sessions listed sessions
// launched with claude --cloud themselves (not through ccs launch --cloud),
// so they show as cloud rows under them: the next live tick's
// reloadParents reads the change. Off the UI goroutine, from each scan.
func recordTranscriptClouds(items []listItem) {
	var convs []transcript.Conversation
	for i := range items {
		if len(items[i].conv.CloudLaunches) > 0 {
			convs = append(convs, items[i].conv)
		}
	}
	if _, err := sessions.RecordTranscriptClouds(convs); err != nil {
		state.LogActivity("cloud sessions: couldn't record those read from transcripts: %v", err)
	}
}

// applyRefresh swaps in freshly loaded items, keeping the cursor on the same
// conversation and re-running the current filter.
func (m *model) applyRefresh(msg refreshMsg) {
	if msg.err != nil {
		return
	}
	var selectedID string
	if len(m.filtered) > 0 {
		selectedID = m.filtered[m.cursor].conv.SessionID
	}
	prevScroll := m.previewScroll
	scanned := make(map[string]bool, len(msg.items))
	for _, it := range msg.items {
		scanned[it.conv.SessionID] = true
	}
	for _, it := range m.items { // subagent, launch and cloud rows come from the live tick, not the scan
		if it.conv.Kind == transcript.KindSubagent || isLaunchRow(it.conv) || isCloudRow(it.conv) || isNewRow(it.conv) && !scanned[it.conv.SessionID] {
			msg.items = append(msg.items, it)
		}
	}
	m.items = msg.items
	m.readings = readingsOf(m.items)
	m.listGen++
	m.hits = &hitCounter{byID: make(map[string]int)}
	if !m.preview.keepsFor(selectedID, msg.items) {
		m.preview.drop(selectedID)
		webDropPreview(selectedID) // the page draws the same session at its own width, from its own cache
	}
	m.updateFilter()
	for i, item := range m.filtered {
		if item.conv.SessionID == selectedID {
			m.cursor = i
			m.previewScroll = min(prevScroll, m.maxPreviewScroll())
			break
		}
	}
	releaseAfterScan() // the old parsed copies are garbage now (memlimit.go)
}

// ============================================================================
// Data loading (preserved from original)
// ============================================================================

// keepsFor: the drawn preview is still right for the selected session id in
// items, the scan's copy of the same transcript: drawn by its last build
// without a search, and only added to since (canResume, which checks the
// last message and tool drawn are still there). The minute's scan would
// otherwise draw a big selected session again from its first message (a
// second of CPU for 180 MB), undoing the incremental build.
func (c *previewCache) keepsFor(id string, items []listItem) bool {
	if c == nil || c.resume == nil || id == "" || c.resume.id != id {
		return false
	}
	for _, it := range items {
		if it.conv.SessionID == id {
			// The scan's copy has no peer notes: previewLines adds them as it
			// draws, and the build patches any that changed (patchHeads).
			return c.resume.canResume(it.conv, "", c.resume.width)
		}
	}
	return false
}

// buildItems creates list items from conversations
func buildItems(conversations []transcript.Conversation) []listItem {
	items := make([]listItem, 0, len(conversations))
	// Several rollouts can describe one thread. Keep its latest activity,
	// without collapsing different threads that reused a launch name.
	codex := map[string]int{}
	for i := range conversations {
		c := &conversations[i]
		if c.Kind == transcript.KindCodex && c.SessionID != "" {
			if j, ok := codex[c.SessionID]; !ok || conversations[j].LastTimestamp < c.LastTimestamp {
				codex[c.SessionID] = i
			}
		}
	}
	for i, conv := range conversations {
		if conv.Kind == transcript.KindCodex && conv.SessionID != "" && codex[conv.SessionID] != i {
			continue
		}
		if conv.SearchLower == "" { // not from parseConversationFile (e.g. tests)
			conv.SearchLower = transcript.SearchLowerOf(conv)
		}
		items = append(items, listItem{conv: conv, searchLower: conv.SearchLower})
	}
	return items
}
