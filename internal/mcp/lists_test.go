package mcp

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// listSetup points lists.json, todos.json and launch-parents.json at a
// fresh folder and makes the calling session c (ok false: none).
func listSetup(t *testing.T, c sessions.Caller, ok bool) {
	t.Helper()
	dir := t.TempDir()
	oldL, oldT, oldP, oldC := sessions.ListsPath, sessions.LegacyTodosPath, sessions.ParentsPath, sessions.CallingSession
	sessions.ListsPath = func() string { return filepath.Join(dir, "lists.json") }
	sessions.LegacyTodosPath = func() string { return filepath.Join(dir, "todos.json") }
	sessions.ParentsPath = func() string { return filepath.Join(dir, "launch-parents.json") }
	sessions.CallingSession = func() (sessions.Caller, bool) { return c, ok }
	t.Cleanup(func() {
		sessions.ListsPath, sessions.LegacyTodosPath, sessions.ParentsPath, sessions.CallingSession = oldL, oldT, oldP, oldC
	})
}

// runningAs makes the running sessions these, name by id.
func runningAs(t *testing.T, names map[string]string) {
	t.Helper()
	old := sessions.RunningNames
	sessions.RunningNames = func() map[string]string { return names }
	t.Cleanup(func() { sessions.RunningNames = old })
}

func listTool(t *testing.T, name string, args map[string]any) (string, error) {
	t.Helper()
	raw, _ := json.Marshal(args)
	return Call(name, raw, func() ([]transcript.Conversation, error) { return nil, nil })
}

func TestListToolsOnOwnLists(t *testing.T) {
	listSetup(t, sessions.Caller{Name: "orch", ID: "id-o"}, true)
	out, err := listTool(t, "list_add", map[string]any{"text": "merge the auth PR", "link": "https://github.com/o/r/pull/7", "assignee": "worker-a"})
	if err != nil || !strings.Contains(out, "added #1 to orch's todos") {
		t.Fatalf("add: %q %v", out, err)
	}
	listTool(t, "list_add", map[string]any{"text": "write the docs"})
	listTool(t, "list_add", map[string]any{"text": "cache PR lookups", "list": "ideas"})
	if _, err := listTool(t, "list_done", map[string]any{"id": 1}); err != nil {
		t.Fatal(err)
	}
	out, _ = listTool(t, "list_items", nil)
	if !strings.Contains(out, "orch's todos: 1 open, 1 done") || !strings.Contains(out, "#2 ☐ write the docs") || strings.Contains(out, "merge the auth") || !strings.Contains(out, "other lists: ideas (1 open)") {
		t.Errorf("todos without done:\n%s", out)
	}
	out, _ = listTool(t, "list_items", map[string]any{"include_done": true})
	if !strings.Contains(out, "#1 ☒ merge the auth PR · → worker-a · https://github.com/o/r/pull/7 · done") {
		t.Errorf("todos with done:\n%s", out)
	}
	out, _ = listTool(t, "list_items", map[string]any{"list": "ideas"})
	if !strings.Contains(out, "orch's ideas: 1 open") || !strings.Contains(out, "#1 ☐ cache PR lookups") || !strings.Contains(out, "other lists: todos (1 open)") {
		t.Errorf("ideas:\n%s", out)
	}
	out, _ = listTool(t, "list_items", map[string]any{"all": true})
	if strings.Index(out, "orch's todos") > strings.Index(out, "orch's ideas") || strings.Contains(out, "other lists") {
		t.Errorf("all, todos first:\n%s", out)
	}
	if out, err := listTool(t, "list_edit", map[string]any{"id": 2, "link": "https://linear.app/x/issue/A-1"}); err != nil || !strings.Contains(out, "linear.app") {
		t.Errorf("edit: %q %v", out, err)
	}
	if _, err := listTool(t, "list_drop", map[string]any{"id": 1, "list": "ideas"}); err != nil {
		t.Fatal(err)
	}
	if _, err := listTool(t, "list_done", nil); err == nil {
		t.Error("list_done with no id")
	}
	if _, err := listTool(t, "list_add", map[string]any{"text": "x", "link": "file:///etc/passwd"}); err == nil {
		t.Error("a file: link")
	}
}

