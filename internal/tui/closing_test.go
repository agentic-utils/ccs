package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// closeModel has two made-up sessions running, "one" idle and selected, with
// every close and resume stubbed: closes and opened record them.
func closeModel(t *testing.T) (m model, closes *[]sessions.CloseOpts, opened *[]string) {
	t.Helper()
	m, _ = binModel(t, "one", "two")
	m.live = map[string]bool{"one": true, "two": true}
	m.livePIDs = map[string]int{"one": 999999, "two": 999998}
	m.chatStatus = map[string]sessions.SessionStat{"one": {Status: "idle", Name: "one"}, "two": {Status: "idle", Name: "two"}}
	closes, opened = &[]sessions.CloseOpts{}, &[]string{}
	oldGrace, oldCan, oldOpen, oldLive, oldStarting := closeGrace, canOpenTabs, openResumeTab, liveSessionPIDs, resumesStarting
	t.Cleanup(func() {
		closeGrace, canOpenTabs, openResumeTab, liveSessionPIDs, resumesStarting = oldGrace, oldCan, oldOpen, oldLive, oldStarting
	})
	closeGrace = func(name string, o sessions.CloseOpts) (string, error) {
		*closes = append(*closes, o)
		return "closed " + name + "\nits PRs went to lead", nil
	}
	canOpenTabs = func() bool { return true }
	openResumeTab = func(c transcript.Conversation, _ []string) (bool, error) {
		*opened = append(*opened, c.SessionID)
		return true, nil
	}
	liveSessionPIDs = func() map[string]int { return nil }
	resumesStarting = func() map[string]sessions.ResumeStart { return nil }
	return jump(m, "one"), closes, opened
}

func letter(m model, k string) (model, tea.Cmd) {
	return key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)})
}

func TestCloseIdleAtOnceAndUndoResumesIt(t *testing.T) {
	m, closes, opened := closeModel(t)
	m, cmd := chord(m, "k")
	if m.prompting() || cmd == nil || !strings.Contains(m.noteMsg, "closing one") || !strings.Contains(m.undoHint(), "closing one") {
		t.Fatalf("an idle session closes at once: %q", m.errorMsg)
	}
	m = runCmd(t, m, cmd)
	if len(*closes) != 1 || (*closes)[0].Force || (*closes)[0].ID != "one" || !strings.HasPrefix(m.noteMsg, "closed one · ^Z undo") {
		t.Errorf("with its turn to hand over: %+v, %q", *closes, m.noteMsg)
	}
	m = jump(m, "two") // the undo is about one, whatever is selected
	m, cmd = ctrlZ(m)
	if len(*opened) != 0 || !strings.Contains(m.noteMsg, "stays with its parent") {
		t.Errorf("it says what doesn't come back: %q", m.noteMsg)
	}
	m = runCmd(t, m, cmd)
	if len(*opened) != 1 || (*opened)[0] != "one" || m.selectedSession() != "one" {
		t.Errorf("^Z resumes one: %v, on %s", *opened, m.selectedSession())
	}
}

func TestUndoWhileItIsStillClosing(t *testing.T) {
	m, _, opened := closeModel(t)
	m, closing := chord(m, "k")
	m, cmd := ctrlZ(m)
	if cmd != nil || len(*opened) != 0 {
		t.Error("nothing to resume until it has closed")
	}
	res, resume := m.Update(closing())
	runCmd(t, res.(model), resume)
	if len(*opened) != 1 {
		t.Error("then it's resumed by itself")
	}

	// Held by open todos, it never closed: ^Z has what it asked for, so no question.
	m, _, _ = closeModel(t)
	closeGrace = func(name string, o sessions.CloseOpts) (string, error) {
		return "", &sessions.OpenTodosError{Name: name, Items: []sessions.Item{{ID: 1, Text: "docs"}}}
	}
	m, closing = chord(m, "k")
	m, _ = ctrlZ(m)
	m = runCmd(t, m, closing)
	if m.askTodos != nil || !strings.Contains(m.noteMsg, "keeps running") {
		t.Errorf("no question: %q", m.noteMsg)
	}
}

