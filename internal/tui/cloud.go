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

// Cloud sessions (ccs launch --cloud): Claude Code sessions on claude.ai,
// recorded in cloud-sessions.json, each a row of its own nested under the
// session that launched it (sessions.CloudParents, through launchParents).
// Nothing on this machine says how one is doing, so a row says only
// "cloud"; its preview gives its address (^O lists it), and Enter opens it
// in the browser. Nothing else can be done to one from here.

// cloudRowPrefix starts a cloud row's SessionID, which no local session's
// id can, so it never matches a transcript, a mark or a PR.
const cloudRowPrefix = "cloud:"

// cloudRowID is the row id of the cloud session id (session_…).
func cloudRowID(id string) string { return cloudRowPrefix + id }

// isCloudRow: c is a cloud session's row.
func isCloudRow(c transcript.Conversation) bool { return c.Kind == transcript.KindCloud }

// cloudActiveFor is how long after its launch a cloud row counts as running
// for the closed folds: its own state isn't known, and most finish within it.
const cloudActiveFor = 12 * time.Hour

// cloudActive: c is a cloud row launched within cloudActiveFor.
func cloudActive(c transcript.Conversation) bool {
	if !isCloudRow(c) {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, c.FirstTimestamp)
	return err == nil && time.Since(t) < cloudActiveFor
}

// cloudRowConv is s as a list row's conversation: its name as a user-set
// title, its folder, its launch time as its first and last message, and one
// message giving its address, so the preview links it, ^O lists it and a
// search finds it.
func cloudRowConv(s sessions.CloudSession) transcript.Conversation {
	at := s.Started.UTC().Format(time.RFC3339Nano)
	text := "Cloud session on claude.ai: " + s.URL + "\n\n"
	if s.Repo != "" { // a launch read from a transcript doesn't say which repo
		text += "- Repo: " + s.Repo + "\n"
	}
	text += "- Launched from: " + s.Cwd + "\n"
	if s.Parent != "" {
		text += "- Launched by: " + s.Parent + "\n"
	}
	text += "\nIts state isn't known on this machine: Enter opens it in the browser, and ccs watch credits it with the PRs it opens (claimed for its parent)."
	return transcript.Conversation{SessionID: cloudRowID(s.ID), Kind: transcript.KindCloud, Title: s.Name, IsCustomTitle: true, Cwd: s.Cwd,
		FirstTimestamp: at, LastTimestamp: at, Messages: []transcript.Message{{Role: "assistant", Text: text, Ts: at}}}
}

// cloudURLOf is the address of cloud row c, from its records.
func (m *model) cloudURLOf(c transcript.Conversation) string {
	id := strings.TrimPrefix(c.SessionID, cloudRowPrefix)
	for _, s := range m.cloud.Sessions {
		if s.ID == id {
			return s.URL
		}
	}
	return ""
}

// applyCloud brings the cloud rows in m.items up to m.cloud, once
// reloadParents has read a change: the list filtered and sorted again,
// keeping the selection and its scroll.
func (m *model) applyCloud() {
	m.cloudDirty = false
	rows := make([]transcript.Conversation, 0, len(m.cloud.Sessions))
	for _, s := range m.cloud.Sessions {
		rows = append(rows, cloudRowConv(s))
	}
	slices.SortFunc(rows, func(a, b transcript.Conversation) int { return strings.Compare(a.SessionID, b.SessionID) })
	had := 0
	for _, it := range m.items {
		if isCloudRow(it.conv) {
			had++
		}
	}
	if had == 0 && len(rows) == 0 {
		return
	}
	m.listGen++
	var selectedID string
	if len(m.filtered) > 0 {
		selectedID = m.filtered[m.cursor].conv.SessionID
	}
	scroll := m.previewScroll
	items := make([]listItem, 0, len(m.items)+len(rows))
	for _, it := range m.items {
		if !isCloudRow(it.conv) {
			items = append(items, it)
		}
	}
	m.items = append(items, buildItems(rows)...)
	m.launchResN = -1 // nest the new rows
	m.lastFilterQuery = ""
	m.updateFilter()
	if i := m.cursorOf(selectedID); i >= 0 {
		m.cursor = i
		m.previewScroll = min(scroll, m.maxPreviewScroll())
	}
}

// cloudNote is the grey note for anything a cloud row can't do.
const cloudNote = "A cloud session on claude.ai: Enter opens it in the browser, ^X K takes it off the list; nothing else can be done to it from here"

// dismissCloudCmd takes cloud row c off the list (^X K), at once: nothing
// here can stop a cloud session, so this only stops listing it.
func dismissCloudCmd(c transcript.Conversation) tea.Cmd {
	id := strings.TrimPrefix(c.SessionID, cloudRowPrefix)
	return func() tea.Msg {
		s, err := dismissCloud(id)
		return cloudDismissedMsg{id: id, name: s.Name, err: err}
	}
}

// dismissCloud is sessions.DismissCloud, stubbed in tests.
var dismissCloud = sessions.DismissCloud

// cloudDismissedMsg reports dismissCloudCmd.
type cloudDismissedMsg struct {
	id, name string
	err      error
}

// applyCloudDismissed drops the row at once (the file's change would
// otherwise wait for the next live tick) and says what happened.
func (m *model) applyCloudDismissed(msg cloudDismissedMsg) {
	if msg.err != nil {
		m.errorMsg = "Couldn't take it off the list: " + msg.err.Error()
		return
	}
	m.cloud.Sessions = slices.DeleteFunc(m.cloud.Sessions, func(s sessions.CloudSession) bool { return s.ID == msg.id })
	m.launchRecs = sessions.CloudParents(sessions.LoadParents(), m.cloud, cloudRowID)
	m.resetListTabs()
	m.applyCloud()
	m.note(msg.name + " is off the list; it carries on on claude.ai if it was still running")
}

// cloudOpenCmd opens cloud row c's address in the browser (Enter).
func (m *model) cloudOpenCmd(c transcript.Conversation) tea.Cmd {
	u := m.cloudURLOf(c)
	if u == "" {
		m.note(cloudNote)
		return nil
	}
	name := c.Title
	return func() tea.Msg {
		err := openURL(u)
		state.LogActivity("cloud %s: opened %s: %v", name, u, err)
		return cloudOpenMsg{name: name, url: u, err: err}
	}
}

// cloudOpenMsg reports cloudOpenCmd.
type cloudOpenMsg struct {
	name, url string
	err       error
}

// applyCloudOpen says what cloudOpenCmd came to.
func (m *model) applyCloudOpen(msg cloudOpenMsg) {
	if msg.err != nil {
		m.errorMsg = "Couldn't open " + msg.url + ": " + msg.err.Error()
		return
	}
	m.note("Opened " + msg.name + " in the browser")
}
