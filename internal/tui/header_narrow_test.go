package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

// The header counts prompts and questions, and at 80 columns drops the
// tagline and version rather than either count.
func TestHeaderCountsWhatWaitsAtEveryWidth(t *testing.T) {
	at := time.Now()
	m, _ := needsModel(t, &at)
	m.account = "someone.with.a.long.address@example.com"
	for _, w := range []int{80, 100, 200} {
		m.width = w
		rows := strings.Split(strip2(m.View()), "\n")
		if !strings.Contains(rows[0], "^T Y 2 waiting, 2 asked") || !strings.Contains(rows[0], "? help") {
			t.Errorf("%d wide: %q", w, rows[0])
		}
		if got := strings.Contains(rows[0], "coding cli sessions"); w != 100 && got != (w == 200) { // at 100 it depends on the notes
			t.Errorf("%d wide: the tagline is there %v: %q", w, got, rows[0])
		}
		if !strings.Contains(rows[1], "(6/6)") || ansi.StringWidth(rows[1]) > w {
			t.Errorf("%d wide: the count is cut: %q", w, rows[1])
		}
	}
	m.chatStatus["held"], m.chatStatus["tab"] = m.chatStatus["busy"], m.chatStatus["busy"]
	m.heldPrompt = nil
	m.noteHeader()
	if row := strings.Split(strip2(m.View()), "\n")[0]; !strings.Contains(row, "^T Y 2 asked") {
		t.Errorf("only questions left: %q", row)
	}
}

// The PR screen's hint row keeps the ways out and help when it is narrow.
func TestPRScreenHintsKeepTheWayOut(t *testing.T) {
	m := model{prScr: &prScreen{}}
	for _, w := range []int{80, 60, 200} {
		m.width = w
		h := strip2(m.prScreenHints())
		if !strings.HasSuffix(h, "esc back · ^G close · ? help") || ansi.StringWidth(h) > w-1 {
			t.Errorf("%d wide: %q", w, h)
		}
	}
}
