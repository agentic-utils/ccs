package transcript

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	csParent = "0aaaaaaa-0000-7000-8000-000000000001"
	csKidA   = "0aaaaaaa-0000-7000-8000-00000000000a"
	csKidB   = "0aaaaaaa-0000-7000-8000-00000000000b"
	csKidC   = "0aaaaaaa-0000-7000-8000-00000000000c"
	csOther  = "0aaaaaaa-0000-7000-8000-0000000000ff"
)

// writeCodexRollout writes a made-up rollout for thread: its session_meta
// (a subagent of parent when parent isn't ""), then a turn, open when busy.
func writeCodexRollout(t *testing.T, thread, parent, agentPath string, busy bool) string {
	t.Helper()
	dir := filepath.Join(CodexHome(), "sessions", "2026", "11", "03")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	source := `"cli"`
	if parent != "" {
		source = `{"subagent":{"thread_spawn":{"parent_thread_id":"` + parent + `","depth":1,"agent_path":"` + agentPath + `","agent_nickname":"Nick"}}}`
	}
	meta := `{"timestamp":"2026-11-03T10:00:00.000Z","type":"session_meta","payload":{"id":"` + thread + `","cwd":"/w","timestamp":"2026-11-03T10:00:00.000Z","source":` + source
	if agentPath != "" {
		meta += `,"agent_path":"` + agentPath + `","agent_nickname":"Nick"`
	}
	lines := meta + "}}\n" +
		`{"timestamp":"2026-11-03T10:00:01.000Z","type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}` + "\n" +
		`{"timestamp":"2026-11-03T10:00:02.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"check the widgets"}]}}` + "\n"
	if !busy {
		lines += `{"timestamp":"2026-11-03T10:00:03.000Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"t1"}}` + "\n"
	}
	path := filepath.Join(dir, "rollout-2026-11-03T10-00-00-"+thread+".jsonl")
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCodexSubagentsOfAndRunning(t *testing.T) {
	ownCodexHome(t)
	writeCodexRollout(t, csParent, "", "", true)
	writeCodexRollout(t, csKidA, csParent, "/root/widget_check", true) // running
	writeCodexRollout(t, csKidB, csParent, "", false)                  // finished
	quiet := writeCodexRollout(t, csKidC, csParent, "/root/slow_build/", true)
	writeCodexRollout(t, csOther, "0aaaaaaa-0000-7000-8000-0000000000ee", "/root/elsewhere", true) // another parent's
	// Quiet past SubagentIdle, inside one long call.
	old := time.Now().Add(-transcript30m())
	os.Chtimes(quiet, old, old)
	ResetCodexSubagents()

	parent := Conversation{SessionID: csParent, Kind: KindCodex, CodexBusy: true}
	subs := CodexSubagentsOf(parent)
	if len(subs) != 3 {
		t.Fatalf("three subagents of the parent, not another thread's: %+v", subs)
	}
	names := map[string]bool{}
	for _, s := range subs {
		names[s.Name] = true
	}
	if !names["widget_check"] || !names["slow_build"] || !names["check the widgets"] {
		t.Errorf("named by agent_path's last part, else the topic: %v", names)
	}
	now := time.Now()
	if n := CodexSubagentsRunning(parent, now); n != 2 {
		t.Errorf("the writing one and the quiet one in its parent's open turn run, the finished one doesn't: %d", n)
	}
	// The parent's turn over: a quiet subagent no longer counts, a writing one still does.
	parent.CodexBusy = false
	if n := CodexSubagentsRunning(parent, now); n != 1 {
		t.Errorf("with the parent's turn ended only the writing subagent runs: %d", n)
	}
	// Past SubagentCallMax nothing quiet counts, even in an open turn.
	for _, s := range subs {
		if s.Conv.SessionID == csKidC {
			s.LastWrite = now.Add(-SubagentCallMax)
			if CodexSubagentRunning(s, true, now) {
				t.Error("a subagent quiet past SubagentCallMax isn't running")
			}
		}
	}
	// Claude sessions have no Codex subagents.
	if CodexSubagentsOf(Conversation{SessionID: csParent}) != nil {
		t.Error("only a Codex thread has Codex subagents")
	}
}

func TestCodexSubagentsSkipOldRollouts(t *testing.T) {
	ownCodexHome(t)
	const lone = "0aaaaaaa-0000-7000-8000-000000000002" // a parent of its own, so no other test's rollouts count
	path := writeCodexRollout(t, "0aaaaaaa-0000-7000-8000-00000000000d", lone, "/root/ancient", true)
	old := time.Now().Add(-SubagentCallMax - time.Minute)
	os.Chtimes(path, old, old)
	ResetCodexSubagents()
	if subs := CodexSubagentsOf(Conversation{SessionID: lone, Kind: KindCodex, CodexBusy: true}); len(subs) != 0 {
		t.Errorf("a rollout untouched past SubagentCallMax can't hold a running subagent: %+v", subs)
	}
}

// ownCodexHome points CodexHome at a folder of t's own for the test, so
// its rollouts never reach another test's scan.
func ownCodexHome(t *testing.T) {
	t.Helper()
	old, dir := CodexHome, t.TempDir()
	CodexHome = func() string { return dir }
	ResetCodexSubagents()
	t.Cleanup(func() { CodexHome = old; ResetCodexSubagents() })
}

// transcript30m is half an hour: past SubagentIdle, inside SubagentCallMax.
func transcript30m() time.Duration { return 30 * time.Minute }

func TestGuardianClassifierHidden(t *testing.T) {
	ownCodexHome(t)
	writeCodexRollout(t, csParent, "", "", true)
	writeCodexRollout(t, csKidA, csParent, "/root/reviewer", true)
	index := `{"id":"` + csParent + `","thread_name":"Guardian review"}`
	if err := os.WriteFile(filepath.Join(CodexHome(), "session_index.jsonl"), []byte(index), 0600); err != nil {
		t.Fatal(err)
	}
	path := writeCodexRollout(t, csKidB, "", "", true)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	review := strings.Replace(string(data), `"source":"cli"`, `"parent_thread_id":"`+csParent+`","source":{"subagent":{"other":"guardian"}}`, 1)
	if err := os.WriteFile(path, []byte(review), 0600); err != nil {
		t.Fatal(err)
	}
	if c := parseForScan(path, time.Time{}, 0); c != nil {
		t.Fatal("classifier visible in full scan")
	}
	rows := GetConversationsFor([]string{csParent, csKidA, csKidB})
	visible := map[string]Conversation{}
	for _, c := range rows {
		visible[c.SessionID] = c
	}
	parent := visible[csParent]
	if len(rows) != 2 || parent.Title != "Guardian review" || visible[csKidA].ParentID != csParent {
		t.Fatalf("unexpected visible sessions: %+v", rows)
	}
	if n := CodexSubagentsRunning(parent, time.Now()); n != 1 {
		t.Fatalf("running = %d, want only the spawned reviewer", n)
	}
}
