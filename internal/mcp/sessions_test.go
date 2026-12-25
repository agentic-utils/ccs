package mcp

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// pend gives conv a tool call still without a result, as its transcript would.
func pend(t *testing.T, conv *transcript.Conversation, name, input string) {
	t.Helper()
	line := fmt.Sprintf(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":%q,"input":%s}]}}`, name, input)
	if !transcript.ParseLine(conv, []byte(line)) || conv.Pending == nil {
		t.Fatalf("no pending call from %s", line)
	}
}

// statusConvs: one waiting on a menu, one idle that asked, one busy with an
// API error and a task, one not running.
func statusConvs(t *testing.T, now time.Time) ([]transcript.Conversation, map[string]sessions.LiveSession) {
	t.Helper()
	ts := func(ago time.Duration) string { return now.Add(-ago).UTC().Format(time.RFC3339) }
	menu := transcript.Conversation{SessionID: "s-menu", Cwd: "/code/a", Title: "pick-a-plan", IsCustomTitle: true, LastTimestamp: ts(2 * time.Minute),
		Messages: []transcript.Message{{Role: "assistant", Text: "Let me ask.", Ts: ts(2 * time.Minute)}}}
	pend(t, &menu, "AskUserQuestion", `{"questions":[{"question":"Which plan?","multiSelect":false,"options":[{"label":"Small","description":"one PR"},{"label":"Large","description":""}]}]}`)
	asked := transcript.Conversation{SessionID: "s-asked", Cwd: "/code/b", Title: "fix-login", LastTimestamp: ts(10 * time.Minute),
		Messages: []transcript.Message{{Role: "assistant", Text: "Shall I push?", Ts: ts(10 * time.Minute)}}}
	busy := transcript.Conversation{SessionID: "s-busy", Cwd: "/code/c", Title: "migrate", LastTimestamp: ts(time.Minute),
		LastError: "529 Overloaded", LastErrorTs: ts(time.Minute), PRs: []string{"https://github.com/o/r/pull/7"},
		Messages: []transcript.Message{{Role: "user", Text: "go", Ts: ts(time.Minute)}},
		Tasks: []transcript.BgTask{
			{ID: "t1", Kind: "bash", Desc: "make watch", Started: ts(30 * time.Second)},
			{ID: "t2", Kind: "bash", Desc: "old", Started: ts(3 * time.Hour)},                          // an earlier process's
			{ID: "t3", Kind: "bash", Desc: "done", Started: ts(20 * time.Second), Status: "completed"}, // ended
		}}
	// A running tool call isn't a question.
	pend(t, &busy, "Bash", `{"command":"go test ./..."}`)
	closed := transcript.Conversation{SessionID: "s-closed", Cwd: "/code/d", Title: "old work", LastTimestamp: ts(48 * time.Hour),
		Messages: []transcript.Message{{Role: "assistant", Text: "Done?", Ts: ts(48 * time.Hour)}}}
	start := now.Add(-time.Hour).UTC().Format(time.ANSIC)
	live := map[string]sessions.LiveSession{
		"s-menu":  {PID: 11, Start: start, Stat: sessions.SessionStat{Status: "waiting", WaitingFor: "input needed", Since: now.Add(-2 * time.Minute), Name: "pick-a-plan"}},
		"s-asked": {PID: 12, Start: start, Stat: sessions.SessionStat{Status: "idle", Since: now.Add(-10 * time.Minute), Name: "fix-login"}},
		"s-busy":  {PID: 13, Start: start, Stat: sessions.SessionStat{Status: "busy", Since: now.Add(-time.Minute), Name: "migrate"}},
		"s-new":   {PID: 14, Start: start, Stat: sessions.SessionStat{Status: "busy", Name: "just-started"}}, // no transcript yet
	}
	return []transcript.Conversation{closed, busy, asked, menu}, live
}

func TestSessionRows(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	convs, live := statusConvs(t, now)
	rows := SessionRows(convs, live, false, now)
	var ids []string
	by := map[string]SessionRow{}
	for _, r := range rows {
		ids = append(ids, r.Session)
		by[r.Session] = r
	}
	// Those needing the user first, then an error, then the rest; not running left out.
	if got := strings.Join(ids, " "); got != "s-menu s-asked s-busy s-new" {
		t.Fatalf("order: %s", got)
	}
	if r := by["s-menu"]; r.Status != "waiting" || r.WaitingFor != "input needed" || r.Since != "2026-11-10T11:58:00Z" ||
		!strings.Contains(r.Question, "Which plan?") || !strings.Contains(r.Question, "1. Small: one PR") || !strings.Contains(r.Question, "2. Large") || r.Asked {
		t.Errorf("a waiting session carries its question: %+v", r)
	}
	if r := by["s-asked"]; r.Status != "idle" || !r.Asked || r.Question != "" {
		t.Errorf("an idle session whose last message asks: %+v", r)
	}
	if r := by["s-busy"]; r.Status != "busy" || r.Question != "" || r.LastError != "529 Overloaded" || r.LastErrorAt == "" ||
		r.Tasks != 1 || len(r.PRs) != 1 || r.Messages != 1 || r.PID != 13 {
		t.Errorf("a busy session: its error, its PRs, only its own process's running tasks, and no question: %+v", r)
	}
	if r := by["s-new"]; !r.Live || r.Name != "just-started" || r.Status != "busy" || r.Kind != "claude" {
		t.Errorf("a session with no transcript yet still shows: %+v", r)
	}
	all := SessionRows(convs, live, true, now)
	if last := all[len(all)-1]; len(all) != 5 || last.Session != "s-closed" || last.Live || last.Status != "" || last.Asked {
		t.Errorf("--all adds the ones not running, last, with no status: %+v", all)
	}
}

func TestRunSessions(t *testing.T) {
	// Other tests can leave a watcher snapshot cached after removing its file.
	oldWatchedOpen := watchedOpen
	t.Cleanup(func() { watchedOpen = oldWatchedOpen })
	watchedOpen = func() map[string]bool { return nil }

	now := time.Now()
	convs, live := statusConvs(t, now)
	old := liveSessions
	t.Cleanup(func() { liveSessions = old })
	liveSessions = func() map[string]sessions.LiveSession { return live }
	load := func() ([]transcript.Conversation, error) { return convs, nil }

	var out, errs strings.Builder
	if code := RunSessions([]string{"--json"}, &out, &errs, load); code != 0 {
		t.Fatalf("exit %d: %s", code, errs.String())
	}
	var got struct {
		Sessions []SessionRow `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil || len(got.Sessions) != 4 || got.Sessions[0].Session != "s-menu" {
		t.Fatalf("json: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), `"waiting_for": "input needed"`) || !strings.Contains(out.String(), `"last_error": "529 Overloaded"`) {
		t.Errorf("field names are the interface: %s", out.String())
	}

	out.Reset()
	RunSessions(nil, &out, &errs, load)
	text := out.String()
	for _, want := range []string{"pick-a-plan · waiting 2m: input needed", "asks: Which plan?", "fix-login · idle 10m", "its last message asks something",
		"last error: 529 Overloaded", "running: 1 background task(s)", "PRs: r#7", "just-started · busy"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "old work") {
		t.Errorf("a session not running shows only with --all:\n%s", text)
	}
	out.Reset()
	RunSessions([]string{"--all"}, &out, &errs, load)
	if !strings.Contains(out.String(), "old work · not running") {
		t.Errorf("--all:\n%s", out.String())
	}

	t.Run("watcher knows none are open", func(t *testing.T) {
		previous := watchedOpen
		t.Cleanup(func() { watchedOpen = previous })
		watchedOpen = func() map[string]bool { return map[string]bool{} }
		var output strings.Builder
		if code := RunSessions(nil, &output, &errs, load); code != 0 || !strings.Contains(output.String(), "no open PRs (1 merged, closed or not yours)") {
			t.Fatalf("exit %d: %s\n%s", code, errs.String(), output.String())
		}
	})

	out.Reset()
	liveSessions = func() map[string]sessions.LiveSession { return nil }
	RunSessions([]string{"--json"}, &out, &errs, load)
	if strings.Join(strings.Fields(out.String()), "") != `{"sessions":[]}` {
		t.Errorf("none running is an empty list, not null: %s", out.String())
	}
	if code := RunSessions([]string{"extra"}, &out, &errs, load); code != 2 {
		t.Errorf("an argument it doesn't take: exit %d", code)
	}
}

func TestSessionsOpenPRsFromTheWatcher(t *testing.T) {
	now := time.Now()
	convs, live := statusConvs(t, now)
	for i := range convs {
		if convs[i].SessionID == "s-busy" {
			convs[i].PRs = []string{"https://github.com/o/r/pull/7", "https://github.com/o/r/pull/8", "https://github.com/o/r/pull/9"}
		}
	}
	old := watchedOpen
	t.Cleanup(func() { watchedOpen = old })
	watchedOpen = func() map[string]bool { return map[string]bool{"https://github.com/o/r/pull/8": true} }
	var busy SessionRow
	for _, r := range SessionRows(convs, live, false, now) {
		if r.Session == "s-busy" {
			busy = r
		}
	}
	if len(busy.PRs) != 3 || len(busy.OpenPRs) != 1 || busy.OpenPRs[0] != "https://github.com/o/r/pull/8" {
		t.Fatalf("open PRs are the ones the watcher has open: %+v", busy)
	}
	if d := strings.Join(busy.details(now), "\n"); !strings.Contains(d, "open PRs: r#8 (and 2 merged, closed or not yours)") {
		t.Errorf("text: %s", d)
	}
	watchedOpen = func() map[string]bool { return map[string]bool{} }
	busy.OpenPRs = nil
	if d := strings.Join(busy.details(now), "\n"); !strings.Contains(d, "no open PRs (3 merged, closed or not yours)") {
		t.Errorf("none open: %s", d)
	}
}

func TestMCPListSessionsSaysWhatLiveOnesDo(t *testing.T) {
	now := time.Now()
	convs, live := statusConvs(t, now)
	old := liveSessions
	t.Cleanup(func() { liveSessions = old })
	liveSessions = func() map[string]sessions.LiveSession { return live }
	load := func() ([]transcript.Conversation, error) { return convs, nil }

	text, err := Call("list_sessions", nil, load)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"live: waiting 2m: input needed", "asks: Which plan?", "live: idle 10m", "last error: 529 Overloaded", "old work"} {
		if !strings.Contains(text, want) {
			t.Errorf("list_sessions lacks %q:\n%s", want, text)
		}
	}
	if n := strings.Count(text, "live: "); n != 4 {
		t.Errorf("only running sessions get a live line: %d\n%s", n, text)
	}
	text, _ = Call("list_sessions", json.RawMessage(`{"live_only":true}`), load)
	if strings.Contains(text, "old work") || !strings.HasPrefix(text, "4 sessions") {
		t.Errorf("live_only:\n%s", text)
	}
}

// A live session whose recorded folder is gone shows the folder its process
// runs in; one whose folder exists keeps it.
func TestSessionRowLiveCwd(t *testing.T) {
	old := transcript.DirExists
	transcript.DirExists = func(p string) bool { return p == "/new" || p == "/here" }
	t.Cleanup(func() { transcript.DirExists = old })
	live := sessions.LiveSession{PID: 1, Stat: sessions.SessionStat{Status: "idle", Cwd: "/new"}}
	if r := sessionRow(transcript.Conversation{SessionID: "a", Cwd: "/gone"}, live, true, time.Now()); r.Cwd != "/new" {
		t.Errorf("moved: Cwd = %s, want /new", r.Cwd)
	}
	if r := sessionRow(transcript.Conversation{SessionID: "a", Cwd: "/here"}, live, true, time.Now()); r.Cwd != "/here" {
		t.Errorf("still there: Cwd = %s, want /here", r.Cwd)
	}
	if r := sessionRow(transcript.Conversation{SessionID: "a", Cwd: "/gone"}, live, false, time.Now()); r.Cwd != "/gone" {
		t.Errorf("not live: Cwd = %s, want /gone", r.Cwd)
	}
}

// A busy session's since is when the turn in progress began, not a status
// time its session file kept from a turn the day before.
func TestSessionRowBusySinceThisTurn(t *testing.T) {
	now := time.Date(2026, 11, 20, 12, 40, 0, 0, time.UTC)
	conv := transcript.Conversation{SessionID: "a"}
	transcript.ParseLine(&conv, []byte(`{"type":"system","subtype":"stop_hook_summary","timestamp":"`+now.Add(-5*time.Minute).Format(time.RFC3339Nano)+`"}`))
	transcript.ParseLine(&conv, []byte(`{"type":"user","timestamp":"`+now.Add(-2*time.Minute).Format(time.RFC3339Nano)+`","message":{"role":"user","content":"go"}}`))
	stale := now.Add(-20 * time.Hour)
	busy := sessions.LiveSession{PID: 1, Stat: sessions.SessionStat{Status: "busy", Since: stale}}
	if r := sessionRow(conv, busy, true, now); r.Since != "2026-11-20T12:38:00Z" || r.state(now) != "busy 2m" {
		t.Errorf("busy: since %s, %q; want this turn's 2m", r.Since, r.state(now))
	}
	idle := sessions.LiveSession{PID: 1, Stat: sessions.SessionStat{Status: "idle", Since: stale}}
	if r := sessionRow(conv, idle, true, now); r.Since != "2026-11-19T16:40:00Z" {
		t.Errorf("idle keeps the file's time: %s", r.Since)
	}
}

// A session file left on busy after its turn ended reads idle since that end.
func TestSessionRowStaleBusyIsIdle(t *testing.T) {
	now := time.Date(2026, 11, 20, 12, 40, 0, 0, time.UTC)
	conv := transcript.Conversation{SessionID: "a"}
	transcript.ParseLine(&conv, []byte(`{"type":"user","timestamp":"`+now.Add(-10*time.Minute).Format(time.RFC3339Nano)+`","message":{"role":"user","content":"go"}}`))
	transcript.ParseLine(&conv, []byte(`{"type":"system","subtype":"stop_hook_summary","timestamp":"`+now.Add(-5*time.Minute).Format(time.RFC3339Nano)+`"}`))
	busy := sessions.LiveSession{PID: 1, Stat: sessions.SessionStat{Status: "busy", Since: now.Add(-20 * time.Hour)}}
	if r := sessionRow(conv, busy, true, now); r.Status != "idle" || r.Since != "2026-11-20T12:35:00Z" {
		t.Errorf("got %s since %s, want idle since the turn's end", r.Status, r.Since)
	}
}

// A busy session lists the messages it has queued and not taken in; an idle
// one has none, whatever an old enqueue says.
func TestSessionRowQueued(t *testing.T) {
	now := time.Date(2026, 11, 20, 12, 40, 0, 0, time.UTC)
	conv := transcript.Conversation{SessionID: "a"}
	transcript.ParseLine(&conv, []byte(`{"type":"user","timestamp":"`+now.Add(-2*time.Minute).Format(time.RFC3339Nano)+`","message":{"role":"user","content":"go"}}`))
	transcript.ParseLine(&conv, []byte(`{"type":"queue-operation","operation":"enqueue","timestamp":"`+now.Add(-time.Minute).Format(time.RFC3339Nano)+`","content":"and the tests"}`))
	busy := sessions.LiveSession{PID: 1, Stat: sessions.SessionStat{Status: "busy", Since: now.Add(-2 * time.Minute)}}
	r := sessionRow(conv, busy, true, now)
	if len(r.Queued) != 1 || r.Queued[0] != "and the tests" {
		t.Fatalf("queued: %q", r.Queued)
	}
	if d := strings.Join(r.details(now), "\n"); !strings.Contains(d, "queued: and the tests") {
		t.Errorf("details: %q", d)
	}
	idle := sessions.LiveSession{PID: 1, Stat: sessions.SessionStat{Status: "idle", Since: now}}
	if r := sessionRow(conv, idle, true, now); r.Queued != nil {
		t.Errorf("idle: %q", r.Queued)
	}
}

// A running Codex session counts its subagents, Codex threads of their
// own, from their rollouts: two in a turn, one finished.
func TestSessionRowCountsCodexSubagents(t *testing.T) {
	old, home := transcript.CodexHome, t.TempDir() // its own, so its rollouts reach no other test
	transcript.CodexHome = func() string { return home }
	t.Cleanup(func() { transcript.CodexHome = old; transcript.ResetCodexSubagents() })
	const parent = "0ccccccc-0000-7000-8000-000000000001"
	dir := filepath.Join(home, "sessions", "2026", "11", "05")
	os.MkdirAll(dir, 0o700)
	for i, busy := range []bool{true, true, false} {
		thread := fmt.Sprintf("0ccccccc-0000-7000-8000-00000000000%d", i+2)
		lines := `{"timestamp":"2026-11-05T10:00:00.000Z","type":"session_meta","payload":{"id":"` + thread + `","cwd":"/w","source":{"subagent":{"thread_spawn":{"parent_thread_id":"` + parent + `","depth":1}}}}}` + "\n" +
			`{"timestamp":"2026-11-05T10:00:01.000Z","type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}` + "\n" +
			`{"timestamp":"2026-11-05T10:00:01.500Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"tidy the doohickey"}]}}` + "\n" // a rollout with no message parses as nothing
		if !busy {
			lines += `{"timestamp":"2026-11-05T10:00:02.000Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"t1"}}` + "\n"
		}
		os.WriteFile(filepath.Join(dir, "rollout-2026-11-05T10-00-00-"+thread+".jsonl"), []byte(lines), 0o600)
	}
	transcript.ResetCodexSubagents()
	live := sessions.LiveSession{PID: 1, Codex: true, Stat: sessions.SessionStat{Status: "busy"}}
	r := sessionRow(transcript.Conversation{SessionID: parent, Kind: transcript.KindCodex, CodexBusy: true}, live, true, time.Now())
	if r.Subagents != 2 {
		t.Errorf("subagents = %d, want 2", r.Subagents)
	}
	if !strings.Contains(r.liveLine(time.Now()), "2 subagent(s)") {
		t.Errorf("its live line names them: %s", r.liveLine(time.Now()))
	}
}

func TestSessionRowsCarryTheRecordedParent(t *testing.T) {
	dir := t.TempDir()
	old, oldLive := sessions.ParentsPath, liveSessions
	t.Cleanup(func() { sessions.ParentsPath, liveSessions = old, oldLive })
	sessions.ParentsPath = func() string { return filepath.Join(dir, "launch-parents.json") }
	// fix-login was launched by pick-a-plan (listed); just-started, with no
	// transcript yet, by an orchestrator that isn't loaded; migrate has no record.
	os.WriteFile(sessions.ParentsPath(), []byte(`{"parents":{
		"fix-login":{"child":"fix-login","child_id":"s-asked","parent":"pick-a-plan","parent_id":"s-menu","at":"2026-11-10T10:00:00Z"},
		"just-started":{"child":"just-started","child_id":"s-new","parent":"night-shift","parent_id":"s-gone","at":"2026-11-10T10:00:00Z"}}}`), 0o600)

	now := time.Now()
	convs, live := statusConvs(t, now)
	by := map[string]SessionRow{}
	for _, r := range SessionRows(convs, live, false, now) {
		by[r.Session] = r
	}
	if p := by["s-asked"].Parent; p != "pick-a-plan" {
		t.Errorf("a listed parent: %q", p)
	}
	if p := by["s-new"].Parent; p != "night-shift" {
		t.Errorf("a session with no transcript, under a parent not loaded, keeps the recorded name: %q", p)
	}
	if p := by["s-busy"].Parent; p != "" {
		t.Errorf("no record, no parent: %q", p)
	}

	liveSessions = func() map[string]sessions.LiveSession { return live }
	load := func() ([]transcript.Conversation, error) { return convs, nil }
	var out, errs strings.Builder
	RunSessions([]string{"--json"}, &out, &errs, load)
	if !strings.Contains(out.String(), `"parent": "pick-a-plan"`) || !strings.Contains(out.String(), `"parent": "night-shift"`) {
		t.Errorf("--json carries parent:\n%s", out.String())
	}
	var got struct {
		Sessions []map[string]any `json:"sessions"`
	}
	json.Unmarshal([]byte(out.String()), &got)
	for _, r := range got.Sessions {
		if r["session"] == "s-busy" {
			if _, ok := r["parent"]; ok {
				t.Errorf("a session with no parent has no parent field: %v", r)
			}
		}
	}
	out.Reset()
	RunSessions(nil, &out, &errs, load)
	if !strings.Contains(out.String(), "· under pick-a-plan\n") || !strings.Contains(out.String(), "· under night-shift\n") {
		t.Errorf("text says under <parent>:\n%s", out.String())
	}
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(line, "migrate ·") && strings.Contains(line, "under") {
			t.Errorf("no parent, no under: %q", line)
		}
	}
}

// A launch still starting in its tab, with no session registered from it,
// is a row of its own in ccs sessions and list_sessions: starting, its tab,
// and waiting on the user once it's been starting past the grace.
func TestSessionsListLaunchesStillStarting(t *testing.T) {
	now := time.Now()
	old, oldLive := startingTabs, liveSessions
	t.Cleanup(func() { startingTabs, liveSessions = old, oldLive })
	startingTabs = func() []sessions.StartingTab {
		return []sessions.StartingTab{
			{Name: "made-up-stuck", Kind: "claude", TTY: "/dev/ttys070", Cwd: "/w/app", Since: now.Add(-5 * time.Minute)},
			{Name: "made-up-fresh", Kind: "codex", TTY: "/dev/ttys071", Cwd: "/w/other", Since: now.Add(-5 * time.Second)},
			{Name: "made-up-running", Kind: "claude", TTY: "/dev/ttys072", Since: now.Add(-time.Hour)},
		}
	}
	live := map[string]sessions.LiveSession{"s-run": {PID: 1, Stat: sessions.SessionStat{Status: "idle", Name: "made-up-running"}}}
	liveSessions = func() map[string]sessions.LiveSession { return live }
	load := func() ([]transcript.Conversation, error) { return nil, nil }

	var out, errs strings.Builder
	if code := RunSessions([]string{"--json"}, &out, &errs, load); code != 0 {
		t.Fatalf("exit %d: %s", code, errs.String())
	}
	var got struct {
		Sessions []SessionRow `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil || len(got.Sessions) != 3 {
		t.Fatalf("the running session and two starting launches, no second row for a name that runs: %v\n%s", err, out.String())
	}
	if s := got.Sessions[0]; s.Name != "made-up-stuck" || s.Status != "starting" || s.TTY != "/dev/ttys070" || s.Cwd != "/w/app" || !s.Live || s.Session != "" {
		t.Errorf("a stuck launch comes first, as waiting does: %+v", s)
	}
	if !strings.Contains(out.String(), `"status": "starting"`) || !strings.Contains(out.String(), `"tty": "/dev/ttys070"`) {
		t.Errorf("field names are the interface: %s", out.String())
	}

	out.Reset()
	RunSessions(nil, &out, &errs, load)
	for _, want := range []string{"made-up-stuck · starting 5m: no session registered yet, most likely a folder-trust question, in its tab (/dev/ttys070)",
		"made-up-fresh · starting", "in its tab (/dev/ttys071)"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("text lacks %q:\n%s", want, out.String())
		}
	}

	text, err := Call("list_sessions", nil, load)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Starting (launched or resumed, no session registered yet):") || !strings.Contains(text, "- made-up-stuck (claude, /w/app): starting 5m") ||
		!strings.Contains(text, "- made-up-fresh (codex, /w/other)") || strings.Contains(text, "- made-up-running") {
		t.Errorf("list_sessions lists the launches still starting first:\n%s", text)
	}
}

// A resume still starting in its tab (Enter in the list, ccs restart) is a
// starting row named after its conversation, standing for that session:
// ccs sessions --all shows no second, not-running row for it, and
// list_sessions and session_triage list it too.
func TestSessionsListResumesStillStarting(t *testing.T) {
	now := time.Now()
	old, oldLive := startingTabs, liveSessions
	t.Cleanup(func() { startingTabs, liveSessions = old, oldLive })
	startingTabs = func() []sessions.StartingTab {
		return []sessions.StartingTab{{SessionID: "sess-made-up", PID: 80, Kind: "claude", TTY: "/dev/ttys080", Since: now.Add(-5 * time.Minute)}}
	}
	oldAsks := resumeAsks
	t.Cleanup(func() { resumeAsks = oldAsks })
	resumeAsks = func(pid int, c transcript.Conversation, cwd string) sessions.StartQuestion {
		if pid != 80 || c.SessionID != "sess-made-up" || cwd != "/w/app" {
			t.Errorf("asked of pid %d, %q in %q", pid, c.SessionID, cwd)
		}
		return sessions.AsksAccount
	}
	liveSessions = func() map[string]sessions.LiveSession { return nil }
	convs := []transcript.Conversation{{SessionID: "sess-made-up", Title: "made-up-resume", IsCustomTitle: true, Cwd: "/w/app",
		FirstTimestamp: "2026-11-02T10:00:00Z", LastTimestamp: "2026-11-02T10:00:00Z", Messages: []transcript.Message{{Role: "user", Text: "hello"}}}}
	load := func() ([]transcript.Conversation, error) { return convs, nil }

	var out, errs strings.Builder
	if code := RunSessions([]string{"--json", "--all"}, &out, &errs, load); code != 0 {
		t.Fatalf("exit %d: %s", code, errs.String())
	}
	var got struct {
		Sessions []SessionRow `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil || len(got.Sessions) != 1 {
		t.Fatalf("one row for the session, starting: %v\n%s", err, out.String())
	}
	if s := got.Sessions[0]; s.Name != "made-up-resume" || s.Session != "sess-made-up" || s.Status != "starting" || s.TTY != "/dev/ttys080" || s.Cwd != "/w/app" || !s.Live {
		t.Errorf("the resume's row: %+v", s)
	}

	out.Reset()
	RunSessions(nil, &out, &errs, load)
	if !strings.Contains(out.String(), "made-up-resume · starting 5m: no session registered yet, most likely the question whether to continue a session that belongs to another account, in its tab (/dev/ttys080)") ||
		!strings.Contains(out.String(), "resuming session sess-made-up · /w/app") {
		t.Errorf("text:\n%s", out.String())
	}

	text, err := Call("list_sessions", json.RawMessage(`{"live_only":true}`), load)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Starting (launched or resumed, no session registered yet):") || !strings.Contains(text, "- made-up-resume (claude, /w/app): starting 5m") ||
		!strings.Contains(text, "belongs to another account") ||
		!strings.Contains(text, "resuming session sess-made-up") {
		t.Errorf("list_sessions lists it, live_only too:\n%s", text)
	}

	defer stubOwned(nil)()
	rows := TriageRows(convs, nil, now, DefaultStallAfter)
	if len(rows) != 1 || rows[0].Name != "made-up-resume" || rows[0].Session != "sess-made-up" || rows[0].Bucket != BucketWaitingOnUser || rows[0].Status != "starting" ||
		!strings.Contains(rows[0].Reason, "most likely the question whether to continue a session that belongs to another account") {
		t.Errorf("session_triage: a resume stuck past the grace waits on the user: %+v", rows)
	}

	// Once it registers it is an ordinary running session: no starting row.
	liveSessions = func() map[string]sessions.LiveSession {
		return map[string]sessions.LiveSession{"sess-made-up": {PID: 1, Stat: sessions.SessionStat{Status: "idle", Name: "made-up-resume"}}}
	}
	if text, _ := Call("list_sessions", nil, load); strings.Contains(text, "Starting (") {
		t.Errorf("a session running has no starting line:\n%s", text)
	}
}

// A resume whose conversation the caller didn't load (a live-only load) is
// named from its own transcript, else by its id.
func TestStartingNamedParsesMissingConversations(t *testing.T) {
	old, oldConvs := startingTabs, startingConvs
	t.Cleanup(func() { startingTabs, startingConvs = old, oldConvs })
	startingTabs = func() []sessions.StartingTab {
		return []sessions.StartingTab{{SessionID: "sess-a"}, {SessionID: "sess-b"}, {Name: "made-up-restart", SessionID: "sess-c"}, {Name: "made-up-new"}}
	}
	var asked []string
	startingConvs = func(ids []string) []transcript.Conversation {
		asked = ids
		return []transcript.Conversation{{SessionID: "sess-a", Title: "made-up-a", IsCustomTitle: true, Cwd: "/w/a"}}
	}
	tabs := startingNamed(nil)
	if fmt.Sprint(asked) != "[sess-a sess-b sess-c]" {
		t.Errorf("parses only the resumes' conversations: %v", asked)
	}
	if tabs[0].Name != "made-up-a" || tabs[0].Cwd != "/w/a" || tabs[1].Name != "sess-b" || tabs[2].Name != "made-up-restart" || tabs[3].Name != "made-up-new" {
		t.Errorf("named: %+v", tabs)
	}
}

func TestListSessionsFreshCodexChild(t *testing.T) {
	dir := t.TempDir()
	old, oldLive := sessions.ParentsPath, liveSessions
	t.Cleanup(func() { sessions.ParentsPath, liveSessions = old, oldLive })
	sessions.ParentsPath = func() string { return filepath.Join(dir, "parents.json") }
	if err := os.WriteFile(sessions.ParentsPath(), []byte(`{"parents":{"sprout":{"child":"sprout","parent":"garden","at":"2026-11-10T10:00:00Z"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	convs, live := statusConvs(t, time.Now())
	live["s-new"] = sessions.LiveSession{PID: 14, Codex: true, Stat: sessions.SessionStat{Name: "sprout", Cwd: "/code/green", Status: "busy"}}
	liveSessions = func() map[string]sessions.LiveSession { return live }
	load := func() ([]transcript.Conversation, error) { return convs, nil }
	check := func(args, want string) {
		t.Helper()
		got, err := Call("list_sessions", json.RawMessage(args), load)
		if err != nil || !strings.HasPrefix(got, want) {
			t.Fatalf("%s: %v\n%s", args, err, got)
		}
		if want == "1 sessions" {
			for _, part := range []string{"kind codex · session s-new", "parent: garden", "live: busy"} {
				if !strings.Contains(got, part) {
					t.Errorf("missing %q in %s", part, got)
				}
			}
		}
	}
	const query = `{"parent":"garden","live_only":true,"limit":1}`
	check(query, "1 sessions")
	check(`{"parent":"garden","project":"green"}`, "1 sessions")
	check(`{"parent":"garden","project":"other"}`, "0 sessions")
	delete(live, "s-new")
	convs = append(convs, transcript.Conversation{SessionID: "s-new", Title: "sprout", Kind: transcript.KindCodex})
	check(query, "0 sessions")
}

// A claude -p run that keeps no transcript is a script's, however it is
// named: ccs sessions, list_sessions and triage leave it out as the list
// does, unless headless runs are asked for. A session of yours with nothing
// written yet still shows.
func TestScriptRunWithNoTranscriptIsLeftOut(t *testing.T) {
	oldLive, oldTabs := liveSessions, startingTabs
	t.Cleanup(func() { liveSessions, startingTabs = oldLive, oldTabs })
	startingTabs = func() []sessions.StartingTab { return nil }
	liveSessions = func() map[string]sessions.LiveSession {
		return map[string]sessions.LiveSession{
			"s-script": {PID: 1, Entrypoint: "sdk-cli", Stat: sessions.SessionStat{Status: "busy", Name: "made-up-script"}},
			"s-mine":   {PID: 2, Entrypoint: "cli", Stat: sessions.SessionStat{Status: "busy", Name: "made-up-session"}},
		}
	}
	load := func() ([]transcript.Conversation, error) { return nil, nil }
	run := func(args ...string) string {
		var out, errs strings.Builder
		if code := RunSessions(args, &out, &errs, load); code != 0 {
			t.Fatalf("ccs sessions %v: %d %s", args, code, errs.String())
		}
		return out.String()
	}
	tool := func(name, args string) string {
		out, err := Call(name, []byte(args), load)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return out
	}
	for what, c := range map[string]struct {
		text   string
		script bool
	}{
		"ccs sessions":                   {run(), false},
		"ccs sessions --all":             {run("--all"), true},
		"ccs sessions --triage":          {run("--triage"), false},
		"list_sessions":                  {tool("list_sessions", `{}`), false},
		"list_sessions live_only":        {tool("list_sessions", `{"live_only":true}`), false},
		"list_sessions include_headless": {tool("list_sessions", `{"include_headless":true}`), true},
		"session_triage":                 {tool("session_triage", `{}`), false},
	} {
		if strings.Contains(c.text, "made-up-script") != c.script || !strings.Contains(c.text, "made-up-session") {
			t.Errorf("%s: the script shown %v, want %v:\n%s", what, !c.script, c.script, c.text)
		}
	}
}
