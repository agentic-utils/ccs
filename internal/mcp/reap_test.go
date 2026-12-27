package mcp

import (
	"encoding/json"
	"errors"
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

// stubReap stubs everything the reap rule and its close read, with a
// made-up orchestrator ("orch", id-orch), nothing pinned and no thread
// claims; closes are recorded.
func stubReap(t *testing.T) (closed *[]string) {
	t.Helper()
	oldDelay := reapDelayPath
	dir := t.TempDir()
	reapDelayPath = func() string { return filepath.Join(dir, "delays.json") }
	t.Cleanup(func() { reapDelayPath = oldDelay })
	oldTop, oldPin, oldThreads, oldClose, oldMates := reportTopID, pinnedSessions, threadClaims, reapClose, teammateProcs
	teammateProcs = func() map[string]int { return map[string]int{} }
	reapMu.Lock()
	reapBusy, reapFailed, reapParents = map[string]bool{}, map[string]time.Time{}, map[string]bool{}
	reapMu.Unlock()
	var got []string
	reportTopID = func() (string, string) { return "id-orch", "orch" }
	pinnedSessions = func() map[string]bool { return map[string]bool{} }
	threadClaims = func(string) []string { return nil }
	reapClose = func(name, id, why string) (string, error) {
		got = append(got, name)
		if !strings.Contains(why, "idle") {
			t.Errorf("the notice says why: %s", why)
		}
		return "closed " + name + "\nhanded over to lead", nil
	}
	t.Cleanup(func() {
		DrainReaps()
		reportTopID, pinnedSessions, threadClaims, reapClose, teammateProcs = oldTop, oldPin, oldThreads, oldClose, oldMates
	})
	return &got
}

// idleRow is a Claude Code session under lead, idle 20 minutes with
// nothing open: one the reaper may close.
func idleRow(name string) TriageRow {
	return TriageRow{Name: name, Session: "id-" + name, Kind: "claude", Parent: "lead", Bucket: BucketIdle,
		Idle: "20m", IdleSeconds: 1200, IdleSince: time.Now().Add(-20 * time.Minute).UTC().Format(time.RFC3339)}
}

func TestReapWhenEveryConditionHolds(t *testing.T) {
	stubReap(t)
	for _, b := range []string{BucketIdle, BucketStalled, BucketDone} {
		r := idleRow("w")
		r.Bucket = b
		if why := reapBlock(r, newReapContext([]TriageRow{r}), 10*time.Minute); why != "" {
			t.Errorf("%s: reapable, got %q", b, why)
		}
	}
}

func TestReapWaitsForCodexParentTurn(t *testing.T) {
	closed := stubReap(t)
	t.Cleanup(func() { os.Remove(github.PREventsPath()) })
	now := time.Now()
	lead := TriageRow{Name: "lead", Session: "id-lead", Kind: "codex", Status: "busy", Bucket: BucketWorking}
	child := idleRow("worker")
	codex := idleRow("coder")
	codex.Kind, codex.Status, codex.PID = "codex", "idle", 101
	rows := []TriageRow{child, codex, lead}
	markReapable(rows, DefaultReapAfter)
	for _, r := range rows[:2] {
		if r.Reapable == nil || *r.Reapable || !strings.Contains(r.ReapBlockedBy, "Codex parent") {
			t.Errorf("expected %s to wait for its parent, got %q", r.Name, r.ReapBlockedBy)
		}
	}
	// Only test the scheduling with the stubbed closer. A deferral must
	// never enter the one-hour failed-close backoff.
	started := reapIdle([]TriageRow{child, lead}, DefaultReapAfter, now)
	DrainReaps()
	if len(started) != 0 || len(*closed) != 0 {
		t.Fatalf("opened a handover while the parent was busy: %v", started)
	}
	lead.Status, lead.Bucket = "idle", BucketIdle
	started = reapIdle([]TriageRow{child, lead}, DefaultReapAfter, now.Add(time.Minute))
	DrainReaps()
	if len(started) != 1 || started[0] != child.Name || len(*closed) != 1 {
		t.Fatalf("next pass missed the worker: %v, closed %v", started, *closed)
	}
}

func TestReapOneHandoverAtATimePerCodexParent(t *testing.T) {
	stubReap(t)
	t.Cleanup(func() { os.Remove(github.PREventsPath()) })
	wait := make(chan struct{})
	reapClose = func(name, id, why string) (string, error) {
		<-wait
		if name == "a" {
			return "", errors.New("receipt pending")
		}
		return "closed " + name, nil
	}
	lead := TriageRow{Name: "lead", Session: "id-lead", Kind: "codex", Status: "idle", Bucket: BucketIdle}
	other := TriageRow{Name: "other", Session: "id-other", Kind: "codex", Status: "idle", Bucket: BucketIdle}
	a, b, c := idleRow("a"), idleRow("b"), idleRow("c")
	c.Parent = other.Name
	now := time.Now()
	first := reapIdle([]TriageRow{a, b, c, lead, other}, DefaultReapAfter, now)
	overlap := reapIdle([]TriageRow{idleRow("d"), lead}, DefaultReapAfter, now.Add(time.Second))
	close(wait)
	DrainReaps()
	if strings.Join(first, ",") != "a,c" || len(overlap) > 0 {
		t.Fatalf("expected one handover per Codex parent while closes are pending, got %v then %v", first, overlap)
	}
	// Failure holds only that child. A sibling may use the next idle scan.
	next := reapIdle([]TriageRow{a, b, lead}, DefaultReapAfter, now.Add(2*time.Second))
	DrainReaps()
	if len(next) != 1 || next[0] != "b" {
		t.Fatalf("expected the deferred sibling next, got %v", next)
	}
}

func TestReapDoesNotWaitForOtherBusySessions(t *testing.T) {
	stubReap(t)
	rows := []TriageRow{idleRow("worker"), {Name: "lead", Kind: "claude", Status: "busy"},
		{Name: "different", Kind: "codex", Status: "busy"}}
	markReapable(rows, DefaultReapAfter)
	if r := rows[0]; r.Reapable == nil || !*r.Reapable {
		t.Errorf("worker unexpectedly blocked: %s", r.ReapBlockedBy)
	}
}

// One test per condition: each alone keeps it running.
func TestReapBlockedByEachCondition(t *testing.T) {
	stubReap(t)
	pinned := false
	threads := false
	pinnedSessions = func() map[string]bool { return map[string]bool{"id-w": pinned} }
	threadClaims = func(id string) []string {
		if threads && id == "id-w" {
			return []string{"slack:C123/1700000000.000100"}
		}
		return nil
	}
	for _, c := range []struct {
		name string
		edit func(r *TriageRow, rows *[]TriageRow)
		want string
	}{
		{"open todos", func(r *TriageRow, _ *[]TriageRow) { r.TodosOpen = 2 }, "idle with 2 open todos"},
		{"idle too short", func(r *TriageRow, _ *[]TriageRow) { r.IdleSeconds, r.Idle = 300, "5m" }, "under 10m"},
		{"open PR", func(r *TriageRow, _ *[]TriageRow) {
			r.OpenPRs = []TriagePR{{PR: "https://github.com/o/r/pull/1", Group: "waiting"}}
		}, "1 open PR"},
		{"Slack thread", func(*TriageRow, *[]TriageRow) { threads = true }, "1 Slack thread (slack:C123/1700000000.000100)"},
		{"background task", func(r *TriageRow, _ *[]TriageRow) { r.Tasks = 1 }, "background tasks"},
		{"subagent", func(r *TriageRow, _ *[]TriageRow) { r.Subagents = 1 }, "subagents"},
		{"wake-up", func(r *TriageRow, _ *[]TriageRow) { r.Schedules = 1 }, "wake-ups"},
		{"waiting on the user", func(r *TriageRow, _ *[]TriageRow) { r.Bucket = BucketWaitingOnUser }, "waiting on user"},
		{"working", func(r *TriageRow, _ *[]TriageRow) { r.Bucket = BucketWorking }, "working"},
		{"waiting on external", func(r *TriageRow, _ *[]TriageRow) { r.Bucket = BucketWaitingOnExternal }, "waiting on external"},
		{"running child", func(_ *TriageRow, rows *[]TriageRow) {
			kid := idleRow("kid")
			kid.Parent = "w"
			*rows = append(*rows, kid)
		}, "1 running child"},
		{"no parent", func(r *TriageRow, _ *[]TriageRow) { r.Parent = "" }, "no parent"},
		{"a turn gone quiet", func(r *TriageRow, _ *[]TriageRow) { r.Status, r.Bucket = "busy", BucketStalled }, "mid-turn"},
		{"a shell in the background", func(r *TriageRow, _ *[]TriageRow) { r.Status = "shell" }, "shell running in the background"},
		{"the orchestrator by id", func(r *TriageRow, _ *[]TriageRow) { r.Session = "id-orch" }, "orchestrator"},
		{"the orchestrator by name", func(r *TriageRow, _ *[]TriageRow) { r.Name = "orch" }, "orchestrator"},
		{"pinned", func(*TriageRow, *[]TriageRow) { pinned = true }, "pinned"},
		{"Codex", func(r *TriageRow, _ *[]TriageRow) { r.Kind = "codex" }, "Codex needs"},
		{"agy", func(r *TriageRow, _ *[]TriageRow) { r.Kind = "agy" }, "agy sessions are never"},
	} {
		t.Run(c.name, func(t *testing.T) {
			pinned, threads = false, false
			r := idleRow("w")
			rows := []TriageRow{}
			c.edit(&r, &rows)
			rows = append(rows, r)
			why := reapBlock(r, newReapContext(rows), 10*time.Minute)
			if !strings.Contains(why, c.want) {
				t.Errorf("blocked by %q, got %q", c.want, why)
			}
			closed := stubReap(t)
			pinnedSessions = func() map[string]bool { return map[string]bool{"id-w": pinned} }
			threadClaims = func(id string) []string {
				if threads && id == "id-w" {
					return []string{"slack:C123/1700000000.000100"}
				}
				return nil
			}
			reapIdle(rows, 10*time.Minute, time.Now())
			DrainReaps()
			for _, n := range *closed {
				if n == "w" {
					t.Error("never closed")
				}
			}
		})
	}
}

// reapIdle closes what the rule allows, in the background, once, and
// writes session_reaped with the outcome; a failed close is left alone.
func TestReapIdleClosesAndWritesAnEvent(t *testing.T) {
	closed := stubReap(t)
	os.Remove(github.PREventsPath())
	t.Cleanup(func() { os.Remove(github.PREventsPath()) })
	rows := []TriageRow{idleRow("w"), func() TriageRow { r := idleRow("busy"); r.TodosOpen = 1; return r }()}
	if started := reapIdle(rows, 10*time.Minute, time.Now()); len(started) != 1 || started[0] != "w" {
		t.Fatalf("started on w only: %v", started)
	}
	DrainReaps()
	if len(*closed) != 1 || (*closed)[0] != "w" {
		t.Fatalf("closed w: %v", *closed)
	}
	data, _ := os.ReadFile(github.PREventsPath())
	var ev SessionEvent
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(data))), &ev); err != nil {
		t.Fatalf("one event: %v %s", err, data)
	}
	if ev.Event != "session_reaped" || ev.Session != "w" || ev.Parent != "lead" || ev.Outcome != "closed w" || ev.Kind != "claude" {
		t.Errorf("session_reaped: %+v", ev)
	}

	// A close that fails (open todos turned up in its turn) isn't retried
	// at once, and its event carries the error.
	os.Remove(github.PREventsPath())
	reapClose = func(name, _, _ string) (string, error) {
		*closed = append(*closed, name)
		return "", errors.New("not closed: w still has 1 open todo(s)")
	}
	reapIdle(rows, 10*time.Minute, time.Now())
	DrainReaps()
	reapIdle(rows, 10*time.Minute, time.Now())
	DrainReaps()
	if len(*closed) != 2 {
		t.Errorf("tried once more, then left alone: %v", *closed)
	}
	data, _ = os.ReadFile(github.PREventsPath())
	if !strings.Contains(string(data), `"event":"session_reap_failed"`) || !strings.Contains(string(data), `"error":"not closed: w still has 1 open todo(s)"`) {
		t.Errorf("a failed close is session_reap_failed with its error: %s", data)
	}
	if strings.Contains(string(data), `"session_reaped"`) {
		t.Errorf("session_reaped only once a close really happened: %s", data)
	}
}

