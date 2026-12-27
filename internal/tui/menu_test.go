package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/mcp"
)

// menuClock stubs heldNow; tick moves it on.
func menuClock(t *testing.T) func(time.Duration) {
	t.Helper()
	now := time.Now()
	old := heldNow
	heldNow = func() time.Time { return now }
	t.Cleanup(func() { heldNow = old })
	return func(d time.Duration) { now = now.Add(d) }
}

// menuPane is a held question prompt's session selected and gone into with →,
// so its menu has the keys, past the first-appearance pause.
func menuPane(t *testing.T, h mcp.HeldPrompt) (model, *[]heldCall, func(time.Duration)) {
	t.Helper()
	// Deliver the refresh from entering the pane without waiting a quarter
	// of a second for each key in the exhaustive keyboard tests.
	oldTimer := chatTimer
	chatTimer = func(_ time.Duration, f func(time.Time) tea.Msg) tea.Cmd {
		return func() tea.Msg { return f(heldNow()) }
	}
	defer func() { chatTimer = oldTimer }()
	tick := menuClock(t)
	m, calls, _ := paneModel(t, h)
	m.showMenu(m.heldShown())
	if m.heldKeysActive() {
		t.Fatal("selected, it only shows: the list has the keys")
	}
	if m = keyType(m, tea.KeyRight); !m.heldKeysActive() {
		t.Fatal("→ goes into it")
	}
	tick(time.Second)
	return m, calls, tick
}

func colour() mcp.HeldPrompt {
	return mcp.HeldPrompt{ID: "q1", Session: "live", Tool: "AskUserQuestion", Questions: []mcp.HeldQuestion{
		{Question: "Which colour?", Header: "Colour", Options: []string{"Red", "Green", "Blue"}, Descriptions: []string{"warm", "", "cool"}},
	}}
}

func twoQuestions() mcp.HeldPrompt {
	return mcp.HeldPrompt{ID: "q2", Session: "live", Tool: "AskUserQuestion", Questions: []mcp.HeldQuestion{
		{Question: "Ship it?", Options: []string{"Yes", "No"}},
		{Question: "Which checks?", Multi: true, Options: []string{"lint", "tests", "vet"}},
	}}
}

func ctrl(m model, k tea.KeyType) model { return keyType(m, k) }

// One question: ↑/↓ and j/k move the cursor over the options and Other…
// once it has the keys, the footer says what Enter sends, and
// Enter sends it, with no y/n. The pane says the menu has the keys.
func TestMenuSingleQuestion(t *testing.T) {
	m, calls, _ := menuPane(t, colour())
	v := strip2(m.View())
	for _, want := range []string{"also in its tab", "esc list", "Colour · 1 of 1", "Which colour?", "1. Red", "warm", "Other…", "enter sends → Red"} {
		if !strings.Contains(v, want) {
			t.Errorf("the menu lacks %q:\n%s", want, v)
		}
	}
	m = keyType(m, tea.KeyDown)
	m = press(m, "j")
	m = press(m, "k")
	m = keyType(m, tea.KeyUp)
	m = keyType(m, tea.KeyUp) // wraps to Other…
	m = keyType(m, tea.KeyDown)
	m = keyType(m, tea.KeyDown) // Green
	if m.textInput.Value() != "" {
		t.Fatalf("j and k are the menu's, not the search's: %q", m.textInput.Value())
	}
	if v := strip2(m.View()); !strings.Contains(v, "enter sends → Green") {
		t.Errorf("the footer follows the cursor:\n%s", v)
	}
	m = keyType(m, tea.KeyEnter)
	if len(*calls) != 1 || (*calls)[0].choice != "answer" || (*calls)[0].labels[0][0] != "Green" {
		t.Fatalf("Enter picks and sends at once: %+v", *calls)
	}
}

