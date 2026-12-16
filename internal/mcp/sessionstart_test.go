package mcp

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
)

// startFixture stubs the running sessions, the process tree and the
// transcripts for the SessionStart hook, with a clean parents file.
func startFixture(t *testing.T, live map[string]sessions.LiveSession, tree string, ppid int, transcripts map[string]string) {
	t.Helper()
	os.Remove(sessions.ParentsPath())
	oldSessions, oldTree, oldPPID, oldTranscript, oldWait, oldEntry := hookSessions, proc.PsTree, startPPID, startTranscript, startFileWait, startEntrypoint
	t.Cleanup(func() {
		hookSessions, proc.PsTree, startPPID, startTranscript, startFileWait, startEntrypoint = oldSessions, oldTree, oldPPID, oldTranscript, oldWait, oldEntry
		os.Remove(sessions.ParentsPath())
	})
	startEntrypoint = func() string { return "cli" }
	hookSessions = func() map[string]sessions.LiveSession { return live }
	proc.PsTree = func() (string, error) { return tree, nil }
	startPPID = func() int { return ppid }
	startTranscript = func(id string) string { return transcripts[id] }
	startFileWait = 0
}

func startHook(id, source string) {
	sessionStartHook(strings.NewReader(fmt.Sprintf(`{"hook_event_name":"SessionStart","session_id":%q,"source":%q}`, id, source)), time.Now())
}

func live(name string, pid int) sessions.LiveSession {
	return sessions.LiveSession{PID: pid, Stat: sessions.SessionStat{Name: name}}
}

// A claude run from another session's shell gets that session as its parent,
// from the process tree, as soon as it starts.
func TestSessionStartParentByAncestry(t *testing.T) {
	startFixture(t, map[string]sessions.LiveSession{"orch-id": live("orch", 100), "kid-id": live("kid", 200)},
		"300 200 sh -c ccs hook session-start\n200 150 claude --name kid\n150 100 zsh -c claude --name kid\n100 1 claude", 300, nil)
	startHook("kid-id", "startup")
	r := sessions.LoadParents().Parents["kid"]
	if r.Parent != "orch" || r.ParentID != "orch-id" || r.ChildID != "kid-id" || r.Source != "start" || r.Via != sessions.ViaProcess {
		t.Errorf("kid under orch, recorded at start by its process: %+v", r)
	}
	if !r.Launched() {
		t.Error("a session whose process runs under another's was launched by it")
	}
}

// A claude -p run from a session's Bash is a one-shot run, not a session it
// launched: no record, so its parent isn't made an orchestrator.
func TestSessionStartSkipsClaudeP(t *testing.T) {
	startFixture(t, map[string]sessions.LiveSession{"worker-id": live("worker", 100), "run-id": live("", 200)},
		"300 200 sh -c ccs hook session-start\n200 150 claude -p report\n150 100 zsh -c claude -p report\n100 1 claude", 300, nil)
	startEntrypoint = func() string { return "sdk-cli" }
	startHook("run-id", "startup")
	if f := sessions.LoadParents(); len(f.Parents) != 0 {
		t.Errorf("no record for a claude -p run: %+v", f.Parents)
	}
}

