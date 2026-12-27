package sessions

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// realCallingSession is CallingSession before TestMain stubs it.
var realCallingSession = CallingSession

const (
	cxMain  = "01a282c2-e39d-7e50-b62d-2f0e62b465fc"
	cxSub   = "01a282c3-ba81-70c1-988b-3fb7d7ff762e"
	cxGuard = "01a282d5-21c5-72b2-a296-030576b3fca2"
)

// codexHomeFor gives the test a Codex folder of its own.
func codexHomeFor(t *testing.T) {
	t.Helper()
	old := transcript.CodexHome
	home := t.TempDir()
	transcript.CodexHome = func() string { return home }
	t.Cleanup(func() { transcript.CodexHome = old })
}

// codexRollout writes a rollout whose session_meta is meta, started at
// stamp (rollouts sort by name, newest first), written at mod.
func codexRollout(t *testing.T, stamp string, meta map[string]any, mod time.Time) {
	t.Helper()
	dir := filepath.Join(transcript.CodexHome(), "sessions", "2026", "12", "17")
	os.MkdirAll(dir, 0o700)
	b, _ := json.Marshal(map[string]any{"type": "session_meta", "payload": meta})
	path := filepath.Join(dir, "rollout-2026-12-17T"+stamp+"-"+meta["id"].(string)+".jsonl")
	if err := os.WriteFile(path, append(b, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(path, mod, mod)
}

// launchedWithSubagents writes, for a session ccs launched as name, its
// main thread and two threads Codex started inside it later, as codex-cli
// 0.177 writes them: a multi-agent v2 subagent and the approvals reviewer.
// Both inherit the main thread's cwd and workspace roots.
func launchedWithSubagents(t *testing.T, name string, now time.Time) {
	t.Helper()
	roots := []string{"/w", filepath.Join(state.LaunchDir(), name), filepath.Dir(state.SettingsPath)}
	codexRollout(t, "06-48-00", map[string]any{"id": cxMain, "timestamp": now.Add(-time.Minute), "session_id": cxMain, "cwd": "/w", "runtime_workspace_roots": roots, "source": "cli", "thread_source": "user"}, now.Add(-time.Minute))
	codexRollout(t, "06-49-55", map[string]any{"id": cxSub, "session_id": cxMain, "parent_thread_id": cxMain, "cwd": "/w", "runtime_workspace_roots": roots, "thread_source": "subagent",
		"source": map[string]any{"subagent": map[string]any{"thread_spawn": map[string]any{"parent_thread_id": cxMain, "depth": 1, "agent_path": "/root/release"}}}}, now)
	codexRollout(t, "06-50-10", map[string]any{"id": cxGuard, "session_id": cxMain, "parent_thread_id": cxMain, "cwd": "/w", "runtime_workspace_roots": roots, "thread_source": "guardian_review",
		"source": map[string]any{"subagent": map[string]any{"other": "guardian"}}}, now)
}

// Bug: ccs recorded a multi-agent v2 subagent's thread as the session's
// (the newest rollout with its launch folder), which Codex then refused to
// resume, and the list's session flipped between threads, so ccs watch
// wrote session_ended and session_started for a session still running.
func TestCodexThreadIsNeverASubagents(t *testing.T) {
	codexHomeFor(t)
	now := time.Now()
	launchedWithSubagents(t, "platform-backlog-orchestrator", now)
	if got := CodexThreadFor("platform-backlog-orchestrator"); got != cxMain {
		t.Errorf("the launch's own thread, not a newer one spawned inside it: %s", got)
	}
	tui := []string{"-s", "workspace-write", "--add-dir", filepath.Join(state.LaunchDir(), "platform-backlog-orchestrator")}
	if got := codexThreadOf(tui, transcript.CodexRollouts(), now.Add(-time.Hour), 4242); got != cxMain {
		t.Errorf("the TUI's thread: %s", got)
	}
	if got := CodexName(cxSub); got == "platform-backlog-orchestrator" {
		t.Error("a subagent doesn't go by its parent's launch name")
	}

	// A TUI found by its folder: the newest rollout there that is a
	// session of its own.
	codexCwds.set(codexProc{4243, now.Add(-time.Hour)}, "/w")
	t.Cleanup(func() { codexCwds.forgetBut(nil, nil) })
	if got := codexThreadOf(nil, transcript.CodexRollouts(), now.Add(-time.Hour), 4243); got != cxMain {
		t.Errorf("by folder: %s", got)
	}
}

// Bug: codex resume refuses --add-dir ("Cannot confirm --add-dir in the
// current workspace before resuming"), so ccs launch --resume of a Codex
// thread died at once. A resume makes the same folders writable through
// writable_roots, which ccs still reads back to find the session.
func TestCodexResumeLaunchHasNoAddDir(t *testing.T) {
	dir := filepath.Join(state.LaunchDir(), "coverage-orchestrator")
	resume := launchScript(LaunchOpts{Name: "coverage-orchestrator", Codex: true, Resume: cxMain, Cwd: "/w"}, "/bin/codex", dir)
	if strings.Contains(resume, "--add-dir") {
		t.Errorf("codex resume refuses --add-dir:\n%s", resume)
	}
	if !strings.Contains(resume, "resume '"+cxMain+"'") {
		t.Errorf("resumes the thread:\n%s", resume)
	}
	want := transcript.CodexWritableRoots([]string{dir, filepath.Dir(state.SettingsPath)})
	if !strings.Contains(resume, proc.ShellQuote(want)) {
		t.Errorf("the launch and state folders as writable_roots (%s):\n%s", want, resume)
	}
	fresh := launchScript(LaunchOpts{Name: "coverage-orchestrator", Codex: true, Cwd: "/w"}, "/bin/codex", dir)
	if !strings.Contains(fresh, "--add-dir "+proc.ShellQuote(dir)) {
		t.Errorf("a new thread still gets --add-dir, which Codex records as its roots:\n%s", fresh)
	}

	// The resumed process is still the launch's, and still that name's.
	argv := append([]string{"/bin/codex", "resume", cxMain}, transcript.CodexResumeSandboxArgs(dir)...)
	if !runsLaunch(argv, filepath.Join(dir, "launch.sh")) {
		t.Error("runsLaunch reads writable_roots")
	}
	oldPS := proc.PsAll
	t.Cleanup(func() { proc.PsAll = oldPS })
	proc.PsAll = func() (string, error) {
		return "  101 ttys001 " + strings.Join(argv, " ") + "\n", nil // ps shows arguments unquoted
	}
	if pids, _ := Named("coverage-orchestrator"); len(pids) != 1 || pids[0] != 101 {
		t.Errorf("Named finds a resumed codex by its writable_roots: %v", pids)
	}
	if pids, _ := Named("coverage"); len(pids) != 0 {
		t.Errorf("only the whole folder name counts: %v", pids)
	}
}

// Bug: Codex starts its MCP servers without CODEX_THREAD_ID, so ccs mcp
// called from a Codex session couldn't tell who called (list tools said
// "couldn't tell which session is calling", then refused session=<own
// name>). The codex TUI is the MCP server's parent.
func TestCallingSessionFindsACodexAncestor(t *testing.T) {
	codexHomeFor(t)
	launchedWithSubagents(t, "coverage-orchestrator", time.Now())
	senderTest(t, fmt.Sprintf("%d %d x\n%d 700 x\n700 1 codex", os.Getpid(), os.Getppid(), os.Getppid()),
		map[string]LiveSession{cxMain: {PID: 700, Codex: true}})
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "")
	c, ok := realCallingSession()
	if !ok || c.ID != cxMain || c.Kind != transcript.KindCodex || c.Name != "coverage-orchestrator" {
		t.Fatalf("the codex TUI above the MCP server, by its launch name: %+v %v", c, ok)
	}

	// An unverified pid may be recycled.
	senderTest(t, fmt.Sprintf("%d 700 x\n700 1 codex", os.Getppid()), map[string]LiveSession{cxMain: {PID: 700, Codex: true, Unverified: true}})
	if c, ok := realCallingSession(); ok {
		t.Errorf("unverified: %+v", c)
	}
}

// Bug: adopt_session refused a Codex session as the parent ("no running
// session named ..."), since a Codex session has no session file name.
func TestAdoptUnderACodexSession(t *testing.T) {
	newHandoverFixture(t)
	codexHomeFor(t)
	launchedWithSubagents(t, "ci-speed-orchestrator", time.Now())
	old := LiveCodexSessions
	LiveCodexSessions = func() map[string]LiveSession { return map[string]LiveSession{cxMain: {PID: 987660, Codex: true}} }
	t.Cleanup(func() { LiveCodexSessions = old })
	if _, err := Adopt("worker", "ci-speed-orchestrator"); err != nil {
		t.Fatal(err)
	}
	if rec := LoadParents().Parents["worker"]; rec.Parent != "ci-speed-orchestrator" || rec.ParentID != cxMain || rec.ParentKind != transcript.KindCodex {
		t.Fatalf("record: %+v", rec)
	}
}

// Bug: a Codex session resumed by hand (plain codex resume, no launch
// folder on its command line) lost its claims within a minute: CodexLive
// looked only for the launch folder. A running TUI on the thread is live.
func TestCodexLiveCountsATUIOnTheThread(t *testing.T) {
	codexHomeFor(t)
	launchedWithSubagents(t, "magento-shipping-tax-history", time.Now().Add(-48*time.Hour))
	oldPS, oldLive := proc.PsAll, LiveCodexSessions
	t.Cleanup(func() { proc.PsAll, LiveCodexSessions = oldPS, oldLive })
	proc.PsAll = func() (string, error) { return "  101 ttys001 codex resume " + cxMain + "\n", nil }
	LiveCodexSessions = func() map[string]LiveSession { return nil }
	if CodexLive(cxMain) {
		t.Fatal("no TUI on it, no launch folder, quiet for two days: not live")
	}
	LiveCodexSessions = func() map[string]LiveSession { return map[string]LiveSession{cxMain: {PID: 101, Codex: true}} }
	if !CodexLive(cxMain) {
		t.Error("a codex TUI resumed by hand on the thread is live")
	}
}

// restart_session refused every Codex session. Now an idle Codex TUI (one
// resumed by hand included: no launch folder on its command line) is
// stopped and its own thread resumed through the launcher as Codex; one
// mid-turn is refused unless forced, and one restarting itself is refused.
func TestRestartACodexSession(t *testing.T) {
	r := newRestartFixture(t)
	os.Remove(filepath.Join(GetSessionsDir(), fmt.Sprintf("%d.json", r.pid))) // Codex writes no session file
	codexHomeFor(t)
	launchedWithSubagents(t, "worker", time.Now())
	status := "busy"
	old := LiveCodexSessions
	LiveCodexSessions = func() map[string]LiveSession {
		return map[string]LiveSession{cxMain: {PID: r.pid, Codex: true, Stat: SessionStat{Status: status}}}
	}
	t.Cleanup(func() { LiveCodexSessions = old })

	if _, err := RestartSession(RestartOpts{Name: "worker"}); err == nil || !strings.Contains(err.Error(), "mid-turn") || r.signalled != 0 {
		t.Fatalf("busy: refused, nothing stopped: %v (%d stops)", err, r.signalled)
	}
	IsCaller = func(int) bool { return true }
	if _, err := RestartSession(RestartOpts{Name: "worker"}); err == nil || !strings.Contains(err.Error(), "can't restart itself") || len(r.spawned) != 0 {
		t.Fatalf("itself: refused: %v", err)
	}
	IsCaller = func(int) bool { return false }
	if _, err := RestartSession(RestartOpts{Name: "worker", Account: "2"}); err == nil || r.signalled != 0 {
		t.Fatalf("--account is cswap's, refused for Codex: %v", err)
	}

	status = "idle"
	if _, err := RestartSession(RestartOpts{Name: "worker"}); err != nil {
		t.Fatal(err)
	}
	if r.signalled != 1 || len(r.launches) != 1 {
		t.Fatalf("stopped then resumed once: %d stops, %d launches", r.signalled, len(r.launches))
	}
	if o := r.launches[0]; !o.Codex || o.Resume != cxMain || o.Cwd != "/w" || o.Name != "worker" || o.Account != "" {
		t.Errorf("resumes its own thread with codex, in its folder: %+v", o)
	}
}

// Bug: a Codex session running ccs prs or ccs claims inside Codex's sandbox,
// where ps is refused, found no process for any launched Codex session and
// so pruned every Codex claim, though they all ran. No process counts only
// when the process list was read; otherwise the transcript's age decides.
func TestCodexLiveWhenPsIsRefused(t *testing.T) {
	codexHomeFor(t)
	launchedWithSubagents(t, "coverage-orchestrator", time.Now())
	oldLive, oldPS := LiveCodexSessions, proc.PsAll
	t.Cleanup(func() { LiveCodexSessions, proc.PsAll = oldLive, oldPS })
	LiveCodexSessions = func() map[string]LiveSession { return nil } // what the sandbox sees

	proc.PsAll = func() (string, error) { return "", errors.New("fork/exec /bin/ps: operation not permitted") }
	if !CodexLive(cxMain) {
		t.Error("ps refused: a thread written a minute ago is live")
	}
	proc.PsAll = func() (string, error) { return "  1 ?? /sbin/launchd\n", nil }
	if CodexLive(cxMain) {
		t.Error("ps read, and no codex runs it: not live")
	}
}

// The launcher passes config.toml's approvals reviewer quoted, so zsh hands
// Codex the TOML string whole on a new thread and a resume alike.
func TestLaunchScriptPassesTheCodexReviewer(t *testing.T) {
	codexHomeFor(t)
	if err := os.WriteFile(filepath.Join(transcript.CodexHome(), "config.toml"), []byte("approvals_reviewer = \"auto_review\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, o := range []LaunchOpts{{Name: "w", Codex: true, Cwd: "/w"}, {Name: "w", Codex: true, Cwd: "/w", Resume: cxMain}} {
		if s := launchScript(o, "/bin/codex", t.TempDir()); !strings.Contains(s, ` -c 'approvals_reviewer="auto_review"' `) {
			t.Errorf("resume %q: the reviewer, quoted:\n%s", o.Resume, s)
		}
	}
}

func TestParsedChildrenDoNotInheritLaunchName(t *testing.T) {
	codexHomeFor(t)
	launchedWithSubagents(t, "tower", time.Now())
	for _, path := range transcript.CodexRollouts() {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		_, err = fmt.Fprintln(f, `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}}`)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		c, err := transcript.ParseCodexFile(path, time.Time{}, 0)
		if strings.HasSuffix(path, cxGuard+".jsonl") {
			if err != nil || c != nil {
				t.Fatalf("expected hidden Guardian classifier, got %v, %v", c, err)
			}
			continue
		}
		if err != nil || c == nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		if c.SessionID == cxMain {
			if c.Title != "tower" {
				t.Errorf("main title %q", c.Title)
			}
		} else if c.Title == "tower" || !c.Spawned || c.ParentID != cxMain {
			t.Errorf("child %s inherited title or lost parent", c.SessionID)
		}
	}
}

func TestCodexLaunchWaitsForItsOwnRollout(t *testing.T) {
	sessionsFixture(t)
	stubLaunch(t)
	codexHomeFor(t)
	oldPS, oldArgs, oldTTY, oldSleep := proc.PsAll, proc.Argv, proc.TTYOf, Sleep
	t.Cleanup(func() { proc.PsAll, proc.Argv, proc.TTYOf, Sleep = oldPS, oldArgs, oldTTY, oldSleep })
	dir := filepath.Join(state.LaunchDir(), "worker")
	now := time.Now()
	launchedWithSubagents(t, "worker", now)
	var args []string
	proc.Argv = func(int) ([]string, error) { return args, nil }
	proc.TTYOf = func(int) string { return "/dev/ttys042" }
	proc.PsAll = func() (string, error) {
		if args == nil {
			return "", nil
		}
		return "42 ttys042 " + strings.Join(args, " "), nil
	}
	OpenLaunchTab = func(script string) (string, error) {
		markers, _ := filepath.Glob(filepath.Join(state.LaunchDir(), ".codex-*"))
		data, _ := os.ReadFile(script)
		if len(markers) != 1 || !strings.Contains(string(data), markers[0]) {
			t.Fatal("missing launch marker")
		}
		args = []string{"/bin/codex", "--add-dir", dir, "--add-dir", markers[0]}
		return "/dev/ttys042", nil
	}
	const fresh = "11111111-1111-1111-1111-111111111111"
	Sleep = func(time.Duration) {
		if got := codexThreadOf(args[1:], transcript.CodexRollouts(), now, 42); got != "" {
			t.Fatalf("premature identity %s", got)
		}
		codexRollout(t, "07-00-00", map[string]any{"id": fresh, "runtime_workspace_roots": []string{dir, args[4]}}, time.Now())
	}
	l, err := LaunchSession(LaunchOpts{Name: "worker", Codex: true, Brief: "work", Cwd: t.TempDir()})
	if err != nil || l.thread != fresh {
		t.Fatalf("launch %+v: %v", l, err)
	}
	if got := launchedCodex(LaunchOpts{Name: "worker", codexMarker: args[4]}, "/dev/other", 42); got != "" {
		t.Fatal("accepted wrong terminal")
	}
}

func TestCodexExecNeverDisplacesInteractiveThread(t *testing.T) {
	codexHomeFor(t)
	now := time.Now()
	start := now.Add(-time.Hour)
	const name = "interactive"
	root := filepath.Join(state.LaunchDir(), name)
	write := func(stamp, id, source string, mod time.Time) {
		codexRollout(t, stamp, map[string]any{"id": id, "timestamp": mod, "cwd": "/w", "runtime_workspace_roots": []string{"/w", root}, "source": source}, mod)
	}
	write("06-50-10", cxSub, "exec", now)
	codexCwds.set(codexProc{5243, start}, "/w")
	t.Cleanup(func() { codexCwds.forgetBut(nil, nil) })
	check := func(want string) {
		t.Helper()
		files := transcript.CodexRollouts()
		if got := CodexThreadFor(name); got != want {
			t.Errorf("launch history got %q, want %q", got, want)
		}
		for _, args := range [][]string{nil, {"--add-dir", root}} {
			if got := codexThreadOf(args, files, start, 5243); got != want {
				t.Errorf("inferred tab for %q got %q, want %q", args, got, want)
			}
		}
	}
	check("")
	write("06-48-00", cxMain, "cli", now.Add(-time.Minute))
	check(cxMain)
	if got := CodexName(cxSub); got == name {
		t.Error("the exec inherited the tab name")
	}
	if got := codexThreadOf([]string{"resume", cxSub}, nil, start, 5243); got != cxSub {
		t.Error("an explicit resume still identifies its own thread")
	}
}

func TestCodexForkKeepsSourceTab(t *testing.T) {
	codexHomeFor(t)
	oldPS, oldArgv, oldStart, oldCwd := proc.PsAll, proc.Argv, proc.ProcessStartTimes, transcript.CodexProcCwd
	clearCache := func() { CodexLiveCache.Lock(); CodexLiveCache.Out = nil; CodexLiveCache.Unlock() }
	t.Cleanup(func() {
		proc.PsAll, proc.Argv, proc.ProcessStartTimes, transcript.CodexProcCwd = oldPS, oldArgv, oldStart, oldCwd
		clearCache()
		codexCwds.forgetBut(nil, nil)
	})
	proc.PsAll = func() (string, error) {
		return "100 ttys001 codex resume " + cxMain + "\n101 ttys002 codex fork " + cxMain + "\n", nil
	}
	proc.Argv = func(pid int) ([]string, error) {
		if pid == 100 {
			return []string{"codex", "resume", cxMain}, nil
		}
		return []string{"codex", "fork", cxMain}, nil
	}
	start := time.Now().Add(-time.Minute)
	proc.ProcessStartTimes = func(map[string]int) map[int]time.Time {
		return map[int]time.Time{100: start.Add(-time.Hour), 101: start}
	}
	transcript.CodexProcCwd = func(int) string { return "/w" }
	write := func(id, stamp string, created, updated time.Duration) {
		codexRollout(t, stamp, map[string]any{"id": id, "cwd": "/w", "source": "cli", "timestamp": start.Add(created)}, start.Add(updated))
	}
	check := func(want string) {
		t.Helper()
		clearCache()
		live := CodexLiveSessions()
		if live[cxMain].PID != 100 || len(live[cxMain].Copies) != 0 {
			t.Errorf("fork attached to source: %+v", live[cxMain])
		}
		if want == "" && len(live) != 1 || want != "" && (len(live) != 2 || live[want].PID != 101) {
			t.Errorf("expected fork %q, live=%+v", want, live)
		}
	}
	write(cxMain, "06-48-00", -time.Hour, 6*time.Second)
	check("") // the fork has not created its own thread yet
	write(cxSub, "07-00-00", time.Second, 2*time.Second)
	check(cxSub)
	const other = "01a282d5-21c5-72b2-a296-030576b3ffff"
	write(other, "06-49-00", -time.Hour, 7*time.Second)
	check(cxSub) // another old session writes late
	write(cxGuard, "07-00-10", 3*time.Second, 8*time.Second)
	check("") // two possible new threads in the same folder
}

func TestCodexTabScanSharesOnlyThisListing(t *testing.T) {
	codexHomeFor(t)
	now := time.Now()
	dir := filepath.Join(state.LaunchDir(), "shared")
	args := []string{"--add-dir", dir}
	write := func(id, stamp string) {
		codexRollout(t, stamp, map[string]any{"id": id, "cwd": "/w", "timestamp": now, "runtime_workspace_roots": []string{dir}, "source": "cli"}, now)
	}
	write(cxMain, "06-48-00")
	s := codexTabScan{paths: transcript.CodexRollouts()}
	if got := s.threadOf([]string{"resume", cxMain}, now, 124); got != cxMain || len(s.files) != 0 {
		t.Fatalf("explicit resume scanned unrelated files: %s", got)
	}
	if got := s.threadOf(args, now.Add(time.Minute), 125); got != "" || s.files[0].meta != nil {
		t.Fatalf("scanned an earlier launch: %s", got)
	}
	if got := s.threadOf(args, now.Add(-time.Minute), 126); got != cxMain {
		t.Fatalf("older tab could not see its own launch: %s", got)
	}
	before := s.files[0].meta
	if got := s.threadOf(args, now.Add(-time.Minute), 127); got != cxMain || before == nil || s.files[0].meta != before {
		t.Fatal("another tab should use the same metadata")
	}
	write(cxGuard, "06-49-00")
	fresh := codexTabScan{paths: transcript.CodexRollouts()}
	if got := fresh.threadOf(args, now.Add(-time.Minute), 126); got != "" {
		t.Fatalf("matched %q after a second possible launch", got)
	}
}

func TestCodexTabScanStatusPath(t *testing.T) {
	codexHomeFor(t)
	now := time.Now()
	for _, stamp := range []string{"06-48-00", "06-53-00"} {
		codexRollout(t, stamp, map[string]any{"id": cxMain}, now)
	}
	s := codexTabScan{paths: transcript.CodexRollouts()}
	for _, id := range []string{cxMain, cxSub, "", "invalid"} {
		if got, want := s.path(id), transcript.CodexRollout(id); got != want {
			t.Fatalf("got %s for %s, want %s", got, id, want)
		}
	}
	s.paths = []string{"rollout-" + cxMain + ".jsonl"}
	if s.path(cxMain) != "" {
		t.Fatal("accepted a name with no timestamp separator")
	}
}
