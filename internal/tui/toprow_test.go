package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
)

// Where the settings that are on don't all fit, they go one at a time.
func TestTopRowDropsSettingsOneAtATime(t *testing.T) {
	m := initialModel(nil, "", nil)
	m.height = 20
	m.checkLatest = func() (string, error) { return "", nil }
	m.autoFocus, m.autoFocusTarget, m.webOn, m.notify, m.autoUpdate = true, focusCCS, true, notifyMac, true
	names := []string{"auto-focus: ccs", "web: on", "notify: terminal+mac", "auto-update on"}
	was, steps := len(names), 0
	for m.width = 200; m.width >= 60; m.width-- {
		head := strip2(strings.Split(m.View(), "\n")[0])
		if w := lipgloss.Width(head); w > m.width {
			t.Fatalf("at %d columns the title row is %d wide: %q", m.width, w, head)
		}
		n := 0
		for i, name := range names {
			if strings.Contains(head, name) {
				if n != i {
					t.Fatalf("at %d columns %q outlasts one before it: %q", m.width, name, head)
				}
				n++
			}
		}
		if n < was-1 || n > was {
			t.Fatalf("at %d columns %d of them at once, from %d: %q", m.width, n, was, head)
		}
		if n < was {
			steps++
		}
		was = n
	}
	if steps != len(names) {
		t.Errorf("%d went one by one, want all %d", steps, len(names))
	}
}

// With no session waiting, the header counts the PRs that need you.
func TestTopRowCountsPRsWhenNoSessionWaits(t *testing.T) {
	stubBoard(t, true)
	m := openBoardKey(t, listModel(t))
	m.closePRScreen()
	m.width, m.height = 190, 40
	m.noteHeader()
	head := func() string { return strip2(strings.Split(m.View(), "\n")[0]) }
	if h := head(); !strings.Contains(h, "^Y 2 PRs") || strings.Contains(h, "^Y list them") {
		t.Errorf("one to merge and one with no session: %q", h)
	}
	m.hdr.asked = 1
	if h := head(); !strings.Contains(h, "^Y 1 asked") || strings.Contains(h, "PRs ") {
		t.Errorf("a session that waits comes first: %q", h)
	}
}
