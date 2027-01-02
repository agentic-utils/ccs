package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestBrowserReadSteps(t *testing.T) {
	m := initialModel(buildItems([]transcript.Conversation{foldConv()}), "", nil)
	m.width, m.height, m.foldSteps = 140, 40, true
	s := testWeb(t)
	var sent webBodySent
	page := func(n int) webPage { return s.page(m.webSnapshot(webSnapReq{force: true, paneCols: 80}), 80, n, &sent) }
	first := page(2000)
	body := strings.Join(first.Body, "\n")
	var id int
	_, tail, ok := strings.Cut(body, `data-step="`)
	if _, err := fmt.Sscanf(tail, "%d", &id); !ok || err != nil || strings.Count(body, "data-step=") != 2 || len(first.Stamps) == 0 {
		t.Fatal(body)
	}
	click := webStepMsg{first.Sel, first.Steps, id}
	next, _ := m.Update(click)
	m = next.(model)
	open := page(2000)
	text := strings.Join(open.Body, "\n")
	if !strings.Contains(text, "Looking at the code") || strings.Contains(text, "grep -rn") {
		t.Fatal(text)
	}
	next, _ = m.Update(click)
	m = next.(model)
	if again := page(2000); !again.BodySame || len(again.Stamps) != 0 {
		t.Fatal("stale click or repeated stamps")
	}
	tailPage := page(3)
	if len(tailPage.Body) != 3 || len(tailPage.Stamps) == 0 || tailPage.Stamps[0].At > 0 {
		t.Fatalf("missing time for first visible line: %+v", tailPage.Stamps)
	}
	m.foldSteps = false
	if all := page(2000); all.Steps != "" || strings.Contains(strings.Join(all.Body, ""), "data-step=") {
		t.Fatal("show calls still folds")
	}
}

func TestBrowserEmptyFilter(t *testing.T) {
	m := initialModel(buildItems([]transcript.Conversation{foldConv()}), "is:nonexistent", nil)
	m.width, m.height = 140, 40
	m.filtered = nil
	p := testWeb(t).page(m.webSnapshot(webSnapReq{force: true, paneCols: 80, rows: 40}), 80, 2000, nil)
	if !strings.Contains(strings.Join(p.Body, " "), "is:nonexistent") {
		t.Fatal(p.Body)
	}
}

func TestBrowserNeedsListFocus(t *testing.T) {
	now := time.Now()
	m, _ := openedNeeds(t, &now)
	for _, r := range "/asked1" {
		m, _ = key(m, runes(string(r)))
	}
	m, _ = enterKey(m)
	for _, pane := range []bool{false, true} {
		m.prScr.pane = pane
		snap := m.webSnapshot(webSnapReq{force: true, topCols: 140, paneCols: 80, listCols: 59, rows: 40})
		if snap.needsList == pane {
			t.Fatalf("pane %v, list focus %v", pane, snap.needsList)
		}
	}
}

func TestBrowserLongConversationWindow(t *testing.T) {
	c := transcript.Conversation{SessionID: "long", Messages: make([]transcript.Message, 200000)}
	for i := range c.Messages {
		c.Messages[i] = transcript.Message{Role: "assistant", Text: "example", Ts: "2026-10-01T10:00:00Z"}
	}
	s := new(webServer)
	var sent webBodySent
	snap := &webSnap{conv: &c}
	p := s.page(snap, 80, webBodyLines, &sent)
	if len(p.Body) != webBodyLines || p.BodyFrom == 0 || len(p.Stamps) == 0 || len(p.Stamps) > webBodyLines+1 {
		t.Fatalf("sent %d rows from %d with %d timestamps", len(p.Body), p.BodyFrom, len(p.Stamps))
	}
	if again := s.page(snap, 80, webBodyLines, &sent); !again.BodySame || len(again.Stamps) > 0 || len(again.Body) > 0 {
		t.Fatal("resent unchanged window")
	}
}