// launch_session records the parent by name before the tab opens and fills
// in the id once the session registers; when the hook runs first it fills
// the id in and keeps the launch's record, never one of its own.
func TestSessionStartFillsAPendingLaunch(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "lead.jsonl")
	line := fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"content":[{"type":"tool_use","name":"mcp__ccs__launch_session","input":{"name":"kid"}}]}}`,
		time.Now().UTC().Format(time.RFC3339))
	os.WriteFile(p, []byte(line+"\n"), 0o600)
	startFixture(t, map[string]sessions.LiveSession{"lead-id": live("lead", 100), "kid-id": live("kid", 200)},
		"300 200 sh\n200 1 claude", 300, map[string]string{"lead-id": p})
	sessions.SetParents([]sessions.ParentRec{{Child: "kid", Parent: "lead", ParentID: "lead-id"}})
	startHook("kid-id", "startup")
	r := sessions.LoadParents().Parents["kid"]
	if r.Parent != "lead" || r.ChildID != "kid-id" || r.Source != "" || !r.Launched() {
		t.Errorf("the launch's record, with the id filled in: %+v", r)
	}

	// A launch record from long ago is no pending launch: the hook works
	// the parent out afresh (here by the launch_session call).
	os.Remove(sessions.ParentsPath())
	sessions.SetParentsAt([]sessions.ParentRec{{Child: "kid", Parent: "old", ParentID: "old-id"}}, time.Now().Add(-time.Hour))
	startHook("kid-id", "startup")
	r = sessions.LoadParents().Parents["kid"]
	if r.Parent != "lead" || r.Source != "start" || r.Via != sessions.ViaLaunchSession || !r.Launched() {
		t.Errorf("found again, by the launch_session call: %+v", r)
	}
}

// One opened in a new tab (session-handoff's open-tab.sh) has no such
// ancestor: its parent is the running session whose transcript just ran the
// command naming it. An old command, or a resume, records nothing.
func TestSessionStartParentByTranscript(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, ago time.Duration, cmd string) string {
		p := filepath.Join(dir, name+".jsonl")
		line := fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":%q}}]}}`,
			time.Now().Add(-ago).UTC().Format(time.RFC3339), cmd)
		os.WriteFile(p, []byte(`{"type":"user","message":{"content":"hi"}}`+"\n"+line+"\n"), 0o600)
		return p
	}
	transcripts := map[string]string{
		"worker-id": write("worker", time.Minute, `${CLAUDE_SKILL_DIR}/open-tab.sh istiod-1-31-upgrade "$S/launch.sh" ~/x istiod-1-31-upgrade "$S/brief.md"`),
		"old-id":    write("old", time.Hour, `open-tab.sh istiod-1-31-upgrade launch.sh`),
		"other-id":  write("other", time.Minute, `open-tab.sh something-else launch.sh`),
	}
	running := map[string]sessions.LiveSession{
		"worker-id": live("istiod-upstream-bug-search", 100), "old-id": live("old", 101), "other-id": live("other", 102),
		"kid-id": live("istiod-1-31-upgrade", 200),
	}
	startFixture(t, running, "300 200 sh\n200 1 claude", 300, transcripts)

	startHook("kid-id", "resume")
	if _, ok := sessions.LoadParents().Parents["istiod-1-31-upgrade"]; ok {
		t.Fatal("a resume keeps the parent it has: nothing recorded")
	}
	startHook("kid-id", "startup")
	r := sessions.LoadParents().Parents["istiod-1-31-upgrade"]
	if r.Parent != "istiod-upstream-bug-search" || r.ParentID != "worker-id" || r.Source != "start" || r.Via != sessions.ViaCommand {
		t.Errorf("under the session that just ran open-tab.sh for it: %+v", r)
	}
	if r.Launched() {
		t.Error("a command naming it isn't a ccs launch: it doesn't make its parent an orchestrator")
	}
}

// ccs launch or launch_session records the parent itself; the hook never
// replaces that record.
func TestSessionStartLeavesALaunchRecord(t *testing.T) {
	startFixture(t, map[string]sessions.LiveSession{"orch-id": live("orch", 100), "kid-id": live("kid", 200)},
		"300 200 sh\n200 100 claude\n100 1 claude", 300, nil)
	sessions.SetParents([]sessions.ParentRec{{Child: "kid", ChildID: "kid-id", Parent: "launcher", ParentID: "l-id"}})
	startHook("kid-id", "startup")
	if r := sessions.LoadParents().Parents["kid"]; r.Parent != "launcher" {
		t.Errorf("ccs launch's record stays: %+v", r)
	}
}
