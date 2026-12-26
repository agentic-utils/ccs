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

func TestWebPRWithoutFocusIsReadOnly(t *testing.T) {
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

func TestWebApprovalRequiresDrawnQuestion(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	posts := stubReview(t, nil)
	m := openBoardKey(t, listModel(t))
	size := webSize{170, 50, 118, 42}
	draw := func(want string) string {
		s := m.webSnapshot(webSnapReq{force: true, topCols: 170, listCols: 50, paneCols: 118, rows: 42})
		var lines []string
		for _, p := range s.screen.parts {
			lines = append(lines, p.lines...)
		}
		if !strings.Contains(strip2(strings.Join(lines, " ")), want) {
			t.Fatalf("missing %s", want)
		}
		return s.screen.page(webPartsSent{}).Focus
	}
	seen := draw("")
	press := func(k string) {
		key, err := parseWebKey(k)
		if err != nil {
			t.Fatal(err)
		}
		res, _ := m.Update(webKeyMsg{key: key, size: size, focus: seen})
		m = res.(model)
	}
	press("a")
	if m.prScr.review == nil {
		t.Fatal("approval box missing")
	}
	press("enter")
	if m.prScr.review.asking {
		t.Fatal("unseen box accepted enter")
	}
	seen = draw("enter approve")
	press("enter")
	if !m.prScr.review.asking {
		t.Fatal("missing confirmation")
	}
	press("y")
	if m.prScr.review == nil {
		t.Fatal("unseen confirmation accepted y")
	}
	seen = draw("y approve")
	press("n")
	if m.prScr.review.asking {
		t.Fatal("could not cancel")
	}
	if len(*posts) != 0 {
		t.Fatal("unexpected post")
	}
}

func TestWebPRQuestionAndChord(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	m := openBoardKey(t, listModel(t))
	snap := func() *webScreen {
		return m.webSnapshot(webSnapReq{force: true, topCols: 170, listCols: 50, paneCols: 118, rows: 42}).screen
	}
	before := snap().focus
	m.prActNote = "not posted"
	m.chordX = true
	chord := snap()
	if chord.focus == before || !strings.Contains(strip2(strings.Join(chord.foot, " ")), "merge") {
		t.Fatal(chord.foot)
	}
	m.chordX = false
	m.prAsk = &prAsk{text: "Merge this example?"}
	ask := snap()
	foot := strip2(strings.Join(ask.foot, " "))
	if ask.focus == before || !strings.Contains(foot, "Merge this example?") || !strings.Contains(foot, "n no") {
		t.Fatal(foot)
	}
}

func TestWebQuickResizeChord(t *testing.T) {
	m := batchModel(t)
	m.openPRScreen()
	size := webSize{170, 50, 118, 42}
	seen := m.webFocus()
	after := ""
	for _, name := range []string{"ctrl+t", "w"} {
		key, err := parseWebKey(name)
		if err != nil {
			t.Fatal(err)
		}
		res, _ := m.Update(webKeyMsg{key: key, size: size, focus: seen, after: after})
		after = name
		m = res.(model)
	}
	if !m.resizing {
		t.Fatal("quick Ctrl+T W lost its second key")
	}
}

func TestWebChordCannotCrossQuestion(t *testing.T) {
	m := batchModel(t)
	m.openPRScreen()
	msg := webKeyMsg{after: "ctrl+x", focus: m.webFocus()}
	if m.webKeyMatches(msg) {
		t.Fatal("second key without prefix")
	}
	m.chordT = true
	if m.webKeyMatches(msg) {
		t.Fatal("wrong prefix")
	}
	m.chordT = false
	m.chordX = true
	m.prAsk = &prAsk{text: "close example?"}
	if m.webKeyMatches(msg) {
		t.Fatal("queued key reached new question")
	}
}
