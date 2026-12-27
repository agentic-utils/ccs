package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// sentNotices stubs deliverListNotice, keeping what it's given by
// recipient; names in down aren't running.
func sentNotices(t *testing.T, down ...string) map[string][]string {
	t.Helper()
	var mu sync.Mutex
	got := map[string][]string{}
	old := deliverListNotice
	deliverListNotice = func(to, text string) (string, error) {
		for _, d := range down {
			if d == to {
				return "", errNotRunning
			}
		}
		mu.Lock()
		got[to] = append(got[to], text)
		mu.Unlock()
		return "socket", nil
	}
	t.Cleanup(func() { deliverListNotice = old })
	return got
}

func change(owner, verb string, item int, text, by string, assignees ...string) sessions.ListChange {
	return sessions.ListChange{Owner: owner, List: sessions.DefaultList, Item: item, Text: text, Verb: verb, Assignees: assignees, By: by, ByOwner: by == owner}
}

func TestListNoticeText(t *testing.T) {
	edit := change("orch", "edited", 2, "write the README", "top")
	edit.Detail = `"write the docs" -> "write the README"`
	ns := listNotices([]sessions.ListChange{
		change("orch", "ticked", 1, "review the PR", "top", "worker-a"),
		edit,
		change("orch", "dropped", 3, "old idea", "top"),
		change("orch", "added", 4, "its own", "orch", "worker-a"), // the owner's own: only worker-a hears
		change("orch", "ticked", 5, "slip", "top"),
		change("orch", "reopened", 5, "slip", "top"), // undone at once: neither is told
		change("orch", "ticked", 6, "done by the worker", "worker-a", "worker-a"),
	})
	if len(ns) != 2 || ns[0].To != "orch" || ns[1].To != "worker-a" {
		t.Fatalf("notices %+v", ns)
	}
	want := "Your lists in ccs changed:\n" +
		"- top ticked #1 on todos: \"review the PR\"\n" +
		"- top edited #2 on todos: \"write the docs\" -> \"write the README\"\n" +
		"- top dropped #3 on todos: \"old idea\"\n" +
		"- worker-a ticked #6 on todos: \"done by the worker\"\n\n" +
		"If you disagree with a tick or a cancel, reopen it with list_done (reopen: true) and tell the user why. Read the list with list_items."
	if ns[0].Text != want || ns[0].N != 4 {
		t.Errorf("owner's notice (%d):\n%s\nwant:\n%s", ns[0].N, ns[0].Text, want)
	}
	w := ns[1].Text
	for _, s := range []string{"- top ticked #1 on orch's todos", "- orch added #4 on orch's todos", "reopen: true, session: orch"} {
		if !strings.Contains(w, s) {
			t.Errorf("assignee's notice lacks %q:\n%s", s, w)
		}
	}
	if strings.Contains(w, "#6") || strings.Contains(w, "#3") {
		t.Errorf("assignee told of its own change or another item:\n%s", w)
	}
	// Nothing the owner did itself, with no one else's item: no notice.
	if ns := listNotices([]sessions.ListChange{change("orch", "added", 1, "x", "orch")}); len(ns) != 0 {
		t.Errorf("owner told of its own change: %+v", ns)
	}
	// No tick: no reopen hint.
	if ns := listNotices([]sessions.ListChange{change("orch", "dropped", 1, "x", "top")}); strings.Contains(ns[0].Text, "disagree") {
		t.Errorf("reopen hint with no tick: %s", ns[0].Text)
	}
}

func TestFlushListNoticesOncePerQuietSpell(t *testing.T) {
	listSetup(t, sessions.Caller{}, false)
	got := sentNotices(t, "worker-down")
	if err := sessions.SetParents([]sessions.ParentRec{{Child: "orch", Parent: "top", ParentID: "id-top"}}); err != nil {
		t.Fatal(err)
	}
	user := sessions.ListActor{Name: "top", ID: "id-top"}
	own := sessions.ListOwner{Name: "orch"}
	now := time.Now()
	sessions.AddItem(user, own, "review the PR", "", "worker-a", now)
	sessions.AddItem(user, own, "a closed one's", "", "worker-down", now)
	sessions.TickItem(user, own, 1, false, now)
	sessions.TickItem(user, own, 2, false, now)

	if n := FlushListNotices(time.Now()); n != 0 {
		t.Fatalf("%d notices before the lists went quiet", n)
	}
	later := time.Now().Add(listQuiet + time.Second)
	if n := FlushListNotices(later); n != 3 {
		t.Fatalf("%d notices, want orch, worker-a and worker-down (not running)", n)
	}
	if len(got["orch"]) != 1 || len(got["worker-a"]) != 1 || len(got["worker-down"]) != 0 {
		t.Fatalf("sent %v", got)
	}
	if !strings.Contains(got["orch"][0], "top added #1") || !strings.Contains(got["orch"][0], "top ticked #2") {
		t.Errorf("owner's notice: %s", got["orch"][0])
	}
	if n := FlushListNotices(later); n != 0 || len(got["orch"]) != 1 {
		t.Errorf("told twice: %d more, %v", n, got)
	}
}

