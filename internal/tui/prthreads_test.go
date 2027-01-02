package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
)

// said is a made-up thread of one comment.
func said(id, path string, line int, body string) github.PRThread {
	return github.PRThread{ID: id, Path: path, Line: line, OriginalLine: line, Side: "RIGHT",
		Comments: []github.PRComment{{Author: "dave", Body: body, At: "2026-01-02T09:10:00Z"}}}
}

// threadsDiff opens the ready PR's diff, w by h with the pane focused, with
// these files and threads.
func threadsDiff(t *testing.T, w, h int, files []github.PRFile, threads ...github.PRThread) model {
	t.Helper()
	stubBoard(t, false)
	oldPage, oldFiles := fetchPRPage, fetchPRFiles
	fetchPRPage = func(u, _ string, _ bool) (github.PRPage, error) {
		return github.PRPage{URL: u, Author: "alice", UpdatedAt: boardUpdated, Head: "abc123", Fetched: time.Now(), Threads: threads}, nil
	}
	fetchPRFiles = func(string) ([]github.PRFile, error) { return files, nil }
	t.Cleanup(func() { fetchPRPage, fetchPRFiles = oldPage, oldFiles })
	m := listModel(t)
	m.width, m.height = w, h
	m = openBoardKey(t, m)
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m, cmd := key(m, runes("n"))
	return runAll(t, m, cmd)
}

// diffText is the whole diff stream as text, whatever is in view.
func diffText(m model) string {
	lines, _, _ := m.diffLines(m.prPaneWidth())
	lines = append([]string(nil), lines...)
	for i, l := range lines {
		lines[i] = cleanLine(l)
	}
	return strip2(strings.Join(lines, "\n"))
}

func inOrder(t *testing.T, text string, want ...string) {
	t.Helper()
	at := 0
	for _, s := range want {
		i := strings.Index(text[at:], s)
		if i < 0 {
			t.Fatalf("%q missing, or before what it follows:\n%s", s, text)
		}
		at += i + len(s)
	}
}

const threadPatch = "@@ -1,3 +1,4 @@\n-old line\n+new line\n+another\n same\n last"

// Every unresolved thread is drawn whole, wherever GitHub puts it: none is
// left out for want of a line, a patch or a file.
func TestDiffDrawsEveryUnresolvedThread(t *testing.T) {
	left := said("left", "a.go", 1, "why drop this")
	left.Side = "LEFT"
	ranged := said("range", "a.go", 3, "these two")
	ranged.StartLine = 2
	outdated := said("old", "a.go", 0, "still wrong")
	outdated.Outdated, outdated.OriginalLine, outdated.Hunk = true, 40, "@@ -39 +39 @@\n before\n+was here"
	whole := said("file", "a.go", 0, "split this file")
	whole.WholeFile = true
	outside := said("far", "a.go", 90, "far below the patch")
	outside.Hunk = "@@ -90 +90 @@\n far code"
	big := "@@ -0,0 +1,5000 @@" + strings.Repeat("\n+x", diffMaxLines+10)
	files := []github.PRFile{
		{Path: "a.go", Status: "modified", Additions: 2, Deletions: 1, Patch: threadPatch},
		{Path: "new.go", Previous: "was.go", Status: "renamed"},
		{Path: "big.go", Status: "added", Additions: 5000, Patch: big},
		{Path: "logo.png", Status: "added"},
	}
	m := threadsDiff(t, 190, 53, files, said("in", "a.go", 2, "name it"), left, ranged, outdated, whole, outside,
		said("moved", "was.go", 3, "before the rename"), said("big", "big.go", 7, "in the big one"),
		said("bin", "logo.png", 0, "wrong logo"), said("gone", "gone.go", 5, "file has gone"))
	v := diffText(m)
	inOrder(t, v, "M a.go +2 −1 · 6 unresolved",
		"unresolved · outdated, was on line 40", "39  before", "40 +was here", "still wrong",
		"unresolved · on the whole file", "split this file",
		"unresolved · on line 90", "far code", "far below the patch",
		"@@ -1,3", "-old line", "unresolved · on line 1 of the old version", "why drop this",
		"+another", "unresolved · on line 2 ", "name it", " same", "unresolved · on lines 2-3", "these two", " last",
		"was.go → new.go", "1 unresolved", "before the rename",
		"big.go", "too large to draw here", "in the big one",
		"logo.png", "wrong logo",
		"gone.go no longer in the diff · 1 unresolved", "file has gone")
	if n := strings.Count(v, "dave"); n != 10 {
		t.Errorf("each once: %d of 10\n%s", n, v)
	}
	if s := strip2(m.View()); !strings.Contains(s, "· 10 unresolved") {
		t.Errorf("the heading counts them:\n%s", s)
	}
}