func TestCloseAsksInTheMiddleOfSomething(t *testing.T) {
	for why, set := range map[string]func(m *model){
		"in the middle of a turn": func(m *model) { m.chatStatus["one"] = sessions.SessionStat{Status: "busy"} },
		"waiting for your answer": func(m *model) { m.chatStatus["one"] = sessions.SessionStat{Status: "waiting"} },
		"for your answer":         func(m *model) { m.heldPrompt = map[string]mcp.HeldPrompt{"one": {ID: "p", Session: "one"}} },
	} {
		m, closes, _ := closeModel(t)
		set(&m)
		m, cmd := chord(m, "k")
		if cmd != nil && len(*closes) != 0 || m.confirmStop != "one" || !strings.Contains(strip2(m.View()), why) {
			t.Errorf("%s: it asks, saying why: %q", why, strip2(m.closeQuestion()))
		}
		m, cmd = letter(m, "f")
		if cmd == nil || m.confirmStop != "" {
			t.Fatal("f stops it now")
		}
		cmd()
		if len(*closes) != 1 || !(*closes)[0].Force {
			t.Errorf("%+v", *closes)
		}
	}
}

func TestAFailedCloseLeavesNothingToUndo(t *testing.T) {
	m, _, _ := closeModel(t)
	closeGrace = func(string, sessions.CloseOpts) (string, error) { return "", errors.New("it changed") }
	m, cmd := chord(m, "k")
	m = runCmd(t, m, cmd)
	if len(m.undos) != 0 || m.errorMsg != "it changed" || m.errorMsg == m.noteMsg {
		t.Errorf("%d changes, %q", len(m.undos), m.errorMsg)
	}
}

func TestUndoingACloseWithNoTabsNeverReplacesCcs(t *testing.T) {
	m, _, opened := closeModel(t)
	canOpenTabs = func() bool { return false }
	m, cmd := chord(m, "k")
	m = runCmd(t, m, cmd)
	m, cmd = ctrlZ(m)
	if cmd != nil || len(*opened) != 0 || !strings.Contains(m.errorMsg, "press enter") {
		t.Errorf("it says how instead: %q", m.errorMsg)
	}
}

// The question about open todos comes up by itself, so letters being typed
// then are no answer, and no question takes a key held down since before.
func TestQuestionsTakeNoLeftoverKeys(t *testing.T) {
	old := answerPause
	t.Cleanup(func() { answerPause = old })
	m, closes, _ := closeModel(t)
	answerPause = time.Minute
	m.askTodos = &todosAsk{name: "one", conv: m.items[0].conv, shown: time.Now()}
	for _, k := range []string{"m", "l"} {
		if m, _ = letter(m, k); m.askTodos == nil {
			t.Fatalf("%s, typed as it came up, answered it", k)
		}
	}
	m.askTodos.shown, m.lastKeyAt = time.Time{}, time.Time{}
	if m, cmd := letter(m, "l"); m.askTodos != nil || cmd == nil {
		t.Error("after a pause it answers")
	}

	m.askTodos = nil
	m, _ = letter(m, "y") // typed into the search, and still held as a question opens
	m.confirmStop = "one"
	m, _ = letter(m, "y")
	if m, _ = letter(m, "y"); m.confirmStop == "" {
		t.Error("a y held down since before answers nothing")
	}
	m.lastKeyAt = time.Now().Add(-2 * time.Minute)
	if m, _ = letter(m, "y"); m.confirmStop != "" {
		t.Error("pressed again it does")
	}
	if len(*closes) != 0 {
		t.Error("nothing closed on the way")
	}
}

