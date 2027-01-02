package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// writeCodexKid writes a made-up rollout for a Codex subagent of parent,
// begun 3 minutes ago, its turn open when busy. (A copy of transcript's
// test helper: test files can't be shared.)
func writeCodexKid(t testing.TB, thread, parent, agentPath string, busy bool) string {
	t.Helper()
	dir := filepath.Join(transcript.CodexHome(), "sessions", "2026", "11", "04")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ts := time.Now().Add(-3 * time.Minute).UTC().Format(time.RFC3339)
	lines := `{"timestamp":"` + ts + `","type":"session_meta","payload":{"id":"` + thread + `","cwd":"/w","timestamp":"` + ts + `","agent_path":"` + agentPath + `","source":{"subagent":{"thread_spawn":{"parent_thread_id":"` + parent + `","depth":1}}}}}` + "\n" +
		`{"timestamp":"` + ts + `","type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}` + "\n" +
		`{"timestamp":"` + ts + `","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"look at the gizmo"}]}}` + "\n"
	if !busy {
		lines += `{"timestamp":"` + ts + `","type":"event_msg","payload":{"type":"task_complete","turn_id":"t1"}}` + "\n"
	}
	path := filepath.Join(dir, "rollout-2026-11-04T10-00-00-"+thread+".jsonl")
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCodexSubagentsInThePreview(t *testing.T) {
	old, home := transcript.CodexHome, t.TempDir() // its own, so its rollouts reach no other test
	transcript.CodexHome = func() string { return home }
	t.Cleanup(func() { transcript.CodexHome = old; transcript.ResetCodexSubagents() })
	const parent = "0bbbbbbb-0000-7000-8000-000000000001"
	writeCodexKid(t, "0bbbbbbb-0000-7000-8000-00000000000a", parent, "/root/gizmo_audit", true)
	writeCodexKid(t, "0bbbbbbb-0000-7000-8000-00000000000b", parent, "/root/sprocket_sweep", true)
	writeCodexKid(t, "0bbbbbbb-0000-7000-8000-00000000000c", parent, "/root/done_already", false)
	quiet := writeCodexKid(t, "0bbbbbbb-0000-7000-8000-00000000000d", parent, "/root/long_build", true)
	then := time.Now().Add(-30 * time.Minute)
	os.Chtimes(quiet, then, then)
	transcript.ResetCodexSubagents()

	conv := transcript.Conversation{SessionID: parent, Kind: transcript.KindCodex, CodexBusy: true}
	m := initialModel(buildItems([]transcript.Conversation{conv}), "", nil)
	m.codexKids = previewKids([]transcript.Conversation{conv})
	m.width, m.height = 200, 40 // room for the summary's counts
	// A Codex parent in VS Code has no process ccs sees: its subagents count anyway.
	if n := m.runningSubagents(conv); n != 3 {
		t.Errorf("two writing and one quiet in its parent's open turn run: %d", n)
	}
	if s := strip2(m.headerSummary(conv, "", "")); !strings.Contains(s, "◆3") {
		t.Errorf("the summary counts them: %s", s)
	}
	lines := strip2(strings.Join(m.subagentLines(conv, 100), "\n"))
	for _, want := range []string{"Subagents:", "◆ gizmo_audit · 3m", "◆ sprocket_sweep · 3m", "◆ long_build · 3m", "1 finished"} {
		if !strings.Contains(lines, want) {
			t.Errorf("preview should show %q:\n%s", want, lines)
		}
	}
	if strings.Contains(lines, "done_already") || strings.Contains(lines, "ended with the session") {
		t.Errorf("a finished one is only counted, and none ends with a process:\n%s", lines)
	}
	// The parent's turn over: the quiet one is idle.
	conv.CodexBusy = false
	if n := m.runningSubagents(conv); n != 2 {
		t.Errorf("with its parent's turn ended a quiet subagent doesn't run: %d", n)
	}
	if lines := strip2(strings.Join(m.subagentLines(conv, 100), "\n")); !strings.Contains(lines, "1 idle · 1 finished") {
		t.Errorf("the quiet one counts as idle:\n%s", lines)
	}
}

func drawFixture(t testing.TB) (model, transcript.Conversation) {
	old, home := transcript.CodexHome, t.TempDir()
	transcript.CodexHome = func() string { return home }
	t.Cleanup(func() { transcript.CodexHome = old; transcript.ResetCodexSubagents() })
	c := transcript.Conversation{Kind: transcript.KindCodex, SessionID: "parent", CodexBusy: true}
	writeCodexKid(t, "0bbbbbbb-0000-7000-8000-00000000000a", c.SessionID, "/root/a", true)
	m := initialModel(buildItems([]transcript.Conversation{c}), "", nil)
	m.codexKids = previewKids([]transcript.Conversation{c})
	return m, c
}

func TestDrawSnapshot(t *testing.T) {
	m, c := drawFixture(t)
	want := strings.Join(codexSubagentLines(c, 100, transcript.CodexSubagentsOf(c)), "\n")
	if want == "" {
		t.Fatal("missing fixture")
	}
	transcript.ResetCodexSubagents()
	transcript.CodexHome = func() string { t.Fatal("drawing consulted rollout directory"); return "" }
	if m.runningSubagents(c) != 1 || strings.Join(m.subagentLines(c, 100), "\n") != want {
		t.Fatal("changed preview")
	}
}

func BenchmarkDrawSnapshot(b *testing.B) {
	m, c := drawFixture(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		transcript.ResetCodexSubagents()
		m.runningSubagents(c)
		m.subagentLines(c, 100)
	}
}
