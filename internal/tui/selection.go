package tui

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func (s previewSel) stale(m model) bool {
	if s.session != "" && s.session != m.selectedSession() {
		return true
	}
	if s.frame == nil {
		return false
	}
	top, rows, left := m.msgArea()
	f := s.frame
	if len(m.filtered) == 0 || top != f.top || rows != f.rows || left != f.left || m.paneWidth() != f.width || m.previewScroll != f.scroll {
		return true
	}
	if s.py < top {
		return !slices.Equal(f.lines, m.previewHeader(m.filtered[m.cursor].conv, m.freeQuery()))
	}
	return !slices.Equal(f.lines, m.previewLines())
}

// A stream can replace rows without changing the session or line count.
// Keep the original rows independent of the mutable preview cache.
type pressFrame struct {
	top, rows, left, width, scroll int
	lines                          []string
}

func (m *model) capturePress() {
	top, rows, left := m.msgArea()
	var lines []string
	if m.sel.py < top {
		lines = m.previewHeader(m.filtered[m.cursor].conv, m.freeQuery())
	} else {
		lines = m.previewLines()
	}
	m.sel.frame = &pressFrame{top, rows, left, m.paneWidth(), m.previewScroll, slices.Clone(lines)}
}

// ccs holds the mouse, so the terminal's own selection only works with ⌥
// held. Dragging in the preview selects its text here instead, and letting go
// copies it: previewSel is that drag.
type previewSel struct {
	frame    *pressFrame
	session  string
	pinned   bool
	pressed  bool     // the left button went down on the preview and hasn't come up
	px, py   int      // where it went down, on the screen
	dragging bool     // it moved a cell or more: a drag, not a click
	shown    bool     // a selection to draw: being dragged, or let go and not cleared yet
	a, h     selPoint // where the drag started and where it is now
	part     selPart  // what it began in, which it never leaves: a and h are lines of that
	pr       bool     // the press was on a PR's pane (^G, ^Y), not a conversation's
	snap     []string // a PR section's lines as a and h count them: what's read since may move them (on)
	bar      bool     // the press was on the scrollbar: a drag moves its thumb
	grab     int      // how far down the thumb it was taken hold of
}

// selPart is a part of the screen whose text is selected by itself.
type selPart int

const (
	selMessages selPart = iota
	selDetails          // the details over the messages: its lines are the header's rows
	selPRHead           // a PR's title and facts
	selPRDesc
	selPRActivity
	selPRDiff
)

// selPoint is a place in the preview's message lines: the line (an index
// into previewLines, so it holds while the preview scrolls) and the column.
type selPoint struct{ line, col int }

func (p selPoint) before(q selPoint) bool {
	return p.line < q.line || p.line == q.line && p.col < q.col
}

// selSpan is the selection's first and last cell, in order.
func (s previewSel) selSpan() (from, to selPoint) {
	if s.h.before(s.a) {
		return s.h, s.a
	}
	return s.a, s.h
}

// selCols is the [start, end) columns of line the selection covers, ok false
// when it covers none of it.
func (s previewSel) selCols(line int) (start, end int, ok bool) {
	if !s.shown {
		return 0, 0, false
	}
	from, to := s.selSpan()
	if line < from.line || line > to.line {
		return 0, 0, false
	}
	start, end = 0, 1<<30
	if line == from.line {
		start = from.col
	}
	if line == to.line {
		end = to.col + 1
	}
	return start, end, true
}

// msgArea is where the preview's message lines are on the screen: the first
// row under the fixed header, how many rows, and the first column.
func (m model) msgArea() (top, rows, x int) {
	_, _, previewTop := m.listLayout()
	header := 0
	if len(m.filtered) > 0 {
		header = len(m.previewHeader(m.filtered[m.cursor].conv, m.freeQuery()))
	}
	if sw := m.sidebarWidth(); sw > 0 {
		x = sw + 1
	}
	rows = max(m.previewRenderHeight()-header, 1)
	return previewTop + header, rows, x
}

// pointAt is the message line and column under screen cell (x, y), and
// whether there is one.
func (m model) pointAt(x, y int) (selPoint, bool) {
	top, rows, left := m.msgArea()
	lines := m.previewLines()
	if y < top || y >= top+rows || len(lines) == 0 {
		return selPoint{}, false
	}
	start, _, sticky := m.previewWindow(lines, rows)
	row := y - top - m.previewLead(lines, rows)
	if row < 0 { // the empty rows over a short conversation: its start
		return selPoint{}, true
	}
	if sticky >= 0 { // the pinned prompt takes the top row: it's the first line under it
		row = max(row-1, 0)
	}
	line := min(start+row, len(lines)-1)
	col := min(max(x-left, 0), max(m.paneWidth()-2, 0)) // never the scrollbar's column
	return selPoint{line, col}, true
}

