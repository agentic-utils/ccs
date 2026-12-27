package mcp

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestPRReminderReceipt(t *testing.T) {
	const id = "00000000-0000-0000-0000-000000000963"
	const url = "https://github.com/example/project/pull/7"
	for _, mode := range []string{"retry", "receipt", "read", "refused retry", "new head", "interrupted", "first refusal"} {
		t.Run(mode, func(t *testing.T) {
			msgTest(t, sessions.Caller{ID: id, Kind: "codex", Name: "alpha"}, nil)
			home := t.TempDir()
			live, q, byPID := sessions.CodexLive, sessions.CodexQueue, github.LiveByPID
			codex, settings, log := transcript.CodexHome, state.SettingsPath, state.UpdateLogPath
			t.Cleanup(func() {
				sessions.CodexLive, sessions.CodexQueue, github.LiveByPID = live, q, byPID
				transcript.CodexHome, state.SettingsPath, state.UpdateLogPath = codex, settings, log
			})
			state.SettingsPath, state.UpdateLogPath = filepath.Join(home, "settings"), filepath.Join(home, "update.log")
			transcript.CodexHome = func() string { return home }
			github.LiveByPID = func() map[int]github.PRClaim { return nil }
			sessions.CodexLive = func(thread string) bool { return thread == id }
			if err := github.WithClaims(func(c *github.ClaimsFile) bool {
				c.Claims[url] = []github.PRClaim{{Session: id, Thread: id, Kind: "codex", Name: "alpha"}}
				return true
			}); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			p := &github.WatchedPR{URL: url, Repo: "example/project", Number: 7, Title: "fix this", State: "open", Head: "head1", Checks: "failing", Failing: []string{"test"}}
			var wires []string
			var reserved []byte
			sessions.CodexQueue = func(thread, text string) error {
				if thread != id || !strings.HasPrefix(text, sessions.CodexNudgeNote) {
					t.Fatal("wrong recipient or prefix")
				}
				wires = append(wires, text)
				if len(wires) == 1 {
					if mode == "first refusal" {
						return errors.New("offline")
					}
					if mode == "interrupted" {
						reserved, _ = os.ReadFile(github.NudgesPath())
						return nil
					}
					return proc.ErrTimedOut
				}
				if mode == "refused retry" {
					return errors.New("not connected")
				}
				return nil
			}
			tick := func(d time.Duration, want int) []storedMsg {
				t.Helper()
				if err := github.SavePRWatchState(github.PRWatchState{Updated: now, PRs: map[string]*github.WatchedPR{url: p}}); err != nil {
					t.Fatal(err)
				}
				if err := github.NudgeTick(now.Add(d)); err != nil {
					t.Fatal(err)
				}
				if len(wires) != want {
					t.Fatalf("after %s got %d sends, want %d", d, len(wires), want)
				}
				box, err := readInbox()
				if err != nil {
					t.Fatal(err)
				}
				return box.Messages
			}
			first := tick(0, 1)
			if mode == "first refusal" {
				if len(first) != 0 || len(tick(time.Second, 2)) != 1 {
					t.Fatal("definite refusal did not retry immediately")
				}
				return
			}
			if len(first) != 1 || checkInbox(id) == nil {
				t.Fatal("no initial hold")
			}
			original := first[0]
			if mode == "interrupted" {
				if len(reserved) == 0 {
					t.Fatal("dispatch without a persisted reservation")
				}
				if err := os.WriteFile(github.NudgesPath(), reserved, 0600); err != nil {
					t.Fatal(err)
				}
			}
			tick(59*time.Second, 1)
			arrive := func(wire string) {
				t.Helper()
				path := filepath.Join(home, "sessions", "2026", "12", "27", "rollout-2026-12-27-"+id+".jsonl")
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				record := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":"/work"}}
{"timestamp":%q,"type":"event_msg","payload":{"type":"user_message","message":%q}}
`, id, time.Now().Format(time.RFC3339Nano), wire)
				if err := os.WriteFile(path, []byte(record), 0600); err != nil {
					t.Fatal(err)
				}
			}
			want := 2
			switch mode {
			case "receipt":
				arrive(wires[0])
				want = 1
			case "interrupted":
				want = 1
			case "read":
				if _, err := readInboxMessages(false, 0, original.ID); err != nil {
					t.Fatal(err)
				}
				want = 1
			case "new head":
				p.Head = "head2"
				rows := tick(time.Minute, 2)
				if len(rows) != 2 || wires[0] == wires[1] || rows[0].Text != rows[1].Text {
					t.Fatal("heads need distinct receipts behind the same display text")
				}
				arrive(wires[0])
				if checkInbox(id) == nil {
					t.Fatal("one arrival settled two heads")
				}
				arrive(wires[1])
				if checkInbox(id) != nil {
					t.Fatal("both heads arrived")
				}
				return
			}
			rows := tick(time.Minute, want)
			if len(rows) != 1 || rows[0].ID != original.ID || !rows[0].At.Equal(original.At) || wires[0] != wires[len(wires)-1] {
				t.Fatalf("one logical reminder became %d inbox entries or changed its identity", len(rows))
			}
			if mode == "refused retry" {
				if !rows[0].QueueUncertain || checkInbox(id) == nil {
					t.Fatal("refusal cleared earlier uncertainty")
				}
				tick(2*time.Minute, 2)
			}
			if mode != "read" && mode != "receipt" {
				arrive(wires[0])
			}
			if err := checkInbox(id); err != nil {
				t.Fatalf("one reminder arrived but still holds close: %v", err)
			}
			tick(10*time.Minute, want)
		})
	}
}
