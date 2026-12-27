package mcp

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestInterruptedQueueRecognisesExactInput(t *testing.T) {
	const id = "00000000-0000-0000-0000-000000000982"
	const socket = "/tmp/example-sender.sock"
	for _, kind := range []string{"peer", "notice", "event"} {
		for _, mode := range []string{"early", "late", "read first", "other input"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				msgTest(t, sessions.Caller{ID: "sender", Kind: "claude", Name: "sender"}, map[string]msgParty{"worker": {ID: id, Kind: "codex", Name: "worker"}})
				dir := t.TempDir()
				oldQ, oldHome, oldMessages := sessions.CodexQueue, transcript.CodexHome, messagesPath
				t.Cleanup(func() { sessions.CodexQueue, transcript.CodexHome, messagesPath = oldQ, oldHome, oldMessages })
				senderSocket = func(msgParty) string { return socket }
				transcript.CodexHome = func() string { return dir }
				path := filepath.Join(dir, "sessions", "2026", "12", "27", "rollout-2026-12-27-"+id+".jsonl")
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				var wire string
				write := func(text string) {
					t.Helper()
					data := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":"/work"}}
{"timestamp":%q,"type":"event_msg","payload":{"type":"user_message","message":%q}}
`, id, time.Now().Format(time.RFC3339Nano), text)
					if err := os.WriteFile(path, []byte(data), 0600); err != nil {
						t.Fatal(err)
					}
				}
				sessions.CodexQueue = func(thread, body string) error {
					if kind == "peer" && !strings.Contains(body, socket) {
						t.Fatal("lost reply path")
					}
					wire = body
					if mode == "early" {
						write(wire)
						if checkInbox(id) == nil {
							t.Error("allowed a close during the queue command")
						}
					}
					messagesPath = func() string { return dir }
					return nil
				}
				var err error
				switch kind {
				case "peer":
					_, err = sendMessage("worker", "check build", "")
				case "notice":
					err = queuePRNotice(id, "worker", "ccs claim", "check build")
				case "event":
					err = sendPRNotice(id, "worker", "ccs watch", "check build", "event:build")
				}
				messagesPath = oldMessages
				if err != nil || wire == "" {
					t.Fatal("missing send", err)
				}
				raw, err := os.ReadFile(messagesPath())
				if err != nil || strings.Contains(string(raw), socket) {
					t.Fatal("stored transient socket")
				}
				if err := withMessages(func(s *msgStore) bool {
					if len(s.Messages) != 1 || !s.Messages[0].Pushing {
						t.Fatal("expected interrupted result save")
					}
					s.Messages[0].At = time.Now().Add(-2 * msgPushWait)
					return true
				}); err != nil {
					t.Fatal(err)
				}
				setMe(sessions.Caller{ID: id, Name: "worker", Kind: "codex"})
				if mode == "other input" {
					write(wire + " different")
					if checkInbox(id) == nil {
						t.Error("unrelated input confirmed delivery")
					}
					out, e := readMessages(false, 0)
					if e != nil || !strings.Contains(out, "check build") || !strings.Contains(out, "twice") {
						t.Error("unmatched send missing from recovery", out, e)
					}
					return
				}
				if mode != "early" {
					write(wire)
				}
				if mode != "read first" && checkInbox(id) != nil {
					t.Error("delivered input kept a stale hold")
				}
				if out, e := readMessages(false, 0); e != nil || strings.Contains(out, "check build") {
					t.Error("replayed an arrived input")
				}
				if out, e := readMessages(true, 0); e != nil || !strings.Contains(out, "arrived via codex queue") {
					t.Error("wrong delivery label in history")
				}
			})
		}
	}
}

func TestObserveReceiptDuringConcurrentAppend(t *testing.T) {
	const id = "00000000-0000-0000-0000-000000000983"
	stubReap(t)
	msgTest(t, sessions.Caller{ID: id, Name: "worker", Kind: "codex"}, nil)
	dir := t.TempDir()
	old := transcript.CodexHome
	transcript.CodexHome = func() string { return dir }
	t.Cleanup(func() { transcript.CodexHome = old })
	path := filepath.Join(dir, "sessions", "2026", "12", "27", "rollout-2026-12-27-"+id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	data := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":"/work"}}
{"timestamp":%q,"type":"event_msg","payload":{"type":"user_message","message":"delivered"}}
`, id, now.Format(time.RFC3339Nano))
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	m := storedMsg{ID: "m-one", At: now.Add(-time.Second), To: msgParty{ID: id, Kind: "codex"}, Pushed: "codex queue", QueueDigest: transcript.CodexInputDigest("delivered")}
	oldBox := msgStore{Messages: []storedMsg{m}}
	extra := m
	extra.ID = "m-next"
	extra.At = now.Add(time.Second)
	if err := withMessages(func(s *msgStore) bool { s.Messages = []storedMsg{m, extra}; return true }); err != nil {
		t.Fatal(err)
	}
	rows := []TriageRow{{Session: id, Name: "worker", Kind: "codex", Status: "busy", Bucket: BucketWorking}}
	c := newReapContext(rows)
	c.inbox = func() (msgStore, error) { return oldBox, nil }
	c.observeCodexReceipts(rows)
	if err := os.WriteFile(path, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	box, err := readInbox()
	if err != nil || len(box.Messages) != 2 || box.Messages[0].QueueArrived.IsZero() || !box.Messages[1].QueueArrived.IsZero() {
		t.Fatal("lost receipt or assigned it to the concurrent append")
	}
	if err := checkInbox(id); err == nil || !strings.Contains(err.Error(), extra.ID) {
		t.Fatalf("unexpected remaining hold %v", err)
	}
}
