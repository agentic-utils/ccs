package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/state"
)

func damagedFixture(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	settings, marks, update, act := state.SettingsPath, state.MarksPath, state.UpdateLogPath, state.ActivityLogPath
	state.SettingsPath, state.MarksPath = filepath.Join(dir, "settings.json"), filepath.Join(dir, "sessions.json")
	state.UpdateLogPath, state.ActivityLogPath = filepath.Join(dir, "update.log"), filepath.Join(dir, "activity.log")
	t.Cleanup(func() {
		state.SettingsPath, state.MarksPath, state.UpdateLogPath, state.ActivityLogPath = settings, marks, update, act
	})
}

func TestDamagedMarksAndSettingsAreKept(t *testing.T) {
	damagedFixture(t)
	const pins, set = `{"pinned":["a","b"`, `{"auto_update":false,}`
	os.WriteFile(state.MarksPath, []byte(pins), 0o600)
	os.WriteFile(state.SettingsPath, []byte(set), 0o600)
	loadMarks() // saves when it finds no first-run time
	s := loadSettings()
	if s.found || s.autoUpdateOn() {
		t.Error("a damaged settings file must not turn automatic updates on")
	}
	saveSettings(s)
	orchestratorRecord{SessionID: "x"}.save()
	for path, want := range map[string]string{state.MarksPath: pins, state.SettingsPath: set} {
		kept, _ := filepath.Glob(path + ".damaged-*")
		if len(kept) != 1 {
			t.Fatalf("%s: kept %v", filepath.Base(path), kept)
		}
		if b, _ := os.ReadFile(kept[0]); string(b) != want {
			t.Errorf("the copy is %q", b)
		}
	}
}

func TestMarksThatCouldNotBeReadAreNeverSavedOver(t *testing.T) {
	damagedFixture(t)
	if err := os.Symlink(state.MarksPath, state.MarksPath); err != nil {
		t.Fatal(err)
	}
	marks := loadMarks()
	// Readable again, with the pins this ccs never saw.
	os.Remove(state.MarksPath)
	const pins = `{"since":"2026-01-02T00:00:00Z","pinned":["a"]}`
	os.WriteFile(state.MarksPath, []byte(pins), 0o600)
	marks.Pinned = []string{"b"}
	marks.save()
	if b, _ := os.ReadFile(state.MarksPath); string(b) != pins {
		t.Errorf("the pins were lost: %s", b)
	}
}

func TestDamagedRecordIsSaidInTheHeaderAndHelp(t *testing.T) {
	damagedFixture(t)
	path := filepath.Join(filepath.Dir(state.SettingsPath), "claims.json")
	os.WriteFile(path, []byte("{"), 0o600)
	if err := state.SaveRecord(path, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	m := initialModel(nil, "", nil)
	m.width, m.height = 240, 60
	next, _ := m.Update(hooksMsg{damaged: state.TakeDamaged()})
	m = next.(model)
	if v := strip2(m.View()); !strings.Contains(v, "claims.json was damaged and kept aside") {
		t.Errorf("the header should say so:\n%s", v)
	}
	help := strings.Join(m.helpLines(100), " ")
	if !strings.Contains(help, "which session owns each PR") || !strings.Contains(help, "mend") {
		t.Errorf("? help should say what to do:\n%s", help)
	}
	next, _ = m.Update(hooksMsg{})
	if len(next.(model).damaged) != 1 {
		t.Error("the note stays while this ccs runs")
	}
}

func TestOnlyATerminalCommandSaysItItself(t *testing.T) {
	old := state.OnDamaged
	defer func() { state.OnDamaged = old }()
	f, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, args := range [][]string{nil, {"mcp"}, {"hook", "stop"}, {"claim", "x"}} {
		state.OnDamaged = nil
		tellDamagedOn(args, f)
		if state.OnDamaged != nil {
			t.Errorf("%v with its stderr in a file should print nothing", args)
		}
	}
}

func TestLoadSettingsDefaults(t *testing.T) {
	for _, input := range []string{"", " \n", "null", "[]", "{", `{"auto_update":true,"manual_update":42}`, `{"manual_update":42,"auto_focus":true}`} {
		t.Run(input, func(t *testing.T) {
			damagedFixture(t)
			if err := os.WriteFile(state.SettingsPath, []byte(input), 0o600); err != nil {
				t.Fatal(err)
			}
			if s := loadSettings(); s.found || s.autoUpdateOn() || s.AutoUpdate != nil || s.AutoFocus {
				t.Errorf("input %q leaked settings: %+v", input, s)
			}
		})
	}
	t.Run("read error", func(t *testing.T) {
		damagedFixture(t)
		if err := os.Mkdir(state.SettingsPath, 0o700); err != nil {
			t.Fatal(err)
		}
		if s := loadSettings(); s.found || s.autoUpdateOn() {
			t.Errorf("unreadable settings: %+v", s)
		}
	})
}
