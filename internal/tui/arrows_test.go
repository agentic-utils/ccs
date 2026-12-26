package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
)

// besideHeld is a held prompt's session one row above or below the
// selection, and the key that moves onto it.
func besideHeld(t *testing.T, h mcp.HeldPrompt) (m model, calls *[]heldCall, onto, off tea.KeyType, tick func(time.Duration)) {
	t.Helper()
	tick = menuClock(t)
	m, calls, _ = paneModel(t, h)
	at := m.cursor
	onto, off = tea.KeyDown, tea.KeyUp
	if at == 0 {
		at, onto, off = 1, tea.KeyUp, tea.KeyDown
	} else {
		at--
	}
	m.cursor = at
	m.selectionMoved()
	m = redraw(m)
	if m.selectedSession() == "live" {
		t.Fatal("the test needs to start beside it")
	}
	return m, calls, onto, off, tick
}

// Going through the list never goes into a question: however you arrive, it
// shows, says Enter answers it, and the next ↓ or ↑ moves on.
func TestArrowsPassAHeldQuestion(t *testing.T) {
	for name, h := range map[string]mcp.HeldPrompt{"question": colour(), "permission": bashPrompt()} {
		t.Run(name, func(t *testing.T) {
			m, calls, onto, off, tick := besideHeld(t, h)
			from := m.selectedSession()
			m = keyType(m, onto)
			if v := strip2(m.View()); m.selectedSession() != "live" || m.heldKeysActive() || !strings.Contains(v, "enter answer") || strings.Contains(v, "keys: menu") {
				t.Fatalf("it only shows: on %s\n%s", m.selectedSession(), v)
			}
			if strings.Contains(m.View(), "\033[1;"+amber+"m❯") {
				t.Error("its ❯ looks as if it had the keys")
			}
			if out, in := len(m.chatAsk()), len(keyType(m, tea.KeyRight).chatAsk()); out != in {
				t.Errorf("going in changes its height: %d rows, then %d", out, in)
			}
			tick(5 * time.Second)
			if m = keyType(m, off); m.selectedSession() != from {
				t.Fatalf("the next arrow moves on: on %s", m.selectedSession())
			}
			for _, k := range []tea.KeyType{tea.KeyEnter, tea.KeyRight} {
				m = keyType(m, onto)
				if m = keyType(m, k); !m.heldKeysActive() || !strings.Contains(strip2(m.View()), "keys: menu") {
					t.Fatalf("%v goes in:\n%s", k, strip2(m.View()))
				}
				tick(5 * time.Second)
				if m = keyType(m, tea.KeyLeft); m.heldKeysActive() || m.selectedSession() != "live" {
					t.Fatal("← comes back to the list, on the same session")
				}
				m = keyType(m, off)
			}
			if len(*calls) != 0 {
				t.Errorf("nothing was answered: %+v", *calls)
			}
		})
	}
}

// With the list on a question, typing searches as on any session.
func TestTypingOnAShownQuestionSearches(t *testing.T) {
	m, calls, onto, _, _ := besideHeld(t, colour())
	m = typeIn(keyType(m, onto), "bu")
	if m.textInput.Value() != "bu" || len(*calls) != 0 {
		t.Errorf("search %q, answered %+v", m.textInput.Value(), *calls)
	}
}

// Tab goes to a question to answer it.
func TestTabLandsInsideAHeldQuestion(t *testing.T) {
	for _, k := range []tea.KeyType{tea.KeyTab, tea.KeyShiftTab} {
		m, calls, _, _, tick := besideHeld(t, colour())
		for i := 0; i < 6 && m.selectedSession() != "live"; i++ {
			m = keyType(m, k)
		}
		if m.selectedSession() != "live" || !m.heldKeysActive() {
			t.Fatalf("%v: on %s, active %v", k, m.selectedSession(), m.heldKeysActive())
		}
		m = keyType(m, tea.KeyEnter)
		if len(*calls) != 0 {
			t.Errorf("%v: an Enter right behind it answered: %+v", k, *calls)
		}
		tick(5 * time.Second)
		if m = keyType(m, tea.KeyEnter); len(*calls) != 1 {
			t.Errorf("%v: then Enter answers: %+v", k, *calls)
		}
	}
}

// A click on a question's row shows it; one on the question goes in, and one
// on its row again gives the keys back to the list.
func TestClicksOnAHeldQuestion(t *testing.T) {
	m, _, onto, _, _ := besideHeld(t, colour())
	m = keyType(m, onto)
	press := func(m model, x, y int) model {
		m, _ = key2(m, tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
		m, _ = key2(m, tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionRelease})
		return m
	}
	row := func(m model, want string, right bool) int {
		return slices.IndexFunc(strings.Split(strip2(m.View()), "\n"), func(l string) bool {
			r := []rune(l)
			w := min(m.sidebarWidth(), len(r))
			if right {
				return strings.Contains(string(r[w:]), want)
			}
			return strings.Contains(string(r[:w]), want)
		})
	}
	name := m.sessionName(m.filtered[m.cursor].conv)
	in := row(m, "Which colour?", true)
	if m = press(m, m.sidebarWidth()+6, in); !m.heldKeysActive() {
		t.Fatalf("a click on the question goes in (row %d):\n%s", in, strip2(m.View()))
	}
	at := row(m, name[:min(len(name), 8)], false)
	if m = press(m, 10, at); m.heldKeysActive() || m.selectedSession() != "live" {
		t.Errorf("a click on its row (%d) leaves it with the list: on %s active %v", at, m.selectedSession(), m.heldKeysActive())
	}
}

