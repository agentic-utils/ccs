package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
)

// attentionModel: "menu" waits on a menu (tier 1), "asks" is idle and its
// last message asks something (tier 2), "live" is idle and done since you
// last looked (tier 3). Every session is newer than the marks' Since, and
// none has been seen, so each idle one without a question is unread.
func attentionModel(t *testing.T) model {
	t.Helper()
	m := waitModel(t)
	m.width, m.height = 140, 40
	m.marks = &sessionMarks{Since: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Seen: map[string]time.Time{}}
	now := time.Now()
	m.setStat("menu", waiting(now, "input needed"))
	m.setStat("asks", sessions.SessionStat{Status: "idle", Since: now})
	m.setStat("live", sessions.SessionStat{Status: "idle", Since: now})
	m.sortList()
	m.cursor = len(m.filtered) - 1
	for id, want := range map[string]int{"menu": attentionWaits, "asks": attentionAsked, "live": attentionUnread} {
		if got := m.attention(m.items[m.indexOf(id)].conv); got != want {
			t.Fatalf("%s is tier %d, want %d", id, got, want)
		}
	}
	return m
}

func (m model) indexOf(id string) int {
	for i, it := range m.items {
		if it.conv.SessionID == id {
			return i
		}
	}
	panic("no session " + id)
}

// By urgency: a held question or menu, then a session that asked something,
// then a done one not read, whatever their places in the list. One left
// unanswered doesn't keep the rest out of reach, and after the last Tab is
// back at the first.
func TestTabGoesOnPastAnUnansweredOne(t *testing.T) {
	m := attentionModel(t)
	m.selectSession("idle") // needs nothing
	for i, want := range []string{"menu", "asks", "live"} {
		if m = tab(m); selected(m) != want || m.noteMsg != "" {
			t.Fatalf("Tab %d: on %s (note %q), want %s", i+1, selected(m), m.noteMsg, want)
		}
	}
	if m = tab(m); selected(m) != "menu" || !strings.Contains(m.noteMsg, "back at the first") {
		t.Fatalf("past them all: on %s, note %q", selected(m), m.noteMsg)
	}
	if m = backTab(tab(m)); selected(m) != "menu" {
		t.Fatalf("Shift+Tab goes back to the one just passed: on %s", selected(m))
	}
	// After a long break it starts at the most urgent again.
	m = tab(m)
	m.tabPressed = time.Now().Add(-tabRoundMax - time.Minute)
	if m = tab(m); selected(m) != "menu" {
		t.Fatalf("after a break: on %s, want menu", selected(m))
	}
}

// A new question is always the very next stop, one from a session Tab has
// gone past included.
func TestTabNewQuestionFirst(t *testing.T) {
	m := attentionModel(t)
	m.selectSession("idle")
	m = tab(tab(m))
	if selected(m) != "asks" {
		t.Fatalf("on %s, want asks", selected(m))
	}
	// A new question comes up: it's the very next stop again.
	m.setStat("menu", waiting(time.Now(), "input needed"))
	if m = tab(m); selected(m) != "menu" {
		t.Fatalf("a new question is next: on %s", selected(m))
	}
	// With tiers 1 and 2 empty, the done one not read.
	m.setStat("menu", sessions.SessionStat{Status: "busy", Since: time.Now()})
	m.setStat("asks", sessions.SessionStat{Status: "busy", Since: time.Now()})
	if m = tab(m); selected(m) != "live" {
		t.Fatalf("tiers 1 and 2 empty: on %s, want live (done, unread)", selected(m))
	}
}

// Within a tier, Tab goes to the next one after the selection in list order.
func TestTabCyclesWithinATier(t *testing.T) {
	m := attentionModel(t)
	m.setStat("asks", waiting(time.Now(), "permission prompt"))
	m.sortList()
	var order []string
	for _, it := range m.filtered {
		if m.attention(it.conv) == attentionWaits {
			order = append(order, it.conv.SessionID)
		}
	}
	if len(order) != 2 {
		t.Fatalf("two in tier 1: %v", order)
	}
	m.selectSession("idle")
	m = tab(m)
	first := selected(m)
	m = tab(m)
	if second := selected(m); first == second || !slices.Contains(order, first) || !slices.Contains(order, second) {
		t.Fatalf("both in tier 1 first: %s then %s, want %v", first, second, order)
	}
	if m = tab(m); selected(m) != "live" { // then the unread one
		t.Fatalf("on %s, want live", selected(m))
	}
	if m = tab(m); !slices.Contains(order, selected(m)) {
		t.Fatalf("round again: on %s", selected(m))
	}
}

// A done one is read once you've looked at it and moved on, by the usual
// rule: Tab doesn't mark it, and the one being read isn't a stop. With
// nothing left, Tab says so.
func TestTabDoneUnreadClearsOnceRead(t *testing.T) {
	m := attentionModel(t)
	m.setStat("menu", sessions.SessionStat{Status: "busy", Since: time.Now()})
	m.setStat("asks", sessions.SessionStat{Status: "busy", Since: time.Now()})
	if m = tab(m); selected(m) != "live" || m.viewing != "live" {
		t.Fatalf("on %s, viewing %q: Tab goes to the unread done one and you're reading it", selected(m), m.viewing)
	}
	if !m.unseen(m.items[m.indexOf("live")].conv) {
		t.Fatal("not marked seen yet: only moving off it does that")
	}
	before := selected(m)
	if m = tab(m); selected(m) != before || m.noteMsg != "nothing needs you" {
		t.Fatalf("the one being read isn't a stop: on %s, note %q", selected(m), m.noteMsg)
	}
	m.cursor = 0
	if selected(m) == "live" {
		m.cursor = 1
	}
	m.noteSeen()
	if m.unseen(m.items[m.indexOf("live")].conv) {
		t.Fatal("moving off it marks it read")
	}
	if m.anyWaiting() {
		t.Fatal("all read and nothing waits: Tab has nowhere to go")
	}
}
