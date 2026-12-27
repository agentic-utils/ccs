package tui

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Hooks, helpers and a status line's PR lookups count under bg, never as the
// list starting; a person's commands keep their cli id.
func TestCommandFeature(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"hook", "pre-tool"}, "bg.hook_pre_tool"},
		{[]string{"hook", "stop"}, "bg.hook_stop"},
		{[]string{"hook", "permission"}, "bg.hook_permission"},
		{[]string{"hook", "session-start"}, "bg.hook_session_start"},
		{[]string{"hook", "install"}, "cli.hook"},
		{[]string{"hook"}, "cli.hook"},
		{[]string{"serve", "--host", "x"}, "bg.serve"},
		{[]string{"serve", "install"}, "cli.serve"},
		{[]string{"mcp"}, "bg.mcp"},
		{[]string{"mcp", "install"}, "cli.mcp_install"},
		{[]string{"pane-keeper"}, "bg.pane_keeper"},
		{[]string{"list-notices"}, "bg.list_notices"},
		{[]string{"prs", "--claude-session-id", "x", "--json"}, "bg.prs_session"},
		{[]string{"prs", "--codex-session-id=x"}, "bg.prs_session"},
		{[]string{"prs", "--statusline"}, "bg.prs_session"},
		{[]string{"prs", "--json"}, "cli.prs"},
		{[]string{"claim", "x"}, "cli.claim"},
		{[]string{"some", "search"}, ""},
	}
	for _, c := range cases {
		f, ok := commandFeature(c.args)
		if string(f) != c.want || ok != (c.want != "") {
			t.Errorf("%v: got %q %v, want %q", c.args, f, ok, c.want)
		}
		if ok && !stats.Known(f) {
			t.Errorf("%v: %q isn't registered", c.args, f)
		}
	}
}

func TestHelpTextListsEveryKey(t *testing.T) {
	help := helpText("")
	keys := []string{"Ctrl+L", "?", "Tab", "Ctrl+R", "Ctrl+F", "Ctrl+G", "Single keys act now and leave nothing behind"}
	// Every chord of both prefixes, as ccs's hint rows list them.
	for prefix, pairs := range map[string][]string{"Ctrl+X ": chordXPairs, "Ctrl+T ": chordTPairs} {
		for i := 0; i < len(pairs); i += 2 {
			k := pairs[i]
			if k == "^C" {
				k = "Ctrl+C"
			}
			keys = append(keys, prefix+k)
		}
	}
	for _, k := range keys {
		if !strings.Contains(help, k) {
			t.Errorf("--help should list %s", k)
		}
	}
}

// TestHelpNamesSubcommandFlags keeps --help's synopses in step with flags
// the subcommands parse, which it has lagged before.
func TestHelpNamesSubcommandFlags(t *testing.T) {
	help := helpText("")
	for _, want := range []string{
		"ccs close [--force | --handover] [--todos move|leave] [--timeout 2m] <name>",
		"ccs restart [--force] [--account <slot>] [--timeout 2m] <name>",
		"[--force] [--timeout 2m]", // ccs switch
		"--resume <id> [--force]",  // ccs launch
		"[--orchestrator <name>] [--json] [--no-save]",
		"--take", "--offline",
		"ccs serve --preview",
		"StopFailure", "ConfigChange",
		"out of date", // ccs hook status
	} {
		if !strings.Contains(help, want) {
			t.Errorf("--help should say %q", want)
		}
	}
	if strings.Contains(help, "install|uninstall [--print]") {
		t.Error("--help offers --print with uninstall, which prints the install text")
	}
}

