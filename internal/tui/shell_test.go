package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/transcript"
)

func shellConv(lines int) transcript.Conversation {
	var out strings.Builder
	for i := range lines {
		fmt.Fprintf(&out, "row %d\n", i+1)
	}
	return transcript.Conversation{SessionID: "s", Messages: []transcript.Message{
		{Role: "user", Text: "hi", Ts: "2026-01-02T10:00:00Z"},
		{Role: "assistant", Text: "hello", Ts: "2026-01-02T10:00:01Z"},
		{Role: "user", Text: "<bash-input>seq 1 60</bash-input>", Ts: "2026-01-02T10:00:02Z"},
		{Role: "user", Text: "<bash-stdout>" + out.String() + "</bash-stdout><bash-stderr></bash-stderr>", Ts: "2026-01-02T10:00:03Z"},
		{Role: "assistant", Text: "after", Ts: "2026-01-02T10:00:04Z"},
	}}
}

func previewText(conv transcript.Conversation, query string) string {
	lines, _ := buildPreview(conv, query, 80)
	return strip2(strings.Join(lines, "\n"))
}

func TestShellCommandInThePreview(t *testing.T) {
	conv := shellConv(60)
	conv.FoldSteps = true
	v := previewText(conv, "")
	if strings.Contains(v, "bash-") {
		t.Errorf("the record's own names show:\n%s", v)
	}
	if !strings.Contains(v, "! seq 1 60") || !strings.Contains(v, "  ⎿  row 1\n     row 2\n     row 3\n     57 more lines ›") || strings.Contains(v, "row 4") {
		t.Errorf("the command, then the output's first lines:\n%s", v)
	}
	conv.FoldSteps = false // ^T S
	if v = previewText(conv, ""); !strings.Contains(v, "row 60") || strings.Contains(v, "more lines") {
		t.Errorf("^T S shows it all:\n%s", v)
	}
	conv.FoldSteps = true
	if v = previewText(conv, "row"); !strings.Contains(v, "row 60") {
		t.Errorf("so does a search that finds it:\n%s", v)
	}
	if v = previewText(shellConv(4), ""); !strings.Contains(v, "row 4") || strings.Contains(v, "more line") {
		t.Errorf("one line more isn't worth hiding:\n%s", v)
	}
	conv = shellConv(0)
	if v = previewText(conv, ""); !strings.Contains(v, "! seq 1 60") || !strings.Contains(v, "⎿  (no output)") {
		t.Errorf("no output says so:\n%s", v)
	}
	conv.Messages[3].Text = "<bash-stdout></bash-stdout><bash-stderr>no such file\n</bash-stderr>"
	if v = previewText(conv, ""); !strings.Contains(v, "⎿  no such file") {
		t.Errorf("an error is output too:\n%s", v)
	}
	conv.Messages = append(conv.Messages[:2], transcript.Message{Role: "user", Text: "<user_shell_command>\n<command>\nmake\n</command>\n<result>\nExit code: 2\nDuration: 0.1 seconds\nOutput:\nbroken\n</result>\n</user_shell_command>"})
	if v = previewText(conv, ""); !strings.Contains(v, "! make") || !strings.Contains(v, "⎿  broken") || !strings.Contains(v, "exit 2") {
		t.Errorf("Codex's, with how it ended:\n%s", v)
	}
}

func TestClickOpensShellOutput(t *testing.T) {
	m := initialModel(buildItems([]transcript.Conversation{shellConv(60)}), "", nil)
	m.width, m.height, m.foldSteps = 140, 40, true
	id := -1
	for _, l := range m.previewLines() {
		if f, ok := foldIn(l); ok {
			id = f
		}
	}
	if id < 0 {
		t.Fatal("no line to click")
	}
	m.toggleStepFold(id)
	v := strip2(strings.Join(m.previewLines(), "\n"))
	if !strings.Contains(v, "row 60") || !strings.Contains(v, "show less ⌄") {
		t.Errorf("a click opens it:\n%s", v)
	}
	m.toggleStepFold(id)
	if v = strip2(strings.Join(m.previewLines(), "\n")); strings.Contains(v, "row 60") {
		t.Error("and closes it again")
	}
}

// A part of a long conversation never starts between a command and its
// output, which are drawn joined.
func TestPreviewPartKeepsShellOutputWithItsCommand(t *testing.T) {
	conv := shellConv(3)
	for _, fold := range []bool{true, false} {
		conv.FoldSteps = fold
		if got := cutBefore(conv, 3); got > 2 {
			t.Errorf("fold %v: cut at %d, after the command", fold, got)
		}
	}
}
