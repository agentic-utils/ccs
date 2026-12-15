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

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// resizeModel is three sessions on a 200-column terminal, whose default
// sidebar is 48 columns, with the settings file cleared.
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
	if m.sidebarWidth() != 48 {
		t.Fatalf("setup: the default on 200 columns is 48, got %d", m.sidebarWidth())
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
	if m.sidebarWidth() != 42 {
		t.Fatalf("the default on 170 columns is 42, got %d", m.sidebarWidth())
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

	m = divMouse(m, 48, listTop+1, tea.MouseActionPress)
	if !m.dragSidebar || m.cursor != cursor {
		t.Fatalf("a press on the divider starts a drag and selects nothing (drag %v, cursor %d)", m.dragSidebar, m.cursor)
	}
	m = divMouse(m, 70, listTop+1, tea.MouseActionMotion)
	if m.sidebarWidth() != 70 || m.paneWidth() != 200-70-1 || m.chatInput.Width != chatInputWidth(m.paneWidth()) {
		t.Errorf("the divider follows the pointer: sidebar %d, pane %d", m.sidebarWidth(), m.paneWidth())
	}
	for _, x := range []int{46, 47, 49, 50} {
		if m = divMouse(m, x, listTop+1, tea.MouseActionMotion); m.sidebarWidth() != 48 || m.sidebarOffset != 0 {
			t.Errorf("within two columns of the default (at %d) it snaps there, got %d", x, m.sidebarWidth())
		}
	}
	if m = divMouse(m, 45, listTop+1, tea.MouseActionMotion); m.sidebarWidth() != 45 {
		t.Errorf("three columns off the default doesn't snap, got %d", m.sidebarWidth())
	}
	if m = divMouse(m, 3, listTop+1, tea.MouseActionMotion); m.sidebarWidth() != listMinCols {
		t.Errorf("the list never goes under %d columns, got %d", listMinCols, m.sidebarWidth())
	}
	if m = divMouse(m, 190, listTop+1, tea.MouseActionMotion); m.sidebarWidth() != 200-1-previewMin {
		t.Errorf("the preview keeps %d columns, got sidebar %d", previewMin, m.sidebarWidth())
	}
	m = divMouse(m, 60, listTop+1, tea.MouseActionMotion)
	m = divMouse(m, 60, listTop+1, tea.MouseActionRelease)
	if m.dragSidebar || loadSettings().SidebarOffset != 12 {
		t.Errorf("the release ends the drag and saves the offset: drag %v, saved %d", m.dragSidebar, loadSettings().SidebarOffset)
	}
	v := strings.Split(m.View(), "\n")
	if cell := ansi.Strip(ansi.Cut(v[listTop+1], 60, 61)); cell != "│" && cell != "┃" {
		t.Errorf("the divider is drawn at the new width, got %q", cell)
	}
}

// A double-click on the divider puts the default back.
func TestDoubleClickTheDividerResets(t *testing.T) {
	m := resizeModel(t)
	m.sidebarOffset = 15
	listTop, _, _ := m.listLayout()
	m = divMouse(m, 63, listTop, tea.MouseActionPress)
	m = divMouse(m, 63, listTop, tea.MouseActionRelease)
	m = divMouse(m, 63, listTop, tea.MouseActionPress)
	if m.sidebarOffset != 0 || m.sidebarWidth() != 48 || m.dragSidebar {
		t.Errorf("back at the default: offset %d, width %d, drag %v", m.sidebarOffset, m.sidebarWidth(), m.dragSidebar)
	}
	m = divMouse(m, 48, listTop, tea.MouseActionRelease)
	if loadSettings().SidebarOffset != 0 {
		t.Errorf("the default is saved as no offset, got %d", loadSettings().SidebarOffset)
	}
	// Two presses far apart in time are two drags, not a double-click.
	m.sidebarOffset = 15
	m.dividerPressAt = time.Now().Add(-time.Second)
	if m = divMouse(m, 63, listTop, tea.MouseActionPress); m.sidebarOffset != 15 || !m.dragSidebar {
		t.Errorf("a slow second press starts a drag: offset %d", m.sidebarOffset)
	}
}

// ^T W is the keyboard's way: ←/→ a column, shift a big step that stops on
// the default, 0 the default, Enter saves and leaves. It owns the keyboard
// meanwhile, so letters never reach the search.
func TestResizeTheSidebarFromTheKeyboard(t *testing.T) {
	m := resizeModel(t)
	if !slices.ContainsFunc(m.shortcuts(), func(s [2]string) bool { return s[0] == "^T W" }) {
		t.Error("? help lists ^T W")
	}
	if !slices.Contains(chordTPairs, "W") {
		t.Error("the ^T hint lists W")
	}
	m, _ = chordT(m, "w")
	if !m.resizing {
		t.Fatal("^T W starts resizing")
	}
	if v := strip2(m.View()); !strings.Contains(v, "list width: 48 columns, the default") {
		t.Errorf("the header says the width and its keys:\n%s", v)
	}
	right, left := tea.KeyMsg{Type: tea.KeyRight}, tea.KeyMsg{Type: tea.KeyLeft}
	for range 3 {
		m, _ = key(m, right)
	}
	if m.sidebarWidth() != 51 {
		t.Errorf("→ widens a column at a time: %d", m.sidebarWidth())
	}
	if m, _ = key(m, tea.KeyMsg{Type: tea.KeyShiftLeft}); m.sidebarWidth() != 48 {
		t.Errorf("a big step stops on the default when it passes it: %d", m.sidebarWidth())
	}
	if m, _ = key(m, tea.KeyMsg{Type: tea.KeyShiftLeft}); m.sidebarWidth() != 43 {
		t.Errorf("shift+← narrows five: %d", m.sidebarWidth())
	}
	if m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("L")}); m.sidebarWidth() != 48 {
		t.Errorf("L is shift+→, stopping on the default: %d", m.sidebarWidth())
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("l")})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("l")})
	if m.sidebarWidth() != 50 || m.textInput.Value() != "" {
		t.Errorf("l is →, never typed into the search: width %d, search %q", m.sidebarWidth(), m.textInput.Value())
	}
	if m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("0")}); m.sidebarWidth() != 48 {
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
	if m.sidebarWidth() != 47 || m.textInput.Value() != "l" {
		t.Errorf("after the mode, keys type again: width %d, search %q", m.sidebarWidth(), m.textInput.Value())
	}
}

// ^T W with the list hidden says how to show it, and starts nothing.
func TestResizeRefusedWhileTheListIsHidden(t *testing.T) {
	m := resizeModel(t)
	m, _ = chordT(m, "l")
	m, _ = chordT(m, "w")
	if m.resizing || !strings.Contains(m.errorMsg, "^T L") {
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
	m.setSidebarWidth(58, 0)
	saveSettings(m.settings())
	again := resizeModel2(t)
	again.sidebarOffset = loadSettings().SidebarOffset
	if again.sidebarWidth() != 58 {
		t.Errorf("a new ccs on the same terminal gets the same width: %d", again.sidebarWidth())
	}
	res, _ := again.Update(tea.WindowSizeMsg{Width: 281, Height: 30})
	again = res.(model)
	if again.sidebarWidth() != 48+10 {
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

	m.setSidebarWidth(48, 0)
	saveSettings(m.settings())
	data, err := os.ReadFile(state.SettingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "sidebar_offset") {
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
