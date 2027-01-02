package tui

import "github.com/charmbracelet/x/ansi"

// The PR screen's right pane as sections, top to bottom: the one description
// of it that the terminal draws (prRightPane) and the web page is sent
// (webscreen.go). A section holds all of its lines, not only those in view:
// the terminal cuts it to its rows, the page scrolls it itself.

// prPart is a section of the pane.
type prPart struct {
	name  string // what scrolls (partDesc...); "" for one that is always whole
	lines []string
	at    int      // its first line in view
	rows  int      // the rows it has
	cur   int      // the line under the diff's cursor, -1 for none
	box   []string // a review being written on a line, drawn under line under
	under int
}

// The sections that scroll.
const (
	partDesc = "desc"
	partAct  = "act"
	partDiff = "diff"
)

// fixedPart is a section that is always whole.
func fixedPart(lines ...string) prPart { return prPart{lines: lines, rows: len(lines), cur: -1} }

// line is line i of the section, its box's among them, "" past its end.
func (p prPart) line(i int) string {
	if n := len(p.box); n > 0 && i > p.under {
		if i <= p.under+n {
			return p.box[i-p.under-1]
		}
		i -= n
	}
	if i < 0 || i >= len(p.lines) {
		return ""
	}
	if i == p.cur { // the cursor: what c comments on
		return "\033[1;33m▌\033[0m" + ansi.TruncateLeft(cleanLine(p.lines[i]), 1, "")
	}
	return cleanLine(p.lines[i])
}

// view is the section's rows as the terminal shows them, width wide, with a
// scrollbar when it doesn't all fit.
func (p prPart) view(width int) []string {
	out := make([]string, 0, p.rows)
	thumb, size, bar := scrollThumb(len(p.lines)+len(p.box), p.at, p.rows)
	for i := 0; i < p.rows; i++ {
		l := p.line(p.at + i)
		if bar && p.name != "" {
			l = withBar(l, width, barCell(i, thumb, size))
		}
		out = append(out, l)
	}
	return out
}

// prPaneParts is the right pane, width wide in rows rows: a heading naming
// the two views (the one shown marked, reversed while the pane has the keys)
// and saying what it shows, then the conversation or the diff, then a review
// being written on neither of its lines.
func (m model) prPaneParts(width, rows int) []prPart {
	sc := m.prScr
	if sc.jobs != nil {
		return []prPart{fixedPart(sc.jobs.lines(width, rows)...)}
	}
	if sc.sel == "" { // The list explains the empty result.
		return nil
	}
	box := m.prReviewBox(width)
	body := rows - 1
	if !m.reviewOnLine() {
		body = max(body-len(box), 1)
	}
	heading := func(s string) prPart {
		tabs, _ := m.prViewTabs(width)
		return fixedPart(" " + ansi.Truncate(tabs+" "+s, width-2, "…") + "\033[0m")
	}
	if m.actionsVisible() {
		title := ""
		if a := sc.actions; a != nil && a.id != 0 {
			title = a.job.Name
		}
		return []prPart{heading(title), sc.actionPart(body)}
	}
	var out []prPart
	if !m.showingDiff() {
		out = append([]prPart{heading(m.pageHeading())}, m.pageView(width, body).parts()...)
	} else {
		lines, _, _ := m.diffLines(width) // first: it keeps the view's place when it draws afresh
		p := prPart{name: partDiff, lines: lines, rows: body, cur: -1, at: min(max(sc.diffScroll, 0), max(len(lines)-1, 0))}
		if sc.pane {
			p.cur = sc.diffCur
		}
		if m.reviewOnLine() {
			post := sc.review.post
			on := diffTarget{post.Path, post.Line, post.Side}
			row := sc.diffCache.reviewRow(on, sc.diffCur)
			if row < 0 || m.changedReview(sc.review) {
				// The line has gone or changed. Never attach the draft to
				// whatever happens to be at its old position.
				p.cur, p.rows = -1, max(1, body-len(box))
				return []prPart{heading(m.diffHeading()), p, fixedPart(box...)}
			}
			p.box, p.under = box, row
			for p.under+1 < len(lines) && sc.diffCache.targets[p.under+1] == on {
				p.under++
			}
			// A wrapped line can fill the entire pane. Keep the box in
			// view with a continuation row of the same line, without
			// moving either reader's actual cursor.
			p.at = max(min(p.at, row), p.under+1+len(box)-body)
			p.cur = max(row, p.at)
			if p.cur > p.under {
				p.cur = -1
			}
		}
		out = []prPart{heading(m.diffHeading()), p}
	}
	if len(box) > 0 && !m.reviewOnLine() {
		// A compact header can still grow with failing checks. Keep the
		// confirmation and its answer keys visible even then.
		if sc.review.asking {
			left := max(0, rows-len(box))
			for i := range out {
				if out[i].rows > left {
					out = out[:i+1]
					out[i].rows = left
					out[i].lines = out[i].lines[:min(left, len(out[i].lines))]
					break
				}
				left -= out[i].rows
			}
		}
		out = append(out, fixedPart(box...))
	}
	return out
}

// reviewRow finds the draft's target at this reader's width. The terminal
// and browser have independent cursors even when editing the same draft.
func (c *prDiffCache) reviewRow(on diffTarget, cursor int) int {
	if t, ok := c.targets[cursor]; ok && t == on {
		return cursor
	}
	for i, path := range c.names {
		if path != on.path {
			continue
		}
		end := len(c.lines)
		if i+1 < len(c.files) {
			end = c.files[i+1]
		}
		for row := c.files[i]; row < end; row++ {
			if c.targets[row] == on {
				return row
			}
		}
	}
	return -1
}

// prRightPane is the right pane's lines.
func (m model) prRightPane(width, rows int) []string {
	var out []string
	for _, p := range m.prPaneParts(width, rows) {
		out = append(out, p.view(width)...)
	}
	return m.drawPRSel(out)
}
