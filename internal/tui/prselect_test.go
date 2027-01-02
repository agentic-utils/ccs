package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
)

// stubCopy records what is copied.
func stubCopy(t *testing.T) *[]string {
	t.Helper()
	t.Setenv("SSH_TTY", "")
	old := pbcopy
	var got []string
	pbcopy = func(s string) error { got = append(got, s); return nil }
	t.Cleanup(func() { pbcopy = old })
	return &got
}

// paneCell is the screen cell where want starts in the right pane.
func paneCell(t *testing.T, m model, want string) (x, y int) {
	t.Helper()
	left := m.prListWidth() + 1
	for y, l := range strings.Split(strip2(m.View()), "\n") {
		pane := ansi.Cut(l, left, m.width)
		if i := strings.Index(pane, want); i >= 0 {
			return left + ansi.StringWidth(pane[:i]), y
		}
	}
	t.Fatalf("%q isn't in the pane:\n%s", want, strip2(m.View()))
	return 0, 0
}

// dragOver drags from (x, y) to (x2, y2) and lets go.
func dragOver(t *testing.T, m model, x, y, x2, y2 int) model {
	t.Helper()
	m, _ = mouse(m, x, y, tea.MouseActionPress)
	m, _ = mouse(m, x2, y2, tea.MouseActionMotion)
	m, cmd := mouse(m, x2, y2, tea.MouseActionRelease)
	return runAll(t, m, cmd)
}

func wantCopied(t *testing.T, got *[]string, want string) {
	t.Helper()
	if n := len(*got); n == 0 || (*got)[n-1] != want {
		t.Errorf("copied %q, want %q", *got, want)
	}
}

// A drag over the description or the activity copies it as a drag in a
// conversation does: wrapped lines joined, the indent and marks left out.
func TestDragCopiesFromAPRPage(t *testing.T) {
	got := stubCopy(t)
	long := strings.TrimSpace(strings.Repeat("alpha beta gamma ", 14)) + " omega"
	p := longPage(boardReady, 1, 1)
	p.Body = "First " + long + "\n\n- a point"
	p.Comments[0].Body = "Said " + long
	p.Threads = []github.PRThread{{Path: "widget.go", Line: 2, Comments: []github.PRComment{{Author: "dave", Body: "Note " + long, At: "2026-01-02T09:10:00Z"}}}}
	m := openPage(t, p, 190, 53)
	m = tap(t, m, runes("d"))
	left := m.prListWidth() + 1

	_, y := paneCell(t, m, "First alpha")
	_, y2 := paneCell(t, m, "a point")
	m = dragOver(t, m, left, y, m.width-3, y2)
	wantCopied(t, got, "First "+long+"\n\n- a point")
	if v := m.View(); !strings.Contains(v, "\033[7mFirst alpha") || !strings.Contains(strip2(v), "copied ") {
		t.Error("what was copied stays drawn as selected, and ccs says it copied it")
	}
	if m.prScr.pane {
		t.Error("a drag is not a click: the keys stay with the list")
	}

	m = tap(t, m, runes("d"))
	for _, first := range []string{"Said ", "Note "} { // a comment, and one in a thread, past its ┃
		_, y = paneCell(t, m, first+"alpha")
		_, y2 = paneCell(t, m, "omega")
		for paneY := y; ; paneY++ {
			if l := strings.Split(strip2(m.View()), "\n")[paneY]; strings.Contains(l, "omega") {
				y2 = paneY
				break
			}
		}
		m = dragOver(t, m, left, y, m.width-3, y2)
		wantCopied(t, got, first+long)
	}
	if m, _ = key(m, runes("j")); m.sel.shown {
		t.Error("any key clears the selection")
	}
}

