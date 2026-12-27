package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/github"
)

// paletteRun opens the palette, types filter and runs the row whose key is
// want, wherever the filter leaves it, with every command it returns.
func paletteRun(t *testing.T, m model, filter, want string) model {
	t.Helper()
	m, _ = chordT(m, "f")
	m = typeIn(m, filter)
	at := slices.Index(paletteKeys(m), want)
	if at < 0 {
		t.Fatalf("typing %q doesn't list %s: %v", filter, want, paletteKeys(m))
	}
	for range at {
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	}
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	return runAll(t, m, cmd)
}

// A row that acts on a PR of the session's stops at the PRs tab with one
// chosen: running it blind would act on whichever came first.
func TestPaletteStopsAtThePRs(t *testing.T) {
	for _, r := range []struct{ filter, key string }{
		{"merge", "^O ^X M"}, {"draft", "^O ^X D"}, {"close", "^O ^X C"}, {"browser", "^O ^X O"}, {"owns", "^O ^X S"},
	} {
		t.Run(r.key, func(t *testing.T) {
			acts := stubPRAct(t, "MERGED", nil)
			m := batchModel(t)
			m.popLast = tabListPrefix + "todos" // the tab ^O was last on, where the keys do nothing
			m = paletteRun(t, m, r.filter, r.key)
			if len(*acts) != 0 || m.prAsk != nil || len(m.prActing) != 0 || m.popChord {
				t.Fatalf("it acted on a PR nobody chose: %v, asks %+v", *acts, m.prAsk)
			}
			if !m.linksOpen || m.linksTab != tabPRs || m.prRow() == "" {
				t.Fatalf("it stops at the PRs tab with a row chosen: open %v on %q, row %q", m.linksOpen, m.linksTab, m.prRow())
			}
			chord := strings.TrimPrefix(r.key, "^O ")
			if v := strip2(m.View()); !strings.Contains(v, "nothing done yet") || !strings.Contains(v, chord) {
				t.Errorf("it says how to go on, with %s:\n%s", chord, v)
			}
			first := m.prRow()
			if m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown}); m.prRow() == first {
				t.Error("↓ goes to the next PR at once")
			}
		})
	}
}

// Once there, the same keys act on the PR shown.
func TestPaletteThenMergesTheChosenPR(t *testing.T) {
	acts := stubPRAct(t, "MERGED", nil)
	m := paletteRun(t, batchModel(t), "merge", "^O ^X M")
	chosen := m.prRow()
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlX})
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("m")})
	if _, ok := m.prActing[chosen]; !ok {
		t.Fatalf("^X M merges %s: acting on %v", chosen, m.prActing)
	}
	runAll(t, m, cmd)
	if len(*acts) != 1 || (*acts)[0] != github.ActMerge {
		t.Errorf("merged once: %v", *acts)
	}
}

func TestPaletteMarksInThePRsTab(t *testing.T) {
	m := batchModel(t)
	m.popLast = tabListPrefix + "todos"
	m = paletteRun(t, m, "mark every ready", "^O ^X A")
	if m.linksTab != tabPRs || len(m.prMarks) != 2 {
		t.Errorf("marks the two ready PRs, shown in the PRs tab: on %q, %v", m.linksTab, m.prMarks)
	}
}

func TestPaletteHasNoPRRowsWithoutPRs(t *testing.T) {
	m := paletteModel(t)
	m, _ = chordT(m, "f")
	for _, k := range paletteKeys(m) {
		if strings.HasPrefix(k, "^O ^X") {
			t.Errorf("%s is listed for a session with no PRs", k)
		}
	}
}

// On the needs-you screen the palette covers the row its PR keys act on, so
// they name it and what they'd do.
func TestPaletteNamesTheNeedsYouPR(t *testing.T) {
	at := time.Now()
	m := needsOnPR(t, &at)
	name := github.PRName(m.prRow())
	m, _ = chordT(m, "f")
	rows := 0
	for _, r := range m.paletteShown() {
		if strings.HasPrefix(r.key, "^X ") && r.key != "^X A" {
			rows++
			if !strings.Contains(r.what, name) {
				t.Errorf("%s doesn't name %s: %q", r.key, name, r.what)
			}
		}
	}
	if rows < 3 {
		t.Errorf("only %d PR rows: %v", rows, paletteKeys(m))
	}
}

func TestPaletteTitleNamesTheSession(t *testing.T) {
	m := paletteModel(t)
	m, _ = chordT(m, "f")
	if v := strip2(m.palettePopup()); !strings.Contains(v, "commands · on session a") {
		t.Errorf("the title names what the rows act on:\n%s", v)
	}
}

// The web page's list of keys is a click on each: the same rule.
func TestWebKeysStopAtThePRs(t *testing.T) {
	for _, k := range []string{"^O ^X M", "^O ^X D", "^O ^X C", "^O ^X S"} {
		if got := webPresses(k); !slices.Equal(got, []string{"ctrl+o"}) {
			t.Errorf("%s: a click presses %v, want only ctrl+o", k, got)
		}
	}
}

func TestPaletteOnPRDoesNotOfferSessionChords(t *testing.T) {
	for _, w := range []int{40, 80, 120} {
		for _, term := range []string{"closed sessions", "delete session", "switch agent", "send queued message", "go to its tab"} {
			at := time.Now()
			m := needsOnPR(t, &at)
			m.width = w
			m, _ = chordT(m, "f")
			m = typeIn(m, term)
			if got := paletteKeys(m); len(got) != 0 {
				t.Errorf("width %d, session action %q listed as %v", w, term, got)
			}
			// Never execute the returned command, even if it would have dispatched
			// an action. The model already records the intended PR mutation.
			m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
			if len(m.prActing) > 0 || m.prAsk != nil || len(m.prMarks) > 0 {
				t.Errorf("width %d, session search %q started PR work", w, term)
			}
		}
	}
}
func TestPaletteOnPRNamesTheActions(t *testing.T) {
	at := time.Now()
	m := needsOnPR(t, &at)
	m, _ = chordT(m, "f")
	names := map[string]string{"^X A": "mark ready PRs", "^X C": "close or reopen a PR", "^X D": "draft or ready a PR", "^X M": "merge a PR", "^X O": "open a PR", "^X S": "go to a PR's session"}
	for _, row := range m.paletteShown() {
		if name, ok := names[row.key]; ok && row.name != name {
			t.Errorf("key %s has name %q, want %q", row.key, row.name, name)
		}
	}
	m = typeIn(m, "close PR")
	if !slices.Contains(paletteKeys(m), "^X C") {
		t.Fatalf("missing PR action by name: %v", paletteKeys(m))
	}
}

func TestPaletteDoesNotPromoteAPRAfterSessionAction(t *testing.T) {
	at := time.Now()
	m := needsOnPR(t, &at)
	m.paletteRecent = []string{"^X C", "^X A", "^X D"}
	m, _ = chordT(m, "f")
	if rows := m.paletteShown(); len(rows) == 0 || slices.Contains(m.paletteRecent, rows[0].key) {
		t.Fatal("session history promoted a PR action")
	}
	if !strings.Contains(m.paletteOn(), github.PRName(m.prRow())) {
		t.Fatal("palette omits its PR target")
	}
	m.paletteRecent = []string{"pr ^X C"}
	if got := m.paletteShown()[0]; got.key != "^X C" || got.name != "close or reopen a PR" {
		t.Fatalf("recent PR action: %+v", got)
	}
}
