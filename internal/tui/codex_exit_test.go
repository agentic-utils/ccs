package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestCodexPendingExit(t *testing.T) {
	for _, mode := range []string{"exit", "resume", "in flight", "prompt in flight", "fast in flight", "last input", "prompt receipt", "fast receipt", "stale generation", "older read"} {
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
			early := mode == "prompt in flight" || mode == "fast in flight"
			inFlight := early || mode == "in flight"
			if !inFlight {
				end(text)
			}
			scan := func(pid int) {
				msg := liveMsg{live: map[string]bool{}, pids: map[string]int{}, stats: map[string]sessions.SessionStat{}, scan: map[string]sessions.LiveSession{}}
				if pid > 0 {
					msg.live[id] = true
					msg.pids[id] = pid
					msg.stats[id] = sessions.SessionStat{Status: "idle"}
				}
				if !alive && ((early && m.sending) || mode == "prompt receipt" || mode == "fast receipt" || mode == "stale generation" || mode == "older read") {
					m.renaming = true
					c := m.items[i].conv
					c.Messages = append(c.Messages, transcript.Message{Role: "user", Ts: time.Now().Add(time.Second).Format(time.RFC3339Nano), Text: text})
					msg.updated, msg.gen = []transcript.Conversation{c}, m.gen
					switch mode {
					case "stale generation":
						msg.gen++
					case "older read":
						msg.updated[0].ReadAt = c.ReadAt.Add(-time.Second)
					case "fast receipt", "fast in flight":
						next, _ := m.Update(chatTickResult{id: id, conv: &c, gen: m.gen})
						m = next.(model)
						msg.updated = nil
					}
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
			if inFlight {
				if len(m.codexPending[id]) != 1 {
					t.Fatal("still waiting for the transport")
				}
				end(text)
				scan(0)
			}
			if msgs := m.items[i].conv.Messages; m.renaming && len(msgs) > 0 && msgs[len(msgs)-1].Text == text {
				t.Error("applied a list change during rename")
			}
			if len(m.codexPending[id]) != 0 || m.pending[id] != "" {
				t.Error("pending send retained across a confirmed exit")
			}
			if early || mode == "last input" || mode == "prompt receipt" || mode == "fast receipt" {
				if !strings.Contains(m.sendNote[id], "Delivered") {
					t.Error("final receipt lost")
				}
			} else if s := m.sendNote[id]; !strings.Contains(s, "unconfirmed") || strings.Contains(s, "Queued") {
				t.Errorf("misleading status: %q", s)
			}
		})
	}
}

func TestCodexEarlyInputRefusal(t *testing.T) {
	const id = "live"
	m := moveTo(t, chatModel(t), id)
	i, _ := m.itemAt(id)
	m.items[i].conv.Kind = transcript.KindCodex
	m.beginSend(id, transcript.KindCodex, "hello")
	c := m.items[i].conv
	c.Messages = append(c.Messages, transcript.Message{Role: "user", Ts: time.Now().UTC().Format(time.RFC3339Nano), Text: "hello"})
	m.renaming = true
	m.checkLiveDelivery(id, m.gen, []transcript.Conversation{c})
	if !m.sending || strings.Contains(m.sendNote[id], "Delivered") {
		t.Fatal("success before dispatch returned")
	}
	next, _ := m.Update(sendDoneMsg{id: id, text: "hello", note: "refused", err: sessions.ErrUnsent})
	m = next.(model)
	if len(m.codexPending[id]) != 0 || !strings.Contains(m.sendNote[id], "refused") || strings.Contains(m.sendNote[id], "Delivered") {
		t.Fatal("ignored a definite refusal", m.sendNote[id])
	}
}
