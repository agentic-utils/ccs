package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/cursor"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
)

// hubModel is listModel's boss with a PR, an idea and a link in its
// preview, so ^O has a PRs, todos, ideas and links tab.
func hubModel(t *testing.T) model {
	t.Helper()
	m := listModel(t)
	pr := "https://github.com/o/r/pull/7"
	m.prs[pr] = github.PRInfo{State: "OPEN", MergeState: "CLEAN", Head: "abc123", Title: "made-up change"}
	for _, list := range [][]listItem{m.items, m.filtered} {
		for i := range list {
			if list[i].conv.SessionID == "o" {
				list[i].conv.PRs = []string{pr}
				list[i].conv.Messages[0].Text = "see [the notes](https://example.com/notes)"
			}
		}
	}
	sessions.AddItem(sessions.ListActor{Name: "boss"}, sessions.ListOwner{Name: "boss", ID: "o", List: "ideas"}, "an idea", "", "", time.Now())
	m.listsLoaded = false
	m.reloadLists()
	return m
}

func TestPopupTabs(t *testing.T) {
	m := hubModel(t)
	m = openPop(m)
	if got := m.popTabs(); strings.Join(got, ",") != "prs,list:todos,list:ideas,links" {
		t.Fatalf("tabs %v: PRs, todos always, ideas, links; no artifacts tab with none", got)
	}
	v := strip2(m.View())
	if m.linksTab != tabPRs || !strings.Contains(v, "PRs 1  todos 0  ideas 1  links 1") || !strings.Contains(v, "made-up change") {
		t.Fatalf("the first ^O opens on PRs, the tab row naming each tab and its count:\n%s", v)
	}
	if len(m.links) != 1 || m.links[0].url != "https://github.com/o/r/pull/7" {
		t.Errorf("the PRs tab lists only the PRs: %+v", m.links)
	}

	// Typing filters the PRs tab; ←/→ edit the filter while it has text.
	m = listType(listType(m, "/"), "zz")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyLeft})
	if m.linksTab != tabPRs || m.prScr.filter.Position() != 1 {
		t.Fatalf("← moves in a filter with text, not between tabs: %q at %d", m.linksTab, m.prScr.filter.Position())
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyTab})
	if m.linksTab != "list:todos" || m.listPop.owner.List != "todos" {
		t.Fatalf("out of the filter, Tab goes to todos: %q", m.linksTab)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRight})
	if m.linksTab != "list:ideas" || !strings.Contains(strip2(m.View()), "an idea") {
		t.Fatalf("→ on a list goes to the next tab: %q", m.linksTab)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRight})
	if v := strip2(m.View()); m.linksTab != tabLinks || !strings.Contains(v, "› the notes example.com/notes") {
		t.Fatalf("then links, the preview's:\n%s", v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRight})
	if m.linksTab != tabPRs || m.prScr.filter.Value() != "zz" {
		t.Errorf("→ on an empty filter wraps to PRs, its own filter kept: %q %q", m.linksTab, m.linksInput.Value())
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyShiftTab})
	if m.linksTab != tabLinks || m.linksInput.Value() != "" {
		t.Errorf("Shift+Tab back to links, whose filter is empty: %q %q", m.linksTab, m.linksInput.Value())
	}

	// A click on a tab shows it.
	x, y := -1, -1
	for row, l := range strings.Split(strip2(m.View()), "\n") {
		if i := strings.Index(l, "ideas 1"); i >= 0 {
			x, y = ansi.StringWidth(l[:i]), row
		}
	}
	res, _ := m.Update(tea.MouseMsg{X: x + 1, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if m = res.(model); m.linksTab != "list:ideas" || !m.linksOpen {
		t.Fatalf("a click on a tab shows it: %q", m.linksTab)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlO})
	if m.linksOpen || m.listPop != nil {
		t.Fatal("^O closes it")
	}
	m = openPop(m)
	if m.linksTab != "list:ideas" {
		t.Errorf("^O opens again on the tab last used: %q", m.linksTab)
	}
}

// The popup draws nothing that changes while idle: two frames with no
// message between are the same.
func TestPopupIdleFrameStill(t *testing.T) {
	m := openPop(hubModel(t))
	if a, b := m.View(), m.View(); a != b {
		t.Error("the popup's frame changed with nothing happening")
	}
}

func TestFilterCaretDuringNavigation(t *testing.T) {
	for _, tab := range []string{tabPRs, "list:todos", "board"} {
		t.Run(tab, func(t *testing.T) {
			board := tab == "board"
			var m model
			if board {
				stubBoard(t, false)
				stubPage(t)
				m = listType(openBoardKey(t, listModel(t)), "/")
			} else {
				m = hubModel(t)
				addAs(t, "boss", "", "acorn", "", "")
				m = openPop(m)
				m.switchTab(tab)
				if tab == tabPRs {
					m = listType(m, "/")
				}
			}
			navigating := func() bool {
				if board || tab == tabPRs {
					return m.prScr.filtering && m.prScr.navigating
				}
				return m.linksNavigating
			}
			for i, want := range []string{"a", "ac"} {
				if i == 0 {
					m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
				} else {
					next, _ := m.Update(tea.MouseMsg{X: 2, Y: 6, Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress})
					m = next.(model)
				}
				next, _ := m.Update(cursor.BlinkMsg{})
				m = next.(model)
				if !navigating() {
					t.Fatal("caret visible after row movement and blink")
				}
				m = listType(m, want[i:])
				if in := m.keyboardBox(); navigating() || in == nil || in.Value() != want {
					t.Fatalf("expected active filter with %q", want)
				}
			}
		})
	}
}

func TestFilterReturn(t *testing.T) {
	for _, tab := range []string{tabPRs, "list:todos", "board"} {
		t.Run(tab, func(t *testing.T) {
			var m model
			query := "made"
			if tab == "board" {
				stubBoard(t, false)
				stubPage(t)
				m = listType(openBoardKey(t, listModel(t)), "/")
				query = "boss"
			} else {
				m = hubModel(t)
				addAs(t, "boss", "", "made here", "", "")
				addAs(t, "boss", "", "another item", "", "")
				m = openPop(m)
				m.switchTab(tab)
				if tab == tabPRs {
					m = listType(m, "/")
				}
			}
			check := func(k tea.KeyType, want int, value string) {
				t.Helper()
				m, _ = key(m, tea.KeyMsg{Type: k})
				next, _ := m.Update(cursor.BlinkMsg{})
				m = next.(model)
				active, row := m.linksNavigating, m.linksCursor
				if tab == "board" || tab == tabPRs {
					active, row = m.prScr.navigating, m.screenCursor(m.screenRows())
				}
				if active != (want >= 0) || active && row != want || m.keyboardBox().Value() != value || m.keyboardBox().Position() != len(value) {
					t.Fatalf("%v: browsing %v row %d filter %q, want row %d filter %q", k, active, row, m.keyboardBox().Value(), want, value)
				}
			}
			if tab != tabPRs {
				check(tea.KeyDown, 0, "")
				check(tea.KeyDown, 1, "")
				check(tea.KeyUp, 0, "")
				check(tea.KeyUp, -1, "")
			}
			m = listType(m, query)
			check(tea.KeyDown, 0, query)
			check(tea.KeyUp, -1, query)
			m = listType(m, "zzzz")
			check(tea.KeyDown, -1, query+"zzzz")
			check(tea.KeyUp, -1, query+"zzzz")
		})
	}
}
