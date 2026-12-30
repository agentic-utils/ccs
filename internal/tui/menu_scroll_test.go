package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/mcp"
)

// wheelPane turns the wheel a notch over the held prompt's box.
func wheelPane(m model, b tea.MouseButton) model {
	res, cmd := m.Update(tea.MouseMsg{X: m.width - 6, Y: m.height - 4, Button: b, Action: tea.MouseActionPress})
	return run(res.(model), cmd)
}

func askPane(m model) string { return strip2(strings.Join(m.chatAsk(), "\n")) }

// thumbRows are the rows of the box whose right border is the scrollbar's thumb.
func askThumb(m model) (rows []int) {
	for i, l := range strings.Split(askPane(m), "\n") {
		if strings.HasSuffix(strings.TrimRight(l, " "), "┃") {
			rows = append(rows, i)
		}
	}
	return rows
}

func longQuestion() mcp.HeldPrompt {
	var lines []string
	for i := range 40 {
		lines = append(lines, fmt.Sprintf("detail line %02d", i))
	}
	return mcp.HeldPrompt{ID: "q9", Session: "live", Tool: "AskUserQuestion", Questions: []mcp.HeldQuestion{
		{Question: strings.Join(lines, "\n"), Options: []string{"Alpha", "Beta"}},
		{Question: "Ship it?", Options: []string{"Yes", "No"}},
	}}
}

// A review taller than the pane has a scrollbar, says how much more there
// is, and the wheel scrolls it to the end, which lets Enter send it.
func TestReviewScrollsWithTheWheel(t *testing.T) {
	m, calls, tick := menuPane(t, longQuestion())
	m.height = 30
	for range 2 {
		tick(time.Second)
		m = keyType(redraw(m), tea.KeyEnter)
	}
	tick(time.Second)
	m = redraw(m)
	v, first := askPane(m), askThumb(m)
	if !strings.Contains(v, "Review · 2 answers") || !strings.Contains(v, "↓ more · ") || len(first) == 0 || first[0] != 1 {
		t.Fatalf("a scrollbar at its top, and more below (thumb %v):\n%s", first, v)
	}
	if !strings.Contains(strings.Join(m.chatAsk(), "\n"), "\033[1;7;"+amber+"m ↓ more") {
		t.Error("↓ more is in reverse video, not dim")
	}
	scroll := m.previewScroll
	m = wheelPane(m, tea.MouseButtonWheelDown)
	if got := m.menus["q9"].revTop; got != 3 || m.previewScroll != scroll {
		t.Fatalf("a notch is three lines of the review, never the conversation: %d", got)
	}
	for range 40 {
		m = wheelPane(m, tea.MouseButtonWheelDown)
	}
	v = askPane(m)
	if last := askThumb(m); strings.Contains(v, "↓ more") || !strings.Contains(v, "Ship it?") || last[0] <= first[0] {
		t.Fatalf("scrolled to its end (thumb %v):\n%s", last, v)
	}
	if len(*calls) != 0 {
		t.Fatal("the wheel sends nothing")
	}
	if m = keyType(m, tea.KeyEnter); len(*calls) != 1 {
		t.Error("the end seen with the wheel, Enter sends")
	}
}

func TestQuestionScrollsWithTheWheel(t *testing.T) {
	m, calls, tick := menuPane(t, longQuestion())
	m.height = 30
	tick(time.Second)
	m = redraw(m)
	if v := askPane(m); !strings.Contains(v, "detail line 00") || len(askThumb(m)) == 0 {
		t.Fatalf("a scrollbar beside a long question:\n%s", v)
	}
	seen := map[int]bool{}
	for range 40 {
		for i := range 40 {
			if strings.Contains(askPane(m), fmt.Sprintf("detail line %02d", i)) {
				seen[i] = true
			}
		}
		m = wheelPane(m, tea.MouseButtonWheelDown)
	}
	if len(seen) != 40 || !strings.Contains(askPane(m), "Beta") {
		t.Fatalf("the wheel shows every line on the way to the choices: %d\n%s", len(seen), askPane(m))
	}
	for range 40 {
		m = wheelPane(m, tea.MouseButtonWheelUp)
	}
	if v := askPane(m); !strings.Contains(v, "detail line 00") || !strings.Contains(v, "↓ more") {
		t.Fatalf("back at its top, with more below:\n%s", v)
	}
	m = keyType(m, tea.KeyEnter)
	if v := askPane(m); m.menus["q9"].step != 0 || !strings.Contains(v, "❯ 1.") || len(*calls) != 0 {
		t.Errorf("with the choices out of view the first key returns to them, answering nothing:\n%s", v)
	}
	if v := askPane(m); !strings.Contains(v, "press enter again") {
		t.Errorf("and says so:\n%s", v)
	}

	// Without the keys the wheel still scrolls it, and doesn't take them.
	m = keyType(m, tea.KeyEsc)
	at := askPane(m)
	m = wheelPane(m, tea.MouseButtonWheelDown)
	if m.heldKeysActive() || askPane(m) == at || !strings.Contains(askPane(m), "enter answer") {
		t.Errorf("scrolled without the keys:\n%s", askPane(m))
	}
}

// Scrolled down to its choices, a question takes Enter at once: the
// highlighted option is on screen, so there is nothing to go back to.
func TestEnterAfterScrollingToTheChoices(t *testing.T) {
	for _, focused := range []bool{true, false} {
		m, _, tick := menuPane(t, longQuestion())
		m.height = 30
		tick(time.Second)
		m = redraw(m)
		if !focused {
			m = keyType(m, tea.KeyEsc)
		}
		for range 40 {
			m = wheelPane(m, tea.MouseButtonWheelDown)
		}
		tick(time.Second)
		if !focused {
			m = keyType(m, tea.KeyEnter) // in
			tick(time.Second)
		}
		if v := askPane(m); m.menus["q9"].step != 0 || !strings.Contains(v, "❯ 1. Alpha") || !strings.Contains(v, "enter select") {
			t.Fatalf("focused %v: at the choices, Enter offered:\n%s", focused, v)
		}
		if m = keyType(m, tea.KeyEnter); m.menus["q9"].step != 1 || len(m.menus["q9"].picks[0]) != 1 {
			t.Errorf("focused %v: Enter chooses the highlighted option:\n%s", focused, askPane(m))
		}
	}
}

func TestShortQuestionHasNoScrollbar(t *testing.T) {
	m, _, _ := menuPane(t, colour())
	m = redraw(m)
	if len(askThumb(m)) != 0 || strings.Contains(askPane(m), "more ·") || m.overHeldPane(m.width-6, m.height-4) {
		t.Errorf("all of it shows:\n%s", askPane(m))
	}
}
