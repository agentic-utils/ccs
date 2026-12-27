package tui

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestCodexSuccessiveSends(t *testing.T) {
	const id = "live"
	for _, mode := range []string{"different", "same", "reverse", "same raw", "two at once", "refused", "unconfirmed", "suffix"} {
		t.Run(mode, func(t *testing.T) {
			m := moveTo(t, chatModel(t), id)
			i, _ := m.itemAt(id)
			c := &m.items[i].conv
			c.Kind = transcript.KindCodex
			send := func(text, note string, err error) {
				m.beginSend(id, c.Kind, text)
				n, _ := m.Update(sendDoneMsg{id: id, text: text, note: note, err: err})
				m = n.(model)
			}
			line := func(w int) string { return strip2(strings.Join(m.statusLines(*c, w), " ")) }
			const queued = "✓ Queued for demo with codex queue"
			a, b := "do not go", "go"
			switch mode {
			case "same", "same raw", "two at once":
				a = b
			}
			send(a, queued, nil)
			switch mode {
			case "refused":
				send(b, "✗ Could not queue", sessions.ErrUnsent)
			case "unconfirmed":
				send(b, sessions.CodexQueueUnconfirmed, sessions.ErrQueueUnconfirmed)
			case "suffix":
				send(b, "✓ Typed into demo", nil)
			default:
				send(b, queued, nil)
			}
			for _, width := range []int{47, 128} {
				v := line(width)
				if mode == "refused" {
					if m.chatInput.Value() != b || !strings.Contains(v, "Could not queue") || !strings.Contains(v, "pending") {
						t.Errorf("refusal lost the earlier send or draft: %q draft %q", v, m.chatInput.Value())
					}
				} else if !strings.Contains(v, "2 ") || strings.Contains(v, "✗") {
					t.Errorf("both sends missing at %d: %q", width, v)
				}
				if mode == "unconfirmed" && !strings.Contains(v, "unconfirmed") {
					t.Errorf("no warning: %q", v)
				}
			}
			ts := time.Now().UTC().Format(time.RFC3339Nano)
			var raw strings.Builder
			raw.WriteString("{\"type\":\"session_meta\",\"payload\":{\"id\":\"live\",\"cwd\":\"/work\"}}\n")
			path := t.TempDir() + "/rollout.jsonl"
			land := func(messages ...string) {
				for _, text := range messages {
					if mode == "same raw" || mode == "two at once" {
						fmt.Fprintf(&raw, `{"timestamp":%q,"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":%q}]}}`+"\n", ts, text)
						if err := os.WriteFile(path, []byte(raw.String()), 0600); err != nil {
							t.Fatal(err)
						}
						conv, err := transcript.ParseCodexFile(path, time.Time{}, 0)
						if err != nil || conv == nil {
							t.Fatal("parse", err)
						}
						*c = *conv
					} else {
						c.Messages = append(c.Messages, transcript.Message{Role: "user", Text: text, Ts: ts})
					}
				}
				m.checkDelivered(id)
			}
			if mode == "two at once" {
				land(a, b)
			} else {
				if mode == "reverse" {
					a, b = b, a
				}
				land(a)
				m.checkDelivered(id)
				if mode == "refused" {
					if m.pending[id] != "" || m.chatInput.Value() != b || !strings.Contains(line(128), "Could not queue") {
						t.Errorf("earlier receipt hid refusal: %q", line(128))
					}
					return
				}
				if m.pending[id] != b || strings.Contains(line(128), "Delivered") || strings.Contains(line(128), "Arrived") {
					t.Errorf("one input confirmed both or the wrong send: pending %q, line %q", m.pending[id], line(128))
				}
				land(b)
			}
			if m.pending[id] != "" || !strings.Contains(m.sendNote[id], "Delivered") {
				t.Errorf("missing final receipt: pending %q status %q", m.pending[id], line(128))
			}
		})
	}
}

