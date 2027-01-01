package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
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
	stubBoard(t, false)
	stubPage(t)
	m := openBoardKey(t, listModel(t))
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
	top := m.webSnapshot(webSnapReq{force: true, topCols: 80, listCols: 30, paneCols: 49, rows: 24}).top
	if chord.focus == before || !strings.Contains(strip2(strings.Join(top, " ")), "merge") || !strings.Contains(strip2(strings.Join(chord.foot, " ")), "not posted") {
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
	if m.prefs == nil || m.prefs.rows()[m.prefs.cursor].id != "list_offset" {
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

func TestWebFastTyping(t *testing.T) {
	for _, opener := range []string{"a", "c", "/"} {
		t.Run(opener, func(t *testing.T) {
			stubBoard(t, false)
			stubPage(t)
			posts := stubReview(t, nil)
			m := openBoardKey(t, listModel(t))
			seen := m.webFocus()
			press := func(k string) {
				key, err := parseWebKey(k)
				if err != nil {
					t.Fatal(err)
				}
				res, _ := m.Update(webKeyMsg{key: key, size: webSize{170, 50, 118, 42}, focus: seen, reader: "page"})
				m = res.(model)
			}
			press(opener)
			foreign := webKeyMsg{reader: "other", focus: seen, key: runes("x")}
			if m.webKeyMatches(foreign) {
				t.Fatal("another page continued typing")
			}
			if opener != "/" {
				prev := m.prScr.sel
				m.prScr.sel = boardFix
				foreign.reader = "page"
				if m.webKeyMatches(foreign) {
					t.Fatal("typing crossed to another PR")
				}
				m.prScr.sel = prev
			}
			for _, r := range "looks good" {
				press(string(r))
			}
			if opener == "/" {
				if got := m.prScr.filter.Value(); got != "looks good" {
					t.Fatalf("filter: %q", got)
				}
				return
			}
			if r := m.prScr.review; r == nil || r.box.Value() != "looks good" {
				t.Fatal("lost review text")
			}
			press("enter")
			if opener == "a" {
				press("y")
			}
			if r := m.prScr.review; r == nil || r.asking != (opener == "a") || m.prPosting != "" || len(*posts) != 0 {
				t.Fatal("unseen question answered or unseen comment sent")
			}
		})
	}
}

func TestWebQuickMergeChord(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	m := openBoardKey(t, listModel(t))
	seen := m.webFocus()
	for _, name := range []string{"ctrl+x", "m"} {
		key, err := parseWebKey(name)
		if err != nil {
			t.Fatal(err)
		}
		w := webKeyMsg{key: key, size: webSize{170, 50, 118, 42}, focus: seen}
		if name == "m" {
			w.after = "ctrl+x"
		}
		res, cmd := m.Update(w)
		m = res.(model)
		// Inspect the command without running it.
		if name == "m" && (cmd == nil || m.chordX || len(m.prMergeWaits) == 0 && !acting(m, boardReady)) {
			t.Fatal("quick merge chord was lost")
		}
	}
}

func TestWebStaleKeyReported(t *testing.T) {
	s := testWeb(t)
	old := webSend
	webSend = func(v tea.Msg) { v.(webKeyMsg).done <- false }
	t.Cleanup(func() { webSend = old })
	headers := map[string]string{"Origin": "http://127.0.0.1:7468", "X-CCS-CSRF": s.csrfFor(), "Content-Type": "application/json", "Sec-Fetch-Site": "same-origin"}
	w := webReq(s, "POST", "/p/"+s.token+"/key", `{"keys":["y"],"focus":"old","reader":"page"}`, headers)
	if w.Code != 422 || !strings.Contains(w.Body.String(), "retype") {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestWebUnseenReviewKeepsDraft(t *testing.T) {
	for _, k := range []string{"esc", "ctrl+g", "ctrl+y"} {
		stubBoard(t, false)
		stubPage(t)
		m := openBoardKey(t, listModel(t))
		m.prReviewStart("c")
		m.prScr.review.box.SetValue("unfinished")
		key, _ := parseWebKey(k)
		res, _ := m.Update(webKeyMsg{key: key, size: webSize{170, 50, 118, 42}})
		n := res.(model)
		if n.prScr == nil || n.prScr.review == nil || n.prScr.review.box.Value() != "unfinished" {
			t.Errorf("%s discarded unseen review", k)
		}
	}
}

func TestWebPaneStaysOnViewedPR(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	m := openBoardKey(t, listModel(t))
	s := testWeb(t)
	old := webSend
	webSend = func(v tea.Msg) {
		res, _ := m.Update(v)
		m = res.(model)
	}
	t.Cleanup(func() { webSend = old })
	headers := map[string]string{"Origin": "http://127.0.0.1:7468", "X-CCS-CSRF": s.csrfFor(), "Content-Type": "application/json", "Sec-Fetch-Site": "same-origin"}
	post := func(action, seen string) {
		w := webReq(s, "POST", "/p/"+s.token+"/pane?tcols=170&rows=42", `{"do":"`+action+`","focus":"`+seen+`","n":1,"by":"page"}`, headers)
		if w.Code != 204 {
			t.Fatal(w.Code)
		}
	}
	seen := m.webFocus()
	m.webSelectRow(m.screenRows()[1].key)
	if seen == m.webFocus() || m.prScr.pane {
		t.Fatal("expected another PR in the list")
	}
	post("scroll", seen)
	post("click", seen)
	if m.prScr.pane || m.webScrolled.n != 0 {
		t.Errorf("old page moved the new PR: pane=%t scroll=%d", m.prScr.pane, m.webScrolled.n)
	}
	post("scroll", m.webFocus())
	post("click", m.webFocus())
	if !m.prScr.pane || m.webScrolled.n != 1 {
		t.Error("current page lost its scroll or click")
	}
}
