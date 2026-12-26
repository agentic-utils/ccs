package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
)

// A failure that doesn't fit on one row is wrapped, never cut: its end is
// often the command that puts it right.
func TestLongErrorIsReadInFull(t *testing.T) {
	const long = "stopped nightly-export, but couldn't resume it: couldn't open a tab: exit status 1. Bring it back with: ccs launch --name nightly-export --resume e2166948-f8d9-4653-b7ae-1f2eda69ca88 --cwd /home/demo/projects/a-folder-with-a-long-name/data"
	for _, width := range []int{80, 190} {
		m := listModel(t)
		m.width, m.height = width, 30
		short, _, _ := m.listLayout()
		m.errorMsg = long
		lines := strings.Split(strip2(m.View()), "\n")
		top, _, _ := m.listLayout()
		var got []string
		for _, l := range lines[2 : top-1] {
			got = append(got, strings.TrimSpace(l))
		}
		if s := strings.Join(got, " "); s != long {
			t.Errorf("%d columns: %q", width, s)
		}
		if !strings.HasPrefix(lines[top-1], "─") || top <= short {
			t.Errorf("%d columns: the list starts on row %d, under %q", width, top, lines[top-1])
		}
		if h := lipgloss.Height(m.View()); h > m.height {
			t.Errorf("%d columns: %d rows on a screen of %d", width, h, m.height)
		}
		m.errorMsg = strings.Repeat("word ", 1000)
		if rows := len(m.errorLines(width)); rows != errorRowsMax {
			t.Errorf("%d columns: %d rows for an endless one", width, rows)
		}
	}
}
