package tui

import (
	tea "github.com/charmbracelet/bubbletea"
	"testing"
	"time"
)

func TestBoardFilterChangesWithoutRefreshingPRs(t *testing.T) {
	for _, mode := range []string{"between keys", "before key", "review shortcut", "tick", "web"} {
		t.Run(mode, func(t *testing.T) {
			stubBoard(t, true)
			stubPage(t)
			stubPRActMethods(t, nil)
			stubReview(t, nil)
			m := openBoardKey(t, listModel(t))
			m.width, m.height = 50, 18
			now := time.Now()
			for i := 0; i < 2; i++ {
				m.board[i].CreatedAt = now.Add(-8 * time.Minute).UTC().Format(time.RFC3339)
			}
			m.prScr.filter.SetValue("8m")
			if len(m.screenRows()) != 2 || m.prRow() != boardReady || !m.prListed(boardReady) {
				t.Fatal("fixture")
			}
			old := m.webFocus()
			if mode == "between keys" {
				m = keyType(m, tea.KeyCtrlX)
			}
			m.board[1].CreatedAt = now.Add(-9 * time.Minute).UTC().Format(time.RFC3339)
			if m.prListed(boardReady) || !m.prListed(boardFix) {
				t.Fatal("filter did not change")
			}
			switch mode {
			case "between keys":
				m, _ = key(m, runes("c"))
			case "before key":
				m, _ = chord(m, "c")
			case "review shortcut":
				m, _ = key(m, runes("c"))
			case "web":
				n, _ := m.Update(webKeyMsg{reader: "page", focus: old, key: runes("c"), size: webSize{100, 26, 70, 23}})
				m = n.(model)
			case "tick":
				n, _ := m.Update(tea.WindowSizeMsg{Width: 50, Height: 18})
				m = n.(model)
			}
			if len(m.prActing) != 0 || m.prAsk != nil || m.prScr.review != nil {
				t.Errorf("action after a filter change: %v ask=%v editor=%t", m.prActing, m.prAsk, m.prScr.review != nil)
			}
			if m.prRow() != boardFix || m.screenSel() != boardFix {
				t.Errorf("hidden action target %q selected %q", m.prRow(), m.screenSel())
			}
			m, _ = key(m, runes("c"))
			if m.prScr.review == nil || m.prScr.review.post.URL != boardFix {
				t.Error("fresh comment did not target the visible PR")
			}
		})
	}
}