// A resolved thread is one line that says so and what was said; Enter, t or a
// click on it opens it alone, and t elsewhere opens them all.
func TestResolvedThreadOpensByItself(t *testing.T) {
	one, two := said("one", "a.go", 2, "first nit"), said("two", "a.go", 3, "second nit")
	one.Resolved, two.Resolved = true, true
	one.Comments = append(one.Comments, github.PRComment{Author: "erin", Body: "done that"})
	m := threadsDiff(t, 190, 53, []github.PRFile{{Path: "a.go", Status: "modified", Patch: threadPatch}}, one, two)
	v := strip2(m.View())
	inOrder(t, v, "+another", "▸ resolved · dave: first nit · 2 comments · enter opens", " same", "▸ resolved · dave: second nit · 1 comment")
	if strings.Contains(v, "unresolved") {
		t.Errorf("none is unresolved:\n%s", v)
	}
	on := func(m model, want string) model {
		t.Helper()
		lines, _, _ := m.diffLines(m.prPaneWidth())
		for i, l := range lines {
			if strings.Contains(strip2(cleanLine(l)), want) {
				m.prScr.diffCur = i
				return m
			}
		}
		t.Fatalf("no %q", want)
		return m
	}
	both := func(m model, first, second bool, how string) {
		t.Helper()
		if v := diffText(m); strings.Contains(v, "done that") != first || strings.Contains(v, "▸ resolved · dave: second") == second {
			t.Errorf("%s: first %v, second %v:\n%s", how, first, second, v)
		}
	}
	for _, k := range []tea.KeyMsg{{Type: tea.KeyEnter}, runes("t")} {
		m = on(m, "first nit")
		m, _ = key(m, k)
		both(m, true, false, k.String()+" opens it")
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown}) // still inside it
		m, _ = key(m, k)
		both(m, false, false, k.String()+" folds it")
		if l, _, _ := m.diffLines(m.prPaneWidth()); !strings.Contains(strip2(cleanLine(l[m.prScr.diffCur])), "first nit") {
			t.Errorf("the cursor stays on it: %q", strip2(cleanLine(l[m.prScr.diffCur])))
		}
	}
	m = clickOn(t, m, "second nit")
	both(m, false, true, "a click opens it")
	at := pageRow(m, "last")
	m = on(m, " last")
	m, _ = key(m, runes("t"))
	both(m, true, true, "t elsewhere opens all")
	if l, _, _ := m.diffLines(m.prPaneWidth()); !strings.HasSuffix(strip2(cleanLine(l[m.prScr.diffCur])), " last") || pageRow(m, "last") != at {
		t.Errorf("the cursor and its row stay: %q, row %d was %d", strip2(cleanLine(l[m.prScr.diffCur])), pageRow(m, "last"), at)
	}
	m, _ = key(m, runes("t"))
	both(m, false, false, "and folds all")
}

// } and { go to the next and previous unresolved thread, past resolved ones,
// the code it is on in view; from the conversation they open the diff at the
// first; with none they say so.
func TestNextUnresolvedThread(t *testing.T) {
	var patch strings.Builder
	patch.WriteString("@@ -0,0 +1,200 @@")
	for i := 1; i <= 200; i++ {
		fmt.Fprintf(&patch, "\n+code %d", i)
	}
	files := []github.PRFile{{Path: "a.go", Status: "added", Patch: patch.String()}, {Path: "b.go", Status: "added", Patch: patch.String()}}
	done := said("r", "a.go", 100, "settled")
	done.Resolved = true
	m := threadsDiff(t, 190, 53, files, said("1", "a.go", 60, "one here"), done, said("2", "a.go", 150, "two here"), said("3", "b.go", 90, "three here"))
	for _, step := range []struct{ k, want, code string }{{"}", "one here", "+code 60"}, {"}", "two here", "+code 150"}, {"}", "three here", "+code 90"}, {"}", "three here", "+code 90"}, {"{", "two here", "+code 150"}} {
		m, _ = key(m, runes(step.k))
		lines, _, _ := m.diffLines(m.prPaneWidth())
		if c := m.prScr.diffCur; !strings.Contains(strip2(strings.Join(lines[c:c+4], "\n")), step.want) || pageRow(m, step.want) < 0 || pageRow(m, step.code) < 0 {
			t.Fatalf("%s to %q with its code:\n%s", step.k, step.want, strip2(m.View()))
		}
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyTab})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyTab}) // the conversation
	m, cmd := key(m, runes("}"))
	m = runAll(t, m, cmd)
	if !m.showingDiff() || pageRow(m, "one here") < 0 {
		t.Errorf("from the conversation, the first in the diff:\n%s", strip2(m.View()))
	}
	m = threadsDiff(t, 190, 53, files, done)
	m, _ = key(m, runes("}"))
	if pageRow(m, "no unresolved threads") < 0 {
		t.Errorf("none: it says so:\n%s", strip2(m.View()))
	}
}

