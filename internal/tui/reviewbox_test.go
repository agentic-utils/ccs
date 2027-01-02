package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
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
		m, cmd := key(m, tea.KeyMsg{Type: tea.KeyShiftTab})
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

func TestInlineReviewOnLineTallerThanPane(t *testing.T) {
	for _, view := range []string{"session", "board"} {
		t.Run(view, func(t *testing.T) {
			m := sessionPRsModel(t)
			posts := stubReview(t, nil)
			m.width, m.height = 80, 24
			if view == "board" {
				m = tap(t, m, keyG)
			}
			fetchPRFiles = func(string) ([]github.PRFile, error) {
				return []github.PRFile{{Path: "long.go", Status: "added", Additions: 1, Patch: "@@ -0,0 +1 @@\n+" + strings.Repeat("x", 2000)}}, nil
			}
			m = tap(t, m, runes("f"), runes("f"), runes("l"), runes("j"), runes("j"), runes("c"))
			if !m.reviewOnLine() {
				t.Fatal("failed to start an inline review")
			}
			m = listType(m, "split this up")
			_, pane := prPane(m)
			v := strings.Join(pane, "\n")
			for _, want := range []string{"▌", "split this up", "enter post it", "╰"} {
				if !strings.Contains(v, want) {
					t.Errorf("missing %q in terminal pane", want)
				}
			}
			s := m.webSnapshot(webSnapReq{force: true, topCols: 80, listCols: 30, paneCols: 49, rows: 24}).screen
			if s == nil || len(s.parts) < 2 {
				t.Fatal("no web diff")
			}
			p := s.parts[1]
			if p.under != 1+diffWrapMax || p.cur < 2 {
				t.Errorf("web draft shown at row %d after %d instead of on long.go line 1", p.cur, p.under)
			}
			if len(p.box) == 0 || p.under+1+len(p.box) > p.at+p.rows || p.cur < p.at || p.cur > p.under {
				t.Errorf("web editor out of view: start %d, rows %d, cursor %d, box %d rows after %d", p.at, p.rows, p.cur, len(p.box), p.under)
			}
			if m.prScr.diffCur != 2 || m.prScr.web.diffCur != 0 {
				t.Fatal("rendering the box moved a reader")
			}
			m = tap(t, m, tea.KeyMsg{Type: tea.KeyEnter})
			want := github.ReviewPost{Kind: github.ReviewLine, URL: boardReady, Body: "split this up", Path: "long.go", Line: 1, Side: "RIGHT", Commit: "abc123"}
			if len(*posts) != 1 || (*posts)[0] != want {
				t.Errorf("wrong target: %+v", *posts)
			}
		})
	}
}

func TestInlineReviewFollowsBrowserTarget(t *testing.T) {
	m := sessionPRsModel(t)
	posts := stubReview(t, nil)
	m = tap(t, m, runes("f"), runes("f"), runes("l"))
	draw := func() *webScreen {
		return m.webSnapshot(webSnapReq{force: true, topCols: 80, listCols: 30, paneCols: 49, rows: 24}).screen
	}
	press := func(k tea.KeyMsg) {
		t.Helper()
		seen := draw().focus
		next, cmd := m.Update(webKeyMsg{key: k, size: webSize{80, 30, 49, 24}, focus: seen, reader: "page"})
		m = runAll(t, next.(model), cmd)
	}
	press(runes("j"))
	press(runes("j"))
	press(runes("c"))
	press(runes("why remove this"))
	if !m.reviewOnLine() {
		t.Fatal("browser failed to open a line review")
	}
	_, pane := prPane(m)
	if !strings.Contains(strings.Join(pane, "\n"), "why remove this") {
		t.Fatal("edit missing from terminal")
	}
	p := m.prPaneParts(m.prPaneWidth(), m.sideRows())[1]
	if p.cur != 2 || p.under != 2 || m.prScr.diffCur != 0 || m.prScr.web.diffCur != 2 {
		t.Fatalf("terminal display %d after %d, cursors %d and %d", p.cur, p.under, m.prScr.diffCur, m.prScr.web.diffCur)
	}
	m.prPages[boardReady].page.Head = "replaced"
	parts := m.prPaneParts(m.prPaneWidth(), m.sideRows())
	if len(parts) != 3 || len(parts[1].box) > 0 || !strings.Contains(strip2(strings.Join(parts[2].lines, " ")), "Commit changed") {
		t.Fatal("draft still pinned to replaced code")
	}
	press(tea.KeyMsg{Type: tea.KeyEnter})
	if len(*posts) > 0 {
		t.Fatal("posted to replaced code")
	}
}
