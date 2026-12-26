package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
)

// reviewModel has the PR screen open on made-up PRs, nothing posted for real.
func reviewModel(t *testing.T) model {
	t.Helper()
	stubBoard(t, false)
	stubPage(t)
	stubReview(t, nil)
	return openBoardKey(t, listModel(t))
}

// What a key on a held menu got wrong is about that prompt's option: it goes
// with the next key, and never shows on another session's prompt.
func TestMenuNoteStaysWithItsPrompt(t *testing.T) {
	now := time.Now()
	m, _ := needsModel(t, &now)
	m.heldPrompt["tab"] = mcp.HeldPrompt{ID: "p2", Session: "tab", Tool: "Bash", Summary: "make paint", At: now.Add(-20 * time.Minute)}
	m, _ = chordT(m, "y")
	m = goIn(t, m, &now)
	m = typeIn(m, "3") // ❯ onto Other…
	now = now.Add(time.Minute)
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	now = now.Add(time.Minute)
	if v := strip2(m.View()); !strings.Contains(v, "Other… is empty") {
		t.Fatalf("it says so on its own prompt:\n%s", v)
	}
	other := m
	other.selectSession("tab") // moved by something other than a key
	if v := strip2(other.View()); strings.Contains(v, "Other… is empty") {
		t.Errorf("on another session's prompt:\n%s", v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlN})
	if v := strip2(m.View()); !strings.Contains(v, "make paint") || strings.Contains(v, "Other… is empty") {
		t.Errorf("the next prompt says nothing of it:\n%s", v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlP})
	if v := strip2(m.View()); strings.Contains(v, "Other… is empty") {
		t.Errorf("gone after the next key:\n%s", v)
	}
}

// With a held prompt left by Esc, the hint row and the pane say the same of
// Enter.
func TestNeedsHintsAgreeWithTheHeldPane(t *testing.T) {
	now := time.Now()
	m, _ := needsModel(t, &now)
	m, _ = chordT(m, "y")
	now = now.Add(time.Minute)
	m, _ = key(goIn(t, m, &now), tea.KeyMsg{Type: tea.KeyEsc})
	v := strip2(m.View())
	if m.needs == nil || !strings.Contains(v, "enter answer · ^X O its tab") {
		t.Fatalf("the pane's hints:\n%s", v)
	}
	if l := strings.Split(v, "\n"); !strings.Contains(l[len(l)-1], "enter answer") || strings.Contains(l[len(l)-1], "its tab") {
		t.Errorf("hint row %q", l[len(l)-1])
	}
	now = now.Add(time.Minute)
	if m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter}); !m.heldKeysActive() {
		t.Error("and Enter does that")
	}
	lines := strings.Split(strip2(m.View()), "\n")
	if footer := lines[len(lines)-1]; strings.Contains(footer, "enter answer") || !strings.Contains(footer, "^P/^N") {
		t.Errorf("the active menu explains Enter, the footer keeps navigation: %q", footer)
	}
}

// The key after a ^X or ^T is never typed into a box that has the keyboard,
// nor taken as an answer; a ^ typed as text is text.
func TestChordLettersAreNeverTyped(t *testing.T) {
	boxes := map[string]func(t *testing.T) (model, func(model) string){
		"palette": func(t *testing.T) (model, func(model) string) {
			m, _ := chordT(chatModel(t), "f")
			return m, func(m model) string { return m.paletteInput.Value() }
		},
		"rename": func(t *testing.T) (model, func(model) string) {
			m := chatModel(t)
			m.selectSession("idle")
			m, _ = chord(m, "e")
			m.renameInput.SetValue("")
			return m, func(m model) string { return m.renameInput.Value() }
		},
		"^O filter": func(t *testing.T) (model, func(model) string) {
			m, _ := key(hubModel(t), tea.KeyMsg{Type: tea.KeyCtrlO})
			m = listType(m, "/")
			return m, func(m model) string { return m.prScr.filter.Value() }
		},
		"PR comment": func(t *testing.T) (model, func(model) string) {
			m := reviewModel(t)
			m = typeIn(m, "c")
			return m, func(m model) string { return m.prScr.review.box.Value() }
		},
		"held Other…": func(t *testing.T) (model, func(model) string) {
			now := time.Now()
			m, _ := needsModel(t, &now)
			m.landOn("held")
			now = now.Add(time.Minute)
			_ = m.View()
			m = typeIn(m, "3")
			now = now.Add(time.Minute)
			return m, func(m model) string { return m.menus["p1"].box.Value() }
		},
	}
	for name, open := range boxes {
		t.Run(name, func(t *testing.T) {
			for _, pre := range []tea.KeyType{tea.KeyCtrlX, tea.KeyCtrlT} {
				m, value := open(t)
				m, _ = key(m, tea.KeyMsg{Type: pre})
				m = typeIn(m, "9") // no chord anywhere, so only the box could take it
				if got := value(m); got != "" {
					t.Errorf("after %v the 9 was typed: %q", pre, got)
				}
				if m = typeIn(m, "^a"); value(m) != "^a" {
					t.Errorf("then it types again: %q", value(m))
				}
			}
		})
	}
}

