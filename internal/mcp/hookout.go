package mcp

// What `ccs hook install`, `uninstall` and `status` print: a heading naming
// the settings file, one short row per hook with a mark and what happened to
// it, then a line or two of what follows. Lines stay short so a narrow
// terminal never wraps them mid-word; colour only on a terminal.

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/charmbracelet/x/term"
)

// What happened to one of ccs's hooks in an edit, or its state in status.
const (
	hookAdded     = "added"
	hookUpdated   = "updated"
	hookUpToDate  = "up to date"
	hookRemoved   = "removed"
	hookNotThere  = "not installed"
	hookInstalled = "installed"
	hookMissing   = "missing"
	hookStale     = "out of date"
)

// hookChange is one hook's row: its event and what happened to it.
type hookChange struct {
	Event  string
	Change string
}

// colourOut says whether w should get colour: a terminal, NO_COLOR unset
// and TERM not dumb. Stubbed in tests.
var colourOut = func(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok || os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	return term.IsTerminal(f.Fd())
}

// paint is s in the ANSI colour code when colour is on.
func paint(colour bool, code, s string) string {
	if !colour {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

const (
	ansiGreen  = "32"
	ansiRed    = "31"
	ansiYellow = "33"
	ansiCyan   = "36"
	ansiDim    = "2"
)

// hookMark is a row's mark and its colour.
func hookMark(change string) (string, string) {
	switch change {
	case hookAdded:
		return "+", ansiCyan
	case hookUpdated, hookStale:
		return "↻", ansiYellow
	case hookRemoved:
		return "-", ansiYellow
	case hookMissing:
		return "✗", ansiRed
	case hookNotThere:
		return "·", ansiDim
	}
	return "✓", ansiGreen // up to date, installed
}

// hookRows is the heading and one row per hook.
func hookRows(b *strings.Builder, path string, rows []hookChange, colour bool) {
	fmt.Fprintf(b, "ccs hooks in %s\n", sessions.TildePath(path))
	width := 0
	for _, r := range rows {
		width = max(width, len(r.Event))
	}
	for _, r := range rows {
		mark, code := hookMark(r.Change)
		fmt.Fprintf(b, "  %s %-*s  %s\n", paint(colour, code, mark), width, r.Event, r.Change)
	}
}

// formatHookEdit is what `ccs hook install` or `uninstall` prints for edit,
// before reloadReport: one line when nothing changed, else the rows and
// where the old file was kept.
func formatHookEdit(edit hookEdit, install, colour bool) string {
	path := sessions.TildePath(edit.Path)
	if len(edit.Changed) == 0 {
		if install {
			return "ccs hooks are up to date in " + path + "\n"
		}
		return "ccs hooks aren't in " + path + "\n"
	}
	var b strings.Builder
	hookRows(&b, edit.Path, edit.Hooks, colour)
	if edit.Backup {
		fmt.Fprintf(&b, "backup: %s\n", path+backupSuffix)
	}
	return b.String()
}

// formatHookStatus is `ccs hook status`: the rows, and what to run when any
// is missing or out of date.
func formatHookStatus(path string, st []HookState, colour bool) (string, int) {
	rows := make([]hookChange, 0, len(st))
	bad := 0
	for _, s := range st {
		c := hookInstalled
		if !s.Installed {
			c, bad = hookMissing, bad+1
		} else if s.Stale {
			c, bad = hookStale, bad+1
		}
		rows = append(rows, hookChange{Event: s.Event, Change: c})
	}
	var b strings.Builder
	hookRows(&b, path, rows, colour)
	if bad > 0 {
		b.WriteString("run ccs hook install to add or update them\n")
	}
	return b.String(), bad
}
