package tui

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"syscall"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/state"
)

// Panics in the TUI. bubbletea recovers a panic in Init, Update, View or a
// command, restores the terminal (leaves the alternate screen and mouse
// mode) and prints it, so the runtime never sees it and the crash log
// (state.InstallCrashLog) would miss it. guarded records each in crash.log
// and panics again, so bubbletea still restores the terminal and prints it
// on screen as before. A panic in a goroutine ccs starts itself, outside
// bubbletea, kills the process with the terminal as it was; the runtime's
// crash output still reaches crash.log.

// guarded is the model bubbletea runs.
type guarded struct{ model }

// tuiPanicRecorded says a guard has put this run's panic in crash.log, so
// recordUncaughtPanic doesn't add a second entry for it.
var tuiPanicRecorded atomic.Bool

// recordTUIPanic, deferred, records a panic in crash.log and panics again.
func recordTUIPanic(where string) {
	if r := recover(); r != nil {
		state.RecordPanic("crash", where, r, debug.Stack())
		tuiPanicRecorded.Store(true)
		panic(r)
	}
}

// recordUncaughtPanic, after the program ends, records a panic bubbletea
// caught that no guard saw: one in bubbletea's own code (its event loop,
// renderer or message handling) or anywhere else outside Init, Update,
// View and the commands guardCmd wraps. bubbletea printed its stack to the
// terminal and hands back only ErrProgramPanic, so the entry says where to
// look rather than holding the stack.
func recordUncaughtPanic(err error) {
	if !errors.Is(err, tea.ErrProgramPanic) || tuiPanicRecorded.Load() {
		return
	}
	state.RecordPanic("crash", "bubbletea, outside ccs's guards", "bubbletea caught a panic", []byte("no stack: bubbletea printed it to the terminal as it restored it\n"))
	tuiPanicRecorded.Store(true)
}

// quitTrigger is what made the program quit, as quitVia last saw it: the
// message whose Update returned a command that quit ("key ctrl+c").
var quitTrigger struct {
	sync.Mutex
	why string
}

// quitVia notes why the program is quitting, the first time only.
func quitVia(why string) {
	quitTrigger.Lock()
	defer quitTrigger.Unlock()
	if quitTrigger.why == "" {
		quitTrigger.why = why
	}
}

func quitWhy() string {
	quitTrigger.Lock()
	defer quitTrigger.Unlock()
	return quitTrigger.why
}

// describeMsg names a message for the activity log: a key by its name, a
// mouse event as such, anything else by its type. Never its text.
func describeMsg(msg tea.Msg) string {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		if msg.Type == tea.KeyRunes {
			return "a typed key" // a letter the user typed: not logged
		}
		return "key " + msg.String()
	case tea.MouseMsg:
		return "a mouse event"
	case nil:
		return "nothing"
	}
	return fmt.Sprintf("%T", msg)
}

// quitReason says why the TUI stopped, for the activity log: err is what
// Run returned, sig the last SIGINT or SIGTERM seen while it ran (nil if
// none; bubbletea turns SIGTERM into a quit that no Update sees).
func quitReason(err error, final model, sig os.Signal) string {
	switch {
	case errors.Is(err, tea.ErrProgramPanic):
		return "a panic (see " + state.CrashLogPath() + ")"
	case errors.Is(err, tea.ErrInterrupted):
		return "interrupted (SIGINT)"
	case err != nil:
		return "an error: " + err.Error()
	case final.restart != "":
		return "restarting into an update"
	}
	why := quitWhy()
	switch {
	case why != "":
		return "quit after " + why
	case sig == syscall.SIGTERM:
		return "SIGTERM"
	case sig != nil:
		return sig.String()
	}
	return "it quit for a reason ccs didn't see"
}

func (g guarded) Init() tea.Cmd {
	defer recordTUIPanic("the TUI's Init")
	return guardCmd(g.model.Init())
}

func (g guarded) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	defer recordTUIPanic("the TUI's Update")
	next, cmd := g.model.Update(msg)
	if m, ok := next.(model); ok {
		next = guarded{m}
	}
	if cmd == nil {
		return next, nil
	}
	return next, guardCmdAs(cmd, describeMsg(msg))
}

func (g guarded) View() string {
	defer recordTUIPanic("the TUI's View")
	return g.model.View()
}

// unguard is the model inside what bubbletea handed back.
func unguard(m tea.Model) tea.Model {
	if g, ok := m.(guarded); ok {
		return g.model
	}
	return m
}

var cmdType = reflect.TypeOf(tea.Cmd(nil))

// guardCmd records a panic in cmd as recordTUIPanic does, and guards the
// commands of a batch or sequence it returns, which bubbletea runs after.
func guardCmd(cmd tea.Cmd) tea.Cmd { return guardCmdAs(cmd, "") }

// guardCmdAs is guardCmd for a command Update returned for the message
// from: a quit it yields (tea.Quit, alone or in a batch) is noted as from's.
func guardCmdAs(cmd tea.Cmd, from string) tea.Cmd {
	if cmd == nil {
		return nil
	}
	return func() tea.Msg {
		defer recordTUIPanic("a TUI command")
		msg := cmd()
		if _, ok := msg.(tea.QuitMsg); ok && from != "" {
			quitVia(from)
		}
		return guardMsgAs(msg, from)
	}
}

// guardMsg guards the commands in a tea.BatchMsg or tea.Sequence's message
// (unexported, so found by its kind: a slice of tea.Cmd), keeping its type.
func guardMsg(msg tea.Msg) tea.Msg { return guardMsgAs(msg, "") }

func guardMsgAs(msg tea.Msg, from string) tea.Msg {
	v := reflect.ValueOf(msg)
	if !v.IsValid() || v.Kind() != reflect.Slice || v.Type().Elem() != cmdType {
		return msg
	}
	out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
	for i := range v.Len() {
		c, _ := v.Index(i).Interface().(tea.Cmd)
		out.Index(i).Set(reflect.ValueOf(guardCmdAs(c, from)).Convert(cmdType))
	}
	return out.Interface()
}

// unseenCrashNote is the header's note when crash.log has a crash no ccs
// has mentioned yet, else "": shown for this run only, since
// state.UnseenCrash marks it seen.
func unseenCrashNote() string {
	when, ok := state.UnseenCrash()
	if !ok {
		return ""
	}
	return "ccs crashed " + when.Local().Format("Mon 2 Jan 15:04") + ", see " + state.CrashLogPath()
}
