package sessions

import (
	"os"
	"testing"
)

// The copies kept beside lists.json are the only ones left once an older ccs
// has saved the lists without a field. One that can't be read for a moment
// must still be there afterwards.
func TestKeptCopySurvivesASaveWhileUnreadable(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	listFiles(t)
	me, own := ListActor{Name: "worker", ID: "w1"}, ListOwner{Name: "worker", ID: "w1"}
	it, err := AddItem(me, own, "ship it", "", "", listNow, "normal release to production")
	if err != nil {
		t.Fatal(err)
	}
	note := "the working detail"
	if _, err := EditItem(me, own, it.ID, ItemChange{Notes: &note}); err != nil {
		t.Fatal(err)
	}
	olderWriter(t, "notes")

	paths := []string{NotesPath(), BlockersPath()}
	for _, p := range paths {
		if err := os.Chmod(p, 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := AddItem(me, own, "something else", "", "", listNow); err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		if err := os.Chmod(p, 0o600); err != nil {
			t.Fatalf("the kept copy is gone: %v", err)
		}
	}
	got := LoadLists().Sessions["worker"].List(DefaultList).item(it.ID)
	if got == nil || got.Notes != note || len(got.BlockedBy) != 1 {
		t.Errorf("notes and blocker come back once the copies can be read: %+v", got)
	}
}
