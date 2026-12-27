package sessions

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseBlocker(t *testing.T) {
	now := time.Now()
	for in, want := range map[string]Blocker{
		"#3":                                 {ID: 3},
		"reviewer-bot#12":                    {Session: "reviewer-bot", ID: 12},
		"https://github.com/o/r/pull/5023":   {PR: "https://github.com/o/r/pull/5023"},
		"  reviewer   approval\n":            {Text: "reviewer approval"},
		"PLAT ticket #4 signed off by legal": {Text: "PLAT ticket #4 signed off by legal"},
	} {
		got, err := ParseBlocker(in, now)
		if err != nil || !got.same(want) {
			t.Errorf("%q: %+v %v, want %+v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "#0", "https://github.com/o/r/pull/x"} {
		if _, err := ParseBlocker(bad, now); err == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
	if s := (Blocker{PR: "https://github.com/o/r/pull/5"}).String(); s != "o/r#5" {
		t.Errorf("a PR shows short: %s", s)
	}
}

func TestBlockedItemsClearThemselves(t *testing.T) {
	listFiles(t)
	me := ListActor{Name: "worker", ID: "w1"}
	own := ListOwner{Name: "worker", ID: "w1"}
	rev := ListActor{Name: "reviewer", ID: "r1"}
	revOwn := ListOwner{Name: "reviewer", ID: "r1"}
	approve, _ := AddItem(rev, revOwn, "approve worker's PR", "", "", listNow)
	fix, _ := AddItem(me, own, "fix the flaky test", "", "", listNow)
	merge, err := AddItem(me, own, "merge #5023", "", "", listNow, "#1", "reviewer#1", "https://github.com/o/r/pull/5023")
	if err != nil {
		t.Fatal(err)
	}
	if len(merge.BlockedBy) != 3 || !merge.Blocked(time.Now()) {
		t.Fatalf("blocked three ways: %+v", merge)
	}
	if got := merge.BlockedText(time.Now()); got != "blocked by #1, reviewer#1, o/r#5023" {
		t.Errorf("shown as %q", got)
	}
	if open, blocked := listOf("worker", DefaultList).OpenSplit(time.Now()); open != 2 || blocked != 1 {
		t.Errorf("open %d blocked %d", open, blocked)
	}
	if _, err := AddItem(me, own, "x", "", "", listNow, "#9"); err == nil {
		t.Error("a blocker naming no item is refused")
	}
	if _, err := AddItem(me, own, "x", "", "", listNow, "reviewer#7"); err == nil {
		t.Error("a blocker naming no item on another session's todos is refused")
	}
	if _, err := EditItem(me, own, merge.ID, ItemChange{BlockedBy: &[]string{"#2"}}); err == nil {
		t.Error("an item can't wait on itself")
	}

	before := len(waitingChanges())
	if _, err := TickItem(me, own, fix.ID, false, listNow); err != nil {
		t.Fatal(err)
	}
	it := listOf("worker", DefaultList).item(merge.ID)
	if len(it.BlockedBy) != 2 || it.BlockedBy[0].Session != "reviewer" {
		t.Fatalf("ticking #1 clears it as a blocker: %+v", it.BlockedBy)
	}
	for _, c := range waitingChanges()[before:] {
		if c.Verb == "unblocked" && !c.ByOwner {
			t.Errorf("its own item ticked: the owner isn't told: %+v", c)
		}
	}

	before = len(waitingChanges())
	if _, err := DropItem(rev, revOwn, approve.ID); err != nil {
		t.Fatal(err)
	}
	it = listOf("worker", DefaultList).item(merge.ID)
	if len(it.BlockedBy) != 1 || it.BlockedBy[0].PR == "" {
		t.Fatalf("another session's item dropped clears it: %+v", it.BlockedBy)
	}
	var told *ListChange
	for _, c := range waitingChanges()[before:] {
		if c.Verb == "unblocked" {
			told = &c
		}
	}
	if told == nil || told.ByOwner || told.Owner != "worker" || !strings.Contains(told.Detail, "reviewer#1 was dropped") || !strings.Contains(told.Detail, "still blocked by o/r#5023") {
		t.Errorf("the worker is told what cleared and what still holds: %+v", told)
	}

	if err := ClearPRBlockers(func(pr string) string {
		if pr == "https://github.com/o/r/pull/5023" {
			return "merged"
		}
		return ""
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if it = listOf("worker", DefaultList).item(merge.ID); len(it.BlockedBy) != 0 || it.Blocked(time.Now()) {
		t.Errorf("the PR merged: unblocked: %+v", it.BlockedBy)
	}
}

func TestTextBlockerExpires(t *testing.T) {
	listFiles(t)
	me := ListActor{Name: "worker", ID: "w1"}
	own := ListOwner{Name: "worker", ID: "w1"}
	it, _ := AddItem(me, own, "ship it", "", "", listNow, "reviewer approval")
	if !it.Blocked(time.Now()) {
		t.Fatal("blocked by words")
	}
	later := time.Now().Add(blockerTextKeep + time.Hour)
	if it.Blocked(later) {
		t.Error("words stop counting after blockerTextKeep, even before a sweep")
	}
	again := []string{"reviewer approval", "#1"}
	if _, err := EditItem(me, own, it.ID, ItemChange{BlockedBy: &again}); err == nil {
		t.Error("an item can't wait on itself")
	}
	keep := []string{"reviewer approval", "legal sign-off"}
	e, err := EditItem(me, own, it.ID, ItemChange{BlockedBy: &keep})
	if err != nil || len(e.BlockedBy) != 2 || !e.BlockedBy[0].At.Equal(it.BlockedBy[0].At) {
		t.Errorf("repeating a blocker keeps when it was set: %+v %v", e.BlockedBy, err)
	}
	none := []string{}
	if e, err := EditItem(me, own, it.ID, ItemChange{BlockedBy: &none}); err != nil || len(e.BlockedBy) != 0 {
		t.Errorf("[] clears them: %+v %v", e.BlockedBy, err)
	}
	var lf ListsFile
	lf.Sessions = map[string]*SessionLists{"worker": {Lists: map[string]*List{DefaultList: {Items: []Item{{ID: 1, BlockedBy: []Blocker{{Text: "old", At: time.Now().Add(-blockerTextKeep - time.Hour)}}}}}}}}
	if !lf.sweepBlockers(time.Now(), nil) || len(lf.Sessions["worker"].Lists[DefaultList].Items[0].BlockedBy) != 0 {
		t.Error("an expired text blocker is swept")
	}
	if len(lf.changes) != 1 || lf.changes[0].Verb != "unblocked" || !strings.Contains(lf.changes[0].Detail, "set it again if it still holds") {
		t.Errorf("and its session is told: %+v", lf.changes)
	}
}

func TestUnblockedOpen(t *testing.T) {
	listFiles(t)
	me := ListActor{Name: "worker", ID: "w1"}
	own := ListOwner{Name: "worker", ID: "w1"}
	AddItem(me, own, "a", "", "", listNow)
	AddItem(me, own, "b", "", "", listNow, "#1")
	got := LoadLists().Lookup().UnblockedOpen("worker", "w1", DefaultList, time.Now())
	if !slices.EqualFunc(got, []string{"a"}, func(i OpenItem, s string) bool { return i.Text == s }) {
		t.Errorf("only the unblocked: %+v", got)
	}
}

func TestPRBlockerLookupAllowsListEdits(t *testing.T) {
	listFiles(t)
	me := ListActor{Name: "owner", ID: "o1"}
	own := ListOwner{Name: me.Name, ID: me.ID}
	const closed = "https://github.com/o/r/pull/7"
	const open = "https://github.com/o/r/pull/8"
	add := func(text string, prs ...string) Item {
		it, err := AddItem(me, own, text, "", "", listNow, prs...)
		if err != nil {
			t.Fatal(err)
		}
		return it
	}
	first := add("Check queue", closed, open)
	second := add("Check build", closed, open)
	renew := add("Check new review", closed)
	before := len(waitingChanges())
	calls := map[string]int{}
	notes := "latest review"
	err := ClearPRBlockers(func(pr string) string {
		calls[pr]++
		if pr == open {
			return ""
		}
		if pr != closed {
			t.Fatalf("unexpected lookup %q", pr)
		}
		if calls[pr] == 1 {
			// An ordinary edit must still work while the watcher waits on GitHub.
			if _, err := EditItem(me, own, first.ID, ItemChange{Notes: &notes}); err != nil {
				t.Fatalf("edit during lookup: %v", err)
			}
			// Even a new wait on the same URL needs its own check.
			for _, waits := range [][]string{{}, {closed}} {
				if _, err := EditItem(me, own, renew.ID, ItemChange{BlockedBy: &waits}); err != nil {
					t.Fatal(err)
				}
			}
		}
		return "merged"
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if calls[closed] != 1 || calls[open] != 1 {
		t.Errorf("lookups: %v", calls)
	}
	l := listOf(me.Name, DefaultList)
	if got := l.item(first.ID).Notes; got != notes {
		t.Errorf("notes lost: %q", got)
	}
	for _, it := range []Item{first, second, renew} {
		want := open
		if it.ID == renew.ID {
			want = closed
		}
		if bs := l.item(it.ID).BlockedBy; len(bs) != 1 || bs[0].PR != want {
			t.Errorf("#%d blockers = %+v, want %s", it.ID, bs, want)
		}
	}
	var told []int
	for _, c := range waitingChanges()[before:] {
		if c.Verb == "unblocked" {
			told = append(told, c.Item)
		}
	}
	if !slices.Equal(told, []int{first.ID, second.ID}) {
		t.Errorf("notices for %v", told)
	}
}

func TestPRBlockerPassStillExpiresTextWithoutPRs(t *testing.T) {
	listFiles(t)
	me := ListActor{Name: "worker", ID: "w1"}
	own := ListOwner{Name: me.Name, ID: me.ID}
	it, err := AddItem(me, own, "Wait for input", "", "", listNow, "reply")
	if err != nil {
		t.Fatal(err)
	}
	if err := ClearPRBlockers(func(string) string {
		t.Fatal("no PR to check")
		return ""
	}, listNow.Add(blockerTextKeep+time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := listOf(me.Name, DefaultList).item(it.ID).BlockedBy; len(got) > 0 {
		t.Errorf("expired wait remained: %+v", got)
	}
}
