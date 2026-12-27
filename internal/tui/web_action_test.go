package tui

import (
	"github.com/agentic-utils/ccs/internal/github"
	"testing"
)

// Inspect the returned model without ever running a merge or close command.
func TestWebPRActionMatchesWhatWasDrawn(t *testing.T) {
	for _, mode := range []string{"unmarked", "different marks", "close became reopen", "draft became ready", "same marks", "same PR"} {
		t.Run(mode, func(t *testing.T) {
			stubBoard(t, true)
			stubPage(t)
			stubMerges(t, github.RepoMerges{Merge: true}, true, nil)
			stubPRActMethods(t, nil)
			m := openBoardKey(t, listModel(t))
			suffix := "m"
			switch mode {
			case "unmarked", "different marks", "same marks":
				m.prMarks = map[string]bool{boardReady: true}
			case "close became reopen", "draft became ready":
				m.selectPR(boardDraft)
				suffix = "c"
			}
			seen := m.webFocus()
			switch mode {
			case "unmarked":
				m.prMarks = nil
			case "different marks":
				m.prMarks = map[string]bool{boardFix: true}
			case "same marks":
				m.prMarks = map[string]bool{boardReady: true}
			case "close became reopen", "draft became ready":
				p := m.prs[boardDraft]
				if mode == "close became reopen" {
					p.State = "CLOSED"
				} else {
					p.Draft = false
					suffix = "d"
				}
				m.prs[boardDraft] = p
			}
			stable := mode == "same marks" || mode == "same PR"
			for i, name := range []string{"ctrl+x", suffix} {
				k, err := parseWebKey(name)
				if err != nil {
					t.Fatal(err)
				}
				done := make(chan bool, 1)
				w := webKeyMsg{key: k, size: webSize{170, 50, 118, 42}, focus: seen, done: done}
				if i == 1 {
					w.after = "ctrl+x"
				}
				n, _ := m.Update(w)
				m = n.(model)
				select {
				case ok := <-done:
					if ok != stable {
						t.Errorf("accepted %s = %v, want %v", name, ok, stable)
					}
				default:
					t.Fatal("missing acknowledgement")
				}
			}
			if !stable && (m.prBatch != nil || m.prAsk != nil || len(m.prActing) > 0 || m.prMergesWait != nil) {
				t.Errorf("acted on a replacement: %v", m.prActing)
			}
			if mode == "same marks" && m.prBatch == nil {
				t.Error("lost the marked preview")
			}
			if mode == "same PR" && !acting(m, boardReady) {
				t.Error("lost the unchanged merge")
			}
		})
	}
}
