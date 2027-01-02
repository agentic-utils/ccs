package tui

import (
	"maps"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/github"
)

// Other windows and the watcher can change the file. Do the read off the
// UI goroutine, never from View, and ignore replies overtaken by a key.
type asideMsg struct{ before, after github.Asides }

func (m model) asideCmd() tea.Cmd {
	before := m.asides
	return func() tea.Msg {
		after := github.LoadAsides()
		if maps.Equal(before, after) {
			return nil
		}
		return asideMsg{before, after}
	}
}

func (m model) asideLabel() string {
	if !m.screenCovers() || m.sessionScreen() || m.prRow() == "" {
		return ""
	}
	if m.asides[m.prRow()].Set != 0 {
		return "bring back to ^Y"
	}
	return "put aside"
}

func (m *model) toggleAside() {
	label := m.asideLabel()
	if label == "" {
		return
	}
	u := m.prRow()
	old := m.asides[u]
	var next github.Aside
	if old.Set == 0 {
		p := m.prs[u]
		group, _ := p.Status()
		next = github.Aside{Set: time.Now().UnixNano(), Head: p.MergeHead(), Ready: group == github.PRReady}
		if st := m.prPages[u]; st != nil && st.err == "" && st.page.HumanKnown && st.page.Head != "" && (next.Head == "" || next.Head == st.page.Head) {
			next.Head, next.Known, next.Human = st.page.Head, true, st.page.Human
		}
	}
	if !m.setAside(u, old, next) {
		return
	}
	m.didUndoable(label+" "+github.PRName(u), func(m *model) tea.Cmd {
		if !m.setAside(u, next, old) {
			m.errorMsg = m.prActNote
			return nil
		}
		m.note("undone · " + github.PRName(u))
		return nil
	})
	m.prActNote = github.PRName(u) + " · " + label + " · ^Z undo"
	m.prActBad = false
}

func (m *model) setAside(u string, old, next github.Aside) bool {
	a, err := github.ChangeAside(u, old.Set, next)
	if err != nil {
		m.prActNote, m.prActBad = err.Error(), true
		return false
	}
	m.asides = a
	return true
}
