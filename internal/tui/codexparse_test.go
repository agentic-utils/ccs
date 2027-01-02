package tui

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// codexFixture is a rollout in the real format with invented content.
func codexFixture(t *testing.T, thread, cwd string, source any, extra ...string) string {
	t.Helper()
	src, _ := json.Marshal(source)
	roots := ""
	lines := []string{
		`{"timestamp":"2026-11-03T10:00:00.000Z","type":"session_meta","payload":{"id":"` + thread + `","timestamp":"2026-11-03T10:00:00.000Z","cwd":"` + cwd + `","originator":"codex-tui","source":` + string(src) + roots + `}}`,
		`{"timestamp":"2026-11-03T10:00:01.000Z","type":"turn_context","payload":{"model":"gpt-6.1-sol","cwd":"` + cwd + `"}}`,
		`{"timestamp":"2026-11-03T10:00:01.000Z","type":"response_item","payload":{"type":"message","role":"developer","content":[{"type":"input_text","text":"<skills_instructions>x</skills_instructions>"}]}}`,
		`{"timestamp":"2026-11-03T10:00:01.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"# AGENTS.md instructions for /w\n\nbe nice"},{"type":"input_text","text":"<environment_context>\n<cwd>/w</cwd>\n</environment_context>"}]}}`,
		`{"timestamp":"2026-11-03T10:00:02.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"open a pull request for the flux capacitor"}]}}`,
		`{"timestamp":"2026-11-03T10:00:02.500Z","type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}`,
		`{"timestamp":"2026-11-03T10:00:03.000Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","command":["/bin/zsh","-lc","gh pr create --fill"],"aggregated_output":"https://github.com/o/r/pull/7\n"}}}`,
		`{"timestamp":"2026-11-03T10:00:03.500Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","command":["/bin/zsh","-lc","gh search prs"],"aggregated_output":"https://github.com/o/r/pull/8\n"}}}`,
		`{"timestamp":"2026-11-03T10:00:04.000Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Opened the capacitor PR."}]}}`,
		`{"timestamp":"2026-11-03T10:00:04.500Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":900,"cached_input_tokens":600,"output_tokens":50},"last_token_usage":{"input_tokens":42000},"model_context_window":475000}}}`,
		`{"timestamp":"2026-11-03T10:00:05.000Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"t1"}}`,
	}
	lines = append(lines, extra...)
	dir := filepath.Join(transcript.CodexHome(), "sessions", "2026", "11", "03")
	os.MkdirAll(dir, 0o755)
	path := filepath.Join(dir, "rollout-2026-11-03T10-00-00-"+thread+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		os.RemoveAll(filepath.Join(transcript.CodexHome(), "sessions"))
		os.Remove(filepath.Join(transcript.CodexHome(), "session_index.jsonl"))
	})
	return path
}

const (
	cxA = "01a1a103-0221-75b2-86f5-7662d5bc71c7"
	cxB = "01a1a104-555b-7833-a5f9-ceb4180957c2"
)

