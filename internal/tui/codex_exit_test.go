package tui

import (
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
	"strings"
	"testing"
	"time"
)

func TestCodexPendingExit(t *testing.T) {
	for _, mode := range []string{"exit", "resume", "in flight", "last input"} {
		t.Run(mode, func(t *testing.T) {
			const id = "live"
			m := moveTo(t, chatModel(t), id)
			old := deliveryPIDAlive
			alive := true
			deliveryPIDAlive = func(pid int) bool { return pid == 123 && alive }
			t.Cleanup(func() { deliveryPIDAlive = old })
			m.livePIDs[id] = 123
			i, _ := m.itemAt(id)
			m.items[i].conv.Kind = transcript.KindCodex
			const note = "✓ Queued for demo with codex queue"
			end := func(text string) { next, _ := m.Update(sendDoneMsg{id: id, note: note, text: text}); m = next.(model) }
			text := strings.Repeat("waiting ", 450)
			m.beginSend(id, transcript.KindCodex, text)
			if mode != "in flight" {
				end(text)
			}
			scan := func(pid int) {
				msg := liveMsg{live: map[string]bool{}, pids: map[string]int{}, stats: map[string]sessions.SessionStat{}, scan: map[string]sessions.LiveSession{}}
				if pid > 0 {
					msg.live[id] = true
					msg.pids[id] = pid
					msg.stats[id] = sessions.SessionStat{Status: "idle"}
				}
				next, _ := m.Update(msg)
				m = next.(model)
			}
			scan(0)
			if len(m.codexPending[id]) != 1 {
				t.Fatal("a scan gap is not an exit")
			}
			if mode == "last input" {
				c := &m.items[i].conv
				c.Messages = append(c.Messages, transcript.Message{Role: "user", Ts: time.Now().Add(time.Second).Format(time.RFC3339Nano), Text: text})
			}
			alive = false
			if mode == "resume" {
				scan(456)
			} else {
				scan(0)
			}
			if mode == "in flight" {
				if len(m.codexPending[id]) != 1 {
					t.Fatal("still waiting for the transport")
				}
				end(text)
				scan(0)
			}
			if len(m.codexPending[id]) != 0 || m.pending[id] != "" {
				t.Error("pending send retained across a confirmed exit")
			}
			if mode == "last input" {
				if !strings.Contains(m.sendNote[id], "Delivered") {
					t.Error("final receipt lost")
				}
			} else if s := m.sendNote[id]; !strings.Contains(s, "unconfirmed") || strings.Contains(s, "Queued") {
				t.Errorf("misleading status: %q", s)
			}
		})
	}
}
