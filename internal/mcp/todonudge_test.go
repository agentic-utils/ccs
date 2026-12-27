package mcp

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// stubTodoNudges records the nudges sent (fail makes them fail) and points
// their record at a fresh folder.
func stubTodoNudges(t *testing.T, fail *bool) *[]string {
	t.Helper()
	var sent []string
	oldSend, oldPath := sendTodoNudge, todoNudgesPath
	dir := t.TempDir()
	todoNudgesPath = func() string { return filepath.Join(dir, "todo-nudges.json") }
	sendTodoNudge = func(r TriageRow, text string) error {
		if fail != nil && *fail {
			return errors.New("no socket")
		}
		sent = append(sent, r.Name+": "+text)
		return nil
	}
	t.Cleanup(func() { sendTodoNudge, todoNudgesPath = oldSend, oldPath })
	return &sent
}

func TestAllBlockedTodosAreWaitingNotStalled(t *testing.T) {
	listSetup(t, sessions.Caller{Name: "worker", ID: "w1"}, true)
	me := sessions.ListActor{Name: "worker", ID: "w1"}
	own := sessions.ListOwner{Name: "worker", ID: "w1"}
	now := time.Now()
	sessions.AddItem(me, own, "wait for review", "", "", now)
	sessions.AddItem(me, own, "merge #5023", "", "", now, "#1")
	todos := sessions.LoadLists().Sessions["worker"].List(sessions.DefaultList)

	r := TriageRow{Bucket: BucketStalled, Reason: "idle 20m, nothing pending"}
	r.TodosOpen, r.TodosBlocked = todos.OpenSplit(now)
	allBlocked(&r, todos, now)
	if r.Bucket != BucketStalled {
		t.Errorf("one todo unblocked: still stalled: %+v", r)
	}
	sessions.EditItem(me, own, 1, sessions.ItemChange{BlockedBy: &[]string{"reviewer approval"}})
	todos = sessions.LoadLists().Sessions["worker"].List(sessions.DefaultList)
	r.TodosOpen, r.TodosBlocked = todos.OpenSplit(now)
	allBlocked(&r, todos, now)
	if r.Bucket != BucketWaitingOnExternal || !strings.Contains(r.Reason, `all 2 open todos blocked (#1 blocked by "reviewer approval")`) {
		t.Errorf("all blocked: waiting on them: %+v", r)
	}
	done := TriageRow{Bucket: BucketWorking, TodosOpen: 1, TodosBlocked: 1}
	if allBlocked(&done, todos, now); done.Bucket != BucketWorking {
		t.Error("only idle and stalled sessions move")
	}
}

func TestNudgeTodos(t *testing.T) {
	listSetup(t, sessions.Caller{Name: "worker", ID: "w1"}, true)
	sent := stubTodoNudges(t, nil)
	me := sessions.ListActor{Name: "worker", ID: "w1"}
	own := sessions.ListOwner{Name: "worker", ID: "w1"}
	t0 := time.Now()
	sessions.AddItem(me, own, "fix the flaky test", "", "", t0)
	sessions.AddItem(me, own, "merge it", "", "", t0, "#1")
	row := TriageRow{Name: "worker", Session: "w1", Kind: "claude", Bucket: BucketStalled, Idle: "20m", TodosOpen: 2, TodosBlocked: 1}

	evs := nudgeTodos([]TriageRow{row}, t0)
	if len(*sent) != 1 || len(evs) != 1 || evs[0].(SessionEvent).Event != "session_nudged" {
		t.Fatalf("a stalled session with an unblocked todo is nudged: %v %v", *sent, evs)
	}
	if txt := (*sent)[0]; !strings.Contains(txt, "#1 fix the flaky test") || strings.Contains(txt, "merge it") || !strings.Contains(txt, "list_edit blocked_by") {
		t.Errorf("names only the unblocked items and how to block one: %s", txt)
	}
	if nudgeTodos([]TriageRow{row}, t0.Add(30*time.Minute)); len(*sent) != 1 {
		t.Error("not again within the hour")
	}
	if nudgeTodos([]TriageRow{row}, t0.Add(61*time.Minute)); len(*sent) != 2 {
		t.Error("again after an hour, still stalled")
	}

	for _, r := range []TriageRow{
		{Name: "worker", Session: "w2", Kind: "claude", Bucket: BucketIdle, TodosOpen: 2, TodosBlocked: 1},    // not stalled yet
		{Name: "worker", Session: "w3", Kind: "claude", Bucket: BucketStalled, TodosOpen: 2, TodosBlocked: 2}, // all blocked
		{Name: "worker", Session: "w5", Kind: "claude", Bucket: BucketWaitingOnExternal, TodosOpen: 2},        // waiting on its PR
	} {
		if nudgeTodos([]TriageRow{r}, t0.Add(3*time.Hour)); len(*sent) != 2 {
			t.Errorf("not nudged: %+v", r)
		}
	}
}

