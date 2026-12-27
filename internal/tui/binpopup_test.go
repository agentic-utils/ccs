package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// openBinPop opens the bin popup and takes in what it read.
func openBinPop(t *testing.T, m model) model {
	t.Helper()
	m, cmd := chordT(m, "z")
	if m.binPop == nil {
		t.Fatal("^T Z opens the bin")
	}
	return runCmd(t, m, cmd)
}

func TestBinPopupBringsBackTheHighlightedOne(t *testing.T) {
	m, paths := binModel(t, "alpha", "beta", "gamma")
	for _, id := range []string{"alpha", "beta"} {
		m = jump(m, id)
		m, _ = chord(m, "d")
	}
	m = openBinPop(t, m)
	v := strip2(m.View())
	if !strings.Contains(v, "› about beta") || !strings.Contains(v, "about alpha") || !strings.Contains(v, "gone for good in 30 days") {
		t.Fatalf("the latest first, with how long it stays:\n%s", v)
	}
	m = typeIn(m, "alp")
	if s := m.binPop.shown(); len(s) != 1 || s[0].SessionID != "alpha" || m.textInput.Value() != "" {
		t.Fatalf("typing filters it, and not the list: %+v", s)
	}
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.binPop != nil {
		t.Error("it closes")
	}
	m = runCmd(t, m, cmd)
	if !exists(paths["alpha"]) || exists(paths["beta"]) || m.selectedSession() != "alpha" || !strings.Contains(m.noteMsg, "back from the bin") {
		t.Errorf("only alpha is back, and selected: %q", m.errorMsg)
	}
	if len(m.undos) != 1 || m.undos[0].what != `deleted "about beta"` {
		t.Errorf("^Z no longer offers alpha: %+v", m.undos)
	}
}

func TestBinPopupEmptyAndClosing(t *testing.T) {
	m, _ := binModel(t, "alpha")
	m = openBinPop(t, m)
	if !strings.Contains(strip2(m.View()), "The bin is empty") {
		t.Errorf("it says so:\n%s", strip2(m.View()))
	}
	if m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil || m.binPop == nil {
		t.Error("enter has nothing to bring back")
	}
	if m, _ := key(m, tea.KeyMsg{Type: tea.KeyEsc}); m.binPop != nil {
		t.Error("esc closes it")
	}
	if m, _ := chordT(m, "z"); m.binPop != nil {
		t.Error("^T Z again closes it")
	}
}

// The original of a shrunk conversation goes back only while it isn't open:
// claude would go on writing to the file it replaces.
func TestOriginalNeverReplacesAnOpenConversation(t *testing.T) {
	m, paths := binModel(t, "alpha")
	fatten(t, paths["alpha"])
	m, cmd := chord(m, "x")
	m = runCmd(t, m, cmd)
	small := size(paths["alpha"])
	m = openBinPop(t, m)
	if v := strip2(m.View()); !strings.Contains(v, "original · ") || !strings.Contains(v, "enter put the original back") {
		t.Errorf("it says what it is:\n%s", v)
	}
	m.live = map[string]bool{"alpha": true}
	original := m.binPop.entries[0]
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(m.errorMsg, "open in claude") {
		t.Errorf("refused while open: %q", m.errorMsg)
	}
	if u, _ := ctrlZ(m); !strings.Contains(u.errorMsg, "open in claude") {
		t.Errorf("by ^Z too: %q", u.errorMsg)
	}
	if m.bringBack(original) != nil || size(paths["alpha"]) != small {
		t.Error("nothing is started")
	}
	m.live = nil
	m = openBinPop(t, m)
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m = runCmd(t, m, cmd); size(paths["alpha"]) <= small || len(m.undos) != 0 {
		t.Error("once closed, it goes back, and ^Z has nothing left")
	}
}

func TestBinPopupFitsTheScreen(t *testing.T) {
	ids := []string{}
	for _, c := range "abcdefghijklmnopqrstuvwxy" {
		ids = append(ids, strings.Repeat(string(c), 30))
	}
	m, _ := binModel(t, ids...)
	for _, id := range ids {
		m = jump(m, id)
		m, _ = chord(m, "d")
	}
	for _, w := range []int{50, 80, 120, 200} {
		m.width, m.height = w, 20
		p := openBinPop(t, m)
		for range ids {
			p, _ = key(p, tea.KeyMsg{Type: tea.KeyDown})
		}
		v := strip2(p.View())
		if lines := strings.Split(v, "\n"); len(lines) > 20 {
			t.Errorf("%d columns: %d rows", w, len(lines))
		}
		for _, l := range strings.Split(v, "\n") {
			if ansi.StringWidth(l) > w {
				t.Errorf("%d columns: a row is %d wide", w, ansi.StringWidth(l))
			}
		}
		if !strings.Contains(v, "› about aaa") || !strings.Contains(v, "esc close") || !strings.Contains(v, "╮") {
			t.Errorf("%d columns: the last one and the keys show:\n%s", w, v)
		}
	}
}

func TestBinSelectionSurvivesResize(t *testing.T) {
	m, _ := binModel(t, "alpha", "beta", "gamma")
	m.width, m.height = 120, 40
	m = openBinPop(t, m)
	for _, c := range "abcdefghijklmnopqrstuvwxy" {
		id := string(c)
		m.binPop.entries = append(m.binPop.entries, transcript.BinEntry{Dir: id, SessionID: id, Topic: "topic-" + id})
	}
	m.binPop.move(20, m.binRows())
	small, _ := m.Update(tea.WindowSizeMsg{Width: 81, Height: 24})
	m = small.(model)
	if !strings.Contains(strip2(m.View()), "› topic-u") {
		t.Errorf("lost selected entry after resize: cursor=%d, top=%d", m.binPop.cursor, m.binPop.top)
	}
	w := webKeyMsg{focus: m.webListFocus(), key: tea.KeyMsg{Type: tea.KeyEnter}}
	m = keyType(m, tea.KeyDown)
	if m.webListMatches(w) {
		t.Error("stale Enter would restore another entry")
	}
	w.key = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")}
	if !m.webListMatches(w) {
		t.Error("quick filter edit dropped")
	}
}

func TestBinPasteSelectsFirstMatch(t *testing.T) {
	m, paths := binModel(t, "alpha", "alpha2", "gamma", "keep")
	for _, id := range []string{"alpha", "alpha2", "gamma"} {
		m = jump(m, id)
		m, _ = chord(m, "d")
	}
	m = openBinPop(t, m)
	m.binPop.move(2, m.binRows())
	m = pasteText(t, m, "alpha")
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m = runCmd(t, m, cmd)
	if !exists(paths["alpha2"]) || exists(paths["alpha"]) {
		t.Errorf("wrong restore after paste: %q", m.selectedSession())
	}
}
