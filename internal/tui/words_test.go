package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// pressed is ctrl+t or a letter as a key press.
func pressed(k string) tea.KeyMsg {
	if k == "ctrl+t" {
		return tea.KeyMsg{Type: tea.KeyCtrlT}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
}

// What a session is stuck on never pushes its PR counts off a narrow row.
func TestStuckRowKeepsItsPRCount(t *testing.T) {
	stats, prs := greyRow("5m", "", " · Claude was overloaded", " · demo", "", "✓1 ◷2", 28)
	if prs != "✓1 ◷2" || !strings.HasPrefix(stats, "5m · Claude was") {
		t.Errorf("got %q %q", stats, prs)
	}
	pr := "https://github.com/acme/widgets/pull/1"
	conv := transcript.Conversation{SessionID: "s", Title: "nightly", Cwd: "/work/demo", LastError: "500 server_error", LastErrorTs: "2026-11-10T10:00:00Z", LastTimestamp: "2026-11-10T10:00:00Z", PRs: []string{pr}}
	m := initialModel([]listItem{{conv: conv}}, "", nil)
	m.width, m.height = 120, 30
	m.live, m.livePIDs = map[string]bool{"s": true}, map[string]int{"s": 1}
	m.setStat("s", sessions.SessionStat{Status: "idle"})
	m.prs = map[string]github.PRInfo{pr: {State: "OPEN", MergeState: "CLEAN"}}
	if grey := strip2(m.sidebarRow(m.filtered[0], false, 32)[1]); !strings.Contains(grey, "✓1") || !strings.Contains(grey, "API failed") {
		t.Errorf("the row says it failed and keeps its count: %q", grey)
	}
}

// A note goes with the next view or action: it was about the key before.
func TestANoteGoesWithTheNextChord(t *testing.T) {
	m := mouseModel(t)
	m.hideSidebar = true
	press := func(keys ...string) {
		for _, k := range keys {
			m, _ = key(m, pressed(k))
		}
	}
	press("ctrl+t", "w", "enter")
	if !strings.Contains(m.errorMsg, "The list is hidden") {
		t.Fatalf("^T W says why it can't: %q", m.errorMsg)
	}
	press("ctrl+t")
	if m.errorMsg != "" {
		t.Error("the next key clears the short note")
	}
	press("l", "right", "esc")
	if m.errorMsg != "" {
		t.Errorf("^T L shows the list, so the note has gone: %q", m.errorMsg)
	}
	m.errorMsg = "Rename failed: disk full"
	press("ctrl+t", "l")
	if m.errorMsg == "" {
		t.Error("an error isn't a note: it stays")
	}
}

// ^T A opens on the setting as it is, so Enter changes nothing.
func TestAutoFocusPickerOpensOnTheSettingNow(t *testing.T) {
	m := mouseModel(t)
	m.autoFocus, m.autoFocusTarget = false, focusTab
	for _, k := range []string{"ctrl+t", "a", "enter"} {
		m, _ = key(m, pressed(k))
	}
	if focusRows[m.autoFocusCursor] != focusOff {
		t.Errorf("off, but on %q", focusRows[m.autoFocusCursor])
	}
	if p := strip2(m.focusPopup()); strings.Contains(p, "both  both") {
		t.Errorf("each row says what it does:\n%s", p)
	}
	if m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter}); m.autoFocus {
		t.Error("enter leaves it off")
	}
}

// With a popup up the message box has no cursor and no focused border: the
// keys are the popup's.
func TestNoSecondCursorUnderAPopup(t *testing.T) {
	old := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(old) })
	m := chatModel(t)
	m.chatFocus = true
	focused := m.chatView()
	m.helpOpen = true
	under := m.chatView()
	m.helpOpen, m.chatFocus = false, false
	if under != m.chatView() || under == focused {
		t.Errorf("under a popup the box is drawn as when it hasn't the keys:\n%q", under)
	}
}
