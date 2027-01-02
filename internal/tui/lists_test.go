package tui

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/mattn/go-runewidth"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
	"golang.org/x/sys/unix"
)

// listModel is a list of a named orchestrator and an unnamed session, with
// lists.json in a fresh folder.
func listModel(t testing.TB) model {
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

// addAs puts an item on owner's list as owner itself, as its list tools do,
// or, with a text longer than they take now, as an older ccs did.
func addAs(t *testing.T, owner, list, text, link, assignee string) {
	t.Helper()
	o := sessions.ListOwner{Name: owner, List: list}
	if owner == "boss" {
		o.ID = "o"
	}
	title := text
	if len(text) > 120 {
		title = "long"
	}
	it, err := sessions.AddItem(sessions.ListActor{Name: owner}, o, title, link, assignee, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if title == text {
		return
	}
	if err := sessions.WithLists(func(l *sessions.ListsFile) bool {
		items := l.Sessions[owner].List(cmp.Or(list, sessions.DefaultList)).Items
		items[slices.IndexFunc(items, func(i sessions.Item) bool { return i.ID == it.ID })].Text = text
		return true
	}); err != nil {
		t.Fatal(err)
	}
}

// The lists are the session's own: ^O shows them and no key or click there
// changes one.
func TestListPopupIsViewOnly(t *testing.T) {
	m := listModel(t)
	if m.filtered[m.cursor].conv.Title != "boss" {
		t.Fatalf("selected %q", m.filtered[m.cursor].conv.Title)
	}
	m = openPop(m)
	if m.listPop == nil || m.linksTab != "list:todos" || m.listPop.owner.List != "todos" {
		t.Fatal("^O with nothing else opens on its todos")
	}
	v := strip2(m.View())
	if !strings.Contains(v, "nothing on it yet") || strings.Contains(v, "adds one") {
		t.Errorf("an empty list says only that it's empty:\n%s", v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	addAs(t, "boss", "", "merge the auth PR", "https://github.com/o/r/pull/7", "worker-a")
	addAs(t, "boss", "", "write docs", "", "")
	before, _ := os.ReadFile(sessions.ListsPath())
	waiting, _ := sessions.ListChangesWaiting(time.Second)
	m = openPop(m)
	v = strip2(m.View())
	if !strings.Contains(v, "todos 2") || !strings.Contains(v, "› ☐ #1 merge the auth PR") || !strings.Contains(v, "assigned to @worker-a") {
		t.Errorf("popup:\n%s", v)
	}
	if !strings.Contains(v, listChangeHint) {
		t.Errorf("the hint says to message the session:\n%s", v)
	}
	body := strip2(m.linkTabBody(m.linksView()))
	for _, word := range []string{"tick", "edit", "drop", "add", "new list"} {
		if strings.Contains(body, word) {
			t.Errorf("the popup offers %q:\n%s", word, body)
		}
	}
	for _, k := range []string{"a", " ", "e", "d", "y", "n", "x"} { // into the filter box, never the list
		m = listType(m, k)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeySpace})
	m.Update(tea.MouseMsg{X: 70, Y: 20, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if after, _ := os.ReadFile(sessions.ListsPath()); string(after) != string(before) {
		t.Errorf("a key changed the lists:\n%s", after)
	}
	if n, _ := sessions.ListChangesWaiting(time.Second); n != waiting {
		t.Errorf("%d changes waiting, want %d", n, waiting)
	}
	if m.keyboardBox() != &m.linksInput || !strings.HasPrefix(m.linksInput.Value(), "a edynx") {
		t.Errorf("a list tab's keys go to its filter box: %q", m.linksInput.Value())
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc}) // clears the filter
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.listPop != nil || m.linksOpen {
		t.Fatal("esc closes the popup")
	}
}

func TestListPopupSwitchLists(t *testing.T) {
	m := listModel(t)
	addAs(t, "boss", "", "a todo", "", "")
	addAs(t, "boss", "ideas", "cache PR lookups", "", "")
	m = openPop(m)
	if m.linksTab != "list:todos" {
		t.Fatal("with lists, the popup opens on todos")
	}
	if v := strip2(m.View()); !strings.Contains(v, "todos 1  ideas 1") {
		t.Errorf("tabs, todos first:\n%s", v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRight})
	if m.listPop.owner.List != "ideas" || m.linksTab != "list:ideas" {
		t.Errorf("→ to ideas: %q", m.listPop.owner.List)
	}
	if v := strip2(m.View()); !strings.Contains(v, "cache PR lookups") {
		t.Errorf("ideas shown:\n%s", v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRight})
	if m.listPop.owner.List != "todos" {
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
}

// A list tab moves as the PRs tab does: a cursor, its place n/N beside the
// tabs, the view following it, and no Enter (the lists are read only).
func TestListPopupCursor(t *testing.T) {
	m := listModel(t)
	for i := range 40 {
		addAs(t, "boss", "", fmt.Sprintf("item %02d", i+1), "", "")
	}
	m = openPop(m)
	v := strip2(m.View())
	if !strings.Contains(v, "› ☐ #1 item 01") || strings.Contains(v, "item 40") || !strings.Contains(v, "1/40") || !strings.Contains(v, "move") || strings.Contains(v, "of 40") {
		t.Fatalf("the top of a long list, the cursor on its first row and 1/40 by the tabs:\n%s", v)
	}
	if strings.Contains(v, "enter") {
		t.Errorf("a read-only list offers no enter:\n%s", v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown}) // focus the first result
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	if m.linksCursor != 1 || !strings.Contains(strip2(m.View()), "2/40") {
		t.Errorf("↓ moves the cursor: %d", m.linksCursor)
	}
	for range 3 {
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyPgDown})
	}
	if m.linksCursor != 39 {
		t.Errorf("the cursor stops at the end: %d", m.linksCursor)
	}
	if v := strip2(m.View()); !strings.Contains(v, "› ☐ #40 item 40") || !strings.Contains(v, "40/40") {
		t.Errorf("the end in view:\n%s", v)
	}
	m = m.linksMouse(tea.MouseMsg{Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress})
	if m.linksCursor != 38 {
		t.Errorf("the wheel moves a row: %d", m.linksCursor)
	}
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil || !m.linksOpen {
		t.Error("enter on a list row does nothing")
	}
	for range 3 {
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyPgUp})
	}
	if m.linksCursor != 0 {
		t.Errorf("and back to the top: %d", m.linksCursor)
	}
}

func TestTodoCountAndBlock(t *testing.T) {
	m := listModel(t)
	for _, s := range []string{"one", "two"} {
		if _, err := sessions.AddItem(sessions.ListActor{Name: "boss"}, sessions.ListOwner{Name: "boss", ID: "o"}, s, "", "", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	sessions.AddItem(sessions.ListActor{Name: "boss"}, sessions.ListOwner{Name: "boss", List: "ideas"}, "idea", "", "", time.Now())
	m.reloadLists()
	conv := m.filtered[m.cursor].conv
	if cell := m.todoCell(conv, false); cell != "☐ 2" {
		t.Errorf("the summary counts open todos only: %q", cell)
	}
	if r := m.sidebarRow(m.filtered[m.cursor], false, 48); strings.Contains(r[0]+r[1], "☐") {
		t.Errorf("a session not running has nothing keeping it open, so its row shows no todo count: %q", r)
	}
	lines := strip2(strings.Join(m.todoLines(m.filtered[m.cursor].conv, 100), "\n"))
	if !strings.Contains(lines, "Todos:   ☐ one") || !strings.Contains(lines, "ideas 1 · ^O all") {
		t.Errorf("block:\n%s", lines)
	}
}

// A running session that its own open todos keep from closing shows ☐ N
// beside its PR counts, in both layouts, coloured as the summary's count;
// todos open on its children don't hold it, so they aren't counted.
func TestKeptOpenByTodosMark(t *testing.T) {
	m := listModel(t)
	oldP := sessions.ParentsPath
	dir := t.TempDir()
	sessions.ParentsPath = func() string { return filepath.Join(dir, "launch-parents.json") }
	t.Cleanup(func() { sessions.ParentsPath = oldP })
	if err := sessions.SetParents([]sessions.ParentRec{{Child: "kid-a", Parent: "boss", ParentID: "o"}}); err != nil {
		t.Fatal(err)
	}
	addAs(t, "boss", "", "one", "", "")
	addAs(t, "boss", "", "two", "", "")
	addAs(t, "boss", "ideas", "an idea", "", "")
	addAs(t, "kid-a", "", "kid task", "", "")
	m.launchLoaded = false
	m.reloadParents()
	m.reloadLists()
	pr := "https://github.com/o/r/pull/1"
	m.filtered[m.cursor].conv.PRs = []string{pr}
	m.prs = map[string]github.PRInfo{pr: {State: "OPEN", MergeState: "CLEAN"}}
	item := m.filtered[m.cursor]

	if cell := m.keptOpenCell(item.conv, false); cell != "" {
		t.Errorf("not running, so nothing keeps it open: %q", cell)
	}
	m.live = map[string]bool{"o": true}
	if cell := m.keptOpenCell(item.conv, false); cell != "☐ 2" {
		t.Errorf("its own open todos only, not ideas or its children's: %q", cell)
	}
	if cell := m.keptOpenCell(item.conv, true); !strings.Contains(cell, "\033["+todoColour+"m"+todoGlyph) {
		t.Errorf("coloured as the summary's ☐: %q", cell)
	}

	r := m.sidebarRow(item, false, 48)
	if strings.Contains(r[0], "☐") || !strings.HasSuffix(strip2(r[1]), "☐ 2 ✓1") {
		t.Errorf("the grey row ends with the todo mark, then the PR counts: %q", r)
	}
	if w := ansi.StringWidth(r[1]); w > 48 {
		t.Errorf("the grey row stays within the sidebar: %d wide", w)
	}
	sel := m.sidebarRow(item, true, 48)
	if !strings.Contains(strip2(sel[1]), "☐ 2 ✓1") {
		t.Errorf("the selected row shows it too: %q", sel)
	}

	other := m.sidebarRow(m.filtered[1], true, 48)
	if ansi.StringWidth(sel[1]) != ansi.StringWidth(other[1]) {
		t.Errorf("the mark keeps rows the same width: %d and %d", ansi.StringWidth(sel[1]), ansi.StringWidth(other[1]))
	}
	if !strings.Contains(strip2(legendLines()), "☐ open todos keeping it running") {
		t.Errorf("? help explains it: %q", strip2(legendLines()))
	}
}

func TestListsNeedAName(t *testing.T) {
	m := listModel(t)
	m.cursor = 1
	m = openPop(m)
	if v := strip2(m.View()); m.listPop != nil || !m.linksOpen || !strings.Contains(v, "todos 0") || !strings.Contains(v, "name it first") {
		t.Errorf("an unnamed session's todos tab says why it has none:\n%s", v)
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
	addAs(t, "boss", "", "own", "", "")
	addAs(t, "kid-a", "", "kid task", "https://github.com/o/r/pull/3", "")
	addAs(t, "grandkid", "", "deep task", "", "")
	addAs(t, "grandkid", "", "deep two", "", "")
	m.lastScan = map[string]sessions.LiveSession{"ka": {PID: 5, Stat: sessions.SessionStat{Name: "kid-a"}}}
	m.noteRunningNames()
	m.launchLoaded = false
	m.reloadParents()
	m.reloadLists()
	if cell := m.todoCell(m.filtered[m.cursor].conv, false); cell != "☐ 1+3" {
		t.Errorf("the summary counts its own and those below: %q", cell)
	}
	lines := strip2(strings.Join(m.todoLines(m.filtered[m.cursor].conv, 100), "\n"))
	if !strings.Contains(lines, "Todos:   ☐ own") || !strings.Contains(lines, "3 open on children · ^O all") {
		t.Errorf("the block counts the children's todos on its last line:\n%s", lines)
	}
	for _, gone := range []string{"from children", "kid-a", "kid task", "grandkid"} {
		if strings.Contains(lines, gone) {
			t.Errorf("the block lists %q, which only ^O shows:\n%s", gone, lines)
		}
	}
	m = openPop(m)
	v := strip2(m.View())
	for _, want := range []string{"todos 4", "1/4", "› ☐ #1 own", "─ from children · 3 open on 2 sessions ─", "kid-a · 1 ", "  ☐ #1 kid task", "grandkid (closed) · 2 ", "  ☐ #1 deep task", "  ☐ #2 deep two"} {
		if !strings.Contains(v, want) {
			t.Errorf("^O's todos tab shows the children's items, a closed one's too, counted in its tab (missing %q):\n%s", want, v)
		}
	}
	// The filter matches the child's name as well as the item's text.
	m = listType(m, "grandkid")
	if v := strip2(m.View()); !strings.Contains(v, "1/2") || !strings.Contains(v, "grandkid (closed) · 2 ") || !strings.Contains(v, "› ☐ #1 deep task") || strings.Contains(v, "kid task") || strings.Contains(v, "#1 own") {
		t.Errorf("filtered to grandkid's rows:\n%s", v)
	}

	// Nothing of its own: the count is only what's below.
	sessions.WithLists(func(l *sessions.ListsFile) bool { delete(l.Sessions, "boss"); return true })
	m.listsLoaded = false
	m.reloadLists()
	if cell := m.todoCell(m.filtered[m.cursor].conv, false); cell != "☐ +3" {
		t.Errorf("cell %q", cell)
	}
	if lines := strip2(strings.Join(m.todoLines(m.filtered[m.cursor].conv, 100), "\n")); !strings.Contains(lines, "Todos:   3 open on children · ^O all") {
		t.Errorf("with none of its own, the block is the count:\n%s", lines)
	}
}

// TestListGlyphsAreOneCell pins the marks the lists draw beside text to one
// cell that no terminal setting widens: runewidth 1, not East Asian ambiguous
// (iTerm's "ambiguous characters are double width" doubles those) and not one
// of the emoji-prone symbols narrowSymbols screens unless it's one of the
// boxes, which Unicode's emoji-data lists only as Extended_Pictographic, never
// Emoji (☑ U+2611 is Emoji, so it isn't used). ▢ broke this in iTerm through a
// 1.6-cell fallback glyph from Hiragino Sans; ☐ and ☒ come from Apple Symbols,
// under a cell of ink that ends just past it, so a space always follows them
// (TestListBoxesAreFollowedBySpace).
func TestListGlyphsAreOneCell(t *testing.T) {
	extras := ansi.Strip(itemExtras(sessions.Item{Assignee: "worker-a"}, time.Now()))
	if !strings.Contains(extras, "@worker-a") {
		t.Errorf("assignee drawn as %q", extras)
	}
	boxes := map[rune]bool{'☐': true, '☒': true}
	// · is ccs's separator on every row, ambiguous but in the coding fonts
	// themselves (0xProto, Menlo, Monaco), so never a fallback glyph
	for _, r := range sessions.OpenBox + sessions.DoneBox + sessions.CancelledBox + todoGlyph + strings.ReplaceAll(extras, "·", "") {
		if r < 0x80 {
			continue
		}
		if w := runewidth.RuneWidth(r); w != 1 {
			t.Errorf("%q (U+%04X) is %d cells", r, r, w)
		}
		if w := ansi.StringWidth(string(r)); w != 1 {
			t.Errorf("%q (U+%04X) is %d cells to ansi", r, r, w)
		}
		if w := lipgloss.Width(string(r)); w != 1 {
			t.Errorf("%q (U+%04X) is %d cells to lipgloss", r, r, w)
		}
		if runewidth.IsAmbiguousWidth(r) {
			t.Errorf("%q (U+%04X) is East Asian ambiguous", r, r)
		}
		if (r >= 0x2600 && r <= 0x27BF || r >= 0x2B00 && r <= 0x2BFF) && !narrowSymbols[r] && !boxes[r] {
			t.Errorf("%q (U+%04X) may draw as an emoji", r, r)
		}
	}
	// ▢ fell back to a font 1.6 cells wide, ⎕ read as an empty rectangle,
	// and [ ] / [x] took three cells for one mark.
	if sessions.OpenBox != "☐" || sessions.DoneBox != "☒" || todoGlyph != sessions.OpenBox {
		t.Errorf("boxes %q %q, todoGlyph %q", sessions.OpenBox, sessions.DoneBox, todoGlyph)
	}
}

// boxNotSpaced is the first box in s (escape codes stripped) followed by
// anything but a space, "" when every one is.
func boxNotSpaced(s string) string {
	plain := []rune(ansi.Strip(s))
	for i, r := range plain {
		if r != '☐' && r != '☒' && r != '⊘' {
			continue
		}
		if i+1 >= len(plain) || plain[i+1] != ' ' {
			return string(plain[i:min(i+4, len(plain))])
		}
	}
	return ""
}

// Every place the TUI draws a box: the summary's count, the details' Todos
// block, and ^O's own rows (open and done) and children's rows. A box's ink
// ends past its cell, so a space always follows it.
func TestListBoxesAreFollowedBySpace(t *testing.T) {
	m := listModel(t)
	o := sessions.ListOwner{Name: "boss", ID: "o"}
	for _, s := range []string{"paint the fence", "sweep the yard"} {
		if _, err := sessions.AddItem(sessions.ListActor{Name: "boss"}, o, s, "", "", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := sessions.TickItem(sessions.ListActor{Name: "boss"}, o, 2, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := sessions.SetParents([]sessions.ParentRec{{Child: "kid", Parent: "boss", ParentID: "o"}}); err != nil {
		t.Fatal(err)
	}
	sessions.AddItem(sessions.ListActor{Name: "kid"}, sessions.ListOwner{Name: "kid"}, "water the plants", "", "", time.Now())
	m.reloadParents()
	m.reloadLists()
	conv := m.filtered[m.cursor].conv
	if conv.Title != "boss" {
		t.Fatalf("selected %q", conv.Title)
	}
	cell := m.todoCell(conv, true)
	if ansi.Strip(cell) != "☐ 1+1" || boxNotSpaced(cell) != "" {
		t.Errorf("summary count %q", ansi.Strip(cell))
	}
	block := strings.Join(m.todoLines(conv, 100), "\n")
	if !strings.Contains(ansi.Strip(block), "☐ paint the fence") || boxNotSpaced(block) != "" {
		t.Errorf("todos block:\n%s", ansi.Strip(block))
	}
	m = openPop(m)
	rows := append(m.listTabRows("todos"), m.listTabRows(doneKey)...)
	var all []string
	for _, r := range rows {
		all = append(all, ansi.Strip(r.text))
		if b := boxNotSpaced(r.text); b != "" {
			t.Errorf("row %q: box then %q", ansi.Strip(r.text), b)
		}
	}
	joined := strings.Join(all, "\n")
	for _, want := range []string{"☐ #1 paint the fence", "☒ #2 sweep the yard", "☐ #1 water the plants"} {
		if !strings.Contains(joined, want) {
			t.Errorf("no %q in:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "[ ]") || strings.Contains(joined, "[x]") {
		t.Errorf("ASCII boxes left:\n%s", joined)
	}
}

// The children's heading counts the same sessions and items the tab lists,
// however many items one child has: every item is a row of its own (the
// tab scrolls), never folded into a "+N more" that could count a session
// already shown as another one. A closed child's open items count in the
// heading, the tab and the summary line alike.
func TestListChildrenCountMatchesRows(t *testing.T) {
	m := listModel(t)
	oldP := sessions.ParentsPath
	dir := t.TempDir()
	sessions.ParentsPath = func() string { return filepath.Join(dir, "launch-parents.json") }
	t.Cleanup(func() { sessions.ParentsPath = oldP })
	if err := sessions.SetParents([]sessions.ParentRec{
		{Child: "worker-a", Parent: "boss", ParentID: "o"},
		{Child: "worker-b", Parent: "boss", ParentID: "o"},
		{Child: "worker-c", Parent: "boss", ParentID: "o"},
	}); err != nil {
		t.Fatal(err)
	}
	addAs(t, "worker-a", "", "alpha task", "", "")
	addAs(t, "worker-b", "", "beta task", "", "")
	for i := range 8 {
		addAs(t, "worker-c", "", fmt.Sprintf("gamma task %d", i+1), "", "")
	}
	m.lastScan = map[string]sessions.LiveSession{
		"wa": {PID: 5, Stat: sessions.SessionStat{Name: "worker-a"}},
		"wb": {PID: 6, Stat: sessions.SessionStat{Name: "worker-b"}},
	}
	m.noteRunningNames()
	m.launchLoaded = false
	m.reloadParents()
	m.reloadLists()
	if cell := m.todoCell(m.filtered[m.cursor].conv, false); cell != "☐ +10" {
		t.Errorf("the summary line counts the closed child's items too: %q", cell)
	}
	m.height = 60
	m = openPop(m)
	v := strip2(m.View())
	if !strings.Contains(v, "todos 10") || !strings.Contains(v, "─ from children · 10 open on 3 sessions ─") || !strings.Contains(v, "1/10") {
		t.Errorf("tab, heading and counter agree:\n%s", v)
	}
	if n := strings.Count(v, "☐ #"); n != 10 {
		t.Errorf("%d rows, want every one of the 10:\n%s", n, v)
	}
	if strings.Contains(v, "more on") {
		t.Errorf("nothing folded away:\n%s", v)
	}
	if !strings.Contains(v, "worker-c (closed) · 8 ") || !strings.Contains(v, "☐ #8 gamma task 8") || !strings.Contains(v, "worker-a · 1 ") {
		t.Errorf("running and closed children both listed, the closed one marked:\n%s", v)
	}
	// A short screen scrolls the same rows, the heading counting them all.
	m.height = 16
	for range 5 {
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyPgDown})
	}
	if v := strip2(m.View()); !strings.Contains(v, "10/10") || !strings.Contains(v, "› ☐ #8 gamma task 8") || !strings.Contains(v, "worker-c (closed) · #8") || strings.Contains(v, "message worker-c") {
		t.Errorf("the last row reachable on a short screen:\n%s", v)
	}
}

// words is n numbered words, "w01 w02 ...", text long enough to wrap.
func words(n int) string {
	var ws []string
	for i := range n {
		ws = append(ws, fmt.Sprintf("w%02d", i+1))
	}
	return strings.Join(ws, " ")
}

// setItem changes item id on boss's list as f says, as the list tools would.
func setItem(t *testing.T, list string, id int, f func(*sessions.Item)) {
	t.Helper()
	err := sessions.WithLists(func(l *sessions.ListsFile) bool {
		items := l.Sessions["boss"].List(list).Items
		for i := range items {
			if items[i].ID == id {
				f(&items[i])
			}
		}
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Every open item is drawn whole, wrapped under its text, highlighted or
// not; moving the highlight changes no row's height, and the highlighted one
// is marked on every line, not by colour or by being the only one expanded.
func TestListOpenItemsShownInFull(t *testing.T) {
	for _, width := range []int{42, 80, 140} {
		m := listModel(t)
		m.width, m.height = width, 90
		addAs(t, "boss", "", "first "+words(60)+" first_end", "", "")
		addAs(t, "boss", "", "second "+words(60)+" second_end", "", "")
		m = openPop(m)
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown}) // focus the first result
		v := strip2(m.View())
		for _, want := range []string{"› ☐ #1 first w01", "first_end", "  ☐ #2 second w01", "second_end"} {
			if !strings.Contains(v, want) {
				t.Fatalf("%d cols: no %q, both items whole:\n%s", width, want, v)
			}
		}
		l := m.linksView()
		if len(l.full[0]) < 3 || len(l.full[1]) < 3 {
			t.Fatalf("%d cols: long items take several lines: %q", width, l.full)
		}
		// Every line after an item's first starts under its text, after "☐ #1 ".
		indent := ansi.StringWidth("☐ #1 ")
		for i, mark := range []string{"│ ", "  "} {
			for _, line := range l.full[i][1:] {
				plain := ansi.Strip(line)
				rest, ok := strings.CutPrefix(plain, mark+strings.Repeat(" ", indent))
				if !ok || strings.HasPrefix(rest, " ") {
					t.Errorf("%d cols: line %q isn't %q and the text's indent", width, plain, mark)
				}
				if w := ansi.StringWidth(plain); w > l.width {
					t.Errorf("%d cols: line %q is %d wide, over %d", width, plain, w, l.width)
				}
			}
		}
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
		after := m.linksView()
		if m.linksCursor != 1 || !slices.Equal(after.disp, l.disp) || after.start != l.start {
			t.Errorf("%d cols: moving the highlight moved the rows: %v then %v", width, l.disp, after.disp)
		}
		if v := strip2(m.View()); !strings.Contains(v, "  ☐ #1 first w01") || !strings.Contains(v, "› ☐ #2 second w01") || !strings.Contains(v, "first_end") {
			t.Errorf("%d cols: ↓ moves only the mark:\n%s", width, v)
		}
	}
}

// fullListModel is boss with an open, a linked and assigned, a blocked and
// two closed todos, a closed idea, and a child's long, linked item.
func fullListModel(t *testing.T) model {
	t.Helper()
	m := listModel(t)
	oldP := sessions.ParentsPath
	dir := t.TempDir()
	sessions.ParentsPath = func() string { return filepath.Join(dir, "launch-parents.json") }
	t.Cleanup(func() { sessions.ParentsPath = oldP })
	if err := sessions.SetParents([]sessions.ParentRec{{Child: "kid", Parent: "boss", ParentID: "o"}}); err != nil {
		t.Fatal(err)
	}
	addAs(t, "boss", "", "paint "+words(30)+" paint_end", "", "")
	addAs(t, "boss", "", "sweep "+words(30)+" sweep_end", "https://example.com/sweep", "worker-a")
	addAs(t, "boss", "", "mow "+words(30)+" mow_end", "", "")
	addAs(t, "boss", "", "rake "+words(30)+" rake_end", "", "")
	addAs(t, "boss", "", "prune "+words(30)+" prune_end", "", "")
	addAs(t, "boss", "ideas", "shelve "+words(30)+" shelve_end", "", "")
	addAs(t, "kid", "", "water "+words(30)+" water_end", "https://example.com/water", "")
	setItem(t, "todos", 3, func(it *sessions.Item) {
		it.BlockedBy = []sessions.Blocker{{Text: "dry weather", At: time.Now()}}
	})
	me, o := sessions.ListActor{Name: "boss"}, sessions.ListOwner{Name: "boss", ID: "o"}
	if _, err := sessions.TickItem(me, o, 4, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := sessions.CancelItem(me, o, 5, "no time", time.Now()); err != nil {
		t.Fatal(err)
	}
	o.List = "ideas"
	if _, err := sessions.TickItem(me, o, 1, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	m.launchLoaded = false
	m.reloadParents()
	m.reloadLists()
	return m
}

// Todos split into views. Each open item keeps its details. Other
// lists retain their disclosure for finished work.
func TestListFullItemsAndClosedOnes(t *testing.T) {
	for _, width := range []int{42, 140} {
		m := fullListModel(t)
		m.width, m.height = width, 120
		m = openPop(m)
		m.switchTab("list:todos")
		v := strip2(m.View())
		for _, want := range []string{"paint_end", "sweep_end", "water_end", "link https://", "assigned to", "@worker-a", "from children"} {
			if !strings.Contains(v, want) {
				t.Errorf("%d cols: no %q:\n%s", width, want, v)
			}
		}
		if strings.Contains(v, "rake") || strings.Contains(v, "prune") || strings.Contains(v, "mow_end") || len(m.linksShown()) != 3 {
			t.Errorf("other statuses leaked into ready work")
		}
		m.switchTab(tabListPrefix + blockedKey)
		if v := strip2(m.View()); !strings.Contains(v, "mow_end") || !strings.Contains(v, "blocked by") {
			t.Error("hidden blocker detail")
		}
		for status, end := range map[string]string{doneKey: "rake_end", cancelledKey: "prune_end"} {
			m.switchTab(tabListPrefix + status)
			if l := m.linksView(); len(l.shown) != 1 || l.lines(0) < 3 || !strings.Contains(strip2(m.View()), end) {
				t.Errorf("%d cols: %s detail", width, status)
			}
		}
		m.switchTab("list:ideas")
		if rows := m.linksShown(); len(rows) != 1 || rows[0].text != "▸ 1 finished" {
			t.Errorf("%d cols: closed ideas fold too: %+v", width, rows)
		}
	}
}

// A list tab uses the popup's width: an item's text starts within a few cells
// of the left edge and everything under it hangs there too, a child's items
// like the session's own, and the child is named once, over its items,
// however many it has. At every width the popup fits the screen.
func TestListTabUsesItsWidth(t *testing.T) {
	const kid = "a-child-with-quite-a-name"
	for _, width := range []int{50, 80, 140, 220} {
		m := listModel(t)
		oldP := sessions.ParentsPath
		dir := t.TempDir()
		sessions.ParentsPath = func() string { return filepath.Join(dir, "launch-parents.json") }
		t.Cleanup(func() { sessions.ParentsPath = oldP })
		if err := sessions.SetParents([]sessions.ParentRec{{Child: kid, Parent: "boss", ParentID: "o"}}); err != nil {
			t.Fatal(err)
		}
		addAs(t, "boss", "", "own "+words(60), "https://example.com/own", "")
		for i := range 3 {
			addAs(t, kid, "", fmt.Sprintf("task%d %s", i+1, words(60)), "https://example.com/kid", "")
		}
		m.launchLoaded = false
		m.reloadParents()
		m.reloadLists()
		m.width, m.height = width, 90
		m = openPop(m)
		l := m.linksView()
		if want := min(width-8, linksMaxWidth); l.width != want {
			t.Errorf("%d cols: %d wide inside, want %d", width, l.width, want)
		}
		v := strip2(m.linksPopup())
		if n := strings.Count(v, kid); n != 1 || !strings.Contains(v, kid+" (closed) · 3 ") {
			t.Errorf("%d cols: the child named %d times, want once over its items:\n%s", width, n, v)
		}
		for _, row := range strings.Split(v, "\n") {
			if w := ansi.StringWidth(row); w > width {
				t.Errorf("%d cols: a popup row is %d wide: %q", width, w, row)
			}
		}
		for i, full := range l.full {
			for r, line := range full {
				text := strings.TrimLeft(ansi.Strip(line), " ›│☐#0123456789")
				if at := ansi.StringWidth(ansi.Strip(line)) - ansi.StringWidth(text); at > 8 {
					t.Errorf("%d cols: item %d line %d starts at column %d: %q", width, i, r, at, ansi.Strip(line))
				}
			}
		}
		// Up to the child's first item from below, both headings come with it.
		m.height = 24
		m.linksNavigating = true
		for range 3 {
			m.moveLinks(1)
		}
		for range 2 {
			m.moveLinks(-1)
		}
		if l := m.linksView(); l.curLines()+2 <= l.rows && !strings.Contains(strip2(m.linksPopup()), "─ from children") {
			t.Errorf("%d cols: the headings stay off screen:\n%s", width, strip2(m.linksPopup()))
		}
	}
}

// A click on any open item's link line opens it and takes the cursor there;
// one elsewhere on the item only takes the cursor.
func TestListClickOnFullItem(t *testing.T) {
	m := fullListModel(t)
	m.width, m.height = 140, 90
	m = openPop(m)
	at := func(m model, text string) (x, y int) {
		for row, l := range strings.Split(strip2(m.View()), "\n") {
			if i := strings.Index(l, text); i >= 0 {
				return ansi.StringWidth(l[:i]) + 1, row
			}
		}
		t.Fatalf("no %q on screen", text)
		return 0, 0
	}
	click := func(m model, text string) model {
		x, y := at(m, text)
		return m.linksMouse(tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	}
	selected := click(m, "sweep_end")
	if next := pressKey(selected, tea.KeyDown); next.linksCursor != 2 || next.linksShown()[next.linksCursor].from != "kid" {
		t.Errorf("Down after the second row click should reach the child, got row %d", next.linksCursor)
	}
	if prev := pressKey(selected, tea.KeyUp); prev.linksCursor != 0 {
		t.Errorf("Up after the second row click should reach the first task, got row %d", prev.linksCursor)
	}
	if got := click(m, "sweep_end"); got.linksCursor != 1 || got.linkPending != "" {
		t.Errorf("a click on its last text line highlights it: %d %q", got.linksCursor, got.linkPending)
	}
	if got := click(m, "https://example.com/sweep"); got.linksCursor != 1 || got.linkPending != "https://example.com/sweep" {
		t.Errorf("a click on its link opens it: %d %q", got.linksCursor, got.linkPending)
	}
	if got := click(m, "https://example.com/water"); got.linksCursor != 2 || got.linkPending != "https://example.com/water" {
		t.Errorf("a child's too: %d %q", got.linksCursor, got.linkPending)
	}
	for _, heading := range []string{"from children", "kid (closed)"} {
		if got := click(m, heading); got.linksCursor != 0 || got.linkPending != "" || !got.linksOpen {
			t.Errorf("heading %q does nothing: %d %q", heading, got.linksCursor, got.linkPending)
		}
	}
}

// Paging counts drawn lines: every line of a list of tall items, some taller
// than the popup, comes into view on the way down and on the way up. A
// scrollbar click puts the view where it was clicked, the cursor in it.
func TestListPagingAndScrollbarByLines(t *testing.T) {
	m := listModel(t)
	m.width, m.height = 80, 16
	for i := range 12 {
		n := 25
		if i == 5 {
			n = 110 // an older ccs took 500 characters
		}
		addAs(t, "boss", "", fmt.Sprintf("item %02d %s", i+1, words(n)), "", "")
	}
	m = openPop(m)
	l := m.linksView()
	total := len(l.disp)
	if total <= 12 || l.lines(5) <= l.rows {
		t.Fatalf("%d lines, item 6 takes %d of %d rows", total, l.lines(5), l.rows)
	}
	for _, k := range []tea.KeyType{tea.KeyPgDown, tea.KeyPgUp} {
		seen := map[int]bool{}
		for range 40 {
			l := m.linksView()
			for r := l.start; r < l.end; r++ {
				seen[r] = true
			}
			m, _ = key(m, tea.KeyMsg{Type: k})
		}
		want := 11
		if k == tea.KeyPgUp {
			want = 0
		}
		if m.linksCursor != want {
			t.Errorf("%v ends on row %d, want %d", k, m.linksCursor, want)
		}
		if k == tea.KeyPgDown && len(seen) != total {
			t.Errorf("paging down showed %d of %d lines", len(seen), total)
		}
	}
	for start := range total - l.rows + 1 {
		m.linksCursor, m.linksTop, m.linksSub = 0, 0, 0
		m.scrollLinksTo(start)
		got := m.linksView()
		if got.at >= got.end || got.at+got.curLines() <= got.start {
			t.Fatalf("scrolled to %d, the cursor is out of view", start)
		}
		if off := got.start - start; off > l.lines(0) || -off > l.lines(0) {
			t.Errorf("scrolled to %d, the view starts at %d", start, got.start)
		}
	}
	if l := m.linksView(); l.end != total {
		t.Errorf("the bottom of the scrollbar shows the end: %d of %d", l.end, total)
	}
}

// Open items are wrapped once, not on every frame; a change of width or of
// what an item says draws it again.
func TestListFullItemsKept(t *testing.T) {
	m := fullListModel(t)
	m = openPop(m)
	a, b := m.linksView(), m.linksView()
	if &a.full[1][0] != &b.full[1][0] {
		t.Error("the same item wrapped again")
	}
	m.width = 60
	if c := m.linksView(); len(c.full[1]) <= len(a.full[1]) {
		t.Errorf("narrower, it takes more lines: %d then %d", len(a.full[1]), len(c.full[1]))
	}
	m.lastScan = map[string]sessions.LiveSession{"k": {Stat: sessions.SessionStat{Name: "kid"}}}
	m.noteRunningNames()
	if v := strip2(m.View()); strings.Contains(v, "kid (closed)") {
		t.Errorf("a child that started again still reads closed:\n%s", v)
	}
}

func BenchmarkListTabFrame(b *testing.B) {
	var m model
	m.width, m.height = 140, 50
	m.linksTab = "list:todos"
	m.listPop = newListPopup(sessions.ListOwner{Name: "root"})
	l := &sessions.List{}
	for i := range 500 {
		l.Items = append(l.Items, sessions.Item{ID: i + 1, Text: words(60), Link: "https://example.com/x"})
	}
	m.lists.Sessions = map[string]*sessions.SessionLists{"root": {Lists: map[string]*sessions.List{"todos": l}}}
	b.ReportAllocs()
	for b.Loop() {
		if len(m.linksView().disp) < 1000 {
			b.Fatal("items not in full")
		}
	}
}

// Under an item's text drawn in full, dim, what a one-line row hides: its
// link, what blocks it, its assignee, when it was ticked, only those it has.
func TestExpandItemShowsOnlyItsFields(t *testing.T) {
	plain := func(lines []string) string { return ansi.Strip(strings.Join(lines, "\n")) }
	bare := sessions.Item{ID: 1, Text: "just text"}
	lines, link := expandItem(&listDetail{lead: "☐ #1 ", item: bare}, 60, true)
	if len(lines) != 1 || link != -1 || strings.TrimRight(plain(lines), " ") != "› ☐ #1 just text" {
		t.Errorf("an item with nothing else is its text: %q, link line %d", plain(lines), link)
	}
	now := time.Now()
	full := sessions.Item{ID: 2, Text: "with everything", Link: "https://github.com/o/r/pull/9", Assignee: "worker-a",
		BlockedBy: []sessions.Blocker{{Text: "reviewer approval", At: now}}}
	lines, link = expandItem(&listDetail{lead: "☐ #2 ", item: full}, 60, true)
	got := plain(lines)
	for _, want := range []string{"link https://github.com/o/r/pull/9", `blocked by "reviewer approval"`, "assigned to @worker-a"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	if link < 0 || !strings.Contains(ansi.Strip(lines[link]), "link ") || !strings.Contains(lines[link], "\033]8;;https://github.com/o/r/pull/9") {
		t.Errorf("the link line is a terminal link: %d %q", link, lines[link])
	}
	if strings.Contains(got, "ticked") {
		t.Errorf("an open item has no ticked line:\n%s", got)
	}
	done := sessions.Item{ID: 3, Text: "finished", Done: now, DoneBy: "boss", BlockedBy: full.BlockedBy}
	got = plain(func() []string { l, _ := expandItem(&listDetail{lead: "☒ #3 ", item: done}, 60, false); return l }())
	if !strings.Contains(got, "ticked "+now.Format("Mon 2 Jan 15:04")) || !strings.Contains(got, "by boss") || strings.Contains(got, "blocked") || strings.Contains(got, "link") {
		t.Errorf("a done item says when it was ticked, and nothing blocks it:\n%s", got)
	}
}

// An open item's detail lines keep their labels dim but draw the values in
// colour (the link as the preview's links, what blocks it amber, the
// assignee in the normal colour), so they never look like the done items'
// grey; a done item's detail lines stay all grey.
func TestExpandItemDetailColours(t *testing.T) {
	now := time.Now()
	open := sessions.Item{ID: 8, Text: "open one", Link: "https://example.com/x", Assignee: "worker-a",
		BlockedBy: []sessions.Blocker{{Text: "a review", At: now}}}
	lines, link := expandItem(&listDetail{lead: "☐ #8 ", item: open}, 60, false)
	find := func(lines []string, word string) string {
		for _, l := range lines {
			if strings.Contains(ansi.Strip(l), word) {
				return l
			}
		}
		t.Fatalf("no line with %q in %q", word, lines)
		return ""
	}
	if l := lines[link]; !strings.Contains(l, "\033[90mlink\033[39m \033[94;4m\033]8;;https://example.com/x") || !strings.Contains(l, "\033[24;39m") {
		t.Errorf("the link line: dim label, then the link styled as the preview's: %q", l)
	}
	if l := find(lines, "blocked by"); !strings.Contains(l, "\033[90mblocked by\033[39m\033["+blockedColour+"m \"a review\"") {
		t.Errorf("what blocks it is amber after a dim label: %q", l)
	}
	if l := find(lines, "assigned to"); !strings.Contains(l, "\033[90massigned to\033[39m @worker-a") {
		t.Errorf("the assignee is in the normal colour after a dim label: %q", l)
	}
	done := sessions.Item{ID: 3, Text: "finished", Link: "https://example.com/y", Assignee: "worker-a", Done: now, DoneBy: "boss"}
	dl, dlink := expandItem(&listDetail{lead: "☒ #3 ", item: done}, 60, false)
	for _, l := range dl[1:] {
		body := strings.TrimLeft(l, " ")
		if !strings.HasPrefix(body, "\033[90m") || strings.Contains(l, "\033[39m") || strings.Contains(l, "\033[94;4m") {
			t.Errorf("a done item's detail line is grey throughout: %q", l)
		}
	}
	if dl[dlink] == lines[link] || find(dl, "assigned to") == find(lines, "assigned to") {
		t.Errorf("open and done detail lines must differ in style")
	}
}

// A narrow popup still draws the whole item, every line within its width,
// at the narrowest the popup gets too.
func TestExpandItemNarrow(t *testing.T) {
	it := sessions.Item{ID: 1, Text: "a " + words(30) + " tail-end"}
	for _, lead := range []string{"☐ #1 ", "☐ #12345 "} {
		lines, _ := expandItem(&listDetail{lead: lead, item: it}, 29, true)
		got := ansi.Strip(strings.Join(lines, "\n"))
		if !strings.Contains(got, "tail-end") || !strings.Contains(got, "w30") {
			t.Errorf("lead %q: not whole:\n%s", lead, got)
		}
		for _, l := range lines {
			if w := ansi.StringWidth(ansi.Strip(l)); w > 29 {
				t.Errorf("lead %q: %q is %d wide", lead, ansi.Strip(l), w)
			}
		}
	}
	m := listModel(t)
	m.width = 38 // the popup's narrowest, 30 columns of text
	addAs(t, "boss", "", it.Text, "", "")
	m = openPop(m)
	if v := strip2(m.View()); !strings.Contains(v, "tail-end") {
		t.Errorf("a narrow popup draws it whole:\n%s", v)
	}
}

// The view follows the highlighted item so all its lines are in view, and
// one taller than the list scrolls within itself before the cursor moves on.
func TestListExpandedItemStaysInView(t *testing.T) {
	m := listModel(t)
	m.width, m.height = 80, 30
	for i := range 30 {
		text := fmt.Sprintf("item %02d", i+1)
		if i == 19 {
			text = "long " + words(80) + " long-end"
		}
		addAs(t, "boss", "", text, "", "")
	}
	m = openPop(m)
	for range 20 {
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	}
	if v := strip2(m.View()); m.linksCursor != 19 || !strings.Contains(v, "› ☐ #20 long w01") || !strings.Contains(v, "long-end") {
		t.Errorf("the long item's first and last lines in view:\n%s", v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	if v := strip2(m.View()); m.linksCursor != 20 || !strings.Contains(v, "long-end") || !strings.Contains(v, "› ☐ #21 item 21") {
		t.Errorf("moving on leaves it whole:\n%s", v)
	}

	// A list with three rows: the item scrolls within itself.
	m.height = 13
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyUp})
	l := m.linksView()
	if !l.overflows() || m.linksCursor != 19 {
		t.Fatalf("rows %d, item %d lines", l.rows, l.curLines())
	}
	if v := strip2(m.View()); !strings.Contains(v, "› ☐ #20 long w01") || strings.Contains(v, "long-end") {
		t.Errorf("it opens at its start:\n%s", v)
	}
	steps := l.curLines() - l.rows
	for range steps {
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	}
	if v := strip2(m.View()); m.linksCursor != 19 || !strings.Contains(v, "long-end") {
		t.Errorf("↓ reads it to its end, the cursor staying on it (sub %d):\n%s", m.linksSub, v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	if m.linksCursor != 20 || m.linksSub != 0 {
		t.Errorf("past its end ↓ moves on: cursor %d, sub %d", m.linksCursor, m.linksSub)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyUp})
	if v := strip2(m.View()); m.linksCursor != 19 || !strings.Contains(v, "long w01") {
		t.Errorf("↑ back onto it shows its start:\n%s", v)
	}
}

// A blocked open item says so on its row, in words as well as the box's
// colour, so it reads with NO_COLOR, and by what under its text.
func TestListBlockedItemsMarked(t *testing.T) {
	m := listModel(t)
	addAs(t, "boss", "", "free to do", "", "")
	addAs(t, "boss", "", "waits on a review", "", "")
	setItem(t, "todos", 2, func(it *sessions.Item) {
		it.BlockedBy = []sessions.Blocker{{Text: "reviewer approval", At: time.Now()}}
	})
	m = openPop(m)
	var blocked, free string
	for _, r := range append(m.listTabRows("todos"), m.listTabRows(blockedKey)...) {
		if strings.Contains(r.text, "waits on a review") {
			blocked = r.text
		} else {
			free = r.text
		}
	}
	if !strings.Contains(ansi.Strip(blocked), "☐ #2 blocked · waits on a review") || !strings.Contains(blocked, "\033["+blockedColour+"m☐") {
		t.Errorf("blocked row %q", blocked)
	}
	if strings.Contains(ansi.Strip(free), "blocked") {
		t.Errorf("free row %q", free)
	}
	if got := repaint(blocked, true, nil); !strings.Contains(ansi.Strip(got), "blocked ·") || strings.Contains(got, blockedColour) {
		t.Errorf("with NO_COLOR the word stays and the colour goes: %q", got)
	}
	m = pressKey(m, tea.KeyRight)
	if v := strip2(m.linksPopup()); !strings.Contains(v, "› ☐ #2 waits on a review") || !strings.Contains(v, `blocked by "reviewer approval"`) || strings.Contains(v, "blocked ·") {
		t.Errorf("in full, its own line says what blocks it, once:\n%s", v)
	}
	if lines := ansi.Strip(strings.Join(m.todoLines(m.filtered[m.cursor].conv, 100), "\n")); !strings.Contains(lines, "☐ blocked · waits on a review") {
		t.Errorf("the preview's Todos block marks it too:\n%s", lines)
	}
}

// Enter on a highlighted item with a link opens it; one without does nothing.
func TestListEnterOpensItemLink(t *testing.T) {
	m := listModel(t)
	addAs(t, "boss", "", "no link", "", "")
	addAs(t, "boss", "", "has a link", "https://github.com/o/r/pull/7", "")
	m = openPop(m)
	if _, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil {
		t.Error("enter on an item with no link does nothing")
	}
	if v := strip2(m.View()); strings.Contains(v, "open its link") {
		t.Errorf("no link, no enter hint:\n%s", v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown}) // focus the first result
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	if v := strip2(m.View()); !strings.Contains(v, "open its link") {
		t.Errorf("enter offered for its link:\n%s", v)
	}
	var opened []string
	old := openURL
	openURL = func(u string) error { opened = append(opened, u); return nil }
	t.Cleanup(func() { openURL = old })
	_, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("enter opens its link")
	}
	cmd()
	if len(opened) != 1 || opened[0] != "https://github.com/o/r/pull/7" {
		t.Errorf("opened %q", opened)
	}
}

// A cancelled item shows in ^O with its own mark, ⊘, not colour alone, its
// text dim; highlighted, its details say when it was cancelled, by whom and
// why. The tab stays view-only: it still says to message the session.
func TestListCancelledItemDrawn(t *testing.T) {
	m := listModel(t)
	o := sessions.ListOwner{Name: "boss", ID: "o"}
	me := sessions.ListActor{Name: "boss"}
	for _, s := range []string{"paint the fence", "sweep the yard", "mow the lawn"} {
		if _, err := sessions.AddItem(me, o, s, "", "", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Now()
	if _, err := sessions.CancelItem(me, o, 2, "superseded by #3", at); err != nil {
		t.Fatal(err)
	}
	sessions.TickItem(me, o, 3, false, at)
	m.reloadLists()
	conv := m.filtered[m.cursor].conv
	block := ansi.Strip(strings.Join(m.todoLines(conv, 100), "\n"))
	if !strings.Contains(block, "1 done · 1 cancelled") {
		t.Errorf("todos block counts cancelled apart:\n%s", block)
	}
	m = openPop(m)
	m.switchTab("list:todos")
	if rows := m.linksShown(); len(rows) != 1 || rows[0].item.item.ID != 1 {
		t.Fatalf("mixed %v", rows)
	}
	m.switchTab(tabListPrefix + cancelledKey)
	m.linksInput.SetValue("sweep")
	if rows := m.linksShown(); len(rows) != 1 || rows[0].item.item.ID != 2 {
		t.Fatalf("cancelled match: %v", rows)
	}
	m.linksInput.SetValue("absent")
	if len(m.linksShown()) != 0 {
		t.Fatal("empty filter result has a disclosure")
	}
	m.linksInput.SetValue("")
	m.listsLoaded = false
	m.reloadLists()
	if rows := m.linksShown(); len(rows) != 1 || !rows[0].item.item.IsCancelled() {
		t.Fatalf("refresh: %v", rows)
	}
	rows := append(m.listTabRows("todos"), m.listTabRows(doneKey)...)
	rows = append(rows, m.listTabRows(cancelledKey)...)
	var all []string
	for _, r := range rows {
		all = append(all, ansi.Strip(r.text))
		if b := boxNotSpaced(r.text); b != "" {
			t.Errorf("row %q: box then %q", ansi.Strip(r.text), b)
		}
	}
	joined := strings.Join(all, "\n")
	for _, want := range []string{"☐ #1 paint the fence", "⊘ #2 sweep the yard", "☒ #3 mow the lawn"} {
		if !strings.Contains(joined, want) {
			t.Errorf("no %q in:\n%s", want, joined)
		}
	}
	for _, r := range rows {
		if strings.Contains(r.text, "sweep the yard") && !strings.Contains(r.text, "\033[90msweep the yard") {
			t.Errorf("a cancelled item's text is dim: %q", r.text)
		}
	}
	it := savedList(sessions.DefaultList).Sorted()[1]
	got := ansi.Strip(strings.Join(func() []string { l, _ := expandItem(&listDetail{lead: "⊘ #2 ", item: it}, 60, true); return l }(), "\n"))
	for _, want := range []string{"cancelled " + at.Format("Mon 2 Jan 15:04"), "by boss", "reason: superseded by #3"} {
		if !strings.Contains(got, want) {
			t.Errorf("details lack %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "ticked") {
		t.Errorf("a cancelled item called ticked:\n%s", got)
	}
	if v := strip2(m.View()); !strings.Contains(v, listChangeHint) {
		t.Errorf("the tab no longer says how lists change:\n%s", v)
	}
}

func TestListTabSnapshot(t *testing.T) {
	m := listModel(t)
	m.listPop = newListPopup(sessions.ListOwner{Name: "boss", ID: "o"})
	m.listTabCount("todos")
	if _, err := sessions.AddItem(sessions.ListActor{Name: "boss"}, m.listPop.owner, "first", "", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	m.reloadLists()
	if m.listTabCount("todos") != 1 {
		t.Fatal("stale list")
	}
	oldPath := sessions.ParentsPath
	dir := t.TempDir()
	sessions.ParentsPath = func() string { return filepath.Join(dir, "parents.json") }
	t.Cleanup(func() { sessions.ParentsPath = oldPath })
	if err := sessions.SetParents([]sessions.ParentRec{{Child: "leaf", ChildID: "l", Parent: "old", ParentID: "o"}}); err != nil {
		t.Fatal(err)
	}
	m.lists.Sessions["previous"] = &sessions.SessionLists{OwnerID: "l", Lists: map[string]*sessions.List{"todos": {Items: []sessions.Item{{ID: 1, Text: "second"}}}}}
	m.reloadParents()
	if m.listTabCount("todos") != 2 {
		t.Fatal("renamed child missing")
	}
	rows := m.listTabRows("todos")
	if len(rows) != 2 || rows[0].from != "" || rows[1].from != "leaf" || rows[1].group != "leaf (closed)" {
		t.Fatalf("rows %+v", rows)
	}
	m.lastScan = map[string]sessions.LiveSession{"l": {Stat: sessions.SessionStat{Name: "leaf"}}}
	m.noteRunningNames()
	cached := m.listTabData("todos")
	m.noteRunningNames() // the next live tick, with no name changed
	if m.listTabRows("todos")[1].group != "leaf" || m.listTabCount("ideas") != 0 || m.listTabData("todos") != cached {
		t.Fatal("live label or tab reuse")
	}
	m.listPop.owner.ID = "other"
	if m.listTabCount("todos") != 1 {
		t.Fatal("wrong parent identity")
	}
}

func BenchmarkListTabScroll(b *testing.B) {
	var m model
	m.listPop = newListPopup(sessions.ListOwner{Name: "root"})
	m.launchRecs.Parents = make(map[string]sessions.ParentRec)
	m.lists.Sessions = make(map[string]*sessions.SessionLists)
	for i := range 1000 {
		name := fmt.Sprintf("leaf-%04d", i)
		m.launchRecs.Parents[name] = sessions.ParentRec{Child: name, ChildID: name, Parent: "root"}
		m.lists.Sessions["old-"+name] = &sessions.SessionLists{OwnerID: name, Lists: map[string]*sessions.List{"todos": {Items: []sessions.Item{{ID: 1, Text: "water plants"}}}}}
	}
	for _, cold := range []bool{true, false} {
		b.Run(fmt.Sprintf("reload=%t", cold), func(b *testing.B) {
			if m.listTabCount("todos") != 1000 {
				b.Fatal("missing rows")
			}
			b.ReportAllocs()
			for b.Loop() {
				if cold {
					m.resetListTabs()
				}
				if len(m.listTabRows("todos")) != m.listTabCount("todos") {
					b.Fatal("count mismatch")
				}
			}
		})
	}
}

var trailing = regexp.MustCompile(`(?m) +$`) // the fill of the highlighted row

// An item's notes are drawn dim under it while it's highlighted, last, so
// its other lines stay put; otherwise a mark says there are some. The filter
// finds them either way, and the preview's Todos block never shows them.
func TestListNotesUnderTheHighlighted(t *testing.T) {
	for _, width := range []int{42, 80, 120} {
		m := listModel(t)
		m.width, m.height = width, 40
		addAs(t, "boss", "", "Ship the release", "https://example.com/r", "")
		addAs(t, "boss", "", "Water the plants", "", "")
		setItem(t, "todos", 1, func(it *sessions.Item) { it.Notes = "commit abc\n\nthen " + words(30) + " notes_end" })
		m = openPop(m)
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
		l := m.linksView()
		lines := func(m model) int { l := m.linksView(); return l.end - l.start + l.pad } // the key hints may wrap when narrow
		tall := lines(m)
		on := trailing.ReplaceAllString(ansi.Strip(strings.Join(l.full[0], "\n")), "")
		if !strings.Contains(on, "› ☐ #1 Ship the release\n│      link https://example.com/r\n│      notes commit abc\n") || !strings.Contains(on, "notes_end") || strings.Contains(on, "·") {
			t.Errorf("%d cols: highlighted:\n%s", width, on)
		}
		for _, line := range l.full[0] {
			if w := ansi.StringWidth(line); w > l.width {
				t.Errorf("%d cols: %q is %d wide", width, ansi.Strip(line), w)
			}
			if strings.Contains(line, "w01") && !strings.Contains(line, detailDim) {
				t.Errorf("%d cols: notes aren't dim: %q", width, line)
			}
		}
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
		if lines(m) != tall || m.linksView().pad == 0 {
			t.Errorf("%d cols: the list changed height with the notes: %d then %d", width, tall, lines(m))
		}
		off := ansi.Strip(strings.Join(m.linksView().full[0], "\n"))
		if off != "  ☐ #1 Ship the release · notes\n       link https://example.com/r" {
			t.Errorf("%d cols: not highlighted:\n%s", width, off)
		}
		if v := strip2(strings.Join(m.todoLines(m.filtered[m.cursor].conv, 100), "\n")); strings.Contains(v, "commit") || strings.Contains(v, "notes") {
			t.Errorf("%d cols: the Todos block has titles only:\n%s", width, v)
		}
		if m = listType(m, "abc"); len(m.linksShown()) != 1 {
			t.Errorf("%d cols: the filter finds notes: %+v", width, m.linksShown())
		}
	}
}

// A clicked item stays under the pointer when the notes above it go.
func TestListClickHoldsTheRow(t *testing.T) {
	m := listModel(t)
	m.width, m.height = 80, 24
	for i := range 20 {
		addAs(t, "boss", "", fmt.Sprintf("item %02d", i+1), "", "")
	}
	setItem(t, "todos", 10, func(it *sessions.Item) { it.Notes = "one\ntwo\nthree" })
	m = openPop(m)
	m.linksCursor, m.linksTop = 9, 5
	l := m.linksView()
	at := l.first[11] - l.start
	m.openLinkAt(11)
	if l := m.linksView(); m.linksCursor != 11 || l.at-l.start != at {
		t.Errorf("row %d moved to %d", at, l.at-l.start)
	}
}

// A renamed child is listed under its new name, running, and a renamed
// parent still counts what's below it; the trees are worked out again when
// a name changes, not on every live tick.
func TestListTreeFollowsRename(t *testing.T) {
	m := listModel(t)
	oldP := sessions.ParentsPath
	dir := t.TempDir()
	sessions.ParentsPath = func() string { return filepath.Join(dir, "launch-parents.json") }
	t.Cleanup(func() { sessions.ParentsPath = oldP })
	conv := m.filtered[m.cursor].conv
	if err := sessions.SetParents([]sessions.ParentRec{{Child: "kid", ChildID: "k", Parent: "boss-before", ParentID: conv.SessionID}}); err != nil {
		t.Fatal(err)
	}
	addAs(t, "kid", "", "kid task", "", "")
	scan := func(name string) {
		m.lastScan = map[string]sessions.LiveSession{"k": {PID: 5, Stat: sessions.SessionStat{Name: name}}}
		m.noteRunningNames()
	}
	scan("kid")
	m.launchLoaded = false
	m.reloadParents()
	m.reloadLists()
	if cell := m.todoCell(conv, false); cell != "☐ +1" {
		t.Errorf("a renamed parent's count: %q", cell)
	}
	scan("kid-new")
	m = openPop(m)
	if v := strip2(m.View()); !strings.Contains(v, "kid-new · 1 ") || strings.Contains(v, "(closed)") {
		t.Errorf("the child under its new name, running:\n%s", v)
	}
	m.treeTodos = map[string]int{"kept": 1}
	scan("kid-new")
	if m.treeTodos["kept"] != 1 {
		t.Error("the trees were worked out again with no name changed")
	}
}

func TestFilterCompletedTasksByReasonAndName(t *testing.T) {
	for _, tc := range []struct {
		tab, query string
		want       int
	}{
		{cancelledKey, "no time", 5}, {cancelledKey, "prune boss", 5}, {doneKey, "rake boss", 4},
	} {
		m := openPop(fullListModel(t))
		m.switchTab(tabListPrefix + tc.tab)
		m = listType(m, tc.query)
		if rows := m.linksShown(); len(rows) != 1 || rows[0].item.item.ID != tc.want {
			t.Errorf("search for %q in %s lost item %d", tc.query, tc.tab, tc.want)
		}
	}
}

func TestLinkedTodoPRState(t *testing.T) {
	for _, width := range []int{190, 100} {
		m := listModel(t)
		m.width, m.height = width, 54
		const url = "https://github.com/o/r/pull/7"
		addAs(t, "boss", "", "Check the patch", url, "")
		m.prs = map[string]github.PRInfo{url: {State: "OPEN", Checks: "FAILURE", AsOf: time.Now().Add(-time.Hour)}}
		m = openPop(m)
		v := strip2(m.View())
		for _, want := range []string{"checks failing", "as of", url} {
			if !strings.Contains(v, want) {
				t.Fatalf("missing %s: %s", want, v)
			}
		}
		modal, _ := m.webModal()
		web := strip2(strings.Join(modal, "\n"))
		if !strings.Contains(web, "checks failing") || !strings.Contains(web, url) {
			t.Fatal(web)
		}
		t.Log(web)
	}
}

func TestListDrawDoesNotReadPRFiles(t *testing.T) {
	old := state.SettingsPath
	dir := t.TempDir()
	state.SettingsPath = filepath.Join(dir, "settings.json")
	t.Cleanup(func() { state.SettingsPath = old })
	m := listModel(t)
	const url = "https://github.com/o/r/pull/7"
	addAs(t, "boss", "", "Check the patch", url, "")
	m = openPop(m)
	// Change both files after the snapshot. A frame must not notice, even
	// when the OS caches the bytes or doesn't maintain access times.
	files := []string{filepath.Join(dir, "pr-known.json"), github.PRWatchStatePath()}
	past := time.Unix(1000000000, 0)
	for i, path := range files {
		body := []string{`{"https://github.com/o/r/pull/7":{"info":{"state":"MERGED"},"at":"2025-01-02T00:00:00Z"}}`, `{}`}[i]
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, past, past); err != nil {
			t.Fatal(err)
		}
	}
	for range 100 {
		rows := m.listTabRows(todosKey)
		if len(rows) != 1 || rows[0].item.prState != "" {
			t.Fatalf("draw picked up a disk change: %+v", rows)
		}
	}
	for _, path := range files {
		var st unix.Stat_t
		if err := unix.Stat(path, &st); err != nil {
			t.Fatal(err)
		}
		if st.Atim.Sec != past.Unix() {
			t.Fatalf("drawing read %s", path)
		}
	}
	m.listPRs = m.listPRs.Refresh()
	if !strings.Contains(m.listTabRows(todosKey)[0].item.prState, "merged") {
		t.Fatal("refresh missed the new answer")
	}
}
