package mcp

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestInboxAtCapacity(t *testing.T) {
	for _, mode := range []string{"unread", "in flight", "queued", "full"} {
		t.Run(mode, func(t *testing.T) {
			me := sessions.Caller{ID: "sender", Kind: "claude", Name: "sender"}
			worker := msgParty{ID: "task", Name: "worker", Kind: "codex"}
			msgTest(t, me, map[string]msgParty{"worker": worker})
			queued := 0
			oldQ := sessions.CodexQueue
			t.Cleanup(func() { sessions.CodexQueue = oldQ })
			sessions.CodexQueue = func(id, text string) error { queued++; return nil }
			now := time.Now()
			rows := make([]storedMsg, msgKeepMax)
			for i := range rows {
				rows[i] = storedMsg{At: now, ID: fmt.Sprintf("m-%d", i), Text: "unrelated", To: msgParty{ID: "different", Kind: "agy"}}
				if mode != "full" {
					rows[i].Read = now
				}
			}
			rows[0] = storedMsg{At: now, ID: "m-old", To: worker, Text: "keep this task"}
			if mode == "in flight" {
				rows[0].Pushing = true
			}
			if mode == "queued" {
				rows[0].Pushed = "codex queue"
				rows[0].QueueDigest = transcript.CodexInputDigest("keep this task")
			}
			if err := state.SaveRecord(messagesPath(), msgStore{Messages: rows}); err != nil {
				t.Fatal(err)
			}
			_, err := sendMessage("worker", "unrelated request", "")
			if mode == "full" {
				if err == nil || !strings.Contains(err.Error(), "full") || queued != 0 {
					t.Fatalf("overflow was dispatched: %d %v", queued, err)
				}
			} else if err != nil || queued != 1 {
				t.Fatalf("could not queue new task: %v", err)
			}
			got, err := readInbox()
			if err != nil || len(got.Messages) != msgKeepMax || got.Messages[0].ID != "m-old" {
				t.Fatal("oldest hold lost")
			}
			if mode == "in flight" {
				if err := recordPush("m-old", "codex queue", false, "keep this task"); err != nil {
					t.Fatal(err)
				}
			}
			setMe(sessions.Caller{ID: worker.ID, Name: worker.Name, Kind: worker.Kind})
			if out, err := readInboxMessages(false, 0, "m-old"); err != nil || !strings.Contains(out, "keep this task") {
				t.Fatalf("could not recover original task: %s %v", out, err)
			}
			if mode == "full" {
				setMe(me)
				if _, err := sendMessage("worker", "can now fit", ""); err != nil || queued != 1 {
					t.Fatalf("reading did not free a slot: %v", err)
				}
			}
		})
	}
}

func TestInboxPreservesOverlappingReceipt(t *testing.T) {
	const id = "00000000-0000-0000-0000-000000000977"
	for _, mode := range []string{"before compaction", "after compaction", "paired", "capacity"} {
		t.Run(mode, func(t *testing.T) {
			msgTest(t, sessions.Caller{ID: id, Kind: "codex", Name: "worker"}, nil)
			dir := t.TempDir()
			old := transcript.CodexHome
			transcript.CodexHome = func() string { return dir }
			t.Cleanup(func() { transcript.CodexHome = old })
			path := filepath.Join(dir, "sessions", "2026", "12", "27", "rollout-2026-12-27-"+id+".jsonl")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			now := time.Now().Truncate(time.Millisecond)
			cutoff := now.Add(-msgKeep)
			m := storedMsg{ID: "m-first", At: cutoff.Add(-time.Hour), To: msgParty{ID: id, Kind: "codex"}, Text: "same", QueueDigest: transcript.CodexInputDigest("same"), Pushed: "codex queue", QueueArrived: now}
			if mode == "capacity" {
				m.At = cutoff.Add(time.Minute)
			}
			second := m
			second.ID, second.QueueArrived, second.At = "m-second", time.Time{}, cutoff.Add(time.Hour)
			if mode == "paired" {
				m.QueueArrived, m.QueueOther = second.At.Add(-time.Millisecond), now
			}
			rows := []storedMsg{m, second}
			if mode == "capacity" {
				for i := 2; i < msgKeepMax; i++ {
					rows = append(rows, storedMsg{ID: fmt.Sprint(i), To: msgParty{ID: "other"}, Read: now, At: now})
				}
			}
			if err := state.SaveRecord(messagesPath(), msgStore{Messages: rows}); err != nil {
				t.Fatal(err)
			}
			if mode != "before compaction" {
				if err := keepNotice("ccs", "other", "other", "agy", "different"); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "after compaction" || mode == "paired" {
				box, err := readInbox()
				if err != nil || len(box.Messages) != 3 || box.Messages[0].Text != "" || box.Messages[0].ID != m.ID {
					t.Fatal("expected just the expired receipt, not its text")
				}
			}
			write := func(at time.Time) {
				data := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":"/work"}}
{"timestamp":%q,"type":"event_msg","payload":{"type":"user_message","message":"same"}}
`, id, at.Format(time.RFC3339Nano))
				if err := os.WriteFile(path, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(now)
			if err := checkInbox(id); err == nil || !strings.Contains(err.Error(), "m-second") {
				t.Fatalf("replayed old receipt: %v", err)
			}
			write(now.Add(time.Millisecond))
			if err := checkInbox(id); err != nil {
				t.Fatalf("did not accept independent input: %v", err)
			}
			if err := withMessages(func(s *msgStore) bool { return true }); err != nil {
				t.Fatal(err)
			}
			box, err := readInbox()
			if err != nil {
				t.Fatal(err)
			}
			if mode != "capacity" && box.Messages[0].ID == "m-first" {
				t.Fatal("obsolete receipt retained after both arrived")
			}
		})
	}
}
