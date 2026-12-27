package tui

import (
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/mcp"
)

// serveW opens ccs serve from ^T V's popup: ^T V, then w.
func serveW(m model) (model, tea.Cmd) {
	m, _ = useSetting(m, "v")
	return key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("w")})
}

// run applies cmd's message to m, as the program would.
func run(m model, cmd tea.Cmd) model {
	if cmd == nil {
		return m
	}
	res, _ := m.Update(cmd())
	return res.(model)
}

func TestServeChord(t *testing.T) {
	var started, stopped int
	oldStatus, oldStart, oldStop, oldURL := serveStatus, startServe, stopServe, serveURL
	t.Cleanup(func() { serveStatus, startServe, stopServe, serveURL = oldStatus, oldStart, oldStop, oldURL })
	serveURL = func() (string, error) { return "https://ccs.example.com/", nil }
	st := mcp.ServiceStatus{}
	serveStatus = func() mcp.ServiceStatus { return st }
	startServe = func() (string, error) { started++; st.Loaded, st.Running = true, true; return "started ccs serve", nil }
	stopServe = func() (string, error) {
		stopped++
		st.Loaded, st.Running = false, false
		return "stopped ccs serve", nil
	}

	m := initialModel(buildItems(nil), "", nil)
	m.width, m.height = 160, 30
	m = run(m, m.serveCheckCmd())

	// Not installed: the setup popup, nothing started, no header toggle.
	m, cmd := serveW(m)
	if cmd != nil || started != 0 || m.setup == nil || !strings.Contains(strip2(m.View()), "ccs serve isn't set up yet") {
		t.Errorf("no agent: the setup popup and nothing run: %v %v", m.setup, cmd)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.setup != nil {
		t.Error("esc closes the setup popup")
	}
	if strings.Contains(strings.Split(strip2(m.View()), "\n")[0], "^T V W") {
		t.Error("the header shows ^T V W only once it's set up")
	}

	// Installed, not running: ^T V W starts it, and the header says it's on.
	st.Installed = true
	m.serveCheckedAt = m.serveCheckedAt.AddDate(0, 0, -1)
	m = run(m, m.serveCheckCmd())
	if head := strip2(strings.Split(m.View(), "\n")[0]); strings.Contains(head, "^T V W") {
		t.Errorf("installed but stopped, so nothing to say: %q", head)
	}
	m, cmd = serveW(m)
	m = run(m, cmd) // serveDoneMsg, which reads the state again at once
	m = run(m, func() tea.Msg { return serveStatusMsg{serveStatus()} })
	if started != 1 || !m.serve.Running {
		t.Fatalf("started %d, running %v", started, m.serve.Running)
	}
	if head := strip2(strings.Split(m.View(), "\n")[0]); !strings.Contains(head, "^T C web on") {
		t.Errorf("running: %q", head)
	}

	// Running: ^T V W shows its address and QR code; esc closes it.
	m, cmd = serveW(m)
	view := strip2(m.View())
	if cmd != nil || !m.serveQROpen || !strings.Contains(view, "https://ccs.example.com/") || !strings.Contains(view, "▀") {
		t.Fatalf("running: the QR popup: open %v\n%s", m.serveQROpen, view)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.serveQROpen || stopped != 0 {
		t.Error("esc closes the popup and stops nothing")
	}
	// A window too small for the code shows the address alone.
	m.width, m.height = 60, 20
	m, _ = serveW(m)
	if v := strip2(m.View()); strings.Contains(v, "▀") || !strings.Contains(v, "too small for its QR code") || !strings.Contains(v, "https://ccs.example.com/") {
		t.Errorf("a small window:\n%s", v)
	}
	m, _ = chordT(m, "v") // ^T V closes it too
	if m.serveQROpen {
		t.Error("^T V closes the popup")
	}
	m.width, m.height = 160, 30
	// s in the popup stops it at once, and ^Z starts it again.
	m, _ = serveW(m)
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")})
	if cmd == nil || m.serveQROpen || m.prompting() {
		t.Fatalf("stopping asks nothing")
	}
	m = run(m, cmd)
	if stopped != 1 || !strings.Contains(m.noteMsg, "stopped ccs serve · ^Z undo") {
		t.Errorf("s stops it: stopped %d, %q", stopped, m.errorMsg)
	}
	m, cmd = ctrlZ(m)
	m = run(m, cmd)
	if started != 2 || !strings.Contains(m.noteMsg, "started ccs serve") {
		t.Errorf("^Z starts it: %d, %q", started, m.errorMsg)
	}

	// A failure is shown as an error, not a note.
	startServe = func() (string, error) { return "", errors.New("launchctl bootstrap: boom") }
	st.Running = false
	m.serve.Running = false
	m, cmd = serveW(m)
	m = run(m, cmd)
	if !strings.Contains(m.errorMsg, "boom") || m.errorMsg == m.noteMsg {
		t.Errorf("a failed start is an error: %q", m.errorMsg)
	}
}

// The agent's state is read at most every serveCheckEvery, off the UI goroutine.
func TestServeCheckIsThrottled(t *testing.T) {
	m := initialModel(buildItems(nil), "", nil)
	if m.serveCheckCmd() == nil {
		t.Fatal("the first check runs")
	}
	if m.serveCheckCmd() != nil {
		t.Error("not a second one while the first is out")
	}
	m = run(m, func() tea.Msg { return serveStatusMsg{} })
	if m.serveCheckCmd() != nil {
		t.Error("not again within serveCheckEvery")
	}
}

func TestServeSetupHintNeverStartsStoppedAgent(t *testing.T) {
	s := stubSetup(t)
	s.st = mcp.ServiceStatus{Installed: true}
	m := initialModel(buildItems(nil), "", nil)
	m.width, m.height = 80, 24
	m, _ = useSetting(m, "v")
	if !strings.Contains(flat(m), "set it up") {
		t.Fatalf("expected the setup offer: %s", flat(m))
	}
	w := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("w")}
	m, cmd := key(m, w)
	m = run(m, cmd)
	if len(s.calls) != 0 || !m.rcOpen || !strings.Contains(flat(m), "start it") {
		t.Fatalf("setup started an existing service or lost the new action: %v %s", s.calls, flat(m))
	}
	m, cmd = key(m, w)
	m = run(m, cmd)
	if m.rcOpen || len(s.calls) != 1 || s.calls[0] != "start" {
		t.Fatalf("deliberate start: %v", s.calls)
	}
}

func TestServeSetupBrowserKeyTracksAction(t *testing.T) {
	s := stubSetup(t)
	m := initialModel(buildItems(nil), "", nil)
	m.width, m.height = 80, 24
	m, _ = useSetting(m, "v")
	w := runes("w")
	seen := m.webListFocus()
	s.st = mcp.ServiceStatus{Installed: true}
	m = update(m, serveStatusMsg{s.st})
	press := func(focus string) {
		n, cmd := m.Update(webKeyMsg{reader: "page", focus: focus, key: w})
		m = run(n.(model), cmd)
	}
	press(seen)
	if !m.rcOpen || len(s.calls) != 0 {
		t.Fatalf("old setup key started the agent: %v", s.calls)
	}
	press(m.webListFocus())
	if m.rcOpen || len(s.calls) != 1 || s.calls[0] != "start" {
		t.Errorf("current start key: %v", s.calls)
	}
}

func TestServeSetupBrowserEnterStopsAtWarning(t *testing.T) {
	m, s := setupModel(t)
	s.warn = []string{"tunnel missing"}
	m = fillForm(m, "ccs.example.com", "me", "abc123")
	seen := m.webListFocus()
	m = pressKey(m, tea.KeyEnter)
	if m.setup.step != setupWarn {
		t.Fatal("missing warning")
	}
	m = update(m, webKeyMsg{reader: "page", focus: seen, key: tea.KeyMsg{Type: tea.KeyEnter}})
	if m.setup == nil || m.setup.step != setupWarn {
		t.Fatal("stale form submit accepted a new warning")
	}
	m = update(m, webKeyMsg{reader: "page", focus: m.webListFocus(), key: tea.KeyMsg{Type: tea.KeyEnter}})
	if m.setup == nil || m.setup.step != setupBusy {
		t.Error("current acceptance did not start installation")
	}
}
