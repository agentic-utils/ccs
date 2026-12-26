package tui

import (
	"strings"
	"testing"
)

func TestWebScreenParts(t *testing.T) {
	raw := textMark + "<example>" + textMark
	sc := webScreen{parts: []prPart{{name: partAct, lines: []string{raw}, rows: 1, cur: 0}}}
	sent := webPartsSent{}
	first := sc.page(sent).Parts[0]
	if first.Lines[0] != ansiHTML("<example>") || strings.Contains(first.Lines[0], "<example>") {
		t.Fatal(first)
	}
	if !sc.page(sent).Parts[0].Same {
		t.Fatal("unchanged activity sent twice")
	}
}

func TestWebPRSnapshot(t *testing.T) {
	m := batchModel(t)
	m.openPRScreen()
	width := m.width
	s := m.webSnapshot(webSnapReq{force: true, topCols: 170, listCols: 50, paneCols: 118, rows: 42})
	if s.screen == nil || len(s.rows) == 0 || len(s.screen.parts) == 0 || s.conv != nil || m.width != width {
		t.Fatal("missing PR screen or changed terminal")
	}
}

func TestWebPRReadOnly(t *testing.T) {
	for _, k := range []string{"a", "x", "c", "R", "ctrl+x", "ctrl+t", "ctrl+z", "y"} {
		m := batchModel(t)
		m.openPRScreen()
		key, err := parseWebKey(k)
		if err != nil {
			t.Fatal(err)
		}
		w := webKeyMsg{key: key, size: webSize{170, 50, 118, 42}}
		if _, cmd, handled := m.updateWeb(w); !handled || cmd != nil {
			t.Errorf("%s reached terminal", k)
		}
	}
}
