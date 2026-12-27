package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestPRNoticeRetryReceipt(t *testing.T) {
	const id = "00000000-0000-0000-0000-000000000961"
	const url = "https://github.com/example/project/pull/7"
	for _, mode := range []string{"arrived", "read", "retry", "accepted cursor lost", "wrong thread", "stale", "retry refused", "changed head", "moved terminal", "pending only"} {
		t.Run(mode, func(t *testing.T) {
			msgTest(t, sessions.Caller{ID: id, Kind: "codex"}, nil)
			dir := t.TempDir()
			oldQ, oldHome, oldSettings := sessions.CodexQueue, transcript.CodexHome, state.SettingsPath
			t.Cleanup(func() { sessions.CodexQueue, transcript.CodexHome, state.SettingsPath = oldQ, oldHome, oldSettings })
			transcript.CodexHome = func() string { return dir }
			state.SettingsPath = filepath.Join(dir, "settings")
			path := filepath.Join(dir, "events")
			event := "checks_passed"
			if mode == "moved terminal" || mode == "pending only" {
				event = "merged"
			}
			writeEvent := func(head string) {
				t.Helper()
				line := fmt.Sprintf("{\"pr\":%q,\"event\":%q,\"head\":%q}\n", url, event, head)
				if err := os.WriteFile(path, []byte(line), 0600); err != nil {
					t.Fatal(err)
				}
			}
			writeEvent("first")
			calls := 0
			var wire string
			sessions.CodexQueue = func(thread, body string) error {
				calls++
				if thread != id || !strings.Contains(body, url) {
					t.Fatalf("wrong destination %s %q", thread, body)
				}
				wire = body
				if calls == 1 && mode != "accepted cursor lost" && mode != "changed head" {
					return proc.ErrTimedOut
				}
				if calls == 2 && mode == "retry refused" {
					return errors.New("offline")
				}
				return nil
			}
			send := eventSender(id)
			c := eventCursor{Target: url}
			b := eventBook{Pending: []sessions.TerminalNotice{{PR: url, Event: "merged", At: time.Now()}}}
			if mode == "pending only" {
				if err := deliverTerminal(&b, send); err != nil {
					t.Fatal(err)
				}
			} else {
				c.step(path, send)
			}
			inbox := func() []storedMsg {
				t.Helper()
				s, err := readInbox()
				if err != nil {
					t.Fatal(err)
				}
				return s.Messages
			}
			if calls != 1 || len(inbox()) != 1 || checkInbox(id) == nil {
				t.Fatalf("first dispatch %d, inbox %+v", calls, inbox())
			}
			m := inbox()[0]
			firstWire := wire
			arrive := func(thread string, at time.Time) {
				t.Helper()
				p := filepath.Join(dir, "sessions", "2026", "12", "27", "rollout-2026-12-27-"+id+".jsonl")
				if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
					t.Fatal(err)
				}
				data := fmt.Sprintf("{\"type\":\"session_meta\",\"payload\":{\"id\":%q,\"cwd\":\"/work\"}}\n{\"timestamp\":%q,\"type\":\"event_msg\",\"payload\":{\"type\":\"user_message\",\"message\":%q}}\n", thread, at.Format(time.RFC3339Nano), wire)
				if err := os.WriteFile(p, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			wantCalls, wantRows := 1, 1
			switch mode {
			case "arrived", "moved terminal", "pending only":
				arrive(id, time.Now())
			case "read":
				if out, err := readInboxMessages(false, 0, m.ID); err != nil || !strings.Contains(out, url) {
					t.Fatal(out, err)
				}
			case "accepted cursor lost":
				c = eventCursor{Target: url}
			case "changed head":
				c = eventCursor{Target: url}
				writeEvent("second")
				wantCalls, wantRows = 2, 2
			case "wrong thread":
				arrive("00000000-0000-0000-0000-000000000962", time.Now())
				wantCalls = 2
			case "stale":
				arrive(id, m.At.Add(-time.Minute))
				wantCalls = 2
			default:
				wantCalls = 2
			}
			data, err := json.Marshal(c)
			var restored eventCursor
			if err != nil || json.Unmarshal(data, &restored) != nil {
				t.Fatal("cursor restart")
			}
			if restored.Retry != nil {
				restored.Retry.After = time.Now().Add(-time.Second)
			}
			if event == "merged" {
				if mode == "moved terminal" {
					b.Pending[0].Retry = restored.Retry
				}
				if b.Pending[0].Retry == nil {
					t.Fatal("missing retry")
				}
				b.Pending[0].Retry.After = time.Now().Add(-time.Second)
				if err := deliverTerminal(&b, send); err != nil || len(b.Pending) != 0 {
					t.Fatal("terminal did not finish", err)
				}
			} else {
				restored.step(path, send)
				if mode == "retry refused" {
					if !inbox()[0].QueueUncertain || checkInbox(id) == nil {
						t.Error("lost original uncertainty")
					}
					arrive(id, time.Now())
					if restored.Retry != nil {
						restored.Retry.After = time.Now().Add(-time.Second)
					}
					restored.step(path, send)
				}
				if restored.Offset == 0 || len(restored.Seen) != 1 || restored.Retry != nil {
					t.Errorf("event not retired: %+v", restored)
				}
			}
			rows := inbox()
			if mode != "changed head" && firstWire != wire {
				t.Error("retry changed the wire")
			}
			if calls != wantCalls || len(rows) != wantRows || rows[0].ID != m.ID || !rows[0].At.Equal(m.At) {
				t.Errorf("got %d sends and %d rows, want %d and %d", calls, len(rows), wantCalls, wantRows)
			}
			switch mode {
			case "changed head":
				if firstWire == wire || !strings.Contains(wire, rows[1].ID) || rows[1].Text != m.Text {
					t.Error("one notice ID needed per head without changing the stored text")
				}
				// One input appears first as an event. After rotation only
				// its paired response survives, with a later timestamp.
				at := time.Now().UTC()
				arrive(id, at)
				if checkInbox(id) == nil {
					t.Error("one input confirmed two heads")
				}
				path := filepath.Join(dir, "sessions", "2026", "12", "27", "rollout-2026-12-27-"+id+".jsonl")
				response := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":"/work"}}
{"timestamp":%q,"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":%q}]}}
`, id, at.Add(time.Millisecond).Format(time.RFC3339Nano), wire)
				if err := os.WriteFile(path, []byte(response), 0600); err != nil {
					t.Fatal(err)
				}
				if err := checkInbox(id); err == nil || !strings.Contains(err.Error(), m.ID) {
					t.Errorf("paired response consumed another event: %v", err)
				}
				wire = firstWire
				arrive(id, at.Add(time.Second))
				if err := checkInbox(id); err != nil {
					t.Fatal(err)
				}
				return
			case "retry", "accepted cursor lost", "wrong thread", "stale":
				if checkInbox(id) == nil {
					t.Error("closed before exact arrival")
				}
				arrive(id, time.Now())
			}
			if err := checkInbox(id); err != nil {
				t.Errorf("held after one arrival: %v", err)
			}
		})
	}
}

func TestPRNoticeRetryWhileSending(t *testing.T) {
	const id = "00000000-0000-0000-0000-000000000953"
	msgTest(t, sessions.Caller{ID: id, Kind: "codex"}, nil)
	old := sessions.CodexQueue
	t.Cleanup(func() { sessions.CodexQueue = old })
	calls := 0
	const wire = "notice to worker"
	const key = "event"
	send := eventSender(id)
	sessions.CodexQueue = func(thread, text string) error {
		calls++
		if calls > 1 {
			t.Fatal("second concurrent dispatch")
		}
		if out, err := readMessages(true, 0); err != nil || !strings.Contains(out, "awaiting delivery") || strings.Contains(out, wire) {
			t.Fatal(out, err)
		}
		if err := send(wire, key); !errors.Is(err, sessions.ErrQueueUnconfirmed) {
			t.Fatal("did not defer concurrent retry", err)
		}
		return nil
	}
	// Simulate a process interrupted before its cursor and queue result were saved.
	if err := withMessages(func(s *msgStore) bool {
		s.Messages = []storedMsg{{ID: "m-crashed", At: time.Now().Add(-time.Minute), From: msgParty{ID: "ccs-watch", Kind: "ccs"}, To: msgParty{ID: id, Kind: "codex"}, Text: wire, Pushing: true, PRKey: key, QueueUncertain: true, QueueDigest: transcript.CodexInputDigest(wire)}}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := send(wire, key); err != nil {
			t.Fatal(err)
		}
	}
	s, err := readInbox()
	if err != nil || calls != 1 || len(s.Messages) != 1 || s.Messages[0].ID != "m-crashed" || s.Messages[0].Pushed != "codex queue" || s.Messages[0].Pushing || !s.Messages[0].RetryAt.IsZero() || checkInbox(id) == nil {
		t.Fatalf("lost or duplicated interrupted event: %d %+v %v", calls, s, err)
	}
}

func TestPRNoticeKeyScope(t *testing.T) {
	msgTest(t, sessions.Caller{ID: "first", Kind: "codex"}, nil)
	old := sessions.CodexQueue
	t.Cleanup(func() { sessions.CodexQueue = old })
	calls := 0
	sessions.CodexQueue = func(thread, text string) error { calls++; return nil }
	for _, attempt := range [][2]string{{"first", "PR one"}, {"first", "PR one"}, {"first", "PR two"}, {"other", "PR one"}} {
		if err := eventSender(attempt[0])(attempt[1], "same"); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 3 {
		t.Fatalf("wrong dispatches %d", calls)
	}
}

func TestPRNoticeRetryKeepsIDAcrossExpiry(t *testing.T) {
	const id = "worker"
	msgTest(t, sessions.Caller{ID: id, Kind: "codex"}, nil)
	old := sessions.CodexQueue
	t.Cleanup(func() { sessions.CodexQueue = old })
	sessions.CodexQueue = func(thread, text string) error {
		if text != "notice" {
			t.Fatalf("legacy retry changed to %q", text)
		}
		return nil
	}
	to := msgParty{ID: id, Kind: "codex"}
	m := storedMsg{ID: "m-keep", To: to, From: msgParty{ID: "ccs-watch", Kind: "ccs"}, Text: "notice", PRKey: "retry", At: time.Now().Add(-time.Minute), QueueUncertain: true, QueueDigest: transcript.CodexInputDigest("notice")}
	data := msgStore{Messages: []storedMsg{{ID: "m-old", At: time.Now().Add(-2 * msgKeep)}, m, {ID: "m-later", To: to, At: time.Now(), Text: "different"}}}
	if err := state.SaveRecord(messagesPath(), data); err != nil {
		t.Fatal(err)
	}
	if err := eventSender(id)(m.Text, m.PRKey); err != nil {
		t.Fatal(err)
	}
	s, err := readInbox()
	if err != nil || len(s.Messages) != 2 || s.Messages[0].Pushed != "codex queue" || s.Messages[1].Pushed != "" {
		t.Errorf("updated the wrong row during expiry: %+v %v", s, err)
	}
}
