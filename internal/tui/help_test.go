package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// With a closed session selected ? still names what a running one's keys do,
// dimmed, so they don't look as if they had gone.
func TestHelpNamesRunningSessionKeysOnAClosedOne(t *testing.T) {
	m := chatModel(t)
	at := func(id string) {
		m.cursor = slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == id })
	}
	line := func(k string) (string, int) {
		n, first := 0, ""
		for _, l := range m.helpLines(100) {
			if strings.HasPrefix(ansi.Strip(l), k+" ") {
				if n++; n == 1 {
					first = l
				}
			}
		}
		return first, n
	}
	at("idle") // not running, for all its name
	for _, k := range []string{"!cmd", "/cmd", "!! //", "^X K", "^X R", "^X W", "^X ^C", "^X S", switchHint} {
		if l, n := line(k); n != 1 || !strings.HasPrefix(l, "\033[90m") {
			t.Errorf("%s: %d lines, first %q", k, n, l)
		}
	}
	if l, _ := line("^X D"); strings.HasPrefix(l, "\033[90m") {
		t.Errorf("one that works now isn't dimmed: %q", l)
	}
	if slices.ContainsFunc(m.shortcuts(), func(s [2]string) bool { return s[0] == "^X K" }) {
		t.Error("the palette and the web page offer only what works now")
	}
	at("live")
	if l, n := line("^X K"); n != 1 || strings.HasPrefix(l, "\033[90m") {
		t.Errorf("on a running session it's listed once, plainly: %d, %q", n, l)
	}
}

// Wide enough, ? lays its groups in two columns, so far less of it is off
// screen.
func TestHelpTakesTwoColumnsWhenWide(t *testing.T) {
	m := chatModel(t)
	m.width, m.height = 190, 53
	one, two := m.helpColumn(112), m.helpLines(m.helpWidth())
	if len(two) > len(one)*2/3 {
		t.Errorf("%d lines in two columns, %d in one", len(two), len(one))
	}
	all := strip2(strings.Join(two, "\n"))
	for _, s := range m.shortcuts() {
		if !strings.Contains(all, s[0]) {
			t.Errorf("%q isn't on it", s[0])
		}
	}
	for _, l := range two {
		if w := ansi.StringWidth(l); w > m.helpWidth() {
			t.Errorf("%d wide: %q", w, ansi.Strip(l))
		}
	}
	if !strings.Contains(all, "moving around") || !strings.Contains(all, "│ ^T then a letter") {
		t.Errorf("not in two columns:\n%s", all)
	}
	if box := m.helpPopup(); lipgloss.Width(box) > 190 || lipgloss.Height(box) > 52 {
		t.Errorf("%dx%d", lipgloss.Width(box), lipgloss.Height(box))
	}
	m.width = 120
	if box := strip2(m.helpPopup()); strings.Contains(box, "│ ^T then a letter") || lipgloss.Width(box) > 120 {
		t.Errorf("one column when narrower:\n%s", box)
	}
}