// headerPoint is the row of the details and the column under screen cell
// (x, y), kept on them; ok is whether the cell is on one. The summary line
// over them isn't: a click there shows and hides them.
func (m model) headerPoint(x, y int) (p selPoint, ok bool) {
	_, _, previewTop := m.listLayout()
	top, _, left := m.msgArea()
	last := top - previewTop - 1
	row := y - previewTop
	if last < 1 {
		return selPoint{}, false
	}
	return selPoint{min(max(row, 1), last), min(max(x-left, 0), max(m.paneWidth()-1, 0))}, row >= 1 && row <= last
}

// headerText is what a drag over the details selected, a line a row, as shown.
func (m model) headerText(from, to selPoint) string {
	if len(m.filtered) == 0 {
		return ""
	}
	header := m.previewHeader(m.filtered[m.cursor].conv, m.freeQuery())
	var out []string
	for l := from.line; l <= to.line && l < len(header); l++ {
		plain := ansi.Strip(header[l])
		start, end := 0, ansi.StringWidth(plain)
		if l == from.line {
			start = from.col
		}
		if l == to.line {
			end = min(end, to.col+1)
		}
		if end > start {
			out = append(out, strings.TrimSpace(ansi.Cut(plain, start, end)))
		}
	}
	return strings.Trim(strings.Join(out, "\n"), "\n")
}

// previewBar is the preview's scrollbar: the lines it stands for, how many
// rows it has, and its thumb. ok is false when everything fits.
func (m model) previewBar() (total, rows, top, size int, ok bool) {
	if len(m.filtered) == 0 {
		return
	}
	lines := m.previewLines()
	_, rows, _ = m.msgArea()
	above := m.preview.above(m.filtered[m.cursor].conv)
	start, _, _ := m.previewWindow(lines, rows)
	total = above + len(lines)
	top, size, ok = scrollThumb(total, above+start, rows)
	return
}

// pressBar takes hold of the preview's scrollbar when (x, y) is on it: the
// thumb where it was pressed, or, on the track, the thumb brought there.
func (m *model) pressBar(x, y int) bool {
	msgTop, _, left := m.msgArea()
	_, rows, top, size, ok := m.previewBar()
	r := y - msgTop
	if !ok || x < left+m.paneWidth()-1 || r < 0 || r >= rows {
		return false
	}
	m.sel = previewSel{pressed: true, bar: true, grab: size / 2}
	if r >= top && r < top+size {
		m.sel.grab = r - top
	} else {
		m.dragBar(y)
	}
	return true
}

// dragBar scrolls the preview so the thumb is under the pointer.
func (m *model) dragBar(y int) {
	msgTop, _, _ := m.msgArea()
	total, rows, _, size, ok := m.previewBar()
	if !ok || rows <= size {
		return
	}
	top := min(max(y-msgTop-m.sel.grab, 0), rows-size)
	start := (top*(total-rows) + (rows-size)/2) / (rows - size)
	m.previewScroll = total - rows - start
	m.previewScroll = min(m.previewScroll, m.maxPreviewScroll()) // builds the earlier messages it needs
}

// selectDrag follows the pointer while the button is held. The first move of
// a cell or more starts a selection where the button went down; dragging past
// the top or bottom of the messages scrolls the preview a line a move.
func (m model) selectDrag(msg tea.MouseMsg) model {
	if m.sel.bar {
		m.dragBar(msg.Y)
		return m
	}
	if !m.sel.dragging {
		if msg.X == m.sel.px && msg.Y == m.sel.py {
			return m
		}
		m.sel.dragging = true // no longer a click, wherever it started
		if m.sel.pr {
			if !m.startPRSel() {
				return m
			}
		} else {
			a, ok := m.pointAt(m.sel.px, m.sel.py)
			if ok {
				lines := m.previewLines()
				top, rows, _ := m.msgArea()
				if _, _, pin := m.previewWindow(lines, rows); pin >= 0 && m.sel.py == top {
					m.sel.pinned = true
					a.line = pin
				}
			}
			if !ok { // over the messages: the details, or the summary line, which has nothing to select
				if a, ok = m.headerPoint(m.sel.px, m.sel.py); !ok {
					return m
				}
				m.sel.part = selDetails
			}
			m.sel.a, m.sel.h, m.sel.shown = a, a, true
		}
	}
	if !m.sel.shown {
		return m
	}
	if m.sel.pr {
		m.dragPRSel(msg.X, msg.Y)
		return m
	}
	if m.sel.part == selDetails {
		m.sel.h, _ = m.headerPoint(msg.X, msg.Y)
		return m
	}
	top, rows, left := m.msgArea()
	if m.sel.pinned {
		m.sel.h.col = min(max(msg.X-left, 0), max(m.paneWidth()-2, 0))
		return m
	}
	oldScroll := m.previewScroll
	beforeScroll := len(m.previewLines())
	y := msg.Y
	switch {
	case y < top:
		m.previewScroll = min(m.previewScroll+1, m.maxPreviewScroll())
		y = top
	case y >= top+rows:
		m.previewScroll = max(m.previewScroll-1, 0)
		y = top + rows - 1
	}
	if p, ok := m.pointAt(msg.X, y); ok {
		// Lazy loading inserts rows above both ends of the drag.
		if n := len(m.previewLines()); n > beforeScroll {
			m.sel.a.line += n - beforeScroll
		}
		m.sel.h = p
	}
	if oldScroll != m.previewScroll || beforeScroll != len(m.previewLines()) {
		m.capturePress()
	}
	return m
}

