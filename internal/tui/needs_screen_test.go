package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/mcp"
)

// sides splits the frame at the divider: the list and what is beside it.
func sides(m model) (left, right string) {
	var l, r strings.Builder
	for _, line := range strings.Split(m.View(), "\n") {
		l.WriteString(strip2(ansi.Cut(line, 0, m.prListWidth())) + "\n")
		r.WriteString(strip2(ansi.Cut(line, m.prListWidth()+1, m.width)) + "\n")
	}
	return l.String(), r.String()
}

// The list is down the left with the selected row beside it, no key pressed:
// a session's conversation over its question, and a PR's own pane.
func TestNeedsListBesideItsPane(t *testing.T) {
	stubPage(t)
	at := time.Now()
	m, _ := openedNeeds(t, &at)
	m.width, m.height = 190, 53
	l, r := sides(m)
	for _, want := range []string{"─ waiting ─", "Which region?", "waiting 40m", "asked 30m", "Retry failed deliveries", "shop#4"} {
		if !strings.Contains(l, want) {
			t.Errorf("the list has no %q:\n%s", want, l)
		}
	}
	for _, want := range []string{"One thing first.", "Which region?", "1. North"} {
		if !strings.Contains(r, want) {
			t.Errorf("the pane has no %q:\n%s", want, r)
		}
	}
	for range 4 { // over two questions and two that asked, to the PR
		m = keyType(m, tea.KeyDown)
	}
	if m.needs.sel != needsGH+"1" {
		t.Fatalf("↓ stopped on %q", m.needs.sel)
	}
	_, r = sides(m)
	g := m // the same PR on the PR screen
	g.needs, g.prScr, g.prPages = nil, nil, nil
	g.openPRScreen()
	g.prPages, g.prScr.sel = nil, ""
	g = runAll(t, g, g.selectPR(needsGH+"1"))
	if _, want := sides(g); firstRows(r, 30) != firstRows(want, 30) {
		t.Errorf("a PR's pane isn't the PR screen's:\n%s\nwant\n%s", r, want)
	}
}

func firstRows(s string, n int) string { return strings.Join(strings.Split(s, "\n")[2:n], "\n") }

// Every key that moves the list goes over questions and PRs alike, and Enter
// or → and Esc or ← go in and out of whatever is on the right.
func TestNeedsMovesAndEnters(t *testing.T) {
	stubPage(t)
	at := time.Now()
	for _, down := range []tea.KeyMsg{{Type: tea.KeyDown}, {Type: tea.KeyCtrlN}, {Type: tea.KeyRunes, Runes: []rune("j")}} {
		m, calls := openedNeeds(t, &at)
		for i, want := range []string{"tab", "asked1", "asked2", needsGH + "1", needsGH + "4", needsGH + "4"} {
			if m, _ = key(m, down); m.needs.sel != want || m.prScr.pane {
				t.Fatalf("%s %d: on %q, want %q", down, i+1, m.needs.sel, want)
			}
		}
		if len(*calls) != 0 {
			t.Error("moving answered something")
		}
	}
	for _, in := range []tea.KeyType{tea.KeyEnter, tea.KeyRight} {
		for _, out := range []tea.KeyType{tea.KeyEsc, tea.KeyLeft} {
			for _, row := range []int{0, 2, 4} { // a question, a message box, a PR
				m, _ := openedNeeds(t, &at)
				for range row {
					m = keyType(m, tea.KeyDown)
				}
				sel := m.needs.sel
				m, _ = key(m, tea.KeyMsg{Type: in})
				if !m.prScr.pane || row == 0 && !m.heldKeysActive() || row == 2 && !m.chatFocus {
					t.Fatalf("%v on %s: menu %v, box %v", in, sel, m.heldKeysActive(), m.chatFocus)
				}
				at = at.Add(2 * time.Second)
				m, _ = key(m, tea.KeyMsg{Type: out})
				if m.needs == nil || m.prScr.pane || m.heldKeysActive() || m.chatFocus || m.needs.sel != sel {
					t.Fatalf("%v from %s: open %v, menu %v, box %v", out, sel, m.needs != nil, m.heldKeysActive(), m.chatFocus)
				}
				if m = keyType(m, tea.KeyDown); m.needs.sel == sel && row < 4 {
					t.Errorf("the list hasn't the keys back after %v from %s", out, sel)
				}
			}
		}
	}
}

// Letters with the list on a session's row answer and type nothing, and say how to.
func TestNeedsLettersOnTheList(t *testing.T) {
	at := time.Now()
	m, calls := openedNeeds(t, &at)
	for _, k := range []string{"1", "n", "a", "y", "x"} {
		m = press(m, k)
	}
	m = keyType(keyType(m, tea.KeyDown), tea.KeyDown)
	m = press(m, "h")
	if len(*calls) != 0 || m.chatInput.Value() != "" || !strings.Contains(m.needs.note, "enter first") {
		t.Errorf("answers %v, box %q, note %q", *calls, m.chatInput.Value(), m.needs.note)
	}
}

// At 80x24 a question is read whole with some of the conversation over it.
func TestNeedsConversationAboveOnAShortScreen(t *testing.T) {
	at := time.Now()
	m, _ := openedNeeds(t, &at)
	m.width, m.height = 80, 24
	m.headerCollapsed = true
	_, r := sides(m)
	for _, want := range []string{"One thing first.", "Which region?", "1. North", "2. South"} {
		if !strings.Contains(r, want) {
			t.Errorf("no %q in\n%s", want, r)
		}
	}
	if n := m.previewMessageRows(m.filtered[m.cursor].conv); n < 3 {
		t.Errorf("%d rows of the conversation", n)
	}
}

