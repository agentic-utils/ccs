package sessions

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestRestartReportsOnlyRunningWork(t *testing.T) {
	r := newRestartFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	old := proc.ProcessStartTimes
	proc.ProcessStartTimes = func(map[string]int) map[int]time.Time { return map[int]time.Time{r.pid: now.Add(-time.Minute)} }
	t.Cleanup(func() { proc.ProcessStartTimes = old })
	f, err := os.OpenFile(r.transcript, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	task := func(id, kind, result string, at time.Time) {
		ts := at.Format(time.RFC3339)
		fmt.Fprintf(f, `{"type":"assistant","timestamp":%q,"message":{"role":"assistant","content":[{"type":"tool_use","id":%q,"name":%q,"input":{"description":%q}}]}}`+"\n", ts, id, kind, id)
		fmt.Fprintf(f, `{"type":"user","timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":%q,"content":%q}]}}`+"\n", ts, id, result)
	}
	task("build", "Bash", "Command running in background", now)
	task("watch", "Monitor", "Monitor started, expires in 15m", now)
	task("expired", "Monitor", "Monitor started, expires in 0m", now)
	task("previous", "Bash", "Command running in background", now.Add(-time.Hour))
	task("finished", "Bash", "Command running in background", now)
	fmt.Fprintln(f, `{"type":"user","message":{"role":"user","content":"<task-notification><tool-use-id>finished</tool-use-id><status>completed</status></task-notification>"}}`)
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(strings.TrimSuffix(r.transcript, ".jsonl"), "subagents")
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	transcript.SubagentsOf(transcript.Conversation{FilePath: r.transcript})
	for _, name := range []string{"review", "done"} {
		base := filepath.Join(dir, "agent-"+name)
		if err = os.WriteFile(base+".meta.json", []byte(fmt.Sprintf(`{"description":%q,"finished":%t}`, name, name == "done")), 0600); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(base+".jsonl", []byte(fmt.Sprintf(`{"timestamp":%q}`, now.Format(time.RFC3339))), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var early string
	msg, err := RestartSession(RestartOpts{Name: "worker", Force: true, OnStopped: func(s string) { early = s }})
	if err != nil {
		t.Fatal(err)
	}
	if early != "; 2 background tasks and 1 subagent stopped" || !strings.Contains(msg, "restarted worker"+early) {
		t.Fatalf("early %q, result %q", early, msg)
	}
	brief := r.launches[0].Brief
	for _, want := range []string{`bash "build"`, `monitor "watch"`, `subagent "review"`} {
		if !strings.Contains(brief, want) || strings.Contains(msg, want) {
			t.Fatalf("want %q only in brief: %q %q", want, brief, msg)
		}
	}
	for _, bad := range []string{"expired", "previous", "finished", "done"} {
		if strings.Contains(brief, bad) {
			t.Fatal(brief)
		}
	}
}

func TestRestartWorkBounds(t *testing.T) {
	var w restartWork
	if w.summary() != "" || w.brief() != "" {
		t.Fatal("empty restart changed")
	}
	w.add("monitor", "\x1b[31m<label>red\n- injected\t\"quote\"")
	for range 11 {
		w.add("subagent", strings.Repeat("界", 200))
	}
	b := w.brief()
	if strings.Count(b, "\n- ") != 10 || strings.Contains(b, "<label>") || strings.Contains(b, "\x1b") || !strings.Contains(b, `red - injected \"quote\"`) || strings.Contains(b, strings.Repeat("界", 161)) || !strings.HasSuffix(b, "2 more") || w.summary() != "; 1 background task and 11 subagents stopped" {
		t.Fatal(b, w.summary())
	}
}

func TestRestartCodexWork(t *testing.T) {
	codexHomeFor(t)
	t.Cleanup(transcript.ResetCodexSubagents)
	launchedWithSubagents(t, "worker", time.Now())
	appendEvent := func(id, text string) {
		t.Helper()
		f, err := os.OpenFile(transcript.CodexRollout(id), os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err = fmt.Fprintln(f, text); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{cxMain, cxSub, cxGuard} {
		appendEvent(id, `{"timestamp":"2026-12-17T06:51:00Z","type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}
{"timestamp":"2026-12-17T06:51:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"check widgets"}]}}`)
	}
	target := restartTarget{id: cxMain, codex: true}
	w := target.runningWork(time.Time{})
	if w.summary() != "; 1 subagent stopped" || !strings.Contains(w.brief(), "widgets") {
		t.Fatalf("%s %q", w.summary(), w.brief())
	}
	appendEvent(cxSub, `{"timestamp":"2026-12-17T06:51:02Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"t1"}}`)
	if w := target.runningWork(time.Time{}); w.summary() != "" {
		t.Fatalf("counted finished work: %q", w.brief())
	}
}
