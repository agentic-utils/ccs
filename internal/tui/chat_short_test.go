package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
)

// A short terminal never panics, whatever the bottom pane holds: the pane
// (message box, a held question's menu, a ! command's box, the working
// line) is cut to the rows under the list, the preview gets what's left
// (never a negative share: sidebarView sliced pane[:h-rows] with rows one
// more than h), and the frame fits the terminal. Every height from 1 to 15,
// in the sidebar, with the sidebar hidden and in the table.
func TestShortScreenBottomPane(t *testing.T) {
	var out []string
	for i := range 60 {
		out = append(out, fmt.Sprint("output line ", i))
	}
	cases := []struct {
		name  string
		setup func(t *testing.T) model
		keep  string // what stays on screen once there are a few rows under the list
	}{
		{"focused message box", func(t *testing.T) model {
			m := selectLive(chatModel(t))
			m.chatFocus = true
			return m
		}, "message Busy one"},
		{"busy with the working line", func(t *testing.T) model {
			m := selectLive(chatModel(t))
			m.chatFocus = true
			m.chatStatus = map[string]sessions.SessionStat{"live": {Status: "busy"}}
			return m
		}, "message Busy one"},
		{"! command box", func(t *testing.T) model {
			m := selectLive(chatModel(t))
			m.chatFocus = true
			m.run = &shellRun{id: "live", line: "make test", res: proc.ShellResult{Out: []byte(strings.Join(out, "\n"))}}
			return m
		}, "message Busy one"},
		{"held question menu", func(t *testing.T) model {
			m, _, _ := menuPane(t, colour())
			return m
		}, "esc"},
		{"held questions at their review", func(t *testing.T) model {
			m, _, _ := menuPane(t, twoQuestions())
			return m
		}, ""},
		{"held permission prompt", func(t *testing.T) model {
			m, _, _ := paneModel(t, bashPrompt())
			return m
		}, ""},
	}
	layouts := []struct {
		name string
		set  func(*model)
	}{
		{"sidebar", func(m *model) { m.table, m.hideSidebar = false, false }},
		{"sidebar hidden", func(m *model) { m.table, m.hideSidebar = false, true }},
		{"table", func(m *model) { m.table = true }},
		{"sidebar with an error row", func(m *model) { m.table, m.errorMsg = false, "something failed" }},
	}
	for _, c := range cases {
		base := c.setup(t)
		for _, l := range layouts {
			for _, w := range []int{20, 40, 120} {
				for h := 1; h <= 15; h++ {
					m := base
					l.set(&m)
					m.width, m.height = w, h
					name := fmt.Sprintf("%s/%s/%dx%d", c.name, l.name, w, h)
					var v string
					func() {
						defer func() {
							if r := recover(); r != nil {
								t.Fatalf("%s: View panicked: %v", name, r)
							}
						}()
						if rows, room := m.chatRows(), m.paneRoom(); rows > room {
							t.Errorf("%s: the bottom pane takes %d rows of %d", name, rows, room)
						}
						v = m.View()
					}()
					lines := strings.Split(v, "\n")
					if len(lines) > h {
						t.Errorf("%s: %d lines on a screen %d high", name, len(lines), h)
					}
					for i, line := range lines {
						if got := ansi.StringWidth(line); got > w {
							t.Errorf("%s: line %d is %d wide on a screen %d wide: %q", name, i, got, w, strip2(line))
						}
					}
					// With a few rows under the list, the box's own line stays:
					// what's above it is cut first.
					if c.keep != "" && l.name == "sidebar" && w == 120 && m.paneRoom() >= 3 && !strings.Contains(strip2(v), c.keep) {
						t.Errorf("%s: %q is cut off:\n%s", name, c.keep, strip2(v))
					}
				}
			}
		}
	}
}

// fitPane keeps the bottom rows, and with one row left the input line
// rather than the box's bottom border.
func TestFitPane(t *testing.T) {
	box := []string{"output", "status", "╭──╮", "│ input │", "╰──╯"}
	for _, c := range []struct {
		n    int
		want []string
	}{
		{9, box},
		{5, box},
		{3, box[2:]},
		{2, box[3:]},
		{1, []string{"│ input │"}},
		{0, nil},
		{-1, nil},
	} {
		if got := fitPane(box, c.n); !slices.Equal(got, c.want) {
			t.Errorf("fitPane(%d) = %q, want %q", c.n, got, c.want)
		}
	}
}

// The windows a held menu draws through never slice past their lines when
// the room is gone.
func TestHeldWindowsWithNoRoom(t *testing.T) {
	body := []string{"head", "a", "❯ b", "c", "d", "e"}
	for _, room := range []int{-3, 0, 1, 2, 3} {
		if got := cursorWindow(body, room, -1); len(got) > max(room, 0) {
			t.Errorf("cursorWindow(room %d) gave %d lines", room, len(got))
		}
		got, _ := reviewWindow(body, 2, room)
		if len(got) > max(room, 0) {
			t.Errorf("reviewWindow(limit %d) gave %d lines", room, len(got))
		}
	}
	if got := cutAsk(body, 0); got != nil {
		t.Errorf("cutAsk with no room = %q", got)
	}
}
