package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	tea "github.com/charmbracelet/bubbletea"
)

func browserForm(t *testing.T, kind string) model {
	t.Helper()
	switch kind {
	case "back":
		m := decUp(t, "o", "w")
		m, _ = chord(m, "b")
		return listType(m, "x")
	case "from tab":
		m := decModel(t)
		m.live, m.livePIDs = map[string]bool{"o": true}, map[string]int{"o": 7}
		m.popLast = tabDecisions
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlO})
		m = ran(t, m, m.decisionsCmd())
		m, _ = chord(m, "b")
		return listType(m, "x")
	}
	m := boxModel(t, "idle", t.TempDir())
	if kind == "needs" {
		now := time.Now()
		m, _ = openedNeeds(t, &now)
		for _, r := range "/asked1" {
			m, _ = key(m, runes(string(r)))
		}
		m, _ = enterKey(m)
		if !m.needsSession() {
			t.Fatal("missing selected session")
		}
	}
	m.launchAgents = launchAgents
	m.launchStep = 3
	m.launchName = "worker"
	m.launchCwd = "/demo"
	m.launchInput = sessions.LaunchPrompt("Brief: ", "x")
	if kind == "name" {
		m.launchStep = 2
		m.launchName = ""
		m.launchInput = sessions.LaunchPrompt("New session name: ", "x")
	}
	return m
}

func seenBrowserForm(m model) string {
	s := m.webSnapshot(webSnapReq{force: true, topCols: 170, listCols: 50, paneCols: 118, rows: 42})
	if s.screen != nil {
		return s.screen.focus
	}
	return s.focus
}

func TestBrowserActsOnSeenForm(t *testing.T) {
	for _, kind := range []string{"name", "brief", "needs", "back", "from tab"} {
		for _, mode := range []string{"enter", "esc", "cursor", "same reader", "second reader", "terminal edit", "same text again"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				m := browserForm(t, kind)
				if (kind == "back" || kind == "from tab") && m.back == nil {
					t.Fatal("missing send-back editor")
				}
				value := func() string {
					if m.back != nil {
						return m.back.box.Value()
					}
					return m.launchInput.Value()
				}
				seen := seenBrowserForm(m)
				if seen == "" {
					t.Fatal("missing focus")
				}
				switch mode {
				case "cursor":
					m = keyType(m, tea.KeyLeft)
				case "same reader":
					reviewWebPress(t, &m, "a", seen, "a", true)
					next := seenBrowserForm(m)
					reviewWebPress(t, &m, "a", seen, "b", true)
					reviewWebPress(t, &m, "a", next, "c", true)
					if value() != "xabc" {
						t.Fatal(value())
					}
					reviewWebPress(t, &m, "a", seen, "enter", false)
					return
				case "second reader":
					reviewWebPress(t, &m, "a", seen, "a", true)
					reviewWebPress(t, &m, "b", seen, "b", false)
					return
				case "terminal edit":
					reviewWebPress(t, &m, "a", seen, "a", true)
					m, _ = key(m, runes("t"))
					reviewWebPress(t, &m, "a", seen, "b", false)
					return
				default:
					m, _ = key(m, runes("a"))
					if mode == "same text again" {
						m = keyType(m, tea.KeyBackspace)
					}
				}
				k := "enter"
				if mode == "esc" {
					k = "esc"
				}
				before := value()
				if cmd := reviewWebPress(t, &m, "a", seen, k, false); cmd != nil || value() != before {
					t.Fatal("an unseen edit was submitted or lost")
				}
				reviewWebPress(t, &m, "a", seenBrowserForm(m), "esc", true)
				if m.launchStep > 0 || m.back != nil {
					t.Fatal("fresh escape refused")
				}
			})
		}
	}
}

