package tui

import (
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/mcp"
)

// Out-of-date hooks: Claude Code's settings run some of ccs's hooks but not
// all, because they were installed by a ccs that had fewer, or none though
// ccs installed them once (mcp.HooksOutOfDate says how it tells). The header says
// so, dim and static, until `ccs hook install` adds the rest. ccs only ever
// reads the settings here: installing is the user's to do.

// hooksOutOfDate is mcp.HooksOutOfDate, stubbed in tests.
var hooksOutOfDate = mcp.HooksOutOfDate

// hooksMsg is the hooks missing from the settings, nil when none are (or
// none of ccs's are there and that was the user's choice).
type hooksMsg struct {
	missing   []string
	permOff   bool          // the permission hook isn't installed, so no question reaches ccs to answer
	permLimit time.Duration // its timeout in the settings, 0 unknown: Claude Code stops it then
	agyOff    bool          // agy's hooks.json doesn't run ccs hook agy-question
	codexOff  bool          // Codex's hooks.json doesn't run ccs hook codex-question
}

// checkHooksCmd reads the settings off the UI goroutine: from each refresh
// (once a minute) and when ccs gets the terminal's focus.
func checkHooksCmd() tea.Msg {
	off, limit := permissionHook()
	return hooksMsg{missing: hooksOutOfDate(), permOff: off, permLimit: limit, agyOff: !agyHookOn(), codexOff: !codexHookOn()}
}

// permissionHook says whether Claude Code's settings run `ccs hook
// permission` (off: ccs never holds a question) and the timeout they give
// it, after which Claude Code stops it and the question is only in its
// tab; stubbed in tests.
var permissionHook = func() (off bool, limit time.Duration) {
	st, err := mcp.HookStatus()
	if err != nil {
		return false, 0 // unreadable says nothing
	}
	for _, s := range st {
		if s.Event == "PermissionRequest" {
			return !s.Installed, s.Timeout
		}
	}
	return false, 0
}

// agyHookOn is mcp.AgyHookInstalled: agy's hooks.json runs `ccs hook
// agy-question`, so agy's questions come to ccs. Stubbed in tests.
var agyHookOn = mcp.AgyHookInstalled

// codexHookOn is mcp.CodexHookInstalled. Stubbed in tests.
var codexHookOn = mcp.CodexHookInstalled

// hooksNote is the header's note while hooks are missing.
func (m model) hooksNote() string {
	if len(m.hooksMissing) == 0 {
		return ""
	}
	return "\033[90mhooks out of date: run ccs hook install\033[0m"
}
