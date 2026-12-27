package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/decisions"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// backSends catches what would be sent, failing with err.
func backSends(t *testing.T, err error) *[]string {
	t.Helper()
	was, sent := deliverBack, &[]string{}
	deliverBack = func(kind string, target sessions.LiveSession, id, name, text string) (string, error) {
		*sent = append(*sent, fmt.Sprintf("%s %d %s", id, target.PID, text))
		if err != nil {
			return "✗ Couldn't reach " + name, err
		}
		return "✓ Sent to " + name + " via its message socket", nil
	}
	t.Cleanup(func() { deliverBack = was })
	return sent
}

func enterKey(m model) (model, tea.Cmd) { return key(m, tea.KeyMsg{Type: tea.KeyEnter}) }

// saved is the kept decision that replaces id.
func saved(t *testing.T, id string) (decisions.Decision, bool) {
	t.Helper()
	ds, err := decisions.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range ds {
		if d.Replaces == id {
			return d, true
		}
	}
	return decisions.Decision{}, false
}

// decUp is decModel with the sessions ids running, on the screen, the
// cursor on the worker's decision.
func decUp(t *testing.T, ids ...string) model {
	t.Helper()
	m := decModel(t)
	m.live, m.livePIDs = map[string]bool{}, map[string]int{}
	for i, id := range ids {
		m.live[id], m.livePIDs[id] = true, 100+i
	}
	m = openDecs(t, m)
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	return m
}

func TestSendDecisionBack(t *testing.T) {
	sent := backSends(t, nil)
	m := decUp(t, "o", "w")
	m, _ = chord(m, "b")
	if m.back == nil {
		t.Fatalf("^X B opens it:\n%s", strip2(m.View()))
	}
	m, _ = enterKey(m)
	if len(*sent) != 0 || !strings.Contains(strip2(m.View()), "say what you'd rather have") {
		t.Errorf("nothing typed, nothing sent:\n%s", strip2(m.View()))
	}
	m = listType(m, "retries in the caller")
	v := strip2(m.View())
	for _, want := range []string{"To       worker", `You decided: "Kept retries in the job queue". I'd rather have this instead:`, "enter send", "esc drop it"} {
		if !strings.Contains(v, want) {
			t.Errorf("before sending, no %q in\n%s", want, v)
		}
	}
	if _, ok := saved(t, "retry"); ok {
		t.Fatal("saved before it was sent")
	}
	m, cmd := enterKey(m)
	if m2, again := enterKey(m); again != nil || m2.back == nil {
		t.Error("enter again while it's going sends nothing more")
	}
	res, _ := m.Update(cmd())
	m = res.(model)
	want := `w 101 You decided: "Kept retries in the job queue". I'd rather have this instead: retries in the caller`
	if len(*sent) != 1 || (*sent)[0] != want {
		t.Fatalf("sent %q", *sent)
	}
	d, ok := saved(t, "retry")
	if !ok || d.By != decisions.ByUser || d.Via != decisions.ViaSentBack || d.Title != "retries in the caller" || len(d.Options) != 2 || len(d.Chosen()) != 1 {
		t.Errorf("the user's own decision, the old options kept: %+v", d)
	}
	if old, _ := decisions.Find("retry"); old.ChangedBy != d.ID || old.Title != "Kept retries in the job queue" {
		t.Errorf("the old one stays, marked changed: %+v", old)
	}
	if m.back != nil || m.decs == nil || !strings.Contains(strip2(m.View()), "sent to worker, and saved as your decision") {
		t.Errorf("back on the screen, saying so:\n%s", strip2(m.View()))
	}
	m = ran(t, m, m.decisionsCmd())
	for m.decs.shown[m.decs.cur].ID != "retry" {
		m.decMove(1)
	}
	if m, _ = chord(m, "b"); m.back != nil || !strings.Contains(strip2(m.View()), "changed already") {
		t.Errorf("one already changed isn't sent back again:\n%s", strip2(m.View()))
	}
}