// Whatever the width, a question shows every key that answers it.
func TestQuestionsShowTheirKeysWhenNarrow(t *testing.T) {
	m, _, _ := closeModel(t)
	todos := &todosAsk{name: "a-worker-with-quite-a-long-name", parent: "lead", open: 2}
	for _, w := range []int{50, 80, 120, 200} {
		m.width = w
		m.confirmStop, m.askTodos = "one", nil
		q := strip2(m.closeQuestion())
		m.askTodos = todos
		for q, keys := range map[string][]string{q: {"y close", " f ", "esc keep"}, strip2(m.todosQuestion()): {" m move", " l ", "esc keep"}} {
			if n := ansi.StringWidth(q); n > w {
				t.Errorf("%d columns: %d wide: %q", w, n, q)
			}
			for _, k := range keys {
				if !strings.Contains(q, k) {
					t.Errorf("%d columns: no %q in %q", w, k, q)
				}
			}
		}
	}
}

// ^X K works on the needs-you screen, so ^Z must too.
func TestUndoACloseFromTheNeedsYouScreen(t *testing.T) {
	m, closes, opened := closeModel(t)
	m.width, m.height = 120, 40
	m.chatStatus["one"] = sessions.SessionStat{Status: "waiting", Name: "one", WaitingFor: "permission prompt"}
	m, _ = chordT(m, "y")
	if m.needs == nil || m.needsNoSession() {
		t.Fatal("one is on the screen")
	}
	m, _ = chord(m, "k")
	m, cmd := letter(m, "f")
	if cmd == nil {
		t.Fatalf("f closes it: %q", m.errorMsg)
	}
	m = runCmd(t, m, cmd)
	if len(*closes) != 1 || !strings.Contains(strip2(m.View()), "^Z undo: closed one") {
		t.Fatalf("closed, and the title says ^Z undoes it:\n%s", strip2(m.View()))
	}
	m, cmd = ctrlZ(m)
	runCmd(t, m, cmd)
	if len(*opened) != 1 || (*opened)[0] != "one" {
		t.Errorf("^Z resumes it: %v", *opened)
	}
}

func TestCloseWithoutFinalTurn(t *testing.T) {
	for _, kind := range []string{transcript.KindCodex, transcript.KindAgy} {
		t.Run(kind, func(t *testing.T) {
			m, _, _ := closeModel(t)
			i, _ := m.itemAt("one")
			m.items[i].conv.Kind = kind
			m.confirmStop = "one"
			for _, width := range []int{80, 190} {
				m.width = width
				got := ansi.Strip(m.closeQuestion())
				if !strings.Contains(got, "no final turn") || ansi.StringWidth(got) > width {
					t.Errorf("%d: %s", width, got)
				}
			}
			m.startClose(m.items[i].conv, sessions.CloseOpts{})
			if strings.Contains(m.noteMsg, "first sees") || !strings.Contains(m.noteMsg, "no final turn") {
				t.Error(m.noteMsg)
			}
		})
	}
}

func TestCloseDuringPRFilter(t *testing.T) {
	for _, k := range []string{"l", "m"} {
		t.Run(k, func(t *testing.T) {
			m, _, _ := closeModel(t)
			m.width, m.height = 120, 30
			stubBoard(t, false)
			stubPage(t)
			calls := 0
			closeGrace = func(name string, o sessions.CloseOpts) (string, error) {
				calls++
				return "", &sessions.OpenTodosError{Name: name, Parent: "lead", Items: []sessions.Item{{ID: 1, Text: "docs"}}}
			}
			m, closing := chord(m, "k")
			m = openBoardKey(t, m)
			m, _ = key(m, runes("/"))
			m = runCmd(t, m, closing)
			if m.askTodos != nil {
				m.askTodos.shown = time.Time{}
			}
			m.lastKeyAt = time.Time{}
			frame := strip2(m.View())
			if !strings.Contains(frame, "one keeps running") {
				t.Errorf("missing reason for held close")
			}
			armed := m.askTodos != nil
			m, cmd := key(m, runes(k))
			if armed && cmd != nil {
				cmd()
			} // closeGrace is stubbed
			if calls != 1 || m.prScr.filter.Value() != k || m.askTodos != nil {
				t.Errorf("lost filter key %q with %d close calls, filter %q, prompt %v", k, calls, m.prScr.filter.Value(), m.askTodos != nil)
			}
		})
	}
}

