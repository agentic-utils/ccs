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
			send := func() error { return p.deliver("worker", h.id, "same report", time.Second) }
			if err := send(); err == nil || first == "" {
				t.Fatal("expected uncertain first send")
			}
			err = send()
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
