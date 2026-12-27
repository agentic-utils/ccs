package tui

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/transcript"
)

func paletteModel(t *testing.T) model {
	t.Helper()
	now := time.Now().UTC()
	m := initialModel(buildItems([]transcript.Conversation{{SessionID: "a", Title: "session a", LastTimestamp: now.Format(time.RFC3339), Messages: []transcript.Message{{Role: "user", Text: "hi"}}}}), "", nil)
	m.width, m.height = 140, 40
	m.marks = &sessionMarks{Since: now, Seen: map[string]time.Time{}}
	return m
}

func paletteKeys(m model) []string {
	var keys []string
	for _, r := range m.paletteShown() {
		keys = append(keys, r.key)
	}
	return keys
}

func TestPaletteFiltersAndRunsAnAction(t *testing.T) {
	m := paletteModel(t)
	m, _ = chordT(m, "f")
	if !m.paletteOpen {
		t.Fatal("^T F opens the palette")
	}
	if !strings.Contains(strip2(m.View()), "commands") {
		t.Error("the palette is drawn")
	}
	keys := paletteKeys(m)
	if !slices.Contains(keys, "^X P") || slices.Contains(keys, paletteKey) {
		t.Errorf("lists pin, never its own key: %v", keys)
	}
	m = typeIn(m, "pin")
	keys = paletteKeys(m)
	if len(keys) == 0 || keys[0] != "^X P" {
		t.Fatalf("typing pin finds ^X P first: %v", keys)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.paletteOpen {
		t.Error("enter closes the palette")
	}
	if m.pinIndex("a") < 0 {
		t.Error("enter on ^X P pinned the session, as the key would")
	}
	m, _ = chordT(m, "f")
	if m.paletteInput.Value() != "" {
		t.Error("the palette opens with an empty filter")
	}
	if keys := paletteKeys(m); len(keys) == 0 || keys[0] != "^X P" {
		t.Errorf("the action just run comes first: %v", keys)
	}
	if !slices.ContainsFunc(m.paletteShown(), func(r paletteRow) bool { return r.key == "^X P" && strings.Contains(r.what, "unpin") }) {
		t.Error("now pinned, the palette offers unpin")
	}
}

func TestPaletteListsOnlyWhatApplies(t *testing.T) {
	m := initialModel(nil, "", nil) // nothing selected
	m.width, m.height = 140, 40
	m, _ = chordT(m, "f")
	keys := paletteKeys(m)
	for _, k := range []string{"^X P", "^X D", "^F", "^X X"} {
		if slices.Contains(keys, k) {
			t.Errorf("%s needs a selected session, yet is listed: %v", k, keys)
		}
	}
	for _, k := range keys {
		if paletteSeq(k) == nil {
			t.Errorf("%s is listed but can't be run", k)
		}
	}
	if !slices.Contains(keys, "^R") {
		t.Errorf("refresh always applies: %v", keys)
	}
	m = typeIn(m, "zzzz nothing")
	if len(m.paletteShown()) != 0 || !strings.Contains(strip2(m.palettePopup()), "no action matches") {
		t.Error("a filter matching nothing says so")
	}
}

// An action run from the palette does what its key does: deleting moves the
// conversation to the bin, and ^Z brings it back.
func TestPaletteDeletesAsTheKeyDoes(t *testing.T) {
	m, paths := binModel(t, "alpha")
	m, _ = chordT(m, "f")
	m = typeIn(m, "delete it")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if len(m.items) != 0 || exists(paths["alpha"]) || !strings.Contains(m.noteMsg, "^Z undo") {
		t.Errorf("not deleted from the palette: %d listed, note %q, error %q", len(m.items), m.noteMsg, m.errorMsg)
	}
}

func TestPaletteCloses(t *testing.T) {
	m := paletteModel(t)
	m, _ = chordT(m, "f")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.paletteOpen {
		t.Error("esc closes the palette")
	}
	m, _ = chordT(m, "f")
	m, _ = chordT(m, "f")
	if m.paletteOpen || m.chording() {
		t.Error("^T F again closes it")
	}
}

func TestPaletteSeq(t *testing.T) {
	for label, want := range map[string]string{
		"^X P":      "ctrl+x p",
		"^X ^C":     "ctrl+x ctrl+c",
		"^T V W":    "ctrl+t v w",
		"^X D/esc":  "ctrl+x d",
		"^R":        "ctrl+r",
		"^Z":        "ctrl+z",
		"Alt+←":     "alt+left",
		"Alt+→":     "alt+right",
		historyKeys: "",
		keyTab:      "tab",
		"?":         "",
		"↑↓ ^P/N":   "",
		"!cmd":      "",
		"A D":       "",
		"pgup/dn":   "",
	} {
		var got []string
		for _, k := range paletteSeq(label) {
			got = append(got, k.String())
		}
		if g := strings.Join(got, " "); g != want {
			t.Errorf("paletteSeq(%q) = %q, want %q", label, g, want)
		}
	}
}

func TestPaletteRunsBackThroughSelections(t *testing.T) {
	m := historyModel(t)
	m = jump(m, "a")
	m = jump(m, "c")
	m, _ = chordT(m, "f")
	keys := paletteKeys(m)
	if !slices.Contains(keys, "Alt+←") || !slices.Contains(keys, "Alt+→") || slices.Contains(keys, historyKeys) {
		t.Fatalf("back and forward are a row each: %v", keys)
	}
	m = typeIn(m, "back selected")
	if keys := paletteKeys(m); len(keys) == 0 || keys[0] != "Alt+←" {
		t.Fatalf("typing back finds Alt+←: %v", keys)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.paletteOpen || m.selectedSession() != "a" {
		t.Errorf("Alt+← from the palette goes back to a: open=%v on %q", m.paletteOpen, m.selectedSession())
	}
}

func TestPaletteLosingAnActionDoesNotBinTheSession(t *testing.T) {
	m, paths := binModel(t, "alpha")
	m.live = map[string]bool{"alpha": true}
	m.livePIDs = map[string]int{"alpha": 102}
	m.paletteRecent = []string{"^X K", "^X D"}
	m, _ = chordT(m, "f")
	if got := paletteKeys(m); len(got) < 1 || got[0] != "^X K" {
		t.Fatalf("before close: %v", got)
	}
	n, _ := m.Update(liveMsg{live: map[string]bool{}, pids: map[string]int{}})
	m = n.(model)
	if got := paletteKeys(m); len(got) < 1 || got[0] != "^X D" {
		t.Fatalf("after close: %v", got)
	}
	m = keyType(m, tea.KeyEnter)
	if _, err := os.Stat(paths["alpha"]); err != nil || !m.paletteOpen {
		t.Fatalf("Enter followed the slot to delete the session: open %v, stat %v", m.paletteOpen, err)
	}
	if !strings.Contains(strip2(m.palettePopup()), "reselect") {
		t.Error("no reselect hint")
	}
	m = keyType(m, tea.KeyDown)
	if !strings.Contains(strip2(m.palettePopup()), "› ") {
		t.Fatal("navigation did not choose a fresh row")
	}
}

func TestPaletteSelectionVisibleAfterResize(t *testing.T) {
	m := paletteModel(t)
	m, _ = chordT(m, "f")
	m = keyType(m, tea.KeyPgDown)
	r := m.paletteShown()[m.paletteCursor]
	n, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m = n.(model)
	if v := strip2(m.palettePopup()); !strings.Contains(v, "› "+r.name) {
		t.Errorf("lost %q on resize", r.name)
	}
}
func TestPaletteWillNotFollowAnotherPR(t *testing.T) {
	at := time.Now()
	m := needsOnPR(t, &at)
	m.paletteRecent = []string{"pr ^X C"}
	m, _ = chordT(m, "f")
	if r := m.paletteShown()[0]; r.key != "^X C" {
		t.Fatalf("first action: %s", r.key)
	}
	m.prScr.sel = needsGH + "6"
	m = keyType(m, tea.KeyEnter)
	if !m.paletteOpen || m.prAsk != nil || len(m.prActing) != 0 {
		t.Fatal("ran a command on the replacement PR")
	}
}

func TestPaletteKeepsActionThroughReorderAndPaste(t *testing.T) {
	m := paletteModel(t)
	m.paletteRecent = []string{"^X P", "^X D"}
	m, _ = chordT(m, "f")
	m.paletteRecent = []string{"^X D", "^X P"}
	if v := strip2(m.palettePopup()); !strings.Contains(v, "› "+paletteNames["^X P"].name) {
		t.Fatal("the highlight followed a slot")
	}
	m = keyType(m, tea.KeyEnter)
	if m.pinIndex("a") < 0 {
		t.Fatal("Enter did not follow the chosen row")
	}
	m, _ = chordT(m, "f")
	m = keyType(m, tea.KeyPgDown)
	m = pasteText(t, m, "changelog")
	if v := strip2(m.palettePopup()); !strings.Contains(v, "› changelog ") {
		t.Fatal("paste did not select the filtered action")
	}
}

func TestPaletteChecksTheStateOfTheSamePR(t *testing.T) {
	for _, change := range []string{"commit", "draft"} {
		t.Run(change, func(t *testing.T) {
			at := time.Now()
			m := needsOnPR(t, &at)
			m.paletteRecent = []string{"pr ^X D"}
			m, _ = chordT(m, "f")
			if r := m.paletteShown()[0]; r.key != "^X D" {
				t.Fatalf("first action: %s", r.key)
			}
			url := m.prRow()
			info := m.prs[url]
			if change == "commit" {
				info.Head = "next"
			} else {
				info.Draft = !info.Draft
			}
			m.prs[url] = info
			m = keyType(m, tea.KeyEnter)
			if !m.paletteOpen || m.prAsk != nil || len(m.prActing) != 0 {
				t.Error("ran despite the changed PR")
			}
		})
	}
}

func TestPaletteActionsFollowSessionKind(t *testing.T) {
	for _, tc := range []struct {
		kind         string
		fork, manage bool
	}{
		{"", true, true},
		{transcript.KindCodex, true, false},
		{transcript.KindAgy, false, false},
		{transcript.KindSubagent, false, false},
		{transcript.KindCloud, false, false},
		{"starting", false, false},
		{"unwritten", false, false},
	} {
		m := paletteModel(t)
		c := &m.filtered[m.cursor].conv
		switch tc.kind {
		case "starting":
			c.SessionID = launchRowPrefix + "tab"
		case "unwritten":
			c.Unwritten = true
		default:
			c.Kind = tc.kind
		}
		var help, commands []string
		for _, s := range m.shortcuts() {
			help = append(help, s[0])
		}
		for _, r := range m.paletteRows() {
			commands = append(commands, r.key)
		}
		for k, want := range map[string]bool{"^F": tc.fork, "^X E": tc.manage, "^X D": tc.manage} {
			if slices.Contains(help, k) != want || slices.Contains(commands, k) != want {
				t.Errorf("agent %q, key %s should be offered %t in help and commands", tc.kind, k, want)
			}
		}
	}
}