func TestListToolChangeTellsTheOwnerNotItself(t *testing.T) {
	listSetup(t, sessions.Caller{Name: "orch", ID: "id-orch"}, true)
	got := sentNotices(t)
	if _, err := listTool(t, "list_add", map[string]any{"text": "mine", "assignee": "worker-a"}); err != nil {
		t.Fatal(err)
	}
	sessions.CallingSession = func() (sessions.Caller, bool) { return sessions.Caller{Name: "worker-a", ID: "id-w"}, true }
	if _, err := listTool(t, "list_done", map[string]any{"id": 1, "session": "orch"}); err != nil {
		t.Fatal(err)
	}
	FlushListNotices(time.Now().Add(listQuiet + time.Second))
	if len(got["orch"]) != 1 || strings.Contains(got["orch"][0], "added") || !strings.Contains(got["orch"][0], "worker-a ticked #1") {
		t.Errorf("owner: %v", got["orch"])
	}
	if len(got["worker-a"]) != 1 || !strings.Contains(got["worker-a"][0], "orch added #1") || strings.Contains(got["worker-a"][0], "ticked") {
		t.Errorf("assignee: %v", got["worker-a"])
	}
}

func TestListNoticesHelper(t *testing.T) {
	listSetup(t, sessions.Caller{}, false)
	got := sentNotices(t)
	if err := sessions.SetParents([]sessions.ParentRec{{Child: "orch", Parent: "top", ParentID: "id-top"}}); err != nil {
		t.Fatal(err)
	}
	top := sessions.ListActor{Name: "top", ID: "id-top"}
	var mu sync.Mutex
	clock := time.Now()
	oldS, oldN := listHelperSleep, listHelperNow
	listHelperNow = func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	sleeps := 0
	listHelperSleep = func(d time.Duration) {
		mu.Lock()
		clock = clock.Add(d)
		sleeps++
		mu.Unlock()
	}
	t.Cleanup(func() { listHelperSleep, listHelperNow = oldS, oldN })

	sessions.AddItem(top, sessions.ListOwner{Name: "orch"}, "one", "", "", time.Now())
	if code := RunListNotices(); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if len(got["orch"]) != 1 || sleeps == 0 {
		t.Errorf("sent %v after %d sleeps", got, sleeps)
	}
	if n, _ := sessions.ListChangesWaiting(listQuiet); n != 0 {
		t.Errorf("%d left waiting", n)
	}
	// Another helper holding the lock: this one leaves at once.
	release, ok := sessions.HoldListNotices()
	if !ok {
		t.Fatal("lock held after the helper ended")
	}
	defer release()
	sessions.AddItem(top, sessions.ListOwner{Name: "orch"}, "two", "", "", time.Now())
	before := sleeps
	RunListNotices()
	if sleeps != before || len(got["orch"]) != 1 {
		t.Error("a second helper ran beside the first")
	}
}

func TestDeliverListNoticeByAgent(t *testing.T) {
	t.Cleanup(func() { os.Remove(messagesPath()) })
	old := github.LiveNamed
	t.Cleanup(func() { github.LiveNamed = old })
	github.LiveNamed = func(name string) []github.PRClaim {
		switch name {
		case "an-agy":
			return []github.PRClaim{{Session: "agy-1", Kind: transcript.KindAgy, Name: name}}
		case "a-codex":
			return []github.PRClaim{{Session: "thread-1", Kind: transcript.KindCodex, Name: name}}
		case "twice":
			return []github.PRClaim{{Session: "a"}, {Session: "b"}}
		}
		return nil
	}
	if _, err := deliverListNotice("gone", "x"); err != errNotRunning {
		t.Errorf("not running: %v", err)
	}
	if _, err := deliverListNotice("twice", "x"); err == nil {
		t.Error("two sessions with one name were told")
	}
	how, err := deliverListNotice("an-agy", "Your lists in ccs changed")
	if err != nil || how != "inbox" {
		t.Errorf("agy: %q %v", how, err)
	}
	var queued []string
	oldQ := sessions.CodexQueue
	sessions.CodexQueue = func(thread, text string) error { queued = append(queued, thread+": "+text); return nil }
	t.Cleanup(func() { sessions.CodexQueue = oldQ })
	if how, err := deliverListNotice("a-codex", "changed"); err != nil || how != "codex queue" || len(queued) != 1 || !strings.HasPrefix(queued[0], "thread-1: "+ListNoticeNote) {
		t.Errorf("codex: %q %v %v", how, err, queued)
	}
	sessions.CodexQueue = func(string, string) error { return errors.New("no codex") }
	if how, err := deliverListNotice("a-codex", "changed"); err != nil || !strings.Contains(how, "push failed") {
		t.Errorf("a failed queue keeps it in the inbox and says so: %q %v", how, err)
	}
	data, _ := os.ReadFile(messagesPath())
	var s msgStore
	json.Unmarshal(data, &s)
	if len(s.Messages) != 3 || s.Messages[0].To.Name != "an-agy" || s.Messages[0].From.Name != listSender || !strings.HasPrefix(s.Messages[0].Text, ListNoticeNote) || s.Messages[1].Pushed != "codex queue" {
		t.Errorf("inbox %+v", s.Messages)
	}
}

