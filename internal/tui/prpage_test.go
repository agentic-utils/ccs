package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/github"
)

// longPage is a made-up page with a description of desc lines and n
// comments, an hour apart, comment n the newest.
func longPage(u string, desc, n int) github.PRPage {
	p := github.PRPage{URL: u, Author: "alice", UpdatedAt: boardUpdated, Head: "abc123", OpinionsRead: true, Fetched: time.Now()}
	var body []string
	for i := 1; i <= desc; i++ {
		body = append(body, fmt.Sprintf("- described %d", i))
	}
	p.Body = strings.Join(body, "\n")
	at := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	for i := 1; i <= n; i++ {
		p.Comments = append(p.Comments, github.PRComment{Author: "bob", Body: fmt.Sprintf("remark %d", i), At: at.Add(time.Duration(i) * time.Hour).Format(time.RFC3339)})
	}
	return p
}

// openPage opens ^G on the ready PR with page p, in a w by h window.
func openPage(t *testing.T, p github.PRPage, w, h int) model {
	t.Helper()
	stubBoard(t, false)
	old := fetchPRPage
	fetchPRPage = func(u, _ string, _ bool) (github.PRPage, error) {
		q := p
		q.URL = u
		return q, nil
	}
	t.Cleanup(func() { fetchPRPage = old })
	m := listModel(t)
	m.width, m.height = w, h
	return openBoardKey(t, m)
}

// pageRow is the screen row that shows want, -1 for none.
func pageRow(m model, want string) int {
	for y, l := range strings.Split(strip2(m.View()), "\n") {
		if strings.Contains(l, want) {
			return y
		}
	}
	return -1
}

func wheel(m model, y int, down bool) model {
	b := tea.MouseButtonWheelUp
	if down {
		b = tea.MouseButtonWheelDown
	}
	res, _ := m.Update(tea.MouseMsg{X: m.prListWidth() + 12, Y: y, Button: b, Action: tea.MouseActionPress})
	return res.(model)
}

func TestPRPageTabs(t *testing.T) {
	for _, size := range [][2]int{{190, 54}, {100, 32}, {80, 24}} {
		m := openPage(t, longPage(boardReady, 90, 60), size[0], size[1])
		if pageRow(m, "described 1") >= 0 || pageRow(m, "remark 60") < 0 {
			t.Fatal("expected only activity")
		}
		m = wheel(m, pageRow(m, "remark 60"), true)
		at := m.prScr.pageScroll
		m = tap(t, m, runes("f"))
		if !m.showingDescription() || pageRow(m, "described 1") < 0 || pageRow(m, "remark 60") >= 0 {
			t.Fatal("expected only description")
		}
		m = wheel(m, pageRow(m, "described 1"), true)
		if m.prScr.descScroll != 3 || at != 3 {
			t.Fatal("wheel")
		}
		m = tap(t, m, runes("d"))
		if m.prView() != partAct || m.prScr.pageScroll != at {
			t.Fatal("activity moved")
		}
		m = tap(t, m, tea.KeyMsg{Type: tea.KeyShiftTab})
		if !m.actionsVisible() {
			t.Fatal("expected actions")
		}
		m = tap(t, m, tea.KeyMsg{Type: tea.KeyShiftTab})
		m = tap(t, m, runes("d"))
		if !m.showingDescription() || m.prScr.descScroll != 3 {
			t.Fatal("description moved")
		}
		m = tap(t, m, runes("d"))
		if !m.showingDiff() {
			t.Fatal("return to diff")
		}
		m = tap(t, m, runes("f"))
		if !m.actionsVisible() {
			t.Fatal("actions after diff")
		}
		m = tap(t, m, runes("f"))
		if m.prView() != partAct {
			t.Fatal("wrap")
		}
	}
}

// d opens the description and gives it the scrolling keys; d closes it,
// the activity where it was.
func TestPRPageDOpensTheDescription(t *testing.T) {
	for _, h := range []int{53, 24} {
		m := openPage(t, longPage(boardReady, 90, 60), 100, h)
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
		m, _ = key(m, runes("j"))
		at := m.prScr.pageScroll
		shown := strings.Count(strip2(m.View()), "described ")
		m, _ = key(m, runes("d"))
		if got := strings.Count(strip2(m.View()), "described "); got <= shown {
			t.Errorf("%d rows: opened shows more: %d then %d\n%s", h, shown, got, strip2(m.View()))
		}
		m, _ = key(m, runes("G"))
		if pageRow(m, "described 90") < 0 || m.prScr.pageScroll != at {
			t.Errorf("%d rows: the keys scroll the description to its end, not the activity (%d, was %d):\n%s", h, m.prScr.pageScroll, at, strip2(m.View()))
		}
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("d")})
		if m.prScr == nil || !m.prScr.pane || m.showingDescription() || pageRow(m, "remark 60") < 0 && at < 1 {
			t.Fatalf("%d rows: d closes the description first", h)
		}
		if m.prScr.pageScroll != at {
			t.Errorf("the activity where it was: %d, was %d", m.prScr.pageScroll, at)
		}
	}
}

