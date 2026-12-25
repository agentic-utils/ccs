package sessions

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func strp(s string) *string { return &s }

// oldLists is a lists.json from before notes and the length limits: an item
// with a long text and a long blocker, in one session's todos.
func oldLists(t *testing.T, text, blocker string) {
	t.Helper()
	data, _ := json.Marshal(map[string]any{"sessions": map[string]any{"worker": map[string]any{
		"owner_id": "w1",
		"lists": map[string]any{"todos": map[string]any{"next": 2, "items": []any{map[string]any{
			"id": 1, "text": text, "created": listNow,
			"blocked_by": []any{map[string]any{"text": blocker, "at": listNow}},
		}}}},
	}}})
	if err := os.WriteFile(ListsPath(), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A new text over the limit is refused whole, saying where the detail goes,
// and nothing is added or changed.
func TestLongTitleIsRefused(t *testing.T) {
	listFiles(t)
	me, own := ListActor{Name: "worker", ID: "w1"}, ListOwner{Name: "worker", ID: "w1"}
	long := strings.Repeat("é", itemTitleMax+1)
	_, err := AddItem(me, own, long, "", "", listNow)
	if err == nil || !strings.Contains(err.Error(), "121 characters, over 120") || !strings.Contains(err.Error(), "in notes") {
		t.Fatalf("add: %v", err)
	}
	if listOf("worker", DefaultList) != nil {
		t.Fatal("a refused item was kept")
	}
	if _, err := AddItem(me, own, long[2:], "", "", listNow); err != nil {
		t.Fatalf("exactly the limit is fine, counted in characters: %v", err)
	}
	if _, err := EditItem(me, own, 1, ItemChange{Text: &long}); err == nil || !strings.Contains(err.Error(), "in notes") {
		t.Fatalf("edit: %v", err)
	}
	if got := listOf("worker", DefaultList).item(1).Text; got != long[2:] {
		t.Errorf("a refused edit changed the text: %q", got)
	}
}

func TestLongBlockerWordsAreRefused(t *testing.T) {
	listFiles(t)
	me, own := ListActor{Name: "worker", ID: "w1"}, ListOwner{Name: "worker", ID: "w1"}
	long := strings.Repeat("x", blockerTextMax+1)
	if _, err := AddItem(me, own, "ship it", "", "", listNow, long); err == nil || !strings.Contains(err.Error(), "81 characters, over 80") || !strings.Contains(err.Error(), "in notes") {
		t.Fatalf("add: %v", err)
	}
	AddItem(me, own, "ship it", "", "", listNow, "Sam's approval")
	if _, err := EditItem(me, own, 1, ItemChange{BlockedBy: &[]string{long}}); err == nil {
		t.Fatal("edit took a long blocker")
	}
	if b := listOf("worker", DefaultList).item(1).BlockedBy; len(b) != 1 || b[0].Text != "Sam's approval" {
		t.Errorf("a refused edit changed the blockers: %+v", b)
	}
}

// An item from before the limits stays as it is, and only an edit that
// changes its text or adds long words is held to them.
func TestOldLongItemsStayEditable(t *testing.T) {
	listFiles(t)
	text, blocker := strings.Repeat("old ", 100)+"end", strings.Repeat("wait ", 30)+"end"
	oldLists(t, text, blocker)
	me, own := ListActor{Name: "worker", ID: "w1"}, ListOwner{Name: "worker", ID: "w1"}
	for what, c := range map[string]ItemChange{
		"link":                 {Link: strp("https://example.com/x")},
		"notes":                {Notes: strp("step 1")},
		"the same text":        {Text: &text, Assignee: strp("helper")},
		"a blocker beside its": {BlockedBy: &[]string{blocker, "Sam's approval"}},
	} {
		if _, err := EditItem(me, own, 1, c); err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	it := listOf("worker", DefaultList).item(1)
	if it.Text != text || len(it.BlockedBy) != 2 || it.BlockedBy[0].Text != blocker || it.Notes != "step 1" || it.Link == "" || it.Assignee != "helper" {
		t.Errorf("after the edits: %+v", it)
	}
	if _, err := EditItem(me, own, 1, ItemChange{Text: strp(text + " more")}); err == nil {
		t.Error("a changed text is held to the limit")
	}
	if _, err := TickItem(me, own, 1, false, time.Now()); err != nil {
		t.Errorf("ticking: %v", err)
	}
}

func TestNotesAreCleanedAndKept(t *testing.T) {
	listFiles(t)
	me, own := ListActor{Name: "worker", ID: "w1"}, ListOwner{Name: "worker", ID: "w1"}
	it, err := AddItemWith(me, own, ItemChange{Text: strp("ship it"), Notes: strp("\n\x1b[31mstep 1\x1b[0m  \n\n\n\tstep 2\n")}, listNow)
	if err != nil || it.Notes != "step 1\n\n    step 2" {
		t.Fatalf("%q %v", it.Notes, err)
	}
	if got := listOf("worker", DefaultList).item(1).Notes; got != it.Notes {
		t.Errorf("saved: %q", got)
	}
	long := strings.Repeat("x", itemNotesMax+1)
	if _, err := EditItem(me, own, 1, ItemChange{Notes: &long}); err == nil || !strings.Contains(err.Error(), "over 4000") {
		t.Errorf("too long is refused, not cut: %v", err)
	}
	if it, err := EditItem(me, own, 1, ItemChange{Notes: strp("")}); err != nil || it.Notes != "" {
		t.Errorf("empty clears them: %+v %v", it, err)
	}
	var details []string
	for _, c := range waitingChanges() {
		details = append(details, c.Detail)
	}
	if got := strings.Join(details, "|"); got != "|notes cleared" {
		t.Errorf("a notice says the notes changed, not what they say: %q", got)
	}
}

// A ccs from before notes rewrites lists.json: one that keeps unknown fields
// keeps them, and one that doesn't has them put back from list-notes.json,
// on a closed item too. Notes cleared since don't come back.
func TestNotesSurviveAnOlderWriter(t *testing.T) {
	listFiles(t)
	me, own := ListActor{Name: "worker", ID: "w1"}, ListOwner{Name: "worker", ID: "w1"}
	add := func(text, notes string) {
		if _, err := AddItemWith(me, own, ItemChange{Text: &text, Notes: &notes}, listNow); err != nil {
			t.Fatal(err)
		}
	}
	add("ship it", "commit abc")
	add("clean up", "branch old")
	if _, err := TickItem(me, own, 2, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	// A ccs that knows blockers but not notes rewrites its own side file.
	os.WriteFile(BlockersPath(), []byte(`{"owners":{}}`), 0o600)
	olderWriter(t, "notes")
	if data, _ := os.ReadFile(ListsPath()); strings.Contains(string(data), "commit abc") {
		t.Fatal("the fixture kept the notes")
	}
	l := listOf("worker", DefaultList)
	if l.item(1).Notes != "commit abc" || l.item(2).Notes != "branch old" {
		t.Fatalf("notes put back: %+v", l.Items)
	}
	add("another", "") // the next save writes them into lists.json again
	if data, _ := os.ReadFile(ListsPath()); !strings.Contains(string(data), "commit abc") {
		t.Errorf("not saved again: %s", data)
	}
	if _, err := EditItem(me, own, 1, ItemChange{Notes: strp("")}); err != nil {
		t.Fatal(err)
	}
	olderWriter(t, "notes")
	if n := listOf("worker", DefaultList).item(1).Notes; n != "" {
		t.Errorf("cleared notes came back: %q", n)
	}
}

// Moving todos to the parent adds "(from <name>)" to a text of any length,
// losing none of it, and takes the notes along.
func TestMoveKeepsLongTextAndNotes(t *testing.T) {
	listFiles(t)
	text := strings.Repeat("old ", 124) + "end."
	oldLists(t, text, "Sam's approval")
	me, own := ListActor{Name: "worker", ID: "w1"}, ListOwner{Name: "worker", ID: "w1"}
	if _, err := EditItem(me, own, 1, ItemChange{Notes: strp("commit abc")}); err != nil {
		t.Fatal(err)
	}
	full := strings.Repeat("x", itemTitleMax)
	if _, err := AddItem(me, own, full, "", "", listNow); err != nil {
		t.Fatal(err)
	}
	moved, err := MoveOpenTodos("worker", "w1", HandoverParent{Name: "lead", ID: "l1"})
	if err != nil || len(moved) != 2 {
		t.Fatalf("%+v %v", moved, err)
	}
	l := listOf("lead", DefaultList)
	if it := l.item(1); it.Text != text+" (from worker)" || it.Notes != "commit abc" || len(it.BlockedBy) != 1 {
		t.Errorf("moved: %+v", it)
	}
	if it := l.item(2); it.Text != full+" (from worker)" {
		t.Errorf("moved: %+v", it)
	}
}
