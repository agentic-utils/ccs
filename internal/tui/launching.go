package tui

import (
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Launches still starting: ccs launch (or launch_session, or the list) typed a
// launcher into a tab and no session has registered from it yet, most
// likely because claude waits on its folder-trust question there. No scan
// of the running sessions finds one, so each gets a row of its own from the
// live tick (sessions.StartingTabsIn), titled with its name, until a
// session registers from its tab or the launcher is gone. Enter focuses its
// tab; nothing else can be done to it.

// launchRowPrefix starts a launch row's SessionID, which no real session's
// id can, so it never matches a transcript, a mark or a PR.
const launchRowPrefix = "launch:"

// startingLaunches is sessions.StartingTabsIn, stubbed in tests.
var startingLaunches = sessions.StartingTabsIn

// launchNeedsYouAfter is how long a launch may start before its row counts
// as waiting on the user: Tab stops on it and the header counts it.
const launchNeedsYouAfter = time.Minute

// isLaunchRow: c is a launch still starting, not a session.
func isLaunchRow(c transcript.Conversation) bool {
	return strings.HasPrefix(c.SessionID, launchRowPrefix)
}

// launchRowConv is t as a list row's conversation: its name as a user-set
// title, its folder, its agent, and the launch's time as its first and
// last message, so the list's age says how long it has been starting.
func launchRowConv(t sessions.StartingTab) transcript.Conversation {
	at := t.Since.UTC().Format(time.RFC3339Nano)
	c := transcript.Conversation{SessionID: launchRowPrefix + t.Name, Title: t.Name, IsCustomTitle: true, Cwd: t.Cwd, FirstTimestamp: at, LastTimestamp: at}
	switch t.Kind {
	case transcript.KindCodex, transcript.KindAgy:
		c.Kind = t.Kind
	}
	return c
}

// applyLaunching brings the launch rows in m.items up to tabs: a set that
// changed (a launch began starting, or registered or went) is rebuilt and
// the list filtered and sorted again, keeping the selection and its scroll.
func (m *model) applyLaunching(tabs []sessions.StartingTab) {
	next := make(map[string]sessions.StartingTab, len(tabs))
	for _, t := range tabs {
		next[launchRowPrefix+t.Name] = t
	}
	same := len(next) == len(m.launching)
	for id, t := range next {
		if old, ok := m.launching[id]; !ok || old != t {
			same = false
		}
	}
	m.launching = next
	if same {
		return
	}
	m.listGen++
	var selectedID string
	if len(m.filtered) > 0 {
		selectedID = m.filtered[m.cursor].conv.SessionID
	}
	scroll := m.previewScroll
	items := make([]listItem, 0, len(m.items)+len(tabs))
	for _, it := range m.items {
		if !isLaunchRow(it.conv) {
			items = append(items, it)
		}
	}
	rows := make([]transcript.Conversation, 0, len(tabs))
	for _, t := range tabs {
		rows = append(rows, launchRowConv(t))
	}
	slices.SortFunc(rows, func(a, b transcript.Conversation) int { return strings.Compare(a.SessionID, b.SessionID) })
	m.items = append(items, buildItems(rows)...)
	m.lastFilterQuery = "" // a full pass: the new rows were never matched
	m.updateFilter()
	if i := m.cursorOf(selectedID); i >= 0 {
		m.cursor = i
		m.previewScroll = min(scroll, m.maxPreviewScroll())
	}
}

// launchStuck: c is a launch row, or a session whose resume is still
// starting in its tab (m.starting), that has been starting past
// launchNeedsYouAfter, so it waits on a question in its tab.
func (m model) launchStuck(c transcript.Conversation) bool {
	if t, ok := m.launching[c.SessionID]; ok {
		return time.Since(t.Since) >= launchNeedsYouAfter
	}
	r, ok := m.starting[c.SessionID]
	return ok && !r.Since.IsZero() && time.Since(r.Since) >= launchNeedsYouAfter
}

// launchText is what the list and the preview say of a launch row.
func (m model) launchText(c transcript.Conversation) string {
	if m.launchStuck(c) {
		return "waiting on folder trust? answer its tab"
	}
	return "starting"
}

// launchNote is the grey note for anything a launch row can't do.
const launchNote = "Still starting: no session has registered from its tab yet. Enter opens the tab, where it most likely waits on a folder-trust question"

// launchFocusCmd brings a launch row's tab to the front (Enter), by the tty
// its launcher runs on.
func (m *model) launchFocusCmd(c transcript.Conversation) tea.Cmd {
	t, ok := m.launching[c.SessionID]
	if !ok {
		m.note(launchNote)
		return nil
	}
	return func() tea.Msg {
		found := sessions.FocusTTY(t.TTY, true)
		state.LogActivity("launch %s: focused its tab (%s), still starting: found %v", t.Name, t.TTY, found)
		return launchFocusMsg{name: t.Name, tty: t.TTY, found: found}
	}
}

// launchFocusMsg reports launchFocusCmd.
type launchFocusMsg struct {
	name, tty string
	found     bool
}

// applyLaunchFocus says what launchFocusCmd came to.
func (m *model) applyLaunchFocus(msg launchFocusMsg) {
	if !msg.found {
		m.errorMsg = "Couldn't find " + msg.name + "'s tab (" + msg.tty + ")"
		return
	}
	m.note(msg.name + " is still starting: answer what its tab asks (most likely whether to trust the folder)")
}

// isLaunchID: id is a launch row's (isLaunchRow).
func isLaunchID(id string) bool { return strings.HasPrefix(id, launchRowPrefix) }
