package tui

import (
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestCutKeepsTheOriginalImage(t *testing.T) {
	old := killed
	t.Cleanup(func() { killed = old })
	for _, mode := range []string{"different", "missing", "literal", "plain", "part", "word", "end"} {
		t.Run(mode, func(t *testing.T) {
			m := chatModel(t)
			m.live["idle"], m.livePIDs["idle"] = true, 77
			m = moveTo(t, m, "live")
			attach := func(path string) {
				t.Helper()
				writePNG(t, path)
				if !m.attachImage(path) {
					t.Fatal(m.errorMsg)
				}
			}
			dir := t.TempDir()
			a, b := filepath.Join(dir, "a.png"), filepath.Join(dir, "b.png")
			cut := tea.KeyMsg{Type: tea.KeyCtrlU}
			yank := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y"), Alt: true}
			if mode != "missing" {
				attach(b)
				m, _ = key(m, cut)
			}
			m = moveTo(t, m, "idle")
			switch mode {
			case "literal":
				m = typeKey(m, "[Image #1] ")
			case "plain":
				m = typeKey(m, "caption")
			default:
				attach(a)
			}
			original := m.chatInput.Value()
			switch mode {
			case "part":
				m.chatInput.SetCursor(6)
			case "word":
				cut = tea.KeyMsg{Type: tea.KeyCtrlW}
			case "end":
				m.chatInput.SetCursor(0)
				cut = tea.KeyMsg{Type: tea.KeyCtrlK}
			}
			m, _ = key(m, cut)
			rest, at := m.chatInput.Value(), m.chatInput.Position()
			m = moveTo(t, m, "live")
			m.chatInput.SetValue(rest)
			m.chatInput.SetCursor(at)
			before, pos := m.chatInput.Value(), m.chatInput.Position()
			m, _ = key(m, yank)
			if mode == "plain" {
				if m.chatInput.Value() != "caption" {
					t.Error("plain text should still move")
				}
				return
			}
			if m.chatInput.Value() != before || m.chatInput.Position() != pos || !strings.Contains(strings.ToLower(m.errorMsg), "image") {
				t.Errorf("different attachment accepted: box %q, error %q", m.chatInput.Value(), m.errorMsg)
			}
			m = moveTo(t, m, "idle")
			m.chatInput.SetCursor(at)
			m, _ = key(m, yank)
			if m.chatInput.Value() != original {
				t.Fatalf("original text not recovered: %q", m.chatInput.Value())
			}
			if mode != "literal" && !strings.Contains(withImages(m.chatInput.Value(), m.pasted["idle"].images), a) {
				t.Error("lost original attachment")
			}
		})
	}
}
