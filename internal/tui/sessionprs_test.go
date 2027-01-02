package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
)

// ^O's PRs tab is ^G's screen with one session's PRs: these tests drive it by
// keys and read what's drawn, so they hold whatever the code behind is.

var (
	keyDown   = tea.KeyMsg{Type: tea.KeyDown}
	keyRight  = tea.KeyMsg{Type: tea.KeyRight}
	keyLeft   = tea.KeyMsg{Type: tea.KeyLeft}
	keyTabbed = tea.KeyMsg{Type: tea.KeyTab}
	keyEscape = tea.KeyMsg{Type: tea.KeyEsc}
	keyO      = tea.KeyMsg{Type: tea.KeyCtrlO}
	keyG      = tea.KeyMsg{Type: tea.KeyCtrlG}
)

// tap sends keys one after another, feeding every answer back.
func tap(t *testing.T, m model, keys ...tea.KeyMsg) model {
	t.Helper()
	for _, k := range keys {
		var cmd tea.Cmd
		m, cmd = key(m, k)
		m = runAll(t, m, cmd)
	}
	return m
}

// sessionPRsModel is boss with two of the board's four PRs, ^O open on them.
func sessionPRsModel(t *testing.T) model {
	t.Helper()
	stubBoard(t, true)
	stubPage(t)
	stubFiles(t)
	m := hubModel(t)
	now := time.Now()
	m.prs[boardReady] = github.PRInfo{Number: 11, Title: "add the widget", State: "OPEN", MergeState: "CLEAN", UpdatedAt: boardUpdated, Read: now}
	m.prs[boardFix] = github.PRInfo{Number: 12, Title: "fix the flaky widget", State: "OPEN", MergeState: "DIRTY", Read: now}
	for _, list := range [][]listItem{m.items, m.filtered} {
		for i := range list {
			if list[i].conv.SessionID == "o" {
				list[i].conv.PRs = []string{boardFix, boardReady}
			}
		}
	}
	m.prsGen++
	return tap(t, m, keyO)
}

// ^O shows the session's PRs as ^G shows them all: grouped by readiness, the
// selected one's page beside the list with no Enter, the tabs along the top,
// and which PRs these are.
func TestSessionPRsAreTheScreen(t *testing.T) {
	m := sessionPRsModel(t)
	v := strip2(m.View())
	for _, want := range []string{"boss", "PRs 2", "todos 0", "ideas 1", "─ ready", "─ needs you", "add the widget", "fix the flaky widget", "conversation", "description"} {
		if !strings.Contains(v, want) {
			t.Errorf("^O doesn't show %q", want)
		}
	}
	for _, other := range []string{"tidy the gadget", "sketch a gadget"} {
		if strings.Contains(v, other) {
			t.Errorf("^O shows %q, which isn't this session's", other)
		}
	}
	if t.Failed() {
		t.Logf("\n%s", v)
	}
	g := strip2(tap(t, m, keyG).View())
	if !strings.Contains(g, "all your open PRs 4") || !strings.Contains(g, "tidy the gadget") {
		t.Errorf("^G goes on to every PR, saying so:\n%s", g)
	}
}

// Letters are keys there, as in ^G: only / filters.
func TestSessionPRsLettersAreKeys(t *testing.T) {
	m := tap(t, sessionPRsModel(t), runes("j"))
	if m.prRow() != boardFix {
		t.Fatalf("j moves down: on %q", m.prRow())
	}
	m = tap(t, m, runes("k"), runes("/"), runes("f"), runes("l"), runes("a"))
	if v := strip2(m.View()); !strings.Contains(v, "fix the flaky widget") || strings.Contains(v, "add the widget") {
		t.Errorf("/ then a word filters:\n%s", v)
	}
	m = tap(t, sessionPRsModel(t), runes("?"))
	if !strings.Contains(strip2(m.View()), "Keys") && !m.popupOpen() {
		t.Errorf("? is help:\n%s", strip2(m.View()))
	}
}

// a, x and c open the review box there as in ^G, with nothing posted by it.
func TestSessionPRsReviewBox(t *testing.T) {
	for k, want := range map[string]string{"a": "approve acme/widgets#11", "x": "request changes on acme/widgets#11", "c": "comment on acme/widgets#11"} {
		m := tap(t, sessionPRsModel(t), runes(k))
		if v := strip2(m.View()); !strings.Contains(v, want) {
			t.Errorf("%s opens the box to %s:\n%s", k, want, v)
		}
	}
}