// Backwards, and from the middle of a line.
func TestDragBackwardsInAPRPage(t *testing.T) {
	got := stubCopy(t)
	p := longPage(boardReady, 1, 1)
	p.Body = "one two three"
	m := openPage(t, p, 190, 53)
	m = tap(t, m, runes("d"))
	x, y := paneCell(t, m, "one two three")
	dragOver(t, m, x+6, y, x+4, y)
	wantCopied(t, got, "two")
}

// diffModel is the PR screen on the diff of one file with patch.
func diffModel(t *testing.T, patch string, w, h int) model {
	t.Helper()
	stubBoard(t, false)
	stubPage(t)
	old := fetchPRFiles
	fetchPRFiles = func(string) ([]github.PRFile, error) {
		return []github.PRFile{{Path: "pkg/widget.go", Status: "modified", Additions: 3, Deletions: 1, Patch: patch}}, nil
	}
	t.Cleanup(func() { fetchPRFiles = old })
	m := listModel(t)
	m.width, m.height = w, h
	m = openBoardKey(t, m)
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyShiftTab})
	return runAll(t, m, cmd)
}

// A drag over the diff copies the code alone: no line numbers, no + or -,
// no thread's border, a wrapped line whole with every space it has.
func TestDragCopiesCodeFromADiff(t *testing.T) {
	got := stubCopy(t)
	long := "    call(" + strings.Repeat("abcdef,  ", 30) + "last)"
	m := diffModel(t, "@@ -1,3 +1,4 @@\n-old line\n+func f() {\n+"+long+"\n+\n }\n last", 120, 50)
	left := m.prListWidth() + 1
	_, y := paneCell(t, m, "+func f() {")
	_, y2 := paneCell(t, m, " last")
	for i, l := range strings.Split(strip2(m.View()), "\n") {
		if strings.HasSuffix(strings.TrimRight(strings.TrimRight(l, "┃│"), " "), " }") {
			y2 = i
		}
	}
	m = dragOver(t, m, left, y, m.width-3, y2)
	if len(*got) != 1 || !strings.HasPrefix((*got)[0], "func f() {\n"+long+"\n") || !strings.HasSuffix((*got)[0], "\n\n}") {
		t.Errorf("copied %q", *got)
	}
	if strings.Contains(m.View(), "\033[7m+") {
		t.Error("the sign isn't copied, so it isn't drawn as selected")
	}
	if m.prScr.diffCur != 0 {
		t.Error("a drag leaves the diff's cursor alone")
	}

	_, y = paneCell(t, m, "Name this better.") // a thread in the diff
	dragOver(t, m, left, y-1, m.width-3, y)
	if n := len(*got); n != 2 || strings.ContainsAny((*got)[1], "┃▌") || !strings.HasSuffix((*got)[1], "\nName this better.") {
		t.Errorf("copied %q", *got)
	}

	_, y = paneCell(t, m, "M pkg/widget.go")
	dragOver(t, m, left, y, m.width-3, y)
	wantCopied(t, got, "pkg/widget.go")
}

// A drag past the edge scrolls the section it began in, and only that one.
func TestDragPastTheEdgeOfAPRSection(t *testing.T) {
	got := stubCopy(t)
	m := openPage(t, longPage(boardReady, 60, 60), 190, 53)
	m = tap(t, m, runes("d"))
	v := m.pageView(m.prPaneWidth(), m.prBodyRows())
	x := m.prListWidth() + 5
	desc := sideHead + 1 + len(v.head)

	m, _ = mouse(m, x, desc, tea.MouseActionPress)
	for i := 0; i < 4; i++ {
		m, _ = mouse(m, x+i, sideHead+1+v.top()+4, tea.MouseActionMotion) // over the activity
	}
	if m.prScr.descScroll != 4 || m.prScr.pageScroll != 0 {
		t.Errorf("the description scrolls, a line a move: %d, the activity %d", m.prScr.descScroll, m.prScr.pageScroll)
	}
	m, cmd := mouse(m, x+3, m.height-1, tea.MouseActionRelease)
	m = runAll(t, m, cmd)
	if len(*got) != 1 || strings.Contains((*got)[0], "activity") || strings.Count((*got)[0], "\n") < v.descRows {
		t.Errorf("only the description is copied: %q", *got)
	}

	m = tap(t, m, runes("d"))
	v = m.pageView(m.prPaneWidth(), m.prBodyRows())
	act := sideHead + 1 + v.top() + 1
	m, _ = mouse(m, x, act+2, tea.MouseActionPress)
	for i := 0; i < 3; i++ {
		m, _ = mouse(m, x+i, m.height-1, tea.MouseActionMotion)
	}
	if m.prScr.pageScroll != 3 || m.prScr.descScroll != 4 {
		t.Errorf("the activity scrolls down: %d, the description %d", m.prScr.pageScroll, m.prScr.descScroll)
	}
	for i := 0; i < 5; i++ {
		m, _ = mouse(m, x+i, 0, tea.MouseActionMotion)
	}
	if m.prScr.pageScroll != 0 {
		t.Errorf("and back up, stopping at its top: %d", m.prScr.pageScroll)
	}
}

