package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/transcript"
)

func hitsModel(n, height int) model {
	var msgs []transcript.Message
	for i := range n {
		msgs = append(msgs, transcript.Message{Role: []string{"user", "assistant"}[i%2], Text: fmt.Sprintf("needle %d", i+1), Ts: "2026-09-30T10:00:00Z"})
	}
	m := initialModel(buildItems([]transcript.Conversation{{SessionID: "s", Cwd: "/p", Messages: msgs}}), "needle", nil)
	m.width, m.height = 120, height
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyLeft}) // Update's tail finds the newest hit
	return m
}

// currentHitLine is the text of the hit drawn as the current one.
func currentHitLine(m model) string {
	for _, l := range strings.Split(m.View(), "\n") {
		if _, rest, ok := strings.Cut(l, "\033[7m▶\033[27m"); ok {
			return strings.Fields(strip2(rest))[1]
		}
	}
	return ""
}

func TestStepThroughHitsOnOneScreen(t *testing.T) {
	m := hitsModel(4, 40)
	for i, want := range []struct {
		press tea.KeyType
		hit   int
	}{{0, 4}, {tea.KeyCtrlBackslash, 3}, {tea.KeyCtrlBackslash, 2}, {tea.KeyCtrlCloseBracket, 3}, {tea.KeyCtrlCloseBracket, 4}, {tea.KeyCtrlCloseBracket, 1}, {tea.KeyCtrlBackslash, 4}} {
		if want.press != 0 {
			m, _ = key(m, tea.KeyMsg{Type: want.press})
		}
		if v := strip2(m.View()); !strings.Contains(v, fmt.Sprintf("hit %d/4", want.hit)) {
			t.Fatalf("step %d: want hit %d/4:\n%s", i, want.hit, v)
		}
		if got := currentHitLine(m); got != fmt.Sprint(want.hit) {
			t.Errorf("step %d: the one marked is %q, want %d", i, got, want.hit)
		}
	}
}

// Each press goes to the very next hit, those sharing the last screen
// included, and the one it's on is always in view.
func TestStepThroughHitsSkipsNone(t *testing.T) {
	m := hitsModel(30, 18)
	for want := 29; want >= 1; want-- {
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlBackslash})
		if got := currentHitLine(m); got != fmt.Sprint(want) {
			t.Fatalf("back to %q, want %d", got, want)
		}
	}
	for want := 2; want <= 30; want++ {
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlCloseBracket})
		if got := currentHitLine(m); got != fmt.Sprint(want) {
			t.Fatalf("on to %q, want %d", got, want)
		}
	}
	// Scrolled away from it, the next is counted from what's in view.
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyShiftUp})
	if got := currentHitLine(m); got != "1" {
		t.Errorf("at the top the first in view is current, not %q", got)
	}
	if m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlCloseBracket}); currentHitLine(m) != "2" {
		t.Errorf("and next goes on from there: %q", currentHitLine(m))
	}
}

// ? can't be typed with a search in the box, so its help says how to step
// through hits before there is one.
func TestHelpListsHitKeysWithoutASearch(t *testing.T) {
	m := hitsModel(2, 40)
	m.textInput.SetValue("")
	m.updateFilter()
	for _, s := range m.shortcuts() {
		if s[0] == "^] ^\\" {
			return
		}
	}
	t.Error("no line for ^] ^\\")
}

func TestReturnToChosenHit(t *testing.T) {
	a := hitsModel(30, 18).filtered[0].conv
	b := a
	b.SessionID = "other"
	m := initialModel(buildItems([]transcript.Conversation{a, b}), "needle", nil)
	m.width, m.height = 120, 18
	for _, k := range []tea.KeyType{tea.KeyLeft, tea.KeyUp, tea.KeyCtrlCloseBracket, tea.KeyDown, tea.KeyUp} {
		m, _ = key(m, tea.KeyMsg{Type: k})
	}
	if got := currentHitLine(m); got != "1" {
		t.Fatalf("returned to hit %q, want 1", got)
	}
}