// Triage marks idle rows: reapable, or why not, and one with open todos
// says so in its reason. Busy rows get no mark.
func TestTriageMarksReapable(t *testing.T) {
	stubReap(t)
	todo := idleRow("todo")
	todo.TodosOpen, todo.Reason = 3, "idle 20m, nothing pending"
	busy := idleRow("busy")
	busy.Bucket = BucketWorking
	rows := []TriageRow{idleRow("w"), todo, busy}
	markReapable(rows, 10*time.Minute)
	if r := rows[0]; r.Reapable == nil || !*r.Reapable || r.ReapBlockedBy != "" {
		t.Errorf("w is reapable: %+v", r)
	}
	if r := rows[1]; r.Reapable == nil || *r.Reapable || r.ReapBlockedBy != "idle with 3 open todos" || !strings.Contains(r.Reason, "idle with 3 open todos, so it won't be closed automatically") {
		t.Errorf("todo isn't, and says why: %+v", r)
	}
	if rows[2].Reapable != nil {
		t.Errorf("a working session gets no mark: %+v", rows[2])
	}
	if text := triageText(rows); !strings.Contains(text, "idle with 3 open todos") {
		t.Errorf("the text shows it: %s", text)
	}
}

// A sub-orchestrator is never reaped: one that has launched sessions, even
// ones all closed now, or one whose name says it is an orchestrator.
func TestReapNeverClosesASubOrchestrator(t *testing.T) {
	stubReap(t)
	os.Remove(sessions.ParentsPath())
	t.Cleanup(func() { os.Remove(sessions.ParentsPath()) })
	if err := sessions.SetParents([]sessions.ParentRec{{Child: "long-closed", ChildID: "id-long-closed", Parent: "sub", ParentID: "id-sub"}}); err != nil {
		t.Fatal(err)
	}
	for _, r := range []TriageRow{idleRow("sub"), idleRow("security-orchestrator")} {
		if why := reapBlock(r, newReapContext([]TriageRow{r}), 10*time.Minute); !strings.Contains(why, "orchestrator") {
			t.Errorf("%s isn't reaped: %q", r.Name, why)
		}
	}
	if why := reapBlock(idleRow("w"), newReapContext(nil), 10*time.Minute); why != "" {
		t.Errorf("a worker with no children still is: %q", why)
	}
}