func TestListNoticeHeldDuringCodexQueue(t *testing.T) {
	for _, mode := range []string{"accepted", "refused", "store unavailable", "result unavailable"} {
		t.Run(mode, func(t *testing.T) {
			const id = "thread-one"
			msgTest(t, sessions.Caller{ID: id, Kind: "codex", Name: "worker"}, nil)
			oldQ, oldNamed, store := sessions.CodexQueue, github.LiveNamed, messagesPath
			t.Cleanup(func() { sessions.CodexQueue, github.LiveNamed, messagesPath = oldQ, oldNamed, store })
			github.LiveNamed = func(string) []github.PRClaim { return []github.PRClaim{{Session: id, Name: "worker", Kind: "codex"}} }
			bad := t.TempDir()
			badStore := func() string { return bad }
			calls := 0
			sessions.CodexQueue = func(thread, text string) error {
				calls++
				if err := checkInbox(thread); err == nil {
					t.Error("a close could pass while the queue was running")
				}
				if mode == "store unavailable" {
					return nil
				}
				if s, err := readMessages(true, 0); err != nil || strings.Contains(s, "new task") || !strings.Contains(s, "awaiting delivery") {
					t.Errorf("in flight: %q %v", s, err)
				}
				if mode == "refused" {
					return errors.New("rejected")
				}
				if mode == "result unavailable" {
					messagesPath = badStore
				}
				return nil
			}
			if mode == "store unavailable" {
				messagesPath = badStore
			}
			how, err := deliverListNotice("worker", "new task")
			messagesPath = store
			if mode == "store unavailable" {
				if calls != 0 || err == nil {
					t.Errorf("untracked dispatch %d %v", calls, err)
				}
				return
			}
			if calls != 1 || err != nil {
				t.Fatalf("queue: %d %q %v", calls, how, err)
			}
			if mode == "result unavailable" && (!strings.Contains(how, "codex queue") || !strings.Contains(how, "record")) {
				t.Errorf("delivery result failure missing: %q", how)
			}
			if checkInbox(id) == nil {
				t.Error("missing unresolved close hold")
			}
			if mode == "refused" {
				got, err := readMessages(false, 0)
				if err != nil || strings.Count(got, "new task") != 1 || checkInbox(id) != nil {
					t.Errorf("recovery: %q, %v", got, err)
				}
			}
		})
	}
}

func TestRepeatedListNoticesHaveSeparateReceipts(t *testing.T) {
	const id = "thread-one"
	msgTest(t, sessions.Caller{ID: id, Kind: "codex", Name: "worker"}, nil)
	oldQ, oldNamed := sessions.CodexQueue, github.LiveNamed
	t.Cleanup(func() { sessions.CodexQueue, github.LiveNamed = oldQ, oldNamed })
	github.LiveNamed = func(string) []github.PRClaim { return []github.PRClaim{{Session: id, Name: "worker", Kind: "codex"}} }
	var wires []string
	check := func(inFlight bool) {
		t.Helper()
		box, err := readInbox()
		if err != nil || len(box.Messages) != len(wires) {
			t.Fatalf("inbox: %v %v", box, err)
		}
		for i, m := range box.Messages {
			if m.Text != ListNoticeNote+"new task" || !strings.Contains(wires[i], m.ID) || !transcript.CodexNotice(wires[i]) || !bytes.Equal(m.QueueDigest, transcript.CodexInputDigest(wires[i])) || !m.queuedInput() || m.Pushing != (inFlight && i == len(wires)-1) {
				t.Fatalf("wire %q and inbox item %+v disagree", wires[i], m)
			}
		}
	}
	sessions.CodexQueue = func(thread, text string) error { wires = append(wires, text); check(true); return nil }
	for range 2 {
		if _, err := deliverListNotice("worker", "new task"); err != nil {
			t.Fatal(err)
		}
		check(false)
	}
	if len(wires) != 2 || wires[0] == wires[1] {
		t.Fatalf("identical delivery identities: %q", wires)
	}
}