func TestLateCloseCannotReplaceAnotherQuestion(t *testing.T) {
	m, _, _ := closeModel(t)
	closeGrace = func(name string, _ sessions.CloseOpts) (string, error) {
		return "", &sessions.OpenTodosError{Name: name, Items: []sessions.Item{{ID: 1, Text: "docs"}}}
	}
	m, closing := chord(m, "k")
	m = runCmd(t, m, closing)
	if m.askTodos == nil || m.askTodos.name != "one" {
		t.Fatal("no question on the session list")
	}
	first := m.askTodos
	m.applyClosed(graceDoneMsg{name: "two", err: &sessions.OpenTodosError{Name: "two", Items: []sessions.Item{{ID: 2, Text: "other"}}}})
	if m.askTodos != first {
		t.Fatal("second result replaced an open question")
	}
}

func TestCloseAnswerKeepsOriginalProcess(t *testing.T) {
	for _, mode := range []string{"force", "after turn", "changed start", "todos move", "todos leave", "handover", "background", "same process"} {
		t.Run(mode, func(t *testing.T) {
			m, closes, _ := closeModel(t)
			m.chatStatus["one"] = sessions.SessionStat{Status: "busy"}
			m.lastScan = map[string]sessions.LiveSession{"one": {PID: m.livePIDs["one"], Start: "first"}}
			oldP := handoverParent
			t.Cleanup(func() { handoverParent = oldP })
			handoverParent = func(string) (string, error) { return "lead", nil }
			closeGrace = func(name string, o sessions.CloseOpts) (string, error) {
				*closes = append(*closes, o)
				if strings.HasPrefix(mode, "todos") && len(*closes) == 1 {
					return "", &sessions.OpenTodosError{Name: name, Parent: "lead", Items: []sessions.Item{{ID: 1, Text: "docs"}}}
				}
				return "closed", nil
			}
			suffix, k := "k", "y"
			if mode == "force" {
				k = "f"
			}
			if mode == "handover" {
				suffix = "w"
			}
			if mode == "background" {
				m.bg = map[string]sessions.BgSession{"one": {ID: "first"}}
			}
			m, _ = chord(m, suffix)
			if m.confirmStop+m.confirmHandover != "one" {
				t.Fatal("no question")
			}
			if strings.HasPrefix(mode, "todos") {
				next, cmd := letter(m, k)
				m = runCmd(t, next, cmd)
				if m.askTodos == nil {
					t.Fatal("no todo choice")
				}
				m.askTodos.shown, m.lastKeyAt = time.Time{}, time.Time{}
				k = "l"
				if mode == "todos move" {
					k = "m"
				}
			}
			switch mode {
			case "background":
				m.bg["one"] = sessions.BgSession{ID: "second"}
			case "same process":
			default:
				pid := 999994
				if mode == "changed start" {
					pid = m.livePIDs["one"]
				}
				row := sessions.LiveSession{PID: pid, Start: "second", Stat: sessions.SessionStat{Status: "busy", Name: "one"}}
				next, _ := m.Update(liveMsg{live: map[string]bool{"one": true}, pids: map[string]int{"one": pid}, scan: map[string]sessions.LiveSession{"one": row}, stats: map[string]sessions.SessionStat{"one": row.Stat}})
				m = next.(model)
			}
			m, cmd := letter(m, k)
			if mode == "same process" {
				if cmd == nil {
					t.Fatal("valid close lost")
				}
				cmd()
				if len(*closes) != 1 {
					t.Fatal("expected one close")
				}
				return
			}
			if cmd != nil || m.prompting() || !strings.Contains(m.errorMsg, "changed") {
				t.Errorf("stale answer accepted=%t prompt=%t note=%q", cmd != nil, m.prompting(), m.errorMsg)
			}
		})
	}
}
