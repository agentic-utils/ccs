package tui

import (
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

const tabDocuments = "documents"

func (m *model) refreshDocuments(ds []sessions.Document) {
	if m.listPop == nil || m.linkTabs == nil {
		return
	}
	o := m.listPop.owner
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
	lt := m.linkTabs[tabDocuments]
	if lt == nil {
		lt = &linkTab{}
		m.linkTabs[tabDocuments] = lt
	}
	lt.items = rows
	if m.linksTab != tabDocuments {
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

func (m *model) openDocumentRow(i int, via stats.Via) {
	rows := m.linksShown()
	if i < 0 || i >= len(rows) {
		return
	}
	m.openLinkAt(i)
	row := rows[i]
	if row.disabled || row.docID == "" {
		return
	}
	if _, _, err := sessions.ReadDocument(row.docID); err != nil {
		m.note("Document unavailable")
		return
	}
	base, err := documents.start()
	if err != nil {
		m.note("Cannot start document viewer")
		return
	}
	stats.Record("tui.document_open", via)
	webOpen(base + row.docID)
}

func (m *model) loadDocuments() {
	ds, err := sessions.CheckDocuments(time.Now())
	if err == nil {
		m.refreshDocuments(ds)
	}
}
