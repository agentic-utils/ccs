package sessions

import (
	"testing"
	"time"
)

// A blocker stays until it is cleared on purpose (list_edit blocked_by [])
// or what it waits on ends: an edit that doesn't give blocked_by, another
// session's change and a sweep all leave it alone.
func TestBlockersSurviveOtherChanges(t *testing.T) {
	listFiles(t)
	me := ListActor{Name: "worker", ID: "w1"}
	own := ListOwner{Name: "worker", ID: "w1"}
	other := ListActor{Name: "helper", ID: "h1"}
	otherOwn := ListOwner{Name: "helper", ID: "h1"}
	AddItem(me, own, "write the fix", "", "", listNow)
	held, err := AddItem(me, own, "ship it", "", "", listNow, "#1", "reviewer approval", "https://github.com/o/r/pull/7")
	if err != nil {
		t.Fatal(err)
	}
	text, link, who := "ship it today", "https://github.com/o/r/pull/7", "helper"
	for _, c := range []ItemChange{{Text: &text}, {Link: &link}, {Assignee: &who}} {
		if _, err := EditItem(me, own, held.ID, c); err != nil {
			t.Fatal(err)
		}
	}
	AddItem(other, otherOwn, "unrelated", "", "", listNow)
	TickItem(other, otherOwn, 1, false, listNow)
	if err := ClearPRBlockers(func(string) string { return "" }, time.Now()); err != nil {
		t.Fatal(err)
	}
	it := listOf("worker", DefaultList).item(held.ID)
	if len(it.BlockedBy) != 3 || !it.Blocked(time.Now()) {
		t.Fatalf("blockers lost: %+v", it.BlockedBy)
	}
	if _, err := EditItem(me, own, held.ID, ItemChange{BlockedBy: &[]string{}}); err != nil {
		t.Fatal(err)
	}
	if it := listOf("worker", DefaultList).item(held.ID); len(it.BlockedBy) != 0 {
		t.Fatalf("blocked_by [] clears them: %+v", it.BlockedBy)
	}
}

// A blocker on another session's item holds when that session is renamed:
// its lists move to the new name on its next change, and the blocker finds
// the item by the session id recorded with it instead of reading it as
// dropped.
func TestBlockerOnARenamedSessionHolds(t *testing.T) {
	listFiles(t)
	me := ListActor{Name: "worker", ID: "w1"}
	own := ListOwner{Name: "worker", ID: "w1"}
	rev := ListActor{Name: "reviewer", ID: "r1"}
	AddItem(rev, ListOwner{Name: "reviewer", ID: "r1"}, "approve the PR", "", "", listNow)
	held, err := AddItem(me, own, "merge", "", "", listNow, "reviewer#1")
	if err != nil {
		t.Fatal(err)
	}
	if held.BlockedBy[0].SessionID != "r1" {
		t.Fatalf("the blocking session's id is kept: %+v", held.BlockedBy)
	}
	renamed := ListActor{Name: "reviewer-two", ID: "r1"}
	if _, err := AddItem(renamed, ListOwner{Name: "reviewer-two", ID: "r1"}, "another", "", "", listNow); err != nil {
		t.Fatal(err)
	}
	if listOf("reviewer", DefaultList) != nil || listOf("reviewer-two", DefaultList) == nil {
		t.Fatal("the rename should move the reviewer's lists")
	}
	it := listOf("worker", DefaultList).item(held.ID)
	if len(it.BlockedBy) != 1 {
		t.Fatalf("a rename cleared the blocker: %+v", it.BlockedBy)
	}
	for _, c := range waitingChanges() {
		if c.Verb == "unblocked" {
			t.Fatalf("no unblocked notice for a rename: %+v", c)
		}
	}
	if _, err := TickItem(renamed, ListOwner{Name: "reviewer-two", ID: "r1"}, 1, false, listNow); err != nil {
		t.Fatal(err)
	}
	if it := listOf("worker", DefaultList).item(held.ID); len(it.BlockedBy) != 0 {
		t.Fatalf("ticking the item under its new name clears it: %+v", it.BlockedBy)
	}
}

// A handover close moves a session's open todos to its parent. The work
// hasn't finished, so blockers move with it: a moved item keeps its own
// (an own-list one now naming the moved copy), and a blocker elsewhere on a
// moved item names its copy instead of clearing as ticked done.
func TestHandoverMoveKeepsBlockers(t *testing.T) {
	listFiles(t)
	w := ListActor{Name: "worker", ID: "w1"}
	wOwn := ListOwner{Name: "worker", ID: "w1"}
	lead := ListActor{Name: "lead", ID: "l1"}
	leadOwn := ListOwner{Name: "lead", ID: "l1"}
	other := ListActor{Name: "peer", ID: "p1"}
	otherOwn := ListOwner{Name: "peer", ID: "p1"}
	AddItem(lead, leadOwn, "plan", "", "", listNow)                                   // lead #1
	AddItem(w, wOwn, "done already", "", "", listNow)                                 // worker #1
	AddItem(w, wOwn, "fix the test", "", "", listNow)                                 // worker #2
	AddItem(w, wOwn, "merge", "", "", listNow, "#2", "https://github.com/o/r/pull/9") // worker #3
	TickItem(w, wOwn, 1, false, listNow)
	if _, err := AddItem(lead, leadOwn, "announce", "", "", listNow, "worker#3"); err != nil { // lead #2
		t.Fatal(err)
	}
	if _, err := AddItem(other, otherOwn, "rebase", "", "", listNow, "worker#2"); err != nil {
		t.Fatal(err)
	}

	moved, err := MoveOpenTodos("worker", "w1", HandoverParent{Name: "lead", ID: "l1"})
	if err != nil || len(moved) != 2 {
		t.Fatalf("moved %+v %v", moved, err)
	}
	fix, merge := moved[0], moved[1] // lead #3 and #4
	l := listOf("lead", DefaultList)
	got := l.item(merge.ID)
	if got == nil || got.BlockedText(time.Now()) != "blocked by #3, o/r#9" || fix.ID != 3 {
		t.Fatalf("the moved item keeps its blockers, #2 now its copy #3: %+v", got)
	}
	if merge.BlockedText(time.Now()) != got.BlockedText(time.Now()) {
		t.Errorf("what MoveOpenTodos returns says so too: %+v", merge)
	}
	if b := l.item(2).BlockedText(time.Now()); b != "blocked by #4" {
		t.Errorf("the lead's own wait on worker#3 names its copy: %q", b)
	}
	if b := listOf("peer", DefaultList).item(1).BlockedText(time.Now()); b != "blocked by lead#3" {
		t.Errorf("another session's wait on worker#2 names its copy: %q", b)
	}
	for _, c := range waitingChanges() {
		if c.Verb == "unblocked" {
			t.Fatalf("a move unblocks nothing: %+v", c)
		}
	}
}
