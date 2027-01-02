package tui

import (
	"fmt"
	"os"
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
	if v := strip2(m.View()); len(m.linksShown()) != 2 || !strings.Contains(v, "dry weather") || !strings.Contains(v, "child wait") || !strings.Contains(v, "1 blocked on 1 session") {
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
	for _, w := range []int{40, 60, 80, 100, 190} {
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

func TestBlockedTabShowsEveryNote(t *testing.T) {
	for _, width := range []int{42, 80, 190} {
		m := fullListModel(t)
		m.width, m.height = width, 64
		mine := m.lists.Sessions["boss"].List(todosKey)
		for i := range mine.Items {
			if mine.Items[i].ID == 3 {
				mine.Items[i].Notes = "First check\nWait for forecast_end"
			}
			if mine.Items[i].ID == 2 {
				mine.Items[i].Notes = "ordinary_note"
			}
		}
		kid := m.lists.Sessions["kid"].List(todosKey)
		kid.Items = append(kid.Items, sessions.Item{ID: 2, Text: "Mend the gate", Notes: "Check hinges and fasteners before the delivery_end", BlockedBy: []sessions.Blocker{{Text: "parts needed", At: time.Now()}}, Assignee: "helper", Link: "https://example.org/parts"})
		m = openPop(m)
		m.switchTab(tabListPrefix + blockedKey)
		for cursor := 0; cursor < 2; cursor++ {
			l := m.linksView()
			if len(l.shown) != 2 || l.cur != cursor {
				t.Fatalf("got %d rows, choice %d, wanted %d", len(l.shown), l.cur, cursor)
			}
			body := strip2(m.View())
			web := m.webSnapshot(webSnapReq{force: true, topCols: width, listCols: width / 3, paneCols: width - width/3 - 2, rows: m.height})
			modal := strip2(strings.Join(web.modal, "\n"))
			for _, wanted := range []string{"dry weather", "forecast_end", "Mend the gate", "parts needed", "delivery_end", "@helper"} {
				if !strings.Contains(body, wanted) || !strings.Contains(modal, wanted) {
					t.Errorf("width %d, cursor %d: terminal and browser should both show %q", width, cursor, wanted)
				}
			}
			if strings.Contains(body, notesMark) || l.linkLine[1] < 0 {
				t.Errorf("collapsed notes or missing link at %d", width)
			}
			m.moveLinks(1)
		}
		m = listType(m, "delivery_end")
		if rows := m.linksShown(); len(rows) != 1 || rows[0].from != "kid" || !strings.Contains(strip2(m.View()), "delivery_end") {
			t.Error("filter should reveal the child's matching note")
		}
		m.switchTab(tabListPrefix + todosKey)
		if strings.Contains(strip2(m.View()), "ordinary_note") {
			t.Error("regular tasks should still show their notes on selection")
		}
	}
}

func TestBlockedNotesPageWithinTask(t *testing.T) {
	m := fullListModel(t)
	m.width, m.height = 48, 16
	mine := m.lists.Sessions["boss"].List(todosKey)
	for i := range mine.Items {
		if mine.Items[i].ID == 3 {
			mine.Items[i].Notes = strings.Repeat("keep reading ", 80) + "last_note"
		}
	}
	m = openPop(m)
	m.switchTab(tabListPrefix + blockedKey)
	for range 30 {
		if strings.Contains(strip2(m.View()), "last_note") {
			return
		}
		m = pressKey(m, tea.KeyPgDown)
	}
	t.Fatal("could not reach the last line of notes")
}

func TestTodoTabsIncludePriorNames(t *testing.T) {
	m := fullListModel(t)
	conv := m.filtered[m.cursor].conv
	now := time.Now().UTC()
	old := func(id int, text string) sessions.Item {
		return sessions.Item{ID: id, Text: text, Link: "https://example.org/" + text, Created: now}
	}
	earlier := old(3, "earlier")
	earlier.BlockedBy = []sessions.Blocker{{Text: "waiting on a spare part", At: now}}
	ended := old(4, "finished")
	ended.Done = now.Add(time.Minute)
	m.lists.Sessions["previous"] = &sessions.SessionLists{OwnerID: conv.SessionID, Lists: map[string]*sessions.List{
		"todos": {Items: []sessions.Item{earlier, ended}}, "oldideas": {Items: []sessions.Item{old(1, "consider")}},
	}}
	list := m.lists.Sessions["boss"].List(todosKey)
	for i := range list.Items {
		if list.Items[i].ID == 3 {
			list.Items[i].Created = now
		}
	}
	m.resetListTabs()
	if got := m.todoOpenCount(conv); got != 4 {
		t.Errorf("preview count %d, want 4", got)
	}
	m = openPop(m)
	if !slices.Contains(m.listNames(), "oldideas") {
		t.Error("lost the other list")
	}
	m.switchTab(tabListPrefix + blockedKey)
	if m.listTabCount(blockedKey) != 2 || len(m.linksShown()) != 2 || !strings.Contains(strip2(m.View()), "previous") {
		t.Fatalf("missing renamed blocker: %s", strip2(m.View()))
	}
	m = listType(m, "earlier")
	m = pressKey(m, tea.KeyDown)
	m = pressKey(m, tea.KeyEsc)
	check := func() {
		l := m.linksView()
		if len(l.shown) != 2 || l.shown[l.cur].url != earlier.Link {
			t.Fatal("same number under a different name stole the selection")
		}
	}
	check()
	m.switchTab(tabListPrefix + doneKey)
	if rows := m.linksShown(); len(rows) != 2 || rows[0].url != ended.Link {
		t.Fatalf("older list missing or out of order: %v", rows)
	}
	m.switchTab(tabListPrefix + blockedKey)
	check()
}

func TestListDoesNotShowAnotherActiveOwnersTasks(t *testing.T) {
	m := fullListModel(t)
	conv := m.filtered[m.cursor].conv
	m.lists.Sessions["boss"].OwnerID = "old"
	m.treeNames = map[string]string{"old": "boss-renamed", conv.SessionID: "boss"}
	m.resetListTabs()
	if got := m.todoOpenCount(conv); got != 0 {
		t.Fatalf("name reuse claimed %d tasks", got)
	}
	m = openPop(m)
	m.switchTab(tabListPrefix + blockedKey)
	if len(m.linksShown()) != 0 {
		t.Fatal("other owner's blocker visible")
	}
}

func TestTodoTabKeepsChildAliasThroughFilter(t *testing.T) {
	m := fullListModel(t)
	now := time.Now()
	item := func(key string) *sessions.SessionLists {
		return &sessions.SessionLists{OwnerID: "k", Lists: map[string]*sessions.List{"todos": {Items: []sessions.Item{{ID: 1, Text: key, Created: now, Link: "https://example.org/" + key}}}}}
	}
	m.lists.Sessions["kid"] = item("current")
	m.lists.Sessions["older"] = item("earlier")
	m.treeNames = map[string]string{"k": "kid"}
	r := m.launchRecs.Parents["kid"]
	r.ChildID = "k"
	m.launchRecs.Parents["kid"] = r
	m.resetListTabs()
	m = openPop(m)
	m.switchTab(tabListPrefix + todosKey)
	if got := len(m.linksShown()); got != 4 {
		t.Fatalf("expected two own and two child tasks, got %d", got)
	}
	m = listType(m, "earlier")
	m = pressKey(m, tea.KeyDown)
	m = pressKey(m, tea.KeyEsc)
	if l := m.linksView(); l.shown[l.cur].url != "https://example.org/earlier" {
		t.Fatal("child link replaced by same number under another name")
	}
}

func TestBrowserPagesBlockedTaskAtBrowserHeight(t *testing.T) {
	m := fullListModel(t)
	m.width, m.height = 160, 60
	mine := m.lists.Sessions["boss"].List(todosKey)
	for i := range mine.Items {
		if mine.Items[i].ID == 3 {
			mine.Items[i].Notes = strings.Repeat("keep reading ", 80) + "last_note"
		}
	}
	m = openPop(m)
	m.switchTab(tabListPrefix + blockedKey)
	for i := 0; i < 30; i++ {
		frame := m.webSnapshot(webSnapReq{force: true, topCols: 48, listCols: 16, paneCols: 30, rows: 16})
		if strings.Contains(strip2(strings.Join(frame.modal, "\n")), "last_note") {
			if i == 0 {
				t.Fatal("fixture has no overflow")
			}
			return
		}
		m = update(m, webKeyMsg{key: tea.KeyMsg{Type: tea.KeyPgDown}, focus: frame.focus, size: webSize{width: 48, rows: 16, list: 16, pane: 30}})
		if m.width != 160 || m.height != 60 {
			t.Fatal("browser resized terminal")
		}
	}
	t.Fatal("last line of blocked note unreachable in the browser")
}

func TestBrowserUsesDisplayedTaskLink(t *testing.T) {
	for _, change := range []string{"selection", "address"} {
		t.Run(change, func(t *testing.T) {
			m := openPop(fullListModel(t))
			m.switchTab(tabListPrefix + todosKey)
			m.moveLinks(1)
			if m.linksShown()[m.linksCursor].url != "https://example.com/sweep" {
				t.Fatal("need original link")
			}
			before := m.webListFocus()
			if change == "selection" {
				m.moveLinks(1)
			} else {
				setItem(t, "todos", 2, func(it *sessions.Item) { it.Link = "https://example.org/changed" })
				m.listsLoaded = false
				m.reloadLists()
			}
			if dest := m.linksShown()[m.linksCursor].url; dest == "" || dest == "https://example.com/sweep" {
				t.Fatalf("need changed link, got %s", dest)
			}
			accepted := make(chan bool, 1)
			_, cmd := m.Update(webKeyMsg{key: tea.KeyMsg{Type: tea.KeyEnter}, focus: before, done: accepted})
			if <-accepted || cmd != nil {
				t.Fatal("opened a different link with a stale Enter")
			}
			if !m.webListMatches(webKeyMsg{key: tea.KeyMsg{Type: tea.KeyEnter}, focus: m.webListFocus()}) {
				t.Fatal("fresh Enter rejected")
			}
		})
	}
}

func TestBrowserCanTypeThroughTaskFilterChange(t *testing.T) {
	m := openPop(fullListModel(t))
	m.switchTab(tabListPrefix + todosKey)
	before := m.webListFocus()
	for _, r := range "water" {
		m = update(m, webKeyMsg{key: tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}, focus: before})
	}
	if m.linksInput.Value() != "water" || len(m.linksShown()) != 1 {
		t.Fatalf("lost filter %q", m.linksInput.Value())
	}
	if m.webListMatches(webKeyMsg{key: tea.KeyMsg{Type: tea.KeyEnter}, focus: before}) {
		t.Fatal("stale Enter after filtering")
	}
}

func TestListReusedNameWhenCodexFilesHaveNoName(t *testing.T) {
	m := fullListModel(t)
	c := m.filtered[m.cursor].conv
	m.lists.Sessions["boss"].OwnerID = "renamed"
	m.lastScan = map[string]sessions.LiveSession{"renamed": {Codex: true}, c.SessionID: {Stat: sessions.SessionStat{Name: "boss"}}}
	m.noteRunningNames()
	if got := m.todoOpenCount(c); got != 0 {
		t.Fatalf("reused name saw %d other tasks", got)
	}
	delete(m.lastScan, "renamed")
	m.noteRunningNames()
	if m.todoOpenCount(c) == 0 {
		t.Fatal("same name restart lost tasks")
	}
}

func TestTodoInProgress(t *testing.T) {
	for _, w := range []int{40, 80, 190} {
		m := fullListModel(t)
		m.width, m.height = w, 36
		// The child and parent have independent ids. Assignment alone doesn't start anything.
		const active = "list:todos:in-progress"
		mine := m.lists.Sessions["boss"].List(todosKey)
		mine.Items[1].InProgress = true
		mine.Items[1].Notes = "current work"
		kid := m.lists.Sessions["kid"].List(todosKey)
		kid.Items[0].InProgress = true
		kid.Items[0].Notes = "child details"
		mine.Items[2].InProgress = true // An old writer preserved this when blocking it.
		m = openPop(m)
		if got := m.popTabs(); !slices.Contains(got, active) || m.tabLabel(active) != "in progress 2" || m.tabLabel("list:todos") != "todos 1" || m.tabLabel("list:todos:blocked") != "blocked 1" {
			t.Fatalf("width %d: tabs %v", w, got)
		}
		m = pressKey(m, tea.KeyTab)
		if m.linksTab != active || m.listPop.owner.List != "todos" {
			t.Fatalf("wrong tab %s", m.linksTab)
		}
		rows := m.linksShown()
		if len(rows) != 2 || rows[0].url != "https://example.com/sweep" || rows[1].from != "kid" || !strings.Contains(rows[1].section, "1 in progress") {
			t.Fatalf("rows %+v", rows)
		}
		snap := m.webSnapshot(webSnapReq{force: true, topCols: w, listCols: w / 3, paneCols: w - w/3 - 2, rows: m.height})
		for _, v := range []string{strip2(m.View()), strip2(strings.Join(snap.modal, "\n"))} {
			for _, label := range []string{"in progress 2", "current work", "child details"} {
				if !strings.Contains(v, label) {
					t.Errorf("width %d missing %q", w, label)
				}
			}
		}
		if !slices.ContainsFunc(snap.tabs, func(hit webTab) bool {
			return hit.To == active && hit.Start >= 0 && hit.End <= w && m.tabAt(hit.Start) == active && m.tabAt(hit.End-1) == active
		}) {
			t.Fatalf("no clickable tab at width %d: %+v", w, snap.tabs)
		}
		m = listType(m, "details")
		if rows := m.linksShown(); len(rows) != 1 || rows[0].url != "https://example.com/water" {
			t.Fatal("child filter or link")
		}
		m = pressKey(pressKey(m, tea.KeyTab), tea.KeyShiftTab)
		if m.linksTab != active || m.linksInput.Value() != "details" {
			t.Fatal("filter lost across tabs")
		}
	}
}

func TestTodoInProgressRefresh(t *testing.T) {
	m := fullListModel(t)
	addAs(t, "boss", "in-progress", "a custom list", "", "")
	edit := func(started bool) {
		t.Helper()
		_, err := sessions.EditItem(sessions.ListActor{Name: "boss"}, sessions.ListOwner{Name: "boss", ID: "o"}, 2, sessions.ItemChange{InProgress: &started})
		if err != nil {
			t.Fatal(err)
		}
		m.listsLoaded = false
		m.reloadLists()
	}
	m = openPop(m)
	const active = "list:todos:in-progress"
	if slices.Contains(m.popTabs(), active) {
		t.Fatal("assignment marked as started")
	}
	edit(true)
	if m.tabLabel("list:in-progress") != "list in-progress 1" || m.tabLabel(active) != "in progress 1" {
		t.Fatal("custom and status lists collided")
	}
	m = update(m, webSelectMsg{id: m.linksTab, tab: active})
	if m.linksTab != active || len(m.linksShown()) != 1 {
		t.Fatal("browser missed a newly active item")
	}
	seen := m.webListFocus()
	edit(false)
	if m.webListMatches(webKeyMsg{key: tea.KeyMsg{Type: tea.KeyEnter}, focus: seen}) || len(m.linksShown()) > 0 || !slices.Contains(m.popTabs(), active) {
		t.Fatal("unsafe or lost empty tab")
	}
	m = pressKey(m, tea.KeyLeft)
	if slices.Contains(m.popTabs(), active) || len(m.linksShown()) != 3 {
		t.Fatal("paused work did not return to todos")
	}
}

func TestCurrentTodoLeadsPreview(t *testing.T) {
	m := fullListModel(t)
	l := m.lists.Sessions["boss"].List(todosKey)
	for i := 6; i < 32; i++ {
		l.Items = append(l.Items, sessions.Item{ID: i, Text: "queued"})
	}
	l.Items = append(l.Items, sessions.Item{ID: 32, Text: "Now writing", InProgress: true})
	lines := m.todoLines(m.filtered[m.cursor].conv, 80)
	if len(lines) == 0 || !strings.Contains(strip2(lines[0]), "in progress · Now writing") {
		t.Fatalf("current work hidden: %v", lines)
	}
}

func TestFilteredFirstProgressItemSurvivesRefresh(t *testing.T) {
	for _, mode := range []string{"unchanged", "switched", "renamed", "renamed while away"} {
		t.Run(mode, func(t *testing.T) {
			away := mode == "switched" || mode == "renamed while away"
			m := fullListModel(t)
			owner := sessions.ListOwner{Name: "boss", ID: "o"}
			active := tabListPrefix + progressKey
			edit := func(id int, started bool) {
				title := fmt.Sprintf("Fix %d", id)
				link := fmt.Sprintf("https://example.org/%d", id)
				_, err := sessions.EditItem(sessions.ListActor{Name: "boss"}, owner, id, sessions.ItemChange{Text: &title, Link: &link, InProgress: &started})
				if err != nil {
					t.Fatal(err)
				}
				m.listsLoaded = false
				m.reloadLists()
			}
			edit(1, false)
			edit(2, true)
			if strings.HasPrefix(mode, "renamed") {
				// The first edit after a rename moves the existing list to its new name.
				if err := sessions.WithLists(func(l *sessions.ListsFile) bool {
					l.Sessions["previous"] = l.Sessions["boss"]
					delete(l.Sessions, "boss")
					return true
				}); err != nil {
					t.Fatal(err)
				}
				m.listsLoaded = false
				m.reloadLists()
			}
			m = openPop(m)
			m.switchTab(active)
			m = listType(m, "Fix")
			seen := m.webListFocus()
			if m.linksNavigating || len(m.linksShown()) != 1 || m.linksCursor != 0 {
				t.Fatal("expected first match without navigation")
			}
			if away {
				m.switchTab(tabListPrefix + blockedKey)
			}
			edit(1, true)
			if away {
				m.switchTab(active)
			}
			rows := m.linksShown()
			if len(rows) != 2 || rows[m.linksCursor].url != "https://example.org/2" {
				t.Fatalf("a refresh redirected Enter to row %d of %d", m.linksCursor, len(rows))
			}
			if m.webListMatches(webKeyMsg{key: tea.KeyMsg{Type: tea.KeyEnter}, focus: seen}) {
				t.Fatal("accepted an old Enter after rows moved")
			}
			if !m.webListMatches(webKeyMsg{key: tea.KeyMsg{Type: tea.KeyEnter}, focus: m.webListFocus()}) {
				t.Fatal("fresh Enter rejected")
			}
		})
	}
}

func TestCachedItemsKeepTheirOwnProgress(t *testing.T) {
	for _, first := range []bool{false, true} {
		p := listPopup{asOf: time.Now()}
		for i, working := range []bool{first, !first} {
			it := sessions.Item{ID: 1, Text: "Write tests", InProgress: working}
			d := p.newListDetail("☐ #1 ", it, "ideas", sessions.ListOwner{Name: fmt.Sprintf("kid-%d", i), List: "ideas"})
			got := strip2(strings.Join(p.openItemLines(d, 80).lines, " "))
			if strings.Contains(got, "in progress") != working {
				t.Errorf("expected working=%v, got %q", working, got)
			}
		}
	}
}

func TestLongActiveChildKeepsSourceInView(t *testing.T) {
	m := fullListModel(t)
	for _, name := range []string{"kid", "older"} {
		m.lists.Sessions[name] = &sessions.SessionLists{OwnerID: "k", Lists: map[string]*sessions.List{
			todosKey: {Items: []sessions.Item{{ID: 1, InProgress: true, Text: "Testing " + name, Notes: words(120)}}},
		}}
	}
	r := m.launchRecs.Parents["kid"]
	r.ChildID = "k"
	m.launchRecs.Parents["kid"] = r
	m.treeNames = map[string]string{"k": "kid"}
	m.resetListTabs()
	m = openPop(m)
	m.switchTab(tabListPrefix + progressKey)
	m = listType(m, "older")
	if rows := m.linksShown(); len(rows) != 1 || rows[0].group != "kid (kept as older)" {
		t.Fatalf("expected older assignment, got %+v", rows)
	}
	for _, closed := range []bool{false, true} {
		if closed {
			m.treeNames = map[string]string{}
			m.resetListTabs()
		}
		s := m.webSnapshot(webSnapReq{force: true, topCols: 48, listCols: 16, paneCols: 30, rows: 16})
		v := strip2(strings.Join(s.modal, "\n"))
		if !strings.Contains(v, "kept as older") || strings.Contains(v, "kid (closed)") != closed || closed && strings.Contains(v, "message kid") {
			t.Errorf("source or closed state missing:\n%s", v)
		}
	}
}

func TestListsRecoverAfterDamage(t *testing.T) {
	m := openPop(fullListModel(t))
	m.switchTab(tabListPrefix + todosKey)
	m.moveLinks(1)
	path := sessions.ListsPath()
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	selected := m.webListFocus()
	write := func(content string, at time.Time) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
		m.reloadLists()
	}
	original := m.listsMod
	write(`{"sessions":{"boss":{"lists":{"todos":{"next":"bad","items":[{"id":2,"text":"wrong","link":"https://example.com/bad"}]}}}}}`, original.Add(time.Second))
	if rows := m.linksShown(); len(rows) != 3 || m.linksCursor != 1 || !strings.Contains(rows[1].text, "sweep") || !strings.Contains(rows[2].text, "water") {
		t.Fatalf("lost previous task list after damaged read: %d rows and cursor %d", len(rows), m.linksCursor)
	}
	for _, it := range m.linksShown() {
		if it.url != "" || it.item.item.Link != "" || strings.Contains(it.text, "example.com/") {
			t.Fatal("outdated task still linked")
		}
	}
	if !strings.Contains(strip2(m.View()), "Lists stale") || strings.Contains(strings.Join(m.todoLines(m.filtered[m.cursor].conv, 450), "\n"), "example.com/") {
		t.Error("missing warning or active preview link")
	}
	if m.webListMatches(webKeyMsg{key: tea.KeyMsg{Type: tea.KeyEnter}, focus: selected}) {
		t.Error("accepted a browser key meant for an older task")
	}
	if _, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil {
		t.Error("opened an outdated link")
	}
	// A repair may put back the original time. Retry even if it matches.
	write(strings.ReplaceAll(string(good), "example.com/sweep", "example.org/sweep"), original)
	if it := m.linksShown()[m.linksCursor]; it.url != "https://example.org/sweep" || strings.Contains(strip2(m.View()), "Lists stale") {
		t.Errorf("stale after repair: %s", it.url)
	}
}
func TestListsFirstReadUnavailable(t *testing.T) {
	m := listModel(t)
	if err := os.WriteFile(sessions.ListsPath(), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	m = openPop(m)
	m.switchTab(tabListPrefix + todosKey)
	if v := strip2(m.View()); !strings.Contains(v, "Lists unavailable") || strings.Contains(v, "nothing on it yet") {
		t.Fatal("damage looks empty")
	}
	if err := os.WriteFile(sessions.ListsPath(), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	m.reloadLists()
	if v := strip2(m.View()); strings.Contains(v, "Lists unavailable") || !strings.Contains(v, "nothing on it yet") {
		t.Fatal("did not recover empty list")
	}
}

func TestListLinkIsOnlyLiveInTaskTab(t *testing.T) {
	m := listModel(t)
	m.headerCollapsed = false
	const link = "https://example.com/abc"
	addAs(t, "boss", "", "visit", link, "")
	m.reloadLists()
	hasLink := func(items []linkItem) bool {
		return slices.ContainsFunc(items, func(l linkItem) bool { return l.url == link })
	}
	if !hasLink(m.visibleLinks()) {
		t.Fatal("link missing from healthy preview")
	}
	m = openPop(m)
	if hasLink(m.linkTabs[tabLinks].items) {
		t.Fatal("static tab copied a changing task link")
	}
	m.switchTab(tabListPrefix + todosKey)
	m = listType(m, "visit")
	if !hasLink(m.linksShown()) {
		t.Fatal("no link in healthy list")
	}
	if err := os.WriteFile(sessions.ListsPath(), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	m.listsMod = time.Time{}
	m.reloadLists()
	if m.linksInput.Value() != "visit" || len(m.linksShown()) != 1 || hasLink(m.linksShown()) {
		t.Error("lost search or kept link on damaged read")
	}
	m.closePopup()
	if hasLink(m.visibleLinks()) {
		t.Error("preview still opens the stale address")
	}
}

func TestTodoRenameRequiresUniqueSource(t *testing.T) {
	now := time.Now()
	mark := todoBookmark{source: sessions.ListOwner{Name: "previous", ID: "o", List: todosKey}, id: 9, created: now}
	makeSet := func(id string, at time.Time) *sessions.SessionLists {
		return &sessions.SessionLists{OwnerID: id, Lists: map[string]*sessions.List{todosKey: {Items: []sessions.Item{{ID: 9, Created: at}}}}}
	}
	lists := sessions.ListsFile{Sessions: map[string]*sessions.SessionLists{
		"renamed": makeSet("o", now), "other": makeSet("another", now), "unrelated": makeSet("o", now.Add(time.Minute)),
	}}
	check := func(want string) {
		t.Helper()
		if got := mark.currentSource(lists).Name; got != want {
			t.Fatalf("followed %q, want %q", got, want)
		}
	}
	check("renamed")
	lists.Sessions["extra"] = makeSet("o", now)
	check("previous")
	delete(lists.Sessions, "extra")
	lists.Sessions["previous"] = makeSet("o", now)
	check("previous")
	delete(lists.Sessions, "previous")
	mark.source.ID = ""
	check("previous")
}