func TestCodexCommandPreservesPendingReceipt(t *testing.T) {
	const id = "live"
	m := moveTo(t, chatModel(t), id)
	i, _ := m.itemAt(id)
	c := &m.items[i].conv
	c.Kind = transcript.KindCodex
	m.beginSend(id, c.Kind, "first")
	next, _ := m.Update(sendDoneMsg{id: id, text: "first", note: sessions.CodexQueueUnconfirmed, err: sessions.ErrQueueUnconfirmed})
	m = next.(model)
	next, _ = m.Update(sendDoneMsg{id: id, note: "✗ Command timed out", err: fmt.Errorf("timeout")})
	m = next.(model)
	line := func() string {
		return strings.Join(strings.Fields(strip2(strings.Join(m.statusLines(*c, 47), " "))), " ")
	}
	if v := line(); !strings.Contains(v, "unconfirmed") || !strings.Contains(v, "Command timed out") {
		t.Errorf("command hid delivery warning: %q", v)
	}
	c.Messages = append(c.Messages, transcript.Message{Role: "user", Text: "first", Ts: time.Now().UTC().Format(time.RFC3339Nano)})
	m.checkDelivered(id)
	if m.pending[id] != "" || !strings.Contains(line(), "Command timed out") {
		t.Errorf("late receipt replaced command feedback: %q", line())
	}
}

func TestCodexQueuedAfterCommandNoteClears(t *testing.T) {
	const id = "live"
	m := moveTo(t, chatModel(t), id)
	i, _ := m.itemAt(id)
	c := &m.items[i].conv
	c.Kind = transcript.KindCodex
	m.beginSend(id, c.Kind, "first")
	next, _ := m.Update(sendDoneMsg{id: id, text: "first", note: "✓ Queued for demo with codex queue"})
	m = next.(model)
	delete(m.sendNote, id) // the slash command was edited, dropping its refusal
	if v := strip2(strings.Join(m.statusLines(*c, 80), " ")); !strings.Contains(v, "queued") {
		t.Errorf("missing original queue status: %q", v)
	}
}

func TestCodexPairedInputsDoNotDrainTwoSends(t *testing.T) {
	t.Run("append", func(t *testing.T) { checkCodexPair(t, false) })
	t.Run("rollout replaced", func(t *testing.T) { checkCodexPair(t, true) })
}
func checkCodexPair(t *testing.T, replace bool) {
	const id, wire = "live", "repeat"
	m := moveTo(t, chatModel(t), id)
	i, _ := m.itemAt(id)
	c := &m.items[i].conv
	c.Kind = transcript.KindCodex
	path := t.TempDir() + "/rollout.jsonl"
	var log strings.Builder
	log.WriteString(`{"type":"session_meta","payload":{"id":"live","cwd":"/work"}}` + "\n")
	log.WriteString(`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}}` + "\n")
	read := func() {
		t.Helper()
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
	read()
	for range 2 {
		m.beginSend(id, c.Kind, wire)
		n, _ := m.Update(sendDoneMsg{id: id, note: "✓ Queued for demo with codex queue", text: wire})
		m = n.(model)
	}
	at := m.codexPending[id][1].since
	if replace {
		at = at.Add(time.Second)
	}
	stamp := at.Format(time.RFC3339Nano)
	event := fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"user_message","message":%q}}`+"\n", stamp, wire)
	response := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":%q}]}}`+"\n", stamp, wire)
	for i, line := range []string{event, response, response, event} {
		if replace && i == 1 {
			path = t.TempDir() + "/reloaded.jsonl"
			// The predecessor was copied. It is still only one input.
			read()
			if n := len(m.codexPending[id]); n != 1 {
				t.Fatalf("a copy of the first input confirmed both sends, %d left", n)
			}
		}
		log.WriteString(line)
		read()
		want := 0
		if i < 2 {
			want = 1
		}
		if n := len(m.codexPending[id]); n != want {
			t.Fatalf("after record %d: %d pending, want %d", i+1, n, want)
		}
	}
}

