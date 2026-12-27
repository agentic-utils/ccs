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

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// resizeModel is three sessions on a 200-column terminal, whose default
// sidebar is 60 columns, with the settings file cleared.
func resizeModel(t *testing.T) model {
	t.Helper()
	saveSettings(settings{})
	t.Cleanup(func() { saveSettings(settings{}) })
	var convs []transcript.Conversation
	for i := range 3 {
		convs = append(convs, transcript.Conversation{SessionID: fmt.Sprint("s", i), Title: fmt.Sprint("session ", i), Cwd: "/p",
			LastTimestamp: time.Now().Add(-time.Duration(i) * time.Minute).Format(time.RFC3339),
			Messages:      []transcript.Message{{Role: "user", Text: fmt.Sprint("said-", i)}}})
	}
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 200, 30
	if m.sidebarWidth() != 60 {
		t.Fatalf("setup: the default on 200 columns is 60, got %d", m.sidebarWidth())
	}
	return m
}

func divMouse(m model, x, y int, action tea.MouseAction) model {
	return m.handleMouse(tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: action})
}

// A long session name and its marks fit the default on a ~170-column
// terminal.
func TestDefaultSidebarFitsALongTitle(t *testing.T) {
	title := "cloudflare-edge-secret-gateway"
	m := initialModel(buildItems([]transcript.Conversation{{SessionID: "s", Title: title, Cwd: "/p", IsCustomTitle: true}}), "", nil)
	m.width, m.height = 170, 30
	if m.sidebarWidth() != 56 {
		t.Fatalf("the default on 170 columns is 56, got %d", m.sidebarWidth())
	}
	r := m.sidebarRow(m.filtered[0], false, m.sidebarWidth())
	if !strings.Contains(strip2(r[0]), title) {
		t.Errorf("the whole title fits: %q", strip2(r[0]))
	}
}

// Dragging the divider moves it with the pointer, within bounds, snapping
// to the default near it; the release saves the width as an offset.
func TestDragTheDividerResizesTheSidebar(t *testing.T) {
	m := resizeModel(t)
	listTop, _, _ := m.listLayout()
	cursor := m.cursor

	m = divMouse(m, 60, listTop+1, tea.MouseActionPress)
	if !m.dragSidebar || m.cursor != cursor {
		t.Fatalf("a press on the divider starts a drag and selects nothing (drag %v, cursor %d)", m.dragSidebar, m.cursor)
	}
	m = divMouse(m, 75, listTop+1, tea.MouseActionMotion)
	if m.sidebarWidth() != 75 || m.paneWidth() != 200-75-1 || m.chatInput.Width != chatInputWidth(m.paneWidth()) {
		t.Errorf("the divider follows the pointer: sidebar %d, pane %d", m.sidebarWidth(), m.paneWidth())
	}
	for _, x := range []int{58, 59, 61, 62} {
		if m = divMouse(m, x, listTop+1, tea.MouseActionMotion); m.sidebarWidth() != 60 || m.sidebarOffset != 0 {
			t.Errorf("within two columns of the default (at %d) it snaps there, got %d", x, m.sidebarWidth())
		}
	}
	if m = divMouse(m, 57, listTop+1, tea.MouseActionMotion); m.sidebarWidth() != 57 {
		t.Errorf("three columns off the default doesn't snap, got %d", m.sidebarWidth())
	}
	if m = divMouse(m, 3, listTop+1, tea.MouseActionMotion); m.sidebarWidth() != listMinCols {
		t.Errorf("the list never goes under %d columns, got %d", listMinCols, m.sidebarWidth())
	}
	if m = divMouse(m, 190, listTop+1, tea.MouseActionMotion); m.sidebarWidth() != 200-1-previewMin {
		t.Errorf("the preview keeps %d columns, got sidebar %d", previewMin, m.sidebarWidth())
	}
	m = divMouse(m, 72, listTop+1, tea.MouseActionMotion)
	m = divMouse(m, 72, listTop+1, tea.MouseActionRelease)
	if m.dragSidebar || loadSettings().SidebarOffset != 12 {
		t.Errorf("the release ends the drag and saves the offset: drag %v, saved %d", m.dragSidebar, loadSettings().SidebarOffset)
	}
	v := strings.Split(m.View(), "\n")
	if cell := ansi.Strip(ansi.Cut(v[listTop+1], 72, 73)); cell != "│" && cell != "┃" {
		t.Errorf("the divider is drawn at the new width, got %q", cell)
	}
}

