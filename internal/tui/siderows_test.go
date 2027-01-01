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
		out := l.draw(l.layout(40), 0, 40, 5)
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

func TestWrappedPRRows(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	stubFiles(t)
	m := openBoardKey(t, listModel(t))
	u := m.screenRows()[1].url
	p := m.prs[u]
	p.Title = strings.Repeat("garden 界 ", 40) + "findthissuffix"
	m.prs[u] = p
	w := m.prListWidth()
	d := m.prList().layout(w)
	start := sideRowOf(d.items, 1)
	for j := 0; j < 4; j++ {
		if d.items[start+j] != 1 {
			t.Fatal(d.items)
		}
		n := m.prScreenMouse(tea.MouseMsg{X: 3, Y: sideHead + start + j, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
		if n.prScr.sel != u {
			t.Fatalf("missed row %d", j)
		}
		m.prScr.sel = m.screenRows()[0].url
	}
	m.prScr.sel = u
	out, thumb, size := m.prListPane(w, 4)
	if m.prScr.top != start || len(out) != 4 || !strings.HasSuffix(strings.TrimSpace(strip2(out[2])), "…") {
		t.Fatal(m.prScr.top, start, out)
	}
	if a, b, _ := scrollThumb(len(d.items), start, 4); a != thumb || b != size {
		t.Fatal(thumb, size)
	}
	for _, line := range out {
		if ansi.StringWidth(line) != w {
			t.Fatal(line)
		}
	}
	var s webSnap
	m.webScreenSnap(&s)
	found := false
	for _, r := range s.rows {
		if r.sel {
			found = len(r.lines) == 4
		}
	}
	if !found {
		t.Fatal("missing wrapped web selection")
	}
	m.prScr.filter.SetValue("findthissuffix")
	if rows := m.screenRows(); len(rows) != 1 || rows[0].url != u {
		t.Fatal(rows)
	}
}

func TestTitleRowsWidths(t *testing.T) {
	first := "✓ one 界界 three four five"
	if got := titleRows(first, 50); len(got) != 1 || got[0] != first {
		t.Fatal(got)
	}
	if got := titleRows(first, 8); len(got) != 3 || got[0] != "✓ one" || got[1] != "  界界" || got[2] != "  three…" {
		t.Fatalf("%q", got)
	}
}