// One physical submission may be visible in two records with different
// clocks. Replacing the file must not give the second clock a new vote.
func TestCodexPairedReceiptsAtDifferentTimes(t *testing.T) {
	for _, mode := range []string{"event", "response", "separate", "before send", "notice before send", "paired before", "paired reverse", "unchanged", "other text"} {
		t.Run(mode, func(t *testing.T) {
			const id, wire = "live", "again"
			m := moveTo(t, chatModel(t), id)
			i, _ := m.itemAt(id)
			c := &m.items[i].conv
			const meta = `{"type":"session_meta","payload":{"id":"live","cwd":"/work"}}` + "\n" + `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}}` + "\n"
			path := t.TempDir() + "/first.jsonl"
			read := func(body string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(meta+body), 0600); err != nil {
					t.Fatal(err)
				}
				v, err := transcript.ParseCodexFile(path, time.Time{}, 0)
				if v == nil || err != nil {
					t.Fatal(err)
				}
				*c = *v
				m.checkDelivered(id)
			}
			read("")
			at := time.Now().UTC().Add(time.Second)
			paired := mode == "paired before" || mode == "paired reverse"
			before := mode == "before send" || mode == "notice before send" || paired
			if before {
				at = at.Add(-time.Minute)
			}
			second := time.Now().UTC().Add(2 * time.Second)
			event := func(at time.Time, text string) string {
				return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"user_message","message":%q}}`+"\n", at.Format(time.RFC3339Nano), text)
			}
			response := func(at time.Time, text string) string {
				return fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":%q}]}}`+"\n", at.Format(time.RFC3339Nano), text)
			}
			first, last := event, response
			if mode == "response" {
				first, last = last, first
			}
			start, end := first(at, wire), last(second, wire)
			if mode == "paired reverse" {
				start, end = end, start
			}
			count := 2
			if before {
				count = 1
				if mode == "notice before send" {
					start += event(at, "unrelated")
				}
				if paired {
					read(start + end)
				} else {
					read(start)
				}
			}
			for range count {
				m.beginSend(id, c.Kind, wire)
				n, _ := m.Update(sendDoneMsg{id: id, note: "✓ Queued for demo with codex queue", text: wire})
				m = n.(model)
			}
			if mode == "separate" {
				read(start)
			}
			if !paired {
				read(start + end)
			}
			if n := len(m.codexPending[id]); n != 1 {
				t.Fatalf("after pair, %d pending", n)
			}
			path = t.TempDir() + "/second.jsonl"
			if mode == "unchanged" {
				end = start + end
			}
			if mode == "paired reverse" {
				end = start
			}
			if mode == "other text" {
				end = last(second, "different")
			}
			read(end)
			if mode == "other text" {
				// The original receipt returns after a different input.
				end += last(second, wire)
				read(end)
			}
			if n := len(m.codexPending[id]); n != 1 {
				t.Fatalf("after replacement, %d pending", n)
			}
			read(end + last(second, wire))
			if n := len(m.codexPending[id]); n != 0 {
				t.Fatalf("genuine second message missed, %d pending", n)
			}
		})
	}
}

func TestCodexPendingPreviewAndExactWire(t *testing.T) {
	const id = "live"
	for _, mode := range []string{"raw", "display", "typed", "refused"} {
		t.Run(mode, func(t *testing.T) {
			m := moveTo(t, chatModel(t), id)
			i, _ := m.itemAt(id)
			c := &m.items[i].conv
			c.Kind = transcript.KindCodex
			original := "x" + strings.Repeat("🌱", 960) + " end"
			wire := original + " [attachment path hidden]"
			m.beginSendWithWire(id, c.Kind, original, wire)
			msg := sendDoneMsg{id: id, text: original, note: "✓ Queued for demo with codex queue"}
			if mode == "typed" {
				msg.note = "✓ Typed into demo"
			}
			if mode == "refused" {
				msg.note = "refused"
				msg.err = sessions.ErrUnsent
			}
			n, _ := m.Update(msg)
			m = n.(model)
			if mode == "refused" {
				if m.chatInput.Value() != original || m.pending[id] != "" {
					t.Fatal("lost the original draft on refusal")
				}
				return
			}
			preview := m.pending[id]
			if len(preview) > 512 || !strings.HasPrefix(preview, "x🌱") || !strings.HasSuffix(preview, "…") || !utf8.ValidString(preview) || m.codexPending[id][0].text != preview {
				t.Errorf("retained %d bytes or cut the preview incorrectly", len(preview))
			}
			path := t.TempDir() + "/rollout.jsonl"
			body := `{"type":"session_meta","payload":{"id":"live","cwd":"/work"}}` + "\n"
			deliver := func(text string) {
				t.Helper()
				stamp := time.Now().UTC().Add(time.Second).Format(time.RFC3339Nano)
				if mode == "display" {
					c.Messages = append(c.Messages, transcript.Message{Role: "user", Text: text, Ts: stamp})
				} else {
					body += fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":%q}]}}`+"\n", stamp, text)
					if err := os.WriteFile(path, []byte(body), 0600); err != nil {
						t.Fatal(err)
					}
					v, err := transcript.ParseCodexFile(path, time.Time{}, 0)
					if v == nil || err != nil {
						t.Fatal(err)
					}
					*c = *v
				}
				m.checkDelivered(id)
			}
			for _, text := range []string{preview, original, wire[:len(wire)-1] + "X"} {
				deliver(text)
				if m.pending[id] != preview {
					t.Fatal("a truncated or different input matched")
				}
			}
			if mode == "typed" {
				wire = "previous draft " + wire
			}
			deliver(wire)
			if m.pending[id] != "" || strings.Contains(m.sendNote[id], "joined") != (mode == "typed") {
				t.Errorf("wrong status %q", m.sendNote[id])
			}
		})
	}
}