func TestTodoToolsStillAnswer(t *testing.T) {
	listSetup(t, sessions.Caller{Name: "orch", ID: "id-o"}, true)
	if out, err := listTool(t, "todo_add", map[string]any{"text": "old name"}); err != nil || !strings.Contains(out, "orch's todos") {
		t.Fatalf("todo_add: %q %v", out, err)
	}
	if out, _ := listTool(t, "todo_list", nil); !strings.Contains(out, "#1 ☐ old name") {
		t.Errorf("todo_list:\n%s", out)
	}
	for _, tool := range mcpTools {
		if strings.HasPrefix(tool["name"].(string), "todo_") {
			t.Errorf("%s is listed: the aliases answer without being offered", tool["name"])
		}
	}
}

func TestListToolsOnAnothersList(t *testing.T) {
	listSetup(t, sessions.Caller{Name: "worker-a", ID: "id-w"}, true)
	if err := sessions.SetParents([]sessions.ParentRec{{Child: "worker-a", Parent: "orch", ParentID: "id-o"}}); err != nil {
		t.Fatal(err)
	}
	sessions.AddItem(sessions.ListActor{Name: "orch"}, sessions.ListOwner{Name: "orch"}, "yours", "", "worker-a", time.Now())
	sessions.AddItem(sessions.ListActor{Name: "orch"}, sessions.ListOwner{Name: "orch"}, "not yours", "", "", time.Now())
	if out, err := listTool(t, "list_items", map[string]any{"session": "orch"}); err != nil || !strings.Contains(out, "orch's todos: 2 open") {
		t.Errorf("read: %q %v", out, err)
	}
	if _, err := listTool(t, "list_add", map[string]any{"session": "orch", "text": "nope"}); err == nil {
		t.Error("a child added to its parent's list")
	}
	if _, err := listTool(t, "list_done", map[string]any{"session": "orch", "id": 1}); err != nil {
		t.Errorf("the assignee ticks its item: %v", err)
	}
	// orchestrator is the first release's name for session.
	if _, err := listTool(t, "todo_done", map[string]any{"orchestrator": "orch", "id": 2}); err == nil {
		t.Error("ticked an item assigned to nobody")
	}
}

func TestListToolsNeedAName(t *testing.T) {
	listSetup(t, sessions.Caller{}, false)
	if _, err := listTool(t, "list_items", nil); err == nil || !strings.Contains(err.Error(), "pass session") {
		t.Errorf("no caller: %v", err)
	}
	listSetup(t, sessions.Caller{ID: "id-x"}, true)
	if _, err := listTool(t, "list_add", map[string]any{"text": "x"}); err == nil || !strings.Contains(err.Error(), "/rename") {
		t.Errorf("an unnamed caller: %v", err)
	}
}

func TestOpenTodosShowInListAndTriage(t *testing.T) {
	listSetup(t, sessions.Caller{}, false)
	defer stubOwned(nil)()
	sessions.AddItem(sessions.ListActor{Name: "orch"}, sessions.ListOwner{Name: "orch"}, "one", "", "", time.Now())
	sessions.AddItem(sessions.ListActor{Name: "orch"}, sessions.ListOwner{Name: "orch"}, "two", "", "", time.Now())
	sessions.AddItem(sessions.ListActor{Name: "orch"}, sessions.ListOwner{Name: "orch", List: "ideas"}, "not counted", "", "", time.Now())
	convs := []transcript.Conversation{{SessionID: "id-o", Title: "orch", IsCustomTitle: true, Cwd: "/x"}}
	if out := mcpList(convs, nil, nil, nil, 10); !strings.Contains(out, "todos: 2 open") {
		t.Errorf("list_sessions:\n%s", out)
	}
	live := map[string]sessions.LiveSession{"id-o": {PID: 1, Stat: sessions.SessionStat{Status: "idle", Name: "orch"}}}
	now := time.Now()
	report := SessionRows(convs, live, false, now)
	raw, err := json.Marshal(report)
	if err != nil || !strings.Contains(string(raw), `"todos_open":2`) || !strings.Contains(sessionsText(report, now), "todos: 2 open") {
		t.Errorf("sessions: %s (%v)", raw, err)
	}
	rows := TriageRows(convs, live, time.Now(), DefaultStallAfter)
	if len(rows) != 1 || rows[0].TodosOpen != 2 {
		t.Errorf("triage: %+v", rows)
	}
	if !strings.Contains(triageText(rows), "todos: 2 open") {
		t.Errorf("triage text:\n%s", triageText(rows))
	}
}

