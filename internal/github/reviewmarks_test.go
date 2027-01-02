package github

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

func TestFileReviewStore(t *testing.T) {
	old := state.SettingsPath
	state.SettingsPath = filepath.Join(t.TempDir(), "settings.json")
	defer func() { state.SettingsPath = old }()
	a, b := ReviewKey("one", "file"), ReviewKey("two", "file")
	id := patchID("modified", "", "patch", "blob")
	if id != patchID("modified", "", "patch", "other") || id == patchID("modified", "", "new", "blob") || patchID("", "", "", "a") == patchID("", "", "", "b") || patchID("", "", "", "") != "" {
		t.Fatal("patch identity")
	}
	first, err := ToggleFileReview(a, id, FileReview{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ToggleFileReview(b, id, FileReview{}); err != nil {
		t.Fatal(err)
	}
	if _, err = ToggleFileReview(a, id, FileReview{}); err == nil {
		t.Fatal("accepted a stale toggle")
	}
	marks, err := LoadFileReviews()
	if err != nil || len(marks) != 2 || marks[a] != first[a] {
		t.Fatal(marks, err)
	}
	if err = state.UpdateRecord(reviewPath(), &marks, func() bool { marks[a] = FileReview{id, time.Now().Add(-reviewLife)}; return true }); err != nil {
		t.Fatal(err)
	}
	marks, err = LoadFileReviews()
	if err != nil || len(marks) != 1 || marks[b].Patch != id {
		t.Fatal(marks, err)
	}
}
