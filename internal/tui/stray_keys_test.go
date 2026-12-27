package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
)

// strayState is everything a key with no job on a question must leave alone.
func strayState(m model) string {
	s := fmt.Sprintf("on %s search %q@%d menu %v left %q chat %v %q help %v chord %v", m.selectedSession(), m.textInput.Value(), m.textInput.Position(),
		m.heldKeysActive(), m.menuLeft, m.chatFocus, m.chatInput.Value(), m.helpOpen, m.chording())
	if h, _, ok := m.selectedHeld(); ok {
		mn := mn(m, h)
		s += fmt.Sprintf(" step %d cursor %d picks %v other %v drafts %v notes %v editing %d box %q rev %d", mn.step, mn.cursor, mn.picks, mn.other, mn.drafts, mn.notes, mn.editing, mn.box.Value(), mn.revTop)
	}
	return s
}

// stroke and typeKey press a key without running what it asks for (timers
// among them), so pressing every key stays quick.
func stroke(m model, k tea.KeyType) model { m, _ = key(m, tea.KeyMsg{Type: k}); return m }

func typeKey(m model, s string) model {
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)})
	return m
}

func settle(m model) model {
	res, _ := m.Update(tea.WindowSizeMsg{Width: m.width, Height: m.height})
	return res.(model)
}

// strayKeys are the keys that type or edit: every printable one, a paste,
// several letters read at once, and the search's editing keys.
func strayKeys() []tea.KeyMsg {
	var out []tea.KeyMsg
	for r := rune(' '); r <= '~'; r++ {
		if r == ' ' {
			out = append(out, tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{r}})
			continue
		}
		out = append(out, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	for _, s := range []string{"é", "日", "hello", "12", "jk"} {
		out = append(out, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)})
	}
	for _, s := range []string{"y", "1", "some text", "a\nb"} {
		out = append(out, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s), Paste: true})
	}
	out = append(out, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("b"), Alt: true}, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y"), Alt: true})
	for _, k := range []tea.KeyType{tea.KeyBackspace, tea.KeyDelete, tea.KeyHome, tea.KeyEnd, tea.KeyRight, tea.KeyF1,
		tea.KeyCtrlA, tea.KeyCtrlB, tea.KeyCtrlD, tea.KeyCtrlE, tea.KeyCtrlH, tea.KeyCtrlJ, tea.KeyCtrlK, tea.KeyCtrlU, tea.KeyCtrlV, tea.KeyCtrlW} {
		out = append(out, tea.KeyMsg{Type: k})
	}
	return out
}

// checkStray presses every stray key on a fresh m: one in jobs may do what it
// is documented to, but never types in the search; any other changes nothing.
func checkStray(t *testing.T, jobs string, fresh func() (model, *[]heldCall)) {
	t.Helper()
	oldKilled := killed
	killed.text = "cut earlier"
	oldClip := clipboardImage
	clipboardImage = func() (string, error) { return "", nil }
	t.Cleanup(func() { killed, clipboardImage = oldKilled, oldClip })
	for _, k := range strayKeys() {
		killed.text = "cut earlier"
		m, calls := fresh()
		before := strayState(m)
		m, _ = key(m, k)
		if m.textInput.Value() != "" {
			t.Errorf("%q typed in the search: %q", k, m.textInput.Value())
		}
		if len(k.Runes) == 1 && !k.Paste && !k.Alt && strings.ContainsRune(jobs, k.Runes[0]) {
			continue
		}
		if after := strayState(m); after != before || len(*calls) != 0 {
			t.Errorf("%q changed something:\n  %s\n  %s\n  answered %+v", k, before, after, *calls)
		}
	}
}

func pickAny() mcp.HeldPrompt {
	return mcp.HeldPrompt{ID: "q3", Session: "live", Tool: "AskUserQuestion", Questions: []mcp.HeldQuestion{
		{Question: "Which checks?", Multi: true, Options: []string{"lint", "tests", "vet"}},
	}}
}

