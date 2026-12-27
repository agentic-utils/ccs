package sessions

import (
	"errors"
	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHandoverReceiptAfterQueue(t *testing.T) {
	for _, tc := range []struct{ mode, want string }{
		{"queue timeout", ""}, {"timeout without receipt", "unconfirmed"}, {"expired", "expired"}, {"lost", "unavailable"}, {"rewrite", "replaced"}, {"shortened", "truncated"}, {"old only", "timed out"}, {"both", ""},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			codexHomeFor(t)
			codexRollout(t, "06-48-00", map[string]any{"id": cxMain}, time.Now())
			h := newHandoverFixture(t)
			oldLive, oldPs, oldQueue := LiveCodexSessions, proc.PsAll, CodexQueue
			t.Cleanup(func() { LiveCodexSessions, proc.PsAll, CodexQueue = oldLive, oldPs, oldQueue })
			LiveCodexSessions = func() map[string]LiveSession {
				return map[string]LiveSession{cxMain: {PID: 987654, Codex: true, Start: "first"}}
			}
			proc.PsAll = func() (string, error) {
				return "987654 ttys002 /bin/codex --add-dir " + filepath.Join(state.LaunchDir(), "guide") + " task\n", nil
			}
			if err := SetParents([]ParentRec{{Child: "worker", ChildID: h.id, Parent: "guide", ParentID: cxMain, ParentKind: "codex"}}); err != nil {
				t.Fatal(err)
			}
			p, err := parentOf("worker", h.id)
			if err != nil {
				t.Fatal(err)
			}
			path := transcript.CodexRollout(cxMain)
			var first string
			CodexQueue = func(id, msg string) error {
				if tc.mode == "expired" {
					t.Fatal("queued despite expired deadline")
				}
				if first == "" {
					first = msg
					return errors.New("queue status lost")
				}
				if first == msg {
					t.Fatal("marker reused")
				}
				switch tc.mode {
				case "queue timeout":
					appendReceipt(t, id, "user_message", msg)
					return errors.Join(proc.ErrTimedOut, errors.New("queued"))
				case "timeout without receipt":
					return proc.ErrTimedOut
				case "lost":
					return os.Remove(path)
				case "rewrite":
					before, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.Rename(path, path+".old"); err != nil {
						t.Fatal(err)
					}
					return os.WriteFile(path, before, 0600)
				case "shortened":
					return os.Truncate(path, 0)
				}
				appendReceipt(t, id, "user_message", first)
				if tc.mode == "both" {
					appendReceipt(t, id, "user_message", msg)
				}
				return nil
			}
			if tc.mode == "expired" {
				if err := p.deliver("worker", h.id, "same report", 0); err == nil || !strings.Contains(err.Error(), "expired") {
					t.Errorf("expected expiry: %v", err)
				}
				return
			}
			var progress []ReceiptWait
			send := func() error {
				return p.deliverWaiting("worker", h.id, "same report", time.Second, func(w ReceiptWait) { progress = append(progress, w) })
			}
			if err := send(); err == nil || first == "" || len(progress) != 0 {
				t.Fatal("expected uncertain first send")
			}
			before := time.Now()
			err = send()
			switch tc.mode {
			case "timeout without receipt", "old only":
				if len(progress) != 1 || progress[0].Uncertain != (tc.mode == "timeout without receipt") || progress[0].ParentID != cxMain || progress[0].Deadline.Before(before.Add(time.Second)) {
					t.Errorf("wrong wait: %+v", progress)
				}
			default:
				if len(progress) != 0 {
					t.Errorf("reported a wait for a settled result: %+v", progress)
				}
			}
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "unconfirmed") || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "duplicate") {
				t.Errorf("expected reason %q and warning, got %v", tc.want, err)
			}
		})
	}
}

func TestHandoverFollowsRenamedCodexParent(t *testing.T) {
	codexHomeFor(t)
	codexRollout(t, "06-48-00", map[string]any{"id": cxMain}, time.Now())
	h := newHandoverFixture(t)
	oldLive, oldPs, oldQueue := LiveCodexSessions, proc.PsAll, CodexQueue
	t.Cleanup(func() { LiveCodexSessions, proc.PsAll, CodexQueue = oldLive, oldPs, oldQueue })
	lead := LiveSession{PID: 987654, Codex: true, Start: "first"}
	LiveCodexSessions = func() map[string]LiveSession { return map[string]LiveSession{cxMain: lead} }
	reused := "guide"
	proc.PsAll = func() (string, error) {
		return "987654 ttys002 /bin/codex resume " + cxMain + "\n987655 ttys003 /bin/codex --add-dir " + filepath.Join(state.LaunchDir(), reused) + " task\n", nil
	}
	rec := ParentRec{Child: "worker", ChildID: h.id, Parent: "guide", ParentID: cxMain, ParentKind: "codex"}
	if err := SetParents([]ParentRec{rec}); err != nil {
		t.Fatal(err)
	}
	rec, _ = recordOf("worker", h.id)
	index := filepath.Join(transcript.CodexHome(), "session_index.jsonl")
	rename := func(name string) {
		t.Helper()
		body := "{\"id\":\"" + cxMain + "\",\"thread_name\":\"guide\"}\n{\"id\":\"" + cxMain + "\",\"thread_name\":\"" + name + "\"}\n"
		if err := os.WriteFile(index, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	rename("new-guide")
	p, err := parentOf("worker", h.id)
	if err != nil || p.Name != "new-guide" || p.ID != cxMain || p.PID != lead.PID || p.record != rec {
		t.Fatalf("renamed parent: %+v %v", p, err)
	}
	calls := 0
	CodexQueue = func(id, body string) error {
		if id != cxMain {
			t.Fatalf("wrong destination %q", id)
		}
		calls++
		appendReceipt(t, id, "user_message", body)
		return nil
	}
	if err := p.deliver("worker", h.id, "manual report", time.Second); err != nil {
		t.Fatal(err)
	}
	if err := DeliverCodexHandover("worker", h.id, rec, lead, "automatic report", time.Second); err != nil {
		t.Fatal(err)
	}
	reused = "new-guide"
	if err := p.deliver("worker", h.id, "ambiguous destination", time.Second); err == nil {
		t.Fatal("accepted a duplicate name")
	}
	reused = "guide"
	rename("next-guide")
	if err := p.deliver("worker", h.id, "changed during close", time.Second); err == nil {
		t.Fatal("accepted stale transfer target")
	}
	if calls != 2 {
		t.Errorf("attempted %d deliveries", calls)
	}
}
