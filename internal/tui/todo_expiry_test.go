package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/sessions"
)

func expiringTasks(t *testing.T, now *time.Time, expires int) model {
	t.Helper()
	m := fullListModel(t)
	old := frameNow
	frameNow = func() time.Time { return *now }
	t.Cleanup(func() { frameNow = old })
	list := m.lists.Sessions["boss"].List(todosKey)
	list.Items = nil
	for id := 1; id <= 80; id++ {
		set := *now
		if id == expires {
			set = set.Add(-7*24*time.Hour + time.Second)
		}
		list.Items = append(list.Items, sessions.Item{
			ID: id, Created: now.Add(time.Duration(id) * time.Second),
			Text: fmt.Sprintf("Read task %d", id), Link: fmt.Sprintf("https://example.org/%d", id),
			BlockedBy: []sessions.Blocker{{Text: "waiting", At: set}},
		})
	}
	m = openPop(m)
	m.switchTab(tabListPrefix + blockedKey)
	m.linksNavigating, m.linksCursor = true, 39
	m.frame = &frameCache{}
	m = update(m, m.liveFor(nil, nil))
	if rows := m.linksShown(); len(rows) != 80 || rows[m.linksCursor].item.item.ID != 40 {
		t.Fatalf("initial selection %d/%d", m.linksCursor, len(rows))
	}
	m.View()
	return m
}

func TestBlockedTaskExpiryKeepsDisplayedLink(t *testing.T) {
	now := time.Now().Truncate(time.Minute).Add(10 * time.Second)
	m := expiringTasks(t, &now, 1)
	old := openURL
	var opened string
	openURL = func(u string) error { opened = u; return nil }
	t.Cleanup(func() { openURL = old })
	now = now.Add(2 * time.Second)
	_, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("no command for the displayed link")
	}
	cmd()
	if opened != "https://example.org/40" {
		t.Errorf("Enter before the next frame opened %s", opened)
	}
	before := m.frame.draws
	m = update(m, m.liveFor(nil, nil))
	if rows := m.linksShown(); len(rows) != 79 || m.linksCursor != 38 || rows[m.linksCursor].item.item.ID != 40 {
		t.Errorf("after expiry, expected task 40 at index 38 of 79, have index %d of %d", m.linksCursor, len(rows))
	}
	if v := strip2(m.View()); m.frame.draws == before || !strings.Contains(v, "blocked 79") {
		t.Errorf("cached frame did not show 79 blockers")
	}
	before = m.frame.draws
	now = now.Add(time.Second)
	m = update(m, m.liveFor(nil, nil))
	m.View()
	if m.frame.draws != before {
		t.Error("unchanged list redrew")
	}
}

func TestBlockedTaskExpiryRejectsOldBrowserEnter(t *testing.T) {
	now := time.Now().Truncate(time.Minute).Add(10 * time.Second)
	m := expiringTasks(t, &now, 40)
	snapshot := m.webSnapshot(webSnapReq{force: true, topCols: 48, listCols: 16, paneCols: 30, rows: 16})
	w := webKeyMsg{focus: snapshot.focus, key: tea.KeyMsg{Type: tea.KeyEnter}}
	if !m.webListMatches(w) {
		t.Fatal("current Enter rejected")
	}
	now = now.Add(2 * time.Second)
	m = update(m, m.liveFor(nil, nil))
	if m.webListMatches(w) {
		t.Fatal("Enter opened a different task after expiry")
	}
	if m.listTabCount(blockedKey) != 79 {
		t.Fatal("blocker unchanged")
	}
}

func TestBlockedTaskExpiryUpdatesChildFilter(t *testing.T) {
	m := fullListModel(t)
	now := time.Now()
	old := frameNow
	frameNow = func() time.Time { return now }
	t.Cleanup(func() { frameNow = old })
	kid := m.lists.Sessions["kid"].List(todosKey)
	kid.Items[0].BlockedBy = []sessions.Blocker{
		{Text: "ordered hinges", At: now.Add(-7*24*time.Hour + time.Second)},
		{Text: "delivery", At: now},
	}
	m = openPop(m)
	m.switchTab(tabListPrefix + blockedKey)
	m = listType(m, "hinges")
	if len(m.linksShown()) != 1 {
		t.Fatal("missing child")
	}
	now = now.Add(2 * time.Second)
	if len(m.linksShown()) != 1 {
		t.Fatal("child disappeared before refresh")
	}
	m = update(m, m.liveFor(nil, nil))
	if len(m.linksShown()) != 0 || m.linksInput.Value() != "hinges" {
		t.Fatal("stale filter after expiry")
	}
	m = pressKey(m, tea.KeyEsc)
	body := strip2(m.View())
	if !strings.Contains(body, "delivery") || strings.Contains(body, "ordered hinges") || m.listTabCount(blockedKey) != 2 {
		t.Fatal("wrong child details after partial expiry")
	}
}
