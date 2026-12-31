package state

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMovePin(t *testing.T) {
	path, was := filepath.Join(t.TempDir(), "sessions.json"), MarksPath
	MarksPath = path
	t.Cleanup(func() { MarksPath = was })
	if ok, err := MovePin("a", "b"); ok || err != nil {
		t.Errorf("no file, no pin: %v %v", ok, err)
	}
	for _, c := range []struct {
		name, before, from, to, after string
		moved                         bool
	}{
		{"keeps its place and the rest", `{"pinned":["x","old","y"],"seen":{"x":"2026-01-02T03:04:05Z"}}`, "old", "new", `{"pinned":["x","new","y"],"seen":{"x":"2026-01-02T03:04:05Z"}}`, true},
		{"already pinned", `{"pinned":["new","old"]}`, "old", "new", `{"pinned":["new"]}`, true},
		{"not pinned", `{"pinned":["x"]}`, "old", "new", `{"pinned":["x"]}`, false},
		{"no new id", `{"pinned":["old"]}`, "old", "", `{"pinned":["old"]}`, false},
		{"no pins", `{"seen":{}}`, "old", "new", `{"seen":{}}`, false},
	} {
		os.WriteFile(path, []byte(c.before), 0o600)
		ok, err := MovePin(c.from, c.to)
		got, _ := os.ReadFile(path)
		if ok != c.moved || err != nil || string(got) != c.after {
			t.Errorf("%s: %v %v %s", c.name, ok, err, got)
		}
	}
	os.WriteFile(path, []byte(`{"pinned":["old"`), 0o600)
	if ok, err := MovePin("old", "new"); ok || err == nil {
		t.Errorf("a file that can't be read is left alone: %v %v", ok, err)
	}
	if got, _ := os.ReadFile(path); string(got) != `{"pinned":["old"` {
		t.Errorf("it was changed: %s", got)
	}
}
