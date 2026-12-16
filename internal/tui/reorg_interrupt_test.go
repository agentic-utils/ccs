package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// stubReorgModel swaps reorgModel and reorgAccount for the test.
func stubReorgModel(t *testing.T, f func(ctx context.Context, name, prompt string) ([]byte, error)) {
	t.Helper()
	oldModel, oldAcct := reorgModel, reorgAccount
	reorgModel, reorgAccount = f, func() string { return "cswap slot 1 · Example Org" }
	t.Cleanup(func() { reorgModel, reorgAccount = oldModel, oldAcct })
}

// An automatic update waits for a reorg that's planning or applying, and
// the offer says what Enter would cut off.
func TestReorgHoldsTheUpdate(t *testing.T) {
	m := treeModel(t)
	if why := m.updateBlocker(); why != "" {
		t.Fatalf("nothing running: %q", why)
	}
	m.reorgBusy = "planning"
	if why := m.updateBlocker(); why != "a reorg is running" {
		t.Errorf("planning blocks it: %q", why)
	}
	if why := m.waitReason(); why != "a reorg is running" {
		t.Errorf("the automatic update waits for it: %q", why)
	}
	if n := m.heldUpdateNote(); !strings.Contains(n, "cuts it off") || !strings.Contains(n, "nothing moves") {
		t.Errorf("the offer warns: %q", n)
	}
	m.reorgBusy = "reorganising"
	if why := m.updateBlocker(); why != "a reorg is running" {
		t.Errorf("applying blocks it: %q", why)
	}
	if n := m.heldUpdateNote(); !strings.Contains(n, "stops it part way") || !strings.Contains(n, "--undo") {
		t.Errorf("the offer warns while applying: %q", n)
	}
}

// Planning writes reorg-run.json while it runs, under this process's token,
// and clears it after, whether the plan comes back or not.
func TestReorgRunRecordWhilePlanning(t *testing.T) {
	os.Remove(reorgRunPath())
	t.Cleanup(func() { os.Remove(reorgRunPath()) })
	var during reorgRunRec
	stubReorgModel(t, func(ctx context.Context, name, prompt string) ([]byte, error) {
		during, _ = readReorgRun()
		return []byte(`{"type":"result","structured_output":{"topics":[]}}`), nil
	})
	if _, err := planReorg(nil); err != nil {
		t.Fatal(err)
	}
	if during.Phase != "planning" || during.Token != reorgToken || during.PID != os.Getpid() || !isReorgRun(during.Name) {
		t.Errorf("recorded while planning: %+v", during)
	}
	if _, ok := readReorgRun(); ok {
		t.Error("cleared once planning ends")
	}
	if msg := checkReorgRun(); msg != nil {
		t.Errorf("nothing left to report: %+v", msg)
	}
}

