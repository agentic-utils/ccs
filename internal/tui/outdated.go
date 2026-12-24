package tui

import (
	"fmt"
	"os"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// ^T K, auto-restart (restart_outdated in the settings, off by default):
// idle sessions on an older Claude Code are restarted onto the installed one
// by themselves. internal/mcp/outdated.go decides which and when; here are
// the key, the tick, and what only the list knows: the session selected or
// shown beside it, and those with unsent text in their message box.

const outdatedEvery = 30 * time.Second

// Stubbed in tests.
var (
	restartOutdated = mcp.RestartOutdated
	resetOutdated   = mcp.ResetOutdated
	inTmux          = func() bool { return os.Getenv("TMUX") != "" }
)

type (
	outdatedTickMsg struct{}
	outdatedMsg     struct{ res mcp.OutdatedResult }
)

func outdatedTick() tea.Cmd {
	return tea.Tick(outdatedEvery, func(time.Time) tea.Msg { return outdatedTickMsg{} })
}

// armOutdated starts the tick unless one is on its way or a look is under
// way, so there's only ever one.
func (m *model) armOutdated() tea.Cmd {
	if m.outArmed || !m.restartOutdated || !inTmux() {
		return nil
	}
	m.outArmed = true
	return outdatedTick()
}

// toggleOutdated is ^T K.
func (m *model) toggleOutdated() tea.Cmd {
	if !m.restartOutdated && !inTmux() {
		m.note("Auto-restart works only when ccs runs in tmux with the sessions: elsewhere it can't see whether a prompt holds unsent text")
		return nil
	}
	m.restartOutdated, m.outStopped = !m.restartOutdated, ""
	saveSettings(m.settings())
	m.syncOutdated()
	if !m.restartOutdated {
		m.note("Auto-restart off: ccs won't restart sessions for a newer Claude Code")
		return nil
	}
	if err := resetOutdated(); err != nil {
		state.LogActivity("auto-restart: couldn't clear the last failure: %v", err)
	}
	m.note("Auto-restart on: when a newer Claude Code is installed, sessions idle for an hour restart onto it, one at a time")
	return m.armOutdated()
}

// syncOutdated tells the restarts what is in use in the list now.
func (m *model) syncOutdated() {
	if m.outGuard == nil {
		if !m.restartOutdated {
			return
		}
		m.outGuard = &mcp.OutdatedGuard{}
	}
	if !m.restartOutdated {
		m.outGuard.Set(false, nil)
		return
	}
	inUse := map[string]string{}
	for id := range m.draftsText() {
		inUse[id] = "its message box in ccs holds unsent text"
	}
	for id, q := range m.bangQueue {
		if len(q) > 0 {
			inUse[id] = "a command waits to be typed into it"
		}
	}
	for _, id := range []string{m.borrowShown, m.borrowWant} {
		if id != "" {
			inUse[id] = "its pane is shown in ccs"
		}
	}
	if id := m.selectedSession(); id != "" {
		inUse[id] = "it is selected in ccs"
	}
	m.outGuard.Set(true, inUse)
}

// outdatedCmd looks once, off the UI goroutine.
func (m *model) outdatedCmd() tea.Cmd {
	m.outArmed = false
	if !m.restartOutdated {
		return nil
	}
	m.syncOutdated()
	m.outArmed = true // until its answer
	convs := map[string]transcript.Conversation{}
	for _, it := range m.items {
		if m.live[it.conv.SessionID] {
			convs[it.conv.SessionID] = it.conv
		}
	}
	g, look := m.outGuard, restartOutdated
	return func() tea.Msg { return outdatedMsg{look(g, convs)} }
}

func (m *model) applyOutdated(res mcp.OutdatedResult) tea.Cmd {
	m.outArmed = false
	if !m.restartOutdated { // turned off meanwhile
		res.Stopped = ""
	}
	m.outStopped = res.Stopped
	switch {
	case res.Failed != "":
		m.errorMsg = "Auto-restart stopped: " + res.Failed
	case res.Name != "":
		stats.Record("tui.keep_current_restart", stats.Auto)
		m.note(fmt.Sprintf("Restarted %s: Claude Code %s → %s", res.Name, res.From, res.To))
	}
	return m.armOutdated()
}

// outdatedToggle is the header's word on it: on, off, or why it's on but
// restarting nothing.
func (m model) outdatedToggle() string {
	if !m.restartOutdated {
		return toggleHint("^T K", "auto-restart", false)
	}
	if !inTmux() {
		return "\033[1m^T K\033[22m auto-restart: needs tmux"
	}
	if m.outStopped != "" {
		return "\033[1m^T K\033[22m auto-restart \033[31mstopped\033[90m"
	}
	return toggleHint("^T K", "auto-restart", true)
}

// finishOutdated waits, as ccs exits, for a restart under way: ending
// between a session's stop and its resume would leave it closed.
func finishOutdated(m model) {
	if m.outGuard == nil {
		return
	}
	if name := m.outGuard.Busy(); strings.TrimSpace(name) != "" {
		fmt.Fprintf(os.Stderr, "Finishing the restart of %s...\n", name)
	}
	m.outGuard.Finish()
}
