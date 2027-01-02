package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func TestFilterRowClickNavigation(t *testing.T) {
	for _, where := range []string{"board", "session"} {
		for _, target := range []string{"list", "pane"} {
			for _, client := range []string{"terminal", "browser"} {
				t.Run(where+"/"+target+"/"+client, func(t *testing.T) {
					var m model
					if where == "session" {
						m = sessionPRsModel(t)
					} else {
						stubBoard(t, false)
						stubPage(t)
						stubFiles(t)
						m = openBoardKey(t, listModel(t))
					}
					m = tap(t, m, runes("/"), runes("a"), runes("c"))
					rows := m.screenRows()
					at := min(2, len(rows)-1)
					if at < 1 || !m.prScr.filtering {
						t.Fatal("need filtered rows")
					}
					if target == "list" {
						if client == "browser" {
							m.webSelectRow(rows[at].key)
						} else {
							y := sideHead + 2 + slices.Index(m.prList().layout(m.prListWidth()).items, at) - m.prScr.top
							m = m.prScreenMouse(tea.MouseMsg{X: 3, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
						}
						if m.prScr.sel != rows[at].url {
							t.Fatalf("click did not select row %d: %q", at, m.prScr.sel)
						}
						m = tap(t, m, keyDown)
						if want := rows[min(at+1, len(rows)-1)].url; m.prScr.sel != want {
							t.Errorf("down after click went to %s, want %s", m.prScr.sel, want)
						}
						return
					}
					if client == "browser" {
						p := m.prPaneParts(m.prPaneWidth(), m.sideRows())[0]
						m = update(m, webClickMsg{focus: m.webFocus(), size: webSize{170, 50, 118, 42}, i: 0, part: p.name, line: p.at, col: 0})
					} else {
						m.clickPRPane(m.prListWidth()+1, sideHead)
					}
					if !m.prScr.pane {
						t.Fatal("did not enter pane")
					}
					m = tap(t, m, runes("f"), runes("f"))
					if !m.showingDiff() || m.prScr.filter.Value() != "ac" {
						t.Errorf("f typed into filter %q, diff %t", m.prScr.filter.Value(), m.showingDiff())
					}
				})
			}
		}
	}
}

func TestSessionPRDiffReturnsAfterTabChange(t *testing.T) {
	m := tap(t, sessionPRsModel(t), runes("f"), runes("f"))
	defer func(d time.Duration) { previewDebounce = d }(previewDebounce)
	previewDebounce = time.Hour
	m, wait := key(m, runes("j"))
	if wait == nil || m.prScr.sel != boardFix {
		t.Fatalf("expected deferred read on other PR")
	}
	m = tap(t, m, keyTabbed)
	if m.prScr != nil {
		t.Fatal("still viewing PR")
	}
	m = update(m, prSettledMsg{boardFix})
	previewDebounce = 0
	m = tap(t, m, keyLeft)
	if m.prScr == nil || m.prScr.sel != boardFix || !m.showingDiff() || !strings.Contains(strip2(m.View()), "widget.go") {
		t.Fatal("returning after the deferred read left the selected diff unloaded")
	}
}
