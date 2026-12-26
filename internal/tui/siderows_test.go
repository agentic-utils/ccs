package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// The selected row of ^G's and ^Y's list is filled like the session list's:
// both its lines, the whole width, and still marked while the pane has the keys.
func TestSideListSelectionFillsBothLines(t *testing.T) {
	lines := func(i, w int) (string, string) {
		return "\033[32m✓\033[39m title" + string(rune('A'+i)), "  \033[90mrepo#1\033[0m"
	}
	for _, focused := range []bool{true, false} {
		l := sideList{sections: []string{"ready", "ready"}, cur: 1, focused: focused, mark: func(int) string { return " " }, lines: lines}
		out := l.draw(0, 40, 5)
		fill := func(s string) string { return userBg + "\033[1m" + s + "\033[0m" }
		if focused {
			fill = func(s string) string { return selectedStyle.Render(s) }
		}
		if want := fill(padRight(" › ✓ titleB", 40)); out[3] != want {
			t.Errorf("focused %v, line 1:\n%q\nwant\n%q", focused, out[3], want)
		}
		if want := fill(padRight("     repo#1", 40)); out[4] != want {
			t.Errorf("focused %v, line 2:\n%q\nwant\n%q", focused, out[4], want)
		}
		if strings.Contains(ansi.Strip(out[1]), "›") {
			t.Errorf("only the selected one: %q", out[1])
		}
	}
}

// A row doesn't say again what its heading says, so who has it fits.
func TestPRRowsLeaveOutTheirHeading(t *testing.T) {
	stubBoard(t, true)
	stubPage(t)
	m := openBoardKey(t, listModel(t))
	m.width = 189
	v := strip2(m.View())
	if !strings.Contains(v, "widgets#11 · a topic") {
		t.Errorf("a ready row's second line is its repo and session:\n%s", v)
	}
	if !strings.Contains(v, "gadgets#13 · review required") {
		t.Errorf("a waiting one says what it waits for:\n%s", v)
	}
	m, _ = key(m, runes("/"))
	if m = typeIn(m, "ready to merge"); len(m.prScreenRows()) != 1 {
		t.Errorf("the filter still finds it by its status: %d rows", len(m.prScreenRows()))
	}
}

// Every popup's selected row is filled as the session list's is.
func TestPopupSelectionIsFilled(t *testing.T) {
	stubBoard(t, true)
	stubPage(t)
	on, _, _ := strings.Cut(selectedStyle.Render("x"), "x")
	filled := func(name, v string) {
		t.Helper()
		if !strings.Contains(v, on+"› ") {
			t.Errorf("%s: no filled row:\n%s", name, strip2(v))
		}
	}
	m := listModel(t)
	m.width, m.height = 120, 40
	addAs(t, "boss", "", "Ship the release", "", "")
	todos := openPop(m)
	filled("^O todos", todos.linksPopup())
	palette, _ := key(m, tea.KeyMsg{Type: tea.KeyCtrlT})
	palette, _ = key(palette, runes("f"))
	filled("^T F", palette.palettePopup())
	filled("^T A", m.focusPopup())
	filled("^T B", m.webMenuPopup())
}
