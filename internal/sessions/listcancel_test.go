package sessions

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// A cancelled item is closed, not done: it has its own box, keeps when and
// by whom it was cancelled and an optional reason, and counts apart from
// the done ones.
func TestCancelItemWithAndWithoutReason(t *testing.T) {
	listFiles(t)
	me := ListActor{Name: "orch", ID: "id-1"}
	own := ListOwner{Name: "orch", ID: "id-1"}
	for _, text := range []string{"one", "two", "three"} {
		if _, err := AddItem(me, own, text, "", "", listNow); err != nil {
			t.Fatal(err)
		}
	}
	at := listNow.Add(time.Minute)
	c, err := CancelItem(me, own, 1, "  superseded\nby #592 ", at)
	if err != nil {
		t.Fatal(err)
	}
	if !c.IsCancelled() || c.IsDone() || c.Open() || c.CancelReason != "superseded by #592" || c.DoneBy != "orch" || !c.Done.Equal(at) {
		t.Fatalf("cancelled %+v", c)
	}
	if c.Box() != CancelledBox || CancelledBox == DoneBox || CancelledBox == OpenBox {
		t.Fatalf("box %q", c.Box())
	}
	plain, err := CancelItem(me, own, 2, "", at)
	if err != nil || !plain.IsCancelled() || plain.CancelReason != "" {
		t.Fatalf("no reason: %+v %v", plain, err)
	}
	TickItem(me, own, 3, false, at)
	l := listOf("orch", DefaultList)
	if done, cancelled := l.ClosedCounts(); done != 1 || cancelled != 2 || l.OpenCount() != 0 {
		t.Fatalf("done %d cancelled %d open %d", done, cancelled, l.OpenCount())
	}
	if _, err := CancelItem(me, own, 9, "", at); err == nil {
		t.Fatal("cancelled an item that isn't there")
	}
	if _, err := CancelItem(me, own, 1, strings.Repeat("x", reasonMax+1), at); err == nil {
		t.Fatal("an over-long reason was taken")
	}
	// Cancelling again changes only the reason, keeping when.
	again, _ := CancelItem(me, own, 1, "not needed", at.Add(time.Hour))
	if again.CancelReason != "not needed" || !again.Done.Equal(at) {
		t.Fatalf("cancelled again %+v", again)
	}
	// Cancelling a done item makes it cancelled.
	if d, _ := CancelItem(me, own, 3, "", at); !d.IsCancelled() {
		t.Fatalf("done then cancelled %+v", d)
	}
}

// The same sessions may cancel as may tick: the list's session, those
// above it and the item's assignee; an assignee reopens one only when
// someone else cancelled it.
func TestCancelWhoMay(t *testing.T) {
	listFiles(t)
	if err := SetParents([]ParentRec{
		{Child: "orch", Parent: "top", ParentID: "id-top"},
		{Child: "worker-a", Parent: "orch", ParentID: "id-orch"},
	}); err != nil {
		t.Fatal(err)
	}
	own := ListOwner{Name: "orch"}
	top := ListActor{Name: "top", ID: "id-top"}
	AddItem(top, own, "for the worker", "", "worker-a", listNow)
	AddItem(top, own, "someone else's", "", "", listNow)
	AddItem(top, own, "cancelled by the parent", "", "worker-a", listNow)
	worker := ListActor{Name: "worker-a", ID: "id-w"}
	if _, err := CancelItem(ListActor{Name: "stranger"}, own, 1, "", listNow); err == nil || !strings.Contains(err.Error(), "may not change") {
		t.Fatalf("a stranger cancelled: %v", err)
	}
	if _, err := CancelItem(worker, own, 2, "", listNow); err == nil {
		t.Fatal("the assignee cancelled an item not its own")
	}
	if _, err := CancelItem(worker, own, 1, "not needed", listNow); err != nil {
		t.Fatalf("the assignee may cancel its item: %v", err)
	}
	if _, err := TickItem(worker, own, 1, true, listNow); err == nil || !strings.Contains(err.Error(), "you cancelled #1 yourself") {
		t.Fatalf("the assignee reopened what it cancelled: %v", err)
	}
	if _, err := CancelItem(top, own, 3, "", listNow); err != nil {
		t.Fatalf("the parent may cancel: %v", err)
	}
	if r, err := TickItem(worker, own, 3, true, listNow); err != nil || !r.Open() {
		t.Fatalf("the assignee may reopen what another cancelled: %+v %v", r, err)
	}
	if _, err := TickItem(top, own, 1, true, listNow); err != nil {
		t.Fatalf("the parent may reopen: %v", err)
	}
}

