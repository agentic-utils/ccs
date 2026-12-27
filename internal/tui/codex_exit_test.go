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

func TestCodexEarlyInputRotation(t *testing.T) {
	for _, mode := range []string{"live", "fast", "timeout", "refused", "stale generation", "older read", "old message", "another thread"} {
		t.Run(mode, func(t *testing.T) {
			const id, wire = "live", "hello"
			m := moveTo(t, chatModel(t), id)
			i, _ := m.itemAt(id)
			m.items[i].conv.Kind = transcript.KindCodex
			orig := m.items[i].conv
			orig.ReadAt = time.Now()
			m.items[i].conv = orig
			m.beginSend(id, transcript.KindCodex, wire)
			gen := m.gen
			c := orig
			ts := time.Now().Add(time.Second)
			c.ReadAt = c.ReadAt.Add(time.Second)
			switch mode {
			case "stale generation":
				gen++
			case "older read":
				c.ReadAt = orig.ReadAt.Add(-time.Second)
			case "old message":
				ts = ts.Add(-time.Hour)
			case "another thread":
				c.SessionID = "elsewhere"
			}
			c.Messages = append(c.Messages, transcript.Message{Role: "user", Text: wire, Ts: ts.Format(time.RFC3339Nano)})
			if mode == "fast" {
				n, _ := m.Update(chatTickResult{id: id, conv: &c, gen: gen})
				m = n.(model)
			} else {
				n, _ := m.Update(liveMsg{gen: gen, updated: []transcript.Conversation{c}, live: map[string]bool{id: true}, stats: map[string]sessions.SessionStat{id: {Status: "busy"}}})
				m = n.(model)
			}
			if !m.sending || strings.Contains(m.sendNote[id], "Delivered") {
				t.Fatal("success before transport")
			}
			// A later scan has moved to a segment without this input.
			orig.ReadAt = orig.ReadAt.Add(2 * time.Second)
			n, _ := m.Update(chatTickResult{id: id, conv: &orig, gen: m.gen})
			m = n.(model)
			result := sendDoneMsg{id: id, text: wire, note: "✓ Queued with codex queue"}
			if mode == "timeout" {
				result.err = sessions.ErrQueueUnconfirmed
				result.note = sessions.CodexQueueUnconfirmed
			}
			if mode == "refused" {
				result.err = sessions.ErrUnsent
				result.note = "refused"
			}
			n, _ = m.Update(result)
			m = n.(model)
			want := mode == "fast" || mode == "live" || mode == "timeout"
			if got := strings.Contains(m.sendNote[id], "Delivered"); got != want {
				t.Fatalf("delivered = %t, want %t, %q", got, want, m.sendNote[id])
			}
			if (len(m.codexPending[id]) == 0) != (want || mode == "refused") {
				t.Fatal("wrong pending state")
			}
		})
	}
}

func TestCodexSendBeforeProcessDiscovery(t *testing.T) {
	const id = "live"
	for _, mode := range []string{"exit", "in flight", "last input", "same PID reused", "known PID reused", "unverified", "other agent", "copies", "unknown start"} {
		t.Run(mode, func(t *testing.T) {
			m := moveTo(t, chatModel(t), id)
			i, _ := m.itemAt(id)
			c := &m.items[i].conv
			c.Kind = transcript.KindCodex
			delete(m.livePIDs, id)
			var alive bool
			old := deliveryPIDAlive
			deliveryPIDAlive = func(pid int) bool { return pid == 123 && alive }
			t.Cleanup(func() { deliveryPIDAlive = old })
			scan := func(row sessions.LiveSession) {
				msg := liveMsg{live: map[string]bool{}, pids: map[string]int{}, stats: map[string]sessions.SessionStat{}, scan: map[string]sessions.LiveSession{}, gen: m.gen}
				if row.PID != 0 {
					msg.live[id] = true
					msg.pids[id] = row.PID
					msg.stats[id] = sessions.SessionStat{Status: "idle"}
					msg.scan[id] = row
				}
				next, _ := m.Update(msg)
				m = next.(model)
			}
			row := sessions.LiveSession{PID: 123, Codex: true, Start: "first"}
			if mode == "known PID reused" {
				scan(row)
			}
			m.beginSend(id, c.Kind, "check")
			end := func() {
				n, _ := m.Update(sendDoneMsg{id: id, text: "check", note: "✓ Queued for demo with codex queue"})
				m = n.(model)
			}
			if mode != "in flight" {
				end()
			}
			uncertain := row
			switch mode {
			case "unverified":
				uncertain.Unverified = true
			case "other agent":
				uncertain.Codex = false
			case "copies":
				uncertain.Copies = []int{456}
			case "unknown start":
				uncertain.Start = ""
			}
			if mode == "unverified" || mode == "other agent" || mode == "copies" || mode == "unknown start" {
				scan(uncertain)
				scan(sessions.LiveSession{})
				if m.pending[id] == "" {
					t.Fatal("bound to a process without a unique verified identity")
				}
			}
			alive = true
			scan(row)
			scan(sessions.LiveSession{})
			if m.pending[id] == "" {
				t.Fatal("one scan gap lost the pending message")
			}
			if mode == "in flight" {
				end()
			}
			if mode == "last input" {
				v := &m.items[i].conv
				v.Messages = append(v.Messages, transcript.Message{Role: "user", Text: "check", Ts: time.Now().UTC().Format(time.RFC3339Nano)})
			}
			if mode == "same PID reused" || mode == "known PID reused" {
				row.Start = "second"
				scan(row)
			} else {
				alive = false
				scan(sessions.LiveSession{})
			}
			if len(m.codexPending[id]) != 0 || m.pending[id] != "" {
				t.Errorf("send followed an exited process: %s", m.sendNote[id])
			}
			want := "unconfirmed"
			if mode == "last input" {
				want = "Delivered"
			}
			if !strings.Contains(m.sendNote[id], want) {
				t.Errorf("want %s, got %s", want, m.sendNote[id])
			}
		})
	}
}
