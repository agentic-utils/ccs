package tui

import (
	"hash/maphash"
	"strconv"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Folded steps: without a search, and unless ^T S shows them, the preview
// folds tool runs between replies into dim "N steps ›" lines. Which
// items fold is transcript.PlanFolds (internal/transcript/steps.go), shared
// with ccs serve's session page so the two never fold differently; this
// file draws its marks and handles ^T S and a click on a fold line, which
// opens or closes that one (OpenSteps).

// An empty OSC 8 marker keeps the id for clickPreview without making
// any visible characters into an underlined terminal link.
const foldScheme = "ccs-fold:"

func foldLine(mark transcript.FoldMark, width int) string {
	count := strconv.Itoa(mark.N) + " steps"
	if mark.N == 1 {
		count = "1 step"
	}
	glyph := " ›"
	if mark.Open {
		glyph = " ⌄"
	}
	label := count
	if mark.Runtime >= time.Second {
		timed := "Worked for " + transcript.FormatDuration(mark.Runtime) + " over " + count
		if len([]rune(timed))+4 <= width {
			label = timed
		}
	}
	return foldMarker(mark.ID) + "\033[90m  " + label + glyph + "\033[0m"
}

// foldMarker is what makes a line fold id's, for a click.
func foldMarker(id int) string {
	return "\033]8;;" + foldScheme + strconv.Itoa(id) + "\033\\\033]8;;\033\\"
}

// foldIn is the id of the fold line line is, if it is one.
func foldIn(line string) (int, bool) {
	_, rest, ok := strings.Cut(line, "\x1b]8;;"+foldScheme)
	if !ok {
		return 0, false
	}
	digits := rest[:len(rest)-len(strings.TrimLeft(rest, "0123456789"))]
	id, err := strconv.Atoi(digits)
	return id, err == nil
}

// foldSum stands for conv's fold state in its preview's key and resume
// point: 0 when nothing folds, else changing with every fold opened.
func foldSum(conv transcript.Conversation) uint64 {
	if !conv.FoldSteps {
		return 0
	}
	sum := uint64(1)
	for id, open := range conv.OpenSteps {
		if !open {
			continue
		}
		var h maphash.Hash
		h.SetSeed(previewSeed)
		h.WriteString(strconv.Itoa(id))
		sum += h.Sum64()
	}
	return sum
}

// toggleSteps is ^T S: every step shown, or folded again.
func (m *model) toggleSteps() {
	m.foldSteps = !m.foldSteps
	m.previewScroll = 0 // every turn moves: back to the newest
	saveSettings(m.settings())
}

// toggleStepFold opens or closes the selected session's fold id (a click on its
// line), keeping that line where it was on the screen: what it holds is
// drawn under it, so the lines below it grow or shrink by as much.
func (m *model) toggleStepFold(id int) {
	if len(m.filtered) == 0 {
		return
	}
	below := func() int {
		lines := m.previewLines()
		for i := len(lines) - 1; i >= 0; i-- {
			if f, ok := foldIn(lines[i]); ok && f == id {
				return len(lines) - i
			}
		}
		return -1
	}
	was := below()
	sid := m.filtered[m.cursor].conv.SessionID
	if m.openSteps == nil {
		m.openSteps = openFolds{}
	}
	open := m.openSteps[sid]
	if open == nil {
		open = map[int]bool{}
		m.openSteps[sid] = open
	}
	if open[id] {
		delete(open, id)
	} else {
		open[id] = true
	}
	stats.Record("tui.open_steps", stats.Mouse)
	if now := below(); was >= 0 && now >= 0 {
		m.previewScroll = min(max(0, m.previewScroll+now-was), m.maxPreviewScroll())
	}
}

// openFolds is the folds opened by a click: per session id, by fold id.
type openFolds map[string]map[int]bool