// A digit only highlights its option (a pick-any one: ticks it); Enter
// always sends, for every kind of question.
func TestMenuDigitHighlights(t *testing.T) {
	m, calls, _ := menuPane(t, colour())
	m = press(m, "3")
	if len(*calls) != 0 || !strings.Contains(strip2(m.View()), "enter sends → Blue") {
		t.Fatalf("a digit highlights, never sends: %+v", *calls)
	}
	m = keyType(m, tea.KeyEnter)
	if len(*calls) != 1 || (*calls)[0].labels[0][0] != "Blue" {
		t.Fatalf("Enter sends the highlighted option: %+v", *calls)
	}
	m, calls, _ = menuPane(t, colour())
	if m = press(m, "7"); len(*calls) != 0 || !strings.Contains(m.heldNote, "1-4") { // Other… is 4
		t.Error("a digit past the options sends nothing")
	}
}

// Clearing a search leaves the keys with the list: typing searches again, and
// Enter is the way into the question. The search draws no cursor while the
// menu has the keys, so focus never looks like it's in the search.
func TestClearedSearchLeavesTheKeysWithTheList(t *testing.T) {
	m, calls, tick := menuPane(t, colour())
	if m.searchHasKeys() {
		t.Error("the menu has the keys, yet the search row draws its cursor")
	}
	m = keyType(m, tea.KeyEsc)
	m.items = []listItem{m.filtered[m.cursor]} // clearing search selects the first row, here the menu owner
	m.textInput.SetValue("q")                  // the list left unfiltered, so the selection stays
	if m.heldKeysActive() {
		t.Fatal("a search being typed has the keys")
	}
	if !m.searchHasKeys() {
		t.Error("the search has the keys but draws no cursor")
	}
	m = keyType(m, tea.KeyBackspace)
	if m.selectedSession() != "live" {
		t.Fatalf("clearing the search moved the selection to %q", m.selectedSession())
	}
	if m.heldKeysActive() || !m.searchHasKeys() {
		t.Fatal("a cleared search leaves the keys with the list")
	}
	m = keyType(m, tea.KeyEnter)
	if len(*calls) != 0 || !m.heldKeysActive() {
		t.Fatalf("Enter goes in, answering nothing: calls %+v active %v", *calls, m.heldKeysActive())
	}
	tick(2 * time.Second)
	m = press(m, "j")
	if m.textInput.Value() != "" || !strings.Contains(strip2(m.View()), "enter sends → Green") {
		t.Fatalf("then j is the menu's: search %q\n%s", m.textInput.Value(), strip2(m.View()))
	}
}

// Esc, or ← at its first question, leaves the menu for the list, where ↑/↓
// and ^P/^N move past the question however often they reach it; → and Enter go
// back in. From inside, ^P/^N still move the list.
func TestMenuEscAndTheList(t *testing.T) {
	m, _, _ := menuPane(t, colour())
	on := func(m model) string { return m.filtered[m.cursor].conv.SessionID }
	if m = ctrl(m, tea.KeyCtrlN); on(m) == "live" {
		t.Fatal("^N moves the list while the menu has the keys")
	}
	if m = ctrl(m, tea.KeyCtrlP); on(m) != "live" || m.heldKeysActive() {
		t.Fatalf("^P back, only showing it: on %s, menu active %v", on(m), m.heldKeysActive())
	}
	m = keyType(keyType(m, tea.KeyRight), tea.KeyEsc)
	if v := strip2(m.View()); m.heldKeysActive() || !strings.Contains(v, "enter answer · ^X O its tab") || strings.Contains(v, "keys: menu") {
		t.Fatalf("Esc leaves the menu:\n%s", strip2(m.View()))
	}
	m = keyType(m, tea.KeyDown)
	if on(m) == "live" {
		t.Fatal("after Esc, ↓ moves the list")
	}
	m = keyType(m, tea.KeyUp)
	if on(m) != "live" || m.heldKeysActive() {
		t.Fatalf("selected again, the list keeps the keys: on %s active %v", on(m), m.heldKeysActive())
	}
	if m = keyType(m, tea.KeyRight); !m.heldKeysActive() {
		t.Error("→ gives the menu the keys again")
	}
	if m = keyType(m, tea.KeyLeft); m.heldKeysActive() || on(m) != "live" {
		t.Error("← at the first question is back to the list")
	}
}

