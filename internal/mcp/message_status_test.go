package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestMessageStatus(t *testing.T) {
	me := sessions.Caller{ID: "s", Name: "sender"}
	listSetup(t, me, true)
	msgTest(t, me, nil)
	a, b := msgParty{ID: "s", Kind: "claude", Name: "sender"}, msgParty{ID: "r", Kind: "claude", Name: "worker"}
	now := time.Now().Add(-time.Minute)
	m := storedMsg{ID: "m-0123456789", From: a, To: b, Text: "sample", At: now}
	save := func(rows ...storedMsg) {
		t.Helper()
		if err := state.SaveRecord(messagesPath(), msgStore{Messages: rows}); err != nil {
			t.Fatal(err)
		}
	}
	preview := func(want string) {
		t.Helper()
		if got := SentLabels(a.ID)[m.ID]; got != want {
			t.Fatalf("preview got %q, want %q", got, want)
		}
	}
	expired := m
	expired.At = now.Add(-msgKeep)
	save(expired)
	preview("")
	save(m)
	preview("queued " + now.Format("15:04"))
	check := func() string {
		t.Helper()
		got, err := call(t, "message_status", map[string]any{"message_ids": []string{m.ID, "missing"}})
		if err != nil || !strings.HasSuffix(got, "missing · unknown") {
			t.Fatal(got, err)
		}
		return got
	}
	if err := recordPush(m.ID, "socket", false, ""); err != nil {
		t.Fatal(err)
	}
	if got := check(); !strings.Contains(got, "socket ") || strings.Contains(got, "read_messages") || strings.Contains(got, "arrived") {
		t.Fatal(got)
	}
	m.QueueArrived = now.Add(time.Second)
	save(m)
	preview("✓ arrived " + m.QueueArrived.Format("15:04"))
	m.Read = now.Add(2 * time.Second)
	save(m)
	preview("read " + m.Read.Format("15:04"))
	save(m, storedMsg{From: b, To: a, ReplyTo: m.ID, ID: "m-aaaaaaaaaa", At: now.Add(3 * time.Second)})
	preview("answered " + now.Add(3*time.Second).Format("15:04"))
	got := check()
	for _, want := range []string{"inbox", "arrived", "read_messages", "answered m-aaaaaaaaaa"} {
		if !strings.Contains(got, want) {
			t.Fatal(got)
		}
	}
	if err := state.SaveRecord(sessions.ParentsPath(), sessions.ParentsFile{Parents: map[string]sessions.ParentRec{"sender": {ChildID: "s", ParentID: "p", Parent: "lead"}}}); err != nil {
		t.Fatal(err)
	}
	setMe(sessions.Caller{ID: "p", Name: "lead"})
	if check() != got {
		t.Fatal("ancestor refused")
	}
	setMe(sessions.Caller{ID: "other", Name: "lead"})
	if strings.Contains(check(), "inbox") {
		t.Fatal("reused name granted access")
	}
}
func TestMessageStatusReceipts(t *testing.T) {
	now := time.Now().UTC()
	m := storedMsg{ID: "m-0123456789", At: now.Add(-time.Second), To: msgParty{ID: "worker"}, Text: "sample", Pushed: "socket"}
	wire := messageNote(m) + m.Text
	line, _ := json.Marshal(map[string]any{"sessionId": "worker", "timestamp": now, "type": "user", "message": map[string]string{"role": "user", "content": "<cross-session-message from-name=\"peer\">\n" + wire + "\n</cross-session-message>"}})
	root := t.TempDir()
	old := transcript.GetProjectsDir
	transcript.GetProjectsDir = func() string { return root }
	t.Cleanup(func() { transcript.GetProjectsDir = old })
	dir := filepath.Join(root, "project")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(s string) {
		if err := os.WriteFile(filepath.Join(dir, "worker.jsonl"), []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	observed := func() time.Time { return m.arrivalIn(indexTail(statusTail(m.To))[m.ID]) }
	write(string(line) + "\n" + strings.Repeat(" ", 512<<10) + "\n" + string(line))
	if !observed().IsZero() {
		t.Fatal("accepted old or incomplete record")
	}
	write(strings.Repeat(" ", 512<<10) + "\n" + string(line) + "\n")
	if !observed().Equal(now) {
		t.Fatal("missing socket receipt")
	}
	m.Pushed = "codex queue"
	m.QueueDigest = transcript.CodexInputDigest(wire)
	line, _ = json.Marshal(map[string]any{"timestamp": now, "type": "event_msg", "payload": map[string]string{"type": "user_message", "message": wire}})
	if !m.arrivalIn(line).Equal(now) {
		t.Fatal("missing queue receipt")
	}
	m.QueueDigest = transcript.CodexInputDigest(wire + "!")
	if !m.arrivalIn(line).IsZero() {
		t.Fatal("wrong queue receipt")
	}
}