// A PR is reviewed, read and marked from the list, without leaving it.
func TestNeedsPRKeysInPlace(t *testing.T) {
	stubPage(t)
	at := time.Now()
	m := needsOnPR(t, &at)
	if m = keyType(m, tea.KeyShiftTab); !m.showingDiff() {
		t.Error("Tab doesn't flip to the diff")
	}
	if m = press(m, "a"); m.prScr.review == nil || m.needs == nil {
		t.Fatal("a doesn't open an approval")
	}
	// While it is written the row stays, though the PR has gone from what needs you.
	p := m.prs[needsGH+"1"]
	p.AutoMerge = true
	m.prs[needsGH+"1"] = p
	res, _ := m.Update(heldMsg{prompts: []mcp.HeldPrompt{m.heldPrompt["held"], {ID: "p2", Session: "busy", Tool: "Bash", At: at}}})
	if m = res.(model); m.needs.sel != needsGH+"1" || m.prScr.review == nil {
		t.Fatalf("a review being written lost its PR: on %q", m.needs.sel)
	}
	m = keyType(m, tea.KeyEsc)
	res, _ = m.Update(heldMsg{prompts: []mcp.HeldPrompt{m.heldPrompt["held"]}})
	if m = res.(model); m.needs.sel == needsGH+"1" {
		t.Error("it stays once the review is dropped")
	}
}

// The mouse: a click selects a row, one on the pane gives it the keys, and
// the wheel goes by what is under it.
func TestNeedsMouse(t *testing.T) {
	stubPage(t)
	at := time.Now()
	m, _ := openedNeeds(t, &at)
	click := func(m model, x, y int) model {
		res, _ := m.Update(tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
		res, _ = res.(model).Update(tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionRelease})
		return res.(model)
	}
	rowOf := func(m model, text string) int {
		l, _ := sides(m)
		for y, line := range strings.Split(l, "\n") {
			if strings.Contains(line, text) {
				return y
			}
		}
		t.Fatalf("no %q in\n%s", text, l)
		return 0
	}
	if m = click(m, 5, rowOf(m, "asked 30m")); m.needs.sel != "asked1" || m.selectedSession() != "asked1" || m.prScr.pane {
		t.Fatalf("a click on a row: on %q", m.needs.sel)
	}
	if m = click(m, m.prListWidth()+6, m.paneEnd()-2); !m.chatFocus || !m.prScr.pane {
		t.Error("a click on the message box doesn't give it the keys")
	}
	if m = click(m, 5, rowOf(m, "Retry failed")); m.needs.sel != needsGH+"1" || m.chatFocus {
		t.Errorf("a click on a PR: on %q", m.needs.sel)
	}
	if m = click(m, m.prListWidth()+6, 8); !m.prScr.pane {
		t.Error("a click on the PR's pane doesn't give it the keys")
	}
	res, _ := m.Update(tea.MouseMsg{X: 5, Y: 5, Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress})
	if m = res.(model); m.needs.sel != "asked2" {
		t.Errorf("the wheel over the list: on %q", m.needs.sel)
	}
}

// ^G and ^Y go straight from one screen to the other.
func TestNeedsAndPRScreenSwap(t *testing.T) {
	stubPage(t)
	at := time.Now()
	m, _ := openedNeeds(t, &at)
	m = keyType(m, tea.KeyCtrlG)
	if m.needs != nil || m.prScr == nil || len(m.screenRows()) != 5 {
		t.Fatalf("^G: needs-you still open %v, %d rows", m.needs != nil, len(m.screenRows()))
	}
	if m = pressY(m); m.needs == nil || len(m.screenRows()) != 6 {
		t.Fatal("^Y from the PR screen")
	}
	if m = pressY(m); m.needs != nil || m.prScr != nil {
		t.Error("^Y again leaves a screen open")
	}
}

// The filter finds sessions and PRs, and a marked PR it hides isn't merged.
func TestNeedsFilter(t *testing.T) {
	stubPage(t)
	at := time.Now()
	m := needsOnPR(t, &at)
	m, _ = key(m, spaceKey)
	m = press(m, "/")
	for _, r := range "region" {
		m = press(m, string(r))
	}
	if rows := m.screenRows(); len(rows) != 1 || m.needs.sel != "held" || m.selectedSession() != "held" {
		t.Fatalf("%d rows, on %q (session %q)", len(rows), m.needs.sel, m.selectedSession())
	}
	if h := m.hiddenMarks(); len(h) != 1 {
		t.Errorf("hidden marks %v", h)
	}
	m = keyType(keyType(m, tea.KeyEsc), tea.KeyEsc)
	if m.needs == nil || m.prScr.filter.Value() != "" || len(m.screenRows()) != 8 {
		t.Errorf("Esc clears the filter first: open %v, %d rows", m.needs != nil, len(m.screenRows()))
	}
}

// A read that brings nothing new draws the same frame.
func TestNeedsIdleFrames(t *testing.T) {
	stubPage(t)
	at := time.Now()
	m, _ := openedNeeds(t, &at)
	first := m.View()
	res, _ := m.Update(heldMsg{prompts: []mcp.HeldPrompt{m.heldPrompt["held"]}})
	if got := res.(model).View(); got != first {
		t.Error("a frame with nothing changed differs")
	}
}
