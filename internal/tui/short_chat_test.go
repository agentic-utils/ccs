package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// shortChat is a conversation of n replies, a line each and a blank between.
func shortChat(n int) transcript.Conversation {
	c := transcript.Conversation{SessionID: "s", Cwd: "/p", Messages: []transcript.Message{{Role: "user", Text: "the question", Ts: "2026-11-02T10:00:00Z"}}}
	for i := range n {
		c.Messages = append(c.Messages, transcript.Message{Role: "assistant", Text: fmt.Sprintf("reply %d ends", i), Ts: "2026-11-02T10:01:00Z"})
	}
	return c
}

// lastRow is the screen row a conversation's last text is on when its last
// line is on the pane's bottom row (a reply ends with a blank line).
func lastRow(m model) int {
	top, rows, _ := m.msgArea()
	y, lines := top+rows-1, m.previewLines()
	for i := len(lines) - 1; i > 0 && strings.TrimSpace(strip2(lines[i])) == ""; i-- {
		y--
	}
	return y
}

// A conversation shorter than the pane sits at its bottom, the empty rows
// under the heading; the heading stays where it is.
func TestShortConversationSitsAtTheBottom(t *testing.T) {
	for _, h := range []int{24, 40, 53} {
		m := selModel(shortChat(2))
		m.height = h
		_, y := screenOf(t, m, "reply 1 ends")
		if y != lastRow(m) {
			t.Errorf("%d rows: the last line is on row %d, want %d:\n%s", h, y, lastRow(m), strip2(m.View()))
		}
		if lines := strings.Split(strip2(m.View()), "\n"); len(lines) > h {
			t.Errorf("%d rows drawn on a %d-row screen", len(lines), h)
		}
	}
}

// As replies arrive the last line stays on the bottom row, before the
// conversation fills the pane and after.
func TestGrowingPastThePaneNeverJumps(t *testing.T) {
	filled := false
	for n := 1; n < 40; n++ {
		m := selModel(shortChat(n))
		_, rows, _ := m.msgArea()
		if _, y := screenOf(t, m, fmt.Sprintf("reply %d ends", n-1)); y != lastRow(m) {
			t.Fatalf("with %d replies the last line is on row %d, want %d", n, y, lastRow(m))
		}
		filled = filled || len(m.previewLines()) > rows
	}
	if !filled {
		t.Error("the test never filled the pane")
	}
}

// Every line of a short conversation is under the pointer where it is drawn,
// so a drag copies what it covers; from the empty rows it starts at the top.
func TestDragOnAShortConversation(t *testing.T) {
	m := selModel(shortChat(3))
	drag := func(m model, x, y, tox, toy int) string {
		m, _ = mouse(m, x, y, tea.MouseActionPress)
		m, _ = mouse(m, tox, toy, tea.MouseActionMotion)
		return selectionText(m.previewLines(), m.sel.a, m.sel.h)
	}
	x, y := screenOf(t, m, "reply 1 ends")
	if got := drag(m, x, y, x+6, y); got != "reply 1" {
		t.Errorf("copied %q", got)
	}
	top, _, left := m.msgArea()
	if got := drag(m, left+5, top+1, x+6, y); !strings.HasPrefix(got, "the question") || !strings.HasSuffix(got, "reply 1") {
		t.Errorf("from the empty rows: copied %q", got)
	}
}

// A click lands on the link and the fold it is on.
func TestClicksOnAShortConversation(t *testing.T) {
	c := shortChat(1)
	c.Messages = append(c.Messages, transcript.Message{Role: "assistant", Text: "see https://example.com/a now"})
	m := selModel(c)
	x, y := screenOf(t, m, "https://example.com/a")
	m.clickPreview(x+3, y)
	if m.linkPending != "https://example.com/a" {
		t.Errorf("the link under the click: %q", m.linkPending)
	}

	m = selModel(foldConv())
	m.foldSteps = true
	last := m.previewLines()[len(m.previewLines())-1]
	x, y = screenOf(t, m, "3 steps")
	if m.clickPreview(x, y); len(m.openSteps[m.selectedSession()]) != 1 {
		t.Error("the click on the fold didn't open it")
	}
	screen := strings.Split(m.renderPreview(m.filtered[0], m.previewRenderHeight()), "\n")
	if got := screen[len(screen)-1]; len(screen) != m.previewRenderHeight() || strip2(got) != strip2(last) {
		t.Errorf("opened, the last line moved: %d rows ending %q, want %q", len(screen), strip2(got), strip2(last))
	}
}

// A search's results start at the top, as before.
func TestSearchResultsStayAtTheTop(t *testing.T) {
	m := selModel(shortChat(2))
	m.textInput.SetValue("question")
	top, _, _ := m.msgArea()
	if _, y := screenOf(t, m, "the question"); y > top+1 {
		t.Errorf("the first result is on row %d, the pane starts at %d", y, top)
	}
}
