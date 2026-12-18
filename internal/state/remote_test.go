package state

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRemoteControlSettings(t *testing.T) {
	isolate := func(t *testing.T) {
		old := SettingsPath
		SettingsPath = filepath.Join(t.TempDir(), "config", "ccs", "settings.json")
		t.Cleanup(func() { SettingsPath = old })
	}

	t.Run("missing or malformed settings default to off", func(t *testing.T) {
		isolate(t)
		if RemoteControl() {
			t.Error("enabled without a settings file")
		}
		if err := os.MkdirAll(filepath.Dir(SettingsPath), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, body := range []string{`{"remote_control":true`, `null`, `[]`} {
			if err := os.WriteFile(SettingsPath, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if RemoteControl() {
				t.Errorf("enabled for settings %q", body)
			}
		}
	})

	t.Run("first write creates private directories and file", func(t *testing.T) {
		isolate(t)
		if err := SetRemoteControl(true); err != nil {
			t.Fatal(err)
		}
		if !RemoteControl() {
			t.Error("first write did not enable remote control")
		}
		dir := filepath.Dir(SettingsPath)
		for path, want := range map[string]os.FileMode{
			filepath.Dir(dir): 0o700,
			dir:               0o700,
			SettingsPath:      0o600,
		} {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm(); got != want {
				t.Errorf("%s permissions = %04o, want %04o", path, got, want)
			}
		}
	})

	t.Run("regular file blocks parent creation", func(t *testing.T) {
		isolate(t)
		parent := filepath.Dir(filepath.Dir(SettingsPath))
		if err := os.WriteFile(parent, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := SetRemoteControl(true); err == nil {
			t.Error("expected an error writing below a regular file")
		}
		got, err := os.ReadFile(parent)
		if err != nil || string(got) != "keep" {
			t.Fatalf("blocking file changed: read %q, err %v", got, err)
		}
	})
}
