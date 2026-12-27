package tui

import (
	"fmt"
	"github.com/agentic-utils/ccs/internal/transcript"
	"os"
	"strings"
	"testing"
	"time"
)

func TestCodexJoinedInputPairs(t *testing.T) {
	for _, kind := range []string{"event then response", "response then event", "together", "already used", "before send", "unrelated"} {
		t.Run(kind, func(t *testing.T) {
			const id = "live"
			m := moveTo(t, chatModel(t), id)
			i, _ := m.itemAt(id)
			c := &m.items[i].conv
			c.Kind = transcript.KindCodex
			path := t.TempDir() + "/rollout.jsonl"
			var log strings.Builder
			log.WriteString(`{"type":"session_meta","payload":{"id":"live","cwd":"/work"}}` + "\n")
			log.WriteString(`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}}` + "\n")
			add := func(s string) {
				t.Helper()
				log.WriteString(s)
				if err := os.WriteFile(path, []byte(log.String()), 0600); err != nil {
					t.Fatal(err)
				}
				v, err := transcript.ParseCodexFile(path, time.Time{}, 0)
				if v == nil || err != nil {
					t.Fatal("parse", err)
				}
				*c = *v
				m.checkDelivered(id)
			}
			send := func(text, note string) {
				m.beginSend(id, c.Kind, text)
				n, _ := m.Update(sendDoneMsg{id: id, text: text, note: note})
				m = n.(model)
			}
			add("")
			line := "ready to go"
			if kind == "unrelated" {
				line = "ready to leave"
			}
			stamp := time.Now().Add(time.Second).UTC().Format(time.RFC3339Nano)
			event := fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"user_message","message":%q}}`+"\n", stamp, line)
			response := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":%q}]}}`+"\n", stamp, line)
			if kind == "already used" {
				send(line, "✓ Queued for demo with codex queue")
			}
			if kind == "before send" {
				add(event)
			}
			send("go", "✓ Typed into demo")
			switch kind {
			case "together":
				add(event + response)
			case "response then event":
				add(response)
				add(event)
			case "before send":
				add(response)
			default:
				add(event)
				add(response)
			}
			if kind == "already used" || kind == "before send" || kind == "unrelated" {
				if m.pending[id] != "go" {
					t.Errorf("unrelated content acknowledged my send: %q", m.sendNote[id])
				}
				return
			}
			if m.pending[id] != "" || !strings.Contains(m.sendNote[id], "joined") {
				t.Errorf("pending %q, note %q", m.pending[id], m.sendNote[id])
			}
		})
	}
}
