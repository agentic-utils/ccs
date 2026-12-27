package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/transcript"
)

func historyModel(t *testing.T) model {
	t.Helper()
	now := time.Now().UTC()
	var convs []transcript.Conversation
	for i, id := range []string{"a", "b", "c", "d"} {
		convs = append(convs, transcript.Conversation{SessionID: id, Title: "session " + id, LastTimestamp: now.Add(time.Duration(-i) * time.Hour).Format(time.RFC3339), Messages: []transcript.Message{{Role: "user", Text: id}}})
	}
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 140, 30
	m.marks = &sessionMarks{Since: now, Seen: map[string]time.Time{}}
	seedMarks(t, m.marks)
	m.sortList()
	return m
}

// jump selects id as Tab, a link or auto-select would, then lets Update see it.
func jump(m model, id string) model {
	m.selectSession(id)
	res, _ := m.Update(tea.FocusMsg{})
	return res.(model)
}

var (
	altLeft  = tea.KeyMsg{Type: tea.KeyLeft, Alt: true}
	altRight = tea.KeyMsg{Type: tea.KeyRight, Alt: true}
)

func TestHistoryBackAndForward(t *testing.T) {
	m := historyModel(t)
	m = jump(m, "a")
	m = jump(m, "c")
	if m.selectedSession() != "c" {
		t.Fatalf("jumped to c, got %q", m.selectedSession())
	}
	m, _ = key(m, altLeft)
	if m.selectedSession() != "a" {
		t.Errorf("Alt+← goes back to the session before the jump, got %q", m.selectedSession())
	}
	m, _ = key(m, altRight)
	if m.selectedSession() != "c" {
		t.Errorf("Alt+→ goes forward again, got %q", m.selectedSession())
	}
	m, _ = key(m, altRight)
	if m.selectedSession() != "c" || !strings.Contains(m.noteMsg, "nothing to go forward") {
		t.Errorf("at the newest, forward says so: %q, %q", m.selectedSession(), m.noteMsg)
	}
}

func TestHistoryArrowRunIsOneEntry(t *testing.T) {
	m := historyModel(t)
	m = jump(m, "a")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	rested := m.selectedSession()
	if rested == "a" {
		t.Fatal("the arrows didn't move the selection")
	}
	if n := len(m.hist.entries); n != 2 {
		t.Errorf("a run of arrows is one entry: %d entries %+v", n, m.hist.entries)
	}
	m, _ = key(m, altLeft)
	if m.selectedSession() != "a" {
		t.Errorf("back skips the whole run, got %q", m.selectedSession())
	}
}

func TestHistoryKeysMoveByWordWithText(t *testing.T) {
	m := historyModel(t)
	m = jump(m, "a")
	m = jump(m, "c")
	m.textInput.SetValue("session c")
	m.updateFilter()
	m, _ = key(m, altLeft)
	if m.textInput.Value() != "session c" || m.selectedSession() != "c" {
		t.Errorf("with text typed, Alt+← is a word move, not back: %q on %q", m.textInput.Value(), m.selectedSession())
	}
}

// ^Z undoes a pin: the note says what happened and how to undo it, the
// undo is saved, the cursor stays, and there's one level only.
func TestUndoPin(t *testing.T) {
	m := historyModel(t)
	m = jump(m, "b")
	m, _ = chord(m, "p")
	if p := m.marks.Pinned; len(p) != 1 || p[0] != "b" {
		t.Fatalf("not pinned: %v", p)
	}
	if !strings.Contains(m.noteMsg, "pinned it") || !strings.Contains(m.noteMsg, "^Z undo") {
		t.Errorf("the note says what happened and how to undo it: %q", m.noteMsg)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlZ})
	if len(m.marks.Pinned) != 0 || !strings.Contains(m.noteMsg, "undid: pinned it") {
		t.Errorf("^Z unpins it: %v %q", m.marks.Pinned, m.noteMsg)
	}
	if got := loadMarks(); len(got.Pinned) != 0 {
		t.Errorf("the undo is saved: %v", got.Pinned)
	}
	if m.selectedSession() != "b" {
		t.Errorf("the cursor stays on it, got %q", m.selectedSession())
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlZ})
	if !strings.Contains(m.noteMsg, "nothing to undo") {
		t.Errorf("nothing before it: %q", m.noteMsg)
	}
}

// ^X Z put a session away before snooze went: now it's an unknown chord and
// changes nothing, so ^Z has nothing to undo after it.
func TestCtrlXZDoesNothing(t *testing.T) {
	m := historyModel(t)
	m = jump(m, "b")
	order := func(m model) (ids []string) {
		for _, it := range m.filtered {
			ids = append(ids, it.conv.SessionID)
		}
		return ids
	}
	before := order(m)
	m, _ = chord(m, "z")
	if got := order(m); strings.Join(got, ",") != strings.Join(before, ",") || m.selectedSession() != "b" {
		t.Errorf("^X Z moved nothing: %v, was %v, on %q", got, before, m.selectedSession())
	}
	if m.popupOpen() || len(m.marks.Pinned) != 0 {
		t.Errorf("no picker opens and no mark changes: popup %v pins %v", m.popupOpen(), m.marks.Pinned)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlZ})
	if !strings.Contains(m.noteMsg, "nothing to undo") {
		t.Errorf("nothing to undo after ^X Z: %q", m.noteMsg)
	}
}

func TestUndoPinRestoresOrder(t *testing.T) {
	m := historyModel(t)
	m = jump(m, "c")
	m, _ = chord(m, "p")
	m = jump(m, "a")
	m, _ = chord(m, "p")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyUp, Alt: true})
	if p := m.marks.Pinned; len(p) != 2 || p[0] != "a" {
		t.Fatalf("alt+up moved a first: %v", p)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlZ})
	if p := m.marks.Pinned; len(p) != 2 || p[0] != "c" || p[1] != "a" {
		t.Errorf("^Z puts the pin order back exactly: %v", p)
	}
}

func TestUndoAfterTheWindowDoesNothing(t *testing.T) {
	m := historyModel(t)
	m = jump(m, "b")
	m, _ = chord(m, "p")
	if len(m.marks.Pinned) != 1 {
		t.Fatal("not pinned")
	}
	m.expireUndos(time.Now())
	if len(m.undos) != 1 {
		t.Fatal("within the window it can be undone")
	}
	m.expireUndos(time.Now().Add(undoWindow + time.Second))
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlZ})
	if len(m.marks.Pinned) != 1 {
		t.Error("past the window, ^Z changes nothing")
	}
	if !strings.Contains(m.noteMsg, "nothing to undo") {
		t.Errorf("and says so: %q", m.noteMsg)
	}
}