// A teammate Claude Code runs as its own process (--parent-session-id) has
// no meta.json, so the process list is what keeps its lead running.
func TestReapBlockedByATeammateProcess(t *testing.T) {
	closed := stubReap(t)
	old := proc.PsTree
	t.Cleanup(func() { proc.PsTree = old })
	proc.PsTree = func() (string, error) {
		return "3230 24710 claude --resume id-w\n22690 24710 /x/claude --agent-id a@session-w --parent-session-id id-w --agent-name a\n", nil
	}
	teammateProcs = oldTeammateProcs
	r := idleRow("w")
	if why := reapBlock(r, newReapContext([]TriageRow{r}), 10*time.Minute); why != "it has 1 running teammate" {
		t.Errorf("blocked by its teammate: %q", why)
	}
	reapIdle([]TriageRow{r}, 10*time.Minute, time.Now())
	DrainReaps()
	if len(*closed) != 0 {
		t.Errorf("never closed: %v", *closed)
	}
	if got := parentSessionArg("claude --parent-session-id=abc"); got != "abc" {
		t.Errorf("--flag=value form: %q", got)
	}
}

var oldTeammateProcs = teammateProcs

// Whatever holds a stalled session is in its reason, not just in
// reap_blocked_by: a Slack thread it owns read "nothing pending" before.
// The idle time still running out isn't repeated there.
func TestTriageReasonNamesTheBlock(t *testing.T) {
	stubReap(t)
	threadClaims = func(id string) []string {
		if id == "id-thread" {
			return []string{"slack:D1/1700000000.000100"}
		}
		return nil
	}
	thread := idleRow("thread")
	thread.Bucket, thread.Reason = BucketStalled, "idle 4h28m, nothing pending"
	orphan := idleRow("orphan")
	orphan.Parent, orphan.Reason = "", "idle 20m, nothing pending"
	young := idleRow("young")
	young.IdleSeconds, young.Idle, young.Reason = 120, "2m", "idle 2m, nothing pending"
	rows := []TriageRow{thread, orphan, young}
	markReapable(rows, 10*time.Minute)
	if r := rows[0]; !strings.Contains(r.Reason, "won't be closed automatically: it owns 1 Slack thread (slack:D1/1700000000.000100)") {
		t.Errorf("the thread is named in the reason: %q", r.Reason)
	}
	if r := rows[1]; !strings.Contains(r.Reason, "won't be closed automatically: it has no parent") {
		t.Errorf("no parent is named in the reason: %q", r.Reason)
	}
	if r := rows[2]; r.Reason != "idle 2m, nothing pending" {
		t.Errorf("the idle time running out isn't repeated: %q", r.Reason)
	}
}

