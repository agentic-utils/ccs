package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
)

func TestKeepTypingDuringPrompt(t *testing.T) {
	for _, text := range []string{"draft", "!echo hi", "/help", "[Image #1] ", ""} {
		t.Run(text, func(t *testing.T) {
			menuClock(t)
			m, calls, typed := paneModel(t, bashPrompt())
			m.syncChatDraft()
			m.chatFocus = true
			m.chatInput.SetValue(text)
			m.chatInput.SetCursor(1)
			m = tick(m)
			if text == "" {
				if !m.boxHidden() || m.chatFocus {
					t.Fatal("empty box took focus")
				}
				return
			}
			if !m.chatFocus || m.chatInput.Position() != 1 || !strings.Contains(strip2(m.chatView()), "Question waiting") {
				t.Fatal("draft displaced")
			}
			if _, _, ok := m.heldDrawn(); ok {
				t.Fatal("invisible menu")
			}
			if m.webBoxRefusal("live") == "" {
				t.Fatal("page could send")
			}
			m = keyType(m, tea.KeyEnter)
			if m.chatInput.Value() != text || *typed || len(*calls) > 0 || m.sending {
				t.Fatal("enter acted")
			}
			m = press(m, "a")
			draft := text[:1] + "a" + text[1:]
			if m.chatInput.Value() != draft || m.uiState().Drafts["live"] != draft {
				t.Fatal("lost edit or restart draft")
			}
			m = keyType(m, tea.KeyEsc)
			if !m.heldKeysActive() || !m.boxHidden() || len(*calls) > 0 {
				t.Fatal("escape did not reveal menu safely")
			}
			m = press(m, "a")
			if len(*calls) != 0 {
				t.Fatal("immediate key answered")
			}
			stubHeld(t)
			m.heldAt, m.heldBusy = time.Time{}, false
			m = run(m, m.heldCmd())
			m.applyStats(map[string]sessions.SessionStat{"live": {Status: "busy", Since: time.Now()}})
			m = tick(m)
			if !m.chatFocus || m.chatInput.Value() != draft || m.webBoxRefusal("live") != "" {
				t.Fatal("draft did not return")
			}
		})
	}
}

func TestKeepTypingNeeds(t *testing.T) {
	at := time.Now()
	m, _ := openedNeeds(t, &at)
	m = goIn(t, keyType(keyType(m, tea.KeyCtrlN), tea.KeyCtrlN), &at)
	m = press(m, "x")
	h := bashPrompt()
	h.Session = "asked1"
	m.applyStats(map[string]sessions.SessionStat{"asked1": waiting(at, "permission prompt")})
	res, _ := m.Update(heldMsg{prompts: []mcp.HeldPrompt{m.heldPrompt["held"], h}})
	m = press(res.(model), "a")
	if !m.chatFocus || m.chatInput.Value() != "xa" || !m.questionWaiting() {
		t.Fatalf("lost draft on %s: %q", m.selectedSession(), m.chatInput.Value())
	}
	m = keyType(m, tea.KeyEsc)
	if !m.heldKeysActive() {
		t.Fatal("no menu")
	}
}

func TestKeepTypingWeb(t *testing.T) {
	m, calls, _ := paneModel(t, bashPrompt())
	m.syncChatDraft()
	m, _, _ = m.updateWeb(webDraftMsg{id: "live", text: "local"})
	if m.chatInput.Value() != "local" {
		t.Fatal("late draft lost")
	}
	if _, _, blocked := m.updateWeb(webKeyMsg{key: tea.KeyMsg{Type: tea.KeyEnter}}); !blocked {
		t.Fatal("unseen question received key")
	}
	seen := m.webFocus()
	res, _ := m.Update(webKeyMsg{key: tea.KeyMsg{Type: tea.KeyEsc}, focus: seen, after: "draft"})
	m = res.(model)
	if !m.heldKeysActive() || len(*calls) != 0 || m.webFocus() == seen {
		t.Fatal("escape did not change focus safely")
	}
}

func TestKeepTypingWithdrawal(t *testing.T) {
	m, _, _ := paneModel(t, bashPrompt())
	m.syncChatDraft()
	m.chatFocus = true
	m.chatInput.SetValue("hello")
	m.lastKeyAt = time.Now().Add(-time.Hour)
	m = tick(m)
	if !m.chatFocus || m.heldKeysActive() {
		t.Fatal("auto-focus displaced editor")
	}
	m.applyHeld(heldMsg{})
	m.applyStats(map[string]sessions.SessionStat{"live": {Status: "busy", Since: time.Now()}})
	m = tick(m)
	if strings.Contains(m.chatView(), "Question waiting") || !m.chatFocus {
		t.Fatal("withdrawn prompt still blocking")
	}
	next, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil || !next.sending {
		t.Fatal("could not send after withdrawal")
	}
}

func TestKeepTypingReturn(t *testing.T) {
	m, _, _ := paneModel(t, bashPrompt())
	m.syncChatDraft()
	m.chatFocus = true
	m.chatInput.SetValue("hello")
	state := m.uiState()
	m.selectSession("menu")
	m.selectionMoved()
	m.syncChatDraft()
	if m.chatInput.Value() != "" {
		t.Fatal("draft followed selection")
	}
	m.selectSession("live")
	m.selectionMoved()
	m.syncChatDraft()
	if !m.boxHidden() || m.chatInput.Value() != "hello" {
		t.Fatal("return should show prompt and keep draft")
	}
	old := webResume
	t.Cleanup(func() { webResume = old })
	n := waitModel(t)
	n.restore(state)
	n.syncChatDraft()
	if n.chatInput.Value() != "hello" || n.selectedSession() != "live" {
		t.Fatal("restart lost draft")
	}
}

func TestKeepTypingNextQuestion(t *testing.T) {
	advance := menuClock(t)
	m, calls, _ := paneModel(t, bashPrompt())
	m.syncChatDraft()
	m.chatFocus = true
	m.chatInput.SetValue("hello")
	m = keyType(tick(m), tea.KeyEsc)
	advance(2 * time.Second)
	m = press(m, "a")
	if len(*calls) != 1 {
		t.Fatal("could not answer")
	}
	h := bashPrompt()
	h.ID = "next"
	m.applyHeld(heldMsg{prompts: []mcp.HeldPrompt{h}})
	m.applyStats(map[string]sessions.SessionStat{"live": waiting(heldNow(), "permission prompt")})
	m = press(tick(m), "a")
	if len(*calls) != 1 || !m.heldKeysActive() || m.chatInput.Value() != "hello" {
		t.Fatal("second question lost draft or took stray answer")
	}
}
