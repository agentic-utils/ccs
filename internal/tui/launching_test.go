package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// A launch stopped at a question in its tab (folder trust, say) registers
// no session, so no scan finds it: it gets a row of its own, titled with its
// name, saying it's starting. Past a minute it needs the user: Tab stops on
// it and the header counts it. Enter focuses its tab by tty, nothing else
// can be done to it, and the row goes once the launch is no longer starting.
func TestLaunchesStillStartingAreListed(t *testing.T) {
	oldFocus := sessions.FocusTTY
	t.Cleanup(func() { sessions.FocusTTY = oldFocus })
	focused := ""
	sessions.FocusTTY = func(tty string, _ bool) bool { focused = tty; return true }

	m := initialModel(buildItems([]transcript.Conversation{{
		SessionID: "sess-made-up", Title: "made up", Cwd: "/tmp/demo-project",
		FirstTimestamp: "2026-11-02T10:00:00Z", LastTimestamp: "2026-11-02T10:00:00Z",
		Messages: []transcript.Message{{Role: "user", Text: "hello"}},
	}}), "", nil)
	m.width, m.height = 140, 30
	now := time.Now()
	tabs := []sessions.StartingTab{
		{Name: "made-up-stuck", Kind: "claude", TTY: "/dev/ttys080", Cwd: "/tmp/demo-app", Since: now.Add(-5 * time.Minute)},
		{Name: "made-up-fresh", Kind: "codex", TTY: "/dev/ttys081", Cwd: "/tmp/demo-other", Since: now.Add(-5 * time.Second)},
	}
	res, _ := m.Update(liveMsg{live: map[string]bool{}, launching: tabs, launchKnown: true})
	m = res.(model)

	stuck, fresh := launchRowPrefix+"made-up-stuck", launchRowPrefix+"made-up-fresh"
	if m.cursorOf(stuck) < 0 || m.cursorOf(fresh) < 0 {
		t.Fatalf("each launch still starting has a row: %+v", m.filtered)
	}
	i, _ := m.itemAt(fresh)
	if c := m.items[i].conv; c.Title != "made-up-fresh" || c.Kind != transcript.KindCodex || c.Cwd != "/tmp/demo-other" {
		t.Errorf("titled with its name, its agent and folder: %+v", c)
	}
	m.cursor = m.cursorOf(stuck) // its preview header says it in full
	v := strip2(m.View())
	for _, want := range []string{"made-up-stuck", "waiting on folder trust? answer its tab", "made-up-fresh", "starting"} {
		if !strings.Contains(v, want) {
			t.Errorf("the list lacks %q:\n%s", want, v)
		}
	}

	if id, tier, ok := m.nextWaiting(); !ok || id != stuck || tier != attentionWaits {
		t.Errorf("Tab stops on the launch stuck past a minute: %q tier %d %v", id, tier, ok)
	}
	if n := m.waitingCount(); n != 1 {
		t.Errorf("the header counts the stuck one only: %d", n)
	}

	m.cursor = m.cursorOf(stuck)
	res, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = res.(model)
	if cmd == nil {
		t.Fatalf("Enter did nothing: %q", m.errorMsg)
	}
	m = run(m, cmd)
	if focused != "/dev/ttys080" {
		t.Errorf("Enter focuses its tab by tty: %q", focused)
	}
	if !strings.Contains(m.errorMsg, "still starting") {
		t.Errorf("the note says why: %q", m.errorMsg)
	}

	m.cursor = m.cursorOf(stuck)
	if !m.refuseSubagent() || m.errorMsg != launchNote {
		t.Errorf("pin, delete, rename and prune are refused: %q", m.errorMsg)
	}
	if m.marks != nil {
		if _, ok := m.marks.Seen[stuck]; ok {
			t.Error("a launch row is never remembered as seen")
		}
	}

	// It registered (or its tab closed): the next tick drops the row.
	res, _ = m.Update(liveMsg{live: map[string]bool{}, launching: tabs[1:], launchKnown: true})
	m = res.(model)
	if m.cursorOf(stuck) >= 0 || m.cursorOf(fresh) < 0 {
		t.Errorf("only the one still starting is left: %+v", m.filtered)
	}
	// A tick that didn't look keeps them.
	res, _ = m.Update(liveMsg{live: map[string]bool{}})
	m = res.(model)
	if m.cursorOf(fresh) < 0 {
		t.Error("a tick that didn't look drops nothing")
	}
	res, _ = m.Update(liveMsg{live: map[string]bool{}, launchKnown: true})
	m = res.(model)
	if m.cursorOf(fresh) >= 0 || len(m.launching) != 0 {
		t.Errorf("none starting: no rows: %+v", m.launching)
	}
	if _, _, ok := m.nextWaiting(); ok {
		t.Error("nothing left for Tab")
	}
}

// A full scan's list keeps the launch rows, which only the live tick finds.
func TestRefreshKeepsLaunchRows(t *testing.T) {
	m := initialModel(nil, "", nil)
	m.width, m.height = 120, 30
	m.applyLaunching([]sessions.StartingTab{{Name: "made-up-worker", TTY: "/dev/ttys090", Since: time.Now()}})
	m.applyRefresh(refreshMsg{items: buildItems([]transcript.Conversation{{SessionID: "sess-a", Title: "a", LastTimestamp: "2026-11-02T10:00:00Z"}})})
	if m.cursorOf(launchRowPrefix+"made-up-worker") < 0 || m.cursorOf("sess-a") < 0 {
		t.Errorf("both kept: %+v", m.filtered)
	}
}
