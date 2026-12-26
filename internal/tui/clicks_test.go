package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// cellOf finds want in the whole screen as drawn.
func cellOf(t *testing.T, m model, want string) (x, y int) {
	t.Helper()
	for row, l := range strings.Split(strip2(m.View()), "\n") {
		if i := strings.Index(l, want); i >= 0 {
			return ansi.StringWidth(l[:i]), row
		}
	}
	t.Fatalf("%q isn't on the screen:\n%s", want, strip2(m.View()))
	return 0, 0
}

func longConv(n int) transcript.Conversation {
	c := transcript.Conversation{SessionID: "s", Cwd: "/p"}
	for range n {
		c.Messages = append(c.Messages, transcript.Message{Role: "assistant", Text: "a line of text", Ts: "2026-09-30T10:00:00Z"})
	}
	return c
}

// The scrollbar scrolls when it's dragged or its track is clicked, and never
// copies the text beside it. A long conversation is built in parts.
func TestDraggingTheScrollbarScrolls(t *testing.T) {
	defer func(f func(string) error) { pbcopy = f }(pbcopy)
	pbcopy = func(string) error { t.Error("copied"); return nil }
	for _, n := range []int{60, 1200} {
		m := selModel(longConv(n))
		top, rows, left := m.msgArea()
		x := left + m.paneWidth() - 1
		_, _, thumb, size, ok := m.previewBar()
		if !ok || thumb+size != rows {
			t.Fatalf("%d: the thumb starts at the bottom: %d+%d of %d", n, thumb, size, rows)
		}
		m, _ = mouse(m, x, top+thumb, tea.MouseActionPress)
		if m.previewScroll != 0 {
			t.Errorf("%d: taking hold of the thumb moved it: %d", n, m.previewScroll)
		}
		m, _ = mouse(m, x, top, tea.MouseActionMotion)
		if m.previewScroll == 0 || m.sel.shown {
			t.Errorf("%d: a drag scrolls and selects nothing: %d, %v", n, m.previewScroll, m.sel.shown)
		}
		for range 20 { // the rest is built on the way, so its length is a guess until then
			m, _ = mouse(m, x-9, top-1, tea.MouseActionMotion)
		}
		if m.previewScroll != m.maxPreviewScroll() || m.preview.above(m.filtered[0].conv) != 0 {
			t.Errorf("%d: dragged to the top: %d of %d", n, m.previewScroll, m.maxPreviewScroll())
		}
		m, cmd := mouse(m, x, top, tea.MouseActionRelease)
		if cmd != nil || m.sel.pressed {
			t.Errorf("%d: letting go does nothing more", n)
		}
		m, _ = mouse(m, x, top+rows-1, tea.MouseActionPress)
		if m.previewScroll != 0 {
			t.Errorf("%d: a click at the track's end goes there: %d", n, m.previewScroll)
		}
	}
}

func TestDragOverTheDetailsCopies(t *testing.T) {
	var copied string
	defer func(f func(string) error) { pbcopy = f }(pbcopy)
	pbcopy = func(s string) error { copied = s; return nil }
	t.Setenv("SSH_TTY", "")
	c := longConv(3)
	c.SessionID = "0b1c2d3e-1111-4222-8333-444455556666"
	m := selModel(c)
	m.headerCollapsed = false
	x, y := cellOf(t, m, c.SessionID)
	m, _ = mouse(m, x, y, tea.MouseActionPress)
	m, _ = mouse(m, x+len(c.SessionID)-1, y, tea.MouseActionMotion)
	if drawn := m.renderPreview(m.filtered[0], m.previewRenderHeight()); strings.Count(drawn, "\033[7m") != 1 || !strings.Contains(drawn, "\033[7m"+c.SessionID) {
		t.Errorf("the id alone is drawn selected:\n%q", drawn)
	}
	m, cmd := mouse(m, x+len(c.SessionID)-1, y, tea.MouseActionRelease)
	if cmd == nil {
		t.Fatal("letting go copies")
	}
	cmd()
	if copied != c.SessionID {
		t.Errorf("copied %q", copied)
	}
	_, _, top := m.listLayout() // the summary line still only folds
	m, _ = mouse(m, x, top, tea.MouseActionPress)
	m, _ = mouse(m, x+5, top, tea.MouseActionMotion)
	if m, cmd = mouse(m, x+5, top, tea.MouseActionRelease); cmd != nil || m.sel.shown {
		t.Error("nothing to select on the summary line")
	}
}

