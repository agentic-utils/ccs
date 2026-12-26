package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// proseEdge is the last column ordinary text reaches in a wide pane: the
// two-column indent, then proseWidth.
const proseEdge = 2 + proseWidth

// numbered is n words, each its own, with a marker word first.
func numbered(marker string, n int) string {
	words := []string{marker}
	for i := range n {
		words = append(words, fmt.Sprintf("%s%02d", marker, i))
	}
	return strings.Join(words, " ")
}

// widest is the widest of lines holding sub, and how many hold it.
func widest(lines []string, sub string) (w, n int) {
	for _, l := range lines {
		if p := strings.TrimRight(strip2(l), " "); strings.Contains(p, sub) {
			w, n = max(w, ansi.StringWidth(p)), n+1
		}
	}
	return w, n
}

// TestProseWrapsSooner: in a wide pane ordinary text wraps at proseWidth;
// code, drawings, tables and tool calls keep the pane's width.
func TestProseWrapsSooner(t *testing.T) {
	const width = 160
	conv := transcript.Conversation{SessionID: "s", Messages: []transcript.Message{
		{Role: "user", Text: numbered("typed", 60)},
		{Role: "user", Text: "<task-notification>\n<summary>" + numbered("note", 18) + "</summary>\n</task-notification>"},
		{Role: "assistant", Text: "# " + numbered("head", 40) + "\n" + numbered("reply", 60) + "\n- " + numbered("item", 60) + "\n> " + numbered("quote", 60) +
			"\n```go\n" + numbered("code", 60) + "\n```\n```\n+--" + strings.Repeat("-", 200) + "+\n```\n| a | b |\n|---|---|\n| " + numbered("cell", 14) + " | " + numbered("col", 14) + " |"},
	}, Tools: []transcript.ToolUse{
		{Name: "Bash", Arg: numbered("tool", 60), At: 3},
		{At: 3, Ask: 1, Answer: true},
	}, Asks: []transcript.Ask{{Answers: []transcript.AskAnswer{{Question: numbered("asked", 40), Answer: "yes"}}}}}
	lines := buildPreviewLines(conv, "", width)
	for _, s := range []string{"typed", "note", "head", "reply", "item", "quote", "asked"} {
		if w, n := widest(lines, s); n < 2 || w > proseEdge || w < proseEdge-12 {
			t.Errorf("%s: %d lines, the widest %d columns; want it wrapped at about %d", s, n, w, proseEdge)
		}
	}
	for _, s := range []string{"code", "+--", "cell", "tool"} {
		if w, _ := widest(lines, s); w < width-16 {
			t.Errorf("%s should keep the pane's width, the widest is %d columns", s, w)
		}
	}
	// Nothing of a note is lost to the narrower measure.
	if all := strip2(strings.Join(lines, " ")); !strings.Contains(all, "note17") {
		t.Error("the note's end is cut")
	}
	// The user's grey row is as wide as the pane.
	for _, l := range lines {
		if strings.HasPrefix(l, userBg) && ansi.StringWidth(l) != width {
			t.Errorf("a user row is %d columns, not the pane's %d: %q", ansi.StringWidth(l), width, strip2(l))
		}
	}
}

// TestProseWidthInASearch: a matching message is drawn as written, its prose
// wrapped as without a search, its code and tables at the pane's width.
func TestProseWidthInASearch(t *testing.T) {
	const width = 160
	text := numbered("reply", 60) + "\n```\n" + numbered("code", 60) + "\n```\n| h | i |\n|---|---|\n| " + numbered("cell", 40) + " | x |\n" + numbered("after", 60) + " needle"
	conv := transcript.Conversation{SessionID: "s", Messages: []transcript.Message{{Role: "assistant", Text: text}}}
	lines, _, _ := buildPreviewFrom(conv, "needle", width, nil)
	for _, s := range []string{"reply", "after"} {
		if w, n := widest(lines, s); n < 2 || w > proseEdge+1 {
			t.Errorf("%s: %d lines, the widest %d", s, n, w)
		}
	}
	for _, s := range []string{"code", "cell"} {
		if w, _ := widest(lines, s); w < width-12 {
			t.Errorf("%s should keep the pane's width, the widest is %d", s, w)
		}
	}
	if hits := hitLinesIn(lines); !slices.Equal(hits, []int{0}) {
		t.Errorf("the hit should be the message's first line: %v", hits)
	}
	if got := selectionText(lines, selPoint{0, 0}, selPoint{len(lines) - 1, 1 << 20}); got != text {
		t.Errorf("copied:\n%q\nwant\n%q", got, text)
	}
}

// TestProseWidthCopiesWhole: every kind of wrapped text copies as one line.
func TestProseWidthCopiesWhole(t *testing.T) {
	typed, reply, item, quote := numbered("typed", 60), numbered("reply", 60), numbered("item", 60), numbered("quote", 60)
	conv := transcript.Conversation{SessionID: "s", Cwd: "/p", Messages: []transcript.Message{
		{Role: "user", Text: typed}, {Role: "assistant", Text: reply + "\n- " + item + "\n> " + quote},
	}}
	m := selModel(conv)
	m.width = 220
	lines := m.previewLines()
	got := selectionText(lines, selPoint{0, 0}, selPoint{len(lines) - 1, 1 << 20})
	if want := typed + "\n\n" + reply + "\n- " + item + "\n▎ " + quote; got != want {
		t.Errorf("copied:\n%q\nwant\n%q", got, want)
	}
}

// TestNarrowPaneUnchanged: up to the width the measure needs, a line still
// runs to the pane's edge.
func TestNarrowPaneUnchanged(t *testing.T) {
	text := strings.Repeat("ab ", 200)
	for _, width := range []int{60, 80, 100, proseWidth + 3} {
		w, _ := widest(renderBody(text, "", width), "ab")
		if w < width-4 {
			t.Errorf("%d columns: the widest line is %d", width, w)
		}
	}
}

// TestQuestionProseWidth: a question, its descriptions and its notes wrap at
// the measure; the box and its rules stay as wide as the pane.
func TestQuestionProseWidth(t *testing.T) {
	h := mcp.HeldPrompt{ID: "p", Tool: "AskUserQuestion", Questions: []mcp.HeldQuestion{{
		Question: numbered("asked", 40), Options: []string{"One", "Two"}, Descriptions: []string{numbered("desc", 30), ""}}}}
	const width = 140
	m := model{menus: map[string]*heldMenu{"p": newHeldMenu("p")}}
	lines := m.menuLines(h, width, true)
	for _, s := range []string{"asked", "desc"} {
		if w, n := widest(lines, s); n < 2 || w > proseWidth {
			t.Errorf("%s: %d lines, the widest %d", s, n, w)
		}
	}
	// A description that fitted two of the pane's lines is still whole.
	if !strings.Contains(strip2(strings.Join(lines, "\n")), "desc29") {
		t.Errorf("the description lost its end:\n%s", strip2(strings.Join(lines, "\n")))
	}
	if w, _ := widest(lines, "──"); w != width {
		t.Errorf("the rule is %d columns, not the box's %d", w, width)
	}
}

// TestPRPageProseWidth: ^G's description and comments use the same measure.
func TestPRPageProseWidth(t *testing.T) {
	var m model
	var c prPageCache
	m.drawActivity(&c, github.PRPage{Comments: []github.PRComment{{Author: "ana", Body: numbered("said", 60)}}}, 160)
	lines := c.act
	if w, n := widest(lines, "said"); n < 2 || w > proseEdge+3 {
		t.Errorf("a comment: %d lines, the widest %d", n, w)
	}
}
