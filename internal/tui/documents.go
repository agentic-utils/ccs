package tui

import (
	"errors"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

const tabDocuments = "documents"

type documentsMsg struct {
	popup *sessionTabs
	rows  []linkItem
	err   error
}

// Check closed popups less often, without delaying session scans.
func (m model) documentTick(maintenance bool) tea.Cmd {
	if m.linksOpen {
		return m.documentsCmd()
	}
	if !maintenance {
		return nil
	}
	return func() tea.Msg { _, _ = sessions.CheckDocuments(time.Now()); return nil }
}

func (m model) documentsCmd() tea.Cmd {
	if m.listPop == nil || m.tabs == nil || m.tabs.scanningDocs {
		return nil
	}
	popup := m.tabs
	popup.scanningDocs = true
	o := m.listPop.owner
	return func() tea.Msg {
		ds, err := sessions.CheckDocuments(time.Now())
		return documentsMsg{popup, m.documentRows(o, ds), err}
	}
}

func (m model) documentRows(o sessions.ListOwner, ds []sessions.Document) []linkItem {
	var rows []linkItem
	add := func(name, id, group string) {
		docs := sessions.DocumentsOf(ds, sessions.ListActor{Name: name, ID: id}, m.launchRecs)
		for _, d := range docs {
			text := transcript.CleanText(d.Title + "  " + d.Path)
			if !d.Missing.IsZero() {
				text = "\033[90mfile gone · " + text + "\033[0m"
			} else if d.Unavailable {
				text = "\033[90munavailable · " + text + "\033[0m"
			}
			rows = append(rows, linkItem{docID: d.ID, disabled: d.Unavailable, text: text, group: group, groupN: len(docs)})
		}
	}
	if len(ds) > 0 {
		add(o.Name, o.ID, "")
		for _, child := range m.launchRecs.Descendants(o.Name, o.ID, m.treeNames) {
			add(child.Name, child.ID, transcript.CleanText(child.Name))
		}
	}
	return rows
}

func (m *model) refreshDocuments(msg documentsMsg) {
	if m.tabs == nil || m.tabs != msg.popup {
		return
	}
	m.tabs.scanningDocs = false
	if msg.err != nil {
		return
	}
	rows := msg.rows
	lt := m.linkTabs[tabDocuments]
	if lt == nil {
		lt = &linkTab{}
		m.linkTabs[tabDocuments] = lt
	}
	lt.items = rows
	if m.linksTab != tabDocuments {
		if m.tabs.wantDocs && len(rows) > 0 {
			m.tabs.wantDocs = false
			m.switchTab(tabDocuments)
		}
		return
	}
	var id string
	if shown := m.linksShown(); m.linksCursor >= 0 && m.linksCursor < len(shown) {
		id = shown[m.linksCursor].docID
	}
	m.links = rows
	if len(rows) == 0 {
		m.switchTab(m.popTabs()[0])
		return
	}
	for i, l := range m.linksShown() {
		if l.docID == id {
			m.linksCursor = i
			return
		}
	}
	m.linksCursor, m.linksTop = 0, 0
}

func (m *model) openDocumentRow(i int, via stats.Via) tea.Cmd {
	rows := m.linksShown()
	if i < 0 || i >= len(rows) {
		return nil
	}
	m.openLinkAt(i)
	row := rows[i]
	if row.disabled || row.docID == "" {
		return nil
	}
	id := row.docID
	return func() tea.Msg {
		if _, _, err := sessions.ReadDocument(id); err != nil {
			return linkErrMsg{errors.New("document unavailable")}
		}
		base, err := documents.start("", "")
		if err != nil {
			return linkErrMsg{errors.New("cannot start document viewer")}
		}
		stats.Record("tui.document_open", via)
		webOpen(base + id)
		return nil
	}
}
