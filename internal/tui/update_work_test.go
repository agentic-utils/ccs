package tui

import (
	"errors"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
)

func TestWaitForSessionCommandDuringAutoInstall(t *testing.T) {
	defer func(v string) { state.Version = v }(state.Version)
	state.Version = "0.24.1"
	m, _, _ := closeModel(t)
	n := 0
	auto := autoModel(t, &n)
	m.autoUpdate, m.blurred, m.updateOpen = true, true, false
	m.updateTo, m.upgrade = auto.updateTo, auto.upgrade
	v, install := m.Update(autoUpdateTickMsg{})
	m = v.(model)
	if !m.updating || install == nil {
		t.Fatalf("expected install (waiting for %q)", m.waitReason())
	}
	// An interrupted close may need another choice. Ctrl+Z cancels
	// that choice but cannot cancel the other session's command.
	closeGrace = func(name string, o sessions.CloseOpts) (string, error) {
		if name == "two" {
			return "", &sessions.OpenTodosError{Name: name, Items: []sessions.Item{{ID: 2, Text: "docs"}}}
		}
		return "", errors.New("changed")
	}
	m, first := chord(m, "k")
	m.selectSession("two")
	m, second := chord(m, "k")
	if first == nil || second == nil {
		t.Fatal("missing commands")
	}
	m, _ = ctrlZ(m)
	m.blurred = true
	v, _ = m.Update(firstOfBatch(install))
	m = v.(model)
	if m.quitting || !m.readyNow() || m.restart != "" {
		t.Fatal("restarted during session command")
	}
	m = runCmd(t, m, second)
	if m.askTodos != nil || m.updateBlocker() == "" {
		t.Fatal("first close no longer protected")
	}
	v, _ = m.Update(autoUpdateTickMsg{})
	m = v.(model)
	if m.quitting {
		t.Fatal("quit before first close returned")
	}
	m = runCmd(t, m, first)
	v, _ = m.Update(autoUpdateTickMsg{})
	m = v.(model)
	if !m.quitting || m.restart != "/bin/ccs" || n != 1 {
		t.Fatalf("restart %q installs %d waiting for %q", m.restart, n, m.waitReason())
	}
}

func TestUpdateHoldsLaunchThroughFailure(t *testing.T) {
	m := listModel(t)
	m.launchStep, m.launchName = 3, "worker"
	m.launchInput = sessions.LaunchPrompt("Brief: ", "")
	m.launchInput.SetValue("do work")
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil || m.launchStep != 0 {
		t.Fatal("missing launch")
	}
	m.blurred = true
	if m.waitReason() == "" {
		t.Error("automatic update can interrupt launch")
	}
	// Keep the real command out of this synthetic test.
	v, _ := m.Update(launchDoneMsg{name: "worker", err: errors.New("start failed")})
	if m = v.(model); m.waitReason() != "" || m.errorMsg == "" {
		t.Fatalf("completion: %q %q", m.waitReason(), m.errorMsg)
	}
}

func TestUpdateWaitsForSendButNotLateReceipt(t *testing.T) {
	for _, status := range []string{"silent", "early"} {
		t.Run(status, func(t *testing.T) {
			m := chatModel(t)
			done, receipt := socketAttemptForTest(t, &m, "send this")
			if status == "early" {
				m.applyReceipt(receipt("held"))
			}
			m.blurred = true
			if m.waitReason() == "" {
				t.Error("send in progress can be interrupted")
			}
			v, _ := m.Update(done)
			if m = v.(model); m.waitReason() != "" {
				t.Errorf("finished send starves update: %s", m.waitReason())
			}
		})
	}
}

func TestUpdateHoldsQueuedCommandsAndAnswers(t *testing.T) {
	m := listModel(t)
	m.blurred = true
	m.bangQueue = map[string][]queuedBang{"s": {{text: "!echo queued"}}}
	if m.waitReason() == "" {
		t.Error("automatic update can lose queued command")
	}
	delete(m.bangQueue, "s")
	heldQuestion(&m, "h")
	h := m.heldPrompt["s"]
	cmd := m.answerHeldCmd(h, "worker", "mac", nil, nil, nil)
	if cmd == nil || m.answerHeldCmd(h, "worker", "mac", nil, nil, nil) != nil {
		t.Fatal("expected one answer")
	}
	delete(m.heldPrompt, "s")
	if m.waitReason() == "" {
		t.Error("awaiting answer command, even after prompt leaves")
	}
	v, _ := m.Update(heldDoneMsg{name: "worker", session: "s", prompt: "h", text: "released"})
	if m = v.(model); m.waitReason() != "" {
		t.Errorf("finished answer blocks update: %s", m.waitReason())
	}
}