func TestWithEnvClaudeArgs(t *testing.T) {
	got := withEnvClaudeArgs("  --mcp-config /a.json\t--x ", []string{"--plan"})
	want := []string{"--mcp-config", "/a.json", "--x", "--plan"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := withEnvClaudeArgs("", nil); len(got) != 0 {
		t.Errorf("empty env: got %q", got)
	}
}

func TestEraseSavedLinesAfterClear(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	e := eraseSavedLines{w}
	if n, err := io.WriteString(e, "a\x1b[2Jb"); n != 6 || err != nil { // how bubbletea sends its clears
		t.Fatalf("WriteString = %d, %v; want 6, nil", n, err)
	}
	w.Close()
	got, _ := io.ReadAll(r)
	if string(got) != "a\x1b[2J\x1b[3Jb" {
		t.Errorf("a clear should be followed by an erase of the saved lines, got %q", got)
	}
}

func TestTmuxClearDoesNotScroll(t *testing.T) {
	for _, rows := range []int{1, 35, 53, 71} {
		got := screenClear(rows)
		if got != "\x1b[H"+strings.Repeat("\x1b[2K\x1b[B", rows-1)+"\x1b[2K\x1b[H" {
			t.Errorf("clear %d rows in place and return to the top, got %q", rows, got)
		}
	}
	if got := screenClear(0); got != "\x1b[2J\x1b[3J" {
		t.Errorf("without a pane size: %q", got)
	}
}

func TestProfileChord(t *testing.T) {
	m := initialModel([]listItem{{conv: transcript.Conversation{SessionID: "s"}}}, "", nil)
	m.width, m.height = 200, 30
	m, _ = chordT(m, "q")
	if m.profileStop == nil || !strings.Contains(m.View(), "recording profile") {
		t.Fatalf("^T Q starts recording and says so in the header: %q", m.errorMsg)
	}
	path := m.profilePath
	if filepath.Dir(path) != filepath.Dir(state.UpdateLogPath) {
		t.Errorf("the profile goes beside the logs: %s", path)
	}
	m, _ = chordT(m, "q")
	if m.profileStop != nil || strings.Contains(m.View(), "recording profile") || !strings.Contains(m.errorMsg, path) {
		t.Errorf("^T Q again stops it and says where it is: %q", m.errorMsg)
	}
	if fi, err := os.Stat(path); err != nil || fi.Size() == 0 {
		t.Errorf("profile not written: %v", err)
	}
	if _, err := startProfile(filepath.Join(t.TempDir(), "missing", "cpu.out")); err == nil {
		t.Error("an unwritable path is an error")
	}
}

func TestFocusedCommandHelp(t *testing.T) {
	for command, want := range map[string]string{"serve": "--preview", "hook": "ccs hook status", "mcp": "ccs mcp install"} {
		got := helpText(command)
		if !strings.HasPrefix(got, "Usage: ccs "+command+" ") || !strings.Contains(got, want) || strings.Contains(got, "ccs prune") {
			t.Errorf("%s got %d lines of unrelated or incomplete help", command, strings.Count(got, "\n"))
		}
	}
}

func TestMCPServerArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"--all"}, {"--max-age=7", "--max-size=0", "--exclude=one,two"}} {
		if err := checkMCPServerArgs(args); err != nil {
			t.Errorf("%q: %v", args, err)
		}
	}
	for _, bad := range []string{"instal", "--oops", "--max-age=two", "--max-size=-1", "--max-age=1x"} {
		err := checkMCPServerArgs([]string{"--all", bad})
		if err == nil || !strings.Contains(err.Error(), bad) || !strings.Contains(err.Error(), "ccs mcp --help") {
			t.Errorf("%q should explain how to recover, got %v", bad, err)
		}
	}
}

func TestAgentHelp(t *testing.T) {
	for _, want := range []string{"Fork it (Claude and Codex only)", "Edit its name (Claude only)", "Shrink its file (Claude only)", "Delete it (Claude only)"} {
		if !strings.Contains(helpText(""), want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, kind := range []string{"", transcript.KindCodex, transcript.KindAgy} {
		c := transcript.Conversation{Kind: kind, SessionID: "s", Title: "session", FilePath: "session.jsonl"}
		m := initialModel(buildItems([]transcript.Conversation{c}), "", nil)
		shrink := false
		for _, row := range m.shortcuts() {
			if row[0] == "^X X" {
				shrink = true
			}
		}
		if shrink != (kind == "") {
			t.Errorf("kind %v shrink=%v", c.Kind, shrink)
		}
	}
}
