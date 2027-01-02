package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func TestOneLineSearch(t *testing.T) {
	for _, w := range []int{60, 100, 190} {
		m := chatModel(t)
		m.width = w
		m.chatFocus = false
		check := func(want string) {
			t.Helper()
			top, _, preview := m.listLayout()
			for _, rows := range [][]string{m.topRows(w), m.borrowBandLines(w), m.webSnapshot(webSnapReq{force: true, topCols: w}).top} {
				if top != 2 || preview != top || len(rows) != 1 || !strings.Contains(strip2(rows[0]), want) || ansi.StringWidth(rows[0]) > w {
					t.Fatalf("%d: top %d preview %d rows %q", w, top, preview, rows)
				}
			}
		}
		check("sessions 2")
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("h")})
		check("> h")
		m.chatFocus = true
		check("> h")
		click := func(y int) {
			m = m.handleMouse(tea.MouseMsg{Button: tea.MouseButtonLeft, Action: tea.MouseActionPress, X: 3, Y: y})
		}
		click(0)
		if m.chatFocus {
			t.Fatal("search click")
		}
		m = keyType(m, tea.KeyBackspace)
		check("sessions 2")
		m.cursor = 1
		click(2)
		if m.cursor != 0 {
			t.Fatal("first row click")
		}
	}
}

func TestOneLineUsage(t *testing.T) {
	m := chatModel(t)
	c := transcript.Conversation{Owner: transcript.Owner{Account: "a", Org: "org"}}
	m.allowanceKey = "a/org"
	end := time.Now().Add(time.Hour).Format(time.RFC3339)
	m.allowance = []allowanceLimit{{"weekly_all", 42, end}, {"session", 13, end}}
	m.headerCollapsed = false
	details := func() string { return strip2(strings.Join(m.previewHeader(c, ""), "\n")) }
	if s := details(); !strings.Contains(s, "Usage:") || !strings.Contains(s, "week 42% ends") || !strings.Contains(s, "5h 13% ends") {
		t.Fatal(s)
	}
	m.allowanceErr = errAllowanceLogin
	if !strings.Contains(details(), "open Claude") {
		t.Fatal(details())
	}
	m.allowanceErr = nil
	for _, k := range []string{"", "a/other", "other/org"} {
		m.allowanceKey = k
		if strings.Contains(details(), "Usage:") {
			t.Fatal(k)
		}
	}
	m.allowanceKey = "a/org"
	c.Kind = transcript.KindAgy
	if strings.Contains(details(), "Usage:") {
		t.Fatal("agy")
	}
}

func TestOneLineWebClick(t *testing.T) {
	m := chatModel(t)
	m.chatFocus = true
	m.textInput.SetValue("is:")
	m.chatInput.SetValue("draft")
	click := webKeyMsg{after: "top", focus: m.webListFocus(), key: tea.KeyMsg{Type: tea.KeyEsc}}
	n, _ := m.Update(click)
	got := n.(model)
	if got.chatFocus || got.textInput.Value() != "is:" || got.chatInput.Value() != "draft" {
		t.Fatal("title click lost focus or text")
	}
	click.key = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("?")}
	n, _ = got.Update(click)
	if n.(model).helpOpen {
		t.Fatal("accepted a stale title click")
	}
}

func TestOneLineFilteredCount(t *testing.T) {
	m := chatModel(t)
	m.filtered = m.filtered[:1]
	for _, w := range []int{60, 100, 190} {
		m.width = w
		title := strip2(m.topLine())
		if !strings.HasPrefix(title, "ccs · ") || !strings.Contains(title, "sessions 1") || !strings.HasSuffix(title, "? help") || ansi.StringWidth(title) != w {
			t.Errorf("%d: %q", w, title)
		}
		m.textInput.SetValue("hello")
		line := strip2(m.topLine())
		if !strings.HasPrefix(line, "> hello") || !strings.HasSuffix(line, "(1/2)") || ansi.StringWidth(line) != w {
			t.Errorf("%d: %q", w, line)
		}
		m.textInput.SetValue("")
	}
}

func TestOneLineWideHintsKeepRule(t *testing.T) {
	for _, w := range []int{190, 260} {
		m := chatModel(t)
		m.width = w
		rule := strings.Split(strip2(m.View()), "\n")[1]
		for _, k := range []tea.KeyType{tea.KeyCtrlT, tea.KeyCtrlX, tea.KeyCtrlW} {
			c := m
			if k == tea.KeyCtrlW {
				c.resizing = true
			} else {
				c = keyType(m, k)
			}
			lines := strings.Split(strip2(c.View()), "\n")
			if lines[1] != rule || len(c.borrowBandLines(w)) != 1 || len(c.webSnapshot(webSnapReq{force: true, topCols: w}).top) != 1 {
				t.Errorf("%v at %d: second line %q", k, w, lines[1])
			}
		}
	}
}

func TestOneLineVersionAcrossViews(t *testing.T) {
	defer func(v string) { state.Version = v }(state.Version)
	state.Version = "0.376.2"
	for _, view := range []string{"main", "^G", "^Y", "^O"} {
		t.Run(view, func(t *testing.T) {
			var m model
			switch view {
			case "main":
				m = chatModel(t)
			case "^G":
				stubBoard(t, true)
				stubPage(t)
				stubFiles(t)
				m = openBoardKey(t, chatModel(t))
			case "^Y":
				at := time.Now()
				m = needsOnPR(t, &at)
			case "^O":
				m = sessionPRsModel(t)
			}
			for _, w := range []int{60, 100, 190} {
				m.width = w
				snap := m.webSnapshot(webSnapReq{force: true, topCols: w, rows: 24, listCols: 24, paneCols: w - 25})
				if view == "^O" {
					if len(snap.tabs) == 0 || snap.tabs[0].Start != ansi.StringWidth("ccs · "+state.Version+" · ") || m.tabAt(0) != "" {
						t.Fatal(w, snap.tabs)
					}
					for _, tab := range snap.tabs {
						if m.tabAt(tab.Start) != tab.To || m.tabAt(tab.End-1) != tab.To {
							t.Fatal(w, tab)
						}
					}
				}
				for _, line := range []string{strings.Split(m.View(), "\n")[0], snap.top[0]} {
					s := strip2(line)
					want := "ccs · " + state.Version + " · "
					if view == "^Y" && w == 60 {
						want = "needs you 2 waiting · 2 asked"
					}
					if !strings.HasPrefix(s, want) || strings.Contains(s, "coding cli sessions") || ansi.StringWidth(s) > w {
						t.Errorf("%d: %q", w, s)
					}
				}
			}
		})
	}
}

func TestTitlePrefixGivesWayToContent(t *testing.T) {
	for _, tc := range []struct {
		room int
		want string
	}{{40, "ccs · " + state.Version + " · "}, {6, "ccs · "}, {5, ""}} {
		if got := strip2(titlePrefix(tc.room)); got != tc.want {
			t.Errorf("%d: %q", tc.room, got)
		}
	}
}
