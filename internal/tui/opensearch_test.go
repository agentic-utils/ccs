package tui

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/sessions"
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

// longLiveModel lists 60 made-up sessions, the oldest of them "needle", open
// in claude, so it sits far below the first screen.
func longLiveModel(t *testing.T) model {
	t.Helper()
	dir := t.TempDir()
	old := sessions.GetSessionsDir
	sessions.GetSessionsDir = func() string { return dir }
	t.Cleanup(func() { sessions.GetSessionsDir = old })
	var convs []transcript.Conversation
	for i := range 60 {
		id, title := fmt.Sprint("s", i), fmt.Sprint("session ", i)
		if i == 55 {
			id, title = "needle", "needle in the list"
		}
		ts := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC).Add(-time.Duration(i) * time.Hour).Format(time.RFC3339)
		convs = append(convs, transcript.Conversation{SessionID: id, Title: title, Cwd: "/p", FirstTimestamp: ts, LastTimestamp: ts,
			Messages: []transcript.Message{{Role: "user", Text: "hello"}}})
	}
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 120, 40
	m.live = map[string]bool{"needle": true}
	m.livePIDs = map[string]int{"needle": os.Getpid()}
	return m
}

// Enter from a search on a session with a message box clears the search,
// keeps that session selected and in view, and gives its box the keys.
func TestEnterFromSearchClearsItAndFocusesTheSession(t *testing.T) {
	m := longLiveModel(t)
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("needle")})
	if len(m.filtered) != 1 || m.selectedSession() != "needle" {
		t.Fatalf("the search should find only needle, got %d rows", len(m.filtered))
	}
	if m.chatFocus {
		t.Fatal("typing a search should leave the keys in the search")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.textInput.Value() != "" {
		t.Errorf("enter should clear the search, still %q", m.textInput.Value())
	}
	if len(m.filtered) != 60 {
		t.Errorf("the whole list should be back, got %d rows", len(m.filtered))
	}
	if got := m.selectedSession(); got != "needle" {
		t.Fatalf("the selection should stay on needle, got %s", got)
	}
	if !m.chatFocus {
		t.Error("its message box should have the keys")
	}
	_, listHeight, _ := m.listLayout()
	rows := m.listRows()
	start := m.listStart(rows, listHeight)
	r := slices.IndexFunc(rows, func(row listRow) bool { return row.item == m.cursor })
	if r < start || r >= start+listHeight {
		t.Errorf("the selection should be in view: row %d, view %d-%d", r, start, start+listHeight-1)
	}
}

// Enter with no search typed puts the keys in the box and changes nothing in
// the list, as before.
func TestEnterWithNoSearchOnlyFocusesTheBox(t *testing.T) {
	m := longLiveModel(t)
	i := slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == "needle" })
	m.cursor = i
	m.chatFocus = false
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.cursor != i || len(m.filtered) != 60 || m.textInput.Value() != "" {
		t.Errorf("enter with no search should leave the list as it was: cursor %d (was %d), %d rows", m.cursor, i, len(m.filtered))
	}
	if !m.chatFocus {
		t.Error("its message box should have the keys")
	}
}

func TestMissingTerminalAdvice(t *testing.T) {
	for _, kind := range []string{transcript.KindAgy, transcript.KindCodex} {
		m := chatModel(t)
		res, _ := m.Update(focusDoneMsg{pid: 42, kind: kind})
		got := res.(model).errorMsg
		if !strings.Contains(got, "terminal") || strings.Contains(strings.ToLower(got), "claude") || strings.Contains(got, "^F") != (kind == transcript.KindCodex) {
			t.Errorf("%s: %q", kind, got)
		}
	}
}

func TestMissingResumeProgram(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	for kind, name := range map[string]string{"": "claude", transcript.KindCodex: "codex", transcript.KindAgy: "agy"} {
		m := searchModel(t)
		c := transcript.Conversation{Kind: kind, SessionID: "synthetic"}
		opened, err := sessions.OpenResumeTab(c, nil)
		res, _ := m.Update(resumeDoneMsg{conv: c, opened: opened, err: err})
		m = res.(model)
		if m.quitting || m.selected != nil || !strings.Contains(m.errorMsg, name) || strings.Contains(m.errorMsg, "timed out") || m.textInput.Value() != "beta" {
			t.Errorf("%s quitting=%v error=%q", name, m.quitting, m.errorMsg)
		}
	}
}

func TestLatePageResume(t *testing.T) {
	stubOpenTab(t, false, nil)
	m := searchModel(t)
	res, cmd := m.Update(webKeyMsg{key: tea.KeyMsg{Type: tea.KeyEnter}, focus: m.webListFocus()})
	if cmd == nil {
		t.Fatal("no open")
	}
	res, _ = res.(model).Update(tea.KeyMsg{Type: tea.KeyDown})
	res, _ = res.(model).Update(cmd())
	m = res.(model)
	if m.quitting || !strings.Contains(m.errorMsg, "terminal") {
		t.Fatalf("quitting=%v error=%q", m.quitting, m.errorMsg)
	}
}

func TestReopenStopsOnUncertainLaunch(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	stubOpenTab(t, true, nil)
	var calls []string
	openResumeTab = func(c transcript.Conversation, _ []string) (bool, error) {
		calls = append(calls, c.SessionID)
		if c.SessionID == "second" {
			return true, errors.New("timeout")
		}
		return true, nil
	}
	m := searchModel(t)
	done := m.reopenCmd([]transcript.Conversation{{SessionID: "first"}, {SessionID: "second"}, {SessionID: "third"}})().(reopenDoneMsg)
	if !slices.Equal(calls, []string{"first", "second"}) || !slices.Equal(done.opened, []string{"first"}) || done.err == nil {
		t.Fatalf("%v %+v", calls, done)
	}
}

func TestTerminalResumeInPlace(t *testing.T) {
	stubOpenTab(t, false, nil)
	m := searchModel(t)
	cmd := m.resumeCmd(m.filtered[0].conv, false)
	res, _ := m.Update(cmd())
	m = res.(model)
	if !m.quitting || m.selected == nil || m.selected.SessionID != "b" {
		t.Fatal("terminal resume should replace ccs")
	}
}