// A thread sits where its latest comment puts it, its own comments oldest
// first, and what wasn't read, being older, is at the end.
func TestPRPageOrdersThreadsByTheirLatestComment(t *testing.T) {
	p := longPage(boardReady, 1, 3)
	p.MoreComments = 7
	p.Threads = []github.PRThread{{Path: "widget.go", Line: 2, Comments: []github.PRComment{
		{Author: "dave", Body: "asked first", At: "2026-01-01T00:00:00Z"},
		{Author: "erin", Body: "answered last", At: "2026-01-02T02:30:00Z"}}}}
	m := openPage(t, p, 190, 53)
	last := -1
	for _, s := range []string{"remark 3", "thread on widget.go:2", "asked first", "answered last", "remark 2", "remark 1", "7 older comments on GitHub"} {
		at := pageRow(m, s)
		if at <= last {
			t.Fatalf("%q at %d, after %d:\n%s", s, at, last, strip2(m.View()))
		}
		last = at
	}
}

// A new comment leaves what is being read where it is, and says it came; g
// goes to it. Opening a PR shows the newest at the top.
func TestPRPageNewCommentDoesNotMoveTheRest(t *testing.T) {
	for _, scrolled := range []bool{false, true} {
		m := openPage(t, longPage(boardReady, 90, 60), 190, 53)
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
		if scrolled {
			m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlD})
		}
		at := pageRow(m, "remark 50")
		if at < 0 {
			at = pageRow(m, "remark 55")
		}
		want := "remark 50"
		if pageRow(m, want) < 0 {
			want = "remark 55"
		}
		res, _ := m.Update(prPageMsg{url: boardReady, page: longPage(boardReady, 88, 62)})
		m = res.(model)
		if got := pageRow(m, want); got != at || at < 0 {
			t.Errorf("scrolled %v: %s was on row %d, now %d:\n%s", scrolled, want, at, got, strip2(m.View()))
		}
		if pageRow(m, "2 newer above") < 0 {
			t.Errorf("scrolled %v: it says two came:\n%s", scrolled, strip2(m.View()))
		}
		m, _ = key(m, runes("g"))
		if pageRow(m, "remark 62") < 0 || pageRow(m, "newer above") >= 0 {
			t.Errorf("g goes to the newest:\n%s", strip2(m.View()))
		}
	}
}

// A page saved from an earlier run gives way to the fresh one at the top.
func TestPRPageOpensOnTheNewest(t *testing.T) {
	old := cachedPRPage
	cachedPRPage = func(u string) (github.PRPage, bool) {
		p := longPage(u, 3, 58)
		p.UpdatedAt = "2026-01-01T00:00:00Z" // the PR has moved since
		return p, u == boardReady
	}
	defer func() { cachedPRPage = old }()
	m := openPage(t, longPage(boardReady, 3, 60), 190, 53)
	if pageRow(m, "remark 60") < 0 || m.prScr.pageScroll != 0 {
		t.Errorf("the newest at the top:\n%s", strip2(m.View()))
	}
}

// t keeps the activity's top line where it is; a click on a resolved
// thread's own line keeps that line under the pointer.
func TestPRPageResolvedThreadsKeepTheirPlace(t *testing.T) {
	p := longPage(boardReady, 90, 60)
	for i := 1; i <= 20; i++ {
		p.Threads = append(p.Threads, github.PRThread{Path: fmt.Sprintf("file%02d.go", i), Line: 1, Resolved: true, Comments: []github.PRComment{
			{Author: "dave", Body: "one\n\ntwo\n\nthree", At: p.Comments[59-i].At}}})
	}
	m := openPage(t, p, 190, 53)
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlD})
	want := "resolved thread on file06.go"
	at := pageRow(m, want)
	if at < 0 {
		t.Fatalf("%s isn't on screen:\n%s", want, strip2(m.View()))
	}
	m = clickOn(t, m, want)
	if pageRow(m, "three") < at || pageRow(m, want) != at {
		t.Errorf("clicked on row %d, now %d:\n%s", at, pageRow(m, want), strip2(m.View()))
	}
	m = clickOn(t, m, want)
	if pageRow(m, "three") >= 0 || pageRow(m, want) != at {
		t.Errorf("and folded again on row %d, now %d", at, pageRow(m, want))
	}
}

// Facts go in two columns where they fit, one under another where they
// don't.
func TestPRPageFactsInColumns(t *testing.T) {
	m := openPage(t, longPage(boardReady, 3, 3), 190, 53)
	if pageRow(m, "status ready to merge") != pageRow(m, "author alice") {
		t.Errorf("two columns at 190:\n%s", strip2(m.View()))
	}
	m = openPage(t, longPage(boardReady, 3, 3), 80, 40)
	if pageRow(m, "status ready to merge") == pageRow(m, "author alice") {
		t.Errorf("one column at 80:\n%s", strip2(m.View()))
	}
}