// Its session has gone: the nearest one above it that runs, else the
// orchestrator, else nobody.
// An answer goes back with the question and every word of it, not the short
// title the list shows.
func TestSendBackQuotesTheQuestionAndAnswer(t *testing.T) {
	d := decisions.Decision{By: decisions.ByUser, Title: "Weekly", Question: "How often should\nthe report go out?", Other: "daily while the launch is on",
		Options: []decisions.Option{{Label: "Weekly, on Mondays", Chosen: true}, {Label: "Monthly"}}}
	want := `I've changed my mind. I had decided: "Weekly, on Mondays; daily while the launch is on", to the question "How often should the report go out?". I'd rather have this instead: monthly`
	if got := backText(d, "monthly", true); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestSendBackGoesUp(t *testing.T) {
	sent := backSends(t, nil)
	m := decUp(t, "o")
	m, _ = chord(m, "b")
	if v := strip2(m.View()); !strings.Contains(v, "boss (worker isn't running)") || !strings.Contains(v, "worker isn't running any more, so this is for you.") {
		t.Errorf("it says who gets it instead:\n%s", v)
	}
	m = listType(m, "x")
	delete(m.live, "o") // it stops while they type
	m.live["u"], m.orchID = true, "u"
	m, cmd := enterKey(m)
	if cmd != nil || !strings.Contains(strip2(m.View()), "goes to another session now") {
		t.Fatalf("the user sees the new recipient first:\n%s", strip2(m.View()))
	}
	if _, cmd = enterKey(m); cmd == nil {
		t.Fatal("then enter sends")
	}
	cmd()
	if len(*sent) != 1 || !strings.HasPrefix((*sent)[0], "u ") {
		t.Errorf("sent %q", *sent)
	}
	i, _ := m.itemAt("u")
	if d, _ := saved(t, "retry"); d.SessionID != "u" || d.Session != m.sessionName(m.items[i].conv) {
		t.Errorf("kept under the session that got it: %+v", d)
	}

	m = decUp(t)
	if m, _ = chord(m, "b"); m.back != nil || !strings.Contains(strip2(m.View()), "nobody to send it to") {
		t.Errorf("nobody running: said, nothing opened:\n%s", strip2(m.View()))
	}
}

// Not sent, not saved, and what they typed is still there. Esc drops it.
func TestSendBackFails(t *testing.T) {
	backSends(t, fmt.Errorf("%w: gone", sessions.ErrUnsent))
	m := decUp(t, "w")
	m, _ = chord(m, "b")
	m = listType(m, "the caller")
	m, cmd := enterKey(m)
	res, _ := m.Update(cmd())
	m = res.(model)
	if m.back == nil || m.back.box.Value() != "the caller" || !strings.Contains(strip2(m.View()), "Couldn't reach worker") {
		t.Errorf("its words stay, with why:\n%s", strip2(m.View()))
	}
	if _, ok := saved(t, "retry"); ok {
		t.Error("saved though it wasn't sent")
	}
	if m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc}); m.back != nil || m.decs == nil {
		t.Error("esc drops it, back on the screen")
	}
}

func TestSendBackFromTheTab(t *testing.T) {
	sent := backSends(t, nil)
	m := decModel(t)
	m.live, m.livePIDs = map[string]bool{"o": true}, map[string]int{"o": 7}
	m.popLast = tabDecisions
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlO})
	m = ran(t, m, m.decisionsCmd())
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlX})
	if !strings.Contains(strip2(m.View()), "B message session") {
		t.Errorf("^X names it:\n%s", strip2(m.View()))
	}
	m = listType(m, "b")
	m = listType(m, "up-to-date branches")
	if m.linksInput.Value() != "" {
		t.Errorf("typing went to the filter: %q", m.linksInput.Value())
	}
	m, cmd := enterKey(m)
	res, _ := m.Update(cmd())
	m = res.(model)
	if len(*sent) != 1 || !strings.Contains((*sent)[0], `I've changed my mind. I had decided: "A merge queue", to the question "How should changes merge?".`) {
		t.Errorf("their own answer changed: %q", *sent)
	}
	if !m.linksOpen || !strings.Contains(strip2(m.View()), "sent to boss") {
		t.Errorf("back on the tab, saying so:\n%s", strip2(m.View()))
	}
}

func TestSendBackFits(t *testing.T) {
	backSends(t, errors.New("a reason long enough to need more than one line on a narrow terminal"))
	m := decUp(t, "w")
	m, _ = chord(m, "b")
	m = listType(m, strings.Repeat("many words ", 80))
	for _, w := range []int{50, 80, 120, 200} {
		for _, h := range []int{20, 40} {
			m.width, m.height = w, h
			p := m.backPopup()
			if n := strings.Count(p, "\n") + 1; n > h {
				t.Errorf("%dx%d: %d rows", w, h, n)
			}
			for _, l := range strings.Split(p, "\n") {
				if ansi.StringWidth(l) > w {
					t.Errorf("%dx%d: too wide: %q", w, h, strip2(l))
				}
			}
			if !strings.Contains(strip2(p), "enter send") {
				t.Errorf("%dx%d: its keys are cut", w, h)
			}
		}
	}
}