// A question that has just appeared ignores Enter, digits and Space for
// menuFresh; arrows work at once.
func TestMenuFirstAppearanceGuard(t *testing.T) {
	tick := menuClock(t)
	m, calls, _ := paneModel(t, colour())
	m.showMenu(m.heldShown())
	m = keyType(m, tea.KeyRight)
	m = keyType(m, tea.KeyEnter)
	m = press(m, "1")
	if len(*calls) != 0 {
		t.Fatalf("an unread question isn't answered: %+v", *calls)
	}
	m = keyType(m, tea.KeyDown)
	tick(600 * time.Millisecond)
	m = keyType(m, tea.KeyEnter)
	if len(*calls) != 1 || (*calls)[0].labels[0][0] != "Green" {
		t.Errorf("the arrow moved at once; Enter picks once read: %+v", *calls)
	}
}

// The help popup hides the menu: no key reaches it there, even when it had
// focus from an auto-select, and closing it re-arms the first-appearance
// guard.
func TestMenuNotBehindHelp(t *testing.T) {
	m, calls, tick := menuPane(t, colour())
	m.heldFocus = true
	m.helpOpen = true
	if !m.heldFocus || m.heldKeysActive() {
		t.Fatalf("help open, the menu loses the keys: focus %v", m.heldFocus)
	}
	m = press(m, "2")
	m = keyType(m, tea.KeyEnter)
	if len(*calls) != 0 {
		t.Fatalf("a key over help answers nothing: %+v", *calls)
	}
	m = keyType(m, tea.KeyEsc)
	if m.helpOpen || !m.heldKeysActive() {
		t.Fatalf("help closed, the menu has the keys: help %v", m.helpOpen)
	}
	m = keyType(m, tea.KeyEnter)
	if len(*calls) != 0 {
		t.Fatalf("shown again, the guard is re-armed: %+v", *calls)
	}
	tick(time.Second)
	m = keyType(m, tea.KeyEnter)
	if len(*calls) != 1 || (*calls)[0].labels[0][0] != "Red" {
		t.Errorf("then Enter sends: %+v", *calls)
	}
}

// Several questions: each answered in turn (a pick-any one with Space and
// digits, Enter confirming, an empty set refused), ← goes back keeping the
// answers, a review lists them, ← goes back from it, Enter submits.
func TestMenuSeveralQuestions(t *testing.T) {
	m, calls, tick := menuPane(t, twoQuestions())
	m = press(m, "1") // highlights Yes
	m = keyType(m, tea.KeyEnter)
	if len(*calls) != 0 || !strings.Contains(strip2(m.View()), "2 of 2") {
		t.Fatalf("on to question 2: %+v\n%s", *calls, strip2(m.View()))
	}
	if strings.Contains(strip2(m.View()), "enter sends →") {
		t.Error("several questions end on the review, not a footer")
	}
	tick(time.Second)
	m = keyType(m, tea.KeyEnter)
	if !strings.Contains(m.heldNote, "tick at least one") {
		t.Errorf("an empty pick-any set is refused: %q", m.heldNote)
	}
	m = press(m, " ") // tick lint
	m = press(m, "3") // tick vet
	m = press(m, "1") // untick lint
	m = press(m, "1") // tick lint again
	m = keyType(m, tea.KeyLeft)
	if v := strip2(m.View()); !strings.Contains(v, "1 of 2") || !strings.Contains(v, "1. Yes ✓") {
		t.Fatalf("← back, the answer kept:\n%s", v)
	}
	tick(time.Second)
	m = keyType(m, tea.KeyEnter) // keeps Yes (cursor starts on it)
	tick(time.Second)
	if v := strip2(m.View()); !strings.Contains(v, "1. [x] lint") || !strings.Contains(v, "3. [x] vet") {
		t.Fatalf("question 2's ticks kept:\n%s", v)
	}
	m = keyType(m, tea.KeyEnter)
	v := strip2(m.View())
	if strings.Contains(v, "tick at least one") {
		t.Errorf("the refusal goes once the question is answered:\n%s", v)
	}
	if !strings.Contains(v, "Review · 2 answers") || !strings.Contains(v, "→ Yes") || !strings.Contains(v, "→ lint, vet") || len(*calls) != 0 {
		t.Fatalf("the review:\n%s", v)
	}
	m = keyType(m, tea.KeyLeft)
	if !strings.Contains(strip2(m.View()), "2 of 2") {
		t.Fatal("← goes back from the review")
	}
	tick(time.Second)
	m = keyType(m, tea.KeyEnter)
	tick(time.Second)
	m = keyType(m, tea.KeyEnter) // submit
	if len(*calls) != 1 || strings.Join((*calls)[0].labels[0], ",") != "Yes" || strings.Join((*calls)[0].labels[1], ",") != "lint,vet" {
		t.Errorf("submitted: %+v", *calls)
	}
}

