package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/github"
)

// clickOn clicks the row of the PR pane that shows want.
func clickOn(t *testing.T, m model, want string) model {
	t.Helper()
	for y, l := range strings.Split(strip2(m.View()), "\n") {
		if strings.Contains(l, want) {
			res, _ := m.Update(tea.MouseMsg{X: m.prListWidth() + 12, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
			m = res.(model)
			res, _ = m.Update(tea.MouseMsg{X: m.prListWidth() + 12, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionRelease})
			return res.(model)
		}
	}
	t.Fatalf("%q isn't on the screen:\n%s", want, strip2(m.View()))
	return m
}

// A click in the right pane: on a resolved thread's line it shows or folds
// them, as t does, and on a line of the diff the cursor goes there.
func TestClickInThePRPane(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	stubFiles(t)
	m := listModel(t)
	m.height = 60
	m = openBoardKey(t, m)
	m = clickOn(t, m, "resolved thread on widget.go:1")
	if v := strip2(m.View()); !m.prScr.pane || !strings.Contains(v, "Old nit, fixed.") {
		t.Errorf("a click shows it:\n%s", v)
	}
	if m = clickOn(t, m, "resolved thread on widget.go:1"); m.prScr.showResolved {
		t.Error("another folds it")
	}
	if m = clickOn(t, m, "Ship it."); m.prScr.showResolved {
		t.Error("a click on anything else only gives the pane the keys")
	}
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyShiftTab})
	m = runAll(t, m, cmd)
	m = clickOn(t, m, "+new line")
	lines, _, _ := m.diffLines(m.prPaneWidth())
	if !strings.Contains(strip2(cleanLine(lines[m.prScr.diffCur])), "+new line") {
		t.Errorf("the cursor is on %q", strip2(cleanLine(lines[m.prScr.diffCur])))
	}
	m, _ = key(m, runes("c"))
	if r := m.prScr.review; r == nil || r.post.Side != "RIGHT" || r.post.Line != 1 {
		t.Errorf("c comments on the clicked line: %+v", r)
	}
}

func TestActivitySummaryCountsOne(t *testing.T) {
	p := github.PRPage{Reviews: make([]github.PRReview, 1), Threads: make([]github.PRThread, 1)}
	if got := activitySummary(p); got != " · newest first · 0 comments · 1 review · 1 thread" {
		t.Error(got)
	}
}

// ^X S is offered only for a PR some listed session owns or opened.
func TestSessionKeyOfferedOnlyWithOne(t *testing.T) {
	m := listModel(t)
	m.prScr = newPRScreen()
	const u = "https://github.com/acme/widgets/pull/90"
	m.prs = map[string]github.PRInfo{u: {State: "OPEN"}}
	m.prScr.sel = u
	if h := strip2(m.prActHints(u)); strings.Contains(h, "its session") || !strings.Contains(h, "open") {
		t.Errorf("nobody owns it: %q", h)
	}
	m.prs[u] = github.PRInfo{State: "OPEN", Watched: &github.WatchedPR{OpenedBy: &github.PRActor{Session: m.items[0].conv.SessionID}}}
	if h := strip2(m.prActHints(u)); !strings.Contains(h, "^X S its session") {
		t.Errorf("a listed session opened it: %q", h)
	}
}

func TestClickPRTabs(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	stubFiles(t)
	m := openBoardKey(t, listModel(t))
	for _, name := range []string{"diff", "diff", "conversation", "diff", "conversation"} {
		x, y := paneCell(t, m, name)
		for _, action := range []tea.MouseAction{tea.MouseActionPress, tea.MouseActionRelease} {
			res, cmd := m.Update(tea.MouseMsg{X: x + len(name) - 1, Y: y, Button: tea.MouseButtonLeft, Action: action})
			m = runAll(t, res.(model), cmd)
		}
		if m.showingDiff() != (name == "diff") || !m.prScr.pane {
			t.Fatalf("clicking %s left diff=%v", name, m.showingDiff())
		}
	}
}