// A double-click on the divider puts the default back.
func TestDoubleClickTheDividerResets(t *testing.T) {
	m := resizeModel(t)
	m.sidebarOffset = 15
	listTop, _, _ := m.listLayout()
	m = divMouse(m, 75, listTop, tea.MouseActionPress)
	m = divMouse(m, 75, listTop, tea.MouseActionRelease)
	m = divMouse(m, 75, listTop, tea.MouseActionPress)
	if m.sidebarOffset != 0 || m.sidebarWidth() != 60 || m.dragSidebar {
		t.Errorf("back at the default: offset %d, width %d, drag %v", m.sidebarOffset, m.sidebarWidth(), m.dragSidebar)
	}
	m = divMouse(m, 60, listTop, tea.MouseActionRelease)
	if loadSettings().SidebarOffset != 0 {
		t.Errorf("the default is saved as no offset, got %d", loadSettings().SidebarOffset)
	}
	// Two presses far apart in time are two drags, not a double-click.
	m.sidebarOffset = 15
	m.dividerPressAt = time.Now().Add(-time.Second)
	if m = divMouse(m, 75, listTop, tea.MouseActionPress); m.sidebarOffset != 15 || !m.dragSidebar {
		t.Errorf("a slow second press starts a drag: offset %d", m.sidebarOffset)
	}
}

// ^T W is the keyboard's way: ←/→ a column, shift a big step that stops on
// the default, 0 the default, Enter saves and leaves. It owns the keyboard
// meanwhile, so letters never reach the search.
func TestResizeTheSidebarFromTheKeyboard(t *testing.T) {
	m := resizeModel(t)
	if !slices.ContainsFunc(m.shortcuts(), func(s [2]string) bool { return s[0] == "^T C" }) {
		t.Error("? help lists settings")
	}
	if slices.Contains(chordTPairs, "W") {
		t.Error("the ^T hint lists W")
	}
	m, _ = useSetting(m, "w")
	if !m.resizing {
		t.Fatal("^T W starts resizing")
	}
	if v := strip2(m.View()); !strings.Contains(v, "list width: 60 columns, the default") {
		t.Errorf("the header says the width and its keys:\n%s", v)
	}
	right, left := tea.KeyMsg{Type: tea.KeyRight}, tea.KeyMsg{Type: tea.KeyLeft}
	for range 3 {
		m, _ = key(m, right)
	}
	if m.sidebarWidth() != 63 {
		t.Errorf("→ widens a column at a time: %d", m.sidebarWidth())
	}
	if m, _ = key(m, tea.KeyMsg{Type: tea.KeyShiftLeft}); m.sidebarWidth() != 60 {
		t.Errorf("a big step stops on the default when it passes it: %d", m.sidebarWidth())
	}
	if m, _ = key(m, tea.KeyMsg{Type: tea.KeyShiftLeft}); m.sidebarWidth() != 55 {
		t.Errorf("shift+← narrows five: %d", m.sidebarWidth())
	}
	if m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("L")}); m.sidebarWidth() != 60 {
		t.Errorf("L is shift+→, stopping on the default: %d", m.sidebarWidth())
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("l")})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("l")})
	if m.sidebarWidth() != 62 || m.textInput.Value() != "" {
		t.Errorf("l is →, never typed into the search: width %d, search %q", m.sidebarWidth(), m.textInput.Value())
	}
	if m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("0")}); m.sidebarWidth() != 60 {
		t.Errorf("0 puts the default back: %d", m.sidebarWidth())
	}
	m, _ = key(m, left)
	if loadSettings().SidebarOffset != 0 {
		t.Error("nothing is saved until the mode ends")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.resizing || loadSettings().SidebarOffset != -1 {
		t.Errorf("Enter leaves and saves: resizing %v, saved %d", m.resizing, loadSettings().SidebarOffset)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("l")})
	if m.sidebarWidth() != 59 || m.textInput.Value() != "l" {
		t.Errorf("after the mode, keys type again: width %d, search %q", m.sidebarWidth(), m.textInput.Value())
	}
}

// ^T W with the list hidden says how to show it, and starts nothing.
func TestResizeRefusedWhileTheListIsHidden(t *testing.T) {
	m := resizeModel(t)
	m, _ = useSetting(m, "l")
	m, _ = useSetting(m, "w")
	if m.resizing || !strings.Contains(m.errorMsg, "^T C") {
		t.Errorf("refused with a note naming ^T L: resizing %v, %q", m.resizing, m.errorMsg)
	}
	if slices.ContainsFunc(m.shortcuts(), func(s [2]string) bool { return s[0] == "^T W" }) {
		t.Error("? help leaves ^T W out while the list is hidden")
	}
}

