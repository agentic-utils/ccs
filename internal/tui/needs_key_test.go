package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
)

func pressY(m model) model {
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlY})
	return m
}

// ^Y opens the needs-you screen with one press from wherever ^G opens its
// own, and closes it again.
func TestNeedsKeyOpensAndCloses(t *testing.T) {
	for name, from := range map[string]func(m model) model{
		"the list":        func(m model) model { m.selectSession("busy"); m.chatFocus = false; return m },
		"a message box":   func(m model) model { m.selectSession("busy"); m.selectionMoved(); return m },
		"a held question": func(m model) model { m.selectSession("held"); m.selectionMoved(); return m },
		"a search":        func(m model) model { m.selectSession("busy"); m.chatFocus = false; return typeKey(m, "b") },
		"? help":          func(m model) model { m.helpOpen = true; return m },
		"^O":              func(m model) model { m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlO}); return m },
		"the PR screen":   func(m model) model { m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlG}); return m },
		"while away":      func(m model) model { m.away.open = true; return m },
	} {
		t.Run(name, func(t *testing.T) {
			at := time.Now()
			m, calls := needsModel(t, &at)
			at = at.Add(2 * time.Second)
			m = pressY(from(m))
			if m.needs == nil || len(m.screenRows()) != len(m.needs.rows) || m.linksOpen || m.helpOpen || m.away.open {
				t.Fatalf("^Y opens it alone: needs %v, PRs %v, ^O %v, help %v, away %v", m.needs != nil, m.prScr != nil, m.linksOpen, m.helpOpen, m.away.open)
			}
			if m = pressY(m); m.needs != nil {
				t.Error("^Y again closes it")
			}
			if len(*calls) != 0 {
				t.Errorf("answered %+v", *calls)
			}
		})
	}
}

// What was cut never changes what ^Y does: Alt+Y puts it back.
func TestNeedsKeyNeverPastes(t *testing.T) {
	old := killed
	t.Cleanup(func() { killed = old })
	at := time.Now()
	m, _ := needsModel(t, &at)
	m.selectSession("busy")
	m.selectionMoved()
	m = typeKey(m, "draft")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlU})
	if killed.text != "draft" || m.chatInput.Value() != "" {
		t.Fatalf("setup: cut %q, box %q", killed.text, m.chatInput.Value())
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y"), Alt: true})
	if m.chatInput.Value() != "draft" || m.needs != nil {
		t.Errorf("Alt+Y puts it back: %q", m.chatInput.Value())
	}
	m = pressY(pressY(m))
	m.selectSession("busy")
	m.syncChatDraft()
	if m.chatInput.Value() != "draft" {
		t.Errorf("^Y left the draft alone: %q", m.chatInput.Value())
	}
}

// A prompt has the keyboard: ^Y neither leaves it nor pastes into it.
func TestNeedsKeyInAPrompt(t *testing.T) {
	old := killed
	t.Cleanup(func() { killed = old })
	killed.text = "cut earlier"
	at := time.Now()
	m, _ := needsModel(t, &at)
	m.renaming = true
	m.renameInput = textinput.New()
	m.renameInput.Focus()
	m.renameInput.SetValue("name")
	if m = pressY(m); m.needs != nil || !m.renaming || m.renameInput.Value() != "name" {
		t.Errorf("needs %v, renaming %v, %q", m.needs != nil, m.renaming, m.renameInput.Value())
	}
}

// Only ^Y is shown: the title row, ? help and the chord's hints. ^T Y still
// works (needs_test.go).
func TestNeedsKeyIsTheOneShown(t *testing.T) {
	at := time.Now()
	m, _ := needsModel(t, &at)
	if top := topRow(m); !strings.Contains(top, "^Y ") || strings.Contains(top, "^T Y") {
		t.Errorf("the title row: %q", top)
	}
	listed := false
	for _, s := range m.shortcuts() {
		listed = listed || s[0] == "^Y"
		if strings.Contains(s[0]+s[1], "^T Y") {
			t.Errorf("? help shows the old key: %v", s)
		}
	}
	if !listed {
		t.Error("? help lists ^Y")
	}
	if paletteSeq("^Y") == nil {
		t.Error("the palette can run it")
	}
	m.chordT = true
	if h := strip2(strings.Join(m.chordHint(200), " ")); strings.Contains(h, "needs you") {
		t.Errorf("^T's hints: %q", h)
	}
	if n := keysMovedNote(4); !strings.Contains(n, "^Y") || !strings.Contains(n, "Alt+Y") {
		t.Errorf("the note once after updating: %q", n)
	}
}
