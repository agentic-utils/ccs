package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/state"
)

// useCrashLog points the logs at a temp folder for one test.
func useCrashLog(t *testing.T) {
	t.Helper()
	old := state.UpdateLogPath
	state.UpdateLogPath = filepath.Join(t.TempDir(), "update.log")
	t.Cleanup(func() { state.UpdateLogPath = old })
}

// panics runs f and returns what it panicked with.
func panics(f func()) (r any) {
	defer func() { r = recover() }()
	f()
	return nil
}

func TestGuardedCommandRecordsAndPanicsAgain(t *testing.T) {
	useCrashLog(t)
	inner := func() tea.Msg { panic("inner command failed") }
	batch := guardCmd(tea.Batch(func() tea.Msg { return nil }, inner))
	msg := batch()
	cmds, ok := msg.(tea.BatchMsg)
	if !ok || len(cmds) != 2 {
		t.Fatalf("a batch should stay a batch: %#v", msg)
	}
	if r := panics(func() { cmds[1]() }); r != "inner command failed" {
		t.Errorf("the panic should go on to bubbletea, got %v", r)
	}
	data, _ := os.ReadFile(state.CrashLogPath())
	for _, want := range []string{" crash · ", "panic in a TUI command: inner command failed", "TestGuardedCommandRecordsAndPanicsAgain"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("crash.log lacks %q:\n%s", want, data)
		}
	}
	if guardCmd(nil) != nil {
		t.Error("no command stays no command")
	}
	seq := guardCmd(tea.Sequence(inner, inner))()
	if r := panics(func() { guardMsg(seq) }); r != nil {
		t.Errorf("guarding a sequence runs nothing: %v", r)
	}
}

func TestGuardedModelUnwraps(t *testing.T) {
	m := initialModel(nil, "", nil)
	next, _ := guarded{m}.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	if _, ok := next.(guarded); !ok {
		t.Fatalf("Update should keep the guard: %T", next)
	}
	if _, ok := unguard(next).(model); !ok {
		t.Errorf("unguard should give the model back: %T", unguard(next))
	}
}

func TestCrashNoteShownOnce(t *testing.T) {
	useCrashLog(t)
	if n := unseenCrashNote(); n != "" {
		t.Fatalf("no crash, no note: %q", n)
	}
	state.RecordPanic("crash", "the TUI's Update", "bad", []byte("stack\n"))
	m := initialModel(nil, "", nil)
	m.width, m.height = 400, 30
	m.crashNote = unseenCrashNote()
	if !strings.Contains(m.crashNote, state.CrashLogPath()) {
		t.Fatalf("the note should name the file: %q", m.crashNote)
	}
	if view := strip2(m.View()); !strings.Contains(view, "ccs crashed") {
		t.Errorf("the header should say so:\n%s", view)
	}
	if n := unseenCrashNote(); n != "" {
		t.Errorf("the next start shouldn't say it again: %q", n)
	}
}