// A record another ccs left: cut off when its process is gone, or it is this
// pid from before a restart into an update (exec keeps the pid); left alone
// while the ccs that wrote it still runs, unless it's older than planning
// could take; never this process's own.
func TestReorgInterruptedAtStartup(t *testing.T) {
	t.Cleanup(func() { os.Remove(reorgRunPath()) })
	write := func(r reorgRunRec) {
		t.Helper()
		data, _ := json.Marshal(r)
		os.MkdirAll(filepath.Dir(reorgRunPath()), 0o700)
		if err := os.WriteFile(reorgRunPath(), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	os.Remove(state.ActivityLogPath)

	write(reorgRunRec{Name: "reorg-0101-120000", Phase: "planning", PID: os.Getpid(), Token: "before-the-restart", Started: now})
	msg, ok := checkReorgRun().(reorgInterruptedMsg)
	if !ok || !strings.Contains(msg.text, "reorg-0101-120000") || !strings.Contains(msg.text, "nothing moved") || !strings.Contains(msg.text, "^T M") {
		t.Fatalf("this pid before an update's restart: %+v", msg)
	}
	if _, ok := readReorgRun(); ok {
		t.Error("reported once: the record goes")
	}
	if log, _ := os.ReadFile(state.ActivityLogPath); !strings.Contains(string(log), "was cut off while planning") {
		t.Errorf("logged: %s", log)
	}
	m := treeModel(t)
	next, _ := m.Update(msg)
	if got := next.(model).errorMsg; got != msg.text {
		t.Errorf("shown as a note: %q", got)
	}

	write(reorgRunRec{Name: "reorg-1", Phase: "planning", PID: os.Getppid(), Token: "another-ccs", Started: now})
	if msg := checkReorgRun(); msg != nil {
		t.Errorf("another running ccs's reorg is its own: %+v", msg)
	}
	if _, ok := readReorgRun(); !ok {
		t.Error("and its record stays")
	}

	write(reorgRunRec{Name: "reorg-2", Phase: "planning", PID: os.Getppid(), Token: "another-ccs", Started: now.Add(-reorgTimeout - 2*time.Minute)})
	if _, ok := checkReorgRun().(reorgInterruptedMsg); !ok {
		t.Error("older than planning could take: its writer is gone and the pid was used again")
	}

	write(reorgRunRec{Name: "reorg-3", Phase: "reorganising", PID: 1 << 30, Token: "gone", Started: now})
	if msg, ok := checkReorgRun().(reorgInterruptedMsg); !ok || !strings.Contains(msg.text, "--undo") {
		t.Errorf("cut off while applying points at --undo: %+v", msg)
	}

	write(reorgRunRec{Name: "reorg-4", Phase: "planning", PID: os.Getpid(), Token: reorgToken, Started: now})
	if msg := checkReorgRun(); msg != nil {
		t.Errorf("this process's own run: %+v", msg)
	}
}

// Planning that runs past reorgTimeout is stopped, and says so in the TUI
// and the activity log, with nothing left behind.
func TestReorgTimeoutIsAClearFailure(t *testing.T) {
	m := treeModel(t)
	old := reorgTimeout
	reorgTimeout = 50 * time.Millisecond
	t.Cleanup(func() { reorgTimeout = old; os.Remove(reorgRunPath()) })
	stubReorgModel(t, func(ctx context.Context, name, prompt string) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	os.Remove(state.ActivityLogPath)
	_, err := planReorg(nil)
	if err == nil || !strings.Contains(err.Error(), "no plan after") || !strings.Contains(err.Error(), "nothing moved") {
		t.Fatalf("a clear failure: %v", err)
	}
	if log, _ := os.ReadFile(state.ActivityLogPath); !strings.Contains(string(log), "timed out after") {
		t.Errorf("logged: %s", log)
	}
	if _, ok := readReorgRun(); ok {
		t.Error("no record left behind")
	}
	m.reorgBusy = "planning"
	next, _ := m.Update(reorgPlannedMsg{err: err})
	m = next.(model)
	if m.reorgBusy != "" || !strings.Contains(m.errorMsg, "no plan after") {
		t.Errorf("the TUI stops saying planning and shows why: %q %q", m.reorgBusy, m.errorMsg)
	}
}

// The prompt asks about running sessions and those closed within
// reorgRecent, never subagent rows, headless runs or earlier reorg runs;
// an old closed parent of a kept session stays, for the tree above it.
func TestReorgRowsLeaveOutOldAndInternal(t *testing.T) {
	os.Remove(sessions.ParentsPath())
	t.Cleanup(func() { os.Remove(sessions.ParentsPath()) })
	sessions.SetParents([]sessions.ParentRec{{Child: "recent-worker", Parent: "old-hub"}})
	now := time.Now().UTC()
	ago := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }
	conv := func(id, title string, last time.Duration) transcript.Conversation {
		return transcript.Conversation{SessionID: id, Title: title, FirstTimestamp: ago(last + time.Hour), LastTimestamp: ago(last)}
	}
	sub := conv("agent-1", "a subagent", time.Minute)
	sub.Kind = transcript.KindSubagent
	headless := conv("headless-1", "", time.Minute)
	headless.Kind, headless.CodexExec = transcript.KindCodex, true
	convs := []transcript.Conversation{
		conv("live-old-0001", "live-old", 30*24*time.Hour),
		conv("recent-0001", "recent-worker", 2*24*time.Hour),
		conv("old-hub-0001", "old-hub", 20*24*time.Hour),
		conv("stale-0001", "stale", 8*24*time.Hour),
		conv("run-0001", "reorg-0101-120000", time.Minute),
		sub, headless,
	}
	rows, skip := reorgRows(convs, map[string]sessions.LiveSession{"live-old-0001": {PID: 7}})
	var names []string
	for _, r := range rows {
		names = append(names, r.Conv.Title)
	}
	if got := strings.Join(names, ","); got != "live-old,old-hub,recent-worker" {
		t.Errorf("live, recent and a recent one's parent, oldest first: %s", got)
	}
	if skip.Older != 1 || skip.OverCap != 0 {
		t.Errorf("one closed over %s: %+v", reorgDays(), skip)
	}
	p := checkPlan(reorgPlan{}, rows)
	p.skipped, p.account = skip, "cswap slot 1 · Example Org"
	lines := strings.Join(reorgLines(p), "\n")
	for _, want := range []string{"not asked about: 1 closed sessions quiet for over 7 days", "planned on cswap slot 1 · Example Org"} {
		if !strings.Contains(lines, want) {
			t.Errorf("popup lacks %q:\n%s", want, lines)
		}
	}
}

// A made-up list of 2,000 sessions (a few live, the rest closed over the
// last weeks, each with a long first prompt) keeps the prompt's rows under
// reorgPromptCap: every live one, then the newest closed ones, counting the
// rest.
func TestReorgPromptCap(t *testing.T) {
	os.Remove(sessions.ParentsPath())
	now := time.Now().UTC()
	live := map[string]sessions.LiveSession{}
	var convs []transcript.Conversation
	for i := range 2000 {
		id := fmt.Sprintf("%08d-0000-4000-8000-000000000000", i)
		last := now.Add(-time.Duration(i) * 10 * time.Minute) // i=0 newest; 2,000 over about 14 days
		c := transcript.Conversation{SessionID: id, Title: fmt.Sprintf("made-up-session-%d", i), Cwd: "/tmp/work/project-x",
			FirstTimestamp: last.Add(-time.Hour).Format(time.RFC3339), LastTimestamp: last.Format(time.RFC3339),
			Messages: []transcript.Message{{Role: "user", Text: strings.Repeat("look into the flaky export job again ", 10)}}}
		if i%100 == 99 {
			live[id] = sessions.LiveSession{PID: 1000 + i}
		}
		convs = append(convs, c)
	}
	rows, skip := reorgRows(convs, live)
	size := 0
	newest, oldestLive := false, 0
	for _, r := range rows {
		size += len(reorgLine(r))
		if r.Conv.SessionID == convs[0].SessionID {
			newest = true
		}
		if r.Live {
			oldestLive++
		}
	}
	if size > reorgPromptCap {
		t.Errorf("rows %d bytes, over the cap %d", size, reorgPromptCap)
	}
	if !newest || oldestLive != len(live) {
		t.Errorf("the newest closed one and every live one kept: newest %v, live %d of %d", newest, oldestLive, len(live))
	}
	if skip.OverCap == 0 || skip.Older == 0 || len(rows)+skip.OverCap+skip.Older != len(convs) {
		t.Errorf("the rest counted: %d rows, %+v", len(rows), skip)
	}
}

// A ccs started from a `cswap run` session carries that profile's
// CLAUDE_CONFIG_DIR: the planning run drops it, so it uses the login claude
// itself has now. Any other CLAUDE_CONFIG_DIR is the user's and stays.
func TestReorgEnvDropsACswapProfile(t *testing.T) {
	profile := t.TempDir()
	home := t.TempDir()
	old := sessions.ProfileHomes
	sessions.ProfileHomes = func() []string { return []string{profile} }
	t.Cleanup(func() { sessions.ProfileHomes = old })
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", profile+"/")
	env, cfg := reorgEnv()
	for _, kv := range env {
		if strings.HasPrefix(kv, "CLAUDE_CONFIG_DIR=") {
			t.Errorf("a cswap profile's config dir is dropped: %s", kv)
		}
	}
	if cfg != filepath.Join(home, ".claude.json") {
		t.Errorf("the account is read from the default login: %s", cfg)
	}

	mine := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", mine)
	env, _ = reorgEnv()
	found := false
	for _, kv := range env {
		found = found || kv == "CLAUDE_CONFIG_DIR="+mine
	}
	if !found {
		t.Error("a CLAUDE_CONFIG_DIR that isn't a cswap profile stays")
	}
}