// On every kind of held prompt a key either does its own job or nothing: it
// never lands in the search, and the menu keeps the keys.
func TestStrayKeyOnAHeldPromptDoesNothing(t *testing.T) {
	t.Run("single choice", func(t *testing.T) {
		checkStray(t, "jknN?1234", func() (model, *[]heldCall) {
			m, calls, _ := menuPane(t, colour())
			return stroke(m, tea.KeyDown), calls
		})
	})
	t.Run("pick any, one ticked", func(t *testing.T) {
		checkStray(t, "jknN? 1234", func() (model, *[]heldCall) {
			m, calls, _ := menuPane(t, pickAny())
			return stroke(typeKey(m, "2"), tea.KeyDown), calls
		})
	})
	t.Run("permission", func(t *testing.T) {
		checkStray(t, "jkaAdD?123", func() (model, *[]heldCall) {
			m, calls, _ := menuPane(t, bashPrompt())
			return stroke(m, tea.KeyDown), calls
		})
	})
	t.Run("review", func(t *testing.T) {
		checkStray(t, "jk?", func() (model, *[]heldCall) {
			m, calls, tick := menuPane(t, twoQuestions())
			m = stroke(m, tea.KeyEnter)
			tick(time.Second)
			m = stroke(typeKey(m, "1"), tea.KeyEnter)
			tick(time.Second)
			m = settle(m)
			if !strings.Contains(strip2(m.View()), "Review · 2 answers") {
				t.Fatalf("not on the review:\n%s", strip2(m.View()))
			}
			return m, calls
		})
	})
}

// In the boxes typing is typing: Other…, a note and a permission's No take
// every printable key, and none reaches the search.
func TestQuestionBoxesTakeEveryLetter(t *testing.T) {
	open := map[string]func() model{
		"Other…": func() model { m, _, _ := menuPane(t, colour()); return stroke(m, tea.KeyUp) },
		"note":   func() model { m, _, _ := menuPane(t, colour()); return typeKey(m, "n") },
		"No":     func() model { m, _, _ := menuPane(t, bashPrompt()); return typeKey(m, "3") },
	}
	for name, fresh := range open {
		t.Run(name, func(t *testing.T) {
			for r := rune(' '); r <= '~'; r++ {
				m := typeKey(fresh(), string(r))
				h, _, _ := m.selectedHeld()
				if mn := mn(m, h); mn.box.Value() != string(r) || m.textInput.Value() != "" || !m.heldKeysActive() {
					t.Errorf("%q: box %q search %q active %v", r, mn.box.Value(), m.textInput.Value(), m.heldKeysActive())
				}
			}
		})
	}
}

// Several stray keys in a row, then a real one: the question is as it was,
// with a hint of how to search, and Esc then typing does search.
func TestStrayKeysThenAnswer(t *testing.T) {
	m, calls, _ := menuPane(t, colour())
	m = stroke(m, tea.KeyDown)
	m = typeIn(m, "xyz")
	if v := strip2(m.View()); !strings.Contains(v, "to search: esc, then type") || !strings.Contains(v, "enter sends → Green") {
		t.Errorf("a stray letter says how to search:\n%s", v)
	}
	m = stroke(m, tea.KeyUp)
	if strings.Contains(strip2(m.View()), "to search: esc") {
		t.Error("the hint goes with the next key")
	}
	m = stroke(m, tea.KeyEsc)
	m = typeIn(m, "bu")
	if m.textInput.Value() != "bu" || len(*calls) != 0 {
		t.Fatalf("Esc, then typing, searches: %q %+v", m.textInput.Value(), *calls)
	}
}

// A question focused from a search keeps that search as it was.
func TestStrayKeyKeepsTheSearchBehindAQuestion(t *testing.T) {
	m, calls, tick := menuPane(t, colour())
	m = typeIn(stroke(m, tea.KeyEsc), "busy")
	m = settle(stroke(m, tea.KeyEnter))
	tick(time.Second)
	before := strayState(m)
	for _, k := range strayKeys() {
		if len(k.Runes) == 1 && !k.Paste && strings.ContainsRune("jknN1234", k.Runes[0]) {
			continue
		}
		if m, _ = key(m, k); strayState(m) != before {
			t.Fatalf("%q changed something:\n  %s\n  %s", k, before, strayState(m))
		}
	}
	if len(*calls) != 0 {
		t.Fatalf("answered: %+v", *calls)
	}
}

