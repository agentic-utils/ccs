package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// Every action the palette lists has a short name, one that fits its
// column, and no two share one.
func TestPaletteNamesEveryAction(t *testing.T) {
	seen := map[string]string{}
	for k, n := range paletteNames {
		if n.name == "" || ansi.StringWidth(n.name) > paletteNameCols {
			t.Errorf("%s: %q must be 1 to %d columns", k, n.name, paletteNameCols)
		}
		if other := seen[n.name]; other != "" {
			t.Errorf("%s and %s are both called %q", k, other, n.name)
		}
		seen[n.name] = k
		if paletteSeq(k) == nil {
			t.Errorf("%s is named but can't be run", k)
		}
	}
	for prefix, pairs := range map[string][]string{"^X ": chordXPairs, "^T ": chordTPairs} {
		for i := 0; i < len(pairs); i += 2 {
			if k := prefix + pairs[i]; k != paletteKey && paletteNames[k].name == "" {
				t.Errorf("%s has no name", k)
			}
		}
	}
	for _, m := range []model{paletteModel(t), hubModel(t), historyModel(t)} {
		for _, r := range m.paletteRows() {
			if r.name == "" {
				t.Errorf("%s (%s) is listed with no name", r.key, r.what)
			}
		}
	}
}

// The words people would type find the action, first.
func TestPaletteFindsActionsByOtherWords(t *testing.T) {
	m, _ := chordT(hubModel(t), "f")
	for word, want := range map[string]string{
		"usage": "^T E", "quota": "^T E", "tokens": "^T E", "limit": "^T E",
		"changelog": "^L", "release notes": "^L", "whats new": "^L",
		"fork": "^F", "branch": "^F", "merge": "^O ^X M", "restore": "^T Z", "undelete": "^T Z", "rename": "^X E",
		"compact file": "^X X", "session list": "^T C", "phone": "^T C",
		"notifications": "^T C", "refresh": "^R", "quit": "^C", "exit": "^C",
		"pull requests": "^G",
	} {
		m.paletteInput.SetValue(word)
		keys := paletteKeys(m)
		if len(keys) == 0 || keys[0] != want {
			t.Errorf("%q finds %v, want %s first", word, keys, want)
		}
	}
	m.paletteInput.SetValue("")
	m = typeIn(m, "changelog")
	if v := strip2(m.palettePopup()); !strings.Contains(v, "› changelog ") || !strings.Contains(v, "what changed in each ccs release") {
		t.Errorf("a row is its name, then what it does:\n%s", v)
	}
}
