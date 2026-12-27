package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWebBoxDoesNotReselect(t *testing.T) {
	for _, state := range []string{"gone", "offline", "still running"} {
		t.Run(state, func(t *testing.T) {
			m := boxModel(t, "idle", t.TempDir())
			m.syncChatDraft()
			m.chatInput.SetValue("current unsent message")
			other := "idle"
			switch state {
			case "gone":
				other = "missing"
			case "still running":
				m.live[other] = true
				m.livePIDs[other] = 42
			}
			if why := m.webBoxRefusal(other); why == "" {
				t.Error("a delayed send can still reactivate its old session")
			}
			if m.selectedSession() != "live" || m.chatInput.Value() != "current unsent message" || m.revealed[other] {
				t.Errorf("send changed selection to %q and draft to %q", m.selectedSession(), m.chatInput.Value())
			}
			path := filepath.Join(t.TempDir(), "stale.png")
			if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
				t.Fatal(err)
			}
			ch := make(chan string, 1)
			after, _, _ := m.updateWeb(webImageMsg{id: other, path: path, done: ch})
			if got := <-ch; !strings.HasPrefix(got, "!") || after.selectedSession() != "live" || after.chatInput.Value() != "current unsent message" {
				t.Errorf("stale image %q changed selection to %q", got, after.selectedSession())
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Errorf("rejected upload remains: %v", err)
			}
			if why := after.webBoxRefusal("live"); why != "" {
				t.Errorf("active box unavailable: %s", why)
			}
		})
	}
}
