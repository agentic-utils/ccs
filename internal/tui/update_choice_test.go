package tui

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
	tea "github.com/charmbracelet/bubbletea"
)

func savedAutomaticUpdates(t *testing.T, on bool) {
	t.Helper()
	old := state.SettingsPath
	t.Cleanup(func() { state.SettingsPath = old })
	state.SettingsPath = filepath.Join(t.TempDir(), "settings.json")
	if err := setPreference("auto_update", on); err != nil {
		t.Fatal(err)
	}
}

func TestOtherWindowKeepsAutoUpdateChoice(t *testing.T) {
	for _, start := range []bool{true, false} {
		savedAutomaticUpdates(t, start)
		a, b := chatModel(t), chatModel(t)
		a.autoUpdate, b.autoUpdate = start, start
		a, _ = useSetting(a, "i")
		if a.autoUpdate == start || loadSettings().autoUpdateOn() == start {
			t.Fatal("explicit choice lost")
		}
		b, _ = useSetting(b, "s")
		if loadSettings().autoUpdateOn() == start {
			t.Errorf("other window restored auto_update=%t on a fold change", start)
		}
	}
}

func TestOptOutBetweenAutomaticUpdateSteps(t *testing.T) {
	old := state.Version
	t.Cleanup(func() { state.Version = old })
	state.Version = "0.24.1"
	for _, mode := range []string{"tick", "restart", "install", "success", "failure", "manual", "damaged"} {
		t.Run(mode, func(t *testing.T) {
			savedAutomaticUpdates(t, true)
			n := 0
			m := autoModel(t, &n)
			off := func() {
				if err := setPreference("auto_update", false); err != nil {
					t.Fatal(err)
				}
			}
			switch mode {
			case "tick", "restart", "damaged":
				if mode == "restart" {
					m.readyTag, m.restartReady = m.updateTo, "/ready"
				}
				if mode == "damaged" {
					if err := os.WriteFile(state.SettingsPath, []byte(`{"auto_update":true,"show_steps":"broken"}`), 0600); err != nil {
						t.Fatal(err)
					}
				} else {
					off()
				}
				m = update(m, autoUpdateTickMsg{})
			case "install":
				next, cmd := m.Update(autoUpdateTickMsg{})
				m = next.(model)
				if !m.updating {
					t.Fatal("install not scheduled")
				}
				off()
				m = update(m, firstOfBatch(cmd))
			case "success", "failure":
				m.autoInstalling, m.updating = true, true
				off()
				msg := upgradeDoneMsg{path: "/ready"}
				if mode == "failure" {
					msg.err = errors.New("offline")
				}
				m = update(m, msg)
				if mode == "success" && !m.readyNow() {
					t.Fatal("lost ready binary")
				}
			case "manual":
				off()
				m.autoUpdate = false
				cmd := m.startInstall()
				m = update(m, firstOfBatch(cmd))
				if n != 1 || !m.quitting || m.restart != "/bin/ccs" {
					t.Fatal("explicit update blocked")
				}
				return
			}
			if m.updating || m.quitting || m.restart != "" || n != 0 || m.autoTickArmed || m.autoInstalling || m.autoFailTag != "" || m.autoRetryAt.After(time.Now()) {
				t.Errorf("continued automatic update after opt-out: updating=%v restarting=%v installs=%d retry=%v", m.updating, m.quitting, n, m.autoTickArmed)
			}
		})
	}
}

func TestOtherWindowKeepsConcurrentChoices(t *testing.T) {
	savedAutomaticUpdates(t, true)
	if err := setPreference("future_setting", "future"); err != nil {
		t.Fatal(err)
	}
	stale := loadSettings()
	var jobs sync.WaitGroup
	start := make(chan struct{})
	for _, write := range []func() error{
		func() error { return stats.SetEnabled(true) },
		func() error { return state.SetRemoteControl(true) },
		func() error { return setPreference("auto_update", false) },
		func() error { return setPreference("bin_days", 14) },
		func() error { saveSettings(stale); return nil },
	} {
		jobs.Add(1)
		go func() {
			defer jobs.Done()
			<-start
			if err := write(); err != nil {
				t.Error(err)
			}
		}()
	}
	close(start)
	jobs.Wait()
	var got map[string]json.RawMessage
	if err := state.ReadRecord(state.SettingsPath, &got); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"feature_stats": "true", state.RemoteControlKey: "true", "auto_update": "false", "bin_days": "14", "future_setting": "\"future\""} {
		if string(got[key]) != want {
			t.Errorf("%s got %s, want %s", key, got[key], want)
		}
	}
}

func TestAutoUpdateUnsavedChoice(t *testing.T) {
	savedAutomaticUpdates(t, true)
	m := chatModel(t)
	m.autoUpdate = true
	m.openPreferences("auto_update")
	state.SettingsPath = t.TempDir() // directory, never a writable record
	if cmd := m.changeAutoUpdate(); cmd != nil || !m.autoUpdate || m.prefs.warning == "" {
		t.Fatalf("failed write shown as saved, on=%v warning=%q", m.autoUpdate, m.prefs.warning)
	}
}

func TestAutoUpdateExplicitOffInStaleWindow(t *testing.T) {
	n := 0
	a := autoModel(t, &n)
	b := chatModel(t)
	b.autoUpdate = false
	b.openPreferences("auto_update")
	for _, k := range []tea.KeyType{tea.KeySpace, tea.KeyHome, tea.KeyEnter} {
		b, _ = key(b, tea.KeyMsg{Type: k})
	}
	a = update(a, autoUpdateTickMsg{})
	if b.autoUpdate || loadSettings().autoUpdateOn() || a.updating {
		t.Errorf("confirmed Off did not stop updates")
	}
}

func TestAutoUpdateManualInstallAfterHeldRestart(t *testing.T) {
	old := state.Version
	t.Cleanup(func() { state.Version = old })
	state.Version = "0.24.1"
	n := 0
	m := autoModel(t, &n)
	m.autoInstalling, m.readyTag, m.restartReady = true, m.updateTo, "/previous"
	if err := setPreference("auto_update", false); err != nil {
		t.Fatal(err)
	}
	m = update(m, latestMsg{tag: "v0.26.0"})
	if !m.updateOpen {
		t.Fatal("no manual offer")
	}
	m.updateShownAt = time.Time{}
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil || !m.updating {
		t.Fatal("manual install not started")
	}
	m = update(m, firstOfBatch(cmd))
	if n != 1 || !m.quitting || m.restart != "/bin/ccs" {
		t.Errorf("lost manual install, calls %d restart %q", n, m.restart)
	}
}

func TestAutoUpdateExplicitNullIsNotLegacy(t *testing.T) {
	savedAutomaticUpdates(t, false)
	for _, s := range []struct {
		input string
		want  bool
	}{
		{`{}`, true}, {`{"auto_update":null,"show_steps":true}`, false}, {`{"manual_update":true}`, false},
		{`{"auto_update":"wrong"}`, false}, {`{"auto_update":false}`, false}, {`{"auto_update":true}`, true},
	} {
		if err := os.WriteFile(state.SettingsPath, []byte(s.input), 0600); err != nil {
			t.Fatal(err)
		}
		if got := loadSettings().autoUpdateOn(); got != s.want {
			t.Errorf("%s got %t", s.input, got)
		}
	}
}