func TestCodexPendingWithDifferentStartPoints(t *testing.T) {
	for _, mode := range []string{"exact", "typed", "inflight", "long delay", "already used", "used before typing confirmed"} {
		t.Run(mode, func(t *testing.T) {
			const id = "live"
			m := moveTo(t, chatModel(t), id)
			i, _ := m.itemAt(id)
			c := &m.items[i].conv
			path := t.TempDir() + "/first.jsonl"
			at := time.Now().Add(time.Second).UTC()
			meta := `{"type":"session_meta","payload":{"id":"live","cwd":"/work"}}` + "\n" + `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}}` + "\n"
			read := func(s string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(meta+s), 0600); err != nil {
					t.Fatal(err)
				}
				v, err := transcript.ParseCodexFile(path, time.Time{}, 0)
				if v == nil || err != nil {
					t.Fatal(err)
				}
				*c = *v
				m.checkDelivered(id)
			}
			send := func(text, note string) {
				m.beginSend(id, c.Kind, text)
				if note != "" {
					n, _ := m.Update(sendDoneMsg{id: id, text: text, note: note})
					m = n.(model)
				}
			}
			const queued = "✓ Queued for demo with codex queue"
			read("")
			send("waiting", queued)
			event := fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"user_message","message":"ready to go"}}`+"\n", at.Format(time.RFC3339Nano))
			response := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"ready to go"}]}}`+"\n", at.Add(time.Second).Format(time.RFC3339Nano))
			if mode == "long delay" {
				// The old wait started before the paired event, the new one after it.
				m.codexPending[id][0].since = at.Add(-2 * time.Minute)
				event = strings.Replace(event, at.Format(time.RFC3339Nano), at.Add(-time.Minute).Format(time.RFC3339Nano), 1)
			}
			used := mode == "already used" || mode == "used before typing confirmed"
			if used {
				send("ready to go", queued)
			} else {
				read(event)
			}
			switch mode {
			case "typed", "already used":
				send("go", "✓ Typed into demo")
			case "inflight", "used before typing confirmed":
				send("go", "")
			default:
				send("ready to go", queued)
			}
			if used {
				read(event)
			}
			read(event + response)
			if mode == "inflight" || mode == "used before typing confirmed" {
				n, _ := m.Update(sendDoneMsg{id: id, text: "go", note: "✓ Typed into demo"})
				m = n.(model)
			}
			path = t.TempDir() + "/replacement.jsonl"
			read(response)
			if got := len(m.codexPending[id]); got != 2 {
				t.Fatalf("old input acknowledged a new send after rotation: %d pending", got)
			}
			read(response + response)
			if got := len(m.codexPending[id]); got != 1 || m.pending[id] != "waiting" {
				t.Fatalf("real input lost: %d pending, last %q", got, m.pending[id])
			}
		})
	}
}
