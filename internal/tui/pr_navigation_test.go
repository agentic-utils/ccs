package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/github"
)

func TestChoosingJobsUsesOnlyMenuKeys(t *testing.T) {
	m := openPage(t, longPage(boardReady, 90, 60), 80, 24)
	m.prs[boardReady] = github.PRInfo{State: "OPEN", Checks: "FAILURE", Failing: []string{"compile"}, JobURLs: map[string]string{"compile": "https://example.org/jobs/1"}}
	m.prsGen++
	old := m.webFocus()
	m.prScreenKey("o", tea.KeyMsg{})
	if m.prScr.jobs == nil {
		t.Fatal("job menu missing")
	}
	if m.webFocus() == old {
		t.Error("browser still accepts the previous screen")
	}
	for _, width := range []int{80, 178} {
		for _, pane := range []bool{false, true} {
			for _, filter := range []string{"", "widget"} {
				m.width, m.prScr.pane = width, pane
				m.prScr.filter.SetValue(filter)
				m.chordX = true
				var page webSnap
				m.webScreenSnap(&page)
				foot := strip2(strings.Join(m.prFootLines(), " "))
				if got := strip2(strings.Join(page.screen.foot, " ")); !strings.Contains(got, "choose") || !strings.Contains(got, "back") || strings.Contains(got, "approve") {
					t.Errorf("browser picker hints %q", got)
				}
				if !strings.Contains(foot, "choose") || !strings.Contains(foot, "open") || !strings.Contains(foot, "back") || len(m.boardChordRows()) != 0 {
					t.Errorf("wrong hints %d pane %v filter %q: %q", width, pane, filter, foot)
				}
				for _, s := range []string{"settings", "approve", "comment", "clear filter", "help", "close"} {
					if strings.Contains(foot, s) {
						t.Errorf("job menu also offers %q: %q", s, foot)
					}
				}
			}
		}
	}
	m.chordX = false
	m.prScr.filter.SetValue("")
	m.prScr.pane = false
	seen := m.webFocus()
	m.jobKey("down")
	if seen == m.webFocus() {
		t.Error("selection change kept browser focus")
	}
	if cmd := reviewWebPress(t, &m, "A", seen, "enter", false); cmd != nil || m.prScr.jobs == nil {
		t.Fatal("stale Enter opened a different job")
	}
	if cmd := reviewWebPress(t, &m, "A", m.webFocus(), "enter", true); cmd == nil || m.prScr.jobs != nil {
		t.Fatal("fresh Enter did not choose the visible job")
	}
}

func TestBoardMergeHelpMatchesAction(t *testing.T) {
	stubBoard(t, true)
	stubPage(t)
	m := openBoardKey(t, listModel(t))
	help := func() string {
		for _, r := range m.prScreenShortcuts() {
			if r[0] == "^X M" {
				return r[1]
			}
		}
		return ""
	}
	if s := help(); !strings.Contains(s, "immediately") || !strings.Contains(s, github.PRName(boardReady)) {
		t.Errorf("ready merge %q", s)
	}
	p := m.prs[boardReady]
	p.BlockedBy = []string{boardWait}
	m.prs[boardReady] = p
	if s := help(); !strings.Contains(s, "asks first") || strings.Contains(s, "immediately") {
		t.Errorf("dependency %q", s)
	}
	p.BlockedBy = nil
	p.MergeState = "BLOCKED"
	p.Checks = "PENDING"
	m.prs[boardReady] = p
	if s := help(); !strings.Contains(s, "auto-merge") || !strings.Contains(s, "immediately") {
		t.Errorf("pending checks %q", s)
	}
	m.prScr.filter.SetValue("widget")
	m.prMarks = map[string]bool{boardWait: true}
	if s := help(); s != "" {
		t.Errorf("advertised hidden merge %q", s)
	}
	m.prMarks[boardReady] = true
	if s := help(); !strings.Contains(s, "1 marked") || !strings.Contains(s, "1 hidden") || !strings.Contains(s, "asks first") {
		t.Errorf("partial batch %q", s)
	}
	if strings.Contains(strings.Join(keyRule, " "), "one it can't asks first") {
		t.Error("global rule still promises a confirmation")
	}
}

func TestHunkJumpFromLineUnderReview(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	stubFiles(t)
	m := listModel(t)
	m.height = 60
	m = openBoardKey(t, m)
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyShiftTab})
	m = runAll(t, m, cmd)
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m = runAll(t, m, cmd)
	_, hunks, files := m.diffLines(m.prPaneWidth())
	if len(hunks) != 2 || len(files) != 2 || !m.prScr.pane {
		t.Fatal("fixture")
	}
	for range hunks[0] + 1 {
		m, _ = key(m, runes("j"))
	}
	if m.prScr.diffScroll != 0 || m.prScr.diffCur != hunks[0]+1 {
		t.Fatalf("expected cursor inside first hunk at top: %d %d", m.prScr.diffScroll, m.prScr.diffCur)
	}
	m, _ = key(m, runes("]"))
	sc := m.prScr
	if sc.diffCur != hunks[1] {
		t.Errorf("cursor %d, want second hunk %d", sc.diffCur, hunks[1])
	}
	sc.diffCur, sc.diffScroll = hunks[1]+1, 0
	if !strings.Contains(strip2(m.diffHeading()), "hunk 2/2") {
		t.Errorf("heading follows hidden origin: %q", strip2(m.diffHeading()))
	}
	m, _ = key(m, runes("]"))
	if sc.diffCur != hunks[1]+1 || sc.diffScroll != 0 {
		t.Errorf("moved with no next hunk: %d, %d", sc.diffCur, sc.diffScroll)
	}
	sc.diffCur, sc.diffScroll = files[1]+1, 0
	m, _ = key(m, runes("p"))
	if sc.diffCur != files[1] {
		t.Errorf("previous file %d, want %d", sc.diffCur, files[1])
	}
	// The browser reads independently at its own width.
	terminal := sc.diffCur
	sc.web.diffCur, sc.web.diffScroll = hunks[0]+1, 0
	reviewWebPress(t, &m, "A", m.webFocus(), "]", true)
	if len(sc.web.diffCache.hunks) != 2 || sc.web.diffCur != sc.web.diffCache.hunks[1] || sc.diffCur != terminal {
		t.Errorf("browser cursor %d for %v, terminal %d instead of %d", sc.web.diffCur, sc.web.diffCache.hunks, sc.diffCur, terminal)
	}
	sc.pane = false
	sc.diffCur, sc.diffScroll = hunks[1]+1, 0
	m, _ = key(m, runes("]"))
	if sc.diffScroll != hunks[0] {
		t.Error("list should still use the visible top line")
	}
}