func key2(m model, msg tea.Msg) (model, tea.Cmd) {
	res, cmd := m.Update(msg)
	return res.(model), cmd
}

// The message box says whether it has the keyboard, and so does the top row;
// Enter goes back into the one already selected.
func TestTheMessageBoxSaysWhoHasTheKeys(t *testing.T) {
	m := chatModel(t)
	m.width, m.height = 140, 40
	m.selectSession("live")
	m = redraw(m)
	if v := strip2(m.View()); !m.chatFocus || !strings.Contains(v, " esc list ──╯") && !strings.Contains(v, " esc list ") || !strings.Contains(topRow(m), "keys: message") {
		t.Fatalf("in the box:\n%s", v)
	}
	m = keyType(m, tea.KeyEsc)
	if v := strip2(m.View()); m.chatFocus || !strings.Contains(v, " enter to type ") || strings.Contains(topRow(m), "keys: message") {
		t.Fatalf("out of it:\n%s", v)
	}
	if m = keyType(m, tea.KeyEnter); !m.chatFocus || m.selectedSession() != "live" {
		t.Error("Enter goes back in")
	}
	for _, w := range []int{80, 120, 190} {
		m.width = w
		for i, l := range strings.Split(strip2(m.View()), "\n") {
			if n := len([]rune(l)); n > w {
				t.Errorf("at %d, row %d is %d wide", w, i, n)
			}
		}
	}
}

// Alt+←/→ goes past a session with a message half written: the text there
// doesn't turn the next press into a word move.
func TestHistoryKeysPassAHalfWrittenMessage(t *testing.T) {
	m := waitModel(t)
	m.width, m.height = 140, 40
	alt := func(m model, k tea.KeyType) model {
		m, _ = key(m, tea.KeyMsg{Type: k, Alt: true})
		return m
	}
	ids := []string{"menu", "live", "asks"}
	for _, id := range ids {
		m.selectSession(id)
		m = redraw(m)
		if id == "live" {
			m = typeIn(m, "half written")
		}
	}
	m = keyType(m, tea.KeyEsc)
	m.hist.pos = len(m.hist.entries) - 1
	m = alt(m, tea.KeyLeft)
	if m.selectedSession() != "live" || m.chatInput.Value() != "half written" {
		t.Fatalf("back once: on %s, box %q", m.selectedSession(), m.chatInput.Value())
	}
	if m = alt(m, tea.KeyLeft); m.selectedSession() != "menu" {
		t.Fatalf("back again goes past it: on %s", m.selectedSession())
	}
	if m = alt(alt(m, tea.KeyRight), tea.KeyRight); m.selectedSession() != "asks" {
		t.Fatalf("and forward past it: on %s", m.selectedSession())
	}
	// Typed in since, the box has its word moves back.
	m = typeIn(alt(m, tea.KeyLeft), "!")
	at := m.chatInput.Position()
	if m = alt(m, tea.KeyLeft); m.selectedSession() != "live" || m.chatInput.Position() >= at {
		t.Errorf("after typing, Alt+← is a word move: on %s at %d", m.selectedSession(), m.chatInput.Position())
	}
}

// One Enter opens the tab of a session that may be waiting for an approval
// only its tab shows, whether its box had the keys or not.
func TestOneEnterOpensAPossibleApproval(t *testing.T) {
	for _, esc := range []bool{false, true} {
		m := chatModel(t)
		m.width, m.height = 140, 40
		m.selectSession("live")
		m.applyStats(map[string]sessions.SessionStat{"live": waiting(time.Now(), sessions.ApprovalProbably)})
		m = redraw(m)
		if esc {
			m = stroke(m, tea.KeyEsc)
		}
		if m = stroke(m, tea.KeyEnter); !m.resuming {
			t.Errorf("after Esc %v: Enter didn't open its tab", esc)
		}
	}
}

func TestAQuestionOverTheBoxKeepsWhatWasBeingTyped(t *testing.T) {
	tick := menuClock(t)
	m, calls, _ := paneModel(t, colour())
	held := m.heldPrompt
	m.heldPrompt = nil
	m.applyStats(map[string]sessions.SessionStat{"live": {Status: "busy"}})
	m.selectionMoved()
	m = typeIn(redraw(m), "please 1")
	m.heldPrompt = held
	m.applyStats(map[string]sessions.SessionStat{"live": waiting(time.Now(), "input needed")})
	m = keyType(typeIn(redraw(m), "2 go"), tea.KeyEnter)
	if m.textInput.Value() != "" || len(*calls) != 0 || m.heldKeysActive() {
		t.Fatalf("search %q calls %+v active %v", m.textInput.Value(), *calls, m.heldKeysActive())
	}
	tick(3 * time.Second)
	m = keyType(m, tea.KeyEnter)
	if !m.chatFocus || m.chatInput.Value() != "please 12 go" || len(*calls) != 0 {
		t.Fatal("even after a pause, Enter must keep the draft")
	}
	if m = keyType(m, tea.KeyEsc); !m.heldKeysActive() {
		t.Error("Esc gives the question the keys")
	}
}
