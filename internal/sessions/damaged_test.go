package sessions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// damagedFixture gives every record a folder of its own.
func damagedFixture(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	settings, marks, open, last, update, act := state.SettingsPath, state.MarksPath, OpenRecordPath, LastOpenRecord, state.UpdateLogPath, state.ActivityLogPath
	parents, lists, cloud := ParentsPath, ListsPath, CloudPath
	at := func(name string) func() string { return func() string { return filepath.Join(dir, name) } }
	state.SettingsPath, state.MarksPath = filepath.Join(dir, "settings.json"), filepath.Join(dir, "sessions.json")
	state.UpdateLogPath, state.ActivityLogPath = filepath.Join(dir, "update.log"), filepath.Join(dir, "activity.log")
	OpenRecordPath, LastOpenRecord = filepath.Join(dir, "open-sessions.json"), ""
	ParentsPath, ListsPath, CloudPath = at("launch-parents.json"), at("lists.json"), at("cloud-sessions.json")
	t.Cleanup(func() {
		state.SettingsPath, state.MarksPath, OpenRecordPath, LastOpenRecord, state.UpdateLogPath, state.ActivityLogPath = settings, marks, open, last, update, act
		ParentsPath, ListsPath, CloudPath = parents, lists, cloud
	})
}

func keptOf(t *testing.T, path string) []string {
	t.Helper()
	kept, err := filepath.Glob(path + ".damaged-*")
	if err != nil {
		t.Fatal(err)
	}
	return kept
}

// Every record a change is written back to keeps what it held when that
// can't be parsed, and holds the change.
func TestDamagedRecordsAreKeptByEveryWriter(t *testing.T) {
	const bad = `{"half":"a rec`
	now := time.Now()
	for name, c := range map[string]struct {
		path  func() string
		write func() error
	}{
		"launch-parents": {ParentsPathNow, func() error {
			return SetParentsAt([]ParentRec{{Child: "worker", Parent: "hub"}}, now)
		}},
		"lists": {func() string { return ListsPath() }, func() error {
			_, err := AddItem(ListActor{Name: "worker", ID: "w-id"}, ListOwner{Name: "worker"}, "Write the tests", "", "", now)
			return err
		}},
		"list changes": {func() string { return ListChangesPath() }, func() error { return appendListChanges([]ListChange{{At: now, Owner: "worker"}}) }},
		"cloud":        {func() string { return CloudPath() }, func() error { return WithCloud(func(c *CloudFile) bool { return true }) }},
		"closed": {ClosedPath, func() error {
			return withClosed(func(m map[string]closedMark) bool { m["x"] = closedMark{PID: 1, At: now}; return true })
		}},
		"closed names": {closedNamesPath, func() error { markClosedName("worker"); return nil }},
		"accounts": {AccountsPath, func() error {
			return withAccounts(func(m map[string]accountRec) bool { m["x"] = accountRec{At: now}; return true })
		}},
		"open sessions": {func() string { return OpenRecordPath }, func() error { RecordOpen(map[string]int{}); return nil }},
	} {
		t.Run(name, func(t *testing.T) {
			damagedFixture(t)
			boot := BootID
			BootID = func() string { return "boot" }
			defer func() { BootID = boot }()
			path := c.path()
			os.WriteFile(path, []byte(bad), 0o600)
			if err := c.write(); err != nil {
				t.Fatal(err)
			}
			kept := keptOf(t, path)
			if len(kept) != 1 {
				t.Fatalf("one copy should be kept: %v", kept)
			}
			if b, _ := os.ReadFile(kept[0]); string(b) != bad {
				t.Errorf("the copy is %q", b)
			}
			if b, _ := os.ReadFile(path); len(b) == 0 || strings.Contains(string(b), "half") {
				t.Errorf("a new record should be there: %q", b)
			}
			if d := state.TakeDamaged(); len(d) != 1 || d[0].Path != path {
				t.Errorf("the user is told once: %v", d)
			}
		})
	}
}

// ParentsPathNow reads the stubbed var when called.
func ParentsPathNow() string { return ParentsPath() }

// A change to a file that can't be read is refused before it runs.
func TestUnreadableRecordsRefuseTheChange(t *testing.T) {
	damagedFixture(t)
	never := func() bool { t.Error("the change shouldn't run"); return true }
	for path, change := range map[string]func() error{
		ParentsPath():  func() error { return WithParents(func(*ParentsFile) bool { return never() }) },
		ListsPath():    func() error { return WithLists(func(*ListsFile) bool { return never() }) },
		CloudPath():    func() error { return WithCloud(func(*CloudFile) bool { return never() }) },
		AccountsPath(): func() error { return withAccounts(func(map[string]accountRec) bool { return never() }) },
	} {
		if err := os.Symlink(path, path); err != nil { // a loop: unreadable to root too
			t.Fatal(err)
		}
		if change() == nil {
			t.Errorf("%s: want an error", filepath.Base(path))
		}
		if to, err := os.Readlink(path); err != nil || to != path {
			t.Errorf("%s changed: %v", filepath.Base(path), err)
		}
	}
	if d := state.TakeDamaged(); d != nil {
		t.Errorf("nothing was damaged: %v", d)
	}
}

// With lists.json lost, the next save rewrites the files beside it that
// hold the lost items' notes and blockers: a copy of each is kept first.
func TestDamagedListsKeepTheirNotesToo(t *testing.T) {
	damagedFixture(t)
	now := time.Now()
	a, o := ListActor{Name: "worker", ID: "w-id"}, ListOwner{Name: "worker"}
	notes := "the third file still needs a test"
	it, err := AddItem(a, o, "Write the tests", "", "", now, "Sam's answer")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := EditItem(a, o, it.ID, ItemChange{Notes: &notes}); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(ListsPath(), []byte("{"), 0o600)
	if _, err := AddItem(a, o, "Something new", "", "", now); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{NotesPath(): notes, BlockersPath(): "Sam's answer"} {
		kept := keptOf(t, path)
		if len(kept) != 1 {
			t.Fatalf("%s: kept %v", filepath.Base(path), kept)
		}
		if b, _ := os.ReadFile(kept[0]); !strings.Contains(string(b), want) {
			t.Errorf("%s: the copy lacks %q: %s", filepath.Base(path), want, b)
		}
	}
	if d := state.TakeDamaged(); len(d) != 1 || d[0].Path != ListsPath() {
		t.Errorf("only lists.json was damaged: %v", d)
	}
}

func TestNoteOwnerStartsFromNullAccounts(t *testing.T) {
	damagedFixture(t)
	os.WriteFile(AccountsPath(), []byte("null"), 0o600)
	id := "11111111-2222-3333-4444-555555555555"
	NoteOwner("damaged-test", transcript.Owner{Account: id, Org: id})
	if loadAccounts()["damaged-test"].AccountUUID != id {
		t.Error("the account should be recorded")
	}
}
