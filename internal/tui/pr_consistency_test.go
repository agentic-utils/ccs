package tui

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func TestNeedsSortPRsOnly(t *testing.T) {
	at := time.Now()
	m := needsOnPR(t, &at)
	before := needsKeys(m)
	for i, r := range m.board {
		if r.PR == needsGH+"7" {
			m.board[i].CreatedAt = "2024-01-01T00:00:00Z"
		}
	}
	line := needsLineOf(m)
	m = press(m, "s")
	if !m.prOldest || m.prRow() != needsGH+"1" || needsLineOf(m) != line || !strings.Contains(strip2(m.prScreenTitle()), "oldest first") {
		t.Fatal(m.prOldest, m.prRow(), line, needsLineOf(m), m.prScreenTitle())
	}
	m.syncNeeds()
	if got := needsKeys(m); !slices.Equal(got, []string{"held", "tab", "asked1", "asked2", "7", "1", "6", "4"}) {
		t.Fatal(got)
	}
	m = press(m, "s")
	if !slices.Equal(before, needsKeys(m)) || m.prRow() != needsGH+"1" {
		t.Fatal(needsKeys(m))
	}
	m.board = nil
	m.syncNeeds()
	at = at.Add(2 * time.Second)
	m = press(m, "s")
	if !m.prOldest || m.needs.note != "" || !slices.Equal(needsKeys(m), before[:4]) {
		t.Fatal(m.needs.note, needsKeys(m))
	}
}

func TestPRListSurfaces(t *testing.T) {
	for _, screen := range []string{"session", "needs"} {
		t.Run(screen, func(t *testing.T) {
			at := time.Now()
			var m model
			if screen == "session" {
				m = sessionPRsModel(t)
			} else {
				m = needsOnPR(t, &at)
			}
			for _, w := range []int{48, 180} {
				m.width = w
				m.boardStale = true
				for _, failure := range []string{"", "offline"} {
					if m.sessionScreen() {
						p := m.prs[boardReady]
						p.AsOf = at
						m.prs[boardReady] = p
						m.boardErr = ""
						if failure != "" {
							m.applyBoard(boardMsg{err: errors.New(failure)})
						}
					} else {
						m.boardErr = failure
					}
					want := "PRs out of date"
					if failure != "" {
						want = "PR refresh failed"
					}
					var snap webSnap
					m.webScreenSnap(&snap)
					for _, title := range []string{strings.Split(m.View(), "\n")[0], snap.top[0]} {
						if !strings.Contains(strip2(title), want) || ansi.StringWidth(title) > w {
							t.Fatalf("%d: %q", w, title)
						}
						if m.sessionScreen() && (!strings.Contains(strip2(title), "PRs 2") || m.tabAt(ansi.StringWidth(strings.Split(strip2(title), "PRs 2")[0])) != tabPRs) {
							t.Fatal(title)
						}
					}
					if len(snap.screen.foot) != 0 || len(m.prFootLines()) != 1 {
						t.Fatal("idle footer", snap.screen.foot)
					}
				}
				mid, _ := key(m, tea.KeyMsg{Type: tea.KeyCtrlX})
				var snap webSnap
				mid.webScreenSnap(&snap)
				if !strings.Contains(strip2(strings.Join(snap.top, " ")), "^X") || mid.sideRows() != m.sideRows() {
					t.Fatal(snap.top)
				}
			}
			m.prActNote, m.prActBad = "failed", true
			h := m.sideRows()
			m.prActNote = ""
			if m.sideRows() <= h {
				t.Fatal("outcome took no rows")
			}
			d := m.prList().layout(m.prListWidth())
			rows := m.screenRows()
			target := m.screenCursor(rows) + 1
			m = m.prScreenMouse(tea.MouseMsg{X: 3, Y: sideHead + sideRowOf(d.items, target) - m.prScr.top, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
			if m.screenSel() != rows[target].key {
				t.Fatal("click missed after footer changed")
			}
		})
	}
}

func TestNeedsUnderSessionTabs(t *testing.T) {
	at := time.Now()
	m, _ := openedNeeds(t, &at)
	m = press(m, "s")
	parent := m.needs
	m, _ = key(m, keyO)
	if m.tabs == nil || m.tabs.needs != parent || m.needs != nil {
		t.Fatal("session tabs did not keep needs-you")
	}
	m.closePopup()
	if m.needs != parent || !m.prOldest || m.needs.sel != "held" {
		t.Fatal("lost needs-you state")
	}
}

func TestSessionWarningUsesListedStatuses(t *testing.T) {
	m := sessionPRsModel(t)
	now := time.Now()
	m.boardAt = now.Add(-time.Hour)
	m.boardErr = "earlier visit"
	check := func(want string) {
		t.Helper()
		if got := strip2(m.boardWarning(now)); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	check("")
	p := m.prs[boardReady]
	p.AsOf = now.Add(-time.Minute)
	m.prs["unlisted"] = p
	check("")
	m.prs[boardReady] = p
	check("PRs out of date")
	for _, state := range []string{"MERGED", "CLOSED"} {
		p.State = state
		m.prs[boardReady] = p
		check("")
	}
	m.applyBoard(boardMsg{err: errors.New("offline")})
	check("PR refresh failed")
	m.applyBoard(boardMsg{err: nil, b: github.Board{PRsReport: github.PRsReport{Updated: now}}})
	check("")
	m.tabs.rows = nil
	if got := strip2(strings.Join(m.prListHead(48), "")); strings.TrimSpace(got) != "no PRs" {
		t.Fatal(got)
	}
}
