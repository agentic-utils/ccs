package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestDoneUntilSeen(t *testing.T) {
	now := time.Now().UTC()
	at := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	convs := []transcript.Conversation{
		{SessionID: "old", Title: "finished before ccs ran", LastTimestamp: at(-2 * time.Hour), Messages: []transcript.Message{{Role: "assistant", Text: "x"}}},
		{SessionID: "new", Title: "finished while away", LastTimestamp: at(-time.Minute), Messages: []transcript.Message{{Role: "assistant", Text: "y"}}},
	}
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 140, 30
	m.marks = &sessionMarks{Since: now.Add(-time.Hour), Seen: map[string]time.Time{}}
	seedMarks(t, m.marks)
	m.live = map[string]bool{"old": true, "new": true}
	m.chatStatus = map[string]sessions.SessionStat{"old": {Status: "idle"}, "new": {Status: "idle"}}
	m.blurred = true // not looking yet
	m.sortList()
	v := listView(m)
	if strings.Contains(v, "done") || strings.Contains(v, "idle 2") || strings.Index(v, "finished while away") > strings.Index(v, "finished before") {
		t.Errorf("done sessions get no section of their own, newest first:\n%s", v)
	}
	if r := rowText(m, m.filtered[0], false); !strings.Contains(r, "\033["+doneColour+"mfinished while away") {
		t.Errorf("done: its title in cyan: %q", r)
	}
	m.cursor = 0 // the done one
	nm, _ := m.Update(tea.FocusMsg{})
	m = nm.(model)
	if m.viewing != "new" {
		t.Fatalf("selected with ccs focused: being looked at, got %q", m.viewing)
	}
	if r := rowText(m, m.filtered[0], false); strings.Contains(r, "\033["+doneColour+"m") {
		t.Errorf("being looked at, it no longer shows unread: %q", r)
	}
	nm, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = nm.(model)
	if _, ok := m.marks.Seen["new"]; !ok {
		t.Error("seen time not recorded")
	}
	if r := rowText(m, m.filtered[0], false); strings.Contains(r, "\033["+doneColour+"m") || m.filtered[0].conv.SessionID != "new" {
		t.Errorf("seen, it turns plain idle where it was: %q", r)
	}
	if m.filtered[m.cursor].conv.SessionID != "old" {
		t.Error("the cursor stays on the session it moved to")
	}
	// A new reply after that is done again.
	m.filtered[0].conv.LastTimestamp = time.Now().Add(time.Minute).UTC().Format(time.RFC3339)
	if !m.unseen(m.filtered[0].conv) {
		t.Error("a reply after you looked is done again")
	}
}

func TestMarksFirstRunAndPrune(t *testing.T) {
	isolateMarks(t)
	os.Remove(state.MarksPath)
	s := loadMarks()
	if s.Since.IsZero() || time.Since(s.Since) > time.Minute {
		t.Fatalf("first run starts now: %v", s.Since)
	}
	s.Seen["ancient"] = time.Now().Add(-400 * 24 * time.Hour)
	s.Seen["recent"] = time.Now()
	s.save()
	s2 := loadMarks()
	if _, ok := s2.Seen["ancient"]; ok || !s2.Since.Equal(s.Since) {
		t.Errorf("reload keeps since, drops year-old seen times: %+v", s2)
	}
	if _, ok := s2.Seen["recent"]; !ok {
		t.Error("recent seen time lost")
	}
}

func TestPinnedSectionKeepsOrder(t *testing.T) {
	now := time.Now().UTC()
	var convs []transcript.Conversation
	for i, id := range []string{"a", "b", "c"} {
		convs = append(convs, transcript.Conversation{SessionID: id, Title: "session " + id, LastTimestamp: now.Add(time.Duration(-i) * time.Hour).Format(time.RFC3339), Messages: []transcript.Message{{Role: "user", Text: id}}})
	}
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 140, 30
	m.marks = &sessionMarks{Since: now, Seen: map[string]time.Time{}}
	seedMarks(t, m.marks)
	m.live = map[string]bool{"a": true}
	m.chatStatus = map[string]sessions.SessionStat{"a": {Status: "waiting"}}
	m.sortList()
	sel := func(id string) {
		for i, it := range m.filtered {
			if it.conv.SessionID == id {
				m.cursor = i
			}
		}
	}
	sel("c")
	m, _ = chord(m, "p")
	sel("b")
	m, _ = chord(m, "p")
	v := listView(m)
	ic, ib, ia := strings.Index(v, "session c"), strings.Index(v, "session b"), strings.Index(v, "session a")
	if !strings.Contains(v, "pinned 2") || !(ic < ib && ib < ia) {
		t.Errorf("pinned first in pin order, even above a session waiting on you:\n%s", v)
	}
	if m.filtered[m.cursor].conv.SessionID != "b" {
		t.Error("pinning keeps the cursor on the session")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyUp, Alt: true})
	if v := strip2(m.View()); strings.Index(v, "session b") > strings.Index(v, "session c") {
		t.Errorf("alt+up moves it above:\n%s", v)
	}
	if got := loadMarks().Pinned; len(got) != 2 || got[0] != "b" {
		t.Errorf("order saved: %v", got)
	}
	m, _ = chord(m, "p")
	if v := strip2(m.View()); !strings.Contains(v, "pinned 1") {
		t.Errorf("again unpins:\n%s", v)
	}
}

