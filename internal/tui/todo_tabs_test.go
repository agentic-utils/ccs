package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/sessions"
)

func TestTodoStatusTabs(t *testing.T) {
	m := fullListModel(t)
	// The child contributes to the same open and blocked counts as its parent.
	setKid := m.lists.Sessions["kid"].List("todos")
	setKid.Items = append(setKid.Items, sessions.Item{ID: 2, Text: "child wait", BlockedBy: []sessions.Blocker{{ID: 1}}})
	m = openPop(m)
	if got := strip2(m.tabsTitle()); !strings.Contains(got, "todos 3  blocked 2  done 1  cancelled 1  ideas 0") {
		t.Fatalf("tabs %s", got)
	}
	m = listType(m, "sweep")
	m = pressKey(m, tea.KeyTab)
	if v := strip2(m.View()); len(m.linksShown()) != 2 || !strings.Contains(v, "dry weather") || !strings.Contains(v, "child wait") || !strings.Contains(v, "1 open on 1 session") {
		t.Fatalf("blocked: %s", v)
	}
	m = listType(m, "weather")
	if len(m.linksShown()) != 1 {
		t.Error("filter by reason")
	}
	m = pressKey(m, tea.KeyRight)
	if v := strip2(m.View()); len(m.linksShown()) != 1 || !strings.Contains(v, "rake_end") || !strings.Contains(v, "ticked") || strings.Contains(v, "finished") {
		t.Errorf("done: %s", v)
	}
	m = pressKey(m, tea.KeyRight)
	if v := strip2(m.View()); len(m.linksShown()) != 1 || !strings.Contains(v, "no time") {
		t.Errorf("cancelled: %s", v)
	}
	for _, filter := range []string{"", "weather", "sweep"} {
		m = pressKey(m, tea.KeyShiftTab)
		if m.linksInput.Value() != filter || m.listPop.owner.List != "todos" {
			t.Fatalf("return to %s: filter %q", m.linksTab, m.linksInput.Value())
		}
	}
}

func TestTodoHistoryLongList(t *testing.T) {
	m := fullListModel(t)
	l := m.lists.Sessions["boss"].List("todos")
	for i := 6; i <= 350; i++ {
		it := sessions.Item{ID: i, Text: fmt.Sprintf("task %d", i)}
		if i > 75 {
			it.Done = time.Now().Add(time.Duration(i) * time.Minute)
			it.Notes = fmt.Sprintf("explanation %d", i)
		}
		l.Items = append(l.Items, it)
	}
	m.width, m.height = 80, 24
	m = openPop(m)
	m = pressKey(pressKey(m, tea.KeyRight), tea.KeyRight)
	if len(m.linksShown()) != 276 || !strings.Contains(strip2(m.View()), "explanation 350") {
		t.Fatalf("direct recent history: %q", strip2(m.tabsTitle()))
	}
	m = listType(m, "explanation 177")
	if len(m.linksShown()) != 1 || !strings.Contains(strip2(m.View()), "task 177") {
		t.Fatal("cannot search old notes")
	}
	m = pressKey(m, tea.KeyEsc)
	m = pressKey(pressKey(m, tea.KeyDown), tea.KeyDown)
	if row := m.linksView(); row.shown[row.cur].item.item.ID != 349 {
		t.Fatalf("position %d", row.cur)
	}
	m = pressKey(pressKey(m, tea.KeyLeft), tea.KeyRight)
	if row := m.linksView(); row.shown[row.cur].item.item.ID != 349 {
		t.Fatal("lost position")
	}
}