// The width is saved as an offset from the default, so a reload keeps it,
// a terminal of another width moves it with the default, and the default
// saves nothing at all.
func TestSavedSidebarWidthSurvivesAReloadAndAResize(t *testing.T) {
	m := resizeModel(t)
	m.setSidebarWidth(70, 0)
	saveSettings(m.settings())
	again := resizeModel2(t)
	again.sidebarOffset = loadSettings().SidebarOffset
	if again.sidebarWidth() != 70 {
		t.Errorf("a new ccs on the same terminal gets the same width: %d", again.sidebarWidth())
	}
	res, _ := again.Update(tea.WindowSizeMsg{Width: 281, Height: 30})
	again = res.(model)
	if again.sidebarWidth() != 60+10 {
		t.Errorf("on a wider terminal it stays 10 past the default: %d", again.sidebarWidth())
	}
	res, _ = again.Update(tea.WindowSizeMsg{Width: 121, Height: 30}) // ccs keeps the last column free
	again = res.(model)
	if again.sidebarWidth() != 120-1-previewMin {
		t.Errorf("on a narrow one the preview keeps its %d columns: sidebar %d", previewMin, again.sidebarWidth())
	}
	if again.sidebarOffset != 10 {
		t.Errorf("a narrow terminal doesn't change what's saved: offset %d", again.sidebarOffset)
	}

	m.setSidebarWidth(60, 0)
	saveSettings(m.settings())
	data, err := os.ReadFile(state.SettingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "_offset") {
		t.Errorf("the default saves no offset: %s", data)
	}
}

// resizeModel2 is resizeModel without clearing the settings it would read.
func resizeModel2(t *testing.T) model {
	t.Helper()
	m := initialModel(buildItems([]transcript.Conversation{{SessionID: "x", Title: "x", Cwd: "/p"}}), "", nil)
	m.width, m.height = 200, 30
	return m
}

// After a resize, a click left of the divider selects a list row and one
// right of it is on the preview: hit-testing follows the new width.
func TestClicksFollowTheResizedDivider(t *testing.T) {
	m := resizeModel(t)
	m.setSidebarWidth(80, 0)
	listTop, listHeight, _ := m.listLayout()
	lines := strings.Split(strip2(m.View()), "\n")
	row := -1
	for y := listTop; y < listTop+listHeight && y < len(lines); y++ {
		if strings.Contains(ansi.Cut(lines[y], 0, 80), "session 2") {
			row = y
			break
		}
	}
	if row < 0 {
		t.Fatalf("session 2 is in the list:\n%s", strings.Join(lines, "\n"))
	}
	if m = divMouse(m, 70, row, tea.MouseActionPress); m.filtered[m.cursor].conv.SessionID != "s2" {
		t.Errorf("a click at column 70, inside the widened list, selects session 2; cursor on %s", m.filtered[m.cursor].conv.SessionID)
	}
	m = divMouse(m, 70, row, tea.MouseActionRelease)
	cursor := m.cursor
	if m = divMouse(m, 85, row, tea.MouseActionPress); m.cursor != cursor || !m.sel.pressed {
		t.Errorf("a click right of the divider is on the preview: cursor %d, pressed %v", m.cursor, m.sel.pressed)
	}
}

