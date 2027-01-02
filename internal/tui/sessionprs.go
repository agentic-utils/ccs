package tui

import (
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/transcript"
)

var sessionSections = []string{"ready", "needs you", "waiting", "draft", "done"}

// Keep the parent screen intact while browsing a session's tabs.
type sessionTabs struct {
	scanningDocs, wantDocs bool
	parent, screen         *prScreen
	needs                  *needsScreen
	name, id               string
	rows                   []screenRow
	marks                  map[string]bool
	boardFailed            bool // the latest board answer arrived during this visit and failed
	oldest                 bool
	tab, back              string
}

func (m model) sessionScreen() bool { return m.tabs != nil && m.linksOpen && m.linksTab == tabPRs }

func (m *model) beginTabs(conv transcript.Conversation, prs []linkItem) {
	t := &sessionTabs{parent: m.prScr, needs: m.needs, name: childPRName(conv), id: conv.SessionID, tab: m.prTab, back: m.prDescBack, oldest: m.prOldest}
	t.marks, m.prMarks = m.prMarks, nil
	m.tabs = t
	m.prOldest = false
	m.needs, m.prScr = nil, nil
	for _, it := range prs {
		section := "waiting"
		p := m.prs[it.url]
		switch {
		case prDone(p):
			section = "done"
		case prGroup(p) == github.PRReady:
			section = "ready"
		case prGroup(p) == github.PRFix:
			section = "needs you"
		case p.Draft:
			section = "draft"
		}
		t.rows = append(t.rows, screenRow{key: it.url, url: it.url, section: section, worker: it.from})
	}
	order := sessionSections
	slices.SortStableFunc(t.rows, func(a, b screenRow) int { return slices.Index(order, a.section) - slices.Index(order, b.section) })
}

func (m *model) sessionFromPR() tea.Cmd {
	u := m.prRow()
	if m.needs == nil && len(m.filtered) > 0 {
		m.popLast = tabPRs
		m.openPopup()
	} else {
		id := m.prOwnerSession(u)
		if i := slices.IndexFunc(m.items, func(it listItem) bool { return id != "" && it.conv.SessionID == id }); i >= 0 {
			filtered, cursor := m.filtered, m.cursor
			m.filtered, m.cursor = m.items, i
			m.popLast = tabPRs
			m.openPopup()
			m.filtered, m.cursor = filtered, cursor
		}
	}
	if !m.linksOpen {
		m.prActNote = "no session here has " + github.PRName(u)
		return nil
	}
	if m.sessionScreen() && m.prListed(u) {
		return tea.Batch(m.documentsCmd(), m.decisionsCmd(), m.selectPR(u))
	}
	return tea.Batch(m.documentsCmd(), m.decisionsCmd(), m.startPRTab())
}

func (m *model) startPRTab() tea.Cmd {
	if !m.sessionScreen() {
		return nil
	}
	if m.prScr.sel == "" {
		return m.moveScreen(0)
	}
	// The selected PR survives changing tabs, but its deferred read may
	// have expired while another tab was showing. Cached reads are cheap.
	return m.prRest()
}
func (m model) tabsTitle() string {
	title := m.tabRow(m.width, linksLayout{})
	if room := m.width - ansi.StringWidth(title); room >= 5 {
		title += ansi.Truncate(m.sortLabel()+" · "+strings.TrimSpace(m.tabs.name), room, "…")
	}
	return m.withHelp(title)
}
func (m model) screenPR(r screenRow) github.PRRow {
	p, _ := m.boardRow(r.url)
	return screenRowPR(r, p)
}
func screenRowPR(r screenRow, p github.PRRow) github.PRRow {
	p.PR = r.url
	if r.worker != "" {
		p.Owners = []string{r.worker}
	}
	return p
}

// sessionRows keeps the opening order unless the user explicitly sorts.
func (m model) sessionRows() []screenRow {
	rows := slices.Clone(m.tabs.rows)
	if m.prOldest {
		slices.SortStableFunc(rows, func(a, b screenRow) int {
			if a.section != b.section {
				return slices.Index(sessionSections, a.section) - slices.Index(sessionSections, b.section)
			}
			x, y := m.prs[a.url].CreatedAt, m.prs[b.url].CreatedAt
			if x == "" && y != "" {
				return 1
			}
			if y == "" && x != "" {
				return -1
			}
			return strings.Compare(x, y)
		})
	}
	return rows
}
