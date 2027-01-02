package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func browserReview(t *testing.T) (model, *[]heldCall) {
	h := colour()
	h.Questions = append(h.Questions, h.Questions[0])
	h.Questions[1].Question = "Second choice?"
	h.Questions[0].Question = strings.Repeat("Long review question ", 35)
	m, calls, tick := menuPane(t, h)
	m.width, m.height = 220, 90
	for range 2 {
		m = keyType(m, tea.KeyEnter)
		tick(time.Second)
	}
	return m, calls
}

func TestWebReviewAtPageSize(t *testing.T) {
	m, calls := browserReview(t)
	req := webSnapReq{force: true, paneCols: 42, topCols: 85, rows: 21}
	size := webSize{pane: 42, width: 85, rows: 21}
	page := func() *webSnap { return m.webSnapshot(req) }
	send := func(f string, mouse *webHeldEvent) {
		n, cmd := m.Update(webKeyMsg{focus: f, reader: "browser", size: size, key: tea.KeyMsg{Type: tea.KeyEnter}, mouse: mouse})
		m = run(n.(model), cmd)
	}
	if m.webReview() == nil || !m.webReview().revSeen || !page().heldMouse {
		t.Fatal("expected terminal to fit review")
	}
	old := page().focus
	send(old, nil)
	if len(*calls) != 0 {
		t.Fatal("terminal authorised unseen review")
	}
	for range 20 {
		send(page().focus, &webHeldEvent{Action: "scroll", Rows: 3})
	}
	send(old, nil)
	if len(*calls) != 0 || m.webReview().revTop != 0 {
		t.Fatal("stale review or terminal scroll changed")
	}
	send(page().focus, nil)
	if len(*calls) != 1 {
		t.Fatalf("review failed: %s", strip2(strings.Join(page().bottom, "\n")))
	}
}

func TestWebRunAndRename(t *testing.T) {
	m, sent := finishedRun(t, t.TempDir(), strings.Repeat("line\n", 100), 0)
	m.chatFocus = true
	page := func() *webSnap { return m.webSnapshot(webSnapReq{force: true, rows: 30, paneCols: 55, topCols: 99}) }
	pressKey := func(k tea.KeyMsg, focus string) {
		n, cmd := m.Update(webKeyMsg{key: k, reader: "browser", focus: focus, size: webSize{width: 99, pane: 55, rows: 30}})
		m = run(n.(model), cmd)
	}
	old := page().focus
	if !page().runOutput {
		t.Fatal("no page keys")
	}
	pressKey(tea.KeyMsg{Type: tea.KeyPgDown}, old)
	if m.run.top == 0 {
		t.Fatal("did not page output")
	}
	pressKey(tea.KeyMsg{Type: tea.KeyCtrlS}, old)
	if page().box || !page().exclusive {
		t.Fatal("textarea kept choice keys")
	}
	pressKey(runes("o"), old)
	if !m.run.asking {
		t.Fatal("stale choice accepted")
	}
	previous := page().focus
	pressKey(tea.KeyMsg{Type: tea.KeyEsc}, previous)
	pressKey(tea.KeyMsg{Type: tea.KeyCtrlS}, page().focus)
	pressKey(runes("o"), previous)
	if !m.run.asking || len(*sent) != 0 {
		t.Fatal("previous choice accepted after reopening")
	}
	pressKey(runes("e"), page().focus)
	if m.run.asking || len(*sent) != 1 || strings.Contains((*sent)[0], "line") {
		t.Fatal("choice ignored")
	}
	m.renaming = true
	if page().box || !page().exclusive {
		t.Fatal("textarea kept rename keys")
	}
}

func TestWebHeldClickAndShortTerminal(t *testing.T) {
	h := bashPrompt()
	m, calls, _ := permPane(t, h)
	m.heldFocus = false
	m.height = 6
	req := webSnapReq{force: true, rows: 42, paneCols: 88, topCols: 130}
	page := func() *webSnap { return m.webSnapshot(req) }
	old := page()
	if !m.heldTooShort() || !old.heldMouse || strings.Contains(strings.Join(old.bottom, "\n"), "Resize to answer") {
		t.Fatal("browser inherited terminal height")
	}
	w := webKeyMsg{reader: "browser", focus: old.focus, size: webSize{width: 130, pane: 88, rows: 42}, mouse: &webHeldEvent{Action: "focus"}}
	n, _ := m.Update(w)
	m = n.(model)
	if !m.heldFocus {
		t.Fatal("click did not focus")
	}
	w.mouse = nil
	w.key = tea.KeyMsg{Type: tea.KeyEnter}
	n, cmd := m.Update(w)
	m = run(n.(model), cmd)
	if len(*calls) != 0 {
		t.Fatal("old frame answered")
	}
	w.focus = page().focus
	n, cmd = m.Update(w)
	m = run(n.(model), cmd)
	if len(*calls) != 1 || m.height != 6 {
		t.Fatal("browser answer refused or terminal resized")
	}
}

func TestWebPreviewWheel(t *testing.T) {
	h := drafts(longDraft(80))
	m := previewPane(t, h, 200, 30)
	s := m.webSnapshot(webSnapReq{force: true, rows: 30, paneCols: 140, topCols: 200})
	for i, l := range s.bottom {
		line := ansi.Strip(l)
		if j := strings.Index(line, "draft line 02"); j >= 0 {
			w := webKeyMsg{reader: "browser", focus: s.focus, size: webSize{width: 200, pane: 140, rows: 30}, mouse: &webHeldEvent{Action: "scroll", Rows: 7, Line: i, Col: ansi.StringWidth(line[:j])}}
			n, _ := m.Update(w)
			if mn(n.(model), h).previewTop() != 7 {
				t.Fatal("wheel missed preview")
			}
			return
		}
	}
	t.Fatal("preview missing")
}
