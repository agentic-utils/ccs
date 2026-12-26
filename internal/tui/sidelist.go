package tui

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// The list beside a pane that the PR screen (^G) and the needs-you screen (^Y)
// are both drawn with: rows two lines tall under section headings on the left,
// the selected one's pane on the right, and the divider between them the
// list's scrollbar. Which display row shows which item is worked out in one
// place (sideItems), so drawing, scrolling and the mouse can't disagree.

// sideHead is the rows over the panes: the title and a rule.
const sideHead = 2

// sideItems is the item each display row of a list shows, -1 for a heading or
// the blank row before one, given each item's section. An item has two rows.
func sideItems(sections []string) []int {
	out := make([]int, 0, 2*len(sections)+4)
	for i, s := range sections {
		if i == 0 || sections[i-1] != s {
			if i > 0 {
				out = append(out, -1)
			}
			out = append(out, -1)
		}
		out = append(out, i, i)
	}
	return out
}

// sideRowOf is the first display row of item i, -1 for none.
func sideRowOf(items []int, i int) int {
	for r, it := range items {
		if it == i && i >= 0 {
			return r
		}
	}
	return -1
}

// sideTop is the first display row to draw in a view of rows, as near top as
// showing the whole of item cur needs, its heading with it when it's the
// first of its section.
func sideTop(items []int, cur, top, rows int) int {
	at := sideRowOf(items, cur)
	top = min(max(top, 0), max(len(items)-rows, 0))
	if at < 0 {
		return top
	}
	first := at
	if at > 0 && items[at-1] < 0 {
		first--
	}
	top = min(top, first)
	if at+1 >= top+rows {
		top = min(at+2-rows, at)
	}
	return max(top, 0)
}

// sideList is a list as drawn: what its rows are, and how each looks.
type sideList struct {
	sections []string
	cur      int                                 // the selected item
	focused  bool                                // the list has the keys, not the pane
	mark     func(i int) string                  // the column after the cursor's
	lines    func(i, width int) (string, string) // an item's two lines
}

// draw is the rows of l in view from display row top, width wide.
func (l sideList) draw(top, width, rows int) []string {
	items := sideItems(l.sections)
	out := make([]string, 0, rows)
	for r := top; r < min(top+rows, len(items)); r++ {
		i := items[r]
		line := ""
		switch {
		case i < 0 && r+1 < len(items) && items[r+1] >= 0:
			line = " \033[90m─ " + l.sections[items[r+1]] + " ─\033[0m"
		case i < 0: // the blank row before a heading
		default:
			mark := l.mark(i)
			if mark == "*" {
				mark = " * "
			}
			first, second := l.lines(i, width-2-ansi.StringWidth(mark))
			line = "  " + mark + first
			if i == l.cur {
				line = " ›" + mark + first
			}
			if r > 0 && items[r-1] == i {
				line = strings.Repeat(" ", 2+ansi.StringWidth(mark)) + second
			}
			if i == l.cur {
				out = append(out, cursorFill(line, width, l.focused))
				continue
			}
		}
		out = append(out, ansi.Truncate(line, width, "…"))
	}
	return out
}

// cursorFill is a line of the row under a list's cursor: filled to width as
// the session list's selection is while the list has the keys, else on grey,
// so it still shows which row the pane beside it is about.
func cursorFill(line string, width int, focused bool) string {
	line = padRight(ansi.Truncate(ansi.Strip(line), width, "…"), width)
	if focused {
		return selectedStyle.Render(line)
	}
	return userBg + "\033[1m" + line + "\033[0m"
}

// pickRows is a small menu's rows, a line each, the one under the cursor
// filled as wide as the widest.
func pickRows(rows []string, cur int) string {
	width := 0
	for _, r := range rows {
		width = max(width, ansi.StringWidth(r)+3)
	}
	var b strings.Builder
	for i, r := range rows {
		if i == cur {
			b.WriteString(cursorFill("› "+r, width, true) + "\n")
		} else {
			b.WriteString("  " + r + "\n")
		}
	}
	return b.String()
}

// sideRule is the rule over the panes or under them, joining the divider after
// lw columns with join.
func sideRule(lw, width int, join string) string {
	return "\033[90m" + strings.Repeat("─", lw) + join + strings.Repeat("─", max(width-lw-1, 0)) + "\033[0m"
}

// joinSides puts a list's lines and a pane's side by side, rows of them, the
// divider between them holding the list's scrollbar thumb (size 0 for none).
func joinSides(left, right []string, lw, pw, rows, thumb, size int) []string {
	out := make([]string, rows)
	for i := range out {
		l, r := "", ""
		if i < len(left) {
			l = ansi.Truncate(left[i], lw, "")
		}
		if i < len(right) {
			r = right[i]
		}
		out[i] = padRight(l+"\033[0m", lw) + barCell(i, thumb, size) + ansi.Truncate(r, pw, "") + "\033[0m"
	}
	return out
}
