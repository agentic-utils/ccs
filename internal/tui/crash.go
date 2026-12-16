package tui

import (
	"reflect"
	"runtime/debug"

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

// recordTUIPanic, deferred, records a panic in crash.log and panics again.
func recordTUIPanic(where string) {
	if r := recover(); r != nil {
		state.RecordPanic("crash", where, r, debug.Stack())
		panic(r)
	}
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
	return next, guardCmd(cmd)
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
func guardCmd(cmd tea.Cmd) tea.Cmd {
	if cmd == nil {
		return nil
	}
	return func() tea.Msg {
		defer recordTUIPanic("a TUI command")
		return guardMsg(cmd())
	}
}

// guardMsg guards the commands in a tea.BatchMsg or tea.Sequence's message
// (unexported, so found by its kind: a slice of tea.Cmd), keeping its type.
func guardMsg(msg tea.Msg) tea.Msg {
	v := reflect.ValueOf(msg)
	if !v.IsValid() || v.Kind() != reflect.Slice || v.Type().Elem() != cmdType {
		return msg
	}
	out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
	for i := range v.Len() {
		c, _ := v.Index(i).Interface().(tea.Cmd)
		out.Index(i).Set(reflect.ValueOf(guardCmd(c)).Convert(cmdType))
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
