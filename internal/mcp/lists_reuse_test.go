package mcp

import (
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestReusedWorkerNameKeepsOriginalTodos(t *testing.T) {
	listSetup(t, sessions.Caller{Name: "worker", ID: "new"}, true)
	defer stubOwned(nil)()
	sent := stubTodoNudges(t, nil)
	now := time.Now()
	old := sessions.ListActor{Name: "worker", ID: "old"}
	owner := sessions.ListOwner{Name: "worker", ID: "old"}
	for _, title := range []string{"finish before handing over", "held for approval"} {
		var block []string
		if strings.HasPrefix(title, "held") {
			block = []string{"#1"}
		}
		if _, err := sessions.AddItem(old, owner, title, "", "", now, block...); err != nil {
			t.Fatal(err)
		}
	}
	runningAs(t, map[string]string{"old": "builder", "new": "worker"})
	// Before anyone writes again the file is still keyed by the old name.
	convs := []transcript.Conversation{{SessionID: "old", Title: "builder", IsCustomTitle: true}, {SessionID: "new", Title: "worker", IsCustomTitle: true}}
	live := map[string]sessions.LiveSession{
		"old": {PID: 21, Stat: sessions.SessionStat{Name: "builder", Status: "idle"}},
		"new": {PID: 22, Stat: sessions.SessionStat{Name: "worker", Status: "idle"}},
	}
	check := func(where, id string, open, blocked int) {
		t.Helper()
		if id == "new" && (open != 0 || blocked != 0) || id == "old" && (open != 2 || blocked != 1) {
			t.Errorf("%s %s has %d open, %d blocked", where, id, open, blocked)
		}
	}
	for _, r := range SessionRows(convs, live, false, now) {
		check("sessions", r.Session, r.TodosOpen, r.TodosBlocked)
	}
	for _, r := range TriageRows(convs, live, now, DefaultStallAfter) {
		check("triage", r.Session, r.TodosOpen, r.TodosBlocked)
	}
	for _, c := range convs {
		out := mcpList([]transcript.Conversation{c}, live, nil, sessions.LiveNames(live), 3)
		if strings.Contains(out, "todos: 2 open") != (c.SessionID == "old") {
			t.Errorf("list_sessions %s: %s", c.SessionID, out)
		}
	}
	for _, name := range []string{"", "worker", "builder"} {
		out, err := listTool(t, "list_items", map[string]any{"session": name})
		if err != nil || strings.Contains(out, "finish before handing over") != (name == "builder") {
			t.Errorf("list_items %q: %s %v", name, out, err)
		}
	}
	// Even stale triage must not send the previous owner's text to the new holder.
	var rows []TriageRow
	for _, c := range convs {
		rows = append(rows, TriageRow{Name: c.Title, Session: c.SessionID, Kind: "codex", Bucket: BucketStalled, Idle: "30m", TodosOpen: 2, TodosBlocked: 1})
	}
	evs := nudgeTodos(rows, now)
	if len(*sent) != 1 || len(evs) != 1 || !strings.HasPrefix((*sent)[0], "builder: ") || !strings.Contains((*sent)[0], "#1 finish before handing over") || strings.Contains((*sent)[0], "held for approval") {
		t.Errorf("wrong recipients or items: %v", *sent)
	}
	if f := sessions.LoadLists(); f.Sessions["worker"] == nil || f.Sessions["worker"].OwnerID != "old" || f.Sessions["builder"] != nil {
		t.Fatal("read changed ownership")
	}
}

func TestClearedWorkerStillSeesOwnTodos(t *testing.T) {
	listSetup(t, sessions.Caller{Name: "worker", ID: "next"}, true)
	if _, err := sessions.AddItem(sessions.ListActor{Name: "worker", ID: "before"}, sessions.ListOwner{Name: "worker", ID: "before"}, "continue this", "", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	runningAs(t, map[string]string{"next": "worker"})
	if out, err := listTool(t, "list_items", nil); err != nil || !strings.Contains(out, "continue this") {
		t.Fatalf("restart lost list: %v %s", err, out)
	}
}

func TestTodoNudgeKeepsOldItemNumbersSeparate(t *testing.T) {
	listSetup(t, sessions.Caller{Name: "builder", ID: "old"}, true)
	now := time.Now()
	sent := stubTodoNudges(t, nil)
	if err := sessions.WithLists(func(f *sessions.ListsFile) bool {
		for _, key := range []string{"builder", "worker"} {
			it := sessions.Item{ID: 1, Text: "follow up as " + key, Created: now}
			if key == "builder" {
				it.Created = now.Add(time.Minute)
				it.BlockedBy = []sessions.Blocker{{Text: "waiting for review", At: now}}
			}
			f.Sessions[key] = &sessions.SessionLists{OwnerID: "old", Lists: map[string]*sessions.List{sessions.DefaultList: {Items: []sessions.Item{it}, Next: 2}}}
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	runningAs(t, map[string]string{"old": "builder", "new": "worker"})
	row := TriageRow{Name: "builder", Session: "old", Kind: "codex", Bucket: BucketStalled, Idle: "30m", TodosOpen: 2, TodosBlocked: 1}
	nudgeTodos([]TriageRow{row}, now)
	if len(*sent) != 1 || !strings.Contains((*sent)[0], "worker#1 follow up as worker") || strings.Contains((*sent)[0], "follow up as builder") {
		t.Errorf("old list number missing its name: %v", *sent)
	}
	out, err := listTool(t, "list_items", nil)
	if err != nil || !strings.Contains(out, "follow up as worker") || strings.Contains(out, `pass session "worker"`) {
		t.Errorf("suggested editing another session: %q %v", out, err)
	}
	row.Name = "chief"
	runningAs(t, map[string]string{"old": "chief", "new": "worker"})
	nudgeTodos([]TriageRow{row}, now.Add(30*time.Minute))
	if len(*sent) != 1 {
		t.Errorf("early reminder after rename: %v", *sent)
	}
	nudgeTodos([]TriageRow{row}, now.Add(61*time.Minute))
	if len(*sent) != 2 || !strings.HasPrefix((*sent)[1], "chief: ") {
		t.Errorf("reminder lost after rename: %v", *sent)
	}
}

func TestTodoNudgeReadsLiveOwnersOncePerPass(t *testing.T) {
	listSetup(t, sessions.Caller{Name: "one", ID: "old"}, true)
	now := time.Now()
	sent := stubTodoNudges(t, nil)
	var rows []TriageRow
	for _, name := range []string{"one", "two"} {
		if _, err := sessions.AddItem(sessions.ListActor{Name: name, ID: name}, sessions.ListOwner{Name: name, ID: name}, "check the result", "", "", now); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, TriageRow{Name: name, Session: name, Kind: "codex", Bucket: BucketStalled, Idle: "30m", TodosOpen: 1})
	}
	scans := 0
	runningAs(t, nil)
	sessions.RunningNames = func() map[string]string { scans++; return map[string]string{"one": "", "two": ""} }
	nudgeTodos(rows, now)
	if scans != 0 || len(*sent) != 2 {
		t.Errorf("ordinary batch scanned %d times, %d sent", scans, len(*sent))
	}
	for i := range rows {
		rows[i].Session += "-new"
	}
	nudgeTodos(rows, now)
	if scans != 1 || len(*sent) != 2 {
		t.Errorf("collisions scanned %d times, %d sent", scans, len(*sent))
	}
}

func TestListLiveNamesKeepUnknownTitle(t *testing.T) {
	names := sessions.LiveNames(map[string]sessions.LiveSession{"old": {Codex: true, PID: 1234}, "new": {Stat: sessions.SessionStat{Name: "worker"}}})
	lf := sessions.ListsFile{Sessions: map[string]*sessions.SessionLists{"worker": {OwnerID: "old"}}}
	if got := lf.OwnedBy("worker", "new", names); len(got) != 0 {
		t.Errorf("list handed to a replacement while the owner is still running: %v", names)
	}
}
