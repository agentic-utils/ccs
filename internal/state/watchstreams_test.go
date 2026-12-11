package state

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWatchStreamsIsOptIn(t *testing.T) {
	old := SettingsPath
	SettingsPath = filepath.Join(t.TempDir(), "settings.json")
	t.Cleanup(func() { SettingsPath = old })
	if WatchStreams() {
		t.Error("no settings: streams off")
	}
	for body, want := range map[string]bool{
		`{"watch_streams": true}`:  true,
		`{"watch_streams": false}`: false,
		`{"watch_streams": "yes"}`: false,
		`{"other": true}`:          false,
		`not json`:                 false,
	} {
		if err := os.WriteFile(SettingsPath, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := WatchStreams(); got != want {
			t.Errorf("%s: %v, want %v", body, got, want)
		}
	}
}
