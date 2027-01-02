package sessions

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// olderWriter rewrites lists.json as a ccs from before blockers would: every
// item without blocked_by, or any field in drop.
func olderWriter(t *testing.T, drop ...string) {
	t.Helper()
	data, err := os.ReadFile(ListsPath())
	if err != nil {
		t.Fatal(err)
	}
	var f map[string]map[string]map[string]any
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	for _, s := range f["sessions"] {
		for _, l := range s["lists"].(map[string]any) {
			for _, it := range l.(map[string]any)["items"].([]any) {
				for _, k := range append(drop, "blocked_by") {
					delete(it.(map[string]any), k)
				}
			}
		}
	}
	out, _ := json.Marshal(f)
	if err := os.WriteFile(ListsPath(), out, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestBlockersSurviveAnOlderWriter(t *testing.T) {
	listFiles(t)
	me := ListActor{Name: "worker", ID: "w1"}
	own := ListOwner{Name: "worker", ID: "w1"}
	ship, err := AddItem(me, own, "ship it once the release goes out", "", "", listNow, "normal release to production")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()

	olderWriter(t)
	lf := LoadLists()
	if open := lf.Lookup().UnblockedOpen("worker", "w1", DefaultList, now); len(open) != 0 {
		t.Fatalf("an older ccs dropped blocked_by: the blocker comes back, nothing to nudge about: %+v", open)
	}
	if open, blocked := lf.Sessions["worker"].List(DefaultList).OpenSplit(now); open != 1 || blocked != 1 {
		t.Errorf("triage counts it blocked: open %d blocked %d", open, blocked)
	}

	// The next save by this ccs writes it back into lists.json too.
	if _, err := AddItem(me, own, "something else", "", "", listNow); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(ListsPath())
	if !strings.Contains(string(data), "normal release to production") {
		t.Errorf("the restored blocker is saved again: %s", data)
	}

	// Cleared here: an older writer afterwards doesn't bring it back.
	if _, err := EditItem(me, own, ship.ID, ItemChange{BlockedBy: &[]string{}}); err != nil {
		t.Fatal(err)
	}
	olderWriter(t)
	if open := LoadLists().Lookup().UnblockedOpen("worker", "w1", DefaultList, now); len(open) != 2 {
		t.Errorf("a blocker this ccs cleared stays cleared: %+v", open)
	}
}

func TestBlockersFollowTheOwnerID(t *testing.T) {
	listFiles(t)
	me := ListActor{Name: "worker", ID: "w1"}
	own := ListOwner{Name: "worker", ID: "w1"}
	if _, err := AddItem(me, own, "wait for review", "", "", listNow, "reviewer approval"); err != nil {
		t.Fatal(err)
	}
	// An older writer files the lists under the session's new name.
	data, _ := os.ReadFile(ListsPath())
	var f ListsFile
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	f.Sessions["worker-renamed"] = f.Sessions["worker"]
	delete(f.Sessions, "worker")
	out, _ := json.Marshal(f)
	os.WriteFile(ListsPath(), out, 0o600)
	olderWriter(t)
	if open := LoadLists().Lookup().UnblockedOpen("worker-renamed", "w1", DefaultList, time.Now()); len(open) != 0 {
		t.Errorf("found by owner id after a rename: %+v", open)
	}
}

func TestBlockersNotPutOnAnotherItem(t *testing.T) {
	listFiles(t)
	me := ListActor{Name: "worker", ID: "w1"}
	own := ListOwner{Name: "worker", ID: "w1"}
	if _, err := AddItem(me, own, "wait for review", "", "", listNow, "reviewer approval"); err != nil {
		t.Fatal(err)
	}
	// Same id, another created time: not the item the blockers were kept for.
	data, _ := os.ReadFile(ListsPath())
	s := strings.Replace(string(data), listNow.Format(time.RFC3339), listNow.Add(time.Minute).Format(time.RFC3339), 1)
	os.WriteFile(ListsPath(), []byte(s), 0o600)
	olderWriter(t)
	if open := LoadLists().Lookup().UnblockedOpen("worker", "w1", DefaultList, time.Now()); len(open) != 1 {
		t.Errorf("blockers kept for another item aren't put on this one: %+v", open)
	}
}

func TestItemKeepsFieldsItDoesntKnow(t *testing.T) {
	listFiles(t)
	me := ListActor{Name: "worker", ID: "w1"}
	own := ListOwner{Name: "worker", ID: "w1"}
	if _, err := AddItem(me, own, "first", "", "", listNow); err != nil {
		t.Fatal(err)
	}
	// A newer ccs added a field this one doesn't know.
	data, _ := os.ReadFile(ListsPath())
	s := strings.Replace(string(data), `"text": "first"`, `"text": "first", "priority": {"level": 2}`, 1)
	if s == string(data) {
		t.Fatalf("fixture didn't apply: %s", data)
	}
	os.WriteFile(ListsPath(), []byte(s), 0o600)
	if _, err := AddItem(me, own, "second", "", "", listNow); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(ListsPath())
	if !strings.Contains(string(data), `"priority"`) || !strings.Contains(string(data), `"level": 2`) {
		t.Errorf("an unknown field is written back: %s", data)
	}
	var it Item
	if err := json.Unmarshal([]byte(`{"id":1,"text":"x","created":"2026-01-01T00:00:00Z","blocked_by":[{"text":"y","at":"2026-01-01T00:00:00Z"}]}`), &it); err != nil {
		t.Fatal(err)
	}
	if it.extra != nil || len(it.BlockedBy) != 1 {
		t.Errorf("known fields aren't kept as extra: %+v", it)
	}
}

func TestListsKeepNotesAndBlockersWithTheirOwnAlias(t *testing.T) {
	listFiles(t)
	if err := WithLists(func(lf *ListsFile) bool {
		for _, key := range []string{"kid", "kid-new"} {
			it := Item{ID: 1, Text: key, Created: listNow}
			if key == "kid" {
				it.Notes = "original"
				it.BlockedBy = []Blocker{{Text: "review", At: listNow}}
			}
			lf.Sessions[key] = &SessionLists{OwnerID: "same", Lists: map[string]*List{DefaultList: {Next: 2, Items: []Item{it}}}}
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	olderWriter(t, "notes")
	lf := LoadLists()
	if old := lf.Sessions["kid"].List(DefaultList).Items[0]; old.Notes != "original" || len(old.BlockedBy) != 1 {
		t.Errorf("original lost details: %+v", old)
	}
	if newItem := lf.Sessions["kid-new"].List(DefaultList).Items[0]; newItem.Notes != "" || len(newItem.BlockedBy) != 0 {
		t.Errorf("same number on another list acquired details: %+v", newItem)
	}
}

func TestProgressSurvivesOnlySameAssignment(t *testing.T) {
	// A session started before In progress rewrites all the fields it
	// knows and carries any newer fields to the edited or handed-over item.
	it := Item{ID: 2, Text: "Look at diffs", Created: listNow, Assignee: "alice", InProgress: true}
	data, err := json.Marshal(it)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		key    string
		value  any
		active bool
	}{
		{"assignee", "bob", false},
		{"assignee", "", false},
		{"created", listNow.Add(time.Minute), false},
		{"text", "Look at all diffs", true},
		{"notes", "new detail", true},
		{"progress_for", nil, true}, // the original In progress format
	} {
		var fields map[string]any
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		if tc.value == nil {
			delete(fields, tc.key)
		} else {
			fields[tc.key] = tc.value
		}
		updated, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		var got Item
		if err := json.Unmarshal(updated, &got); err != nil {
			t.Fatal(err)
		}
		if got.InProgress != tc.active {
			t.Errorf("change %s to %v: active=%t", tc.key, tc.value, got.InProgress)
		}
		if len(got.extra) != 0 {
			t.Errorf("unexpected retained fields: %v", got.extra)
		}
	}
}

func TestLossClearedFields(t *testing.T) {
	listFiles(t)
	if _, err := AddItem(ListActor{Name: "worker", ID: "w1"}, ListOwner{Name: "worker", ID: "w1"}, "finish", "", "", listNow, "review"); err != nil {
		t.Fatal(err)
	}
	change := func(clear bool) {
		if err := WithLists(func(f *ListsFile) bool {
			it := &f.Sessions["worker"].List(DefaultList).Items[0]
			it.Notes = "old"
			if clear {
				it.Notes = ""
				it.BlockedBy = nil
			}
			return true
		}); err != nil {
			t.Fatal(err)
		}
	}
	change(false)
	stale := map[string][]byte{}
	for _, p := range []string{NotesPath(), BlockersPath()} {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		stale[p] = b
	}
	change(true)
	for p, b := range stale {
		if err := os.WriteFile(p, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	it := LoadLists().Sessions["worker"].List(DefaultList).Items[0]
	if it.Notes != "" || len(it.BlockedBy) > 0 {
		t.Fatal("restored cleared fields", it)
	}
}
