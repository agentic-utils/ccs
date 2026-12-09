package mcp

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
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
