package tui

import (
	tea "github.com/charmbracelet/bubbletea"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

func isolateMarks(t *testing.T) {
	t.Helper()
	old := state.MarksPath
	// Launch parents and other test records are relative to the marks directory.
	f, err := os.CreateTemp(filepath.Dir(old), "marks-*.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	state.MarksPath = f.Name()
	t.Cleanup(func() { state.MarksPath = old; os.Remove(f.Name()); os.Remove(f.Name() + ".lock") })
}

func seedMarks(t *testing.T, s *sessionMarks) {
	t.Helper()
	isolateMarks(t)
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
}

func markWindows(t *testing.T, pins ...string) (model, model) {
	t.Helper()
	a, b := historyModel(t), historyModel(t)
	a.marks.Pinned = pins
	seedMarks(t, a.marks)
	a.marks, b.marks = loadMarks(), loadMarks()
	a.sortList()
	b.sortList()
	return a, b
}

func checkPins(t *testing.T, want ...string) {
	t.Helper()
	if got := loadMarks().Pinned; !slices.Equal(got, want) {
		t.Fatalf("saved pins %v, want %v", got, want)
	}
}

func TestMarksAcrossWindows(t *testing.T) {
	a, b := markWindows(t)
	a.selectSession("a")
	a.togglePin()
	a.markSeen("a")
	b.markSeen("b")
	checkPins(t, "a")
	b.selectSession("b")
	b.togglePin()
	checkPins(t, "a", "b")
	a.undoKey()
	checkPins(t, "b")
	marks := loadMarks()
	if marks.Seen["a"].IsZero() || marks.Seen["b"].IsZero() || !marks.Since.Equal(a.marks.Since) {
		t.Fatalf("lost read times: %+v", marks)
	}
	// An old copy has a and b pinned. Reading c cannot bring a back.
	b.markSeen("c")
	checkPins(t, "b")
}

func TestStalePinIntentDoesNotToggleAnotherWindowsChange(t *testing.T) {
	for _, pinned := range []bool{true, false} {
		a, b := markWindows(t)
		if pinned {
			a, b = markWindows(t, "a")
		}
		a.selectSession("a")
		b.selectSession("a")
		a.togglePin()
		b.togglePin()
		if b.undoNext() != -1 {
			t.Error("second window claimed the first window's edit")
		}
		if pinned {
			checkPins(t)
		} else {
			checkPins(t, "a")
		}
	}
}

func TestPinMoveAndUndoKeepOtherEdits(t *testing.T) {
	a, b := markWindows(t, "a", "hidden", "b")
	b.selectSession("c")
	b.togglePin()
	a.selectSession("a")
	a.movePin(1)
	checkPins(t, "b", "hidden", "a", "c")
	b.selectSession("d")
	b.togglePin()
	a.undoKey()
	checkPins(t, "a", "hidden", "b", "c", "d")
}

func TestPinMoveDoesNotBringBackAnUnpinnedSession(t *testing.T) {
	a, b := markWindows(t, "a", "b", "c")
	a.selectSession("b")
	a.togglePin()
	b.selectSession("a")
	b.movePin(1)
	checkPins(t, "a", "c")
	if b.undoNext() != -1 || !slices.Equal(b.marks.Pinned, []string{"a", "c"}) {
		t.Fatalf("stale move: %v %q", b.marks.Pinned, b.undoHint())
	}
	b.selectSession("d")
	b.togglePin()
	a.undoKey()
	checkPins(t, "a", "b", "c", "d")
}

func TestMarksKeepMostRecentReadTime(t *testing.T) {
	a, b := markWindows(t)
	later := time.Now().UTC().Add(time.Minute)
	a.marks.Seen["a"] = later
	a.marks.save()
	b.markSeen("a")
	if got := loadMarks().Seen["a"]; !got.Equal(later) {
		t.Errorf("read time went backwards %v", got)
	}
}

func TestMarksDoNotClaimFailedPin(t *testing.T) {
	a, _ := markWindows(t)
	if err := os.Mkdir(state.MarksPath+".lock", 0700); err != nil {
		t.Fatal(err)
	}
	a.selectSession("a")
	a.togglePin()
	if a.errorMsg == "" || a.undoNext() != -1 || a.pinIndex("a") >= 0 {
		t.Fatalf("failed pin shown as saved: %q %q", a.errorMsg, a.undoHint())
	}
	checkPins(t)
}

func TestPinMoveUndoRespectsAnotherMove(t *testing.T) {
	a, b := markWindows(t, "a", "b", "c")
	a.selectSession("b")
	a.movePin(-1)
	b.marks = loadMarks()
	b.sortList()
	b.selectSession("c")
	b.movePin(-1)
	checkPins(t, "b", "c", "a")
	a.undoKey()
	checkPins(t, "b", "c", "a")
}

func TestMarksReadingRefreshesChangedPinOrder(t *testing.T) {
	a, b := markWindows(t, "a", "b", "c")
	b.live = map[string]bool{"a": true, "b": true, "c": true}
	b.sortList()
	b.selectSession("a")
	b.viewing = "a"
	a.selectSession("b")
	a.movePin(-1)
	b, _ = key(b, tea.KeyMsg{Type: tea.KeyDown})
	if b.selectedSession() != "b" || b.filtered[0].conv.SessionID != "b" || b.pinBeside(-1) != -1 {
		t.Fatalf("cursor %d, first %s, pins %v", b.cursor, b.filtered[0].conv.SessionID, b.marks.Pinned)
	}
	b.movePin(1)
	checkPins(t, "a", "b", "c")
}

func TestMarksUndoSurvivesFailedWrite(t *testing.T) {
	a, _ := markWindows(t)
	a.selectSession("a")
	a.togglePin()
	lock := state.MarksPath + ".lock"
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(lock, 0700); err != nil {
		t.Fatal(err)
	}
	a.undoKey()
	checkPins(t, "a")
	if a.undoNext() < 0 {
		t.Fatal("lost undo after failed write")
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	a.undoKey()
	checkPins(t)
}

func TestMarksSimultaneousWrites(t *testing.T) {
	a, b := markWindows(t)
	gate := make(chan struct{})
	done := make(chan bool, 2)
	for i, m := range []*model{&a, &b} {
		go func() {
			<-gate
			id := []string{"a", "b"}[i]
			m.markSeen(id)
			m.selectSession(id)
			m.togglePin()
			done <- true
		}()
	}
	close(gate)
	<-done
	<-done
	s := loadMarks()
	if len(s.Seen) != 2 || !slices.Contains(s.Pinned, "a") || !slices.Contains(s.Pinned, "b") {
		t.Fatalf("concurrent writers: %+v", s)
	}
}