func TestBrowserSendBackMustSeeReplacement(t *testing.T) {
	m := browserForm(t, "back")
	delete(m.live, "w")
	delete(m.livePIDs, "w")
	old := seenBrowserForm(m)
	if cmd := reviewWebPress(t, &m, "a", old, "enter", true); cmd != nil || m.back.to != "o" || !strings.Contains(m.back.note, "another session") {
		t.Fatal("missing warning")
	}
	if cmd := reviewWebPress(t, &m, "a", old, "enter", false); cmd != nil || m.back.sending {
		t.Fatal("second enter sent without showing the new recipient")
	}
	fresh := seenBrowserForm(m)
	if cmd := reviewWebPress(t, &m, "a", fresh, "enter", true); cmd == nil || !m.back.sending {
		t.Fatal("fresh correction rejected")
	}
}

func TestBrowserCorrectionRetryAndProcess(t *testing.T) {
	for _, mode := range []string{"reopen", "retry", "changed pid", "changed start", "new decision"} {
		t.Run(mode, func(t *testing.T) {
			m := browserForm(t, "back")
			before := seenBrowserForm(m)
			switch mode {
			case "reopen":
				d := m.back.d
				m = keyType(m, tea.KeyEsc)
				if why := m.startBack(d); why != "" {
					t.Fatal(why)
				}
				m = listType(m, "x")
			case "retry":
				sent := backSends(t, errors.New("offline"))
				cmd := reviewWebPress(t, &m, "a", before, "enter", true)
				if cmd == nil {
					t.Fatal("no simulated send")
				}
				after, _ := m.Update(cmd())
				m = after.(model)
				if len(*sent) != 1 || m.back == nil || m.back.sending {
					t.Fatal("expected failed send")
				}
			case "changed pid":
				m.livePIDs["w"]++
			case "changed start":
				m.lastScan = map[string]sessions.LiveSession{"w": {Start: "replacement"}}
			case "new decision":
				m.back.d.ID = "replacement"
			}
			reviewWebPress(t, &m, "a", before, "enter", false)
		})
	}
}

func TestBrowserLaunchOwnsKeys(t *testing.T) {
	m := browserForm(t, "brief")
	m.chatFocus = true
	m.chatInput.SetValue("parked")
	s := m.webSnapshot(webSnapReq{force: true, topCols: 170, listCols: 50, paneCols: 118, rows: 42})
	if s.box || s.boxFocus {
		t.Error("chat takes launch typing")
	}
	done := make(chan bool, 1)
	m, _, _ = m.updateWeb(webDraftMsg{id: m.selectedSession(), base: "parked", text: "misdirected", done: done})
	if <-done || m.chatInput.Value() != "parked" {
		t.Fatal("late save changed the parked draft")
	}
	reviewWebPress(t, &m, "a", s.focus, "esc", true)
	s = m.webSnapshot(webSnapReq{force: true, topCols: 170, listCols: 50, paneCols: 118, rows: 42})
	if !s.box || s.boxText != "parked" {
		t.Fatal("draft not restored")
	}
}

func TestBrowserLaunchTarget(t *testing.T) {
	for _, kind := range []string{"needs", "brief"} {
		for _, mode := range []string{"agent", "folder", "name", "step", "paste", "new terminal selection", "current"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				m := browserForm(t, kind)
				before := seenBrowserForm(m)
				switch mode {
				case "agent":
					m.launchAgentIdx = 1
				case "folder":
					m.launchCwd = "/other"
				case "name":
					m.launchName = "changed"
				case "step":
					m.launchStep = 1
				case "paste":
					m.launchInput.SetValue("new instruction")
				case "new terminal selection":
					m, _ = key(m, tea.KeyMsg{Type: tea.KeyTab})
					m, _ = key(m, tea.KeyMsg{Type: tea.KeyShiftTab})
				}
				beforeStep := m.launchStep
				// Only inspect the result. Never run a launch command in a test.
				cmd := reviewWebPress(t, &m, "a", before, "enter", mode == "current")
				if mode == "current" {
					if m.launchStep != 0 || cmd == nil {
						t.Fatal("refused current form")
					}
				} else if m.launchStep != beforeStep || cmd != nil {
					t.Fatal("accepted changed form")
				}
			})
		}
	}
}
