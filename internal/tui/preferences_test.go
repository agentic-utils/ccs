package tui

import (
	"encoding/json"
	"github.com/agentic-utils/ccs/internal/state"
	tea "github.com/charmbracelet/bubbletea"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestPreferencesInventory(t *testing.T) {
	seen := map[string]string{"key_layout": "migration notice", "open_closed": "per-session folds", "manual_update": "obsolete update flag", "sidebar_offset": "old width"}
	for _, r := range preferenceRows() {
		if seen[r.id] != "" {
			t.Fatal(r.id)
		}
		seen[r.id] = r.name
	}
	keys := append([]string{}, foreignSettings...)
	typ := reflect.TypeOf(settings{})
	for i := 0; i < typ.NumField(); i++ {
		if tag := typ.Field(i).Tag.Get("json"); tag != "" {
			keys = append(keys, strings.Split(tag, ",")[0])
		}
	}
	for _, k := range keys {
		if seen[k] == "" {
			t.Errorf("missing %s", k)
		}
	}
}
func TestPreferencesBrowser(t *testing.T) {
	m := chatModel(t)
	old := state.SettingsPath
	defer func() { state.SettingsPath = old }()
	state.SettingsPath = t.TempDir() + "/settings.json"
	if err := os.WriteFile(state.SettingsPath, []byte(`{"future":42}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"ctrl+t", "c", "right"} {
		km, err := parseWebKey(k)
		if err != nil {
			t.Fatal(err)
		}
		n, _ := m.Update(webKeyMsg{key: km})
		m = n.(model)
	}
	if m.prefs == nil || !m.autoFocus || len(m.webSnapshot(webSnapReq{force: true, topCols: 80, listCols: 30, paneCols: 48, rows: 24}).modal) == 0 {
		t.Fatal("settings not interactive")
	}
	b, _ := os.ReadFile(state.SettingsPath)
	if !strings.Contains(string(b), `"future":42`) {
		t.Fatal(string(b))
	}
	for _, id := range []string{"web", "serve", "remote_control"} {
		m.openPreferences(id)
		if n, _ := m.preferenceKey(tea.KeyMsg{Type: tea.KeyRight}); n.(model).prefs == nil || n.(model).webOn || n.(model).remoteControl || n.(model).serve.Running {
			t.Fatal(id)
		}
	}
}

func TestPreferencesPersist(t *testing.T) {
	stubOutdated(t, true)
	t.Setenv("CCS_NO_STATS", "0")
	m := chatModel(t)
	m.width, m.height = 190, 53
	m.borrower = &fakeBorrower{}
	m.foldSteps, m.headerCollapsed = true, true
	for _, row := range preferenceRows() {
		if row.change == nil {
			continue
		}
		m.openPreferences(row.id)
		before := row.value(m)
		n, _ := m.preferenceKey(tea.KeyMsg{Type: tea.KeyRight})
		m = n.(model)
		if row.value(m) == before {
			t.Errorf("%s unchanged: %s", row.id, before)
		}
	}
	got, _ := json.Marshal(loadSettings())
	want, _ := json.Marshal(m.settings())
	if string(got) != string(want) {
		t.Errorf("saved %s want %s", got, want)
	}
	if state.BinDays() != 31 || !state.WatchStreams() {
		t.Fatal("lost raw preferences")
	}
}
