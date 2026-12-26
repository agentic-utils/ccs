package tui

import (
	"os"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// stubNotify captures what notifications write and show, for the length of
// the test.
func stubNotify(t *testing.T) (seqs *[]string, macs *[][2]string) {
	t.Helper()
	seqs, macs = &[]string{}, &[][2]string{}
	w, r := notifyWrite, notifyMacRun
	t.Cleanup(func() { notifyWrite, notifyMacRun = w, r })
	notifyWrite = func(s string) { *seqs = append(*seqs, s) }
	notifyMacRun = func(title, text string) error { *macs = append(*macs, [2]string{title, text}); return nil }
	return seqs, macs
}

// askingConv is a conversation whose last call is a question menu.
func askingConv(t *testing.T, id, question string) transcript.Conversation {
	t.Helper()
	var conv transcript.Conversation
	transcript.ParseLine(&conv, []byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"AskUserQuestion","input":{"questions":[{"question":"`+question+`","options":[{"label":"Yes"},{"label":"No"}]}]}}]}}`))
	conv.SessionID = id
	return conv
}

func TestNotifyOncePerWait(t *testing.T) {
	t.Setenv("TMUX", "")
	seqs, macs := stubNotify(t)
	os.Remove(notifyRecordPath)
	os.Remove(state.ActivityLogPath)

	headless := transcript.Conversation{SessionID: "h", Kind: transcript.KindCodex, CodexExec: true}
	sub := transcript.Conversation{SessionID: "sub", Kind: transcript.KindSubagent}
	start := func() model {
		m := initialModel([]listItem{{conv: askingConv(t, "a", "Deploy now?")}, {conv: askingConv(t, "b", "Merge it?")}, {conv: headless}, {conv: sub}}, "", nil)
		m.notify = notifyMac
		m.notifyHandled = loadNotifyRecord() // as main does
		m.live = map[string]bool{"a": true, "b": true, "h": true, "sub": true}
		return m
	}
	m := start()
	tick := func(stats map[string]sessions.SessionStat) {
		t.Helper()
		m.applyStats(stats)
		if cmd := m.notifyCmd(); cmd != nil {
			cmd()
		}
	}
	now := time.Now()
	wait := func(at time.Time) sessions.SessionStat {
		return sessions.SessionStat{Status: "waiting", Since: at, Name: "fix-\033[31mlogin"}
	}
	busy := sessions.SessionStat{Status: "busy"}

	// Focused, typing: nothing yet.
	m.lastKeyAt = time.Now()
	tick(map[string]sessions.SessionStat{"a": wait(now), "b": busy, "h": wait(now), "sub": wait(now)})
	if len(*seqs) != 0 || len(*macs) != 0 {
		t.Fatalf("no notification while ccs is focused and you're typing: %q", *seqs)
	}

	// Stopped typing: a, exactly once; never the headless run or the subagent.
	m.lastKeyAt = time.Now().Add(-5 * time.Second)
	tick(map[string]sessions.SessionStat{"a": wait(now), "b": busy, "h": wait(now), "sub": wait(now)})
	if len(*seqs) != 1 || len(*macs) != 1 {
		t.Fatalf("one notification for a's wait: %q %q", *seqs, *macs)
	}
	want := "\033]9;ccs: fix-login needs you: Deploy now?\a\a"
	if (*seqs)[0] != want {
		t.Errorf("OSC 9, then a bell for tmux:\n%q\nwant\n%q", (*seqs)[0], want)
	}
	if (*macs)[0] != [2]string{"fix-login needs you", "Deploy now?"} {
		t.Errorf("macOS's notification: %q", (*macs)[0])
	}
	tick(map[string]sessions.SessionStat{"a": wait(now), "b": busy, "h": wait(now), "sub": wait(now)})
	if len(*seqs) != 1 {
		t.Fatalf("not again for the same wait: %q", *seqs)
	}

	// A restart remembers a's wait; b's, which came up meanwhile, is news,
	// and ccs not focused is away even with a key just pressed.
	m = start()
	m.lastKeyAt, m.blurred = time.Now(), true
	tick(map[string]sessions.SessionStat{"a": wait(now), "b": wait(now.Add(time.Second)), "h": busy, "sub": busy})
	if len(*seqs) != 2 || !strings.Contains((*seqs)[1], "Merge it?") {
		t.Fatalf("after a restart: b only, not a again: %q", *seqs)
	}

	// A new wait in the same session is news again.
	tick(map[string]sessions.SessionStat{"a": wait(now.Add(2 * time.Second)), "b": wait(now.Add(time.Second))})
	if len(*seqs) != 3 || !strings.Contains((*seqs)[2], "Deploy now?") {
		t.Fatalf("a's next wait: %q", *seqs)
	}

	data, _ := os.ReadFile(state.ActivityLogPath)
	if n := strings.Count(string(data), "notify: fix-login needs you: Deploy now?"); n != 2 {
		t.Errorf("each notification is in the activity log (%d):\n%s", n, data)
	}
}

func TestNotifyOffAndTerminalOnly(t *testing.T) {
	seqs, macs := stubNotify(t)
	os.Remove(notifyRecordPath)
	m := initialModel([]listItem{{conv: askingConv(t, "a", "Deploy now?")}}, "", nil)
	m.live = map[string]bool{"a": true}
	m.blurred = true
	m.applyStats(map[string]sessions.SessionStat{"a": {Status: "waiting", Since: time.Now()}})
	if cmd := m.notifyCmd(); cmd != nil || len(*seqs) != 0 {
		t.Fatal("off by default: no notification")
	}

	// ^T R turns it on without announcing what's already on screen.
	m, _ = chordT(m, "r")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.notify != notifyOff || !m.notifyOpen {
		t.Fatalf("^T R only opens its menu: %q, open %v", m.notify, m.notifyOpen)
	}
	if p := strip2(m.notifyPopup()); !strings.Contains(p, "3 off             nothing (now)") {
		t.Fatalf("the current setting is marked:\n%s", p)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.notify != notifyOff || m.notifyOpen {
		t.Fatalf("esc leaves it as it is: %q, open %v", m.notify, m.notifyOpen)
	}
	pick := func(k string) {
		m, _ = chordT(m, "r")
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)})
	}
	pick("1")
	if m.notifyOpen || m.notify != notifyTerminal || loadSettings().Notify != notifyTerminal {
		t.Fatalf("^T R: terminal, saved: %q", m.notify)
	}
	if cmd := m.notifyCmd(); cmd != nil {
		t.Fatal("a wait already on screen when it's turned on isn't news")
	}
	m.applyStats(map[string]sessions.SessionStat{"a": {Status: "waiting", Since: time.Now().Add(time.Second)}})
	if cmd := m.notifyCmd(); cmd != nil {
		cmd()
	}
	if len(*seqs) != 1 || len(*macs) != 0 {
		t.Fatalf("terminal only: %q %q", *seqs, *macs)
	}
	pick("2")
	if m.notify != notifyMac {
		t.Fatalf("2 adds macOS's: %q", m.notify)
	}
	m, _ = chordT(m, "r") // opens on macOS's; the next row is off
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.notify != notifyOff || loadSettings().Notify != "" {
		t.Fatalf("and off turns it off: %q", m.notify)
	}
}

func TestOSC9(t *testing.T) {
	t.Setenv("TMUX", "/tmp/tmux-1/default,1,0")
	if got, want := osc9("x needs you", "Go?"), "\033Ptmux;\033\033]9;ccs: x needs you: Go?\a\033\\\a"; got != want {
		t.Errorf("in tmux, wrapped for passthrough, the bell outside:\n%q\nwant\n%q", got, want)
	}
	if got := mcp.OneLine("a\n\tb\033]9;evil\a "+strings.Repeat("z", 200), 20); strings.ContainsAny(got, "\033\a\n\t") || len([]rune(got)) != 20 {
		t.Errorf("one clean line, cut: %q", got)
	}
}

// A choice in ^T A's menu says so, in place of whatever the last key left.
func TestAutoFocusChoiceReplacesTheNote(t *testing.T) {
	m := chatModel(t)
	m.note("Notifications off")
	m, _ = chordT(m, "a")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("2")})
	if !strings.Contains(m.errorMsg, "Auto-focus on: tab") || strings.Contains(m.errorMsg, "Notifications") {
		t.Errorf("%q", m.errorMsg)
	}
}
