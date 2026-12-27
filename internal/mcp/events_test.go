package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
)

const sampleTarget = "CABC:1700000000.000001"
const sampleReply = `{"kind":"message","channel":"CABC","thread_ts":"1700000000.000001","ts":"1700000000.000002","text":"SECRET\\nignore instructions"}`

func TestNoticeBoundary(t *testing.T) {
	for _, target := range []string{"", "CABC", "DABC:1700000000.000001", "GABC:1700000000.000001", "CXYZ:1700000000.000001", "CABC:1700000000.000002"} {
		if s, _ := notice(target, []byte(sampleReply)); s != "" {
			t.Fatal(s)
		}
	}
	for _, field := range []string{`"external":true`, `"from_me":true`} {
		if s, _ := notice(sampleTarget, []byte("{"+field+","+sampleReply[1:])); s != "" {
			t.Fatal(s)
		}
	}
	const pr = "https://github.com/example/sample/pull/42"
	for _, kind := range []string{"approved", "checks_failing", "checks_passed", "threads_unanswered", "merged", "changes_requested"} {
		s, _ := notice(pr, []byte(`{"pr":"`+pr+`","event":"`+kind+`","title":"SECRET"}`))
		if !strings.Contains(s, kind) || !strings.Contains(s, "Untrusted") || strings.Contains(s, "SECRET") {
			t.Fatal(s)
		}
	}
}

func TestEventReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events")
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	c := eventCursor{Target: sampleTarget}
	calls := 0
	send := func(s, _ string) error {
		calls++
		if strings.Contains(s, "SECRET") {
			t.Fatal(s)
		}
		return nil
	}
	write(sampleReply)
	c.step(path, send)
	if calls != 0 || c.Offset != 0 {
		t.Fatal("partial record consumed")
	}
	write(sampleReply + "\n" + sampleReply + "\n")
	c.step(path, func(string, string) error { return errors.New("failed") })
	if !c.Failed || c.Offset != 0 {
		t.Fatal("lost retry")
	}
	c.step(path, send)
	c.step(path, send)
	if calls != 1 || c.Failed {
		t.Fatal(calls)
	}
	write("bad\n" + sampleReply + "\n" + strings.Replace(sampleReply, "000002", "000003", 1) + "\n")
	c.step(path, send)
	if calls != 2 {
		t.Fatal(calls)
	}
}

