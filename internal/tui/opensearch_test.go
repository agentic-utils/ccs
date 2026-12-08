package tui

import (
	"errors"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// searchModel lists three made-up sessions with a search typed that finds
// only "beta", which is selected.
func searchModel(t *testing.T) model {
	t.Helper()
	mk := func(id, title, ts string) transcript.Conversation {
		return transcript.Conversation{SessionID: id, Title: title, FirstTimestamp: ts, LastTimestamp: ts,
			Messages: []transcript.Message{{Role: "user", Text: "about " + title}}}
	}
	m := initialModel(buildItems([]transcript.Conversation{
		mk("a", "alpha", "2026-11-03T10:00:00Z"),
		mk("b", "beta", "2026-11-02T10:00:00Z"),
		mk("c", "gamma", "2026-11-01T10:00:00Z"),
	}), "", nil)
	m.textInput.SetValue("beta")
	m.updateFilter()
	if len(m.filtered) != 1 || m.filtered[0].conv.SessionID != "b" {
		t.Fatalf("the search should find only beta, got %d rows", len(m.filtered))
	}
	return m
}

func stubOpenTab(t *testing.T, opened bool, err error) {
	t.Helper()
	oldOpen, oldLive := openResumeTab, liveSessionPIDs
	openResumeTab = func(transcript.Conversation, []string) (bool, error) { return opened, err }
	liveSessionPIDs = func() map[string]int { return nil }
	t.Cleanup(func() { openResumeTab, liveSessionPIDs = oldOpen, oldLive })
}

func assertClearedOnBeta(t *testing.T, m model) {
	t.Helper()
	if m.textInput.Value() != "" {
		t.Errorf("the search should be cleared once the session opened, still %q", m.textInput.Value())
	}
	if len(m.filtered) != 3 {
		t.Errorf("the whole list should be back, got %d rows", len(m.filtered))
	}
	if m.filtered[m.cursor].conv.SessionID != "b" {
		t.Errorf("the selection should stay on the session opened, got %s", m.filtered[m.cursor].conv.SessionID)
	}
}

func TestEnterOpeningASessionClearsTheSearch(t *testing.T) {
	stubOpenTab(t, true, nil)
	m := searchModel(t)
	res, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m = res.(model); cmd == nil {
		t.Fatal("enter should start opening the session")
	}
	if m.textInput.Value() != "beta" {
		t.Error("the search should stay until the session has opened")
	}
	res, _ = m.Update(cmd())
	assertClearedOnBeta(t, res.(model))
}

func TestForkFromASearchClearsIt(t *testing.T) {
	stubOpenTab(t, true, nil)
	m := searchModel(t)
	res, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlF})
	m = res.(model)
	res, _ = m.Update(cmd())
	assertClearedOnBeta(t, res.(model))
}

func TestFailedOpenKeepsTheSearch(t *testing.T) {
	stubOpenTab(t, false, errors.New("timed out"))
	m := searchModel(t)
	res, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = res.(model)
	res, _ = m.Update(cmd())
	if m = res.(model); m.textInput.Value() != "beta" || len(m.filtered) != 1 {
		t.Errorf("a failed open should leave the search as it was, got %q", m.textInput.Value())
	}
	if m.openQuery != "" {
		t.Error("a finished open should forget its search")
	}
}

func TestFocusClearsTheSearchOnlyWhenItFoundTheTab(t *testing.T) {
	for _, tc := range []struct {
		name  string
		msg   focusDoneMsg
		clear bool
	}{
		{"found", focusDoneMsg{pid: 1, found: true}, true},
		{"no terminal", focusDoneMsg{pid: 1}, false},
		{"exited", focusDoneMsg{gone: true, name: "beta"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := searchModel(t)
			m.openQuery = "beta" // as openFromList leaves it
			res, _ := m.Update(tc.msg)
			m = res.(model)
			if tc.clear {
				assertClearedOnBeta(t, m)
			} else if m.textInput.Value() != "beta" {
				t.Error("a focus that failed should keep the search")
			}
		})
	}
}

func TestOtherOpensClearOnlyOnSuccess(t *testing.T) {
	for _, tc := range []struct {
		name  string
		msg   tea.Msg
		clear bool
	}{
		{"t3 opened", t3DoneMsg{}, true},
		{"t3 failed", t3DoneMsg{errors.New("no link")}, false},
		{"attached", attachDoneMsg{id: "x", opened: true}, true},
		{"no tab to attach in", attachDoneMsg{id: "x"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := searchModel(t)
			m.openQuery = "beta"
			res, _ := m.Update(tc.msg)
			m = res.(model)
			if tc.clear {
				assertClearedOnBeta(t, m)
			} else if m.textInput.Value() != "beta" {
				t.Error("an open that failed should keep the search")
			}
		})
	}
}

func TestSearchChangedWhileOpeningIsKept(t *testing.T) {
	m := searchModel(t)
	m.openQuery = "beta"
	m.textInput.SetValue("gamma") // typed while the tab was opening
	m.updateFilter()
	res, _ := m.Update(focusDoneMsg{pid: 1, found: true})
	if m = res.(model); m.textInput.Value() != "gamma" {
		t.Errorf("a search typed since the open started should stay, got %q", m.textInput.Value())
	}
}

func TestOpenWithNoSearchLeavesTheList(t *testing.T) {
	stubOpenTab(t, true, nil)
	m := searchModel(t)
	m.textInput.SetValue("")
	m.updateFilter()
	m.cursor = 2
	res, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = res.(model)
	res, _ = m.Update(cmd())
	if m = res.(model); m.cursor != 2 || len(m.filtered) != 3 {
		t.Error("an open with no search typed should change nothing in the list")
	}
}
