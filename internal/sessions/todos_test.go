package sessions

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// todoFiles points todos.json and launch-parents.json at a fresh folder.
func todoFiles(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	oldT, oldP := TodosPath, ParentsPath
	TodosPath = func() string { return filepath.Join(dir, "todos.json") }
	ParentsPath = func() string { return filepath.Join(dir, "launch-parents.json") }
	t.Cleanup(func() { TodosPath, ParentsPath = oldT, oldP })
}

var todoNow = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func TestTodoAddTickEditDrop(t *testing.T) {
	todoFiles(t)
	me := TodoActor{Name: "orch", ID: "id-1"}
	own := TodoOwner{Name: "orch", ID: "id-1"}
	a, err := AddTodo(me, own, "review the  login\nPR", "https://github.com/o/r/pull/1", "worker-a", todoNow)
	if err != nil {
		t.Fatal(err)
	}
	if a.ID != 1 || a.Text != "review the login PR" || a.Assignee != "worker-a" {
		t.Fatalf("added %+v", a)
	}
	b, _ := AddTodo(me, own, "write the docs", "", "", todoNow)
	if b.ID != 2 {
		t.Fatalf("second id %d", b.ID)
	}
	if _, err := TickTodo(me, own, 1, false, todoNow.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	l := LoadTodos().Lists["orch"]
	if l.OpenCount() != 1 || l.OwnerID != "id-1" {
		t.Fatalf("list %+v", l)
	}
	if s := l.Sorted(); s[0].ID != 2 || s[1].ID != 1 {
		t.Fatalf("open items should come first: %+v", s)
	}
	text := "write the README"
	if e, err := EditTodo(me, own, 2, TodoChange{Text: &text}); err != nil || e.Text != text {
		t.Fatalf("edit %+v %v", e, err)
	}
	if _, err := DropTodo(me, own, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := DropTodo(me, own, 2); err == nil {
		t.Fatal("dropping a dropped item should fail")
	}
	// Ids aren't reused while the list exists.
	c, _ := AddTodo(me, own, "again", "", "", todoNow)
	if c.ID != 3 {
		t.Fatalf("id %d, want 3", c.ID)
	}
}

func TestTodoWhoMayChange(t *testing.T) {
	todoFiles(t)
	if err := SetParents([]ParentRec{
		{Child: "orch", Parent: "top", ParentID: "id-top"},
		{Child: "worker-a", Parent: "orch", ParentID: "id-orch"},
	}); err != nil {
		t.Fatal(err)
	}
	own := TodoOwner{Name: "orch"}
	if _, err := AddTodo(TodoActor{Name: "top", ID: "id-top"}, own, "from the parent", "", "worker-a", todoNow); err != nil {
		t.Fatalf("the parent may add: %v", err)
	}
	// A grandparent by id only (renamed since).
	if err := SetParents([]ParentRec{{Child: "top", Parent: "root", ParentID: "id-root"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := AddTodo(TodoActor{Name: "root-renamed", ID: "id-root"}, own, "from the grandparent", "", "", todoNow); err != nil {
		t.Fatalf("an ancestor by id may add: %v", err)
	}
	if _, err := AddTodo(TodoActor{Name: "stranger", ID: "id-x"}, own, "nope", "", "", todoNow); err == nil || !strings.Contains(err.Error(), "may not change") {
		t.Fatalf("a stranger was let in: %v", err)
	}
	// The child is below, not above: it may not add.
	worker := TodoActor{Name: "worker-a", ID: "id-w"}
	if _, err := AddTodo(worker, own, "nope", "", "", todoNow); err == nil {
		t.Fatal("a child may not add to its parent's list")
	}
	// But it may tick the item it's assigned, and only that, and not reopen it.
	if _, err := TickTodo(worker, own, 1, false, todoNow); err != nil {
		t.Fatalf("the assignee may tick its item: %v", err)
	}
	if _, err := TickTodo(worker, own, 2, false, todoNow); err == nil {
		t.Fatal("the assignee ticked another item")
	}
	if _, err := TickTodo(worker, own, 1, true, todoNow); err == nil {
		t.Fatal("the assignee reopened its item")
	}
	if _, err := DropTodo(worker, own, 1); err == nil {
		t.Fatal("the assignee dropped its item")
	}
	// The person at the keyboard may change anything.
	if _, err := TickTodo(TodoActor{User: true}, own, 1, true, todoNow); err != nil {
		t.Fatal(err)
	}
	if _, err := AddTodo(TodoActor{User: true}, TodoOwner{Name: "anyone"}, "by hand", "", "", todoNow); err != nil {
		t.Fatal(err)
	}
}

func TestTodoFollowsRenameAndClear(t *testing.T) {
	todoFiles(t)
	if _, err := AddTodo(TodoActor{Name: "old", ID: "id-1"}, TodoOwner{Name: "old", ID: "id-1"}, "one", "", "", todoNow); err != nil {
		t.Fatal(err)
	}
	f := LoadTodos()
	if f.TodoOpenFor("new", "id-1") != 1 {
		t.Fatal("a renamed session should find its list by its id")
	}
	// Its next change moves the list to its new name.
	if _, err := AddTodo(TodoActor{Name: "new", ID: "id-1"}, TodoOwner{Name: "new", ID: "id-1"}, "two", "", "", todoNow); err != nil {
		t.Fatal(err)
	}
	f = LoadTodos()
	if _, ok := f.Lists["old"]; ok || f.Lists["new"].OpenCount() != 2 {
		t.Fatalf("lists %+v", f.Lists)
	}
	// A /clear: same name, new id. Found by name; the id follows.
	if _, err := AddTodo(TodoActor{Name: "new", ID: "id-2"}, TodoOwner{Name: "new", ID: "id-2"}, "three", "", "", todoNow); err != nil {
		t.Fatal(err)
	}
	if l := LoadTodos().Lists["new"]; l.OwnerID != "id-2" || l.OpenCount() != 3 {
		t.Fatalf("list %+v", l)
	}
}

func TestTodoCleansWhatEnters(t *testing.T) {
	todoFiles(t)
	me := TodoActor{User: true}
	own := TodoOwner{Name: "orch"}
	a, err := AddTodo(me, own, "red \x1b[31mtext\x1b[0m\x07 here", "", "", todoNow)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(a.Text, "\x1b\x07") {
		t.Fatalf("escapes kept: %q", a.Text)
	}
	for _, bad := range []struct{ text, link, assignee string }{
		{"", "", ""},
		{"   \n ", "", ""},
		{strings.Repeat("x", todoTextMax+1), "", ""},
		{"ok", "javascript:alert(1)", ""},
		{"ok", "not a url", ""},
		{"ok", "https://", ""},
		{"ok", "", "has space"},
		{"ok", "", "\x1b[31m"},
	} {
		if _, err := AddTodo(me, own, bad.text, bad.link, bad.assignee, todoNow); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	if _, err := AddTodo(me, TodoOwner{Name: ""}, "ok", "", "", todoNow); err == nil {
		t.Error("a list for a session with no name")
	}
}

func TestTodoDropsOldDoneItems(t *testing.T) {
	todoFiles(t)
	me := TodoActor{User: true}
	own := TodoOwner{Name: "orch"}
	AddTodo(me, own, "old", "", "", todoNow)
	AddTodo(me, own, "new", "", "", todoNow)
	TickTodo(me, own, 1, false, time.Now().Add(-todoDoneKeep-time.Hour))
	TickTodo(me, own, 2, false, time.Now()) // this write drops item 1
	l := LoadTodos().Lists["orch"]
	if len(l.Items) != 1 || l.Items[0].ID != 2 {
		t.Fatalf("items %+v", l.Items)
	}
	DropTodo(me, own, 2)
	if _, ok := LoadTodos().Lists["orch"]; ok {
		t.Fatal("an empty list should go")
	}
}

func TestTodoConcurrentAddsGetDistinctIDs(t *testing.T) {
	todoFiles(t)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := AddTodo(TodoActor{User: true}, TodoOwner{Name: "orch"}, fmt.Sprint("item ", i), "", "", todoNow); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	seen := map[int]bool{}
	for _, it := range LoadTodos().Lists["orch"].Items {
		if seen[it.ID] {
			t.Fatalf("id %d twice", it.ID)
		}
		seen[it.ID] = true
	}
	if len(seen) != 20 {
		t.Fatalf("%d items, want 20", len(seen))
	}
}