// A close's y/n isn't answered by the y of a chord either.
func TestChordLetterIsNoAnswer(t *testing.T) {
	m := chatModel(t)
	m.selectSession("live")
	m.confirmStop = "live"
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlX})
	if m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")}); m.confirmStop != "live" {
		t.Error("answered")
	}
}

// While a PR comment is written, the only keys shown are the box's own.
func TestPRCommentShowsOnlyItsKeys(t *testing.T) {
	m := typeIn(reviewModel(t), "c")
	foot := strip2(strings.Join(append(m.prReviewBox(m.prPaneWidth()), m.prFootLines()...), "\n"))
	if !strings.Contains(foot, "enter post it") || !strings.Contains(foot, "esc drop it") {
		t.Fatalf("its own keys:\n%s", foot)
	}
	for _, other := range []string{"^X", "tab", "^G", "filter", "? help"} {
		if strings.Contains(foot, other) {
			t.Errorf("%q does nothing now:\n%s", other, foot)
		}
	}
	if m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter}); !strings.Contains(strip2(m.View()), "type it first") {
		t.Error("what it says is still shown")
	}
}

// A one-line prompt keeps its cursor, and the text around it, in view.
func TestPromptKeepsTheCursorInView(t *testing.T) {
	name := "a-long-made-up-session-name-that-goes-on-and-on-until-it-is-past-the-edge-END"
	for _, w := range []int{40, 60, 80, 120, 200} {
		m := chatModel(t)
		m.width = w
		m.launchStep, m.launchCwd = 2, "/made/up/folder/with/a/long/path"
		m.launchAgents = launchAgents
		m.launchInput = sessions.LaunchPrompt("Name: ", name)
		m.renameInput = sessions.LaunchPrompt("Name: ", name)
		renaming := m
		renaming.launchStep, renaming.renaming = 0, true
		for what, m := range map[string]model{"launch": m, "rename": renaming} {
			row := m.topRows(w)[1]
			if ansi.StringWidth(row) > w {
				t.Errorf("%s at %d is %d wide", what, w, ansi.StringWidth(row))
			}
			if !strings.Contains(strip2(row), "-END") {
				t.Errorf("%s at %d loses the end: %q", what, w, strip2(row))
			}
			if w >= 60 && !strings.Contains(strip2(row), "esc cancel") {
				t.Errorf("%s at %d says how to leave: %q", what, w, strip2(row))
			}
			if title := strip2(m.topRows(w)[0]); strings.Contains(title, "^T F") || strings.Contains(title, "^C quit") {
				t.Errorf("%s: keys that don't work now: %q", what, title)
			}
		}
	}
	in := sessions.LaunchPrompt("Name: ", name)
	in.SetCursor(0)
	if v := strip2(fitBox(in, 20).View()); !strings.Contains(v, "a-long-made") {
		t.Errorf("the cursor at the start: %q", v)
	}
	in.SetCursor(30)
	if v := fitBox(in, 20); v.Position() != 30 || ansi.StringWidth(v.View()) > ansi.StringWidth(v.Prompt)+21 {
		t.Errorf("in the middle: at %d, %q", v.Position(), strip2(v.View()))
	}
}
