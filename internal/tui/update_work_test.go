package tui

import (
	"encoding/json"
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

func TestUpdateDuringRegistrationGap(t *testing.T) {
	m := boxModel(t, "idle", t.TempDir())
	m.filtered[m.cursor].conv.Title = "worker"
	m.syncChatDraft()
	m.livePIDs = map[string]int{"live": 999999}
	m.chatInput.SetValue("unfinished")
	m, cmd := chord(m, "r")
	if cmd == nil || m.updateBlocker() == "" {
		t.Fatal("no restart guard")
	}
	m = moveTo(t, m, "idle")
	delete(m.live, "live")
	m.applyStats(map[string]sessions.SessionStat{})
	v, _ := m.Update(closeDoneMsg{text: "restarted worker"})
	m = v.(model)
	// The command finished before the new process registered. A ccs
	// update may now run, including another live scan in that same gap.
	data, err := json.Marshal(m.uiState())
	if err != nil {
		t.Fatal(err)
	}
	var saved uiState
	if err = json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	next := boxModel(t, "idle", t.TempDir())
	delete(next.live, "live")
	next.restore(saved)
	next.applyStats(map[string]sessions.SessionStat{})
	if next.draftsText()["live"] != "unfinished" {
		t.Fatal("update discarded restart draft")
	}
	next.live["live"] = true
	next.livePIDs = map[string]int{"live": 999998}
	next.applyStats(map[string]sessions.SessionStat{"live": {Status: "idle"}})
	if _, held := next.restartDraftPID["live"]; held {
		t.Fatal("still held after registration")
	}
	next = moveTo(t, next, "live")
	if next.chatInput.Value() != "unfinished" {
		t.Fatalf("draft after update %q", next.chatInput.Value())
	}
}

func TestUpdateWaitsForBinUndo(t *testing.T) {
	m, _ := binModel(t, "alpha", "beta")
	m = jump(m, "alpha")
	m, _ = chord(m, "d")
	m, cmd := ctrlZ(m)
	if cmd == nil || len(m.restoring) != 1 {
		t.Fatal("no restore")
	}
	if m.updateBlocker() == "" {
		t.Error("update can interrupt restoring the original")
	}
	m = runCmd(t, m, cmd)
	if why := m.updateBlocker(); why != "" {
		t.Fatalf("finished restore still blocks: %s", why)
	}
}
