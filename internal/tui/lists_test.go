package tui

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/mattn/go-runewidth"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// listModel is a list of a named orchestrator and an unnamed session, with
// lists.json in a fresh folder.
func listModel(t *testing.T) model {
	t.Helper()
	dir := t.TempDir()
	oldL, oldT := sessions.ListsPath, sessions.LegacyTodosPath
	sessions.ListsPath = func() string { return filepath.Join(dir, "lists.json") }
	sessions.LegacyTodosPath = func() string { return filepath.Join(dir, "todos.json") }
	t.Cleanup(func() { sessions.ListsPath, sessions.LegacyTodosPath = oldL, oldT })
	now := time.Now().UTC()
	convs := []transcript.Conversation{
		{SessionID: "o", Title: "boss", IsCustomTitle: true, LastTimestamp: now.Format(time.RFC3339), Messages: []transcript.Message{{Role: "user", Text: "x"}}},
		{SessionID: "u", Title: "a topic", LastTimestamp: now.Add(-time.Hour).Format(time.RFC3339), Messages: []transcript.Message{{Role: "user", Text: "x"}}},
	}
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 140, 40
	m.sortList()
	m.cursor = 0
	return m
}

func listType(m model, s string) model {
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)})
	return m
}

// openPop presses ^O, the popup with the selected session's lists.
func openPop(m model) model {
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlO})
	return m
}

func savedList(kind string) *sessions.List { return sessions.LoadLists().Sessions["boss"].List(kind) }

func TestListPopupAddTickEditDrop(t *testing.T) {
	m := listModel(t)
	if m.filtered[m.cursor].conv.Title != "boss" {
		t.Fatalf("selected %q", m.filtered[m.cursor].conv.Title)
	}
	m = openPop(m)
	if m.listPop == nil || m.linksTab != "list:todos" || m.listPop.editing != boxClosed || m.listPop.owner.List != "todos" {
		t.Fatal("^O with nothing else opens on its todos, no box")
	}
	if v := strip2(m.View()); !strings.Contains(v, "nothing on it yet: a adds one") {
		t.Errorf("an empty list says how to add:\n%s", v)
	}
	m = listType(m, "a")
	m = listType(m, "merge the auth PR https://github.com/o/r/pull/7 @worker-a")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m = listType(m, "write docs")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc}) // leaves the box
	if m.listPop == nil || m.listPop.editing != boxClosed {
		t.Fatal("esc in the box leaves it, keeping the popup")
	}
	l := savedList("todos")
	if l.OpenCount() != 2 || l.Items[0].Link != "https://github.com/o/r/pull/7" || l.Items[0].Assignee != "worker-a" || l.Items[0].Text != "merge the auth PR" {
		t.Fatalf("items %+v", l)
	}
	if id := sessions.LoadLists().Sessions["boss"].OwnerID; id != "o" {
		t.Errorf("the lists record the session's id, so a rename is followed: %q", id)
	}
	if v := strip2(m.View()); !strings.Contains(v, "todos 2") || !strings.Contains(v, "[ ] #1 merge the auth PR · @worker-a") {
		t.Errorf("popup:\n%s", v)
	}
	m = listType(m, " ") // ticks #1
	if n := m.lists.OpenFor("boss", "o", "todos"); n != 1 {
		t.Fatalf("%d open after a tick", n)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyUp}) // open first: #2 is at the top
	m = listType(m, "e")
	if m.listPop.editing != 2 || m.listPop.box.Value() != "write docs" {
		t.Fatalf("editing %d %q", m.listPop.editing, m.listPop.box.Value())
	}
	m = listType(m, " and README")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if got := savedList("todos").Items[1].Text; got != "write docs and README" {
		t.Errorf("edited %q", got)
	}
	m = listType(m, "d")
	m = listType(m, "n")
	if savedList("todos").OpenCount() != 1 {
		t.Fatal("n keeps it")
	}
	m = listType(m, "d")
	m = listType(m, "y")
	if l := savedList("todos"); len(l.Items) != 1 {
		t.Fatalf("y drops it: %+v", l.Items)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.listPop != nil || m.linksOpen {
		t.Fatal("esc closes the popup")
	}
}