// On session PRs Tab changes tabs and f changes views.
func TestFlipKeyAndTab(t *testing.T) {
	m := tap(t, sessionPRsModel(t), runes("f"), runes("f"))
	if v := strip2(m.View()); !m.showingDiff() || !strings.Contains(v, "widget.go") {
		t.Errorf("f shows the diff in ^O:\n%s", v)
	}
	if m = tap(t, m, runes("f")); m.showingDiff() {
		t.Error("f again shows the conversation")
	}
	if m = tap(t, m, keyLeft, keyRight); m.linksTab != tabPRs || !m.prScr.pane {
		t.Fatal("right enters the pane")
	}
	if m = tap(t, m, keyTabbed); m.linksTab != tabListPrefix+"todos" {
		t.Fatal("Tab from pane")
	}
	if m = tap(t, m, keyLeft, keyLeft); m.linksTab != tabPRs || m.prScr.pane {
		t.Fatal("left returns")
	}
	if m = tap(t, m, tea.KeyMsg{Type: tea.KeyShiftTab}); m.linksTab == tabPRs {
		t.Fatal("Shift+Tab wraps")
	}
	m = tap(t, m, keyTabbed)
	g := tap(t, m, keyG, runes("f"), runes("f"))
	if !g.showingDiff() {
		t.Error("f shows the diff in ^G")
	}
	if g = tap(t, g, keyTabbed); g.showingDiff() {
		t.Error("tab still flips in ^G")
	}
}

// Enter goes into the PR and ← comes back; Esc leaves the PR first, then
// the screen.
func TestSessionPRsIntoThePR(t *testing.T) {
	for name, in := range map[string]tea.KeyMsg{"enter": {Type: tea.KeyEnter}, "l": runes("l")} {
		m := tap(t, sessionPRsModel(t), in)
		if m.prScr == nil || !m.prScr.pane {
			t.Errorf("%s gives the PR the keys", name)
			continue
		}
		if m = tap(t, m, keyLeft); m.prScr == nil || m.prScr.pane || m.linksTab != tabPRs {
			t.Errorf("← after %s goes back to the list, not to another tab: %q", name, m.linksTab)
		}
		if m = tap(t, m, in, keyEscape); m.prScr == nil || m.prScr.pane {
			t.Errorf("esc after %s goes back to the list", name)
			continue
		}
		if m = tap(t, m, keyEscape); m.prScr != nil || m.linksOpen {
			t.Errorf("esc on the list leaves the screen")
		}
	}
	m := tap(t, sessionPRsModel(t), keyO)
	if m.prScr != nil || m.linksOpen {
		t.Error("^O closes it")
	}
}

// o opens the PR in the browser on every PR screen, as ^X O does.
func TestBrowserKey(t *testing.T) {
	var opened []string
	old := openURL
	openURL = func(u string) error { opened = append(opened, u); return nil }
	t.Cleanup(func() { openURL = old })
	m := tap(t, sessionPRsModel(t), runes("o"))
	tap(t, m, keyG, runes("o"))
	if len(opened) != 2 || opened[0] != boardReady || opened[1] != boardReady {
		t.Errorf("o opens the PR in ^O and in ^G: %v", opened)
	}
}

// ^O in ^G is the PRs of the session selected in the list, not the browser,
// and closing it comes back to ^G where it was.
func TestSessionKeyFromEveryPR(t *testing.T) {
	var opened []string
	old := openURL
	openURL = func(u string) error { opened = append(opened, u); return nil }
	t.Cleanup(func() { openURL = old })
	m := tap(t, sessionPRsModel(t), keyG, keyDown)
	was := m.prRow()
	m = tap(t, m, keyO)
	v := strip2(m.View())
	if len(opened) > 0 || !strings.Contains(v, "PRs 2") || strings.Contains(v, "tidy the gadget") {
		t.Fatalf("^O in ^G shows the session's PRs (opened %v):\n%s", opened, v)
	}
	m = tap(t, m, keyEscape)
	if v := strip2(m.View()); !strings.Contains(v, "all your open PRs 4") || m.prRow() != was {
		t.Errorf("esc comes back to ^G on %q: on %q\n%s", was, m.prRow(), v)
	}
}

