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
	seen := map[string]string{"auto_focus_target": "part of auto-focus", "key_layout": "migration notice", "open_closed": "per-session folds", "manual_update": "obsolete update flag", "sidebar_offset": "old width"}
	for _, r := range settingsRows {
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
	for _, row := range settingsRows {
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

// useSetting exercises the compatibility shortcut and the action on its row.
func useSetting(m model, letter string) (model, tea.Cmd) {
	m, _ = chordT(m, letter)
	if m.prefs == nil {
		return m, nil
	}
	if strings.Contains("bvw", letter) {
		return key(m, tea.KeyMsg{Type: tea.KeyEnter})
	}
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyRight})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	return m, cmd
}

func TestSettingsChoices(t *testing.T) {
	m := chatModel(t)
	m.width, m.height = 80, 24
	if len(chordTPairs) != 24 {
		t.Fatal(chordTPairs)
	}
	for letter, id := range map[string]string{"a": "auto_focus", "b": "web", "i": "auto_update", "k": "restart_outdated", "l": "hide_sidebar", "p": "real_pane", "r": "notify", "s": "show_steps", "v": "remote_control", "w": "list_offset"} {
		n, _ := chordT(m, letter)
		if n.prefs == nil || n.prefs.rows()[n.prefs.cursor].id != id {
			t.Fatal(letter)
		}
	}
	for _, r := range settingsRows {
		m.openPreferences(r.id)
		before := r.value(m)
		m, _ = key(m, tea.KeyMsg{Type: tea.KeySpace})
		v := strip2(m.preferencesPopup())
		if !m.prefs.choosing || !strings.Contains(v, r.name) || !strings.Contains(v, "* "+before) || len(strings.Split(v, "\n")) > 24 {
			t.Errorf("%s: %s", r.id, v)
		}
		for _, k := range []tea.KeyType{tea.KeyDown, tea.KeySpace} {
			m, _ = key(m, tea.KeyMsg{Type: k})
		}
		if m.prefs.choosing || before != r.value(m) {
			t.Fatal(r.id)
		}
	}
}

func TestSettingsChoiceAppliesOnlyOnEnter(t *testing.T) {
	m := chatModel(t)
	old := state.SettingsPath
	state.SettingsPath = t.TempDir() + "/settings.json"
	t.Cleanup(func() { state.SettingsPath = old })
	m.openPreferences("auto_focus")
	for _, k := range []tea.KeyType{tea.KeySpace, tea.KeyDown, tea.KeyDown, tea.KeyEsc} {
		m, _ = key(m, tea.KeyMsg{Type: k})
	}
	if m.autoFocus || m.prefs == nil || m.prefs.choosing {
		t.Fatal("cancel changed focus or closed settings")
	}
	for _, k := range []tea.KeyType{tea.KeySpace, tea.KeyDown, tea.KeyDown, tea.KeyEnter} {
		m, _ = key(m, tea.KeyMsg{Type: k})
	}
	if !m.autoFocus || m.focusNow() != focusTab || loadSettings().AutoFocusTarget != focusTab {
		t.Fatal("tab choice not saved")
	}
	m.openPreferences("bin_days")
	for _, k := range []tea.KeyType{tea.KeySpace, tea.KeyEnd, tea.KeyEnter} {
		m, _ = key(m, tea.KeyMsg{Type: k})
	}
	if state.BinDays() != 36500 {
		t.Fatal(state.BinDays())
	}
	for _, id := range []string{"web", "serve", "remote_control"} {
		m.openPreferences(id)
		for _, k := range []tea.KeyType{tea.KeySpace, tea.KeyDown, tea.KeyEnter} {
			m, _ = key(m, tea.KeyMsg{Type: k})
		}
		if m.webOn || m.serve.Running || m.remoteControl || !(m.webMenuOpen || m.rcOpen) {
			t.Fatal(id)
		}
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	}
}

func TestFilterArrowsEditWithoutChangingSettings(t *testing.T) {
	old := state.SettingsPath
	state.SettingsPath = t.TempDir() + "/settings.json"
	t.Cleanup(func() { state.SettingsPath = old })
	for _, id := range []string{"auto_update", "bin_days"} {
		t.Run(id, func(t *testing.T) {
			m := chatModel(t)
			m.width, m.height = 80, 24
			const initial = `{"bin_days":30,"future":42}`
			if err := os.WriteFile(state.SettingsPath, []byte(initial), 0600); err != nil {
				t.Fatal(err)
			}
			m, _ = chordT(m, "c")
			m = typeIn(m, "/"+id)
			if len(m.prefs.rows()) != 1 {
				t.Fatal("filter did not select a single row")
			}
			before := m.prefs.rows()[0].value(m)
			for _, k := range []tea.KeyType{tea.KeyLeft, tea.KeyRight, tea.KeyHome, tea.KeyEnd, tea.KeyLeft} {
				m = keyType(m, k)
				data, err := os.ReadFile(state.SettingsPath)
				if !m.prefs.typing || m.prefs.rows()[0].value(m) != before || err != nil || string(data) != initial {
					t.Fatalf("%v changed %s while filtering: %s", k, id, data)
				}
			}
			m = keyType(m, tea.KeyBackspace)
			edited := id[:len(id)-2] + id[len(id)-1:]
			if !strings.Contains(strip2(m.preferencesPopup()), edited) {
				t.Errorf("expected edit within filter %q", edited)
			}
			m = typeIn(m, id[len(id)-2:len(id)-1])
			if rows := m.prefs.rows(); len(rows) != 1 || rows[0].id != id {
				t.Fatal("wrong selection after correction")
			}
			m = keyType(m, tea.KeyEnter)
			m = keyType(m, tea.KeyRight)
			if m.prefs.rows()[0].value(m) == before {
				t.Error("finished filter left setting disabled")
			}
		})
	}
}

func TestSettingsFilterPasteStaysInTheFilter(t *testing.T) {
	m := chatModel(t)
	m, _ = chordT(m, "c")
	m = typeIn(m, "/")
	before := m.prefs
	paste := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("auto_update"), Paste: true}
	res, _ := m.Update(preferenceEditMsg{target: before, result: paste})
	n := res.(model)
	if n.prefs.filter.Value() != "auto_update" || n.prefs.rows()[0].id != "auto_update" {
		t.Fatal("pasted filter lost its text")
	}
	n = keyType(n, tea.KeyEsc)
	next, _ := n.Update(preferenceEditMsg{target: before, result: paste})
	if next.(model).textInput.Value() != "" {
		t.Fatal("closed filter sent clipboard text to search")
	}
}