// Nothing a thread draws is wider than the pane, at any width, and its frame
// closes at one column.
func TestThreadsFitThePane(t *testing.T) {
	long := said("l", "a.go", 2, strings.Repeat("words that go on ", 30)+"\n\n```go\n"+strings.Repeat("x", 300)+"\n```")
	long.Hunk = "@@ -1 +1 @@\n+" + strings.Repeat("日本語", 90)
	folded := said("f", "a.go", 3, strings.Repeat("folded words ", 30))
	folded.Resolved = true
	outdated := long
	outdated.ID, outdated.Line, outdated.Outdated = "o", 0, true
	for _, w := range []int{190, 120, 80, 60} {
		m := threadsDiff(t, w, 40, []github.PRFile{{Path: "a.go", Status: "modified", Patch: threadPatch}}, long, folded, outdated)
		if w >= 80 && pageRow(m, "diff  actions") < 0 || w >= 80 && !strings.Contains(strings.Split(strip2(m.View()), "\n")[2], "2 unresolved") {
			t.Errorf("%d wide: the heading counts them:\n%s", w, strip2(m.View()))
		}
		lines, _, _ := m.diffLines(m.prPaneWidth())
		for i, l := range lines {
			if n := ansi.StringWidth(l); n >= m.prPaneWidth() {
				t.Errorf("%d wide: row %d is %d of %d: %q", w, i, n, m.prPaneWidth(), strip2(l))
			}
		}
	}
}

func TestThreadJumpStaysWithRequestingReader(t *testing.T) {
	for _, mode := range []string{"terminal", "browser", "browser cached", "browser cancelled", "browser left diff", "browser switched PR"} {
		t.Run(mode, func(t *testing.T) {
			var patch strings.Builder
			patch.WriteString("@@ -0,0 +1,100 @@")
			for i := 1; i <= 100; i++ {
				fmt.Fprintf(&patch, "\n+code %d", i)
			}
			files := []github.PRFile{{Path: "a.go", Status: "added", Patch: patch.String()}}
			m := threadsDiff(t, 90, 32, files, said("1", "a.go", 60, "one here"))
			m = tap(t, m, runes("f"), runes("f"))
			sc := m.prScr
			if mode != "browser cached" {
				delete(m.prFiles, sc.sel)
			}
			var cmd tea.Cmd
			if mode == "terminal" {
				m, cmd = key(m, runes("}"))
			} else {
				cmd = reviewWebPress(t, &m, "reader", m.webFocus(), "}", true)
			}
			if !m.showingDiff() {
				t.Fatal("diff not opened")
			}
			if mode == "browser cancelled" || mode == "browser left diff" {
				m, _ = key(m, runes("f"))
				if mode == "browser cancelled" {
					m, _ = key(m, tea.KeyMsg{Type: tea.KeyShiftTab})
				}
			}
			if mode == "browser switched PR" {
				m.selectPR(boardFix)
			}
			m = runAll(t, m, cmd)
			if mode == "browser left diff" {
				m = tap(t, m, runes("f"), runes("f"), runes("f"))
			}
			var target *prPlace
			switch mode {
			case "terminal":
				target = &sc.prPlace
			case "browser", "browser cached":
				target = &sc.web
			}
			for _, p := range sc.places() {
				if p != target {
					if p.diffCur != 0 || p.diffScroll != 0 {
						t.Errorf("moved another reader or honoured a cancelled jump to row %d", p.diffCur)
					}
				} else if p.diffCache == nil || len(p.diffCache.open) != 1 || p.diffCur != p.diffCache.open[0] || p.diffScroll == 0 {
					t.Errorf("requesting reader left at cursor %d, scroll %d", p.diffCur, p.diffScroll)
				}
			}
		})
	}
}