// ^O on one of ^Y's PRs is that PR's own session, and closing it comes back
// to ^Y on the same row; a PR no session owns says so and opens nothing.
func TestSessionKeyFromNeedsYou(t *testing.T) {
	var opened []string
	old := openURL
	openURL = func(u string) error { opened = append(opened, u); return nil }
	t.Cleanup(func() { openURL = old })
	const pr = needsGH + "1"
	for _, owned := range []bool{true, false} {
		at := time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)
		m, _ := needsModel(t, &at)
		if owned {
			m.board[0].Owners = []string{"done"}
			m.board[0].OwnersDetail = []github.PROwner{{Name: "done", Kind: "claude", Session: "done"}}
			for _, list := range [][]listItem{m.items, m.filtered} {
				for i := range list {
					if list[i].conv.SessionID == "done" {
						list[i].conv.PRs = []string{pr}
					}
				}
			}
			m.prsGen++
		}
		m, _ = chordT(m, "y")
		for i := 0; i < len(m.needs.rows) && m.prRow() != pr; i++ {
			at = at.Add(2 * time.Second)
			m, _ = key(m, keyDown)
		}
		if m.prRow() != pr {
			t.Fatalf("owned %v: PR 1 isn't on ^Y: %v", owned, needsKeys(m))
		}
		was := m.needs.sel
		at = at.Add(2 * time.Second)
		m = tap(t, m, keyO)
		if len(opened) > 0 {
			t.Fatalf("owned %v: ^O opened the browser: %v", owned, opened)
		}
		v := strip2(m.View())
		if !owned {
			if m.needs == nil || m.needs.sel != was || m.linksOpen || !strings.Contains(v, "no session here has shop#1") {
				t.Errorf("a PR with no session: ^O stays on its row and says why:\n%s", v)
			}
			continue
		}
		if !strings.Contains(v, "done") || !strings.Contains(v, "PRs 1") || m.prRow() != pr {
			t.Errorf("^O shows the PR's own session, on that PR:\n%s", v)
		}
		if m = tap(t, m, keyEscape); m.needs == nil || m.needs.sel != was {
			t.Error("esc comes back to ^Y on the same row")
		}
	}
}

// Every tab fills the screen in the same frame, so nothing jumps, and fits
// it at every width; the other tabs filter as you type, and / is no text.
func TestSessionScreenFits(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {120, 40}, {190, 53}} {
		m := sessionPRsModel(t)
		m.width, m.height = size[0], size[1]
		var top string
		for range len(m.popTabs()) {
			lines := strings.Split(m.View(), "\n")
			if len(lines) != size[1] {
				t.Errorf("%v on %s: %d rows", size, m.linksTab, len(lines))
			}
			for _, l := range lines {
				if ansi.StringWidth(l) > size[0] {
					t.Errorf("%v on %s: a row is %d wide: %q", size, m.linksTab, ansi.StringWidth(l), strip2(l))
				}
			}
			// Only the PRs tab offers ? help. The tabs themselves stay put.
			first := strings.TrimSpace(strings.TrimSuffix(strip2(lines[0]), "? help"))
			if top == "" {
				top = first
			}
			if !strings.Contains(first, "PRs 2") || !strings.Contains(first, "todos 0") || first != top {
				t.Errorf("%v on %s: the title row holds the tabs and stays put: %q, was %q", size, m.linksTab, first, top)
			}
			m = tap(t, m, keyTabbed)
		}
	}
	m := tap(t, sessionPRsModel(t), keyTabbed, keyTabbed, runes("/"), runes("i"), runes("d"))
	if m.linksTab != tabListPrefix+"ideas" || m.linksInput.Value() != "id" {
		t.Errorf("/ then typing filters any tab: %q on %q", m.linksInput.Value(), m.linksTab)
	}
}