// Reopening a cancelled item clears its cancel; ticking one done makes it
// done, not cancelled.
func TestReopenAndTickCancelled(t *testing.T) {
	listFiles(t)
	me := ListActor{Name: "orch"}
	own := ListOwner{Name: "orch"}
	AddItem(me, own, "one", "", "", listNow)
	AddItem(me, own, "two", "", "", listNow)
	CancelItem(me, own, 1, "why", listNow)
	r, err := TickItem(me, own, 1, true, listNow)
	if err != nil || !r.Open() || r.Cancelled || r.CancelReason != "" || r.DoneBy != "" {
		t.Fatalf("reopened %+v %v", r, err)
	}
	CancelItem(me, own, 2, "why", listNow)
	d, err := TickItem(me, own, 2, false, listNow.Add(time.Minute))
	if err != nil || !d.IsDone() || d.Cancelled || d.CancelReason != "" {
		t.Fatalf("ticked %+v %v", d, err)
	}
}

// A cancelled item is kept as a done one is, then swept itemDoneKeep after
// it was cancelled.
func TestCancelledItemsKeptThenDropped(t *testing.T) {
	listFiles(t)
	me := ListActor{Name: "orch"}
	own := ListOwner{Name: "orch"}
	AddItem(me, own, "old", "", "", listNow)
	AddItem(me, own, "recent", "", "", listNow)
	AddItem(me, own, "open", "", "", listNow)
	CancelItem(me, own, 1, "", time.Now().Add(-itemDoneKeep-time.Hour))
	CancelItem(me, own, 2, "", time.Now().Add(-itemDoneKeep+time.Hour)) // this write drops item 1
	l := listOf("orch", DefaultList)
	if len(l.Items) != 2 || l.Items[0].ID != 2 || !l.Items[0].IsCancelled() {
		t.Fatalf("items %+v", l.Items)
	}
}

// An older ccs keeps the cancel fields it doesn't know, and reads the item
// as closed through Done; if its reopen leaves cancelled set on an open
// item, the item is open.
func TestCancelledReadsAsClosedAndOpenWins(t *testing.T) {
	var it Item
	if err := json.Unmarshal([]byte(`{"id":1,"text":"x","created":"2026-01-01T00:00:00Z","done":"2026-01-02T00:00:00Z","cancelled":true,"cancel_reason":"r"}`), &it); err != nil {
		t.Fatal(err)
	}
	if !it.IsCancelled() || it.CancelReason != "r" {
		t.Fatalf("read %+v", it)
	}
	var stale Item
	json.Unmarshal([]byte(`{"id":1,"text":"x","created":"2026-01-01T00:00:00Z","cancelled":true}`), &stale)
	if !stale.Open() || stale.IsCancelled() || stale.Box() != OpenBox {
		t.Fatalf("an open item with a stale cancel: %+v", stale)
	}
}

// Handover and the close check count cancelled items as closed: they hold
// no close and aren't moved to the parent.
func TestCancelledTodosAreNotOpenForClose(t *testing.T) {
	listFiles(t)
	me := ListActor{Name: "worker"}
	own := ListOwner{Name: "worker"}
	AddItem(me, own, "keep going", "", "", listNow)
	AddItem(me, own, "not needed", "", "", listNow)
	CancelItem(me, own, 2, "superseded", listNow)
	if open := openTodos("worker", ""); len(open) != 1 || open[0].ID != 1 {
		t.Fatalf("open todos %+v", open)
	}
	if n := LoadLists().OpenFor("worker", "", DefaultList); n != 1 {
		t.Fatalf("OpenFor %d", n)
	}
	moved, err := MoveOpenTodos("worker", "", HandoverParent{Name: "lead", ID: "id-lead"})
	if err != nil || len(moved) != 1 || !strings.HasPrefix(moved[0].Text, "keep going") {
		t.Fatalf("moved %+v %v", moved, err)
	}
	if l := listOf("worker", DefaultList); !l.item(2).IsCancelled() {
		t.Fatalf("the cancelled item changed: %+v", l.item(2))
	}
}
