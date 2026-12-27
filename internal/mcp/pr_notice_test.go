package mcp

import (
	"errors"
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
)

func TestCodexPRNoticeOutcomes(t *testing.T) {
	for _, mode := range []string{"accepted", "rejected", "unconfirmed", "result lost"} {
		t.Run(mode, func(t *testing.T) {
			const id = "test-thread"
			msgTest(t, sessions.Caller{ID: id, Name: "worker", Kind: "codex"}, nil)
			oldQ, path := sessions.CodexQueue, messagesPath
			t.Cleanup(func() { sessions.CodexQueue, messagesPath = oldQ, path })
			bad := t.TempDir()
			rejected := errors.New("not queued")
			calls := 0
			sessions.CodexQueue = func(thread, wire string) error {
				calls++
				if thread != id || !strings.HasSuffix(wire, "test failure") || checkInbox(id) == nil {
					t.Fatal("missing destination or hold")
				}
				switch mode {
				case "rejected":
					return rejected
				case "unconfirmed":
					return proc.ErrTimedOut
				case "result lost":
					messagesPath = func() string { return bad }
				}
				return nil
			}
			err := github.SendNudge(github.PRClaim{Kind: "codex", Thread: id, Name: "worker"}, "test failure")
			messagesPath = path
			if calls != 1 {
				t.Fatal("expected one dispatch")
			}
			if mode == "rejected" {
				got, e := readMessages(true, 0)
				if !errors.Is(err, rejected) || checkInbox(id) != nil || e != nil || strings.Contains(got, "test failure") {
					t.Fatalf("refusal left stale hold or duplicate: %v %q", err, got)
				}
				return
			}
			if mode == "unconfirmed" {
				if !errors.Is(err, proc.ErrTimedOut) {
					t.Fatal("lost timeout identity")
				}
			} else if err != nil {
				t.Fatal("a successful dispatch must not retry")
			}
			if checkInbox(id) == nil {
				t.Fatal("missing hold for unconfirmed delivery")
			}
			if mode != "result lost" {
				got, e := readMessages(true, 0)
				if e != nil || strings.Count(got, "test failure") != 1 || checkInbox(id) != nil {
					t.Fatalf("explicit read: %q %v", got, e)
				}
			}
		})
	}
}