func TestListPopupNewListAndSwitch(t *testing.T) {
	m := listModel(t)
	sessions.AddItem(sessions.ListActor{User: true}, sessions.ListOwner{Name: "boss", ID: "o"}, "a todo", "", "", time.Now())
	m = openPop(m)
	if m.listPop.editing != boxClosed || m.linksTab != "list:todos" {
		t.Fatal("with lists, the popup opens on todos, no box")
	}
	m = listType(m, "n")
	m = listType(m, "Bad Name")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.listPop.err == "" || m.listPop.editing != boxNaming {
		t.Fatal("a bad list name is refused, the box kept")
	}
	m.listPop.box.SetValue("")
	m = listType(m, "Ideas")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.listPop.owner.List != "ideas" || m.linksTab != "list:ideas" || m.listPop.editing != boxAdding {
		t.Fatalf("the new list is shown, ready for its first item: %+v", m.listPop)
	}
	m = listType(m, "cache PR lookups")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if savedList("ideas").OpenCount() != 1 {
		t.Fatal("the idea was saved")
	}
	if v := strip2(m.View()); !strings.Contains(v, "todos 1  ideas 1") || !strings.Contains(v, "cache PR lookups") {
		t.Errorf("tabs, todos first:\n%s", v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRight})
	if m.listPop.owner.List != "todos" || m.linksTab != "list:todos" {
		t.Errorf("→ wraps to todos: %q", m.listPop.owner.List)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyLeft})
	if m.listPop.owner.List != "ideas" {
		t.Errorf("← back to ideas: %q", m.listPop.owner.List)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyTab})
	if m.listPop.owner.List != "todos" {
		t.Errorf("tab wraps to todos too: %q", m.listPop.owner.List)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyShiftTab})
	if m.listPop.owner.List != "ideas" {
		t.Errorf("shift+tab back to ideas: %q", m.listPop.owner.List)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	m = openPop(m)
	if m.linksTab != "list:ideas" {
		t.Errorf("^O opens again on the tab last shown: %q", m.linksTab)
	}
	// An empty new list stays a tab until left, then goes (nothing saved).
	m = listType(m, "n")
	m = listType(m, "risks")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if got := m.listNames(); len(got) != 3 || got[2] != "risks" {
		t.Errorf("names %v", got)
	}
	if savedList("risks") != nil {
		t.Error("an empty list isn't saved")
	}
}

