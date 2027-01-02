package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/mcp"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func TestWebPopupFrame(t *testing.T) {
	m := listModel(t)
	m.helpOpen = true
	req := webSnapReq{force: true, topCols: 100, rows: 20}
	token := m.webSnapshot(req).popupToken
	if token == "" {
		t.Fatal("no mouse target")
	}
	s := testWeb(t)
	old := webSend
	webSend = func(msg tea.Msg) { n, _ := m.Update(msg); m = n.(model) }
	t.Cleanup(func() { webSend = old })
	send := func(n int) {
		headers := map[string]string{"Origin": "http://127.0.0.1:7468", "X-CCS-CSRF": s.csrfFor(), "Content-Type": "application/json", "Sec-Fetch-Site": "same-origin"}
		w := webReq(s, "POST", "/p/"+s.token+"/pane?tcols=100&rows=20", fmt.Sprintf(`{"do":"click","part":"popup","focus":%q,"line":-1,"col":-1,"n":%d}`, token, n), headers)
		if w.Code != 204 {
			t.Fatal(w.Code)
		}
	}
	send(2)
	if m.helpScroll != 6 {
		t.Fatal("wheel ignored")
	}
	send(0)
	if !m.helpOpen {
		t.Fatal("stale click closed help")
	}
	token = m.webSnapshot(req).popupToken
	send(0)
	if m.helpOpen {
		t.Fatal("outside click ignored")
	}
}
func TestWebPopupDocumentIdentity(t *testing.T) {
	m := openPop(listModel(t))
	m.refreshDocuments(documentsMsg{m.tabs, []linkItem{{docID: "a", text: "Plan"}, {docID: "b", text: "Plan"}}, nil})
	m.switchTab(tabDocuments)
	m.width, m.height = 100, 30
	_, token := m.webModal()
	e := webPopupEvent{webSize{width: 100, rows: 30}, token, linksListRow + 1, 4, 0}
	m.filtered[1].conv.Messages[0].Text = "new reply"
	m.viewGen++
	if _, current := m.webModal(); current != token {
		t.Fatal("unrelated transcript invalidated popup")
	}
	m.links[1].docID = "replacement"
	if _, cmd, _ := m.updateWeb(e); cmd != nil {
		t.Fatal("opened replaced document")
	}
	_, e.token = m.webModal()
	n, cmd, _ := m.updateWeb(e)
	if cmd == nil || n.linksCursor != 1 {
		t.Fatal("document click missed", n.linksCursor)
	}
}
func TestWebViewingBrief(t *testing.T) {
	m := listModel(t)
	m.width, m.blurred = 3, true
	m.noteMsg, m.errorMsg = "saved", "saved"
	v := webViewing{"reader", 180, time.Time{}}
	n, _ := m.Update(v)
	m = n.(model)
	if m.brief.started.IsZero() {
		t.Fatal("browser did not start clock")
	}
	expired, _ := m.Update(m.brief.generation)
	if expired.(model).noteMsg != "" {
		t.Fatal("focused browser did not dismiss note")
	}
	v.expiry = m.webViews[v.reader].until
	n, _ = m.Update(v)
	if !n.(model).brief.started.IsZero() {
		t.Fatal("lost browser kept counting")
	}
	n, _ = m.Update(m.brief.generation)
	if n.(model).noteMsg == "" {
		t.Fatal("expired while hidden")
	}
}

func TestWebPopupRowsAndPeriods(t *testing.T) {
	click := func(m model, label string) model {
		req := webSnapReq{force: true, topCols: 160, rows: 40}
		snap := m.webSnapshot(req)
		for i, line := range snap.modal {
			plain := ansi.Strip(line)
			if at := strings.Index(plain, label); at >= 0 {
				n, _ := m.Update(webPopupEvent{webSize{width: 160, rows: 40}, snap.popupToken, i, ansi.StringWidth(plain[:at]), 0})
				return n.(model)
			}
		}
		t.Fatalf("missing %s", label)
		return m
	}
	m := click(openUsageModel(t), "5 hours")
	if m.usage.period != mcp.UsageWindow {
		t.Fatal("wrong period")
	}
	m = click(openDecs(t, decModel(t)), "Kept retries")
	if m.decs.shown[m.decs.cur].ID != "retry" {
		t.Fatal("wrong decision")
	}
}

func TestWebPopupSameLabel(t *testing.T) {
	check := func(m model, replace func()) {
		before, token := m.webModal()
		replace()
		after, current := m.webModal()
		if strings.Join(before, "\n") != strings.Join(after, "\n") {
			t.Fatal("fixture changed visible label")
		}
		if current == token {
			t.Fatal("replaced row kept its target")
		}
	}
	m := openUsageModel(t)
	r := m.usage.rows()[0].s
	check(m, func() { r.IDs = []string{"replacement"} })
	m = listModel(t)
	m.showAway(&awaySummary{Work: []mcp.AwayWork{{Name: "session", ID: "first", Text: "done", Done: true}}})
	check(m, func() { m.away.shown.Work[0].ID = "replacement" })
}
