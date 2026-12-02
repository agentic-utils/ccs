package sessions

import (
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// countSpawns stubs SpawnListNotifier, counting its calls.
func countSpawns(t *testing.T) *int {
	t.Helper()
	n := 0
	old := SpawnListNotifier
	SpawnListNotifier = func() error { n++; return errors.New("tests spawn no helper") }
	t.Cleanup(func() { SpawnListNotifier = old })
	return &n
}

// waitingChanges is list-changes.json's changes, read as the helper does.
func waitingChanges() []ListChange { return readListChanges().Changes }

func TestListChangesAreKeptForTheirNotice(t *testing.T) {
	listFiles(t)
	spawns := countSpawns(t)
	own := ListOwner{Name: "orch", ID: "id-orch"}
	me := ListActor{Name: "orch", ID: "id-orch"}
	if err := SetParents([]ParentRec{{Child: "orch", Parent: "top", ParentID: "id-top"}}); err != nil {
		t.Fatal(err)
	}
	top := ListActor{Name: "top", ID: "id-top"}
	AddItem(me, own, "review the PR", "", "worker-a", listNow)
	AddItem(me, own, "write the docs", "", "", listNow)
	TickItem(top, own, 1, false, listNow)
	TickItem(top, own, 1, false, listNow) // already done: nothing changed, nothing kept
	text, who := "write the README", "worker-b"
	EditItem(top, own, 2, ItemChange{Text: &text, Assignee: &who})
	DropItem(top, own, 2)

	cs := waitingChanges()
	var got []string
	for _, c := range cs {
		got = append(got, c.Verb)
	}
	if strings.Join(got, " ") != "added added ticked edited dropped" {
		t.Fatalf("kept %v", got)
	}
	if !cs[0].ByOwner || cs[2].ByOwner || cs[2].By != "top" || cs[2].Who() != "top" {
		t.Errorf("makers: %+v / %+v", cs[0], cs[2])
	}
	if cs[2].Assignees[0] != "worker-a" || cs[2].Owner != "orch" || cs[2].List != DefaultList {
		t.Errorf("tick %+v", cs[2])
	}
	if cs[3].Detail != `"write the docs" -> "write the README", assignee none -> worker-b` || strings.Join(cs[3].Assignees, ",") != "worker-b" {
		t.Errorf("edit %+v", cs[3])
	}
	if it := listOf("orch", DefaultList).item(1); it.DoneBy != "top" {
		t.Errorf("ticked by %q, want top", it.DoneBy)
	}
	if *spawns != 5 {
		t.Errorf("helper started %d times, want once a change", *spawns)
	}

	// A change refused keeps nothing and starts nothing.
	if _, err := DropItem(ListActor{Name: "stranger"}, own, 1); err == nil {
		t.Fatal("a stranger dropped an item")
	}
	if len(waitingChanges()) != 5 || *spawns != 5 {
		t.Errorf("a refused change was kept: %d, %d spawns", len(waitingChanges()), *spawns)
	}
}

func TestNoHelperStartedWhileOneRuns(t *testing.T) {
	listFiles(t)
	spawns := countSpawns(t)
	release, ok := HoldListNotices()
	if !ok {
		t.Fatal("couldn't take the helper's lock")
	}
	AddItem(ListActor{Name: "orch"}, ListOwner{Name: "orch"}, "one", "", "", listNow)
	if *spawns != 0 {
		t.Errorf("started a helper while one held the lock")
	}
	if _, ok := HoldListNotices(); ok {
		t.Error("a second holder got the lock")
	}
	release()
	AddItem(ListActor{Name: "orch"}, ListOwner{Name: "orch"}, "two", "", "", listNow)
	if *spawns != 1 {
		t.Errorf("%d helpers started once the lock was free, want 1", *spawns)
	}
}

func TestAssigneeMayReopenOnlyWhatOthersTicked(t *testing.T) {
	listFiles(t)
	countSpawns(t)
	if err := SetParents([]ParentRec{
		{Child: "worker-a", Parent: "orch", ParentID: "id-orch"},
		{Child: "orch", Parent: "top", ParentID: "id-top"},
	}); err != nil {
		t.Fatal(err)
	}
	orch := ListActor{Name: "orch", ID: "id-orch"}
	own := ListOwner{Name: "orch"}
	worker := ListActor{Name: "worker-a", ID: "id-w"}
	for _, text := range []string{"by its parent", "by the orchestrator", "by itself", "from before"} {
		AddItem(orch, own, text, "", "worker-a", listNow)
	}
	TickItem(ListActor{Name: "top", ID: "id-top"}, own, 1, false, listNow)
	TickItem(orch, own, 2, false, listNow)
	TickItem(worker, own, 3, false, listNow)
	TickItem(orch, own, 4, false, listNow)
	WithLists(func(lf *ListsFile) bool { lf.Sessions["orch"].List(DefaultList).item(4).DoneBy = ""; return true })

	for _, id := range []int{1, 2} {
		it, err := TickItem(worker, own, id, true, listNow)
		if err != nil || !it.Open() || it.DoneBy != "" {
			t.Errorf("#%d ticked by someone else: reopen gave %+v, %v", id, it, err)
		}
	}
	if _, err := TickItem(worker, own, 3, true, listNow); err == nil || !strings.Contains(err.Error(), "yourself") {
		t.Errorf("reopened what it ticked itself: %v", err)
	}
	if _, err := TickItem(worker, own, 4, true, listNow); err == nil || !strings.Contains(err.Error(), "before ccs kept") {
		t.Errorf("reopened an item whose ticker isn't known: %v", err)
	}
	if _, err := TickItem(ListActor{Name: "worker-b"}, own, 3, true, listNow); err == nil {
		t.Error("another session reopened worker-a's item")
	}
	// Its reopens are kept for the owner's notice.
	var reopens int
	for _, c := range waitingChanges() {
		if c.Verb == "reopened" && c.By == "worker-a" && !c.ByOwner {
			reopens++
		}
	}
	if reopens != 2 {
		t.Errorf("%d reopens kept, want 2", reopens)
	}
}

func TestTakeQuietListChanges(t *testing.T) {
	listFiles(t)
	countSpawns(t)
	a, b := ListActor{Name: "a"}, ListActor{Name: "b"}
	AddItem(a, ListOwner{Name: "a"}, "one", "", "", listNow)
	time.Sleep(20 * time.Millisecond)
	AddItem(b, ListOwner{Name: "b"}, "two", "", "", listNow)
	AddItem(a, ListOwner{Name: "a"}, "three", "", "", listNow)
	cs := waitingChanges()
	quiet := time.Second
	n, first := ListChangesWaiting(quiet)
	if n != 3 || !first.Equal(cs[1].At.Add(quiet)) {
		t.Errorf("waiting %d, first quiet at %v; want 3 at %v (b's, a's last change came after)", n, first, cs[1].At.Add(quiet))
	}
	if got, _ := TakeQuietListChanges(quiet, cs[2].At); len(got) != 0 {
		t.Fatalf("took %d before anything was quiet", len(got))
	}
	// b is quiet, a isn't: its newest change is later.
	got, err := TakeQuietListChanges(quiet, cs[1].At.Add(quiet))
	if err != nil || len(got) != 1 || got[0].Owner != "b" {
		t.Fatalf("took %+v, %v; want b's", got, err)
	}
	got, _ = TakeQuietListChanges(quiet, cs[2].At.Add(quiet))
	if len(got) != 2 || got[0].Text != "one" || got[1].Text != "three" {
		t.Fatalf("took %+v; want a's two in order", got)
	}
	if _, err := os.Stat(ListChangesPath()); !os.IsNotExist(err) {
		t.Errorf("the file stays once empty: %v", err)
	}
	if n, first := ListChangesWaiting(quiet); n != 0 || !first.IsZero() {
		t.Errorf("waiting %d at %v once all were taken", n, first)
	}
}

func TestListChangesTakenOnce(t *testing.T) {
	listFiles(t)
	countSpawns(t)
	for i := range 20 {
		AddItem(ListActor{Name: "orch"}, ListOwner{Name: "orch"}, strings.Repeat("x", i+1), "", "", listNow)
	}
	later := time.Now().Add(time.Hour)
	var mu sync.Mutex
	total := 0
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := TakeQuietListChanges(time.Second, later)
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			total += len(got)
			mu.Unlock()
		}()
	}
	wg.Wait()
	if total != 20 {
		t.Errorf("took %d changes across 8 takers, want each of 20 once", total)
	}
}
