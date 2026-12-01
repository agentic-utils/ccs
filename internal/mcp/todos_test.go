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

// todoSetup points todos.json and launch-parents.json at a fresh folder and
// makes the calling session c (ok false: none).
func todoSetup(t *testing.T, c sessions.Caller, ok bool) {
	t.Helper()
	dir := t.TempDir()
	oldT, oldP, oldC := sessions.TodosPath, sessions.ParentsPath, sessions.CallingSession
	sessions.TodosPath = func() string { return filepath.Join(dir, "todos.json") }
	sessions.ParentsPath = func() string { return filepath.Join(dir, "launch-parents.json") }
	sessions.CallingSession = func() (sessions.Caller, bool) { return c, ok }
	t.Cleanup(func() { sessions.TodosPath, sessions.ParentsPath, sessions.CallingSession = oldT, oldP, oldC })
}

func todoTool(t *testing.T, name string, args map[string]any) (string, error) {
	t.Helper()
	raw, _ := json.Marshal(args)
	return Call(name, raw, func() ([]transcript.Conversation, error) { return nil, nil })
}

func TestTodoToolsOnOwnList(t *testing.T) {
	todoSetup(t, sessions.Caller{Name: "orch", ID: "id-o"}, true)
	out, err := todoTool(t, "todo_add", map[string]any{"text": "merge the auth PR", "link": "https://github.com/o/r/pull/7", "assignee": "worker-a"})
	if err != nil || !strings.Contains(out, "#1") {
		t.Fatalf("add: %q %v", out, err)
	}
	todoTool(t, "todo_add", map[string]any{"text": "write the docs"})
	if _, err := todoTool(t, "todo_done", map[string]any{"id": 1}); err != nil {
		t.Fatal(err)
	}
	out, _ = todoTool(t, "todo_list", nil)
	if !strings.Contains(out, "1 open, 1 done") || !strings.Contains(out, "#2 [ ] write the docs") || strings.Contains(out, "merge the auth") {
		t.Errorf("list without done:\n%s", out)
	}
	out, _ = todoTool(t, "todo_list", map[string]any{"include_done": true})
	if !strings.Contains(out, "#1 [x] merge the auth PR · → worker-a · https://github.com/o/r/pull/7 · done") {
		t.Errorf("list with done:\n%s", out)
	}
	if out, err := todoTool(t, "todo_edit", map[string]any{"id": 2, "link": "https://linear.app/x/issue/A-1"}); err != nil || !strings.Contains(out, "linear.app") {
		t.Errorf("edit: %q %v", out, err)
	}
	if _, err := todoTool(t, "todo_drop", map[string]any{"id": 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := todoTool(t, "todo_done", nil); err == nil {
		t.Error("todo_done with no id")
	}
	if _, err := todoTool(t, "todo_add", map[string]any{"text": "x", "link": "file:///etc/passwd"}); err == nil {
		t.Error("a file: link")
	}
}

func TestTodoToolsOnAnothersList(t *testing.T) {
	todoSetup(t, sessions.Caller{Name: "worker-a", ID: "id-w"}, true)
	if err := sessions.SetParents([]sessions.ParentRec{{Child: "worker-a", Parent: "orch", ParentID: "id-o"}}); err != nil {
		t.Fatal(err)
	}
	sessions.AddTodo(sessions.TodoActor{User: true}, sessions.TodoOwner{Name: "orch"}, "yours", "", "worker-a", time.Now())
	sessions.AddTodo(sessions.TodoActor{User: true}, sessions.TodoOwner{Name: "orch"}, "not yours", "", "", time.Now())
	// Anyone may read; the worker isn't above orch, so it can't add...
	if out, err := todoTool(t, "todo_list", map[string]any{"orchestrator": "orch"}); err != nil || !strings.Contains(out, "orch's todo list: 2 open") {
		t.Errorf("read: %q %v", out, err)
	}
	if _, err := todoTool(t, "todo_add", map[string]any{"orchestrator": "orch", "text": "nope"}); err == nil {
		t.Error("a child added to its parent's list")
	}
	// ...but ticks its own item.
	if _, err := todoTool(t, "todo_done", map[string]any{"orchestrator": "orch", "id": 1}); err != nil {
		t.Errorf("the assignee ticks its item: %v", err)
	}
	if _, err := todoTool(t, "todo_done", map[string]any{"orchestrator": "orch", "id": 2}); err == nil {
		t.Error("ticked an item assigned to nobody")
	}
}

func TestTodoToolsNeedAName(t *testing.T) {
	todoSetup(t, sessions.Caller{}, false)
	if _, err := todoTool(t, "todo_list", nil); err == nil || !strings.Contains(err.Error(), "pass orchestrator") {
		t.Errorf("no caller: %v", err)
	}
	todoSetup(t, sessions.Caller{ID: "id-x"}, true)
	if _, err := todoTool(t, "todo_add", map[string]any{"text": "x"}); err == nil || !strings.Contains(err.Error(), "/rename") {
		t.Errorf("an unnamed caller: %v", err)
	}
}

func TestOpenTodosShowInListAndTriage(t *testing.T) {
	todoSetup(t, sessions.Caller{}, false)
	defer stubOwned(nil)()
	sessions.AddTodo(sessions.TodoActor{User: true}, sessions.TodoOwner{Name: "orch"}, "one", "", "", time.Now())
	sessions.AddTodo(sessions.TodoActor{User: true}, sessions.TodoOwner{Name: "orch"}, "two", "", "", time.Now())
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
	oldT := sessions.TodosPath
	dir := t.TempDir()
	sessions.TodosPath = func() string { return filepath.Join(dir, "todos.json") }
	t.Cleanup(func() { sessions.TodosPath = oldT })
	sessions.AddTodo(sessions.TodoActor{User: true}, sessions.TodoOwner{Name: "boss"}, "plan", "", "", time.Now())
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
	// A period that ended earlier says nothing about now.
	cards, _ = BuildReport(ReportOpts{From: t0, To: now.Add(-time.Hour), Now: now})
	for _, c := range cards {
		if c.TodosOpen != 0 {
			t.Errorf("%s: a past period counted todos", c.Orchestrator)
		}
	}
}
