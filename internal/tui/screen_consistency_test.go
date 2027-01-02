package tui

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/decisions"
	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/usage"
)

func TestScreenConsistency(t *testing.T) {
	t.Run("popup", func(t *testing.T) {
		m := openPop(fullListModel(t))
		m.width = 190
		if strings.Contains(strip2(m.tabsTitle()), "? help") {
			t.Error("filter advertises help")
		}
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlX})
		if !m.popChord {
			t.Fatal("missing prefix")
		}
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlC})
		if m.quitting || m.popChord {
			t.Error("popup interrupt did not cancel")
		}
	})
	t.Run("permission", func(t *testing.T) {
		m, _, _ := permPane(t, bashPrompt())
		m, _ = key(m, runes("?"))
		s := fmt.Sprint(m.shortcuts())
		if !m.helpOpen || !strings.Contains(s, "yes or no at once") || strings.Contains(s, "search: words") {
			t.Error("wrong permission help")
		}
	})
	t.Run("failure", func(t *testing.T) {
		m := listModel(t)
		m.applyPRReview(prReviewDoneMsg{post: github.ReviewPost{Kind: github.ReviewComment, URL: boardReady, Body: "draft"}, err: errors.New("refused")})
		if !strings.Contains(m.errorMsg, "#11") || !strings.Contains(m.errorMsg, "^G") {
			t.Errorf("missing recovery: %q", m.errorMsg)
		}
	})
	t.Run("needs", func(t *testing.T) {
		at := time.Now()
		m, _ := openedNeeds(t, &at)
		m, _ = key(m, runes("/"))
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlX})
		if !strings.Contains(strip2(m.View()), "mark all ready") {
			t.Error("missing ready action")
		}
		m.chordX = false
		if why := m.goToDecision(decisions.Decision{SessionID: "busy"}); why != "" || m.needs != nil {
			t.Errorf("decision left needs open: %s", why)
		}
	})
	t.Run("tabs", func(t *testing.T) {
		m := sessionPRsModel(t)
		m.width = 190
		if !strings.Contains(strip2(m.tabsTitle()), "? help") {
			t.Fatal("no help label")
		}
		m = m.handleMouse(tea.MouseMsg{X: 188, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
		if !m.helpOpen || strings.Contains(fmt.Sprint(m.shortcuts()), "close the PR screen") {
			t.Error("wrong tab help")
		}
		m.prs[boardReady] = github.PRInfo{State: "CLOSED"}
		for _, row := range m.sessionRows() {
			if row.url == boardReady && row.section != "done" {
				t.Error("closed PR still ready")
			}
		}
	})
	t.Run("approval", func(t *testing.T) {
		stubBoard(t, false)
		stubPage(t)
		for _, w := range []int{100, 190} {
			m := openBoardKey(t, listModel(t))
			m.width, m.height = w, 54
			m, _ = key(m, runes("a"))
			m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Paste: true, Runes: []rune(strings.Repeat("words ", 100) + "END")})
			m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
			snap := m.webSnapshot(webSnapReq{force: true, topCols: w, rows: 54, listCols: m.prListWidth(), paneCols: m.prPaneWidth()})
			var page []string
			for _, part := range snap.screen.parts {
				page = append(page, part.view(m.prPaneWidth())...)
			}
			if !strings.Contains(strip2(strings.Join(page, "\n")), "END") {
				t.Errorf("%d: browser hid note", w)
			}
			if !strings.Contains(strip2(m.View()), "END") {
				t.Errorf("%d: hidden note", w)
			}
			m.prScr.review.post.Body = strings.Repeat("more words ", 1000)
			if v := strip2(m.View()); !strings.Contains(v, "lines hidden") || !strings.Contains(v, "n back to the note") {
				t.Errorf("%d: overflow or answer keys hidden", w)
			}
		}
	})
	t.Run("guide", func(t *testing.T) {
		b, err := os.ReadFile("../../docs/usage.md")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), fmt.Sprintf("The right pane has %d tabs", len(prViews))) {
			t.Error("guide does not match PR view count")
		}
		for _, bad := range []string{"stops at `Ctrl+O`", "Ctrl+X Esc` interrupts", "tab needs you", "held question's menu clears", "thread in the conversation, description", "`Tab` for its diff", "auto-focus, auto-update) sit"} {
			if strings.Contains(string(b), bad) {
				t.Error(bad)
			}
		}
	})
}

func TestScreenConsistencyUsage(t *testing.T) {
	at := time.Now()
	m, _ := openedNeeds(t, &at)
	o := mcp.UsageOpts{Now: at}
	var row usage.Row
	row.Session, row.At, row.Cost, row.Turns = "busy", at.Unix(), 1, 1
	o.Record.Rows = []usage.Row{row}
	m.usage.open = true
	m.applyUsage(usageMsg{report: mcp.BuildUsage(o)})
	n, _ := m.usageKey("enter")
	m = n.(model)
	if m.needs != nil || m.selectedSession() != "busy" {
		t.Errorf("needs open %v selected %s", m.needs != nil, m.selectedSession())
	}
}

func TestScreenConsistencyPins(t *testing.T) {
	m := chatModel(t)
	m.marks = &sessionMarks{Pinned: []string{"idle", "live"}}
	m.stayOn("live")
	m.chatFocus = true
	if strings.Contains(fmt.Sprint(m.shortcuts()), "Alt+↑↓") {
		t.Error("pin shortcut while typing")
	}
}

func TestScreenConsistencyCLI(t *testing.T) {
	s := helpText("")
	for _, want := range []string{"merge immediately", "held question keeps", "press Tab twice"} {
		if !strings.Contains(s, want) {
			t.Error(want)
		}
	}
}
