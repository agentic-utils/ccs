package tui

import "slices"

// Selecting a PR's text by dragging (^G, and a PR on ^Y): the drag, the copy
// and the drawing are selection.go's, as for a conversation. What is here is
// what the pane has to select from: its sections, each selected and scrolled
// by itself.

// prSection is a part of the right pane as it is on the screen: rows of it
// from row top, line first of lines on the first of them.
type prSection struct {
	part             selPart
	top, rows, first int
	lines            []string
}

// prSections is the right pane's sections, top to bottom.
func (m model) prSections() []prSection {
	sc := m.prScr
	if sc == nil || sc.sel == "" {
		return nil
	}
	top, rows := sideHead+1, m.prBodyRows()
	if m.actionsVisible() {
		p := sc.actionPart(rows)
		return []prSection{{selPRActivity, top, rows, p.at, p.lines}}
	}
	if m.showingDiff() {
		lines, _, _ := m.diffLines(m.prPaneWidth())
		return []prSection{{selPRDiff, top, rows, min(max(sc.diffScroll, 0), max(len(lines)-1, 0)), lines}}
	}
	v := m.pageView(m.prPaneWidth(), rows)
	return []prSection{
		{selPRHead, top, len(v.head), 0, v.head},
		{selPRDesc, top + len(v.head), v.descRows, v.descAt, v.desc},
		{selPRActivity, top + v.top() + 1, v.actRows, v.actAt, v.act},
	}
}

// point is the line and column of screen cell (x, y), the pane's columns
// starting at left, kept on the section's lines in view.
func (s prSection) point(x, y, left, width int) selPoint {
	row := min(max(y-s.top, 0), s.rows-1)
	return selPoint{min(s.first+row, len(s.lines)-1), min(max(x-left, 0), width-2)} // never the scrollbar's column
}

// startPRSel starts a selection in the section the button went down on;
// false on a heading, a blank row or anything else with no text.
func (m *model) startPRSel() bool {
	left := m.prListWidth() + 1
	for _, s := range m.prSections() {
		if y := m.sel.py; y >= s.top && y < s.top+s.rows && s.first+y-s.top < len(s.lines) {
			a := s.point(m.sel.px, y, left, m.prPaneWidth())
			m.sel.part, m.sel.snap = s.part, s.lines
			m.sel.a, m.sel.h, m.sel.shown = a, a, true
			return true
		}
	}
	return false
}

// dragPRSel follows the pointer to screen cell (x, y), scrolling the section
// a line a move past its top or bottom.
func (m *model) dragPRSel(x, y int) {
	s, ok := m.selSection()
	if !ok {
		m.sel.shown = false // its text is gone: nothing to copy
		return
	}
	n := 0
	switch {
	case y < s.top && s.first > 0:
		n = -1
	case y >= s.top+s.rows && s.first+s.rows < len(s.lines):
		n = 1
	}
	if n != 0 && s.part == selPRDiff {
		m.scrollDiff(n)
	} else if n != 0 && s.part != selPRHead {
		m.scrollSection(n, s.part == selPRDesc)
	}
	if n != 0 {
		s, _ = m.selSection()
	}
	m.sel.h = s.point(x, y, m.prListWidth()+1, m.prPaneWidth())
}

// selSection is the section the selection is in as it is now, the selection
// moved with its text when something read since moved that. ok is false when
// the text is no longer there.
func (m *model) selSection() (prSection, bool) {
	for _, s := range m.prSections() {
		if s.part == m.sel.part {
			sel, ok := m.sel.on(s.lines)
			m.sel = sel
			return s, ok
		}
	}
	return prSection{}, false
}

// on is the selection on lines, what its section shows now: on the same text,
// where it was or as far down as the lines that came in above it.
func (s previewSel) on(lines []string) (previewSel, bool) {
	from, to := s.selSpan()
	for _, d := range []int{0, len(lines) - len(s.snap)} {
		a, b := from.line+d, to.line+d+1
		if a < 0 || b > len(lines) || to.line >= len(s.snap) || !slices.Equal(lines[a:b], s.snap[from.line:to.line+1]) {
			continue
		}
		s.a.line, s.h.line, s.snap = s.a.line+d, s.h.line+d, lines
		return s, true
	}
	return s, false
}

// drawPRSel draws the selection on the pane's rows, the heading's first: only
// what is copied, so not a line's border, numbers or sign.
func (m model) drawPRSel(rows []string) []string {
	if !m.sel.pr || !m.sel.shown {
		return rows
	}
	s, ok := m.selSection()
	if !ok {
		return rows
	}
	for i := 0; i < s.rows && s.first+i < len(s.lines); i++ {
		at := s.top - sideHead + i
		a, b, on := m.sel.selCols(s.first + i)
		if own, end, ok := textCols(s.lines[s.first+i]); ok {
			a, b = max(a, own), min(b, end)
		}
		if on && at < len(rows) {
			rows[at] = highlightLine(rows[at], a, min(b, m.prPaneWidth()-1))
		}
	}
	return rows
}