func TestClickOutsideClosesPopups(t *testing.T) {
	open := map[string]func(m *model){
		"help":      func(m *model) { m.helpOpen = true },
		"changelog": func(m *model) { m.notesOpen = true },
		"away":      func(m *model) { s := awayBusy(); m.showAway(&s) },
	}
	for name, show := range open {
		m := chatModel(t)
		m.width, m.height = 120, 40
		show(&m)
		inside, _ := mouse(m, 60, 20, tea.MouseActionPress)
		if !inside.popupOpen() {
			t.Errorf("%s: a click on it closed it", name)
		}
		outside, _ := mouse(m, 0, 39, tea.MouseActionPress)
		if outside.popupOpen() {
			t.Errorf("%s: a click outside should close it", name)
		}
	}
}

func TestUsageMouse(t *testing.T) {
	m := openUsageModel(t)
	x, y := cellOf(t, m, "today")
	m, _ = mouse(m, x+1, y, tea.MouseActionPress)
	if m.usage.period != mcp.UsagePeriods[2] || !m.usage.open {
		t.Errorf("a click on a period shows it: %v", m.usage.period)
	}
	if m, _ = mouse(m, 0, m.height-1, tea.MouseActionPress); m.usage.open {
		t.Error("a click outside closes it")
	}
}

func TestClickTheTitleRow(t *testing.T) {
	m := chatModel(t)
	m.width, m.height = 160, 40
	m.hdr = headerCounts{valid: true, waiting: 2, asked: 1}
	x, y := cellOf(t, m, "? help")
	if n, _ := mouse(m, x+3, y, tea.MouseActionPress); !n.helpOpen {
		t.Error("? help opens help")
	}
	x, y = cellOf(t, m, "^Y")
	if n, _ := mouse(m, x+5, y, tea.MouseActionPress); n.needs == nil {
		t.Error("the count opens the needs-you screen")
	}
	if n, _ := mouse(m, 0, 0, tea.MouseActionPress); n.needs != nil || n.helpOpen {
		t.Error("the rest of the row does nothing")
	}
}

// A session's address, bare or as a link, goes to that session in the list.
func TestSessionLinks(t *testing.T) {
	defer func(f func(string) error) { openURL = f }(openURL)
	openURL = func(u string) error { t.Errorf("opened %s", u); return nil }
	says := func(text string) listItem {
		return listItem{conv: transcript.Conversation{SessionID: "a", Cwd: "/p", Messages: []transcript.Message{{Role: "assistant", Text: text, Ts: "2026-09-30T10:00:00Z"}}}}
	}
	other := listItem{conv: transcript.Conversation{SessionID: "b", Cwd: "/p", Title: "shop-orders", FirstTimestamp: "2026-09-29T10:00:00Z", LastTimestamp: "2026-09-29T10:00:00Z"}}
	for _, text := range []string{"look at ccs://session/shop-orders.", "look at [shop-orders](ccs://session/shop-orders)"} {
		m := initialModel([]listItem{says(text), other}, "", nil)
		m.width, m.height, m.headerCollapsed = 100, 40, true
		m.selectSession("a")
		x, y := cellOf(t, m, "look at ")
		m, _ = mouse(m, x+10, y, tea.MouseActionPress)
		m, cmd := mouse(m, x+10, y, tea.MouseActionRelease)
		if cmd == nil {
			t.Fatalf("%s: a click does nothing", text)
		}
		nm, _ := m.Update(cmd())
		if m = nm.(model); m.filtered[m.cursor].conv.SessionID != "b" {
			t.Errorf("%s: on %s", text, m.filtered[m.cursor].conv.SessionID)
		}
		nm, _ = m.Update(sessionLinkMsg{"gone"})
		if n := nm.(model); !strings.Contains(n.errorMsg, "no session called gone") {
			t.Errorf("a session not listed says so: %q", n.errorMsg)
		}
	}
}