// The session list, ^G and ^Y have one width: resized on any of them, it is
// the others' too, and saved.
func TestOneListWidthOnEveryScreen(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	open := map[string]func(model) model{
		"^G": func(m model) model { return openBoardKey(t, m) },
		"^Y": func(m model) model { m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlY}); return m },
	}
	for name, start := range open {
		saveSettings(settings{})
		m := listModel(t)
		m.width, m.height = 200, 40
		m = start(m)
		if m.prScr == nil || m.prListWidth() != 60 || m.sidebarOffset != 0 {
			t.Fatalf("%s: opens at the shared default, got %d", name, m.prListWidth())
		}
		m, _ = useSetting(m, "w")
		if v := strip2(m.View()); !m.resizing || !strings.Contains(v, "list width: 60 columns, the default") {
			t.Fatalf("%s: ^T W resizes here too, its keys on screen:\n%s", name, v)
		}
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyShiftRight})
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
		if m.prListWidth() != 65 || m.resizing || loadSettings().SidebarOffset != 5 {
			t.Errorf("%s: five wider and saved: %d, %d", name, m.prListWidth(), loadSettings().SidebarOffset)
		}
		y := sideHead + 1
		m = divMouse(m, 65, y, tea.MouseActionPress)
		m = divMouse(m, 80, y, tea.MouseActionMotion)
		m = divMouse(m, 80, y, tea.MouseActionRelease)
		if m.prListWidth() != 80 || loadSettings().SidebarOffset != 20 {
			t.Errorf("%s: the divider drags: %d, saved %d", name, m.prListWidth(), loadSettings().SidebarOffset)
		}
		if l := strings.Split(m.View(), "\n")[y]; !strings.Contains("│┃", ansi.Strip(ansi.Cut(l, 80, 81))) {
			t.Errorf("%s: the divider is drawn where it was dropped: %q", name, ansi.Strip(l))
		}
		if m.closeNeeds(false); m.prScr != nil {
			m.closePRScreen()
		}
		if m.sidebarWidth() != 80 {
			t.Errorf("%s: the session list has the width too: %d", name, m.sidebarWidth())
		}
		m = start(m)
		m.dividerPressAt = time.Time{}
		for range 2 {
			m = divMouse(m, 80, y, tea.MouseActionPress)
			m = divMouse(m, 80, y, tea.MouseActionRelease)
		}
		if m.sidebarOffset != 0 {
			t.Errorf("%s: a double-click puts the default back: %d", name, m.prListWidth())
		}
	}
}

// ^T on ^G shows the one key it has there, the hint row and ? list it, and
// ^T L's hidden list is the main screen's alone.
func TestResizeIsOfferedOnThePRScreen(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	m := listModel(t)
	m.width, m.height, m.hideSidebar = 200, 40, true
	m = openBoardKey(t, m)
	if v := strip2(m.View()); strings.Contains(v, "^T C settings") {
		t.Errorf("idle board shows settings:\n%s", v)
	}
	if !slices.ContainsFunc(m.shortcuts(), func(s [2]string) bool { return s[0] == "^T C" }) {
		t.Error("? help lists settings")
	}
	c, _ := key(m, tea.KeyMsg{Type: tea.KeyCtrlT})
	if top := strings.Join(strings.Split(strip2(c.View()), "\n")[:2], " "); !strings.Contains(top, "C settings") || strings.Contains(top, "auto-focus") {
		t.Errorf("^T shows W alone: %q", top)
	}
	if m, _ = useSetting(m, "w"); !m.resizing || m.prListWidth() != 60 {
		t.Errorf("a list hidden on the main screen is here, and resizes: %v, %d", m.resizing, m.prListWidth())
	}
}

// Resizing re-wraps the diff's long lines: its cursor stays on its code line.
func TestResizeKeepsTheDiffCursorOnItsLine(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	m := openBoardKey(t, listModel(t))
	m.width, m.height = 200, 20
	m.prDiffView = true
	m.prFiles = map[string]*prFilesState{boardReady: {at: time.Now(), files: []github.PRFile{{Path: "widget.go", Status: "modified",
		Patch: "@@ -1,1 +1,3 @@\n+" + strings.Repeat("long ", 60) + "\n+" + strings.Repeat("more ", 60) + "\n+here"}}}}
	want := diffTarget{path: "widget.go", line: 3, side: "RIGHT"}
	lines, _, _ := m.diffLines(m.prPaneWidth())
	for i := range lines {
		if got, ok := m.diffTargetAt(i); ok && got == want {
			m.prScr.diffCur = i
		}
	}
	before := m.prScr.diffCur
	m.setSidebarWidth(110, 0)
	if got, _ := m.diffTargetAt(m.prScr.diffCur); got != want || m.prScr.diffCur == before {
		t.Errorf("row %d, was %d: %+v, want %+v", m.prScr.diffCur, before, got, want)
	}
}

// A width chosen in an older ccs was saved from the default it had: it stays
// the same columns.
func TestWidthChosenInAnOlderCcsIsKept(t *testing.T) {
	for _, c := range []struct{ offset, want int }{{12, 60}, {-10, 38}, {5, 53}} {
		m := resizeModel(t)
		m.oldSidebarOffset = c.offset // from 48 on 200 columns
		res, _ := m.Update(tea.WindowSizeMsg{Width: 201, Height: 30})
		if m = res.(model); m.sidebarWidth() != c.want || m.settings().OldSidebarOffset != 0 {
			t.Errorf("offset %d: %d columns, want %d", c.offset, m.sidebarWidth(), c.want)
		}
	}
}
