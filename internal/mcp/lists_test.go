package mcp

import (
	"encoding/json"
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
	if !strings.Contains(out, "orch's todos: 1 open, 1 done") || !strings.Contains(out, "#2 [ ] write the docs") || strings.Contains(out, "merge the auth") || !strings.Contains(out, "other lists: ideas (1 open)") {
		t.Errorf("todos without done:\n%s", out)
	}
	out, _ = listTool(t, "list_items", map[string]any{"include_done": true})
	if !strings.Contains(out, "#1 [x] merge the auth PR · → worker-a · https://github.com/o/r/pull/7 · done") {
		t.Errorf("todos with done:\n%s", out)
	}
	out, _ = listTool(t, "list_items", map[string]any{"list": "ideas"})
	if !strings.Contains(out, "orch's ideas: 1 open") || !strings.Contains(out, "#1 [ ] cache PR lookups") || !strings.Contains(out, "other lists: todos (1 open)") {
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
	if out, _ := listTool(t, "todo_list", nil); !strings.Contains(out, "#1 [ ] old name") {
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
	sessions.AddItem(sessions.ListActor{User: true}, sessions.ListOwner{Name: "orch"}, "yours", "", "worker-a", time.Now())
	sessions.AddItem(sessions.ListActor{User: true}, sessions.ListOwner{Name: "orch"}, "not yours", "", "", time.Now())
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
	sessions.AddItem(sessions.ListActor{User: true}, sessions.ListOwner{Name: "orch"}, "one", "", "", time.Now())
	sessions.AddItem(sessions.ListActor{User: true}, sessions.ListOwner{Name: "orch"}, "two", "", "", time.Now())
	sessions.AddItem(sessions.ListActor{User: true}, sessions.ListOwner{Name: "orch", List: "ideas"}, "not counted", "", "", time.Now())
	convs := []transcript.Conversation{{SessionID: "id-o", Title: "orch", IsCustomTitle: true, Cwd: "/x"}}
	if out := mcpList(convs, nil, nil, 10); !strings.Contains(out, "todos: 2 open") {
		t.Errorf("list_sessions:\n%s", out)
	}
	live := map[string]sessions.LiveSession{"id-o": {PID: 1, Stat: sessions.SessionStat{Status: "idle", Name: "orch"}}}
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
	sessions.AddItem(sessions.ListActor{User: true}, sessions.ListOwner{Name: "boss"}, "plan", "", "", time.Now())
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