// selectRelease ends the press: a drag copies what it selected and stays
// drawn until the next click, key or scroll; a click does what a click on
// the preview always did.
func (m model) selectRelease() model {
	if m.sel.bar {
		m.sel = previewSel{}
		return m
	}
	if !m.sel.dragging {
		x, y, pr := m.sel.px, m.sel.py, m.sel.pr
		m.sel = previewSel{}
		if pr {
			m.clickPRPane(x, y)
		} else {
			m.clickPreview(x, y)
		}
		return m
	}
	m.sel.frame = nil
	m.sel.pressed, m.sel.dragging = false, false
	if !m.sel.shown {
		return m
	}
	from, to := m.sel.selSpan()
	text := ""
	switch {
	case m.sel.pr: // as it was selected, whatever has been read since
		text = selectionText(m.sel.snap, from, to)
	case m.sel.part == selDetails:
		text = m.headerText(from, to)
	default:
		text = selectionText(m.previewLines(), from, to)
	}
	if text != "" {
		stats.Record("tui.copy_selection", stats.Mouse)
		m.copyPending = text
	}
	return m
}

// clickPreview is a click on the preview at screen cell (x, y): open the link
// under it, or show or hide the details from the summary line.
func (m *model) clickPreview(x, y int) {
	if len(m.filtered) == 0 {
		return
	}
	if m.onJumpBar(x, y) { // the mouse's Shift+↓
		stats.Record("tui.jump_bottom", stats.Mouse)
		m.previewScroll = 0
		return
	}
	_, _, previewTop := m.listLayout()
	_, _, paneX := m.msgArea()
	// ccs has the mouse, so the terminal never sees a click on a link: open it here.
	lines := strings.Split(m.renderPreview(m.filtered[m.cursor], m.previewRenderHeight()), "\n")
	row := y - previewTop
	if row < 0 || row >= len(lines) {
		return
	}
	if id, ok := foldIn(lines[row]); ok { // anywhere on a fold line opens or closes it
		m.toggleStepFold(id)
		return
	}
	m.linkPending = linkAt(lines[row], x-paneX)
	// A click anywhere on the summary line (its first) shows or hides the
	// details; the detail rows below it hold links and stay put.
	if m.linkPending != "" {
		stats.Record("tui.link_open", stats.Mouse)
	} else if row == 0 {
		stats.Record("tui.details", stats.Mouse)
		m.toggleHeader()
	}
}

// textMark is where a line's own text starts, on a line drawn beside
// something that isn't part of it: a border, a diff's line numbers and its +
// or -. A second one is where the text ends and decoration follows. Like the
// soft-wrap marks it is taken off before drawing (cleanLine).
const textMark = "\x1d"

// gutter is left and text on one line, left never copied.
func gutter(left, text string) string { return left + textMark + text }

// underGutter is a line of bodyLines after left, neither left nor the
// line's own indent copied.
func underGutter(left, line string) string {
	const indent = "  "
	line, mark := splitMark(line)
	if text, ok := strings.CutPrefix(line, indent); ok {
		left, line = left+indent, text
	}
	if mark != 0 {
		left = string(rune(mark)) + left
	}
	return gutter(left, line)
}

// cleanLine is l without its marks, as drawn.
func cleanLine(l string) string {
	l, _ = splitMark(l)
	return strings.ReplaceAll(l, textMark, "")
}

// textCols is the columns [start, end) of l's own text, by its marks; ok is
// false for a line with none.
func textCols(l string) (start, end int, ok bool) {
	l, _ = splitMark(l)
	left, text, ok := strings.Cut(l, textMark)
	if !ok {
		return 0, 0, false
	}
	text, _, _ = strings.Cut(text, textMark)
	start = ansi.StringWidth(left)
	return start, start + ansi.StringWidth(text), true
}

