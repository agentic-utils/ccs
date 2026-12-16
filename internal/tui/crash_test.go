package tui

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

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

// resetQuitState clears what one run of the program records, for one test.
func resetQuitState(t *testing.T) {
	t.Helper()
	reset := func() {
		tuiPanicRecorded.Store(false)
		quitTrigger.Lock()
		quitTrigger.why = ""
		quitTrigger.Unlock()
	}
	reset()
	t.Cleanup(reset)
}

type boomMsg struct{}

// panicky panics in Update (or, with inCmd, in a command), guarded as
// guarded guards the TUI or, without guard, somewhere no guard is: where
// bubbletea's own code would panic.
type panicky struct{ guard, inCmd bool }

func (p panicky) Init() tea.Cmd {
	if p.inCmd {
		return func() tea.Msg { panic("boom in a command") }
	}
	return func() tea.Msg { return boomMsg{} }
}

func (p panicky) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if _, ok := msg.(boomMsg); ok {
		if p.guard {
			defer recordTUIPanic("a test's Update")
		}
		panic("boom in update")
	}
	return p, nil
}

func (panicky) View() string { return "" }

// runProgram runs m as the TUI runs its model, with no terminal, and
// returns Run's error.
func runProgram(t *testing.T, m tea.Model) error {
	t.Helper()
	p := tea.NewProgram(m, tea.WithInput(nil), tea.WithOutput(io.Discard), tea.WithoutSignalHandler())
	done := make(chan error, 1)
	go func() { _, err := p.Run(); done <- err }()
	select {
	case err := <-done:
		return err
	case <-time.After(20 * time.Second):
		p.Kill()
		t.Fatal("the program never stopped")
		return nil
	}
}

func crashEntries(t *testing.T) (string, int) {
	t.Helper()
	data, _ := os.ReadFile(state.CrashLogPath())
	return string(data), strings.Count(string(data), " crash · ")
}

func TestPanicBubbleteaCatchesOutsideGuardsLandsInCrashLog(t *testing.T) {
	for _, inCmd := range []bool{false, true} {
		useCrashLog(t)
		resetQuitState(t)
		err := runProgram(t, panicky{inCmd: inCmd})
		if !errors.Is(err, tea.ErrProgramPanic) {
			t.Fatalf("bubbletea should report the panic (in a command: %v): %v", inCmd, err)
		}
		recordUncaughtPanic(err)
		data, n := crashEntries(t)
		if n != 1 || !strings.Contains(data, "panic in bubbletea, outside ccs's guards") {
			t.Errorf("one crash entry expected (in a command: %v), got %d:\n%s", inCmd, n, data)
		}
		if got := quitReason(err, model{}, nil); !strings.Contains(got, "a panic") {
			t.Errorf("the quit reason should say panic: %q", got)
		}
	}
}

func TestGuardedPanicIsRecordedOnce(t *testing.T) {
	useCrashLog(t)
	resetQuitState(t)
	err := runProgram(t, panicky{guard: true})
	if !errors.Is(err, tea.ErrProgramPanic) {
		t.Fatalf("bubbletea should report the panic: %v", err)
	}
	recordUncaughtPanic(err)
	data, n := crashEntries(t)
	if n != 1 || !strings.Contains(data, "panic in a test's Update: boom in update") {
		t.Errorf("the guard's entry alone expected, got %d:\n%s", n, data)
	}
	recordUncaughtPanic(nil)
	recordUncaughtPanic(errors.New("not a panic"))
	if _, n := crashEntries(t); n != 1 {
		t.Error("no panic, no entry")
	}
}

func TestQuitReason(t *testing.T) {
	resetQuitState(t)
	if got := quitReason(nil, model{}, syscall.SIGTERM); got != "SIGTERM" {
		t.Errorf("a SIGTERM quit no Update saw: %q", got)
	}
	if got := quitReason(tea.ErrInterrupted, model{}, nil); !strings.Contains(got, "SIGINT") {
		t.Errorf("interrupted: %q", got)
	}
	if got := quitReason(errors.New("tty gone"), model{}, nil); got != "an error: tty gone" {
		t.Errorf("an error: %q", got)
	}
	if got := quitReason(nil, model{restart: "/bin/ccs"}, nil); got != "restarting into an update" {
		t.Errorf("an update: %q", got)
	}
	if got := quitReason(nil, model{}, nil); !strings.Contains(got, "didn't see") {
		t.Errorf("nothing known: %q", got)
	}
	// A quit Update returned for ^C, inside a batch as bubbletea runs it.
	cmd := guardCmdAs(tea.Batch(func() tea.Msg { return nil }, tea.Quit), describeMsg(tea.KeyMsg{Type: tea.KeyCtrlC}))
	for _, c := range cmd().(tea.BatchMsg) {
		c()
	}
	if got := quitReason(nil, model{}, syscall.SIGTERM); got != "quit after key ctrl+c" {
		t.Errorf("the key that quit: %q", got)
	}
	if got := describeMsg(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("secret")}); strings.Contains(got, "secret") {
		t.Errorf("typed text never reaches the log: %q", got)
	}
}
