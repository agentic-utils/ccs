package tui

import (
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
	"strings"
	"testing"
	"time"
)

func TestCodexMixedSendAdvice(t *testing.T) {
	const id = "live"
	for _, note := range []string{"✓ Typed into demo", "✓ Queued for demo with codex queue"} {
		t.Run(note, func(t *testing.T) {
			m := moveTo(t, chatModel(t), id)
			i, _ := m.itemAt(id)
			c := &m.items[i].conv
			c.Kind = transcript.KindCodex
			send := func(text, how string) {
				m.beginSend(id, c.Kind, text)
				n, _ := m.Update(sendDoneMsg{id: id, text: text, note: how})
				m = n.(model)
			}
			send("old", "✓ Typed into demo")
			m.codexPending[id][0].typedAt = time.Now().Add(-heldTimeout * 2)
			send("new", note)
			line := func(w int) string {
				return strings.Join(strings.Fields(strip2(strings.Join(m.statusLines(*c, w), " "))), " ")
			}
			m.chatStatus = map[string]sessions.SessionStat{id: {Status: "busy"}}
			if got := line(80); strings.Contains(got, "check Codex tab") || !strings.Contains(got, "2 pending") {
				t.Errorf("busy: %q", got)
			}
			m.chatStatus[id] = sessions.SessionStat{Status: "idle"}
			for _, feedback := range []string{"", "✗ /compact refused"} {
				if feedback != "" {
					m.sendNote[id] = feedback
				}
				for _, w := range []int{32, 47, 80} {
					if s := line(w); !strings.Contains(s, "2 pending") || !strings.Contains(s, "1 unconfirmed") || !strings.Contains(s, "check Codex tab") || !strings.Contains(s, feedback) || strings.Contains(s, "press Enter") {
						t.Errorf("idle width %d: %q", w, s)
					}
				}
			}
			if len(m.codexPending[id]) != 2 || m.chatInput.Value() != "" {
				t.Error("warning must not retry or restore the draft")
			}
		})
	}
}
