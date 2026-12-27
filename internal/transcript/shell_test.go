package transcript

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const codexShell = "<user_shell_command>\n<command>\nmake test\n</command>\n<result>\nExit code: 2\nDuration: 0.1234 seconds\nOutput:\none\ntwo <b>\n</result>\n</user_shell_command>"

func TestShellParts(t *testing.T) {
	for _, c := range []struct {
		name, text string
		want       ShellRun
	}{
		{"claude's command", "<bash-input>seq 1 3 > x</bash-input>", ShellRun{Cmd: "seq 1 3 > x"}},
		{"its output, unescaped", "<bash-stdout>1\n  &lt;2&gt; &amp;&amp;\n</bash-stdout><bash-stderr>oh no\n</bash-stderr>", ShellRun{Ran: true, Out: "1\n  <2> &&", Err: "oh no"}},
		{"no output", "<bash-stdout></bash-stdout><bash-stderr></bash-stderr>", ShellRun{Ran: true}},
		{"an escaped control code stays out", "<bash-stdout>a&#27;[31mb</bash-stdout>", ShellRun{Ran: true, Out: "ab"}},
		{"codex's, both in one", codexShell, ShellRun{Cmd: "make test", Ran: true, Out: "one\ntwo <b>", Exit: 2}},
	} {
		got, ok := ShellParts(c.text)
		if !ok || got != c.want {
			t.Errorf("%s: %+v %v, want %+v", c.name, got, ok, c.want)
		}
	}
	for _, text := range []string{"run <bash-input>ls</bash-input>", "<system-reminder>x</system-reminder>", "", "ls"} {
		if _, ok := ShellParts(text); ok {
			t.Errorf("%q isn't a shell command", text)
		}
	}
}

// A ! command is the user's own, so it's never folded among an agent's steps.
func TestShellCommandsAreNotSteps(t *testing.T) {
	for _, text := range []string{"<bash-input>ls</bash-input>", "<bash-stdout>x</bash-stdout><bash-stderr></bash-stderr>", codexShell} {
		if k := MsgStep(Message{Role: "user", Text: text}); k != StepAnchor {
			t.Errorf("%q folds as %v", text, k)
		}
	}
}

func TestCodexKeepsCodePrompts(t *testing.T) {
	const ts = "2026-12-11T10:00:00Z"
	for _, prompt := range []string{`<input name="search">`, "<div>why is this hidden?</div>", ">>> import sys", ">>> 2 * 3", "<Button type=\"submit\">Run</Button>", "<!DOCTYPE html>\n<html></html>", ">>> print(42)", ">>> x = 2\n>>> x + 3"} {
		path := writeRolloutLines(t,
			codexLine(ts, "session_meta", map[string]any{"id": "01a264de-0000-7000-8000-000000000001", "cwd": "/tmp/made-up", "source": "cli"}),
			codexUser(ts, "# AGENTS.md instructions for /p\nHidden setup"),
			codexUser(ts, "<environment_context>Hidden env</environment_context>"),
			codexUser(ts, "<app_context>Hidden app</app_context>"),
			codexUser(ts, ">>> BEGIN RETAINED  INSTRUCTIONS (1/2)\nHidden setup"),
			codexUser(ts, "<meta>Hidden setup</meta>"),
			codexUser(ts, ">>> BEGIN RETAINED INSTRUCTIONS\nHidden setup\n<<< END RETAINED INSTRUCTIONS"),
			codexUser(ts, prompt))
		c, err := ParseCodexFile(path, time.Time{}, 0)
		if err != nil || c == nil {
			t.Errorf("missing prompt %q, conversation %v: %v", prompt, c, err)
			continue
		}
		if len(c.Messages) != 1 || c.Messages[0].Text != prompt || MsgStep(c.Messages[0]) != StepAnchor || GetTopic(*c) != prompt || !strings.Contains(SearchTextOf(*c), prompt) || strings.Contains(SearchTextOf(*c), "Hidden setup") {
			t.Errorf("prompt %q: messages %v, topic %q", prompt, c.Messages, GetTopic(*c))
		}
	}
}

func TestCodexKeepsShellCommands(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-2026-01-02T03-04-05-0199aaaa-bbbb-7ccc-8ddd-eeeeffff0001.jsonl")
	line := func(text string) string {
		return `{"timestamp":"2026-01-02T03:04:06Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"` + strings.ReplaceAll(text, "\n", `\n`) + `"}]}}` + "\n"
	}
	body := `{"timestamp":"2026-01-02T03:04:05Z","type":"session_meta","payload":{"id":"0199aaaa-bbbb-7ccc-8ddd-eeeeffff0001","cwd":"/p","source":"cli"}}` + "\n" +
		line("<environment_context>x</environment_context>") + line(codexShell)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	conv, err := ParseCodexFile(path, time.Time{}, 1<<30)
	if err != nil || conv == nil {
		t.Fatal(conv, err)
	}
	if len(conv.Messages) != 1 || conv.Messages[0].Text != codexShell {
		t.Fatalf("the command alone is kept: %+v", conv.Messages)
	}
	if got := GetTopic(*conv); got != "! make test" {
		t.Errorf("topic %q", got)
	}
}
