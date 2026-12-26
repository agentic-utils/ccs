package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// prPane is the right pane's rows as drawn, and the list's.
func prPane(m model) (list, pane []string) {
	for _, l := range strings.Split(m.View(), "\n")[2 : 2+m.sideRows()] {
		list = append(list, ansi.Strip(ansi.Truncate(l, m.prListWidth(), "")))
		pane = append(pane, ansi.Strip(ansi.TruncateLeft(l, m.prListWidth()+1, "")))
	}
	return list, pane
}

// A comment is written in the right pane, its text wrapped so all of a few
// lines shows, and the screen keeps its size.
func TestReviewBoxIsInThePaneAndWraps(t *testing.T) {
	for _, h := range []int{54, 24} {
		m := reviewModel(t)
		m.height = h
		m = typeIn(m, "c")
		m = typeIn(m, "first words of a comment "+strings.Repeat("that goes on and on ", 8)+"to its last words")
		list, pane := prPane(m)
		in := strings.Join(pane, "\n")
		for _, want := range []string{"╭", "comment on ", "first words", "last words", "enter post it", "esc drop it", "╰"} {
			if !strings.Contains(in, want) {
				t.Errorf("%d rows: no %q in the pane:\n%s", h, want, in)
			}
		}
		if strings.Contains(strings.Join(list, "\n"), "comment on ") {
			t.Error("nothing of it is under the list")
		}
		if got := lipgloss.Height(m.View()); got != h {
			t.Errorf("%d rows drawn of %d", got, h)
		}
		if m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlU}); !strings.Contains(strip2(m.View()), "type it, then enter") {
			t.Error("cleared, it says what to do")
		}
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
		if _, pane = prPane(m); !strings.Contains(strings.Join(pane, "\n"), "type it first") {
			t.Error("what it says is beside it")
		}
	}
}

// A comment on a line of the diff is written right under that line, and the
// cursor covers nothing of a hunk header.
func TestLineCommentBoxIsUnderItsLine(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	stubFiles(t)
	for _, h := range []int{54, 18} {
		m := listModel(t)
		m.height = h
		m = openBoardKey(t, m)
		m, cmd := key(m, tea.KeyMsg{Type: tea.KeyTab})
		m = runAll(t, m, cmd)
		m, cmd = key(m, tea.KeyMsg{Type: tea.KeyEnter})
		m = runAll(t, m, cmd)
		m, _ = key(m, runes("j"))
		if _, pane := prPane(m); !strings.Contains(strings.Join(pane, "\n"), "▌@@ -") {
			t.Errorf("the hunk header is whole under the cursor:\n%s", strings.Join(pane, "\n"))
		}
		m, _ = key(m, runes("j"))
		m, _ = key(m, runes("c"))
		_, pane := prPane(m)
		for i, l := range pane {
			if strings.HasPrefix(l, "▌") {
				if i+2 >= len(pane) || !strings.Contains(pane[i+1], "╭") || !strings.Contains(pane[i+2], "comment on ") {
					t.Errorf("%d rows: the box isn't under its line:\n%s", h, strings.Join(pane, "\n"))
				}
			}
		}
		if !strings.Contains(strings.Join(pane, "\n"), "╰") {
			t.Errorf("%d rows: the box is cut:\n%s", h, strings.Join(pane, "\n"))
		}
	}
}

// A rule sets the PR screen's foot apart from the list and the pane.
func TestPRScreenFootHasARule(t *testing.T) {
	m := reviewModel(t)
	lines := strings.Split(strip2(m.View()), "\n")
	if l := lines[2+m.sideRows()]; !strings.HasPrefix(l, "───") || !strings.Contains(l, "┴") || ansi.StringWidth(l) != m.width {
		t.Errorf("%q", l)
	}
}