// Closing a popup, a screen or a chord opened over the question gives it the
// keys again, whether it was selected, focused after Esc, or found by search.
func TestQuestionHasTheKeysAfterAPopup(t *testing.T) {
	start := map[string]func(model) model{
		"selected":      func(m model) model { return m },
		"back from esc": func(m model) model { return stroke(stroke(m, tea.KeyEsc), tea.KeyEnter) },
		"from a search": func(m model) model { return stroke(typeIn(stroke(m, tea.KeyEsc), "busy"), tea.KeyEnter) },
	}
	over := map[string][]tea.KeyMsg{
		"links":         {{Type: tea.KeyCtrlO}, {Type: tea.KeyEsc}},
		"changelog":     {{Type: tea.KeyCtrlL}, {Type: tea.KeyEsc}},
		"PR screen":     {{Type: tea.KeyCtrlG}, {Type: tea.KeyEsc}},
		"palette":       {{Type: tea.KeyCtrlT}, {Type: tea.KeyRunes, Runes: []rune("f")}, {Type: tea.KeyEsc}},
		"unknown chord": {{Type: tea.KeyCtrlX}, {Type: tea.KeyRunes, Runes: []rune("j")}},
	}
	for from, set := range start {
		for name, keys := range over {
			t.Run(from+"/"+name, func(t *testing.T) {
				m, calls, tick := menuPane(t, colour())
				m = settle(set(m))
				tick(time.Second)
				before := strayState(m)
				if !m.heldKeysActive() {
					t.Fatal("the menu should have the keys to begin with")
				}
				for _, k := range keys {
					m, _ = key(m, k)
				}
				m = settle(m)
				if after := strayState(m); after != before || len(*calls) != 0 {
					t.Errorf("not as it was:\n  %s\n  %s", before, after)
				}
			})
		}
	}
}

// The "ccs updated itself" note closes on any key: over a question that key
// does no more, and the question then has the keys.
func TestKeyThatClosesTheUpdatedNoteStopsThere(t *testing.T) {
	m, calls, _ := menuPane(t, colour())
	before := strayState(m)
	m.updatedOpen = true
	m = typeKey(m, "x")
	if after := strayState(m); m.updatedOpen || after != before || len(*calls) != 0 {
		t.Errorf("open %v:\n  %s\n  %s", m.updatedOpen, before, after)
	}
}

// The PR screen covers the question: its keys never move the menu beneath.
func TestPRScreenKeysLeaveTheQuestionAlone(t *testing.T) {
	m, calls, _ := menuPane(t, colour())
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlG})
	h, _, _ := m.selectedHeld()
	for _, k := range []string{"j", "n", "2"} {
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)})
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if mn := mn(m, h); mn.cursor != 0 || mn.editing != boxNone || len(*calls) != 0 {
		t.Errorf("the menu under the PR screen took keys: cursor %d editing %d calls %+v", mn.cursor, mn.editing, *calls)
	}
}

// A question only its tab can answer, gone to with Tab: a stray key does nothing there either.
// Esc leaves it, still selected, and typing then searches.
func TestStrayKeyOnAnUnheldQuestion(t *testing.T) {
	fresh := func() (model, *[]heldCall) {
		m, now := flashModel(t)
		m.applyStats(map[string]sessions.SessionStat{"live": waiting(*now, "input needed")})
		m.landOn("live") // as Tab does
		return settle(m), &[]heldCall{}
	}
	checkStray(t, "?", fresh)
	m, _ := fresh()
	if m.searchHasKeys() {
		t.Error("the search draws its cursor though typing doesn't reach it")
	}
	m = typeKey(m, "x")
	if v := strip2(m.View()); !strings.Contains(v, "to search: esc, then type") {
		t.Errorf("a stray letter says how to search:\n%s", v)
	}
	m = stroke(m, tea.KeyEsc)
	if m.selectedSession() != "live" || !m.searchHasKeys() {
		t.Fatalf("Esc leaves it, still selected: on %s", m.selectedSession())
	}
	if m = typeKey(m, "b"); m.textInput.Value() != "b" {
		t.Fatalf("then typing searches: %q", m.textInput.Value())
	}
}