func TestTodoCountAndBlock(t *testing.T) {
	m := listModel(t)
	for _, s := range []string{"one", "two"} {
		if _, err := sessions.AddItem(sessions.ListActor{User: true}, sessions.ListOwner{Name: "boss", ID: "o"}, s, "", "", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	sessions.AddItem(sessions.ListActor{User: true}, sessions.ListOwner{Name: "boss", List: "ideas"}, "idea", "", "", time.Now())
	m.reloadLists()
	conv := m.filtered[m.cursor].conv
	if cell := m.todoCell(conv, false); cell != "⎕2" {
		t.Errorf("the summary counts open todos only: %q", cell)
	}
	if r := m.sidebarRow(m.filtered[m.cursor], false, 48); strings.Contains(r[0]+r[1], "⎕") {
		t.Errorf("the row shows no todo count: %q", r)
	}
	lines := strip2(strings.Join(m.todoLines(m.filtered[m.cursor].conv, 100), "\n"))
	if !strings.Contains(lines, "Todos:   ⎕ one") || !strings.Contains(lines, "ideas 1 · ^O all") {
		t.Errorf("block:\n%s", lines)
	}
}

func TestListsNeedAName(t *testing.T) {
	m := listModel(t)
	m.cursor = 1
	m = openPop(m)
	if v := strip2(m.View()); m.listPop != nil || !m.linksOpen || !strings.Contains(v, "todos 0") || !strings.Contains(v, "name it first") {
		t.Errorf("an unnamed session's todos tab says why it has none:\n%s", v)
	}
	if m = listType(m, "a"); m.listPop != nil {
		t.Error("a adds nothing to an unnamed session")
	}
}

func TestParseItemBox(t *testing.T) {
	for _, c := range []struct{ in, text, link, who string }{
		{"plain text", "plain text", "", ""},
		{"x https://a.b/c", "x", "https://a.b/c", ""},
		{"x @w1", "x", "", "w1"},
		{"x @w1 https://a.b", "x", "https://a.b", "w1"},
		{"x https://a.b @w1", "x", "https://a.b", "w1"},
		{"https://a.b", "https://a.b", "", ""}, // a link alone is the text
		{"email me @ home", "email me @ home", "", ""},
		{"x @bad/name", "x @bad/name", "", ""},
	} {
		text, link, who := parseItemBox(c.in)
		if text != c.text || link != c.link || who != c.who {
			t.Errorf("%q: %q %q %q", c.in, text, link, who)
		}
	}
}

func TestListsFromChildren(t *testing.T) {
	m := listModel(t)
	oldP := sessions.ParentsPath
	dir := t.TempDir()
	sessions.ParentsPath = func() string { return filepath.Join(dir, "launch-parents.json") }
	t.Cleanup(func() { sessions.ParentsPath = oldP })
	if err := sessions.SetParents([]sessions.ParentRec{
		{Child: "kid-a", Parent: "boss", ParentID: "o"},
		{Child: "kid-b", Parent: "boss"},
		{Child: "grandkid", Parent: "kid-b"},
	}); err != nil {
		t.Fatal(err)
	}
	user := sessions.ListActor{User: true}
	sessions.AddItem(user, sessions.ListOwner{Name: "boss"}, "own", "", "", time.Now())
	sessions.AddItem(user, sessions.ListOwner{Name: "kid-a"}, "kid task", "https://github.com/o/r/pull/3", "", time.Now())
	sessions.AddItem(user, sessions.ListOwner{Name: "grandkid"}, "deep task", "", "", time.Now())
	sessions.AddItem(user, sessions.ListOwner{Name: "grandkid"}, "deep two", "", "", time.Now())
	m.lastScan = map[string]sessions.LiveSession{"ka": {PID: 5, Stat: sessions.SessionStat{Name: "kid-a"}}}
	m.launchLoaded = false
	m.reloadParents()
	m.reloadLists()
	if cell := m.todoCell(m.filtered[m.cursor].conv, false); cell != "⎕1+3" {
		t.Errorf("the summary counts its own and those below: %q", cell)
	}
	lines := strip2(strings.Join(m.todoLines(m.filtered[m.cursor].conv, 100), "\n"))
	if !strings.Contains(lines, "Todos:   ⎕ own") || !strings.Contains(lines, "3 open on children · ^O all") {
		t.Errorf("the block counts the children's todos on its last line:\n%s", lines)
	}
	for _, gone := range []string{"from children", "kid-a", "kid task", "grandkid"} {
		if strings.Contains(lines, gone) {
			t.Errorf("the block lists %q, which only ^O shows:\n%s", gone, lines)
		}
	}
	m = openPop(m)
	if v := strip2(m.View()); !strings.Contains(v, "from children · 3 open") || !strings.Contains(v, "kid-a · running") || !strings.Contains(v, "grandkid · closed, under kid-b") || !strings.Contains(v, "deep task") {
		t.Errorf("^O's todos tab shows the children's items:\n%s", v)
	}

	// Nothing of its own: the count is only what's below.
	sessions.WithLists(func(l *sessions.ListsFile) bool { delete(l.Sessions, "boss"); return true })
	m.listsLoaded = false
	m.reloadLists()
	if cell := m.todoCell(m.filtered[m.cursor].conv, false); cell != "⎕+3" {
		t.Errorf("cell %q", cell)
	}
	if lines := strip2(strings.Join(m.todoLines(m.filtered[m.cursor].conv, 100), "\n")); !strings.Contains(lines, "Todos:   3 open on children · ^O all") {
		t.Errorf("with none of its own, the block is the count:\n%s", lines)
	}
}

// TestListGlyphsAreOneCell pins the marks the lists draw beside text to one
// cell that no terminal setting or fallback font widens: runewidth 1, not
// East Asian ambiguous (iTerm's "ambiguous characters are double width"
// doubles those) and not one of the emoji-prone symbols narrowSymbols
// screens. ▢ broke this in iTerm through a 1.6-cell fallback glyph.
func TestListGlyphsAreOneCell(t *testing.T) {
	extras := ansi.Strip(itemExtras(sessions.Item{Assignee: "worker-a"}))
	if !strings.Contains(extras, "@worker-a") {
		t.Errorf("assignee drawn as %q", extras)
	}
	// · is ccs's separator on every row, ambiguous but in the coding fonts
	// themselves (0xProto, Menlo, Monaco), so never a fallback glyph
	for _, r := range todoGlyph + strings.ReplaceAll(extras, "·", "") {
		if r < 0x80 {
			continue
		}
		if w := runewidth.RuneWidth(r); w != 1 {
			t.Errorf("%q (U+%04X) is %d cells", r, r, w)
		}
		if runewidth.IsAmbiguousWidth(r) {
			t.Errorf("%q (U+%04X) is East Asian ambiguous", r, r)
		}
		if (r >= 0x2600 && r <= 0x27BF || r >= 0x2B00 && r <= 0x2BFF) && !narrowSymbols[r] {
			t.Errorf("%q (U+%04X) may draw as an emoji", r, r)
		}
	}
	if r := []rune(todoGlyph); len(r) != 1 || r[0] == '▢' {
		t.Errorf("todoGlyph %q", todoGlyph)
	}
}

// A change made in ^O outlives the popup: it waits in list-changes.json
// for the notice to boss, made by the user.
func TestListPopupChangesWaitForTheNotice(t *testing.T) {
	m := listModel(t)
	m = openPop(m)
	m = listType(m, "a")
	m = listType(m, "merge the auth PR @worker-a")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	m = listType(m, " ")                        // ticks #1
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc}) // closes the popup
	if m.listPop != nil {
		t.Fatal("popup still open")
	}
	if n, _ := sessions.ListChangesWaiting(time.Second); n != 2 {
		t.Fatalf("%d changes waiting, want the add and the tick", n)
	}
	cs, err := sessions.TakeQuietListChanges(0, time.Now().Add(time.Second))
	if err != nil || len(cs) != 2 || cs[1].Verb != "ticked" || !cs[1].ByUser || cs[1].ByOwner || cs[1].Owner != "boss" || cs[1].Assignees[0] != "worker-a" {
		t.Fatalf("waiting %+v %v", cs, err)
	}
	if it := savedList("todos").Items[0]; it.DoneBy != sessions.DoneByUser {
		t.Errorf("ticked by %q", it.DoneBy)
	}
}
