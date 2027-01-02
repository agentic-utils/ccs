package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func TestBriefList(t *testing.T) {
	for _, w := range []int{60, 100, 190} {
		m := chatModel(t)
		m.width = w
		m.chatFocus = false
		top, _, _ := m.listLayout()
		m.note("Saved")
		m = update(m, tea.MouseMsg{Action: tea.MouseActionMotion})
		if m.brief.left != 5*time.Second {
			t.Fatal("mouse dismissed note")
		}
		for _, lines := range [][]string{m.topRows(w), m.borrowBandLines(w), m.webSnapshot(webSnapReq{force: true, topCols: w}).top} {
			if len(lines) != 1 || !strings.Contains(strip2(lines[0]), "Saved") || ansi.StringWidth(lines[0]) > w {
				t.Fatal(w, lines)
			}
		}
		if n, _, _ := m.listLayout(); n != top {
			t.Fatal("note shifted list")
		}
		old := m.brief.generation
		m.note("Saved again")
		m = update(m, tea.MouseMsg{Action: tea.MouseActionMotion})
		m = update(m, old)
		if m.errorMsg != "Saved again" {
			t.Fatal("old timer")
		}
		m = update(m, m.brief.generation)
		if n, _, _ := m.listLayout(); n != top || m.errorMsg != "" {
			t.Fatal("expiry", w, m.errorMsg)
		}
		m.textInput.SetValue("demo")
		m.note("Saved")
		if line := strip2(m.topLine()); !strings.Contains(line, "Saved") || !strings.HasSuffix(line, "(2/2)") {
			t.Fatal(line)
		}
		m = keyType(m, tea.KeyBackspace)
		if m.errorMsg != "" {
			t.Fatal("key")
		}
		m.note(strings.Repeat("word ", w))
		if len(m.errorLines(w)) < 2 {
			t.Fatal("long note")
		}
		m.errorMsg = strings.Repeat("error ", w)
		if len(m.errorLines(w)) < 2 {
			t.Fatal("error")
		}
	}
}

func TestBriefFocus(t *testing.T) {
	now := time.Now()
	m, _ := needsModel(t, &now)
	m = update(m, tea.BlurMsg{})
	m.note("Saved")
	m = update(m, tea.MouseMsg{Action: tea.MouseActionMotion})
	if !m.brief.started.IsZero() {
		t.Fatal("started while blurred")
	}
	now = now.Add(time.Hour)
	m = update(m, tea.FocusMsg{})
	gen := m.brief.generation
	now = now.Add(2 * time.Second)
	m = update(m, tea.BlurMsg{})
	now = now.Add(time.Hour)
	m = update(m, tea.FocusMsg{})
	m = update(m, gen)
	if m.brief.left != 3*time.Second || m.errorMsg != "Saved" {
		t.Fatal(m.brief)
	}
	m = update(m, m.brief.generation)
	if m.errorMsg != "" {
		t.Fatal("did not expire")
	}
}

func TestBriefBoards(t *testing.T) {
	for _, view := range []string{"^G", "^Y", "^O"} {
		t.Run(view, func(t *testing.T) {
			var m model
			switch view {
			case "^G":
				stubBoard(t, true)
				stubPage(t)
				stubFiles(t)
				m = openBoardKey(t, chatModel(t))
			case "^Y":
				at := time.Now()
				m, _ = openedNeeds(t, &at)
			case "^O":
				m = sessionPRsModel(t)
			}
			m.width = 190
			before := m.sideRows()
			var tabs []webTab
			if m.sessionScreen() {
				_, tabs = m.tabHeader(m.width)
			}
			if m.needs != nil {
				m.needs.note = "Saved"
			} else {
				m.prActNote = "Saved"
			}
			m.syncBrief(frameNow())
			if !strings.Contains(strip2(m.prScreenTitle()), "Saved") || m.sideRows() != before {
				t.Fatal(m.prScreenTitle(), m.prFootLines())
			}
			var snap webSnap
			m.webScreenSnap(&snap)
			if !strings.Contains(strip2(snap.top[0]), "Saved") {
				t.Fatal(snap.top)
			}
			for _, tab := range tabs {
				if m.tabAt(tab.Start) != tab.To {
					t.Fatal(tab)
				}
			}
			d := m.prList().layout(m.prListWidth())
			rows := m.screenRows()
			target := (m.screenCursor(rows) + 1) % len(rows)
			clicked := m.prScreenMouse(tea.MouseMsg{X: 3, Y: sideHead + sideRowOf(d.items, target) - m.prScr.top, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
			if clicked.screenSel() != rows[target].key {
				t.Fatal("click missed")
			}
			m = update(m, m.brief.generation)
			if m.sideRows() != before || strings.Contains(m.prScreenTitle(), "Saved") {
				t.Fatal("expiry", m.prScreenTitle(), m.prFootLines())
			}
			m.prActNote, m.prActBad = "Failed", true
			if !strings.Contains(strings.Join(m.prFootLines(), " "), "Failed") {
				t.Fatal("lost failure")
			}
		})
	}
}

func TestBriefTimerAndSearchHint(t *testing.T) {
	m := chatModel(t)
	m.width = 100
	m.chatFocus = false
	old := briefTick
	t.Cleanup(func() { briefTick = old })
	var waits []time.Duration
	briefTick = func(d time.Duration, g briefExpired) tea.Cmd {
		waits = append(waits, d)
		return func() tea.Msg { return g }
	}
	m.note("sending to demo…")
	now := time.Now()
	if m.syncBrief(now) != nil {
		t.Fatal("pending send expired")
	}
	m.note("Sent")
	timer := m.syncBrief(now)
	if timer == nil || m.syncBrief(now.Add(time.Second)) != nil || len(waits) != 1 || waits[0] != 5*time.Second {
		t.Fatal(waits)
	}
	m = update(m, timer())
	if m.errorMsg != "" {
		t.Fatal("did not clear")
	}
	m.textInput.SetValue("is:")
	m.note("Saved")
	if line := strip2(m.topLine()); !strings.Contains(line, "waiting") || !strings.Contains(line, "Saved") {
		t.Fatal(line)
	}
}

func TestBriefPreservesOutcomes(t *testing.T) {
	m := sessionPRsModel(t)
	m.width = 190
	u := m.prRow()
	m.prDone = map[string]prOutcome{u: {note: "Saved review"}, "other": {note: "Other review"}}
	m.prActNote = "Copied"
	m.syncBrief(frameNow())
	if !strings.Contains(strings.Join(m.prFootLines(), " "), "Saved review") {
		t.Fatal("hidden outcome")
	}
	m = update(m, m.brief.generation)
	if len(m.prDone) != 2 || m.prActNote != "" {
		t.Fatal(m.prDone, m.prActNote)
	}
}

func TestBriefDoesNotDisplaceSearchError(t *testing.T) {
	m := chatModel(t)
	m.chatFocus = false
	m.textInput.SetValue("(api|")
	for _, w := range []int{60, 100, 190} {
		m.width = w
		_, hint, _ := m.searchRowParts()
		m.note("Saved")
		rows := m.topRows(w)
		if !strings.Contains(hint, "Invalid") || !strings.Contains(rows[0], hint) || !strings.Contains(strings.Join(rows, " "), "Saved") {
			t.Fatal(w, rows)
		}
	}
}
