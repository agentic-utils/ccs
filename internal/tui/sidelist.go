package tui

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// Sessions, PRs and needs-you share the viewport, divider and pane layout.
// sideItems describes the two-line entries on the PR and needs-you screens.
// The session tree supplies its own rows, including fold headings and footers.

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
	first, _ := itemSpan(len(items), i, func(r int) int { return items[r] })
	return first
}

// itemSpan finds the consecutive display rows of one item. Headings and
// spacers have no item. Both lists keep each item's lines together.
func itemSpan(n, item int, itemAt func(int) int) (int, int) {
	if item >= 0 {
		for first := 0; first < n; first++ {
			if itemAt(first) == item {
				last := first
				for last+1 < n && itemAt(last+1) == item {
					last++
				}
				return first, last
			}
		}
	}
	return -1, -1
}

func sessionSpan(rows []listRow, cursor int) (int, int) {
	return itemSpan(len(rows), cursor, func(r int) int { return rows[r].item })
}

// sideTop is the first display row to draw in a view of rows, as near top as
// showing the whole of item cur needs, its heading with it when it's the
// first of its section.
func sideTop(items []int, cur, top, rows int) int {
	at, last := itemSpan(len(items), cur, func(r int) int { return items[r] })
	top = min(max(top, 0), max(len(items)-rows, 0))
	if at < 0 {
		return top
	}
	first := at
	if at > 0 && items[at-1] < 0 {
		first--
	}
	return min(at, revealRows(top, first, last, rows))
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
	line = ansi.Truncate(ansi.Strip(line), width, "…")
	if focused {
		return selectedLine(line, width)
	}
	return userBg + "\033[1m" + padRight(line, width) + "\033[0m"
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
	return drawSides(rows, thumb, size, false, func(i int) (string, string, int) {
		l, r := "", ""
		if i < len(left) {
			l = ansi.Truncate(left[i], lw, "")
		}
		if i < len(right) {
			r = right[i]
		}
		return padRight(l+"\033[0m", lw), ansi.Truncate(r, pw, "") + "\033[0m", i
	})
}

// drawSides joins each pair of prepared lines. Pinned rows have no position
// in the scrollbar (-1). A borrowed pane already has a tmux border.
func drawSides(rows, thumb, size int, borrowed bool, row func(int) (string, string, int)) []string {
	out := make([]string, rows)
	for i := range out {
		left, right, bar := row(i)
		if borrowed && (bar < thumb || bar >= thumb+size) {
			out[i] = left
			continue
		}
		out[i] = left + barCell(bar, thumb, size) + right
	}
	return out
}

func selectedLine(line string, width int) string {
	return selectedStyle.Render(padRight(line, width))
}

func paneBeside(width, list int) int {
	if list == 0 {
		return width
	}
	return max(width-list-1, 20)
}

// revealRows moves the window just far enough to include first through last.
// If they cannot all fit, the bottom of the selection takes precedence.
func revealRows(top, first, last, height int) int {
	return max(0, min(top, first), last-height+1)
}

// hit maps a click relative to the list body, excluding headers and footers.
func (v listViewport) hit(y, height int) (viewSlot, int, bool) {
	if y < 0 || y >= height {
		return slotRow, 0, false
	}
	slot, row, _ := v.at(y)
	return slot, row, true
}
