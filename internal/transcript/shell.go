package transcript

import (
	"html"
	"regexp"
	"strconv"
	"strings"
)

// ShellRun is a ! command the user ran in a session's tab, as its CLI
// recorded it. Claude Code writes the command and its output as two user
// lines (Cmd, then Ran with the output); Codex writes both in one.
type ShellRun struct {
	Cmd      string // "" on Claude Code's output line
	Ran      bool   // it holds the output, which may be empty
	Out, Err string // Codex records the two together, as Out
	Exit     int    // Codex only: Claude Code doesn't record it
}

var codexShellRun = regexp.MustCompile(`(?s)^<user_shell_command>\s*<command>\n?(.*?)\n?</command>\s*<result>\n?(.*?)\n?</result>\s*</user_shell_command>$`)

// ShellParts reads a user message's text as a ! command or its output.
// Claude Code escapes the output (&lt;), so it's unescaped, then cleaned:
// decoding can make a control code.
func ShellParts(text string) (ShellRun, bool) {
	text = strings.TrimSpace(text)
	switch {
	case strings.HasPrefix(text, "<bash-input>"):
		return ShellRun{Cmd: tagText(text, "bash-input")}, true
	case strings.HasPrefix(text, "<bash-stdout>"), strings.HasPrefix(text, "<bash-stderr>"):
		part := func(tag string) string {
			_, s, _ := strings.Cut(text, "<"+tag+">")
			s, _, _ = strings.Cut(s, "</"+tag+">")
			return shellLines(DecodeClean(html.UnescapeString(s)))
		}
		return ShellRun{Ran: true, Out: part("bash-stdout"), Err: part("bash-stderr")}, true
	}
	m := codexShellRun.FindStringSubmatch(text)
	if m == nil {
		return ShellRun{}, false
	}
	run := ShellRun{Cmd: strings.TrimSpace(m[1]), Ran: true, Out: m[2]}
	if facts, out, ok := strings.Cut(m[2]+"\n", "Output:\n"); ok {
		run.Out = out
		if _, code, ok := strings.Cut(facts, "Exit code: "); ok {
			code, _, _ = strings.Cut(code, "\n")
			run.Exit, _ = strconv.Atoi(strings.TrimSpace(code))
		}
	}
	run.Out = shellLines(run.Out)
	return run, true
}

// shellLines is output less the blank lines round it, its first line's own
// indent kept.
func shellLines(s string) string {
	s = strings.TrimRight(s, " \t\n")
	for {
		first, rest, ok := strings.Cut(s, "\n")
		if !ok || strings.TrimSpace(first) != "" {
			return s
		}
		s = rest
	}
}

// ShellOutput: msg is Claude Code's output line, drawn joined to the command
// before it.
func ShellOutput(msg Message) bool {
	if msg.Role != "user" {
		return false
	}
	run, ok := ShellParts(msg.Text)
	return ok && run.Cmd == "" && run.Ran
}
