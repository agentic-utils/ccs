package tui

import (
	"os"
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// fatten adds a rewind snapshot to a transcript, which shrinking drops.
func fatten(t *testing.T, path string) int64 {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(`{"type":"file-history-snapshot","snapshot":{"data":"` + strings.Repeat("x", 4000) + `"}}` + "\n")
	f.Close()
	info, _ := os.Stat(path)
	return info.Size()
}

func size(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return -1
	}
	return info.Size()
}

func TestShrinkAtOnceAndUndo(t *testing.T) {
	m, paths := binModel(t, "alpha", "beta")
	was := fatten(t, paths["alpha"])
	m = jump(m, "alpha")
	m, cmd := chord(m, "x")
	if m.prompting() || !strings.Contains(m.noteMsg, "shrinking") || !strings.Contains(m.undoHint(), "shrinking") {
		t.Errorf("it starts at once, and ^Z is about it already: %q, %q", m.noteMsg, m.undoHint())
	}
	if m2, again := chord(m, "x"); again != nil || !strings.Contains(m2.noteMsg, "still") {
		t.Error("a second press starts no second one")
	}
	if m2, _ := chord(m, "d"); !exists(paths["alpha"]) || !strings.Contains(m2.errorMsg, "being shrunk") {
		t.Errorf("nor can it be deleted meanwhile: %q", m2.errorMsg)
	}
	m = jump(m, "beta") // it sticks to the one it was pressed on
	m = runCmd(t, m, cmd)
	i, _ := m.itemAt("alpha")
	if now := size(paths["alpha"]); now >= was || m.items[i].conv.Size != now {
		t.Errorf("%d bytes, was %d, listed as %d", now, was, m.items[i].conv.Size)
	}
	if !strings.Contains(m.noteMsg, `shrunk "about alpha"`) || !strings.Contains(m.undoHint(), "shrunk") {
		t.Errorf("note %q, undo %q", m.noteMsg, m.undoHint())
	}

	m, cmd = ctrlZ(m)
	m = runCmd(t, m, cmd)
	i, _ = m.itemAt("alpha")
	if size(paths["alpha"]) != was || m.items[i].conv.Size != was || !strings.Contains(m.noteMsg, "original back") {
		t.Errorf("the original is back: %d bytes, was %d; %q", size(paths["alpha"]), was, m.noteMsg)
	}
}

func TestShrinkWithNothingToDrop(t *testing.T) {
	m, _ := binModel(t, "alpha")
	m, cmd := chord(m, "x")
	m = runCmd(t, m, cmd)
	if len(m.undos) != 0 || m.errorMsg != m.noteMsg || !strings.Contains(m.noteMsg, "as small as it gets") {
		t.Errorf("note %q, error %q", m.noteMsg, m.errorMsg)
	}
}

// ^Z while it is still going takes back that, never the change before it.
func TestUndoPressedBeforeItIsDone(t *testing.T) {
	m, paths := binModel(t, "alpha", "beta", "gamma")
	m = jump(m, "gamma")
	m, _ = chord(m, "d")
	was := fatten(t, paths["alpha"])
	m = jump(m, "alpha")
	m, shrink := chord(m, "x")
	m, cmd := ctrlZ(m)
	if cmd != nil || exists(paths["gamma"]) || !strings.Contains(m.noteMsg, "as soon as") {
		t.Errorf("it waits for the shrink: %q", m.noteMsg)
	}
	if h := m.undoHint(); !strings.Contains(h, "gamma") {
		t.Errorf("another ^Z would be the change before: %q", h)
	}
	res, restore := m.Update(shrink())
	m = runCmd(t, res.(model), restore)
	if size(paths["alpha"]) != was || !strings.Contains(m.noteMsg, "original back") || len(m.undos) != 1 {
		t.Errorf("then it's undone by itself: %d bytes, was %d; %q", size(paths["alpha"]), was, m.noteMsg)
	}
}

// When a failure takes itself off the list, a ^Z meant for it undoes nothing.
func TestUndoJustAfterAFailureOnlySays(t *testing.T) {
	m, paths := binModel(t, "alpha", "beta")
	m = jump(m, "beta")
	m, _ = chord(m, "d")
	m, shrink := chord(m, "x") // alpha has nothing to drop
	m = runCmd(t, m, shrink)
	m, cmd := ctrlZ(m)
	if cmd != nil || exists(paths["beta"]) || !strings.Contains(m.noteMsg, "beta") {
		t.Errorf("it only names what it would undo: %q", m.noteMsg)
	}
	m.undoMoved = m.undoMoved.Add(-undoSettle)
	m, cmd = ctrlZ(m)
	runCmd(t, m, cmd)
	if !exists(paths["beta"]) {
		t.Error("then it does")
	}
}

func TestShrinkAndUndoRecheckNewWriter(t *testing.T) {
	for _, mode := range []string{"shrink", "restore"} {
		t.Run(mode, func(t *testing.T) {
			old := proc.PsAll
			t.Cleanup(func() { proc.PsAll = old })
			proc.PsAll = func() (string, error) { return "", nil }
			m, paths := binModel(t, "alpha", "beta")
			p := paths["alpha"]
			fatten(t, p)
			m = jump(m, "alpha")
			m, cmd := chord(m, "x")
			if mode == "restore" {
				m = runCmd(t, m, cmd)
				m, cmd = ctrlZ(m)
			}
			before, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			proc.PsAll = func() (string, error) { return "9123 ttys012 claude --resume alpha\n", nil }
			m = runCmd(t, m, cmd)
			after, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			if !os.SameFile(before, after) || !strings.Contains(strings.ToLower(m.errorMsg), "open") {
				t.Errorf("replaced file or no refusal: %s", m.errorMsg)
			}
			if _, err := f.WriteString("final reply\n"); err != nil {
				t.Fatal(err)
			}
			data, _ := os.ReadFile(p)
			if !strings.HasSuffix(string(data), "final reply\n") {
				t.Error("new writer's reply lost")
			}
			n := 0
			if mode == "restore" {
				n = 1
			}
			if entries, err := transcript.Bin(); err != nil || len(entries) != n {
				t.Errorf("retained %d originals want %d, err=%v", len(entries), n, err)
			}
		})
	}
}
