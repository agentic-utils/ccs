package tui

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/state"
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
	missing    []string
	permOff    bool            // the permission hook isn't installed, so no question reaches ccs to answer
	permLimit  time.Duration   // its timeout in the settings, 0 unknown: Claude Code stops it then
	agyOff     bool            // agy's hooks.json doesn't run ccs hook agy-question
	agyMissing []string        // ccs's agy hooks missing while some are installed (mcp.AgyHooksOutOfDate)
	codexOff   bool            // Codex's hooks.json doesn't run ccs hook codex-question
	damaged    []state.Damaged // records found damaged since the last look (state.TakeDamaged)
}

// checkHooksCmd reads the settings off the UI goroutine: from each refresh
// (once a minute) and when ccs gets the terminal's focus.
func checkHooksCmd() tea.Msg {
	off, limit := permissionHook()
	return hooksMsg{missing: hooksOutOfDate(), permOff: off, permLimit: limit, agyOff: !agyHookOn(), agyMissing: agyHooksOutOfDate(), codexOff: !codexHookOn(), damaged: state.TakeDamaged()}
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

// agyHooksOutOfDate is mcp.AgyHooksOutOfDate: ccs's hooks missing from
// agy's hooks.json while some are there, as after installing them with a
// ccs from before the inbox hook. Stubbed in tests.
var agyHooksOutOfDate = mcp.AgyHooksOutOfDate

// codexHookOn is mcp.CodexHookInstalled. Stubbed in tests.
var codexHookOn = mcp.CodexHookInstalled

// damagedNote is the header's note once a record of ccs's was damaged and
// kept aside; ? help has the whole of it, with where the file is.
func (m model) damagedNote() string {
	switch len(m.damaged) {
	case 0:
		return ""
	case 1:
		return m.damaged[0].Short() + " (? says where)"
	}
	return fmt.Sprintf("%d of ccs's files were damaged and kept aside (? says where)", len(m.damaged))
}

// hooksNote is the header's note while hooks are missing: Claude Code's,
// agy's, or both.
func (m model) hooksNote() string {
	var notes []string
	if len(m.hooksMissing) > 0 {
		notes = append(notes, "hooks out of date: run ccs hook install")
	}
	if len(m.agyHooksMissing) > 0 {
		notes = append(notes, "agy hooks out of date: run ccs hook install --agy")
	}
	if len(notes) == 0 {
		return ""
	}
	return "\033[90m" + strings.Join(notes, " · ") + "\033[0m"
}

// missingText is names joined, with "is" or "are" after them.
func missingText(names []string) string {
	verb := "are"
	if len(names) == 1 {
		verb = "is"
	}
	return strings.Join(names, ", ") + " " + verb
}