func TestCodexRolloutParses(t *testing.T) {
	path := codexFixture(t, cxA, "/w/flux", "cli")
	os.WriteFile(filepath.Join(transcript.CodexHome(), "session_index.jsonl"), []byte(`{"id":"`+cxA+`","thread_name":"Old name"}`+"\n"+`{"id":"`+cxA+`","thread_name":"Flux PR"}`+"\n"), 0o644)
	c, err := transcript.ParseCodexFile(path, time.Time{}, 0)
	if err != nil || c == nil {
		t.Fatalf("parse: %v %v", c, err)
	}
	if c.Kind != transcript.KindCodex || c.SessionID != cxA || c.Cwd != "/w/flux" || c.ActiveModel != "gpt-6.1-sol" {
		t.Errorf("identity: %+v", c)
	}
	if len(c.Messages) != 2 || c.Messages[0].Text != "open a pull request for the flux capacitor" || c.Messages[1].Role != "assistant" {
		t.Errorf("only typed and replied text, harness blocks left out: %+v", c.Messages)
	}
	if c.ContextTokens != 42000 || c.WindowSize() != 475000 {
		t.Errorf("context from the last token count, window as stated: %d of %d", c.ContextTokens, c.WindowSize())
	}
	if !slices.Equal(c.PRs, []string{"https://github.com/o/r/pull/7"}) {
		t.Errorf("a PR gh pr create printed, not one a search mentioned: %v", c.PRs)
	}
	if c.Title != "Flux PR" || c.IsCustomTitle || c.Spawned || c.CodexBusy {
		t.Errorf("title from the index (latest wins), interactive, turn finished: %+v", c)
	}
	if !strings.Contains(c.SearchLower, "codex") {
		t.Error("searching codex finds every Codex session")
	}
	if st := sessions.CodexStat(path); st.Status != "idle" {
		t.Errorf("a finished turn is idle: %+v", st)
	}
	// A turn that's started and not finished is busy.
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"timestamp":"2026-11-03T10:01:00.000Z","type":"event_msg","payload":{"type":"task_started","turn_id":"t2"}}` + "\n")
	f.Close()
	if st := sessions.CodexStat(path); st.Status != "busy" {
		t.Errorf("an unfinished turn is busy: %+v", st)
	}
	if c, _ := transcript.ParseCodexFile(path, time.Time{}, 0); c == nil || !c.CodexBusy {
		t.Error("the parse sees the unfinished turn too")
	}
}

func TestCodexLaunchNameAndNesting(t *testing.T) {
	// ccs launch's folder among the workspace roots names the session.
	dir := filepath.Join(state.LaunchDir(), "flux-fixer")
	path := codexFixture(t, cxA, "/w", "cli")
	data, _ := os.ReadFile(path)
	os.WriteFile(path, []byte(strings.Replace(string(data), `"source":"cli"`, `"source":"cli","runtime_workspace_roots":["/w","`+dir+`"]`, 1)), 0o644)
	if c, _ := transcript.ParseCodexFile(path, time.Time{}, 0); c == nil || c.Title != "flux-fixer" || !c.IsCustomTitle {
		t.Errorf("a launched session goes by its launch name: %+v", c)
	}
	// A subagent nests under its parent thread; an exec run is spawned.
	sub := codexFixture(t, cxB, "/w", map[string]any{"subagent": map[string]any{"thread_spawn": map[string]any{"parent_thread_id": cxA, "depth": 1}}})
	c, _ := transcript.ParseCodexFile(sub, time.Time{}, 0)
	if c == nil || !c.Spawned || c.ParentID != cxA {
		t.Fatalf("subagent: %+v", c)
	}
	var m model
	if p := m.spawnParent(*c); p != cxA {
		t.Errorf("a subagent's parent is its parent thread: %q", p)
	}
}

func TestCodexExecNestsUnderTheClaudeSessionThatRanIt(t *testing.T) {
	start := time.Now().Add(-time.Hour).UTC()
	child := transcript.Conversation{SessionID: cxA, Kind: transcript.KindCodex, Spawned: true, FirstTimestamp: start.Format(time.RFC3339),
		Messages: []transcript.Message{{Role: "user", Text: "Review the flux capacitor diff for safety problems please"}}}
	if !transcript.IsSpawn(`codex exec -s read-only "Review the flux capacitor diff for safety problems please"`) {
		t.Fatal("codex exec is a spawn")
	}
	parent := transcript.Conversation{SessionID: "claude1", Spawns: []transcript.SpawnCmd{{Ts: start.Add(-30 * time.Second).Format(time.RFC3339), Text: transcript.SpawnText(`codex exec -s read-only "Review the flux capacitor diff for safety problems please"`)}}}
	if p := findSpawnParent(child, buildItems([]transcript.Conversation{parent, child})); p != "claude1" {
		t.Errorf("an exec run nests under the session whose Bash ran it: %q", p)
	}
}

// codex-delegate runs codex-run.sh -f prompt.md, often from a subagent, so
// the prompt is on no command line: the run goes to the session whose own or
// subagent's Bash started codex closest before it began.
func TestCodexExecFromAPromptFileNestsByTime(t *testing.T) {
	start := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	at := func(d time.Duration) string { return start.Add(d).Format(time.RFC3339) }
	child := transcript.Conversation{SessionID: cxA, Kind: transcript.KindCodex, CodexExec: true, Spawned: true, FirstTimestamp: at(0),
		Messages: []transcript.Message{{Role: "user", Text: "Adversarially review the uncommitted plan"}}}
	run := `~/.claude/plugins/cache/x/skills/codex-delegate/codex-run.sh -o "$OUT" -e high -f prompt.md`
	if !transcript.IsSpawn(run) || !transcript.StartsCodex(run) {
		t.Fatal("codex-run.sh starts codex")
	}
	dir := t.TempDir()
	conv := func(id string, spawnAt time.Duration) transcript.Conversation {
		return transcript.Conversation{SessionID: id, FilePath: filepath.Join(dir, id+".jsonl"), FirstTimestamp: at(-time.Hour), LastTimestamp: at(time.Minute),
			Spawns: []transcript.SpawnCmd{{Ts: at(spawnAt), Text: transcript.SpawnText(run)}}}
	}
	far, near := conv("far", -40*time.Second), conv("near", -3*time.Second)
	if p := findSpawnParent(child, buildItems([]transcript.Conversation{far, near, child})); p != "near" {
		t.Errorf("the closest codex start wins: %q", p)
	}
	if p := findSpawnParent(child, buildItems([]transcript.Conversation{conv("old", -5*time.Minute), child})); p != "" {
		t.Errorf("a codex start too long before isn't its parent: %q", p)
	}

	// From a subagent's transcript.
	quiet := transcript.Conversation{SessionID: "quiet", FilePath: filepath.Join(dir, "quiet.jsonl"), FirstTimestamp: at(-time.Hour), LastTimestamp: at(time.Minute)}
	sub := filepath.Join(dir, "quiet", "subagents")
	os.MkdirAll(sub, 0o755)
	line, _ := json.Marshal(map[string]any{"timestamp": at(-2 * time.Second), "message": map[string]any{"content": []map[string]any{{"type": "tool_use", "name": "Bash", "input": map[string]string{"command": run}}}}})
	os.WriteFile(filepath.Join(sub, "agent-1.jsonl"), append(line, '\n'), 0o644)
	if p := findSpawnParent(child, buildItems([]transcript.Conversation{far, quiet, child})); p != "quiet" {
		t.Errorf("a subagent's codex start counts for its session: %q", p)
	}

	// A Codex TUI session isn't an exec run: no time match.
	tui := child
	tui.CodexExec = false
	if p := findSpawnParent(tui, buildItems([]transcript.Conversation{near, tui})); p != "" {
		t.Errorf("only an exec run is matched by time: %q", p)
	}
}

func TestCodexSessionsInTheScan(t *testing.T) {
	codexFixture(t, cxA, "/w", "cli")
	old := transcript.GetProjectsDir
	projects := t.TempDir()
	transcript.GetProjectsDir = func() string { return projects }
	defer func() { transcript.GetProjectsDir = old }()
	convs, err := transcript.GetConversations(time.Time{}, 0, nil)
	if err != nil || len(convs) != 1 || convs[0].Kind != transcript.KindCodex {
		t.Fatalf("Codex sessions are listed with Claude's: %v %+v", err, convs)
	}
}

func TestCodexLiveSessionsFromProcesses(t *testing.T) {
	path := codexFixture(t, cxA, "/w/flux", "cli")
	codexFixture(t, cxB, "/w/other", "cli")
	oldPS, oldStart, oldCwd := proc.PsAll, proc.ProcessStartTimes, transcript.CodexProcCwd
	defer func() { proc.PsAll, proc.ProcessStartTimes, transcript.CodexProcCwd = oldPS, oldStart, oldCwd }()
	proc.PsAll = func() (string, error) {
		return strings.Join([]string{
			"100 ttys001  /opt/homebrew/bin/codex",                             // a TUI: its thread from its folder
			"101 ttys002  codex resume " + cxB,                                 // a resume names its thread
			"102 ??       /x/codex app-server --listen unix://",                // the daemon
			"103 ttys003  codex exec 'one-off'",                                // headless
			"104 ttys004  /usr/bin/vim codex",                                  // not codex
			"105 ttys005  /opt/homebrew/bin/codex -s workspace-write -a never", // a TUI with no turn yet in its folder
		}, "\n"), nil
	}
	started := time.Now().Add(-time.Hour)
	os.Chtimes(path, time.Now(), time.Now())
	proc.ProcessStartTimes = func(pids map[string]int) map[int]time.Time {
		out := map[int]time.Time{}
		for _, p := range pids {
			out[p] = started
		}
		return out
	}
	transcript.CodexProcCwd = func(pid int) string {
		if pid == 100 {
			return "/w/flux"
		}
		return "/w/empty"
	}
	sessions.CodexLiveCache.Lock()
	sessions.CodexLiveCache.Out = nil
	sessions.CodexLiveCache.Unlock()
	live := sessions.CodexLiveSessions()
	if len(live) != 2 || live[cxA].PID != 100 || live[cxB].PID != 101 || !live[cxA].Codex {
		t.Errorf("two TUIs on two threads, servers and exec runs left out: %+v", live)
	}
	if live[cxA].Stat.Status != "idle" {
		t.Errorf("status from its rollout: %+v", live[cxA].Stat)
	}
}

func TestCodexRowsAndPreview(t *testing.T) {
	conv := transcript.Conversation{SessionID: cxA, Kind: transcript.KindCodex, Title: "flux", Cwd: "/w/flux", ActiveModel: "gpt-6.1-sol", ContextTokens: 1000, Window: 475000,
		LastTimestamp: time.Now().UTC().Format(time.RFC3339), Messages: []transcript.Message{{Role: "user", Text: "x"}}}
	m := initialModel(buildItems([]transcript.Conversation{conv, {SessionID: "c1", Title: "claude one", Messages: []transcript.Message{{Role: "user", Text: "y"}}}}), "", nil)
	m.width, m.height = 140, 30
	m.live = map[string]bool{cxA: true}
	v := strip2(m.View())
	if !regexp.MustCompile(` ⬡ . flux`).MatchString(v) || !strings.Contains(v, " ✻ · claude one") || !strings.Contains(v, "codex · ") {
		t.Errorf("each row carries its agent's glyph, and a Codex row says codex:\n%s", v)
	}
	if !strings.Contains(v, "Agent:   ⬡ codex") || !strings.Contains(v, "of 475k") {
		t.Errorf("the preview names the agent and the window it states:\n%s", v)
	}
	for _, g := range []string{"✻", "⬡"} {
		if ansi.StringWidth(g) != 1 {
			t.Errorf("%s must be one cell wide", g)
		}
	}
	// The sidebar's rows stay aligned whatever the agent.
	a, b := m.sidebarRow(m.filtered[0], true, 40), m.sidebarRow(m.filtered[1], true, 40)
	if ansi.StringWidth(a[0]) != ansi.StringWidth(b[0]) {
		t.Errorf("rows differ in width: %d and %d", ansi.StringWidth(a[0]), ansi.StringWidth(b[0]))
	}
}

func TestCodexSessionsRefuseRenameDeletePrune(t *testing.T) {
	conv := transcript.Conversation{SessionID: cxA, Kind: transcript.KindCodex, FilePath: "/nowhere", Messages: []transcript.Message{{Role: "user", Text: "x"}}}
	{
		m := initialModel(buildItems([]transcript.Conversation{conv}), "", nil)
		m, _ = chord(m, "d")
		if len(m.undos) != 0 || !strings.Contains(m.errorMsg, "Codex") {
			t.Errorf("delete: %q", m.errorMsg)
		}
	}
	for _, letter := range []rune{'e', 'x'} {
		m := initialModel(buildItems([]transcript.Conversation{conv}), "", nil)
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlX})
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{letter}})
		if m.renaming || len(m.shrinking) != 0 || !strings.Contains(m.errorMsg, "Codex") {
			t.Errorf("^X %c: %q", letter, m.errorMsg)
		}
	}
}

func TestCodexResumeAndSend(t *testing.T) {
	conv := transcript.Conversation{SessionID: cxA, Kind: transcript.KindCodex}
	args := strings.Join(transcript.CodexResumeArgs("codex", conv, false), " ")
	if !strings.HasPrefix(args, "codex resume "+cxA+" -s workspace-write -a on-request -c sandbox_workspace_write.network_access=true -c sandbox_workspace_write.writable_roots=[") ||
		strings.Contains(args, "--add-dir") {
		t.Errorf("resume with ccs launch's sandbox, its folders as writable_roots (codex resume refuses --add-dir): %s", args)
	}
	if args := transcript.CodexResumeArgs("codex", conv, true); args[1] != "fork" {
		t.Errorf("a fork: %v", args)
	}
	var got []string
	old := sessions.CodexQueue
	sessions.CodexQueue = func(thread, text string) error { got = []string{thread, text}; return nil }
	defer func() { sessions.CodexQueue = old }()
	note, err := sessions.DeliverCodex(cxA, "flux", "carry on")
	if err != nil || !slices.Equal(got, []string{cxA, "carry on"}) || !strings.Contains(note, "codex queue") {
		t.Errorf("the message box queues into the thread: %v %q %v", got, note, err)
	}
	if h := mcp.Header(transcript.Conversation{SessionID: cxA, Kind: transcript.KindCodex, Cwd: "/w"}); !strings.Contains(h, "kind codex") || !strings.Contains(h, "codex resume "+cxA) {
		t.Errorf("MCP says it's Codex and how to resume it:\n%s", h)
	}
}

func TestCodexUsageIsPricedPerRequest(t *testing.T) {
	tc := func(in, cached, write, out, reasoning int) string {
		return fmt.Sprintf(`{"timestamp":"2026-11-03T10:00:06.000Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":%d,"cached_input_tokens":%d,"cache_write_input_tokens":%d,"output_tokens":%d,"reasoning_output_tokens":%d},"model_context_window":475000}}}`, in, cached, write, out, reasoning)
	}
	// The fixture's own event: 42000 input, nothing cached, no output.
	path := codexFixture(t, cxA, "/w", "cli",
		tc(100_000, 80_000, 10_000, 2_000, 500), // standard tier
		tc(300_000, 200_000, 0, 1_000, 0),       // over 272K: the long-context tier
		`{"timestamp":"2026-11-03T10:00:07.000Z","type":"turn_context","payload":{"model":"gpt-unknown","cwd":"/w"}}`,
		tc(1_000, 0, 0, 10, 0), // a model with no price: tokens, no cost
	)
	c, err := transcript.ParseCodexFile(path, time.Time{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := (42_000*2.0)/1e6 + // fixture: fresh input at $2
		(10_000*2.0+80_000*0.10+10_000*2.50+2_000*10.0)/1e6 + // standard
		(100_000*4.0+200_000*0.20+1_000*15.0)/1e6 // long context
	if math.Abs(c.Cost-want) > 1e-9 || !c.Unpriced {
		t.Errorf("cost %.6f, want %.6f; unpriced %v", c.Cost, want, c.Unpriced)
	}
	u := c.Usage
	if u.Input != 42_000+10_000+100_000+1_000 || u.CacheRead != 280_000 || u.Cache5m != 10_000 || u.Output != 3_010 || c.Reasoning != 500 {
		t.Errorf("usage summed over requests: %+v reasoning %d", u, c.Reasoning)
	}
	line := strings.Join((&model{}).sessionStats(*c), "\n")
	if !strings.Contains(strip2(line), "out 3k (reasoning 500)") || !strings.Contains(line, "some usage on a model with no price") {
		t.Errorf("Tokens line: %q", strip2(line))
	}
	c.Cost, c.ActiveModel = 0, "gpt-unknown"
	if line := strip2(strings.Join((&model{}).sessionStats(*c), "\n")); !strings.Contains(line, "no price for gpt-unknown") || strings.Contains(line, "$") {
		t.Errorf("no cost guessed: %q", line)
	}
}

func TestCodexToolCallsInPreview(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout-2026-11-03T10-00-00-tools.jsonl")
	lines := []string{
		`{"timestamp":"2026-11-03T10:00:00.000Z","type":"session_meta","payload":{"id":"tools","cwd":"/code/x","source":"cli"}}`,
		`{"timestamp":"2026-11-03T10:00:01.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"go"}]}}`,
		`{"timestamp":"2026-11-03T10:00:02.000Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","command":["/bin/zsh","-lc","pwd\n  git status"],"aggregated_output":"/code/x\n"}}}`,
		`{"timestamp":"2026-11-03T10:00:03.000Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"McpToolCall","server":"ccs","tool":"list_prs","arguments":{"query":"mine"}}}}`,
		`{"timestamp":"2026-11-03T10:00:04.000Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"FileChange","changes":{"/code/x/a.go":{"type":"add","content":"secret body"}}}}}`,
		`{"timestamp":"2026-11-03T10:00:05.000Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"Extension","kind":"web.search","query":"go wrap"}}}`,
		`{"timestamp":"2026-11-03T10:00:06.000Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"Reasoning"}}}`,
		`{"timestamp":"2026-11-03T10:00:07.000Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}}`,
		`{"timestamp":"2026-11-03T10:00:08.000Z","type":"event_msg","payload":{"type":"task_complete","duration_ms":48010}}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	conv, err := transcript.ParseCodexFile(path, time.Time{}, 0)
	if err != nil || conv == nil {
		t.Fatalf("parse: %v %v", conv, err)
	}
	if len(conv.Messages) != 2 {
		t.Errorf("tool calls must stay out of Messages: %+v", conv.Messages)
	}
	plain := strip2(strings.Join(buildPreviewLines(*conv, "", 80), "\n"))
	for _, want := range []string{"❯ go", "    ● Shell(pwd\n        git status)", "● ccs - list_prs (MCP)(mine)", "● Edit(/code/x/a.go)", "● WebSearch(go wrap)", "● done", "  ⬡ 48s · " + transcript.FormatTimestamp("2026-11-03T10:00:08Z")[11:]} {
		if !strings.Contains(plain, want) {
			t.Errorf("missing %q:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "secret body") || strings.Contains(plain, "Reasoning") {
		t.Errorf("only the path of a file change, and no non-tool items:\n%s", plain)
	}
}

// An agent-team teammate nests under its team's lead: the lead its team's
// config names, else, the config gone, the session the team's name points at.
func TestTeammateNestsUnderItsLead(t *testing.T) {
	old := transcript.TeamsDir
	dir := t.TempDir()
	transcript.TeamsDir = func() string { return dir }
	t.Cleanup(func() { transcript.TeamsDir = old })
	lead := transcript.Conversation{SessionID: "f3356504-9a4c-435e-ac3a-771f5928bac3", Title: "orchestrator"}
	mate := transcript.Conversation{SessionID: "35494c10-d3f0-4c9f-b7e3-c2c34da967be", Spawned: true, Team: "session-f3356504"}
	var m model
	m.items = buildItems([]transcript.Conversation{lead, mate})
	if p := m.spawnParent(mate); p != lead.SessionID {
		t.Errorf("no config: the session the team's name points at: %q", p)
	}

	other := transcript.Conversation{SessionID: "76f154c8-0000-0000-0000-000000000000", Title: "ccs-orchestrator"}
	os.MkdirAll(filepath.Join(dir, "session-f3356504"), 0o755)
	os.WriteFile(filepath.Join(dir, "session-f3356504", "config.json"), []byte(`{"leadSessionId":"`+other.SessionID+`"}`), 0o644)
	var m2 model
	m2.items = buildItems([]transcript.Conversation{lead, other, mate})
	if p := m2.spawnParent(mate); p != other.SessionID {
		t.Errorf("the config's leadSessionId wins: %q", p)
	}
}

// A codex TUI's folder (lsof) is looked up once its thread is found there,
// not every tick, while the same process runs; the thread itself is still
// the newest rollout in that folder each time, so /new moves to the new one.
// A TUI with no thread yet, and a new process on the same pid, are asked.
func TestCodexFolderLookedUpOncePerProcess(t *testing.T) {
	path := codexFixture(t, cxA, "/w/flux", "cli")
	oldPS, oldStart, oldCwd := proc.PsAll, proc.ProcessStartTimes, transcript.CodexProcCwd
	t.Cleanup(func() { proc.PsAll, proc.ProcessStartTimes, transcript.CodexProcCwd = oldPS, oldStart, oldCwd })
	proc.PsAll = func() (string, error) {
		return "100 ttys001  /opt/homebrew/bin/codex\n105 ttys005  /opt/homebrew/bin/codex\n", nil
	}
	started := time.Now().Add(-time.Hour)
	proc.ProcessStartTimes = func(pids map[string]int) map[int]time.Time {
		out := map[int]time.Time{}
		for _, p := range pids {
			out[p] = started
		}
		return out
	}
	os.Chtimes(path, time.Now(), time.Now())
	asked := map[int]int{}
	transcript.CodexProcCwd = func(pid int) string {
		asked[pid]++
		if pid == 100 {
			return "/w/flux"
		}
		return "/w/empty" // no turn yet: no thread
	}
	tick := func() map[string]sessions.LiveSession {
		sessions.CodexLiveCache.Lock()
		sessions.CodexLiveCache.Out = nil // past CodexLiveTTL
		sessions.CodexLiveCache.Unlock()
		return sessions.CodexLiveSessions()
	}
	for range 3 {
		if live := tick(); live[cxA].PID != 100 {
			t.Fatalf("pid 100 is on its thread: %+v", live)
		}
	}
	if asked[100] != 1 || asked[105] != 3 {
		t.Errorf("lsof ran %d times for a TUI on a known thread (want 1), %d for one with none (want 3)", asked[100], asked[105])
	}

	// /new in the same process: a newer rollout in its folder is its thread now.
	later := codexFixture(t, cxB, "/w/flux", "cli")
	os.Chtimes(later, time.Now().Add(time.Minute), time.Now().Add(time.Minute))
	if live := tick(); live[cxB].PID != 100 || asked[100] != 1 {
		t.Errorf("after /new the newest rollout is its thread, with no lsof: %+v, %d", live, asked[100])
	}

	// Another process on the same pid is looked up afresh.
	started = started.Add(time.Minute)
	tick()
	if asked[100] != 2 {
		t.Errorf("a new process on pid 100 wasn't looked up: %d", asked[100])
	}
}

func TestCodexRepeatedUsage(t *testing.T) {
	record := func(total int) string {
		return fmt.Sprintf(`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":%d},"last_token_usage":{"input_tokens":10000,"output_tokens":1000,"reasoning_output_tokens":400}}}}`, total)
	}
	path := codexFixture(t, cxA, "/work", "cli",
		`{"type":"turn_context","payload":{"model":"gpt-6.1-sol"}}`,
		record(10000), record(10000), record(20000), record(0), record(0))
	c, err := transcript.ParseCodexFile(path, time.Time{}, 0)
	if err != nil || c == nil {
		t.Fatalf("parse: %v", err)
	}
	// The fixture includes 42k input. Without totals there is no evidence of a repeat.
	if c.Usage.Input != 82000 || c.Usage.Output != 4000 || c.Reasoning != 1600 || math.Abs(c.Cost-0.204) > 1e-9 {
		t.Fatalf("usage %+v reasoning %d cost %f", c.Usage, c.Reasoning, c.Cost)
	}
}