func TestReportCountsOpenTodos(t *testing.T) {
	t0 := reportFixture(t)
	dir := t.TempDir()
	oldL, oldT := sessions.ListsPath, sessions.LegacyTodosPath
	sessions.ListsPath = func() string { return filepath.Join(dir, "lists.json") }
	sessions.LegacyTodosPath = func() string { return filepath.Join(dir, "todos.json") }
	t.Cleanup(func() { sessions.ListsPath, sessions.LegacyTodosPath = oldL, oldT })
	sessions.AddItem(sessions.ListActor{Name: "boss"}, sessions.ListOwner{Name: "boss"}, "plan", "", "", time.Now())
	now := time.Now()
	cards, err := BuildReport(ReportOpts{From: t0, To: now, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cards {
		if want := map[string]int{"boss": 1}[c.Orchestrator]; c.TodosOpen != want {
			t.Errorf("%s: %d open todos, want %d", c.Orchestrator, c.TodosOpen, want)
		}
	}
	cards, _ = BuildReport(ReportOpts{From: t0, To: now.Add(-time.Hour), Now: now})
	for _, c := range cards {
		if c.TodosOpen != 0 {
			t.Errorf("%s: a past period counted todos", c.Orchestrator)
		}
	}
}

func TestListItemsTree(t *testing.T) {
	listSetup(t, sessions.Caller{Name: "boss", ID: "id-boss"}, true)
	runningAs(t, map[string]string{"id-b": "worker-b"})

	out, err := listTool(t, "list_items", map[string]any{"tree": true})
	if err != nil || !strings.Contains(out, "below boss: no sessions") {
		t.Fatalf("no tree yet: %q %v", out, err)
	}
	if err := sessions.SetParents([]sessions.ParentRec{
		{Child: "sub-orch", Parent: "boss", ParentID: "id-boss"},
		{Child: "worker-b", Parent: "boss", ParentID: "id-boss"},
		{Child: "worker-c", Parent: "sub-orch"},
		{Child: "idle-kid", Parent: "boss"},
	}); err != nil {
		t.Fatal(err)
	}
	user := sessions.ListActor{Name: "boss", ID: "id-boss"}
	sessions.AddItem(user, sessions.ListOwner{Name: "boss"}, "own plan", "", "", time.Now())
	sessions.AddItem(user, sessions.ListOwner{Name: "worker-b"}, "fix the flaky test", "https://github.com/o/r/pull/9", "worker-b", time.Now())
	sessions.AddItem(user, sessions.ListOwner{Name: "worker-c"}, "write the migration", "", "", time.Now())
	sessions.AddItem(user, sessions.ListOwner{Name: "worker-c", List: "ideas"}, "an idea", "", "", time.Now())

	out, _ = listTool(t, "list_items", map[string]any{"tree": true})
	for _, want := range []string{
		"boss's todos: 1 open",
		"below boss: 4 sessions (1 running); open items on their todos:",
		"worker-b (running, child) · todos: 1 open\n  #1 ☐ fix the flaky test · → worker-b · https://github.com/o/r/pull/9",
		"worker-c (closed, under sub-orch) · todos: 1 open\n  #1 ☐ write the migration",
		"2 more sessions below with nothing open",
		"passing its session and id",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("tree lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "an idea") {
		t.Errorf("tree read another list:\n%s", out)
	}
	out, _ = listTool(t, "list_items", map[string]any{"tree": true, "all": true})
	if !strings.Contains(out, "worker-c (closed, under sub-orch) · ideas: 1 open") {
		t.Errorf("tree with all reads every list:\n%s", out)
	}
	out, _ = listTool(t, "list_items", map[string]any{"tree": true, "session": "sub-orch"})
	if !strings.Contains(out, "below sub-orch: 1 session (0 running)") || strings.Contains(out, "worker-b") {
		t.Errorf("another session's tree:\n%s", out)
	}
}

func TestListItemsTreeIsCapped(t *testing.T) {
	listSetup(t, sessions.Caller{Name: "boss", ID: "id-boss"}, true)
	var recs []sessions.ParentRec
	for i := range treeSessionsMax + 5 {
		name := fmt.Sprintf("w%03d", i)
		recs = append(recs, sessions.ParentRec{Child: name, Parent: "boss"})
		for j := range 5 {
			sessions.AddItem(sessions.ListActor{Name: name}, sessions.ListOwner{Name: name}, fmt.Sprintf("item %d", j), "", "", time.Now())
		}
	}
	sessions.SetParents(recs)
	out, _ := listTool(t, "list_items", map[string]any{"tree": true})
	if n := strings.Count(out, "☐ item"); n != treeItemsMax {
		t.Errorf("shown %d items, want %d", n, treeItemsMax)
	}
	total := (treeSessionsMax + 5) * 5
	if !strings.Contains(out, fmt.Sprintf("cut: %d more open items", total-treeItemsMax)) {
		t.Errorf("cut not said:\n%s", out[strings.LastIndex(out, "\n\n"):])
	}
}

// The tools print ☐ for an open item and ☒ for a done one, each followed by
// a space: the box's ink ends past its cell.
func TestItemLineBoxes(t *testing.T) {
	now := time.Now()
	open := itemLine(sessions.Item{Text: "feed the cat"}, now)
	done := itemLine(sessions.Item{Text: "walk the dog", Done: now.Add(-time.Hour)}, now)
	if !strings.HasPrefix(open, "☐ feed the cat") || !strings.HasPrefix(done, "☒ walk the dog") {
		t.Errorf("open %q, done %q", open, done)
	}
	if strings.Contains(open+done, "[ ]") || strings.Contains(open+done, "[x]") {
		t.Errorf("ASCII boxes left: %q %q", open, done)
	}
}

func TestListToolsBlockedBy(t *testing.T) {
	listSetup(t, sessions.Caller{Name: "worker", ID: "id-w"}, true)
	listTool(t, "list_add", map[string]any{"text": "fix the test"})
	out, err := listTool(t, "list_add", map[string]any{"text": "merge #5023", "blocked_by": []string{"#1", "reviewer approval"}})
	if err != nil || !strings.Contains(out, `blocked by #1, "reviewer approval"`) {
		t.Fatalf("add blocked: %q %v", out, err)
	}
	out, _ = listTool(t, "list_items", nil)
	if !strings.Contains(out, "worker's todos: 2 open (1 blocked), 0 done") {
		t.Errorf("counts the blocked:\n%s", out)
	}
	now := time.Now()
	live := map[string]sessions.LiveSession{"id-w": {PID: 1, Stat: sessions.SessionStat{Status: "idle", Name: "worker"}}}
	if got := sessionsText(SessionRows(nil, live, false, now), now); !strings.Contains(got, "todos: 2 open (1 blocked)") {
		t.Errorf("sessions without a transcript: %s", got)
	}
	if _, err := listTool(t, "list_edit", map[string]any{"id": 2, "blocked_by": []string{"#9"}}); err == nil {
		t.Error("a blocker naming no item is refused")
	}
	out, err = listTool(t, "list_edit", map[string]any{"id": 2, "blocked_by": []string{}})
	if err != nil || strings.Contains(out, "blocked by") {
		t.Errorf("[] unblocks: %q %v", out, err)
	}
}

// Notes go in with list_add and list_edit and come back whole from
// list_items; a tool's answer and the tree only say there are some.
func TestListToolsNotes(t *testing.T) {
	listSetup(t, sessions.Caller{Name: "worker", ID: "id-w"}, true)
	out, err := listTool(t, "list_add", map[string]any{"text": "ship the release", "notes": "commit abc\nthen tag it"})
	if err != nil || !strings.Contains(out, "ship the release · has notes") || strings.Contains(out, "commit abc") {
		t.Fatalf("add: %q %v", out, err)
	}
	out, _ = listTool(t, "list_items", nil)
	if !strings.Contains(out, "  #1 ☐ ship the release\n      notes: commit abc\n        then tag it\n") {
		t.Errorf("list_items gives them back:\n%s", out)
	}
	if err := sessions.SetParents([]sessions.ParentRec{{Child: "worker", Parent: "boss"}}); err != nil {
		t.Fatal(err)
	}
	out, _ = listTool(t, "list_items", map[string]any{"session": "boss", "tree": true})
	if !strings.Contains(out, "#1 ☐ ship the release · has notes") || strings.Contains(out, "commit abc") {
		t.Errorf("the tree only says so:\n%s", out)
	}
	if out, err := listTool(t, "list_edit", map[string]any{"id": 1, "notes": ""}); err != nil || strings.Contains(out, "notes") {
		t.Errorf("empty clears them: %q %v", out, err)
	}
	if _, err := listTool(t, "list_add", map[string]any{"text": strings.Repeat("x", 121)}); err == nil || !strings.Contains(err.Error(), "in notes") {
		t.Errorf("a long text is refused, pointing at notes: %v", err)
	}
}

// A renamed session is read and changed by its new name while its lists are
// still under the old one, and the tree shows it once, running.
func TestListToolsAfterRename(t *testing.T) {
	listSetup(t, sessions.Caller{Name: "boss", ID: "id-boss"}, true)
	if err := sessions.SetParents([]sessions.ParentRec{{Child: "worker", ChildID: "id-w", Parent: "boss", ParentID: "id-boss"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := listTool(t, "list_add", map[string]any{"session": "worker", "text": "check the build"}); err != nil {
		t.Fatal(err)
	}
	runningAs(t, map[string]string{"id-boss": "boss", "id-w": "builder"})
	out, err := listTool(t, "list_items", map[string]any{"tree": true})
	if err != nil || !strings.Contains(out, "below boss: 1 session (1 running)") || !strings.Contains(out, "builder (running, child) · todos: 1 open") {
		t.Errorf("tree after the rename: %v\n%s", err, out)
	}
	if out, _ := listTool(t, "list_items", map[string]any{"session": "builder"}); !strings.Contains(out, "check the build") {
		t.Errorf("read by its new name:\n%s", out)
	}
	if _, err := listTool(t, "list_edit", map[string]any{"session": "builder", "id": 1, "text": "check the release"}); err != nil {
		t.Errorf("the parent changes it by its new name: %v", err)
	}
	if f := sessions.LoadLists(); f.OpenFor("builder", "", "todos") != 1 || f.Sessions["worker"] != nil {
		t.Errorf("its lists move to the new name: %+v", f.Sessions)
	}
}

func TestListNoticesFollowRename(t *testing.T) {
	parents := sessions.ParentsFile{Parents: map[string]sessions.ParentRec{"helper": {Child: "helper", ChildID: "id-h"}}}
	cs := []sessions.ListChange{{Owner: "worker", OwnerID: "id-w", By: "boss", ByID: "id-b", Assignees: []string{"helper", "other"}}}
	got := currentNames(cs, parents, map[string]string{"id-w": "builder", "id-h": "aide"})[0]
	if got.Owner != "builder" || got.By != "boss" || strings.Join(got.Assignees, " ") != "aide other" {
		t.Errorf("%+v", got)
	}
	if cs[0].Assignees[0] != "helper" {
		t.Error("the change as kept was altered")
	}
}

func TestListToolsInProgress(t *testing.T) {
	listSetup(t, sessions.Caller{Name: "boss", ID: "id-boss"}, true)
	if err := sessions.SetParents([]sessions.ParentRec{{Child: "kid", Parent: "boss", ParentID: "id-boss"}}); err != nil {
		t.Fatal(err)
	}
	check := func(name string, args map[string]any, want string, active int) {
		t.Helper()
		out, err := listTool(t, name, args)
		if err != nil || !strings.Contains(out, want) || strings.Count(out, " · in progress") != active {
			t.Fatalf("%s %v: %q %v, want %q and %d in progress", name, args, out, err, want, active)
		}
	}
	check("list_add", map[string]any{"text": "Prepare", "assignee": "kid"}, "#1", 0)
	check("list_add", map[string]any{"text": "Write", "in_progress": true}, "#2", 1)
	check("list_add", map[string]any{"text": "Read", "session": "kid", "in_progress": true}, "#1", 1)
	check("list_edit", map[string]any{"id": 2, "notes": "part one"}, "has notes", 1)
	check("list_items", map[string]any{"tree": true}, "2 open", 2)
	check("list_edit", map[string]any{"id": 2, "in_progress": false}, "Write", 0)
	check("list_edit", map[string]any{"id": 1, "in_progress": true}, "Prepare", 1)
	check("list_edit", map[string]any{"id": 1, "blocked_by": []string{"approval"}}, `blocked by "approval"`, 0)
	if _, err := listTool(t, "list_edit", map[string]any{"id": 1, "in_progress": true}); err == nil {
		t.Error("started blocked task")
	}
	check("list_edit", map[string]any{"id": 1, "blocked_by": []string{}, "in_progress": true}, "Prepare", 1)
	check("list_done", map[string]any{"id": 1}, "done", 0)
	check("list_done", map[string]any{"id": 1, "reopen": true}, "Prepare", 0)
	for _, tool := range listTools {
		if name := tool["name"]; name == "list_add" || name == "list_edit" {
			props := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)
			if p, ok := props["in_progress"].(map[string]any); !ok || p["type"] != "boolean" {
				t.Errorf("%s lacks in_progress", name)
			}
		}
	}
	oldCaller := sessions.CallingSession
	sessions.CallingSession = func() (sessions.Caller, bool) { return sessions.Caller{Name: "kid", ID: "id-kid"}, true }
	defer func() { sessions.CallingSession = oldCaller }()
	if _, err := listTool(t, "list_edit", map[string]any{"session": "boss", "id": 1, "in_progress": true}); err == nil {
		t.Error("assignee edited parent list")
	}
}
