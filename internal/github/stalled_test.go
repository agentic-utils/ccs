package github

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
)

func TestStalledListAndClaimWriters(t *testing.T) {
	dir := t.TempDir()
	settings, marks := state.SettingsPath, state.MarksPath
	defer func() { state.SettingsPath, state.MarksPath = settings, marks }()
	state.SettingsPath, state.MarksPath = filepath.Join(dir, "settings.json"), filepath.Join(dir, "marks.json")
	for _, tc := range []struct {
		path   string
		update func() error
	}{
		{claimsLockPath(), func() error { return WithClaims(func(*ClaimsFile) bool { return false }) }},
		{sessions.ListsPath() + ".lock", func() error { return sessions.WithLists(func(*sessions.ListsFile) bool { return false }) }},
	} {
		t.Run(filepath.Base(tc.path), func(t *testing.T) {
			f, err := os.Create(tc.path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- tc.update() }()
			select {
			case err := <-done:
				if !errors.Is(err, os.ErrDeadlineExceeded) {
					t.Fatalf("busy writer: %v", err)
				}
			case <-time.After(3 * time.Second):
				f.Close()
				<-done
				t.Fatal("blocked until the writer resumed")
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			if err := tc.update(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