func TestNudgeTodosNudgesAgy(t *testing.T) {
	listSetup(t, sessions.Caller{Name: "worker", ID: "w1"}, true)
	sent := stubTodoNudges(t, nil)
	me := sessions.ListActor{Name: "worker", ID: "w1"}
	sessions.AddItem(me, sessions.ListOwner{Name: "worker", ID: "w1"}, "fix the flaky test", "", "", time.Now())
	row := TriageRow{Name: "worker", Session: "w4", Kind: transcript.KindAgy, Bucket: BucketStalled, Idle: "20m", TodosOpen: 1}
	if evs := nudgeTodos([]TriageRow{row}, time.Now()); len(*sent) != 1 || len(evs) != 1 || evs[0].(SessionEvent).Event != "session_nudged" {
		t.Fatalf("a stalled agy session is nudged too: %v %v", *sent, evs)
	}
}

// An agy session's todo nudge is kept in its inbox, where read_messages
// finds it, and never typed into its terminal.
func TestTodoNudgeReachesAgyThroughItsInbox(t *testing.T) {
	const conv = "0b5e7c1a-1111-4222-8333-944455556666"
	msgTest(t, sessions.Caller{ID: conv, Name: "agy-worker", Kind: transcript.KindAgy}, nil)
	row := TriageRow{Name: "agy-worker", Session: conv, Kind: transcript.KindAgy, Bucket: BucketStalled, Idle: "20m", TodosOpen: 1}
	if err := realSendTodoNudge(row, "You've been idle 20m with 1 open todo nothing blocks"); err != nil {
		t.Fatalf("sendTodoNudge: %v", err)
	}
	got, err := call(t, "read_messages", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "from ccs watch") || !strings.Contains(got, "1 open todo nothing blocks") || !strings.Contains(got, "Automatic status notice from ccs watch") {
		t.Fatalf("read_messages should return the nudge from ccs watch: %q", got)
	}
	setMe(sessions.Caller{ID: "someone-else", Name: "agy-worker", Kind: transcript.KindAgy})
	if other, _ := call(t, "read_messages", map[string]any{"all": true}); strings.Contains(other, "open todo") {
		t.Errorf("only that conversation reads it: %q", other)
	}
}

func TestNudgeTodosRetriesAFailure(t *testing.T) {
	listSetup(t, sessions.Caller{Name: "worker", ID: "w1"}, true)
	fail := true
	sent := stubTodoNudges(t, &fail)
	sessions.AddItem(sessions.ListActor{Name: "worker", ID: "w1"}, sessions.ListOwner{Name: "worker", ID: "w1"}, "do it", "", "", time.Now())
	row := TriageRow{Name: "worker", Session: "w1", Kind: "claude", Bucket: BucketStalled, TodosOpen: 1}
	t0 := time.Now()
	evs := nudgeTodos([]TriageRow{row}, t0)
	if len(evs) != 1 || evs[0].(SessionEvent).Event != "session_nudge_failed" || evs[0].(SessionEvent).Error == "" {
		t.Fatalf("a failure is an event: %v", evs)
	}
	fail = false
	if nudgeTodos([]TriageRow{row}, t0.Add(5*time.Minute)); len(*sent) != 0 {
		t.Error("not retried at once")
	}
	if nudgeTodos([]TriageRow{row}, t0.Add(todoNudgeRetry+time.Minute)); len(*sent) != 1 {
		t.Error("retried after todoNudgeRetry")
	}
}

