package tui

import (
	"io"
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/stats"
)

// Asking a subcommand for --help isn't an error: it exits 0, and does
// nothing else. A flag it doesn't know still exits 2.
func TestSubcommandHelpExitsZero(t *testing.T) {
	type run func(args []string, stdout, stderr io.Writer) int
	for name, f := range map[string]run{
		"usage": func(a []string, o, e io.Writer) int {
			return mcp.RunUsage(a, func() { t.Error("ccs usage --help asked for the limits") }, o, e)
		},
		"sessions":            func(a []string, o, e io.Writer) int { return mcp.RunSessions(a, o, e, nil) },
		"tree-stats":          mcp.RunTreeStats,
		"orchestrator-report": mcp.RunReport,
		"launch":              sessions.RunLaunch,
		"close":               sessions.RunClose,
		"switch":              sessions.RunSwitch,
		"restart":             sessions.RunRestart,
		"adopt":               sessions.RunAdopt,
		"link":                sessions.RunLink,
		"stats":               stats.Run,
		"orchestrator":        func(a []string, o, e io.Writer) int { return runOrchestrator(a, strings.NewReader(""), o, e, false) },
		"reorg":               func(a []string, o, e io.Writer) int { return runReorgCLI(a, strings.NewReader(""), o, e, false) },
	} {
		for _, arg := range []string{"--help", "-h"} {
			var out, errs strings.Builder
			if code := f([]string{arg}, &out, &errs); code != 0 {
				t.Errorf("ccs %s %s exits %d", name, arg, code)
			}
			if !strings.Contains(strings.ToLower(errs.String()), "usage: ccs "+name) {
				t.Errorf("ccs %s %s says %q", name, arg, errs.String())
			}
		}
		if name == "link" { // it has no flags, and off macOS it does nothing
			continue
		}
		if code := f([]string{"--no-such-flag"}, io.Discard, io.Discard); code != 2 {
			t.Errorf("ccs %s --no-such-flag exits %d", name, code)
		}
	}
}
