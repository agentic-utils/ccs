package tui

import (
	"encoding/json"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
	"os"
	"path/filepath"
	"testing"
)

func TestFirstPreferenceKeepsUpdateChoice(t *testing.T) {
	old := state.SettingsPath
	t.Cleanup(func() { state.SettingsPath = old })
	for _, w := range []struct {
		name, key, want string
		write           func() error
	}{
		{"bin", "bin_days", "31", func() error { return setPreference("bin_days", 31) }},
		{"counts", "feature_stats", "false", func() error { return stats.SetEnabled(false) }},
		{"remote", state.RemoteControlKey, "true", func() error { return state.SetRemoteControl(true) }},
	} {
		for _, c := range []struct {
			name, raw   string
			auto, fresh bool
		}{
			{"new", "", false, true},
			{"blank", " ", false, true},
			{"null", "null", false, true},
			{"damaged", "{", false, true},
			{"legacy", "{}", true, false},
			{"unknown", `{"foreign":{"keep":true}}`, true, false},
			{"manual", `{"manual_update":true}`, false, false},
			{"automatic", `{"manual_update":false}`, true, false},
			{"on", `{"auto_update":true}`, true, false},
			{"off", `{"auto_update":false}`, false, false},
		} {
			t.Run(w.name+"/"+c.name, func(t *testing.T) {
				state.SettingsPath = filepath.Join(t.TempDir(), "settings.json")
				if c.raw != "" {
					if err := os.WriteFile(state.SettingsPath, []byte(c.raw), 0600); err != nil {
						t.Fatal(err)
					}
				}
				err := w.write()
				if w.name == "remote" && c.fresh && c.raw != "" {
					if err == nil {
						t.Error("replaced invalid settings")
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				got := loadSettings()
				if got.autoUpdateOn() != c.auto {
					t.Errorf("automatic updates %v, want %v", got.autoUpdateOn(), c.auto)
				}
				if c.fresh && (got.AutoUpdate == nil || got.KeyLayout != keyLayout) {
					t.Error("missing current defaults")
				}
				var raw map[string]json.RawMessage
				if err := state.ReadRecord(state.SettingsPath, &raw); err != nil {
					t.Fatal(err)
				}
				if string(raw[w.key]) != w.want {
					t.Errorf("missing preference: %s", raw[w.key])
				}
				if c.name == "unknown" && string(raw["foreign"]) != `{"keep":true}` {
					t.Error("lost unknown key")
				}
			})
		}
	}
}