func TestBackToAfterAClear(t *testing.T) {
	m := decUp(t, "o")
	if to := m.backTo(decisions.Decision{Session: "boss", SessionID: "before-the-clear"}); to != "o" {
		t.Errorf("the session of that name: %q", to)
	}
	if to := m.backTo(decisions.Decision{SessionID: "gone", Agent: transcript.KindCodex}); to != "" {
		t.Errorf("nobody: %q", to)
	}
}

func TestSendBackCodexReceipt(t *testing.T) {
	for _, transport := range []error{sessions.ErrQueueUnconfirmed, sessions.ErrTypingUnconfirmed} {
		for _, early := range []bool{true, false} {
			t.Run(fmt.Sprintf("%v/early=%t", transport, early), func(t *testing.T) {
				sent := backSends(t, transport)
				m := decUp(t, "w")
				i, _ := m.itemAt("w")
				m.items[i].conv.Kind = transcript.KindCodex
				m, _ = chord(m, "b")
				original := m.back.d
				m = listType(m, "use the caller")
				m, cmd := enterKey(m)
				msg := cmd().(backDoneMsg)
				receipt := func() {
					i, _ := m.itemAt("w")
					c := &m.items[i].conv
					c.Messages = append(c.Messages, transcript.Message{Role: "user", Text: msg.wire, Ts: time.Now().UTC().Format(time.RFC3339Nano)})
					m.checkDelivered("w")
				}
				if early {
					receipt()
				}
				res, cmd := m.Update(msg)
				m = res.(model)
				if m.back != nil {
					t.Error("unconfirmed delivery still offers Enter to resend")
				}
				if !early {
					if _, ok := saved(t, "retry"); ok {
						t.Fatal("saved before receipt")
					}
					if note := m.startBack(original); note == "" {
						t.Error("second correction allowed before receipt")
						m.back = nil
					}
					receipt()
					res, cmd = m.Update(struct{}{})
					m = res.(model)
				}
				if cmd == nil {
					t.Fatal("no save on arrival")
				}
				if note := m.startBack(original); !strings.Contains(note, "saving") || m.backSaveCmd() != nil {
					t.Fatal("save in progress must hold the original without a second write")
				}
				m = ran(t, m, cmd)
				if len(m.backWaiting) != 0 || !strings.Contains(m.backNote, "saved as your decision") {
					t.Errorf("receipt did not complete: %q", m.backNote)
				}
				if d, ok := saved(t, "retry"); !ok || d.Title != "use the caller" || d.SessionID != "w" || d.Agent != "codex" {
					t.Errorf("wrong saved correction: %+v", d)
				}
				receipt()
				m = update(m, struct{}{})
				ds, err := decisions.Load()
				count := 0
				for _, d := range ds {
					if d.Replaces == "retry" {
						count++
					}
				}
				if err != nil || count != 1 || len(*sent) != 1 || len(m.codexPending["w"]) != 0 {
					t.Errorf("saves %d, sends %d, error %v", count, len(*sent), err)
				}
			})
		}
	}
}

func TestSendBackCodexExitBeforeReceipt(t *testing.T) {
	old := deliveryPIDAlive
	deliveryPIDAlive = func(int) bool { return false }
	t.Cleanup(func() { deliveryPIDAlive = old })
	sent := backSends(t, sessions.ErrQueueUnconfirmed)
	m := decUp(t, "w")
	i, _ := m.itemAt("w")
	m.items[i].conv.Kind = transcript.KindCodex
	m, _ = chord(m, "b")
	original := m.back.d
	m = listType(m, "the caller")
	m, cmd := enterKey(m)
	m = ran(t, m, cmd)
	i, _ = m.itemAt("w")
	c := &m.items[i].conv
	c.Messages = append(c.Messages, transcript.Message{Role: "user", Text: "something else", Ts: time.Now().UTC().Format(time.RFC3339Nano)})
	m.checkDelivered("w")
	if m.backSaveCmd() != nil || m.startBack(original) == "" {
		t.Fatal("other input released the hold or saved a correction")
	}
	m.retireCodexSends("w", map[string]int{})
	if len(m.backWaiting) != 0 || m.backSaveCmd() != nil || len(*sent) != 1 {
		t.Fatal("exited process retained or repeated the correction")
	}
	if _, ok := saved(t, "retry"); ok {
		t.Fatal("saved without receipt")
	}
}
