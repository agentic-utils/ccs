package mcp

import (
	"bufio"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// triageCase is one live session and the bucket it must land in.
type triageCase struct {
	id, status, waitingFor string
	idle                   time.Duration // in its status
	said                   string        // its last message, the session's
	pending                string        // a tool call still without a result: name and input
	tasks                  []transcript.BgTask
	scheds                 []transcript.Schedule
	prs                    []github.PRRow
	bucket, reason         string // reason: a part it must contain
}

func TestTriageBuckets(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	ts := func(ago time.Duration) string { return now.Add(-ago).UTC().Format(time.RFC3339) }
	pr := func(n, group, status string, blocked ...string) github.PRRow {
		return github.PRRow{PR: "https://github.com/o/r/pull/" + n, Group: group, Status: status, BlockedBy: blocked}
	}
	cases := []triageCase{
		{id: "menu", status: "waiting", waitingFor: "input needed", idle: 3 * time.Minute, pending: `AskUserQuestion {"questions":[{"question":"Which plan?","options":[{"label":"A"}]}]}`,
			bucket: BucketWaitingOnUser, reason: "asks you: Which plan?"},
		{id: "prompt", status: "waiting", waitingFor: "permission prompt", pending: `Bash {"command":"rm -rf build"}`,
			bucket: BucketWaitingOnUser, reason: "permission prompt: wants to use Bash rm -rf build"},
		{id: "asked", status: "idle", idle: 40 * time.Minute, said: "PR is green. Shall I merge it?",
			bucket: BucketWaitingOnUser, reason: "its last message asks: PR is green. Shall I merge it?"},
		{id: "run-cmd", status: "idle", idle: 3 * time.Hour, said: "The token lapsed. Please run `! glogin -S` and tell me when it's done.",
			bucket: BucketWaitingOnUser, reason: "asks you to run a command: Please run `! glogin -S` and tell me when it's done."},
		{id: "ready-pr", status: "idle", idle: time.Hour, said: "Opened the PR.", prs: []github.PRRow{pr("1", "ready", "ready to merge")},
			bucket: BucketWaitingOnUser, reason: "r#1 ready to merge: needs your go"},
		{id: "busy", status: "busy", idle: 5 * time.Minute, said: "All done.",
			bucket: BucketWorking, reason: "mid-turn for 5m"},
		{id: "busy-long", status: "busy", idle: 50 * time.Minute, said: "Running the build.",
			bucket: BucketWorking, reason: "mid-turn for 50m"},
		{id: "hung", status: "busy", idle: 50 * time.Hour, said: "Running the build.",
			bucket: BucketStalled, reason: "mid-turn for 2d with nothing written for 2d: hung, or stuck in a foreground command"},
		{id: "shell-task", status: "shell", idle: 50 * time.Hour, said: "The mail watcher is still running.", tasks: []transcript.BgTask{{ID: "b", Kind: "bash", Started: ts(time.Hour)}},
			bucket: BucketWaitingOnExternal, reason: "1 background task"},
		{id: "shell", status: "shell", idle: time.Hour, said: "Started the poll.",
			bucket: BucketWaitingOnExternal, reason: "a shell running in the background"},
		{id: "ci", status: "idle", idle: time.Hour, said: "Pushed; waiting on CI.", prs: []github.PRRow{pr("2", "waiting", "checks running")},
			bucket: BucketWaitingOnExternal, reason: "r#2 checks running"},
		{id: "review", status: "idle", idle: time.Hour, said: "Requested a review.", prs: []github.PRRow{pr("3", "waiting", "review required")},
			bucket: BucketWaitingOnExternal, reason: "r#3 review required"},
		{id: "depends", status: "idle", idle: time.Hour, said: "Waiting for the parent.", prs: []github.PRRow{pr("4", "waiting", "blocked: after r#3", "https://github.com/o/r/pull/3")},
			bucket: BucketWaitingOnExternal, reason: "r#4 blocked: after r#3"},
		{id: "task", status: "idle", idle: time.Hour, said: "Started the monitor.", tasks: []transcript.BgTask{{ID: "m", Kind: "monitor", Started: ts(time.Hour - time.Minute), Expires: now.Add(time.Hour)}},
			bucket: BucketWaitingOnExternal, reason: "1 background task"},
		{id: "workflow", status: "idle", idle: 2 * time.Hour, said: "Started the workflow. All done here.", tasks: []transcript.BgTask{{ID: "w", Kind: "workflow", Desc: "Bump the widget library", Started: ts(2 * time.Hour)}},
			bucket: BucketWaitingOnExternal, reason: "1 background task"},
		{id: "wakeup", status: "idle", idle: time.Hour, said: "Checking back later.", scheds: []transcript.Schedule{{Kind: "wakeup", Desc: "watching CI", Set: ts(time.Minute), Next: now.Add(20 * time.Minute)}},
			bucket: BucketWaitingOnExternal, reason: "wakes in 20m (watching CI)"},
		{id: "cron", status: "idle", idle: time.Hour, said: "Polling.", scheds: []transcript.Schedule{{ID: "c", Kind: "cron", Recurring: true, Desc: "Every 3 minutes: poll", Set: ts(time.Minute)}},
			bucket: BucketWaitingOnExternal, reason: "recurring cron (Every 3 minutes: poll)"},
		{id: "done", status: "idle", idle: 2 * time.Hour, said: "Merged and released v1.2.0. Nothing left to do.",
			bucket: BucketDone, reason: "says it's finished: Merged and released v1.2.0."},
		{id: "step-merged", status: "idle", idle: 2 * time.Hour, said: "The prerequisite has been merged. Next I'll update the application.",
			bucket: BucketStalled, reason: "idle 2h00m"},
		{id: "still-needs", status: "idle", idle: 2 * time.Hour, said: "Tests pass. The deployment still needs to be done.",
			bucket: BucketStalled, reason: "idle 2h00m"},
		{id: "offer-run", status: "idle", idle: 2 * time.Hour, said: "All done. You can run this in your terminal to see it.",
			bucket: BucketDone, reason: "says it's finished: All done."},
		{id: "offer-send", status: "idle", idle: 2 * time.Hour, said: "All done. Send me a message if anything breaks.",
			bucket: BucketDone, reason: "says it's finished: All done."},
		{id: "hands-over", status: "idle", idle: 2 * time.Hour, said: "All four PRs are merged, so nothing more is needed on them.\nThe only thing left is your infra PR. Send me the link once it's open.",
			bucket: BucketWaitingOnUser, reason: "waits on you: Send me the link once it's open."},
		{id: "step-finished", status: "idle", idle: 2 * time.Hour, said: "The backtest has now finished and it passed. Next up is the 23 Nov check",
			bucket: BucketStalled, reason: "idle 2h00m, nothing pending"},
		{id: "offer", status: "idle", idle: 2 * time.Hour, said: "That's everything. Let me know if you'd like the chart too",
			bucket: BucketDone, reason: "says it's finished: That's everything."},
		{id: "not-done", status: "idle", idle: 2 * time.Hour, said: "The migration is not done yet: half the rows remain.",
			bucket: BucketStalled, reason: "idle 2h00m, nothing pending"},
		{id: "done-with-pr", status: "idle", idle: 2 * time.Hour, said: "All done.", prs: []github.PRRow{pr("5", "needs_you", "checks failing: test")},
			bucket: BucketStalled, reason: "r#5 checks failing: test"},
		{id: "stalled", status: "idle", idle: 20 * time.Minute, said: "Reading the logs next.",
			bucket: BucketStalled, reason: "idle 20m, nothing pending"},
		{id: "idle", status: "idle", idle: 5 * time.Minute, said: "Reading the logs next.",
			bucket: BucketIdle, reason: "idle 5m, nothing pending"},
		{id: "done-reassurance", status: "idle", idle: time.Hour, said: "All done. Nothing for you to do.",
			bucket: BucketDone, reason: "says it's finished: All done."},
		{id: "done-reassurance-first", status: "idle", idle: time.Hour, said: "No action needed from you. Merged and released.",
			bucket: BucketDone, reason: "says it's finished: Merged and released."},
		{id: "reassurance-only", status: "idle", idle: time.Hour, said: "Nothing for you to do.",
			bucket: BucketWaitingOnExternal, reason: "Nothing for you to do."},
		{id: "done-wait", status: "idle", idle: time.Hour, said: "All done. Nothing for you to do. Waiting for CI on the release.",
			bucket: BucketWaitingOnExternal, reason: "Nothing for you to do."},
		{id: "done-async", status: "idle", idle: time.Hour, said: "All done. Nothing for you to do. CI is running.",
			bucket: BucketWaitingOnExternal, reason: "Nothing for you to do."},
		{id: "done-reassurance-pr", status: "idle", idle: time.Hour, said: "All done. Nothing for you to do.", prs: []github.PRRow{pr("2", "waiting", "checks running")},
			bucket: BucketWaitingOnExternal, reason: "checks running"},
		{id: "done-with-more", status: "idle", idle: time.Hour, said: "All done. Nothing for you to do. Next I'll open a PR.",
			bucket: BucketWaitingOnExternal, reason: "Nothing for you to do."},
		{id: "watch-tells", status: "idle", idle: time.Hour, said: "Pushed the fix. Nothing for you to do: the pr-events watch will tell me when CI finishes, and then I'll merge.",
			bucket: BucketWaitingOnExternal, reason: "says: Nothing for you to do: the pr-events watch will tell me when CI finishes"},
		{id: "watch-tells-me", status: "idle", idle: time.Hour, said: "CI is running on the branch. The watch will tell me when it's green.",
			bucket: BucketWaitingOnExternal, reason: "says: The watch will tell me when it's green."},
		{id: "waits-ci", status: "idle", idle: time.Hour, said: "Pushed the tag; waiting on CI for the release build.",
			bucket: BucketWaitingOnExternal, reason: "says: Pushed the tag; waiting on CI for the release build."},
		{id: "tell-me", status: "idle", idle: time.Hour, said: "The cutover is staged. Tell me when the DNS change is live.",
			bucket: BucketWaitingOnUser, reason: "waits on you: Tell me when the DNS change is live."},
		{id: "when-done", status: "idle", idle: 2 * time.Hour, said: "Asked the worker to tidy up. It'll confirm in its tab when that's done.",
			bucket: BucketStalled, reason: "idle 2h00m"},
		{id: "old-cron", status: "idle", idle: 20 * time.Minute, said: "Reading on.", scheds: []transcript.Schedule{{ID: "c", Kind: "cron", Recurring: true, Set: ts(3 * time.Hour)}}, // an earlier process's
			bucket: BucketStalled, reason: "idle 20m"},
	}
	start := now.Add(-2 * time.Hour).UTC().Format(time.ANSIC)
	live := map[string]sessions.LiveSession{}
	var convs []transcript.Conversation
	owned := map[string][]github.PRRow{}
	for _, c := range cases {
		conv := transcript.Conversation{SessionID: c.id, Title: c.id, Cwd: "/code/" + c.id, LastTimestamp: ts(c.idle), Tasks: c.tasks, Schedules: c.scheds}
		if c.said != "" {
			conv.Messages = []transcript.Message{{Role: "user", Text: "go", Ts: ts(c.idle + time.Minute)}, {Role: "assistant", Text: c.said, Ts: ts(c.idle)}}
		}
		if c.pending != "" {
			name, input, _ := strings.Cut(c.pending, " ")
			pend(t, &conv, name, input)
		}
		convs = append(convs, conv)
		live[c.id] = sessions.LiveSession{PID: 100, Start: start, Stat: sessions.SessionStat{Status: c.status, WaitingFor: c.waitingFor, Since: now.Add(-c.idle), Name: c.id}}
		owned[ownerKey("claude", c.id)] = c.prs
	}
	defer stubOwned(owned)()

	rows := TriageRows(convs, live, now, DefaultStallAfter)
	by := map[string]TriageRow{}
	for _, r := range rows {
		by[r.Session] = r
	}
	for _, c := range cases {
		r := by[c.id]
		if r.Bucket != c.bucket || !strings.Contains(r.Reason, c.reason) {
			t.Errorf("%s: %s %q, want %s with %q", c.id, r.Bucket, r.Reason, c.bucket, c.reason)
		}
	}
	if r := by["wakeup"]; r.NextWake != "2026-11-17T12:20:00Z" || r.NextWakeFor != "watching CI" || r.Schedules != 1 {
		t.Errorf("the next wake-up: %+v", r)
	}
	if r := by["stalled"]; r.Idle != "20m" || r.IdleSeconds != 1200 || r.IdleSince != "2026-11-17T11:40:00Z" || r.LastSaid != "Reading the logs next." {
		t.Errorf("idle time and since when: %+v", r)
	}
	if r := by["ci"]; len(r.OpenPRs) != 1 || r.OpenPRs[0].Status != "checks running" {
		t.Errorf("its open PRs with their status: %+v", r.OpenPRs)
	}
	// What needs someone first, the longest idle first within a bucket.
	if rows[0].Bucket != BucketWaitingOnUser || rows[0].Session != "run-cmd" || rows[len(rows)-1].Bucket != BucketWorking {
		t.Errorf("order: first %s/%s, last %s", rows[0].Session, rows[0].Bucket, rows[len(rows)-1].Bucket)
	}

	// A longer threshold keeps a 20-minute-idle session idle.
	rows = TriageRows(convs, live, now, 30*time.Minute)
	for _, r := range rows {
		if r.Session == "stalled" && r.Bucket != BucketIdle {
			t.Errorf("under a 30m threshold: %s", r.Bucket)
		}
	}
}

// stubNow makes prsNow answer from now (a PR missing from it is open, and
// one that is "error" has no answer), counting each PR asked about in asked,
// and undoes it.
func stubNow(now map[string]string, asked map[string]int) func() {
	old := prsNow
	var mu sync.Mutex
	prsNow = func(prs []string) map[string]string {
		mu.Lock()
		defer mu.Unlock()
		out := map[string]string{}
		for _, pr := range prs {
			asked[pr]++
			switch s, ok := now[pr]; {
			case !ok:
				out[pr] = "open"
			case s != "error":
				out[pr] = s
			}
		}
		return out
	}
	return func() { prsNow = old }
}

// A session that merged its own PRs ends its turn before ccs watch's next
// pass: triage asks GitHub about the PRs the saved state calls ready, and a
// merged or closed one no longer makes the session wait on the user's go.
func TestTriageRechecksReadyPRs(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	u := func(n string) string { return "https://github.com/o/r/pull/" + n }
	row := func(n, group string) github.PRRow {
		return github.PRRow{PR: u(n), Group: group, Status: group}
	}
	asked := map[string]int{}
	defer stubNow(map[string]string{u("1"): "merged", u("2"): "closed", u("4"): "error", u("6"): github.QueuedToMerge, u("7"): github.SetToAutoMerge}, asked)()
	defer stubOwned(map[string][]github.PRRow{
		ownerKey("claude", "merged-all"): {row("1", "ready"), row("2", "ready")},
		ownerKey("claude", "one-left"):   {row("1", "ready"), row("3", "ready"), row("5", "waiting")},
		ownerKey("claude", "gh-fails"):   {row("4", "ready")},
		ownerKey("claude", "queued"):     {row("6", "ready"), row("7", "ready")},
	})()
	start := now.Add(-time.Hour).Format(time.ANSIC)
	live, convs := map[string]sessions.LiveSession{}, []transcript.Conversation{}
	for _, id := range []string{"merged-all", "one-left", "gh-fails", "queued"} {
		live[id] = sessions.LiveSession{PID: 100, Start: start, Stat: sessions.SessionStat{Status: "idle", Since: now.Add(-time.Minute), Name: id}}
		convs = append(convs, transcript.Conversation{SessionID: id, Title: id, Messages: []transcript.Message{{Role: "assistant", Text: "Merged them.", Ts: now.Add(-time.Minute).Format(time.RFC3339)}}})
	}

	by := map[string]TriageRow{}
	for _, r := range TriageRows(convs, live, now, DefaultStallAfter) {
		by[r.Session] = r
	}
	if r := by["merged-all"]; r.Bucket == BucketWaitingOnUser || len(r.OpenPRs) != 0 {
		t.Errorf("PRs merged or closed since the pass don't wait on the user: %s %q %+v", r.Bucket, r.Reason, r.OpenPRs)
	}
	if r := by["one-left"]; r.Bucket != BucketWaitingOnUser || r.Reason != "r#3 ready to merge: needs your go" || len(r.OpenPRs) != 2 {
		t.Errorf("the PR still open stays ready, the waiting one stays: %s %q %+v", r.Bucket, r.Reason, r.OpenPRs)
	}
	if r := by["gh-fails"]; r.Bucket != BucketWaitingOnUser {
		t.Errorf("no answer from GitHub keeps the state's word: %s %q", r.Bucket, r.Reason)
	}
	if r := by["queued"]; r.Bucket != BucketWaitingOnExternal || !strings.Contains(r.Reason, "r#6 "+github.QueuedToMerge) || !strings.Contains(r.Reason, "r#7 "+github.SetToAutoMerge) {
		t.Errorf("PRs GitHub merges by itself wait on it, not on the user: %s %q", r.Bucket, r.Reason)
	}
	if asked[u("1")] != 1 || asked[u("5")] != 0 || len(asked) != 6 {
		t.Errorf("each ready PR asked about once, nothing else: %v", asked)
	}

	// ccs watch's own tick runs straight after the pass that saved the state.
	clear(asked)
	triageRows(convs, live, now, DefaultStallAfter, false)
	if len(asked) != 0 {
		t.Errorf("the watcher's tick asks GitHub nothing: %v", asked)
	}
}

// GitHub slower than readyRecheckWait: the state's word stands.
func TestRecheckReadyTimeout(t *testing.T) {
	old, oldWait := prsNow, readyRecheckWait
	release := make(chan struct{})
	t.Cleanup(func() { close(release); prsNow, readyRecheckWait = old, oldWait })
	readyRecheckWait = 50 * time.Millisecond
	prsNow = func([]string) map[string]string {
		<-release // the stub's own channel, never a package var, so it's safe past the test
		return nil
	}
	prs := map[string][]github.PRRow{"k": {{PR: "https://github.com/o/r/pull/1", Group: "ready"}}}
	recheckReady(prs, nil)
	if len(prs["k"]) != 1 || prs["k"][0].Group != "ready" {
		t.Errorf("no answer in time keeps it ready: %+v", prs["k"])
	}
}

// stubOwned makes ownedPRs return m, and undoes it.
func stubOwned(m map[string][]github.PRRow) func() {
	old := ownedPRs
	ownedPRs = func(time.Time) map[string][]github.PRRow { return m }
	return func() { ownedPRs = old }
}

func TestTriageWithoutTranscript(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	defer stubOwned(nil)()
	live := map[string]sessions.LiveSession{"new": {PID: 1, Stat: sessions.SessionStat{Status: "idle", Name: "just-started"}}}
	rows := TriageRows(nil, live, now, DefaultStallAfter)
	if len(rows) != 1 || rows[0].Name != "just-started" || rows[0].Bucket != BucketIdle || rows[0].IdleSince != "" {
		t.Errorf("a session with no transcript and no status time is idle, never stalled: %+v", rows)
	}
}

func TestTriageListsTabsStuckBeforeRegistering(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	defer stubOwned(nil)()
	old := startingTabs
	t.Cleanup(func() { startingTabs = old })
	startingTabs = func() []sessions.StartingTab {
		return []sessions.StartingTab{
			{Name: "stuck", Kind: "claude", TTY: "/dev/ttys050", Since: now.Add(-5 * time.Minute)},
			{Name: "fresh", Kind: "codex", TTY: "/dev/ttys051", Since: now.Add(-5 * time.Second)},
			{Name: "running", Kind: "claude", TTY: "/dev/ttys052", Since: now.Add(-time.Hour)},
		}
	}
	live := map[string]sessions.LiveSession{"s-run": {PID: 1, Stat: sessions.SessionStat{Status: "busy", Name: "running"}}}
	rows := TriageRows(nil, live, now, DefaultStallAfter)
	by := map[string]TriageRow{}
	for _, r := range rows {
		by[r.Name] = r
	}
	if len(rows) != 3 {
		t.Fatalf("the running session and the two starting tabs, no second row for a name that runs: %+v", rows)
	}
	s := by["stuck"]
	if s.Bucket != BucketWaitingOnUser || !strings.Contains(s.Reason, "stuck before registering: answer it in its tab (/dev/ttys050), most likely a folder-trust question") || s.Status != "starting" || s.Idle != "5m" || s.Session != "" {
		t.Errorf("a tab stuck past the grace waits on the user: %+v", s)
	}
	if rows[0].Name != "stuck" {
		t.Errorf("listed first, with what needs someone: %+v", rows[0])
	}
	if f := by["fresh"]; f.Bucket != BucketWorking || f.Kind != "codex" || !strings.Contains(f.Reason, "starting in its tab") {
		t.Errorf("a launch still within the grace is starting up: %+v", f)
	}
	if !strings.Contains(triageText(rows), "stuck · waiting_on_user") {
		t.Errorf("the text says it too:\n%s", triageText(rows))
	}
}

func TestSessionEvents(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	stalled := TriageRow{Name: "a", Session: "s-a", Kind: "claude", Bucket: BucketStalled, Reason: "idle 20m, nothing pending", Idle: "20m", IdleSeconds: 1200, IdleSince: "2026-11-17T11:40:00Z"}
	done := TriageRow{Name: "b", Session: "s-b", Kind: "claude", Bucket: BucketDone, Reason: "says it's finished: done.", IdleSince: "2026-11-17T11:00:00Z"}
	prev := map[string]sessionEventRec{"gone": {Stalled: "x", Seen: now.Add(-sessionEventKeep - time.Minute)}}

	evs := onlyEvents(sessionEvents([]TriageRow{stalled, done}, prev, now), "session_stalled", "session_done")
	if len(evs) != 2 {
		t.Fatalf("one event each: %+v", evs)
	}
	e := evs[0].(SessionEvent)
	if e.Event != "session_stalled" || e.Session != "a" || e.SessionID != "s-a" || e.Reason != stalled.Reason || e.Idle != "20m" || e.IdleSeconds != 1200 || e.At != "2026-11-17T12:00:00Z" {
		t.Errorf("session_stalled: %+v", e)
	}
	if e := evs[1].(SessionEvent); e.Event != "session_done" || e.Session != "b" {
		t.Errorf("session_done: %+v", e)
	}
	if _, ok := prev["gone"]; ok {
		t.Error("a session unseen for a day is forgotten")
	}
	// A scan that misses it once (an unreadable session file) doesn't make the same stall news again.
	sessionEvents(nil, prev, now.Add(3*time.Minute))
	if evs := onlyEvents(sessionEvents([]TriageRow{stalled}, prev, now.Add(6*time.Minute)), "session_stalled"); len(evs) != 0 {
		t.Errorf("stalled, missed by one scan, stalled: one event: %+v", evs)
	}

	// The same stall again, or after flapping to idle and back: nothing.
	if evs := onlyEvents(sessionEvents([]TriageRow{stalled, done}, prev, now), "session_stalled", "session_done"); len(evs) != 0 {
		t.Errorf("at most once per stall: %+v", evs)
	}
	flap := stalled
	flap.Bucket = BucketIdle
	sessionEvents([]TriageRow{flap}, prev, now)
	if evs := onlyEvents(sessionEvents([]TriageRow{stalled}, prev, now), "session_stalled"); len(evs) != 0 {
		t.Errorf("the same stretch of idleness is one stall: %+v", evs)
	}
	// It worked, then stalled again: a new stall.
	again := stalled
	again.IdleSince = "2026-11-17T12:30:00Z"
	if evs := onlyEvents(sessionEvents([]TriageRow{again}, prev, now), "session_stalled"); len(evs) != 1 {
		t.Errorf("a new stall is reported: %+v", evs)
	}
}

// onlyEvents keeps the events of the named kinds.
func onlyEvents(evs []any, kinds ...string) []any {
	var out []any
	for _, e := range evs {
		if slices.Contains(kinds, e.(SessionEvent).Event) {
			out = append(out, e)
		}
	}
	return out
}

func eventNames(evs []any) []string {
	var out []string
	for _, e := range evs {
		out = append(out, e.(SessionEvent).Event+":"+e.(SessionEvent).Session)
	}
	return out
}

func TestSessionLifecycleEvents(t *testing.T) {
	t0 := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	busy := TriageRow{Name: "a", Session: "s-a", Kind: "claude", Bucket: BucketWorking, IdleSince: "2026-11-17T11:59:00Z"}
	prev := map[string]sessionEventRec{}

	// The first scan ever only records: every running session would be news.
	if evs := sessionEvents([]TriageRow{busy}, prev, t0); len(evs) != 0 {
		t.Fatalf("seeding emits nothing: %v", eventNames(evs))
	}
	b := TriageRow{Name: "b", Session: "s-b", Kind: "claude", Bucket: BucketWorking}
	if got := eventNames(sessionEvents([]TriageRow{busy, b}, prev, t0.Add(time.Minute))); !slices.Equal(got, []string{"session_started:b"}) {
		t.Errorf("a new session starts: %v", got)
	}

	// a stalls, then works again 20 minutes later: active from stalled, with how long.
	st := busy
	st.Bucket, st.IdleSince = BucketStalled, "2026-11-17T12:00:00Z"
	sessionEvents([]TriageRow{st, b}, prev, t0.Add(16*time.Minute))
	idle := st
	idle.Bucket = BucketIdle
	if evs := onlyEvents(sessionEvents([]TriageRow{idle, b}, prev, t0.Add(20*time.Minute)), "session_active"); len(evs) != 0 {
		t.Errorf("stalled to idle in the same stretch isn't activity: %v", eventNames(evs))
	}
	work := busy
	work.IdleSince = "2026-11-17T12:36:00Z"
	evs := onlyEvents(sessionEvents([]TriageRow{work, b}, prev, t0.Add(36*time.Minute)), "session_active")
	if len(evs) != 1 {
		t.Fatalf("active once: %v", eventNames(evs))
	}
	if e := evs[0].(SessionEvent); e.From != "stalled" || e.Seconds != 20*60 {
		t.Errorf("active from stalled after 20m: %+v", e)
	}

	// b finishes, then is closed: missed once is nothing, twice is its end, told once.
	d := b
	d.Bucket, d.IdleSince = BucketDone, "2026-11-17T12:40:00Z"
	sessionEvents([]TriageRow{work, d}, prev, t0.Add(40*time.Minute))
	if evs := onlyEvents(sessionEvents([]TriageRow{work}, prev, t0.Add(43*time.Minute)), "session_ended"); len(evs) != 0 {
		t.Errorf("one missed scan isn't an end: %v", eventNames(evs))
	}
	evs = onlyEvents(sessionEvents([]TriageRow{work}, prev, t0.Add(46*time.Minute)), "session_ended")
	if len(evs) != 1 {
		t.Fatalf("ended after two misses: %v", eventNames(evs))
	}
	if e := evs[0].(SessionEvent); e.Session != "b" || e.From != "done" || e.At != "2026-11-17T12:40:00Z" || e.Seconds != 39*60 {
		t.Errorf("ended at its last sighting, from done, having run 39m: %+v", e)
	}
	if evs := sessionEvents([]TriageRow{work}, prev, t0.Add(49*time.Minute)); len(evs) != 0 {
		t.Errorf("an end is told once: %v", eventNames(evs))
	}
	// Resumed: started again, its old finish forgotten.
	if got := eventNames(sessionEvents([]TriageRow{work, b}, prev, t0.Add(60*time.Minute))); !slices.Equal(got, []string{"session_started:b"}) {
		t.Errorf("a resumed session starts again: %v", got)
	}

	// A record from before ccs kept names ends silently.
	prev["old"] = sessionEventRec{Seen: t0, Missed: 1}
	if evs := onlyEvents(sessionEvents([]TriageRow{work, b}, prev, t0.Add(61*time.Minute)), "session_ended"); len(evs) != 0 {
		t.Errorf("a nameless old record isn't news: %v", eventNames(evs))
	}
}

func TestWatchSessionsWritesEvents(t *testing.T) {
	now := time.Now()
	defer stubOwned(nil)()
	oldLive := liveSessions
	defer func() { liveSessions = oldLive }()
	liveSessions = func() map[string]sessions.LiveSession {
		return map[string]sessions.LiveSession{"s-x": {PID: 1, Stat: sessions.SessionStat{Status: "idle", Since: now.Add(-time.Hour), Name: "quiet"}}}
	}
	os.Remove(github.PREventsPath())
	os.Remove(sessionEventsPath()) // what an earlier run of this test saw
	for range 2 {
		if err := WatchSessions(github.SessionTickOpts{StallAfter: DefaultStallAfter, Now: now}); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.Open(github.PREventsPath())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var events []SessionEvent
	for s := bufio.NewScanner(f); s.Scan(); {
		var e SessionEvent
		json.Unmarshal(s.Bytes(), &e)
		events = append(events, e)
	}
	if len(events) != 1 || events[0].Event != "session_stalled" || events[0].Session != "quiet" || events[0].IdleSeconds != 3600 {
		t.Errorf("one session_stalled across two passes: %+v", events)
	}
}

func TestTriageCLIAndTool(t *testing.T) {
	now := time.Now()
	defer stubOwned(nil)()
	oldLive := liveSessions
	defer func() { liveSessions = oldLive }()
	liveSessions = func() map[string]sessions.LiveSession {
		return map[string]sessions.LiveSession{
			"s-x": {PID: 1, Stat: sessions.SessionStat{Status: "idle", Since: now.Add(-20 * time.Minute), Name: "quiet"}},
			"s-y": {PID: 2, Stat: sessions.SessionStat{Status: "busy", Since: now.Add(-time.Minute), Name: "busy-one"}},
		}
	}
	convs := []transcript.Conversation{{SessionID: "s-x", Cwd: "/code/x"}, {SessionID: "s-y", Cwd: "/code/y"}}
	load := func() ([]transcript.Conversation, error) { return convs, nil }

	var out, errs strings.Builder
	if code := RunSessions([]string{"--triage", "--json", "--stall-after", "30m"}, &out, &errs, load); code != 0 {
		t.Fatalf("exit %d: %s", code, errs.String())
	}
	var got struct {
		StallAfter int64       `json:"stall_after_seconds"`
		Sessions   []TriageRow `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
		t.Fatal(err, out.String())
	}
	if got.StallAfter != 1800 || len(got.Sessions) != 2 || got.Sessions[0].Bucket != BucketIdle || got.Sessions[1].Bucket != BucketWorking {
		t.Errorf("--triage --json with a 30m threshold: %s", out.String())
	}

	out.Reset()
	RunSessions([]string{"--triage"}, &out, &errs, load)
	if s := out.String(); !strings.HasPrefix(s, "stalled 1 · working 1\n") || !strings.Contains(s, "quiet · stalled\n  idle 20m, nothing pending") {
		t.Errorf("--triage text:\n%s", s)
	}
	if code := RunSessions([]string{"--triage", "--all"}, &out, &errs, load); code != 2 {
		t.Errorf("--triage with --all is refused: %d", code)
	}

	text, err := Call("session_triage", json.RawMessage(`{"stall_after_minutes":10,"project":"/code/y"}`), load)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(text), &got); err != nil || got.StallAfter != 600 || len(got.Sessions) != 1 || got.Sessions[0].Session != "s-y" {
		t.Errorf("session_triage with project and stall_after_minutes: %s", text)
	}
}

// A session that marked itself waiting (wait_until) is waiting_on_external
// until then, never done or stalled, so ccs watch has nothing to repeat;
// once the time passes it's judged as before.
func TestTriageWaitMark(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	defer stubOwned(nil)()
	old := waitsPath
	waitsPath = func() string { return t.TempDir() + "/waits.json" }
	path := waitsPath()
	waitsPath = func() string { return path }
	t.Cleanup(func() { waitsPath = old })
	if err := setWait("s-check", "check-in", now.Add(26*time.Hour), "the vendor's reply, due Thursday", now); err != nil {
		t.Fatal(err)
	}
	if err := setWait("s-gone", "gone", now.Add(-time.Minute), "", now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	ts := now.Add(-2 * time.Hour).Format(time.RFC3339)
	conv := func(id string) transcript.Conversation {
		return transcript.Conversation{SessionID: id, Title: id, LastTimestamp: ts, Messages: []transcript.Message{{Role: "assistant", Text: "All done. Nothing more is needed.", Ts: ts}}}
	}
	live := map[string]sessions.LiveSession{
		"s-check": {PID: 1, Stat: sessions.SessionStat{Status: "idle", Since: now.Add(-2 * time.Hour), Name: "check-in"}},
		"s-gone":  {PID: 2, Stat: sessions.SessionStat{Status: "idle", Since: now.Add(-2 * time.Hour), Name: "gone"}},
	}
	rows := TriageRows([]transcript.Conversation{conv("s-check"), conv("s-gone")}, live, now, DefaultStallAfter)
	by := map[string]TriageRow{}
	for _, r := range rows {
		by[r.Session] = r
	}
	if r := by["s-check"]; r.Bucket != BucketWaitingOnExternal || !strings.Contains(r.Reason, "waits until") || !strings.Contains(r.Reason, "the vendor's reply") || r.WaitUntil != "2026-11-18T14:00:00Z" {
		t.Errorf("marked: %+v", r)
	}
	if r := by["s-gone"]; r.Bucket != BucketDone || r.WaitUntil != "" {
		t.Errorf("a mark that has passed counts for nothing: %+v", r)
	}
	prev := map[string]sessionEventRec{"s-check": {Seen: now}}
	if ev := sessionEvents([]TriageRow{by["s-check"]}, prev, now); len(ev) != 0 {
		t.Errorf("no done or stalled event while marked: %v", ev)
	}
	if !strings.Contains(triageText(rows), "marked waiting until 2026-11-18T14:00:00Z") {
		t.Errorf("the text shows the mark: %s", triageText(rows))
	}
}

// A standing orchestrator idle between events is never done or stalled:
// waiting on its sessions while some run under it, else idle.
func TestTriageStandingOrchestrator(t *testing.T) {
	stubReap(t)
	defer stubOwned(nil)()
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	os.Remove(sessions.ParentsPath())
	t.Cleanup(func() { os.Remove(sessions.ParentsPath()) })
	if err := sessions.SetParents([]sessions.ParentRec{{Child: "worker", ChildID: "id-worker", Parent: "sub", ParentID: "id-sub"}, {Child: "old", ChildID: "id-old", Parent: "lonely", ParentID: "id-lonely"}}); err != nil {
		t.Fatal(err)
	}
	ts := now.Add(-time.Hour).Format(time.RFC3339)
	said := func(id, text string) transcript.Conversation {
		return transcript.Conversation{SessionID: id, Title: strings.TrimPrefix(id, "id-"), LastTimestamp: ts, Messages: []transcript.Message{{Role: "assistant", Text: text, Ts: ts}}}
	}
	convs := []transcript.Conversation{
		said("id-sub", "Handed the fix to worker. Nothing more for me to do until it reports back."),
		said("id-lonely", "Closed the last worker. Nothing left to do."),
		said("id-quiet-orchestrator", "Reading the backlog next."),
		said("id-worker", "Reading the logs next."),
	}
	idle := sessions.SessionStat{Status: "idle", Since: now.Add(-time.Hour)}
	live := map[string]sessions.LiveSession{}
	for _, c := range convs {
		st := idle
		st.Name = strings.TrimPrefix(c.SessionID, "id-")
		live[c.SessionID] = sessions.LiveSession{PID: 1, Stat: st}
	}
	rows := TriageRows(convs, live, now, DefaultStallAfter)
	by := map[string]TriageRow{}
	for _, r := range rows {
		by[r.Name] = r
	}
	if r := by["sub"]; r.Bucket != BucketWaitingOnExternal || r.Reason != "an orchestrator with 1 running session under it" {
		t.Errorf("sub, with worker running: %s %q", r.Bucket, r.Reason)
	}
	if r := by["lonely"]; r.Bucket != BucketIdle || !strings.Contains(r.Reason, "between events") {
		t.Errorf("lonely, its sessions all closed: %s %q", r.Bucket, r.Reason)
	}
	if r := by["quiet-orchestrator"]; r.Bucket != BucketIdle {
		t.Errorf("named as one, idle an hour: %s %q", r.Bucket, r.Reason)
	}
	if r := by["worker"]; r.Bucket != BucketStalled {
		t.Errorf("a worker still stalls: %s %q", r.Bucket, r.Reason)
	}
}