// While ccs waits for its copy of a question to arrive, a letter doesn't slip
// into the search ahead of the menu.
func TestStrayKeyBeforeTheHeldCopyArrives(t *testing.T) {
	m, now := flashModel(t)
	stubHeld(t)
	m.holdTaken = *now
	m.applyStats(map[string]sessions.SessionStat{"live": waiting(*now, "input needed")})
	m.landOn("live") // as Tab does
	m = typeKey(settle(m), "x")
	m.applyHeld(heldMsg{prompts: []mcp.HeldPrompt{fruitHeld()}})
	if m = settle(m); m.textInput.Value() != "" || !m.heldKeysActive() {
		t.Errorf("search %q, menu active %v", m.textInput.Value(), m.heldKeysActive())
	}
}

// Moving onto a running session with a search typed puts you in its box, and
// the search row says how to get back: Esc keeps the search, and typing goes on
// refining it.
func TestEscFromTheBoxCarriesOnTheSearch(t *testing.T) {
	const hint = "esc: back to this search"
	m := waitModel(t)
	m.width, m.height = 140, 40
	m.chatFocus = false
	m = typeIn(m, "bus")
	if strings.Contains(strip2(m.View()), hint) {
		t.Error("the search has the keys: nothing to go back to")
	}
	m = selectLive(m)
	m.selectionMoved() // as ↑/↓ or a click does
	m = typeIn(m, "hello")
	if m.chatInput.Value() != "hello" || m.textInput.Value() != "bus" {
		t.Fatalf("typing is the box's: box %q search %q", m.chatInput.Value(), m.textInput.Value())
	}
	if v := strip2(m.View()); !strings.Contains(v, hint) {
		t.Errorf("nothing says how to get back:\n%s", v)
	}
	m = stroke(m, tea.KeyEsc)
	if m.chatFocus || m.textInput.Value() != "bus" {
		t.Fatalf("Esc goes back to the search, kept: box %v search %q", m.chatFocus, m.textInput.Value())
	}
	if m = typeIn(m, "y"); m.textInput.Value() != "busy" || m.chatInput.Value() == "helloy" {
		t.Errorf("typing goes on refining it: search %q box %q", m.textInput.Value(), m.chatInput.Value())
	}
}

// ^T Y shows the same menu: a stray key there changes nothing, and it has no
// search to point to.
func TestStrayKeyOnTheNeedsYouScreen(t *testing.T) {
	checkStray(t, "jknN?1234", func() (model, *[]heldCall) {
		m, calls, tick := menuPane(t, colour())
		m = typeKey(stroke(m, tea.KeyCtrlT), "y")
		tick(3 * time.Second)
		m = stroke(settle(m), tea.KeyEnter)
		tick(3 * time.Second)
		if m.needs == nil || !m.heldKeysActive() {
			t.Fatal("the needs-you screen shows the menu, with the keys")
		}
		if v := strip2(typeKey(m, "x").View()); strings.Contains(v, "to search:") {
			t.Fatalf("no search there:\n%s", v)
		}
		return m, calls
	})
}

// A y/n question takes its own keys and nothing else, a paste's text
// arriving late included.
func TestStrayKeyOnAYesNoQuestion(t *testing.T) {
	checkStray(t, "yYnNfF", func() (model, *[]heldCall) {
		m, calls, _ := menuPane(t, colour())
		m.confirmStop = "live"
		if !m.prompting() {
			t.Fatal("no question")
		}
		return m, calls
	})
	for _, set := range []func(*model){
		func(m *model) { m.confirmStop = "live" },
		func(m *model) { m.launchStep = 1 },
		func(*model) {},
	} {
		m, _, _ := menuPane(t, colour())
		set(&m)
		if m = pasteText(t, m, "late"); m.textInput.Value() != "" {
			t.Errorf("a paste landed in the search: %q", m.textInput.Value())
		}
	}
}

// pasteText delivers a ^V paste's result. Only textinput.Paste can make that
// message, from the clipboard's own command: a stand-in for pbpaste here.
func pasteText(t *testing.T, m model, s string) model {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("the clipboard's command can only be stood in for on macOS")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pbpaste"), []byte("#!/bin/sh\nprintf %s '"+s+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	res, _ := m.Update(textinput.Paste())
	return res.(model)
}