// A branch has its original's parent, but the todos and claims that say
// whether its work is done are still the original's: it is never reaped on
// that parent alone. An adoption of its own ends that.
func TestReapNeverClosesABranch(t *testing.T) {
	stubReap(t)
	os.Remove(sessions.ParentsPath())
	t.Cleanup(func() { os.Remove(sessions.ParentsPath()) })
	r := idleRow("w")
	rec := sessions.ParentRec{Child: "w", ChildID: r.Session, Parent: "lead", ParentID: "id-lead", Source: sessions.SourceBranch}
	for source, want := range map[string]string{sessions.SourceBranch: "branched from another session", "": ""} {
		rec.Source = source
		if err := sessions.SetParents([]sessions.ParentRec{rec}); err != nil {
			t.Fatal(err)
		}
		why := reapBlock(r, newReapContext([]TriageRow{r}), 10*time.Minute)
		if (want == "") != (why == "") || !strings.Contains(why, want) {
			t.Errorf("source %q: blocked by %q, want %q", source, why, want)
		}
	}
}

func TestReapLeavesLongCodexTurn(t *testing.T) {
	stubReap(t)
	r := idleRow("worker")
	r.Kind, r.PID = "codex", 123
	path := t.TempDir() + "/turn"
	data := `{"type":"event_msg","payload":{"type":"task_started"}}` + "\n" + strings.Repeat("{}\n", 100000)
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	r.Status = sessions.CodexStat(path).Status
	if reapBlock(r, newReapContext([]TriageRow{r}), 10*time.Minute) == "" {
		t.Fatal("would close an active turn")
	}
}