// After commenting on the PR, the comment is at the top of the activity.
func TestPRPageShowsYourOwnComment(t *testing.T) {
	m := openPage(t, longPage(boardReady, 3, 60), 190, 53)
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlD})
	fetchPRPage = func(u, _ string, _ bool) (github.PRPage, error) { return longPage(u, 3, 61), nil }
	res, cmd := m.Update(prReviewDoneMsg{post: github.ReviewPost{Kind: github.ReviewComment, URL: boardReady}})
	m = runAll(t, res.(model), cmd)
	if pageRow(m, "remark 61") < 0 {
		t.Errorf("your comment shows:\n%s", strip2(m.View()))
	}
}

// A click on a link opens it, in the facts and in the activity.
func TestPRPageLinksOpen(t *testing.T) {
	var opened []string
	old := openURL
	openURL = func(u string) error { opened = append(opened, u); return nil }
	defer func() { openURL = old }()
	p := longPage(boardReady, 3, 2)
	p.Comments[0].Body = "see https://example.com/notes"
	m := openPage(t, p, 190, 53)
	for _, u := range []string{boardReady, "https://example.com/notes"} {
		y := pageRow(m, u)
		line := strings.Split(strip2(m.View()), "\n")[y]
		x := len([]rune(line[:strings.Index(line, u)])) + 3
		res, cmd := m.Update(tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
		m = res.(model)
		res, cmd = m.Update(tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionRelease})
		m = runAll(t, res.(model), cmd)
		if len(opened) == 0 || opened[len(opened)-1] != u {
			t.Errorf("%s: opened %v", u, opened)
		}
	}
}

func TestPRDescriptionCheckLinks(t *testing.T) {
	for _, w := range []int{190, 100} {
		m := openPage(t, longPage(boardReady, 2, 5), w, 54)
		p := m.prs[boardReady]
		p.Watched = nil
		p.State = "OPEN"
		p.Failing = []string{"optional-job", "first-job", "second-job", "third-job", "fourth-job", "fifth-job"}
		p.Optional = []string{"optional-job"}
		p.JobURLs = map[string]string{"optional-job": "https://github.com/example/widgets/actions/runs/1"}
		m.prs[boardReady] = p
		m.prsGen++
		if pageRow(m, "+2 more") < 0 || pageRow(m, "fourth-job") < 0 || pageRow(m, "optional-job") >= 0 || pageRow(m, "fifth-job") >= 0 {
			t.Fatal("expected four required checks")
		}
		x, y := paneCell(t, m, "+2 more")
		m.clickPRPane(x, y)
		if !m.showingDescription() || pageRow(m, "optional-job") < 0 || pageRow(m, "optional-job") >= pageRow(m, "described 1") || !strings.Contains(m.View(), p.JobURLs["optional-job"]) {
			t.Fatal("missing check links above description")
		}
		m = tap(t, m, runes("d"))
		if m.prView() != partAct {
			t.Fatal("return to conversation")
		}
	}
}

func TestBrowserTabStartsDiffRead(t *testing.T) {
	m := openPage(t, longPage(boardReady, 2, 5), 190, 54)
	calls := stubFiles(t)
	size := webSize{170, 50, 118, 42}
	for _, name := range []string{"description", "diff", "conversation"} {
		s := m.webSnapshot(webSnapReq{force: true, topCols: size.width, listCols: size.list, paneCols: size.pane, rows: size.rows})
		col := strings.Index(strip2(s.screen.parts[0].lines[0]), name)
		if col < 0 {
			t.Fatal(name)
		}
		res, cmd := m.Update(webClickMsg{focus: m.webFocus(), size: size, i: 0, col: col})
		m = runAll(t, res.(model), cmd)
		if prTabNames[m.prView()] != name {
			t.Fatal(name)
		}
	}
	if *calls != 1 {
		t.Fatal("browser click must fetch the diff without another key")
	}
}

func TestShortPRDetailsOnDescription(t *testing.T) {
	m := openPage(t, longPage(boardReady, 2, 8), 80, 20)
	p := m.prs[boardReady]
	p.HeadRef, p.BaseRef = "feature", "main"
	p.Watched = nil
	p.Failing = []string{"one", "two", "three", "four", "five"}
	m.prs[boardReady] = p
	m.prsGen++
	if pageRow(m, "feature → main") >= 0 {
		t.Fatal("fixture must move details off conversation")
	}
	m = tap(t, m, runes("d"))
	check := func(lines []string) {
		text := strip2(strings.Join(lines, "\n"))
		a, b, c := strings.Index(text, "failing five"), strings.Index(text, "feature → main"), strings.Index(text, "described 1")
		if a < 0 || b <= a || c <= b || !strings.Contains(text, "link ") {
			t.Fatal(text)
		}
	}
	check(m.pageView(m.prPaneWidth(), m.prBodyRows()).desc)
	s := m.webSnapshot(webSnapReq{force: true, topCols: 80, listCols: 30, paneCols: 48, rows: 20})
	for _, part := range s.screen.parts {
		if part.name == partDesc {
			check(part.lines)
			return
		}
	}
	t.Fatal("no description in browser")
}
