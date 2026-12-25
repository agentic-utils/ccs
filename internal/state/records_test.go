package state

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type testRec struct {
	Who map[string]string `json:"who"`
}

// useRecord is a record's path in a folder of its own, with the logs beside
// it; the folder's name has glob characters, which mean nothing here.
func useRecord(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "a[b]*")
	update, activity, tell := UpdateLogPath, ActivityLogPath, OnDamaged
	UpdateLogPath, ActivityLogPath, OnDamaged = filepath.Join(dir, "logs", "update.log"), filepath.Join(dir, "logs", "activity.log"), nil
	t.Cleanup(func() { UpdateLogPath, ActivityLogPath, OnDamaged = update, activity, tell })
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "claims.json")
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func activity(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(ActivityLogPath)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

func TestNewAndEmptyRecordsJustWork(t *testing.T) {
	for _, body := range []string{"-", "", "\n", "null", `{"who":{"b":"y"}}`} {
		path := useRecord(t)
		if body != "-" {
			write(t, path, body)
		}
		var r testRec
		if err := ReadRecord(path, &r); err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		if err := SaveRecord(path, testRec{Who: map[string]string{"a": "x"}}); err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		var got testRec
		if err := ReadRecord(path, &got); err != nil || got.Who["a"] != "x" {
			t.Errorf("%q: read back %v, %v", body, got, err)
		}
		if c := damagedCopies(path); len(c) != 0 || activity(t) != "" || TakeDamaged() != nil {
			t.Errorf("%q: nothing was damaged: %v", body, c)
		}
	}
}

func TestDamagedRecordIsKeptBeforeItIsReplaced(t *testing.T) {
	for name, body := range map[string]string{
		"cut short":  `{"who":{"a":"x","b":`,
		"wrong type": `{"who":{"a":"x","b":7}}`,
		"zeros":      "\x00\x00\x00\x00",
	} {
		t.Run(name, func(t *testing.T) {
			path := useRecord(t)
			write(t, path, body)
			var r testRec
			err := ReadRecord(path, &r)
			if !errors.Is(err, ErrDamaged) || Unreadable(err) {
				t.Fatalf("want damaged, got %v", err)
			}
			if len(damagedCopies(path)) != 0 {
				t.Error("reading alone keeps nothing aside")
			}
			if err := SaveRecord(path, testRec{Who: map[string]string{"c": "z"}}); err != nil {
				t.Fatal(err)
			}
			kept := damagedCopies(path)
			if len(kept) != 1 {
				t.Fatalf("one copy should be kept: %v", kept)
			}
			if b, _ := os.ReadFile(kept[0]); string(b) != body {
				t.Errorf("the copy should be the damaged file: %q", b)
			}
			if !strings.Contains(activity(t), kept[0]) {
				t.Errorf("the activity log should name the copy:\n%s", activity(t))
			}
			told := TakeDamaged()
			if len(told) != 1 || told[0].Kept != kept[0] || !strings.Contains(told[0].Text(), "which session owns each PR") || !strings.Contains(told[0].Text(), path) {
				t.Errorf("the user should be told where it is: %v", told)
			}
			if again := TakeDamaged(); again != nil {
				t.Errorf("only once: %v", again)
			}
			if err := SaveRecord(path, testRec{}); err != nil || len(damagedCopies(path)) != 1 {
				t.Errorf("a good file isn't kept: %v, %v", err, damagedCopies(path))
			}
		})
	}
}

func TestDamagedCopiesAreFewAndTheNewest(t *testing.T) {
	path := useRecord(t)
	var bodies []string
	for i := range damagedKeep + 3 {
		body := "{" + strings.Repeat("x", i)
		bodies = append(bodies, body)
		write(t, path, body)
		if err := SaveRecord(path, testRec{}); err != nil {
			t.Fatal(err)
		}
	}
	kept := damagedCopies(path)
	if len(kept) != damagedKeep {
		t.Fatalf("%d copies kept, want %d", len(kept), damagedKeep)
	}
	for i, k := range kept {
		if b, _ := os.ReadFile(k); string(b) != bodies[i+3] {
			t.Errorf("copy %d is %q, want %q", i, b, bodies[i+3])
		}
	}
}

func TestUnreadableRecordIsNeverReplaced(t *testing.T) {
	path := useRecord(t)
	// A link to itself can't be read even by root, as in CI's containers.
	if err := os.Symlink(path, path); err != nil {
		t.Fatal(err)
	}
	var r testRec
	if err := ReadRecord(path, &r); !Unreadable(err) {
		t.Fatalf("want unreadable, got %v", err)
	}
	for range 3 {
		if SaveRecord(path, testRec{}) == nil {
			t.Fatal("the save should be refused")
		}
	}
	if to, err := os.Readlink(path); err != nil || to != path {
		t.Errorf("the file changed: %q, %v", to, err)
	}
	if n := strings.Count(activity(t), "not written"); n != 1 || TakeDamaged() != nil {
		t.Errorf("logged %d times, want once, and nothing was damaged", n)
	}
	// It reads again, but what's in hand came from the failed read.
	os.Remove(path)
	write(t, path, `{"who":{"a":"x"}}`)
	if SaveRecord(path, testRec{}) == nil {
		t.Error("records made from a failed read shouldn't be saved")
	}
	if err := ReadRecord(path, &r); err != nil || r.Who["a"] != "x" {
		t.Fatalf("read %v, %v", r, err)
	}
	if err := SaveRecord(path, r); err != nil {
		t.Errorf("once read, it saves: %v", err)
	}
}

func TestDamagedRecordStaysWhenItCantBeKept(t *testing.T) {
	path := useRecord(t)
	write(t, path, "{bad")
	dir := filepath.Dir(path)
	os.Chmod(dir, 0o500)
	defer os.Chmod(dir, 0o700)
	if f, err := os.CreateTemp(dir, "x"); err == nil { // root writes anyway
		f.Close()
		t.Skip("the folder's mode doesn't stop this user")
	}
	if SaveRecord(path, testRec{}) == nil {
		t.Error("the save should be refused")
	}
	if b, _ := os.ReadFile(path); string(b) != "{bad" {
		t.Errorf("the file changed: %q", b)
	}
}

func TestACommandSaysItAtOnce(t *testing.T) {
	path := useRecord(t)
	var told []Damaged
	OnDamaged = func(d Damaged) { told = append(told, d) }
	write(t, path, "{bad")
	if err := SaveRecord(path, testRec{}); err != nil {
		t.Fatal(err)
	}
	if len(told) != 1 || TakeDamaged() != nil {
		t.Errorf("said once, by the command: %v", told)
	}
}

func TestKeepCopy(t *testing.T) {
	path := useRecord(t)
	if err := KeepCopy(path); err != nil || len(damagedCopies(path)) != 0 {
		t.Errorf("no file, nothing to keep: %v", err)
	}
	write(t, path, `{"who":{}}`)
	if err := KeepCopy(path); err != nil || len(damagedCopies(path)) != 1 || TakeDamaged() != nil {
		t.Errorf("one copy, nobody told: %v", err)
	}
}