func TestReapNeedsIdleCodexParent(t *testing.T) {
	for _, status := range []string{"waiting", "", "busy", "idle"} {
		t.Run("parent-"+status, func(t *testing.T) {
			stubReap(t)
			lead := TriageRow{Name: "lead", Session: "id-lead", Kind: "codex", Status: status}
			worker := idleRow("worker")
			rows := []TriageRow{worker, lead}
			markReapable(rows, DefaultReapAfter)
			if rows[0].Reapable == nil || *rows[0].Reapable != (status == "idle") {
				t.Errorf("parent %q -> %v, %s", status, rows[0].Reapable, rows[0].ReapBlockedBy)
			}
			if why := reapBlock(worker, newReapContext(rows), DefaultReapAfter); why != "" {
				t.Errorf("final receipt check would be blocked: %s", why)
			}
		})
	}
}

func TestReapNamesUnparsedCodexParent(t *testing.T) {
	stubReap(t)
	defer stubOwned(nil)()
	old, home := transcript.CodexHome, t.TempDir()
	transcript.CodexHome = func() string { return home }
	t.Cleanup(func() { transcript.CodexHome = old })
	const id = "00000000-0000-0000-0000-000000000123"
	if err := os.WriteFile(filepath.Join(home, "session_index.jsonl"), []byte(`{"id":"`+id+`","thread_name":"lead"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	live := map[string]sessions.LiveSession{id: {PID: 7, Codex: true, Stat: sessions.SessionStat{Status: "busy"}}}
	rows := triageRows(nil, live, time.Now(), DefaultStallAfter, false)
	if len(rows) != 1 || rows[0].Name != "lead" {
		t.Errorf("missing live name without parsed transcript: %+v", rows)
	}
	if reason := reapStartBlock(idleRow("worker"), newReapContext(rows), DefaultReapAfter); !strings.Contains(reason, "Codex parent") {
		t.Fatalf("unparsed busy parent would be sent a handover: %q", reason)
	}
}

func TestReapRetrySurvivesWatcherRestart(t *testing.T) {
	stubReap(t)
	t.Cleanup(func() { os.Remove(github.PREventsPath()) })
	calls := 0
	reapClose = func(name, id, why string) (string, error) { calls++; return "", errors.New("receipt unconfirmed") }
	parent := TriageRow{Name: "lead", Session: "codex-lead", Kind: "codex", Status: "idle", Bucket: BucketIdle}
	child := idleRow("worker")
	child.PID = 102
	rows := []TriageRow{child, parent}
	now := time.Now()
	first := reapIdle(rows, DefaultReapAfter, now)
	DrainReaps()
	if len(first) != 1 || calls != 1 {
		t.Fatal("the first close should run")
	}
	// Simulate the loss of in-process state on a watcher upgrade.
	reapMu.Lock()
	reapFailed = map[string]time.Time{}
	reapMu.Unlock()
	markReapable(rows, DefaultReapAfter)
	if rows[0].Reapable == nil || *rows[0].Reapable || !strings.Contains(rows[0].ReapBlockedBy, "handover") {
		t.Errorf("triage omits the retry delay: %q", rows[0].ReapBlockedBy)
	}
	second := reapIdle(rows, DefaultReapAfter, now.Add(time.Minute))
	DrainReaps()
	if len(second) > 0 || calls != 1 {
		t.Errorf("repeated an uncertain handover after restart: %v, calls %d", second, calls)
	}
	later := reapIdle(rows, DefaultReapAfter, now.Add(reapRetry+time.Minute))
	DrainReaps()
	if len(later) != 1 || calls != 2 {
		t.Errorf("expected a fresh attempt after expiry, got %v, calls %d", later, calls)
	}
}

func TestReapAttemptReservation(t *testing.T) {
	stubReap(t)
	a := reapAttempt{PID: 100, Parent: "parent", ParentID: "one", At: time.Now()}
	const id = "child"
	type result struct {
		ok  bool
		err error
	}
	results := make(chan result, 2)
	for range 2 {
		go func() {
			ok, err := a.reserve(id)
			results <- result{ok, err}
		}()
	}
	first, second := <-results, <-results
	if first.err != nil || second.err != nil || first.ok == second.ok {
		t.Fatalf("wanted one winner, got %+v, %+v", first, second)
	}
	// The parent can be renamed, and a close ending in failure extends
	// the delay from the end of the attempt.
	if err := a.finish(id, true, a.At.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	next := a
	next.Parent = "renamed"
	next.At = next.At.Add(reapRetry + time.Minute)
	if ok, err := next.reserve(id); err != nil || ok {
		t.Fatalf("retry too soon: %v %v", ok, err)
	}
	next.ParentID = "replacement"
	if ok, err := next.reserve(id); err != nil || !ok {
		t.Fatalf("new parent: %v %v", ok, err)
	}
	old := next
	next.PID++
	if ok, err := next.reserve(id); err != nil || !ok {
		t.Fatalf("new child process: %v %v", ok, err)
	}
	if err := old.finish(id, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	if ok, err := next.reserve(id); err != nil || ok {
		t.Fatalf("stale close released a newer attempt: %v %v", ok, err)
	}
	if err := next.finish(id, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	if ok, err := next.reserve(id); err != nil || !ok {
		t.Fatalf("success failed to clear the delay: %v %v", ok, err)
	}
}
func TestReapDamagedDelay(t *testing.T) {
	stubReap(t)
	if err := os.WriteFile(reapDelayPath(), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	r := idleRow("worker")
	c := newReapContext([]TriageRow{r})
	if why := reapStartBlock(r, c, DefaultReapAfter); why != "" {
		t.Errorf("unrelated Claude close: %s", why)
	}
	c.busyCodex[r.Parent] = false
	if why := reapStartBlock(r, c, DefaultReapAfter); !strings.Contains(why, "previous handover") {
		t.Errorf("damaged delay: %q", why)
	}
}

func TestReapChecksInboxBeforeReservation(t *testing.T) {
	for _, kind := range []string{"codex", "claude"} {
		t.Run(kind, func(t *testing.T) {
			closed := stubReap(t)
			t.Cleanup(func() { os.Remove(github.PREventsPath()) })
			now := time.Now()
			child := idleRow("worker")
			child.Kind, child.PID, child.Status = kind, 102, "idle"
			parent := TriageRow{Name: "lead", Session: "codex-lead", Kind: "codex", Status: "idle", Bucket: BucketIdle}
			rows := []TriageRow{child, parent}
			msgTest(t, sessions.Caller{ID: child.Session, Name: child.Name, Kind: kind}, nil)
			stubReapParents(t, parent, child)
			if err := withMessages(func(s *msgStore) bool {
				s.Messages = []storedMsg{{ID: "m-new", At: now, To: msgParty{ID: child.Session, Kind: kind}, Text: "keep this task"}}
				return true
			}); err != nil {
				t.Fatal(err)
			}
			markReapable(rows, DefaultReapAfter)
			if rows[0].Reapable == nil || *rows[0].Reapable || !strings.Contains(rows[0].ReapBlockedBy, "unread inbox") {
				t.Errorf("missing hold: %q", rows[0].ReapBlockedBy)
			}
			started := reapIdle(rows, DefaultReapAfter, now)
			DrainReaps()
			if len(started) > 0 || len(*closed) > 0 {
				t.Errorf("started a handover with an unread message: %v", started)
			}
			if out, err := readMessages(false, 10); err != nil || !strings.Contains(out, "keep this task") {
				t.Fatalf("reading message: %q %v", out, err)
			}
			c := newReapContext(rows)
			c.now = now.Add(time.Minute)
			if why := reapStartBlock(child, c, DefaultReapAfter); why != "" {
				t.Errorf("still blocked after read: %s", why)
			}
		})
	}
}

// Codex may look idle between accepting a message from the user and
// beginning the next turn. An empty child must wait before wrapping up.
func TestReapWaitsForCodexParentQueue(t *testing.T) {
	closed := stubReap(t)
	oldQ, oldHome, oldSettings := sessions.CodexQueue, transcript.CodexHome, state.SettingsPath
	dir := t.TempDir()
	t.Cleanup(func() {
		os.Remove(github.PREventsPath())
		sessions.CodexQueue, transcript.CodexHome, state.SettingsPath = oldQ, oldHome, oldSettings
	})
	transcript.CodexHome = func() string { return dir }
	state.SettingsPath = filepath.Join(dir, "settings.json")
	sessions.CodexQueue = func(string, string) error { return nil }
	const id = "00000000-0000-0000-0000-000000000345"
	lead := TriageRow{Name: "lead", Session: id, Kind: "codex", Status: "idle", Bucket: BucketIdle}
	child := idleRow("worker")
	rows := []TriageRow{child, lead}
	const body = "more work"
	if _, err := sessions.DeliverCodex(id, lead.Name, body); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"claude", "codex"} {
		r := child
		r.Kind, r.Status, r.PID = kind, "idle", 123
		stubReapParents(t, lead, r)
		c := newReapContext([]TriageRow{r, lead})
		if why := reapStartBlock(r, c, DefaultReapAfter); !strings.Contains(why, "Codex parent") || !strings.Contains(why, "queue") {
			t.Errorf("did not explain why %s waits: %q", kind, why)
		}
		if why := reapBlock(r, c, DefaultReapAfter); why != "" {
			t.Errorf("held final check: %s", why)
		}
		r.Parent = "other"
		other := TriageRow{Name: r.Parent, Session: "id-other", Kind: "claude"}
		stubReapParents(t, other, r)
		c = newReapContext([]TriageRow{r, lead, other})
		if why := reapStartBlock(r, c, DefaultReapAfter); why != "" {
			t.Errorf("blocked unrelated parent: %q", why)
		}
	}
	now := time.Now()
	started := reapIdle(rows, DefaultReapAfter, now)
	DrainReaps()
	if len(started) > 0 || len(*closed) > 0 {
		t.Fatalf("started a handover while parent had input: %v", started)
	}
	path := filepath.Join(dir, "sessions", "2026", "12", "24", "rollout-2026-12-24-"+id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	rec := "{\"type\":\"session_meta\",\"payload\":{\"id\":\"" + id + "\",\"cwd\":\"/work\"}}\n" +
		`{"timestamp":"` + time.Now().UTC().Format(time.RFC3339Nano) + `","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"more work"}]}}` + "\n"
	rows[1].Status = "busy"
	if err := os.WriteFile(path, []byte(strings.Replace(rec, body, "something else", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	if started := reapIdle(rows, DefaultReapAfter, now.Add(15*time.Second)); len(started) > 0 {
		DrainReaps()
		t.Fatal("started a handover on an unrelated input")
	}
	if err := sessions.CheckCodexInputs(id); err == nil {
		t.Fatal("unrelated input was credited")
	}
	if err := os.WriteFile(path, []byte(rec), 0600); err != nil {
		t.Fatal(err)
	}
	if started := reapIdle(rows, DefaultReapAfter, now.Add(30*time.Second)); len(started) > 0 {
		DrainReaps()
		t.Fatal("started a handover before the turn ended")
	}
	if why := reapStartBlock(child, newReapContext(rows), DefaultReapAfter); why == "" {
		t.Error("wait for turn end")
	}
	// The next pass can be a new watcher after the input has rotated out.
	// A receipt observed during the busy turn must survive both changes.
	if err := os.WriteFile(path, []byte(strings.Split(rec, "\n")[0]+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	rows[1].Status = "idle"
	started = reapIdle(rows, DefaultReapAfter, now.Add(time.Minute))
	DrainReaps()
	if len(started) != 1 || started[0] != child.Name || len(*closed) != 1 {
		t.Fatalf("missed first idle pass after receipt: %v", started)
	}
}
func TestReapNeedsOneCodexParentID(t *testing.T) {
	stubReap(t)
	child := idleRow("worker")
	lead := TriageRow{Name: "lead", Kind: "codex", Status: "idle"}
	rows := []TriageRow{child, lead}
	if why := reapStartBlock(child, newReapContext(rows), DefaultReapAfter); !strings.Contains(why, "Codex parent") {
		t.Error("missing parent identity")
	}
	rows[1].Session = "first"
	for _, kind := range []string{"codex", "claude"} {
		other := lead
		other.Session, other.Kind = "another", kind
		for _, rr := range [][]TriageRow{{child, other, rows[1]}, {child, rows[1], other}} {
			if why := reapStartBlock(child, newReapContext(rr), DefaultReapAfter); !strings.Contains(why, "Codex parent") {
				t.Error("ambiguous parent name", kind)
			}
		}
	}
}

func stubReapParents(t *testing.T, parent TriageRow, children ...TriageRow) {
	t.Helper()
	old := sessions.ParentsPath
	dir := t.TempDir()
	sessions.ParentsPath = func() string { return filepath.Join(dir, "parents.json") }
	t.Cleanup(func() { sessions.ParentsPath = old })
	f := sessions.ParentsFile{Parents: map[string]sessions.ParentRec{}}
	for _, r := range children {
		f.Parents[r.Name] = sessions.ParentRec{Child: r.Name, ChildID: r.Session, Parent: parent.Name, ParentID: parent.Session, ParentKind: parent.Kind}
	}
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(sessions.ParentsPath(), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestReapWaitsForRecordedParent(t *testing.T) {
	for _, kind := range []string{"claude", "codex"} {
		t.Run(kind, func(t *testing.T) {
			stubReap(t)
			old := transcript.CodexHome
			dir := t.TempDir()
			transcript.CodexHome = func() string { return dir }
			t.Cleanup(func() { transcript.CodexHome = old; os.Remove(github.PREventsPath()) })
			child := idleRow("sprout")
			child.Kind, child.PID, child.Status = "codex", 101, "idle"
			child.Session = "11111111-1111-1111-1111-111111111111"
			path := filepath.Join(dir, "sessions", "2026", "01", "01", "rollout-example-"+child.Session+".jsonl")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("{}\n"), 0600); err != nil {
				t.Fatal(err)
			}
			oldLive, oldTTY, oldQueue := liveSessions, proc.TTYOf, sessions.CodexQueue
			t.Cleanup(func() { liveSessions, proc.TTYOf, sessions.CodexQueue = oldLive, oldTTY, oldQueue })
			proc.TTYOf = func(int) string { return "test" }
			liveSessions = func() map[string]sessions.LiveSession {
				return map[string]sessions.LiveSession{child.Session: {PID: child.PID, Start: "earlier", Codex: true, Stat: sessions.SessionStat{Status: "idle", Since: time.Now().Add(-time.Hour)}}}
			}
			sessions.CodexQueue = func(string, string) error {
				t.Error("handed over to a missing parent")
				return errors.New("unexpected notice")
			}
			lead := TriageRow{Name: child.Parent, Session: "id-parent", Kind: kind, Status: "idle"}
			stubReapParents(t, lead, child)
			other := lead
			other.Session = "replacement"
			now := time.Now()
			for _, rows := range [][]TriageRow{{child}, {child, other}, {child, other, lead}} {
				markReapable(rows, DefaultReapAfter)
				if rows[0].Reapable == nil || *rows[0].Reapable || !strings.Contains(rows[0].ReapBlockedBy, "parent") {
					t.Errorf("unexpected eligibility for %d rows: %q", len(rows), rows[0].ReapBlockedBy)
				}
				started := reapIdle(rows, DefaultReapAfter, now)
				DrainReaps()
				if len(started) != 0 {
					t.Errorf("started with the wrong parent: %v", started)
				}
			}
			rows := []TriageRow{child, lead}
			c := newReapContext(rows)
			c.now = now.Add(time.Minute)
			if why := reapStartBlock(child, c, DefaultReapAfter); why != "" {
				t.Errorf("returning parent held: %q", why)
			}
			if len(c.delays) != 0 {
				t.Error("reserved an unsent handover")
			}
		})
	}
}

func TestReapWaitsForOneProcess(t *testing.T) {
	for _, where := range []string{"child", "parent"} {
		t.Run(where, func(t *testing.T) {
			stubReap(t)
			now := time.Now()
			makeRow := func(name string, pid int, duplicates bool) TriageRow {
				s := sessions.LiveSession{PID: pid, Codex: true, Start: "first", Stat: sessions.SessionStat{Name: name, Status: "idle", Since: now.Add(-time.Hour)}}
				if duplicates {
					s.Copies = []int{103}
				}
				conv := transcript.Conversation{Kind: transcript.KindCodex, SessionID: "id-" + name, Title: name, IsCustomTitle: true, LastTimestamp: now.Add(-time.Hour).UTC().Format(time.RFC3339Nano)}
				return triageOf(conv, s, nil, nil, now, DefaultStallAfter)
			}
			rows := func(extra bool) []TriageRow {
				lead := makeRow("lead", 102, extra && where == "parent")
				r := makeRow("worker", 101, extra && where == "child")
				r.Parent = lead.Name
				return []TriageRow{r, lead}
			}
			got := rows(true)
			stubReapParents(t, got[1], got[0])
			markReapable(got, DefaultReapAfter)
			if got[0].Reapable == nil || *got[0].Reapable || !strings.Contains(got[0].ReapBlockedBy, "copies") || !strings.Contains(triageText(got), "copies") {
				t.Errorf("did not explain extra %s: %s", where, triageText(got))
			}
			if started := reapIdle(got, DefaultReapAfter, now); len(started) != 0 {
				DrainReaps()
				t.Errorf("tried to close %v", started)
			}
			ready := rows(false)
			markReapable(ready, DefaultReapAfter)
			if ready[0].Reapable == nil || !*ready[0].Reapable {
				t.Errorf("still held once unique: %s", triageText(ready))
			}
		})
	}
}