// In the diff a drag stops scrolling once its last line is in view.
func TestDragPastTheEndOfADiff(t *testing.T) {
	var p strings.Builder
	p.WriteString("@@ -0,0 +1,80 @@")
	for i := 0; i < 80; i++ {
		fmt.Fprintf(&p, "\n+line %d", i)
	}
	m := diffModel(t, p.String(), 120, 40)
	x := m.prListWidth() + 20
	m, _ = mouse(m, x, sideHead+4, tea.MouseActionPress)
	for i := 0; i < 200; i++ {
		m, _ = mouse(m, x+i%2, m.height-1, tea.MouseActionMotion)
	}
	lines, _, _ := m.diffLines(m.prPaneWidth())
	if want := len(lines) - m.prBodyRows(); m.prScr.diffScroll != want {
		t.Errorf("scrolled to %d of %d lines, want %d", m.prScr.diffScroll, len(lines), want)
	}
}

// Something new read while the button is down: the selection stays on its
// text, below what came in.
func TestSelectionStaysOnItsTextAsActivityComesIn(t *testing.T) {
	got := stubCopy(t)
	p := longPage(boardReady, 1, 3)
	p.Comments[1].Body = "the one wanted"
	m := openPage(t, p, 190, 53)
	x, y := paneCell(t, m, "the one wanted")
	m, _ = mouse(m, x, y, tea.MouseActionPress)
	m, _ = mouse(m, x+6, y, tea.MouseActionMotion)
	q := p
	q.Comments = append([]github.PRComment{{Author: "zoe", Body: "newer", At: "2027-01-02T09:00:00Z"}}, p.Comments...)
	q.Fetched = p.Fetched.Add(1)
	res, _ := m.Update(prPageMsg{url: boardReady, page: q})
	m = res.(model)
	if !strings.Contains(m.View(), "\033[7mthe one\033[0m") {
		t.Error("still drawn on its text")
	}
	m, cmd := mouse(m, x+6, y, tea.MouseActionRelease)
	runAll(t, m, cmd)
	wantCopied(t, got, "the one")
}

// No mark ever reaches the screen.
func TestPRPaneDrawsNoMarks(t *testing.T) {
	for _, w := range []int{80, 190} {
		p := longPage(boardReady, 30, 5)
		p.Comments[0].Body = strings.Repeat("wrapped words ", 40)
		m := openPage(t, p, w, 40)
		if strings.ContainsAny(m.View(), "\x1c\x1d\x1e\x1f") {
			t.Errorf("a mark on the page at %d columns", w)
		}
		m = diffModel(t, "@@ -1 +1 @@\n+"+strings.Repeat("x y ", 90), w, 40)
		if strings.ContainsAny(m.View(), "\x1c\x1d\x1e\x1f") {
			t.Errorf("a mark in the diff at %d columns", w)
		}
	}
}