// A session whose turns keep ending in an API error is nudged ever less
// often (1h, 2h, 4h ...), its skips logged once a wait, and a turn that ends
// without an error starts it again at the hourly pace.
func TestNudgeTodosBacksOffOnAPIErrors(t *testing.T) {
	listSetup(t, sessions.Caller{Name: "worker", ID: "w1"}, true)
	sent := stubTodoNudges(t, nil)
	t0 := time.Now()
	sessions.AddItem(sessions.ListActor{Name: "worker", ID: "w1"}, sessions.ListOwner{Name: "worker", ID: "w1"}, "fix the flaky test", "", "", t0)
	errored := TriageRow{Name: "worker", Session: "w1", Kind: "claude", Bucket: BucketStalled, Status: "idle", Idle: "1m", TodosOpen: 1, APIError: "server_error connection_failed"}
	skips := func() int {
		b, _ := os.ReadFile(state.ActivityLogPath)
		return strings.Count(string(b), "todo nudge worker: skipped")
	}
	logged := skips()
	step := func(at time.Duration, r TriageRow, want int, why string) {
		t.Helper()
		nudgeTodos([]TriageRow{r}, t0.Add(at))
		if len(*sent) != want {
			t.Fatalf("%s: %d nudges, want %d", why, len(*sent), want)
		}
	}

	step(0, errored, 1, "the first nudge goes as usual")
	step(61*time.Minute, errored, 1, "after a nudge that ended on an API error, it waits 2h")
	if got := skips() - logged; got != 1 {
		t.Errorf("the skip is logged: %d lines", got)
	}
	step(90*time.Minute, errored, 1, "still within 2h")
	if got := skips() - logged; got != 1 {
		t.Errorf("logged once a wait, not every pass: %d lines", got)
	}
	step(2*time.Hour+time.Minute, errored, 2, "nudged again after 2h")
	step(5*time.Hour, errored, 2, "then waits 4h")
	busy := errored
	busy.Bucket, busy.Status, busy.APIError = BucketWorking, "busy", ""
	step(5*time.Hour+time.Minute, busy, 2, "a busy turn has no error yet")
	step(5*time.Hour+2*time.Minute, errored, 2, "a busy turn doesn't reset the backoff")
	step(6*time.Hour+2*time.Minute, errored, 3, "nudged again after 4h")
	if got := skips() - logged; got != 2 {
		t.Errorf("one skip line for each wait: %d lines", got)
	}

	good := errored
	good.Bucket, good.APIError = BucketIdle, ""
	step(6*time.Hour+30*time.Minute, good, 3, "a good reply nudges nothing")
	step(7*time.Hour+3*time.Minute, errored, 4, "after a good reply the next error waits only the hour")
	step(8*time.Hour+4*time.Minute, errored, 4, "and backs off again from there")

	for n, want := range map[int]time.Duration{0: time.Hour, 1: 2 * time.Hour, 3: todoNudgeErrMax, 10: todoNudgeErrMax} {
		if got := todoNudgeWait(errored, todoNudgeRec{ErrNudges: n}); got != want {
			t.Errorf("wait after %d errored nudges: %s, want %s", n, got, want)
		}
	}
	if got := todoNudgeWait(good, todoNudgeRec{ErrNudges: 5}); got != todoNudgeEvery {
		t.Errorf("no API error, the usual hour: %s", got)
	}
}

func TestTodoCodexQueueOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		event string
		retry bool
	}{
		{"timeout", proc.ErrTimedOut, "session_nudge_unconfirmed", false},
		{"uncertain", sessions.ErrQueueUnconfirmed, "session_nudge_unconfirmed", false},
		{"refused", errors.New("not queued"), "session_nudge_failed", true},
		{"accepted", nil, "session_nudged", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			who := sessions.Caller{Name: "worker", ID: "thread-1", Kind: transcript.KindCodex}
			listSetup(t, who, true)
			msgTest(t, who, nil)
			dir := t.TempDir()
			oldPath, oldQueue, oldSend := todoNudgesPath, sessions.CodexQueue, sendTodoNudge
			sendTodoNudge = realSendTodoNudge
			t.Cleanup(func() { sendTodoNudge = oldSend })
			t.Cleanup(func() { todoNudgesPath, sessions.CodexQueue = oldPath, oldQueue })
			todoNudgesPath = func() string { return filepath.Join(dir, "nudges.json") }
			calls := 0
			sessions.CodexQueue = func(id, body string) error {
				if id != who.ID || !strings.Contains(body, "check results") {
					t.Fatal("missing todo or wrong recipient")
				}
				calls++
				return tc.err
			}
			at := time.Now()
			sessions.AddItem(sessions.ListActor{Name: who.Name, ID: who.ID}, sessions.ListOwner{Name: who.Name, ID: who.ID}, "check results", "", "", at)
			rows := []TriageRow{{Name: who.Name, Session: who.ID, Kind: who.Kind, Bucket: BucketStalled, TodosOpen: 1}}
			got := nudgeTodos(rows, at)
			if len(got) != 1 || got[0].(SessionEvent).Event != tc.event || (got[0].(SessionEvent).Error != "") != (tc.err != nil) {
				t.Errorf("first event %+v", got)
			}
			nudgeTodos(rows, at.Add(todoNudgeRetry+time.Minute))
			want := 1
			if tc.retry {
				want++
			}
			if calls != want {
				t.Errorf("after 16 minutes got %d requests, want %d", calls, want)
			}
			if !tc.retry {
				nudgeTodos(rows, at.Add(todoNudgeEvery+time.Minute))
				if calls != 2 {
					t.Errorf("ordinary hourly reminder: %d requests", calls)
				}
			}
		})
	}
}
