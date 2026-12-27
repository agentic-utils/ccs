package sessions

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// listFiles points lists.json, todos.json and launch-parents.json at a
// fresh folder.
func listFiles(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	oldL, oldT, oldP := ListsPath, LegacyTodosPath, ParentsPath
	ListsPath = func() string { return filepath.Join(dir, "lists.json") }
	LegacyTodosPath = func() string { return filepath.Join(dir, "todos.json") }
	ParentsPath = func() string { return filepath.Join(dir, "launch-parents.json") }
	t.Cleanup(func() { ListsPath, LegacyTodosPath, ParentsPath = oldL, oldT, oldP })
	return dir
}

// listOf is name's list kind as saved.
func listOf(name, kind string) *List { return LoadLists().Sessions[name].List(kind) }

// listNow is an hour ago, never a fixed date: LoadLists drops done items
// itemDoneKeep after their tick by the real clock, so a fixed date makes the
// tests that tick at listNow fail once it is a week old.
var listNow = time.Now().UTC().Add(-time.Hour).Truncate(time.Second)

func TestListAddTickEditDrop(t *testing.T) {
	listFiles(t)
	me := ListActor{Name: "orch", ID: "id-1"}
	own := ListOwner{Name: "orch", ID: "id-1"}
	a, err := AddItem(me, own, "review the  login\nPR", "https://github.com/o/r/pull/1", "worker-a", listNow)
	if err != nil {
		t.Fatal(err)
	}
	if a.ID != 1 || a.Text != "review the login PR" || a.Assignee != "worker-a" {
		t.Fatalf("added %+v", a)
	}
	b, _ := AddItem(me, own, "write the docs", "", "", listNow)
	if b.ID != 2 {
		t.Fatalf("second id %d", b.ID)
	}
	if _, err := TickItem(me, own, 1, false, listNow.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	l := listOf("orch", DefaultList)
	if l.OpenCount() != 1 || LoadLists().Sessions["orch"].OwnerID != "id-1" {
		t.Fatalf("list %+v", l)
	}
	if s := l.Sorted(); s[0].ID != 2 || s[1].ID != 1 {
		t.Fatalf("open items should come first: %+v", s)
	}
	text := "write the README"
	if e, err := EditItem(me, own, 2, ItemChange{Text: &text}); err != nil || e.Text != text {
		t.Fatalf("edit %+v %v", e, err)
	}
	if _, err := DropItem(me, own, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := DropItem(me, own, 2); err == nil {
		t.Fatal("dropping a dropped item should fail")
	}
	c, _ := AddItem(me, own, "again", "", "", listNow)
	if c.ID != 3 {
		t.Fatalf("id %d, want 3: ids aren't reused while the list exists", c.ID)
	}
}

func TestSeveralListsPerSession(t *testing.T) {
	listFiles(t)
	me := ListActor{Name: "orch"}
	AddItem(me, ListOwner{Name: "orch"}, "a todo", "", "", listNow)
	AddItem(me, ListOwner{Name: "orch", List: "Ideas"}, "an idea", "", "", listNow) // names are lower-cased
	AddItem(me, ListOwner{Name: "orch", List: "ideas"}, "another", "", "", listNow)
	s := LoadLists().Sessions["orch"]
	if got := s.Names(); len(got) != 2 || got[0] != "todos" || got[1] != "ideas" {
		t.Fatalf("names %v", got)
	}
	if s.List("ideas").OpenCount() != 2 || s.List("todos").OpenCount() != 1 || s.List("ideas").Items[1].ID != 2 {
		t.Fatalf("lists %+v", s.Lists)
	}
	if _, err := TickItem(me, ListOwner{Name: "orch", List: "risks"}, 1, false, listNow); err == nil {
		t.Error("ticking on a list that doesn't exist")
	}
	for _, bad := range []string{"has space", "UPPER/slash", "-dash", strings.Repeat("x", 33)} {
		if _, err := AddItem(me, ListOwner{Name: "orch", List: bad}, "x", "", "", listNow); err == nil {
			t.Errorf("list name %q accepted", bad)
		}
	}
	for i := range listsMax - 2 {
		if _, err := AddItem(me, ListOwner{Name: "orch", List: fmt.Sprint("l", i)}, "x", "", "", listNow); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := AddItem(me, ListOwner{Name: "orch", List: "onetoomany"}, "x", "", "", listNow); err == nil || !strings.Contains(err.Error(), "the most it can") {
		t.Errorf("an eleventh list: %v", err)
	}
	if _, err := AddItem(me, ListOwner{Name: "orch", List: "ideas"}, "an existing list still takes items", "", "", listNow); err != nil {
		t.Error(err)
	}
}

func TestListWhoMayChange(t *testing.T) {
	listFiles(t)
	if err := SetParents([]ParentRec{
		{Child: "orch", Parent: "top", ParentID: "id-top"},
		{Child: "worker-a", Parent: "orch", ParentID: "id-orch"},
	}); err != nil {
		t.Fatal(err)
	}
	own := ListOwner{Name: "orch"}
	if _, err := AddItem(ListActor{Name: "top", ID: "id-top"}, own, "from the parent", "", "worker-a", listNow); err != nil {
		t.Fatalf("the parent may add: %v", err)
	}
	if err := SetParents([]ParentRec{{Child: "top", Parent: "root", ParentID: "id-root"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := AddItem(ListActor{Name: "root-renamed", ID: "id-root"}, own, "from the grandparent", "", "", listNow); err != nil {
		t.Fatalf("an ancestor by id may add: %v", err)
	}
	if _, err := AddItem(ListActor{Name: "stranger", ID: "id-x"}, own, "nope", "", "", listNow); err == nil || !strings.Contains(err.Error(), "may not change") {
		t.Fatalf("a stranger was let in: %v", err)
	}
	if _, err := AddItem(ListActor{Name: "stranger"}, ListOwner{Name: "orch", List: "ideas"}, "nope", "", "", listNow); err == nil {
		t.Fatal("a stranger made a new list")
	}
	worker := ListActor{Name: "worker-a", ID: "id-w"}
	if _, err := AddItem(worker, own, "nope", "", "", listNow); err == nil {
		t.Fatal("a child may not add to its parent's list")
	}
	if _, err := TickItem(worker, own, 1, false, listNow); err != nil {
		t.Fatalf("the assignee may tick its item: %v", err)
	}
	if _, err := TickItem(worker, own, 2, false, listNow); err == nil {
		t.Fatal("the assignee ticked another item")
	}
	if _, err := TickItem(worker, own, 1, true, listNow); err == nil {
		t.Fatal("the assignee reopened its item")
	}
	if _, err := DropItem(worker, own, 1); err == nil {
		t.Fatal("the assignee dropped its item")
	}
	if _, err := TickItem(ListActor{Name: "root", ID: "id-root"}, own, 1, true, listNow); err != nil {
		t.Fatal(err)
	}
}

func TestFindAllOldNamesInOrder(t *testing.T) {
	f := ListsFile{Sessions: map[string]*SessionLists{
		"now": {OwnerID: "same"}, "early": {OwnerID: "same"}, "earlier": {OwnerID: "same"}, "elsewhere": {OwnerID: "other"},
	}}
	all := f.FindAll("now", "same")
	if len(all) != 3 || all[0].Key != "now" || all[1].Key != "earlier" || all[2].Key != "early" {
		t.Fatalf("names: %+v", all)
	}
	if got := f.FindAll("elsewhere", "same"); len(got) != 3 || got[0].Key != "earlier" {
		t.Fatalf("reused name: %+v", got)
	}
}

func TestListsFollowRenameAndClear(t *testing.T) {
	listFiles(t)
	if _, err := AddItem(ListActor{Name: "old", ID: "id-1"}, ListOwner{Name: "old", ID: "id-1"}, "one", "", "", listNow); err != nil {
		t.Fatal(err)
	}
	if LoadLists().OpenFor("new", "id-1", DefaultList) != 1 {
		t.Fatal("a renamed session should find its lists by its id")
	}
	if _, err := AddItem(ListActor{Name: "new", ID: "id-1"}, ListOwner{Name: "new", ID: "id-1", List: "ideas"}, "two", "", "", listNow); err != nil {
		t.Fatal(err)
	}
	f := LoadLists()
	if _, ok := f.Sessions["old"]; ok || f.OpenFor("new", "", "todos") != 1 || f.OpenFor("new", "", "ideas") != 1 {
		t.Fatalf("every list moves to the new name: %+v", f.Sessions)
	}
	if _, err := AddItem(ListActor{Name: "new", ID: "id-2"}, ListOwner{Name: "new", ID: "id-2"}, "three", "", "", listNow); err != nil {
		t.Fatal(err)
	}
	if s := LoadLists().Sessions["new"]; s.OwnerID != "id-2" || s.List("todos").OpenCount() != 2 {
		t.Fatalf("a /clear keeps them, its new id recorded: %+v", s)
	}
}

func TestListsCarryOverTodosJSON(t *testing.T) {
	dir := listFiles(t)
	old := `{"lists":{"orch":{"owner_id":"id-o","next":3,"items":[{"id":2,"text":"kept","created":"2026-12-01T09:00:00Z"}]}}}`
	if err := os.WriteFile(filepath.Join(dir, "todos.json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if n := LoadLists().OpenFor("renamed", "id-o", DefaultList); n != 1 {
		t.Fatalf("todos.json read as todos lists: %d", n)
	}
	it, err := AddItem(ListActor{Name: "orch"}, ListOwner{Name: "orch"}, "next", "", "", listNow)
	if err != nil || it.ID != 3 {
		t.Fatalf("ids carry on from todos.json: %+v %v", it, err)
	}
	if l := listOf("orch", DefaultList); len(l.Items) != 2 {
		t.Fatalf("lists.json holds both: %+v", l)
	}
}

func TestListsCleanWhatEnters(t *testing.T) {
	listFiles(t)
	me := ListActor{Name: "orch"}
	own := ListOwner{Name: "orch"}
	a, err := AddItem(me, own, "red \x1b[31mtext\x1b[0m\x07 here", "", "", listNow)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(a.Text, "\x1b\x07") {
		t.Fatalf("escapes kept: %q", a.Text)
	}
	for _, bad := range []struct{ text, link, assignee string }{
		{"", "", ""},
		{"   \n ", "", ""},
		{strings.Repeat("x", itemTitleMax+1), "", ""},
		{"ok", "javascript:alert(1)", ""},
		{"ok", "not a url", ""},
		{"ok", "https://", ""},
		{"ok", "", "has space"},
		{"ok", "", "\x1b[31m"},
	} {
		if _, err := AddItem(me, own, bad.text, bad.link, bad.assignee, listNow); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	if _, err := AddItem(me, ListOwner{}, "ok", "", "", listNow); err == nil {
		t.Error("a list for a session with no name")
	}
	if _, err := AddItem(me, ListOwner{Name: "orch", List: "\x1b[2J"}, "ok", "", "", listNow); err == nil {
		t.Error("a list named with an escape")
	}
}

func TestListsDropOldDoneItems(t *testing.T) {
	listFiles(t)
	me := ListActor{Name: "orch"}
	own := ListOwner{Name: "orch"}
	AddItem(me, own, "old", "", "", listNow)
	AddItem(me, own, "new", "", "", listNow)
	TickItem(me, own, 1, false, time.Now().Add(-itemDoneKeep-time.Hour))
	TickItem(me, own, 2, false, time.Now()) // this write drops item 1
	if l := listOf("orch", DefaultList); len(l.Items) != 1 || l.Items[0].ID != 2 {
		t.Fatalf("items %+v", l.Items)
	}
	DropItem(me, own, 2)
	if _, ok := LoadLists().Sessions["orch"]; ok {
		t.Fatal("a session with no lists left should go")
	}
}

func TestListConcurrentAddsGetDistinctIDs(t *testing.T) {
	listFiles(t)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := AddItem(ListActor{Name: "orch"}, ListOwner{Name: "orch"}, fmt.Sprint("item ", i), "", "", listNow); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	seen := map[int]bool{}
	for _, it := range listOf("orch", DefaultList).Items {
		if seen[it.ID] {
			t.Fatalf("id %d twice", it.ID)
		}
		seen[it.ID] = true
	}
	if len(seen) != 20 {
		t.Fatalf("%d items, want 20", len(seen))
	}
}

func TestDescendantsAndTreeOpen(t *testing.T) {
	listFiles(t)
	f := ParentsFile{Parents: map[string]ParentRec{
		"sub-orch": {Child: "sub-orch", ChildID: "id-sub", Parent: "boss", ParentID: "id-boss"},
		"worker-b": {Child: "worker-b", Parent: "boss", ParentID: "id-boss"},
		"worker-c": {Child: "worker-c", Parent: "sub-orch", ParentID: "id-sub"},
		"renamed":  {Child: "renamed", Parent: "old-boss-name", ParentID: "id-boss"}, // by id: boss renamed since
		"stranger": {Child: "stranger", Parent: "elsewhere"},
		"loop-a":   {Child: "loop-a", Parent: "worker-c"},
		"boss":     {Child: "boss", Parent: "loop-a"}, // a loop back to the root ends
	}}
	var got []string
	for _, d := range f.Descendants("boss", "id-boss", nil) {
		got = append(got, fmt.Sprintf("%s<%s@%d", d.Name, d.Parent, d.Depth))
	}
	want := "renamed<boss@1 sub-orch<boss@1 worker-b<boss@1 worker-c<sub-orch@2 loop-a<worker-c@3"
	if strings.Join(got, " ") != want {
		t.Errorf("descendants:\n got %v\nwant %v", strings.Join(got, " "), want)
	}
	if d := f.Descendants("nobody", "", nil); len(d) != 0 {
		t.Errorf("a session with no children has none: %v", d)
	}

	for _, it := range []struct{ who, list, text string }{
		{"boss", "", "own item"},
		{"worker-c", "", "grandchild todo"},
		{"worker-b", "", "child todo"},
		{"worker-b", "ideas", "child idea"},
		{"stranger", "", "not in the tree"},
	} {
		if _, err := AddItem(ListActor{Name: it.who}, ListOwner{Name: it.who, List: it.list}, it.text, "", "", listNow); err != nil {
			t.Fatal(err)
		}
	}
	wc := ListActor{Name: "worker-c"}
	done, _ := AddItem(wc, ListOwner{Name: "worker-c"}, "finished", "", "", listNow)
	TickItem(wc, ListOwner{Name: "worker-c"}, done.ID, false, listNow)
	lf := LoadLists()
	got = nil
	for _, g := range lf.TreeOpen(f, "boss", "id-boss", DefaultList, nil) {
		for _, it := range g.Items {
			got = append(got, g.Name+":"+it.Text)
		}
	}
	if want := "worker-b:child todo worker-c:grandchild todo"; strings.Join(got, " ") != want {
		t.Errorf("todos in the tree: %v", got)
	}
	got = nil
	for _, g := range lf.TreeOpen(f, "boss", "id-boss", "", nil) {
		got = append(got, g.Name+"/"+g.List)
	}
	if want := "worker-b/todos worker-b/ideas worker-c/todos"; strings.Join(got, " ") != want {
		t.Errorf("every list in the tree: %v", got)
	}
}

func TestItemInProgress(t *testing.T) {
	listFiles(t)
	a, o := ListActor{Name: "boss"}, ListOwner{Name: "boss"}
	title, yes, no := "Review", true, false
	waiting, clear := []string{"approval"}, []string{}
	if _, err := AddItemWith(a, o, ItemChange{Text: &title, InProgress: &yes, BlockedBy: &waiting}, listNow); err == nil {
		t.Fatal("accepted blocked start")
	}
	item, err := AddItemWith(a, o, ItemChange{Text: &title, InProgress: &yes}, listNow)
	if err != nil || item.ID != 1 || !item.Working(listNow) {
		t.Fatalf("start: %+v %v", item, err)
	}
	check := func(change ItemChange, working bool) {
		t.Helper()
		it, err := EditItem(a, o, 1, change)
		l := listOf("boss", DefaultList)
		if err != nil || l.OpenCount() != 1 || it.InProgress != working || l.item(1).Working(time.Now()) != working {
			t.Fatalf("edit %+v: %+v %v", change, it, err)
		}
	}
	worker := "kid"
	check(ItemChange{Notes: &title}, true)
	check(ItemChange{Assignee: &worker}, false)
	check(ItemChange{InProgress: &yes}, true)
	if changes := waitingChanges(); len(changes) == 0 || changes[len(changes)-1].Detail != "in progress" {
		t.Fatal("missing progress notice")
	}
	check(ItemChange{Assignee: &worker}, true)
	check(ItemChange{InProgress: &no}, false)
	check(ItemChange{InProgress: &yes}, true)
	check(ItemChange{BlockedBy: &waiting}, false)
	check(ItemChange{BlockedBy: &clear}, false)
	for _, cancel := range []bool{false, true} {
		check(ItemChange{InProgress: &yes}, true)
		if cancel {
			item, err = CancelItem(a, o, 1, "", listNow)
		} else {
			item, err = TickItem(a, o, 1, false, listNow)
		}
		if err != nil || item.InProgress {
			t.Fatalf("closing: %+v %v", item, err)
		}
		if _, err := EditItem(a, o, 1, ItemChange{InProgress: &yes}); err == nil {
			t.Error("started closed item")
		}
		if it, err := TickItem(a, o, 1, true, listNow); err != nil || it.InProgress || !it.Open() {
			t.Fatalf("reopen: %+v %v", it, err)
		}
	}
	check(ItemChange{InProgress: &yes}, true)
	moved, err := MoveOpenTodos("boss", "", HandoverParent{Name: "lead"})
	if err != nil || len(moved) != 1 || moved[0].InProgress || listOf("boss", DefaultList).item(1).InProgress {
		t.Fatalf("handed over as active: %+v %v", moved, err)
	}
}

func TestInProgressRejectsPartialChanges(t *testing.T) {
	listFiles(t)
	a, o := ListActor{Name: "owner"}, ListOwner{Name: "owner"}
	if _, err := AddItem(a, o, "first", "", "", listNow); err != nil {
		t.Fatal(err)
	}
	if _, err := AddItem(a, o, "second", "", "", listNow, "approval"); err != nil {
		t.Fatal(err)
	}
	// An unrelated expired blocker causes a save even if the edit fails.
	f := LoadLists()
	stale := f.Sessions["owner"].List(DefaultList).item(2)
	stale.BlockedBy[0].At = listNow.Add(-8 * 24 * time.Hour)
	stale.InProgress = true // A writer that did not understand the new field.
	if err := state.SaveRecord(ListsPath(), f); err != nil {
		t.Fatal(err)
	}
	yes, changed, waiting := true, "changed", []string{"test"}
	if _, err := EditItem(a, o, 1, ItemChange{Text: &changed, BlockedBy: &waiting, InProgress: &yes}); err == nil {
		t.Fatal("started blocked work")
	}
	l := listOf("owner", DefaultList)
	if one := l.item(1); one.Text != "first" || one.InProgress || len(one.BlockedBy) != 0 || len(l.item(2).BlockedBy) > 0 || l.item(2).InProgress {
		t.Fatalf("bad saved edit: %+v", l)
	}
}