// selectionText is the text from one cell to another of lines as shown,
// without colours: a line wrapped to fit is joined back onto the one above, a
// newline in the text stays one, and what isn't the line's own text (textMark,
// else the two columns every message line starts with: ● or ❯, or the indent)
// is left out, so a code block keeps its own indentation.
func selectionText(lines []string, from, to selPoint) string {
	var b strings.Builder
	for l := from.line; l <= to.line && l < len(lines); l++ {
		_, mark := splitMark(lines[l])
		plain := ansi.Strip(cleanLine(lines[l]))
		start, end := 0, ansi.StringWidth(plain)
		if l == from.line {
			start = from.col
		}
		if l == to.line {
			end = min(end, to.col+1)
		}
		if own, last, ok := textCols(lines[l]); ok {
			start, end = max(start, own), min(end, last)
		} else if mark == 0 {
			start = max(start, 2)
		}
		piece := ""
		if end > start {
			piece = ansi.Cut(plain, start, end)
		}
		if mark == softSpace || mark == softJoin {
			piece = strings.TrimLeft(piece, " ▎") // the indent, and a quote's bars, it was wrapped under
		}
		cut := false // the next line goes on from the very next character
		if l < to.line && l+1 < len(lines) {
			_, next := splitMark(lines[l+1])
			cut = next == softCut
		}
		if !cut {
			piece = strings.TrimRight(piece, " ") // a user row's padding
		}
		if l > from.line {
			switch {
			case mark == 0:
				b.WriteByte('\n')
			case mark == softSpace && piece != "":
				b.WriteByte(' ')
			}
		}
		b.WriteString(piece)
	}
	return strings.Trim(b.String(), "\n")
}

// highlightLine draws columns [start, end) of a preview line in reverse video.
func highlightLine(line string, start, end int) string {
	w := ansi.StringWidth(line)
	end = min(end, w)
	if start >= end {
		return line
	}
	return ansi.Cut(line, 0, start) + "\033[0m\033[7m" + ansi.Strip(ansi.Cut(line, start, end)) + "\033[0m" + ansi.Cut(line, end, w)
}

// copiedMsg is the clipboard write's outcome.
type copiedMsg struct {
	n   int
	err error
}

func copyCmd(text string) tea.Cmd {
	return func() tea.Msg {
		return copiedMsg{utf8.RuneCountInString(text), writeClipboard(text)}
	}
}

func (m *model) applyCopied(msg copiedMsg) {
	if m.screenCovers() { // where the PR screen says what a key did
		m.prActNote, m.prActBad = fmt.Sprintf("copied %d chars", msg.n), false
		if msg.err != nil {
			m.prActNote, m.prActBad = "Couldn't copy: "+msg.err.Error(), true
		}
		return
	}
	if msg.err != nil {
		m.errorMsg = "Couldn't copy: " + msg.err.Error()
		return
	}
	m.note(fmt.Sprintf("copied %d chars", msg.n))
}

// copyReply is ^X Y: the selected session's last reply to the clipboard, the
// keyboard's way to copy without the mouse.
func (m *model) copyReply() tea.Cmd {
	if len(m.filtered) == 0 {
		return nil
	}
	msgs := m.filtered[m.cursor].conv.Messages
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "assistant" {
			if text := strings.TrimSpace(transcript.CleanText(msgs[i].Text)); text != "" {
				return copyCmd(text)
			}
		}
	}
	m.note("no reply to copy")
	return nil
}

// clipboardTimeout is how long pbcopy may take.
const clipboardTimeout = 3 * time.Second

// pbcopy puts text on the macOS clipboard; errNoPbcopy where there is none.
var pbcopy = func(text string) error {
	path, err := exec.LookPath("pbcopy")
	if err != nil {
		return errNoPbcopy
	}
	return proc.RunInput(clipboardTimeout, text, path)
}

var errNoPbcopy = errors.New("no pbcopy")

// osc52 asks the terminal to put text on its clipboard (OSC 52), which reaches
// the machine you sit at over ssh; through tmux, wrapped for passthrough.
var osc52 = func(text string) {
	seq := "\033]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\a"
	if os.Getenv("TMUX") != "" {
		seq = "\033Ptmux;" + strings.ReplaceAll(seq, "\033", "\033\033") + "\033\\"
	}
	os.Stdout.WriteString(seq)
}

// writeClipboard copies text: pbcopy, and OSC 52 as well over ssh (pbcopy
// there is the remote machine's) or when there's no pbcopy. Nothing is ever
// pasted or typed.
func writeClipboard(text string) error {
	err := pbcopy(text)
	noPb := errors.Is(err, errNoPbcopy)
	if os.Getenv("SSH_TTY") != "" || noPb {
		osc52(text)
		if noPb {
			err = nil
		}
	}
	return err
}
