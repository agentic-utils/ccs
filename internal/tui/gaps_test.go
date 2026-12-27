package tui

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
)

// Enter on a search that matches nothing opens nothing, and never leaves ccs.
func TestEnterOnNoMatchesStays(t *testing.T) {
	m := typeIn(chatModel(t), "zzqq")
	if len(m.filtered) != 0 {
		t.Fatal("a made-up word matches nothing")
	}
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.quitting || cmd != nil || m.textInput.Value() != "zzqq" || !strings.Contains(m.noteMsg, "nothing to open") {
		t.Errorf("quitting %v, search %q, note %q", m.quitting, m.textInput.Value(), m.noteMsg)
	}
}

// Shift+↑ and Shift+↓ go to the oldest and newest message from the message
// box too, as the Jump to bottom bar over it says.
func TestJumpKeysWorkInTheMessageBox(t *testing.T) {
	m := boxModel(t, "idle", t.TempDir())
	for i := range m.filtered {
		if c := &m.filtered[i].conv; c.SessionID == "live" {
			for n := range 80 {
				msg := c.Messages[0]
				msg.Text = fmt.Sprintf("made-up line %d", n)
				c.Messages = append(c.Messages, msg)
			}
		}
	}
	if !m.chatFocus {
		t.Fatal("the box has the keys")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyShiftUp})
	if m.previewScroll == 0 || !m.chatFocus {
		t.Errorf("the oldest message: scroll %d, focus %v", m.previewScroll, m.chatFocus)
	}
	if m, _ = key(m, tea.KeyMsg{Type: tea.KeyShiftDown}); m.previewScroll != 0 || !m.chatFocus {
		t.Errorf("the newest: scroll %d, focus %v", m.previewScroll, m.chatFocus)
	}
}

// While a review is written the PR beside it can't be changed with the
// mouse, so nobody approves one PR reading another's diff.
func TestMouseKeepsThePRBeingReviewed(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	stubReview(t, nil)
	m := openBoardKey(t, listModel(t))
	sel := m.prScr.sel
	click := func(m model, b tea.MouseButton) model {
		for y := 2; y < 12; y++ {
			res, _ := m.Update(tea.MouseMsg{X: 3, Y: y, Button: b, Action: tea.MouseActionPress})
			if m = res.(model); m.prScr.sel != sel {
				return m
			}
		}
		return m
	}
	m = typeIn(m, "a")
	for _, b := range []tea.MouseButton{tea.MouseButtonLeft, tea.MouseButtonWheelDown} {
		if m = click(m, b); m.prScr.sel != sel || m.prScr.review == nil {
			t.Fatalf("%v moved it to %s while approving %s", b, m.prScr.sel, sel)
		}
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m = click(m, tea.MouseButtonWheelDown); m.prScr.sel == sel {
		t.Error("the wheel moves the list again once it's dropped")
	}
}

func TestReviewFailuresRead(t *testing.T) {
	for kind, want := range map[github.ReviewPost]string{
		{Kind: github.ReviewApprove}:                      "couldn't approve acme/widgets#11: no",
		{Kind: github.ReviewChanges}:                      "couldn't request changes on acme/widgets#11: no",
		{Kind: github.ReviewComment}:                      "couldn't comment on acme/widgets#11: no",
		{Kind: github.ReviewLine, Path: "a.go", Line: 12}: "couldn't comment on a.go:12 in acme/widgets#11: no",
	} {
		kind.URL = "https://github.com/acme/widgets/pull/11"
		if got := reviewFailed(kind, errors.New("no")); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

func TestRunSendUnconfirmed(t *testing.T) {
	m, _ := finishedRun(t, home(t)+"/proj", "ok\n", 0)
	old := deliverRunResult
	t.Cleanup(func() { deliverRunResult = old })
	deliverRunResult = func(int, string, string, string, string, string) (string, error) {
		return sessions.CodexQueueUnconfirmed, sessions.ErrQueueUnconfirmed
	}
	before, _ := os.ReadFile(state.ActivityLogPath)
	m, _ = ctrlS(m)
	m, cmd := runeKey(m, 'e')
	update(m, work(t, cmd))
	after, _ := os.ReadFile(state.ActivityLogPath)
	line := string(after[len(before):])
	if !strings.Contains(line, "delivery unconfirmed") || strings.Contains(line, "couldn't send") || strings.Contains(line, "run: sent") {
		t.Fatalf("queue timeout: %s", line)
	}
}

// The activity log says a command's result was sent only when it was.
func TestRunSendLogsWhatHappened(t *testing.T) {
	for _, fail := range []bool{false, true} {
		m, _ := finishedRun(t, home(t)+"/proj", "ok\n", 0)
		if fail {
			old := deliverRunResult
			deliverRunResult = func(int, string, string, string, string, string) (string, error) {
				return "✗ Not sent", errors.New("no socket")
			}
			t.Cleanup(func() { deliverRunResult = old })
		}
		before, _ := os.ReadFile(state.ActivityLogPath)
		m, _ = ctrlS(m)
		m, cmd := runeKey(m, 'e')
		update(m, work(t, cmd))
		after, _ := os.ReadFile(state.ActivityLogPath)
		line := string(after[len(before):])
		if fail != strings.Contains(line, "couldn't send `git status`") || fail == strings.Contains(line, "run: sent `git status`") {
			t.Errorf("failed %v, logged %q", fail, line)
		}
	}
}

// Why something wasn't sent is shown whole, on more rows when it needs them,
// and the rows the pane takes match what is drawn.
func TestFailedSendIsShownWhole(t *testing.T) {
	why := "✗ Not sent to a made-up session: it has no message socket, and a command's result is never typed"
	for _, status := range []string{"idle", "busy"} {
		m := boxModel(t, status, t.TempDir())
		m.width, m.height = 80, 24
		for _, c := range []struct {
			note  string
			whole bool
		}{{why, true}, {"✓ sent", true}, {why + strings.Repeat(" and more", 40), false}} {
			m.sendNote = map[string]string{"live": "\033[31m" + c.note + "\033[0m"}
			lines := strings.Split(m.chatView(), "\n")
			if len(lines) != m.chatRows() {
				t.Fatalf("%s: %d rows drawn, %d counted", status, len(lines), m.chatRows())
			}
			for _, l := range lines {
				if ansi.StringWidth(l) > m.paneWidth() {
					t.Errorf("%s: %d wide: %q", status, ansi.StringWidth(l), l)
				}
			}
			if got := strings.Join(strings.Fields(strip2(strings.Join(lines, " "))), " "); c.whole != strings.Contains(got, c.note) {
				t.Errorf("%s: whole %v:\n%s", status, c.whole, strip2(strings.Join(lines, "\n")))
			}
		}
		most := failNoteMax + map[string]int{"busy": 1}[status] // and the working line
		if n := len(m.statusLines(m.filtered[m.cursor].conv, m.paneWidth())); n != most {
			t.Errorf("%s: a long one takes %d rows", status, n)
		}
		if n := len(m.webBottom()); n != most {
			t.Errorf("%s: the web page shows %d of them", status, n)
		}
	}
}