// n puts a note on a question's answer: prefilled when edited, Esc
// cancels, an empty note removes it; it shows dim under the question and
// in the footer, and goes with the answer.
func TestMenuNotes(t *testing.T) {
	m, calls, _ := menuPane(t, colour())
	m = press(m, "n")
	m = typeIn(m, "warm please")
	m = keyType(m, tea.KeyEnter)
	v := strip2(m.View())
	if !strings.Contains(v, "note: warm please") || !strings.Contains(v, "enter sends → Red") || !strings.Contains(v, "note: warm please") || len(*calls) != 0 {
		t.Fatalf("the note shows, nothing sent:\n%s", v)
	}
	m = press(m, "n")
	if got := m.menus["q1"].box.Value(); got != "warm please" {
		t.Errorf("prefilled: %q", got)
	}
	m = typeIn(m, " no")
	m = keyType(m, tea.KeyEsc)
	if m.menus["q1"].notes[0] != "warm please" {
		t.Errorf("Esc cancels: %q", m.menus["q1"].notes[0])
	}
	m = press(m, "n")
	m = ctrl(m, tea.KeyCtrlU)
	m = keyType(m, tea.KeyEnter)
	if _, ok := m.menus["q1"].notes[0]; ok || strings.Contains(strip2(m.View()), "note:") {
		t.Error("an empty note removes it")
	}
	m = press(m, "n")
	m = typeIn(m, "brighter")
	m = keyType(m, tea.KeyEnter)
	m = keyType(m, tea.KeyEnter)
	if len(*calls) != 1 || (*calls)[0].labels[0][0] != "Red" || (*calls)[0].notes[0] != "brighter" {
		t.Errorf("the note goes with the answer: %+v", *calls)
	}
}

// The review shows each question (cut if it must be), then the whole
// answer and note, wrapped: exactly what will be sent.
func TestMenuReviewShowsTheWholeAnswer(t *testing.T) {
	long := mcp.HeldPrompt{ID: "q3", Session: "live", Tool: "AskUserQuestion", Questions: []mcp.HeldQuestion{
		{Question: "Which of these many interesting and lengthy options would you choose for the release " + strings.Repeat("plan ", 20), Options: []string{"A", "B"}},
		{Question: "Ship it?", Options: []string{"Yes", "No"}},
	}}
	m, calls, tick := menuPane(t, long)
	answer := "a long answer of my own " + strings.Repeat("with many words ", 8) + "and the very end"
	m = keyType(m, tea.KeyUp)
	m = keyType(m, tea.KeyEnter)
	m = typeIn(m, answer)
	m = keyType(m, tea.KeyEnter)
	tick(time.Second)
	m = press(m, "n")
	m = typeIn(m, "a note that also runs long "+strings.Repeat("and on ", 10)+"to its end")
	m = keyType(m, tea.KeyEnter)
	m = keyType(m, tea.KeyEnter)
	tick(time.Second)
	lines := m.menuLines(long, 40, true)
	joined := strings.Join(strings.Fields(strip2(strings.Join(lines, " "))), " ")
	for _, want := range []string{"Review · 2 answers", "→ (Other) " + strings.Join(strings.Fields(answer), " "), "and on to its end", "→ Yes"} {
		if !strings.Contains(joined, want) {
			t.Errorf("the review lacks %q:\n%s", want, strings.Join(lines, "\n"))
		}
	}
	for _, l := range lines {
		if w := len([]rune(strip2(l))); w > 41 {
			t.Errorf("a line wider than the pane (%d): %q", w, strip2(l))
		}
	}
	m = keyType(m, tea.KeyEnter)
	if len(*calls) != 1 || (*calls)[0].labels[0][0] != answer || (*calls)[0].notes[1] == "" {
		t.Errorf("what the review showed is sent: %+v", *calls)
	}
}