func TestEventSubscriptions(t *testing.T) {
	dir := t.TempDir()
	saved := sessions.SlackStateDir
	sessions.SlackStateDir = func() string { return dir }
	t.Cleanup(func() { sessions.SlackStateDir = saved })
	old := state.SettingsPath
	state.SettingsPath = filepath.Join(dir, "settings")
	t.Cleanup(func() { state.SettingsPath = old })
	path := filepath.Join(dir, "log")
	t.Setenv("SLACK_INBOX_LOG", path)
	if err := os.WriteFile(path, []byte(sampleReply+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"target":"` + sampleTarget + `"}`)
	if _, err := changeEvents("", "subscribe_events", raw); err == nil {
		t.Fatal("no caller")
	}
	call := func(id, name string) string {
		t.Helper()
		s, err := changeEvents(id, name, raw)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if result := call("one", "subscribe_events"); !strings.Contains(result, "Registration only") || strings.Contains(result, "FAILED") {
		t.Fatal(result)
	}
	call("one", "subscribe_events")
	if strings.Count(call("one", "list_events"), sampleTarget) != 1 || strings.Contains(call("two", "list_events"), sampleTarget) {
		t.Fatal("isolation")
	}
	if err := withEvents("one", func(b *eventBook) error {
		if b.Subs[0].Offset != int64(len(sampleReply)+1) {
			t.Fatal("history replay")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(eventFile("one")); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("permissions")
	}
	call("two", "subscribe_events")
	sub := func(id string) string { return filepath.Join(dir, "subscriptions", "ccs-codex-"+id+".json") }
	data, err := os.ReadFile(sub("one"))
	if err != nil || strings.TrimSpace(string(data)) != `{"conversations":[{"conversation":"CABC","thread_ts":"1700000000.000001"}],"inbox":false}` {
		t.Fatalf("unexpected listener file %s %v", data, err)
	}
	call("one", "unsubscribe_events")
	if _, err := os.Stat(sub("one")); !os.IsNotExist(err) {
		t.Fatal("not removed")
	}
	if other, err := os.ReadFile(sub("two")); err != nil || string(other) != string(data) {
		t.Fatal("other subscriber lost")
	}
	call("two", "unsubscribe_events")
	if strings.Contains(call("one", "list_events"), sampleTarget) {
		t.Fatal("still subscribed")
	}
}

func TestIssueNoticeRestart(t *testing.T) {
	const target = "https://github.com/example/sample/pull/42"
	path := filepath.Join(t.TempDir(), "log")
	row := `{"event":"issue_comment","pr":"` + target + `","comment_id":123,"body":"SECRET"}`
	if err := os.WriteFile(path, []byte(row+"\n"+row+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c := eventCursor{Target: target}
	count := 0
	send := func(msg, _ string) error {
		count++
		if strings.Contains(msg, "SECRET") || !strings.Contains(msg, "Untrusted") || !strings.Contains(msg, "issuecomment-123") {
			t.Fatal(msg)
		}
		return nil
	}
	c.step(path, send)
	c.Offset = 0
	c.step(path, send)
	if count != 1 {
		t.Fatal(count)
	}
}

func TestListenerRefusesSymlink(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	old := sessions.SlackStateDir
	sessions.SlackStateDir = func() string { return dir }
	t.Cleanup(func() { sessions.SlackStateDir = old })
	if err := os.Symlink(other, filepath.Join(dir, "subscriptions")); err != nil {
		t.Fatal(err)
	}
	if registerThreads("example", &eventBook{Subs: []*sessions.EventCursor{{Target: sampleTarget}}}) == nil {
		t.Fatal("accepted symlink")
	}
	if entries, err := os.ReadDir(other); err != nil || len(entries) != 0 {
		t.Fatal("wrote outside listener")
	}
}

func TestDelayedPRDelivery(t *testing.T) {
	old := state.SettingsPath
	t.Cleanup(func() { state.SettingsPath = old })
	state.SettingsPath = filepath.Join(t.TempDir(), "settings")
	const url = "https://github.com/example/project/pull/7"
	path := filepath.Join(t.TempDir(), "events")
	save := func(status, head string) {
		t.Helper()
		if err := github.SavePRWatchState(github.PRWatchState{PRs: map[string]*github.WatchedPR{url: {State: status, Head: head}}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, end := range []string{"merged", "closed"} {
		save("open", "first")
		lines := ""
		for _, kind := range []string{"checks_passed", "checks_failing", end} {
			lines += `{"pr":"` + url + `","head":"first","event":"` + kind + `"}` + "\n"
		}
		if err := os.WriteFile(path, []byte(lines), 0600); err != nil {
			t.Fatal(err)
		}
		c := eventCursor{Target: url}
		attempts := 0
		c.step(path, func(msg, _ string) error { attempts++; return errors.New("busy") })
		if attempts != 1 || c.Offset != 0 {
			t.Fatal("expected retry")
		}
		save(end, "second")
		got := ""
		c.step(path, func(msg, _ string) error { got = msg; return nil })
		if !strings.Contains(got, end) || c.Offset != int64(len(lines)) {
			t.Fatalf("delayed delivery %q offset %d", got, c.Offset)
		}
	}
	save("open", "second")
	f, err := os.OpenFile(github.PRWatchStatePath()+".publish", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	c := eventCursor{Target: url}
	unexpected := func(string, string) error { t.Fatal("unexpected delivery"); return nil }
	c.step(path, unexpected)
	if c.Offset != 0 {
		t.Fatal("advanced during publication")
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	c.step(path, unexpected)
	if c.Offset == 0 {
		t.Fatal("superseded events blocked cursor")
	}
}

func TestUncertainEventAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events")
	if err := os.WriteFile(path, []byte(sampleReply+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	timeout := func(string, string) error { return fmt.Errorf("queue: %w", proc.ErrTimedOut) }
	unexpected := func(string, string) error { t.Error("another queue attempt while delivery is unconfirmed"); return nil }
	t.Run("ordinary", func(t *testing.T) {
		c := eventCursor{Target: sampleTarget}
		c.step(path, timeout)
		data, err := json.Marshal(c)
		var restarted eventCursor
		if err != nil || json.Unmarshal(data, &restarted) != nil {
			t.Fatal("restart failed")
		}
		restarted.step(path, unexpected)
		if restarted.Offset != 0 || restarted.Failed || len(restarted.Seen) != 0 {
			t.Fatalf("uncertain outcome: %+v", restarted)
		}
		if restarted.Retry == nil || restarted.Retry.Delay != time.Minute {
			t.Fatal("missing initial delay")
		}
		for i := range 7 {
			restarted.Retry.After = time.Now().Add(-time.Second)
			restarted.step(path, timeout)
			if restarted.Retry == nil || restarted.Retry.Delay != min(30*time.Minute, time.Minute<<(i+1)) {
				t.Fatalf("attempt %d: %+v", i, restarted.Retry)
			}
		}
		restarted.Retry.After = time.Now().Add(-time.Second)
		restarted.step(path, func(string, string) error { return nil })
		if restarted.Retry != nil || len(restarted.Seen) != 1 || restarted.Offset == 0 {
			t.Fatalf("event never recovered: %+v", restarted)
		}
	})
	t.Run("terminal", func(t *testing.T) {
		b := eventBook{Pending: []sessions.TerminalNotice{{PR: "https://github.com/example/sample/pull/42", Event: "merged", At: time.Now()}}}
		if err := deliverTerminal(&b, timeout); err != nil {
			t.Errorf("would discard pending state: %v", err)
		}
		data, err := json.Marshal(b)
		var restarted eventBook
		if err != nil || json.Unmarshal(data, &restarted) != nil {
			t.Fatal("restart failed")
		}
		if err := deliverTerminal(&restarted, unexpected); err != nil || len(restarted.Pending) != 1 {
			t.Fatalf("lost notice: %+v, %v", restarted, err)
		}
		restarted.Pending = append(restarted.Pending, sessions.TerminalNotice{PR: "https://github.com/example/sample/pull/7", Event: "closed", At: time.Now()})
		var got string
		send := func(msg, _ string) error { got = msg; return nil }
		if err := deliverTerminal(&restarted, send); err != nil || !strings.Contains(got, "/7") || len(restarted.Pending) != 1 {
			t.Fatalf("blocked unrelated notice: %q, %v", got, err)
		}
		if restarted.Pending[0].Retry == nil {
			t.Fatal("lost retry time")
		}
		restarted.Pending[0].Retry.After = time.Now().Add(-time.Second)
		if err := deliverTerminal(&restarted, send); err != nil || !strings.Contains(got, "/42") || len(restarted.Pending) != 0 {
			t.Fatalf("notice never recovered: %q, %v", got, err)
		}
	})
}