// A sessions.json from a ccs that had snooze still loads: its snoozed and
// settled entries are ignored, the rest is kept, and the next save drops
// them. Such a session lists with the rest, with no section of its own.
func TestOldMarksWithSnoozeLoad(t *testing.T) {
	isolateMarks(t)
	now := time.Now().UTC()
	old := `{"since":"2026-01-01T00:00:00Z","seen":{"s":"` + now.Format(time.RFC3339) + `"},"pinned":["p"],` +
		`"snoozed":{"s":"` + now.Add(time.Hour).Format(time.RFC3339) + `"},"settled":{"o":"` + now.Format(time.RFC3339) + `"}}`
	if err := os.WriteFile(state.MarksPath, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(state.MarksPath) })
	marks := loadMarks()
	if len(marks.Pinned) != 1 || marks.Pinned[0] != "p" || marks.Seen["s"].IsZero() || !marks.Since.Equal(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("the rest of the marks load: %+v", marks)
	}
	marks.save()
	data, err := os.ReadFile(state.MarksPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "snoozed") || strings.Contains(string(data), "settled") || !strings.Contains(string(data), `"pinned":["p"]`) {
		t.Errorf("the next save drops snoozed and settled, keeping the pins: %s", data)
	}

	convs := []transcript.Conversation{
		{SessionID: "s", Title: "sleepy", LastTimestamp: now.Format(time.RFC3339), Messages: []transcript.Message{{Role: "user", Text: "x"}}},
		{SessionID: "o", Title: "other", LastTimestamp: now.Format(time.RFC3339), Messages: []transcript.Message{{Role: "user", Text: "x"}}},
	}
	os.WriteFile(state.MarksPath, []byte(old), 0o600)
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 140, 30
	m.marks = loadMarks()
	m.sortList()
	if v := listView(m); strings.Contains(v, "snoozed") || strings.Contains(v, "settled") || !strings.Contains(v, "sleepy") || !strings.Contains(v, "other") {
		t.Errorf("no snoozed or settled section:\n%s", v)
	}
}

func TestEmptySearchShortcuts(t *testing.T) {
	for _, orch := range []string{"", "o"} {
		for _, screen := range []string{"main", "prs", "needs", "palette", "help"} {
			t.Run(screen+"-"+orch, func(t *testing.T) {
				m := listModel(t)
				m.orchID = orch
				switch screen {
				case "prs":
					m.openPRScreen()
				case "needs":
					m.openNeeds()
				}
				m.textInput.SetValue("/refunds")
				m.updateFilter()
				if len(m.filtered) != 0 || m.orchListed() != (orch != "") {
					t.Fatal("expected no matches and unchanged orchestrator presence")
				}
				switch screen {
				case "palette":
					m, _ = chordT(m, "f")
					if !m.paletteOpen {
						t.Fatal("palette did not open")
					}
				case "help":
					// With a search typed, ? is search text. Exercise help already open.
					m.helpOpen = true
				}
				if m.View() == "" {
					t.Fatal("empty terminal view")
				}
				s := m.webSnapshot(webSnapReq{force: true, topCols: 150, listCols: 42, paneCols: 107, rows: 36})
				if s == nil || len(s.keys) == 0 {
					t.Fatal("missing browser shortcuts")
				}
				if m.pinHelp() != "" {
					t.Fatal("pin label without a session")
				}
				for _, pair := range m.shortcuts() {
					if pair[0] == "^X P" {
						t.Error("pin offered without a session")
					}
				}
			})
		}
	}
}

func TestMovePinSkipsGapsInTheList(t *testing.T) {
	var convs []transcript.Conversation
	for _, id := range []string{"one", "two", "three"} {
		convs = append(convs, transcript.Conversation{SessionID: id, Title: id, LastTimestamp: time.Now().UTC().Format(time.RFC3339), Messages: []transcript.Message{{Role: "user", Text: id}}})
	}
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 120, 30
	m.marks = &sessionMarks{Pinned: []string{"gone", "one", "missing", "two", "unloaded"}}
	seedMarks(t, m.marks)
	m.sortList()
	m.stayOn("two")
	check := func(want, first string) {
		t.Helper()
		if got := strings.Join(loadMarks().Pinned, ","); got != want || m.filtered[0].conv.SessionID != first || m.selectedSession() != "two" {
			t.Errorf("saved %q, first %q, selected %q", got, m.filtered[0].conv.SessionID, m.selectedSession())
		}
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyUp, Alt: true})
	check("gone,two,missing,one,unloaded", "two")
	if m.pinBeside(-1) >= 0 {
		t.Error("help offers a hidden pin before the first")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyUp, Alt: true})
	check("gone,two,missing,one,unloaded", "two")
	if !strings.Contains(m.noteMsg, "no pinned session above") {
		t.Errorf("misleading result at the top: %q", m.noteMsg)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown, Alt: true})
	check("gone,one,missing,two,unloaded", "one")
	if m.pinBeside(1) >= 0 {
		t.Error("help offers a hidden pin after the last")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlZ})
	check("gone,two,missing,one,unloaded", "two")
}

// A pin another process moved (ccs switch) shows without a key pressed here.
func TestPinsMovedElsewhereShow(t *testing.T) {
	path, was := filepath.Join(t.TempDir(), "sessions.json"), state.MarksPath
	state.MarksPath = path
	t.Cleanup(func() { state.MarksPath = was })
	os.WriteFile(path, []byte(`{"since":"2026-01-02T03:04:05Z","pinned":["o"]}`), 0o600)
	m := listModel(t)
	m.marks = loadMarks()
	m.reloadPins()
	sig := m.driftSig()
	if ok, err := state.MovePin("o", "u"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	os.Chtimes(path, time.Now(), time.Now().Add(time.Second))
	m.reloadPins()
	if m.pinIndex("u") != 0 || m.pinIndex("o") != -1 {
		t.Errorf("the pin moved: %v", m.marks.Pinned)
	}
	if m.driftSig() == sig {
		t.Error("the list isn't sorted and drawn again")
	}
}
