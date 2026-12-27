package mcp

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
)

func TestEventCleanup(t *testing.T) {
	root := t.TempDir()
	oldLog := state.UpdateLogPath
	state.UpdateLogPath = filepath.Join(root, "log")
	t.Cleanup(func() { state.UpdateLogPath = oldLog })
	old, slack := state.SettingsPath, sessions.SlackStateDir
	state.SettingsPath = filepath.Join(root, "settings")
	sessions.SlackStateDir = func() string { return root }
	t.Cleanup(func() { state.SettingsPath, sessions.SlackStateDir = old, slack })
	const first = "00000000-0000-0000-0000-000000000001"
	const second = "00000000-0000-0000-0000-000000000002"
	const target = "https://github.com/example/sample/pull/42"
	listener := func(id string) string { return filepath.Join(root, "subscriptions", "ccs-codex-"+id+".json") }
	for _, id := range []string{first, second} {
		if err := withEvents(id, func(b *eventBook) error {
			b.Subs = []*sessions.EventCursor{{Target: target}, {Target: sampleTarget}, {Target: target + "1", Offset: 42}}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	before, err := os.ReadFile(listener(second))
	if err != nil || !strings.Contains(string(before), "1700000000.000001") {
		t.Fatal(err, string(before))
	}
	done := make(chan struct{})
	err = withEvents(first, func(b *eventBook) error {
		b.Renewed = time.Now().Add(-time.Hour)
		b.Subs[0].Retry = deferEvent(nil, "digest", "merged")
		go func() { defer close(done); sessions.FinishPRs(map[string]string{target: "merged"}, time.Now()) }()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	<-done
	for _, id := range []string{first, second} {
		if err := withEvents(id, func(b *eventBook) error {
			if len(b.Subs) != 2 || b.Subs[0].Target != sampleTarget || b.Subs[1].Offset != 42 || len(b.Pending) != 1 {
				t.Fatalf("cleanup %+v", b)
			}
			if id == first {
				if readyTerminal(b) >= 0 || b.Pending[0].Retry == nil || b.Pending[0].Retry.Key != "digest" {
					t.Fatalf("cleanup forgot unconfirmed queue: %+v", b.Pending)
				}
				b.Pending[0].Retry.After = time.Now().Add(-time.Second)
			}
			if deliverTerminal(b, func(string, string) error { return errors.New("retry") }) == nil || len(b.Pending) != 1 {
				t.Fatal("lost notice")
			}
			return deliverTerminal(b, func(msg, _ string) error {
				if !strings.Contains(msg, "merged") || !strings.Contains(msg, target) {
					t.Fatal(msg)
				}
				return nil
			})
		}); err != nil {
			t.Fatal(err)
		}
	}
	sessions.DropEvents(first)
	for _, path := range []string{listener(first), eventFile(first)} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal(path, err)
		}
	}
	after, err := os.ReadFile(listener(second))
	if err != nil || string(after) != string(before) {
		t.Fatal("other listener changed", err)
	}
	if err := sessions.EditEvents(second, false, func(b *eventBook) error { b.Renewed = time.Now().Add(-73 * time.Hour); return nil }, nil); err != nil {
		t.Fatal(err)
	}
	if err := withEvents(second, func(b *eventBook) error {
		if len(b.Subs)+len(b.Pending) != 0 {
			t.Fatal("expired book revived")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(listener(second)); !os.IsNotExist(err) {
		t.Fatal("expired listener revived")
	}
}

func TestFinalCommentsBeforeMerge(t *testing.T) {
	root := t.TempDir()
	old, log := state.SettingsPath, state.UpdateLogPath
	state.SettingsPath, state.UpdateLogPath = filepath.Join(root, "settings"), filepath.Join(root, "log")
	t.Cleanup(func() { state.SettingsPath, state.UpdateLogPath = old, log })
	const id = "00000000-0000-0000-0000-000000000302"
	const target = "https://github.com/example/sample/pull/42"
	now := time.Now()
	if err := withEvents(id, func(b *eventBook) error {
		b.Subs = []*sessions.EventCursor{{Target: target, Since: now.Add(-time.Minute)}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var lines string
	for index, kind := range []string{"merged", "issue_comment", "issue_comment"} {
		lines += fmt.Sprintf("{\"event\":%q,\"pr\":%q,\"at\":%q,\"comment_id\":%d}\n", kind, target, now.UTC().Format(time.RFC3339), index+1)
	}
	if err := os.WriteFile(eventPath(target), []byte(lines), 0600); err != nil {
		t.Fatal(err)
	}
	sessions.FinishPRs(map[string]string{target: "merged"}, now)
	for _, want := range []string{"issuecomment-2", "issuecomment-3", "merged"} {
		var got string
		if err := withEvents(id, func(b *eventBook) error {
			return deliverTerminal(b, func(msg, key string) error { got = msg; return nil })
		}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(got, want) {
			t.Fatalf("want %s, got %s", want, got)
		}
	}
}