func TestTodoStatusMouseAndBrowser(t *testing.T) {
	m := openPop(fullListModel(t))
	for _, w := range []int{40, 80, 190} {
		m.width, m.height = w, 24
		for _, id := range []string{"list:todos", "list:todos:blocked", "list:todos:done", "list:todos:cancelled", "list:ideas"} {
			if !slices.Contains(m.popTabs(), id) {
				t.Fatalf("no %s", id)
			}
			m.switchTab(id)
			snap := m.webSnapshot(webSnapReq{force: true, topCols: w, rows: 24})
			hit := false
			for _, tab := range snap.tabs {
				if tab.Start < 0 || tab.End > w || tab.From != id || m.tabAt(tab.Start) != tab.To || m.tabAt(tab.End-1) != tab.To {
					t.Fatalf("width %d hit %+v", w, tab)
				}
				if tab.To == id {
					hit = true
				}
			}
			if !hit || ansi.StringWidth(m.tabRow(w, linksLayout{})) > w {
				t.Fatalf("width %d active tab %s missing from %q", w, id, strip2(m.tabsTitle()))
			}
		}
	}
	m.switchTab("list:todos")
	m = update(m, webSelectMsg{id: m.linksTab, tab: "list:todos:done"})
	if m.linksTab != "list:todos:done" {
		t.Fatal("browser missed done")
	}
	col := strings.Index(strip2(m.tabsTitle()), "blocked")
	m = update(m, tea.MouseMsg{X: col, Y: 0, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	if m.linksTab != "list:todos:blocked" {
		t.Fatal("mouse missed blocked")
	}
}

func TestTodoFilterKeepsSelectedTask(t *testing.T) {
	m := openPop(fullListModel(t))
	m = listType(m, "water")
	m = pressKey(m, tea.KeyDown)
	m = pressKey(m, tea.KeyEsc)
	if row := m.linksView(); row.shown[row.cur].from != "kid" || !m.linksNavigating {
		t.Error("lost child's task on clearing filter")
	}
}

func TestTodoBrowserTabFocus(t *testing.T) {
	m := openPop(fullListModel(t))
	m.switchTab(tabListPrefix + doneKey)
	seen := m.webListFocus()
	m.switchTab(tabListPrefix + blockedKey)
	if m.webListMatches(webKeyMsg{key: tea.KeyMsg{Type: tea.KeyEnter}, focus: seen}) {
		t.Error("Enter on Done could open a blocked task")
	}
}

func TestTodoHistoryRefresh(t *testing.T) {
	for _, away := range []bool{true, false} {
		m := fullListModel(t)
		actor := sessions.ListActor{Name: "boss"}
		owner := sessions.ListOwner{Name: "boss", ID: "o"}
		finish := func(id int) {
			t.Helper()
			if _, err := sessions.TickItem(actor, owner, id, false, time.Now()); err != nil {
				t.Fatal(err)
			}
			m.listsLoaded = false
			m.reloadLists()
		}
		finish(1)
		m = openPop(m)
		m.switchTab(tabListPrefix + doneKey)
		m = pressKey(pressKey(m, tea.KeyDown), tea.KeyDown)
		current := func() int { l := m.linksView(); return l.shown[l.cur].item.item.ID }
		if current() != 4 {
			t.Fatal("not on the older task")
		}
		if away {
			m = pressKey(m, tea.KeyLeft)
		}
		finish(2)
		if away {
			m = pressKey(m, tea.KeyRight)
		}
		if current() != 4 {
			t.Errorf("away %t moved reading to #%d", away, current())
		}
		m.switchTab(tabListPrefix + blockedKey)
		finish(3)
		if len(m.linksShown()) != 0 || !strings.Contains(strip2(m.tabsTitle()), "blocked 0") {
			t.Fatal("empty tab disappeared under the cursor")
		}
		m = pressKey(m, tea.KeyRight)
		if m.linksTab != tabListPrefix+doneKey || len(m.linksShown()) != 4 || strings.Contains(strip2(m.tabsTitle()), "blocked 0") {
			t.Fatal("bad status after refresh")
		}
	}
}

func TestTodoStatusAndCustomList(t *testing.T) {
	m := fullListModel(t)
	addAs(t, "boss", "done", "separate named list", "", "")
	m.listsLoaded = false
	m = openPop(m)
	m.switchTab("list:done")
	if l := m.linksShown(); len(l) != 1 || l[0].item.item.Text != "separate named list" || m.tabLabel(m.linksTab) != "list done 1" {
		t.Fatal("lost independent list")
	}
	m.switchTab(tabListPrefix + doneKey)
	if l := m.linksShown(); len(l) != 1 || l[0].item.item.ID != 4 || m.listPop.owner.List != "todos" {
		t.Fatal("wrong completed items")
	}
}