// A prompt replaced while being answered (the same session, a new held
// prompt with a new id) starts its own menu afresh; the old one's
// progress is forgotten.
func TestMenuPromptReplaced(t *testing.T) {
	m, calls, _ := menuPane(t, twoQuestions())
	m = keyType(m, tea.KeyEnter) // Yes: on to question 2
	if m.menus["q2"].step != 1 {
		t.Fatal("on question 2")
	}
	next := twoQuestions()
	next.ID = "q2-new"
	heldPrompts = func() ([]mcp.HeldPrompt, error) { return []mcp.HeldPrompt{next}, nil }
	m.heldAt, m.heldBusy = time.Time{}, false
	m = run(m, m.heldCmd())
	m.showMenu(m.heldShown())
	if m.menus["q2"] != nil || m.menus["q2-new"] == nil || m.menus["q2-new"].step != 0 {
		t.Fatalf("the new prompt's menu starts afresh: %+v", m.menus)
	}
	if v := strip2(m.View()); !strings.Contains(v, "1 of 2") {
		t.Errorf("the new prompt shows from its first question:\n%s", v)
	}
	m = keyType(m, tea.KeyEnter) // within its guard: nothing
	if len(*calls) != 0 {
		t.Errorf("nothing sent for either: %+v", *calls)
	}
}

// T sends it back to its tab from any step; Esc at the first question
// leaves the menu and keeps the progress.
func TestMenuEscAndNoT(t *testing.T) {
	m, calls, tick := menuPane(t, twoQuestions())
	m = keyType(m, tea.KeyEnter)
	tick(time.Second)
	m = keyType(m, tea.KeyLeft)
	m = keyType(m, tea.KeyEsc)
	if m.heldKeysActive() {
		t.Fatal("Esc at the first question leaves the menu")
	}
	m = keyType(m, tea.KeyRight)
	if !m.heldKeysActive() || !strings.Contains(strip2(m.View()), "1. Yes ✓") {
		t.Fatalf("progress kept:\n%s", strip2(m.View()))
	}
	// T is gone: the menu is in its tab too, so there's nothing to send back.
	m = press(m, "t")
	if len(*calls) != 0 {
		t.Errorf("t sends nothing: %+v", *calls)
	}
	if strings.Contains(strip2(m.View()), "back to its tab") {
		t.Error("no hint offers T")
	}
	for _, sc := range m.shortcuts() {
		if sc[0] == "T" || strings.Contains(sc[1], "back to its tab") {
			t.Errorf("help still offers %q: %q", sc[0], sc[1])
		}
	}
}

// After an auto-select, keys still being typed are dropped, Enter included.
func TestMenuAfterAutoSelect(t *testing.T) {
	tick := menuClock(t)
	m, calls, _ := paneModel(t, colour())
	m.lastKeyAt, m.autoFocus = heldNow().Add(-time.Hour), true
	m.cursor = 0
	if m.filtered[0].conv.SessionID == "live" {
		m.cursor = 1
	}
	m.autoSelect()
	if !m.heldFocus {
		t.Fatal("auto-selected")
	}
	tick(700 * time.Millisecond)
	m = keyType(m, tea.KeyEnter)
	if len(*calls) != 0 || !strings.Contains(m.heldNote, "paused") {
		t.Errorf("dropped: %+v %q", *calls, m.heldNote)
	}
	m = press(m, "3")
	if len(*calls) != 0 {
		t.Errorf("a digit after an auto-select never sends: %+v", *calls)
	}
}

