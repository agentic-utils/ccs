package tui

import (
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
)

// A question ccs holds stays its held menu under a popup (an update's "ccs
// updated itself", help): never the transcript's view, which only its tab
// can answer. The menu doesn't take keys while covered.
func TestHeldMenuStaysUnderPopup(t *testing.T) {
	for name, cover := range map[string]func(*model){
		"updated": func(m *model) { m.updatedOpen = true },
		"help":    func(m *model) { m.helpOpen = true },
	} {
		t.Run(name, func(t *testing.T) {
			m, now := flashModel(t)
			stubHeld(t)
			m.applyStats(map[string]sessions.SessionStat{"live": waiting(*now, "input needed")})
			m.applyHeld(heldMsg{prompts: []mcp.HeldPrompt{fruitHeld()}})
			cover(&m)
			ask := strip2(strings.Join(m.chatAsk(), "\n"))
			if !strings.Contains(ask, "also in its tab") || !strings.Contains(ask, "Which fruit?") {
				t.Fatalf("under a popup, the pane still draws the held menu:\n%s", ask)
			}
			if strings.Contains(m.chatView(), "\033[1;"+waitColour+"m? ") {
				t.Fatalf("under a popup, never the transcript's view of a held question:\n%s", strip2(m.chatView()))
			}
			if m.heldKeysActive() {
				t.Error("a covered menu takes no keys")
			}
			if _, ok := m.heldShown(); ok {
				t.Error("a covered menu isn't shown, so menuFresh re-arms when it is")
			}
		})
	}
}
