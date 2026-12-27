package tui

import (
	"slices"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/github"
)

func TestBrowserPaletteChoice(t *testing.T) {
	for _, mode := range []string{"changed", "current", "reopened", "fast edit"} {
		t.Run(mode, func(t *testing.T) {
			at := time.Now()
			m := needsOnPR(t, &at)
			stubPRAct(t, "MERGED", nil)
			stubMerges(t, github.RepoMerges{Merge: true}, true, nil)
			m, _ = chordT(m, "f")
			selectAction := func(want string) {
				i := slices.Index(paletteKeys(m), want)
				if i < 0 {
					t.Fatalf("missing %s in %v", want, paletteKeys(m))
				}
				m.selectPalette(m.paletteShown(), i)
			}
			web := func(seen string, k tea.KeyMsg) {
				next, _ := m.Update(webKeyMsg{reader: "page", focus: seen, size: webSize{170, 50, 118, 42}, key: k})
				m = next.(model) // never run any command
			}
			selectAction("^X O")
			seen := m.webFocus()
			if mode == "fast edit" {
				for _, r := range "merge" {
					web(seen, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
				}
				if m.paletteInput.Value() != "merge" {
					t.Fatalf("dropped input: %q", m.paletteInput.Value())
				}
				return
			}
			selectAction("^X M")
			if mode != "changed" {
				seen = m.webFocus()
			}
			if mode == "reopened" {
				m = keyType(m, tea.KeyEsc)
				m, _ = chordT(m, "f")
				selectAction("^X M")
			}
			web(seen, tea.KeyMsg{Type: tea.KeyEnter})
			if mode == "current" {
				if len(m.prActing) != 1 || m.paletteOpen {
					t.Fatalf("visible merge not started: actions=%v note=%s", m.prActing, m.errorMsg)
				}
			} else if len(m.prActing) != 0 || !m.paletteOpen || m.prAsk != nil {
				t.Fatalf("stale Enter ran another action: %v", m.prActing)
			}
		})
	}
}

func TestBrowserPaletteListFocus(t *testing.T) {
	m := paletteModel(t)
	m, _ = chordT(m, "f")
	before := m.webListFocus()
	for _, r := range "pin" {
		m = update(m, webKeyMsg{reader: "page", focus: before, key: tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}})
	}
	if m.paletteInput.Value() != "pin" {
		t.Fatal("fast filter typing lost")
	}
	enter := tea.KeyMsg{Type: tea.KeyEnter}
	m = update(m, webKeyMsg{reader: "page", focus: before, key: enter})
	if !m.paletteOpen || m.pinIndex("a") >= 0 {
		t.Fatal("stale Enter pinned a session")
	}
	m = update(m, webKeyMsg{reader: "page", focus: m.webListFocus(), key: enter})
	if m.paletteOpen || m.pinIndex("a") < 0 {
		t.Fatal("current Enter did not pin the session")
	}
}