// A paste (a message that isn't a key) goes to the held menu's open box,
// Other or a note, never to the search beneath.
func TestPasteReachesTheMenusBoxes(t *testing.T) {
	for _, open := range []string{"other", "note"} {
		t.Run(open, func(t *testing.T) {
			m, _, _ := menuPane(t, colour())
			if open == "other" {
				m = keyType(m, tea.KeyUp) // Other…
				m = keyType(m, tea.KeyEnter)
			} else {
				m = press(m, "n")
			}
			mn := m.menus[colour().ID]
			want := map[string]int{"other": boxOther, "note": boxNote}[open]
			if mn == nil || mn.editing != want {
				t.Fatalf("the %s box is open: %+v", open, mn)
			}
			if in := m.keyboardBox(); in != &mn.box {
				t.Errorf("the %s box has the paste", open)
			}
			before := m.textInput.Value()
			res, _ := m.Update(struct{ fake string }{"pasted"}) // a message that isn't a key
			if res.(model).textInput.Value() != before {
				t.Error("the search box under the menu changed")
			}
		})
	}
}

func TestMenuPaneDoesNotWaitForRealRefresh(t *testing.T) {
	old := chatTimer
	defer func() { chatTimer = old }()
	chatTimer = func(time.Duration, func(time.Time) tea.Msg) tea.Cmd {
		t.Fatal("menu fixture scheduled a real refresh")
		return nil
	}
	menuPane(t, colour())
}

func TestHeldPasteBeforeEnter(t *testing.T) {
	for _, mode := range []string{"permission", "other", "multi", "note", "changed", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			h := colour()
			var m model
			var calls *[]heldCall
			if mode == "permission" {
				h = bashPrompt()
				m, calls, _ = permPane(t, h)
				m = press(m, "3")
			} else {
				h.Questions[0].Multi = mode == "multi"
				m, calls, _ = menuPane(t, h)
				if mode == "note" {
					m = press(m, "n")
				} else {
					m = keyType(m, tea.KeyUp)
				}
			}
			mn := m.menus[h.ID]
			if mn == nil || mn.editing == boxNone {
				t.Fatalf("no input: %+v", mn)
			}
			m, read := key(m, tea.KeyMsg{Type: tea.KeyCtrlV})
			if read == nil || m.clipPending == nil {
				t.Fatal("no clipboard read scheduled")
			}
			// Supply a synthetic result without accessing the user's clipboard.
			result := clipTextMsg{target: *m.clipPending, text: tea.KeyMsg{Type: tea.KeyRunes, Paste: true, Runes: []rune("test first")}}
			m, again := key(m, tea.KeyMsg{Type: tea.KeyCtrlV})
			if again != nil || m.clipPending == nil {
				t.Fatal("started a duplicate read")
			}
			m, submit := key(m, tea.KeyMsg{Type: tea.KeyEnter})
			if submit != nil || len(*calls) > 0 || mn.editing == boxNone {
				t.Fatal("submitted before the paste")
			}
			switch mode {
			case "changed":
				m = press(m, "x")
			case "cancelled":
				m = keyType(m, tea.KeyEsc)
			}
			n, _ := m.Update(result)
			m = n.(model)
			if m.clipPending != nil || m.textInput.Value() != "" || m.chatInput.Value() != "" {
				t.Error("paste reached another box or never finished")
			}
			if mode == "changed" || mode == "cancelled" {
				if strings.Contains(mn.box.Value(), "test first") {
					t.Fatal("stale paste landed")
				}
				return
			}
			if mn.box.Value() != "test first" {
				t.Fatalf("paste lost: %q", mn.box.Value())
			}
			if mn.editing == boxOther && mn.drafts[mn.step] != "test first" {
				t.Fatal("Other draft lost")
			}
			m = keyType(m, tea.KeyEnter)
			if mode == "note" {
				if mn.notes[0] != "test first" {
					t.Fatal("lost note")
				}
				return
			}
			if len(*calls) != 1 {
				t.Fatalf("answer after paste: %+v", *calls)
			}
			call := (*calls)[0]
			if mode == "permission" {
				if call.choice != "deny" || call.notes[0] != "test first" {
					t.Errorf("denial lost its note: %+v", call)
				}
			} else if !call.other[0] || strings.Join(call.labels[0], "") != "test first" {
				t.Errorf("wrong Other answer: %+v", call)
			}
		})
	}
}