// A click on a PR's row selects it and one on a tab shows that tab.
func TestSessionScreenClicks(t *testing.T) {
	m := sessionPRsModel(t)
	click := func(m model, text string) model {
		for y, l := range strings.Split(strip2(m.View()), "\n") {
			if i := strings.Index(l, text); i >= 0 {
				res, cmd := m.Update(tea.MouseMsg{X: ansi.StringWidth(l[:i]) + 1, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
				return runAll(t, res.(model), cmd)
			}
		}
		t.Fatalf("%q isn't on screen:\n%s", text, strip2(m.View()))
		return m
	}
	if m = click(m, "fix the flaky"); m.prRow() != boardFix {
		t.Errorf("a click selects the PR: on %q", m.prRow())
	}
	if m = click(m, "ideas 1"); m.linksTab != tabListPrefix+"ideas" {
		t.Errorf("a click shows the tab: %q", m.linksTab)
	}
}

// An install that knew the old keys is told once where they went.
func TestSessionPRKeysMovedNote(t *testing.T) {
	if keyLayout != 10 {
		t.Fatalf("layout %d", keyLayout)
	}
	n := keysMovedNote(5)
	for _, want := range []string{"^O", "/", " o ", "browser", "Tab and Shift+Tab switch tabs", "→ enters the pane"} {
		if !strings.Contains(n, want) {
			t.Errorf("the note leaves out %q: %s", want, n)
		}
	}
}

func TestSessionPRBrowserTabs(t *testing.T) {
	m := sessionPRsModel(t)
	snap := func() *webSnap {
		return m.webSnapshot(webSnapReq{force: true, topCols: 170, listCols: 50, paneCols: 118, rows: 42})
	}
	s := snap()
	if s.screen == nil || len(s.tabs) < 2 || len(s.modal) != 0 || s.sel != boardReady {
		t.Fatal("session PR screen hidden")
	}
	for _, i := range []int{1, 0} {
		tab := s.tabs[i]
		if m.tabAt(tab.Start) != tab.To {
			t.Fatal("web and terminal tabs disagree")
		}
		m, _, _ = m.updateWeb(webSelectMsg{id: tab.From, tab: tab.To})
		s = snap()
		if m.linksTab != tab.To || (s.screen != nil) != (i == 0) {
			t.Fatalf("click to %s", tab.To)
		}
	}
}

func TestSessionMarksStayInScope(t *testing.T) {
	m := tap(t, sessionPRsModel(t), keyG)
	m.prMarks = map[string]bool{boardReady: true}
	m = tap(t, m, keyO)
	if len(m.prMarks) != 0 {
		t.Fatal("parent marks leaked into the session")
	}
	m = tap(t, m, keyEscape)
	if !m.prMarks[boardReady] {
		t.Fatal("lost the parent selection")
	}
}

func TestSessionPRDiffSwitch(t *testing.T) {
	for _, width := range []int{44, 80, 190} {
		m := sessionPRsModel(t)
		m.width, m.height = width, 24
		for _, pane := range []bool{false, true} {
			if pane {
				m = tap(t, m, tea.KeyMsg{Type: tea.KeyEnter})
			}
			for _, want := range []string{partDesc, partDiff, partActions, partAct} {
				var snap webSnap
				m.webScreenSnap(&snap)
				title := strip2(snap.screen.parts[0].lines[0])
				row := strings.Split(strip2(m.View()), "\n")[sideHead]
				_, labels := m.prViewTabs(m.prPaneWidth())
				label := labels[want]
				if !strings.Contains(label, "[f]") {
					t.Fatal(label)
				}
				if !strings.Contains(title, label) || !strings.Contains(row, label) {
					t.Errorf("width %d pane %v %q absent from %q / %q", width, pane, label, title, row)
				}
				if pane {
					cmd := reviewWebPress(t, &m, "desk", m.webFocus(), "f", true)
					m = runAll(t, m, cmd)
				} else {
					m = tap(t, m, runes("f"))
				}
				if !m.sessionScreen() || m.prView() != want || m.prScr.pane != pane {
					t.Fatalf("width %d pane %v: f failed", width, pane)
				}
			}
		}
	}
}

func TestSessionPRDiffSwitchWhileEditing(t *testing.T) {
	m := tap(t, sessionPRsModel(t), runes("/"), runes("f"))
	if m.showingDiff() || m.prScr.filter.Value() != "f" || strings.Contains(strip2(m.View()), "[f]") {
		t.Fatal("filter owns letters")
	}
	m = tap(t, m, keyEscape, runes("f"), runes("f"))
	if !m.showingDiff() || !strings.Contains(strip2(m.View()), "actions [f]") {
		t.Fatal("f after leaving filter")
	}
	m = tap(t, m, runes("c"), runes("f"))
	if m.prScr.review == nil || !m.showingDiff() || strings.Contains(strip2(m.View()), "[f]") {
		t.Fatal("comment box owns letters")
	}
}

func TestSessionPRDiffSwitchClick(t *testing.T) {
	for _, w := range []int{44, 80, 190} {
		m := sessionPRsModel(t)
		m.width = w
		for _, want := range []string{partDesc, partDiff, partActions, partAct, partDesc} {
			x, y := paneCell(t, m, "[f]")
			if y != sideHead {
				t.Fatal("shortcut outside heading")
			}
			m.clickPRPane(x+1, y)
			if !m.prScr.pane || m.prView() != want {
				t.Fatalf("width %d: click on shortcut missed, wanted %v", w, want)
			}
		}
	}
}

func TestKeyLayoutNotePositions(t *testing.T) {
	if len(keysMoved) != keyLayout-1 {
		t.Fatalf("layout %d needs %d notes, got %d", keyLayout, keyLayout-1, len(keysMoved))
	}
	for layout, prefix := range map[int]string{6: "^O shows session PRs", 10: "on ^O PRs, Tab and Shift+Tab"} {
		if !strings.HasPrefix(keysMovedNote(layout-1), "Keys moved: "+prefix) {
			t.Errorf("wrong first note for layout %d", layout)
		}
	}
}
