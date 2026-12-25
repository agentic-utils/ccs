package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// A resume stopped at a question in its tab (folder trust, say) writes no
// session file, so it isn't live: Enter on it again focuses that tab instead
// of opening another copy, the row says it's starting, and once its session
// file appears it is an ordinary live session.
func TestEnterOnAResumeStillStartingFocusesItsTab(t *testing.T) {
	writtenHere(t, "sess-made-up")
	dir := t.TempDir()
	oldDir, oldPs, oldOpen, oldLive, oldFocus, oldAsks := sessions.GetSessionsDir, proc.PsAll, openResumeTab, liveSessionPIDs, focusPID, resumeAsks
	t.Cleanup(func() {
		sessions.GetSessionsDir, proc.PsAll, openResumeTab, liveSessionPIDs, focusPID, resumeAsks = oldDir, oldPs, oldOpen, oldLive, oldFocus, oldAsks
	})
	sessions.GetSessionsDir = func() string { return dir }
	ps := ""
	proc.PsAll = func() (string, error) { return ps, nil }
	resumeAsks = func(int, transcript.Conversation, string) sessions.StartQuestion { return sessions.AsksAccount }
	opens, focused := 0, 0
	openResumeTab = func(transcript.Conversation, []string) (bool, error) { opens++; return true, nil }
	live := map[string]int{}
	liveSessionPIDs = func() map[string]int { return live }
	focusPID = func(pid int, _ bool) bool { focused = pid; return true }

	m := initialModel(buildItems([]transcript.Conversation{{
		SessionID: "sess-made-up", Title: "made up", Cwd: "/tmp/demo-project",
		FirstTimestamp: "2026-11-02T10:00:00Z", LastTimestamp: "2026-11-02T10:00:00Z",
		Messages: []transcript.Message{{Role: "user", Text: "hello"}},
	}}), "", nil)
	m.width, m.height = 120, 30
	enter := func(m model) model {
		t.Helper()
		res, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		m = res.(model)
		if cmd == nil {
			t.Fatalf("Enter did nothing: %q", m.errorMsg)
		}
		return run(m, cmd)
	}

	m = enter(m)
	if opens != 1 {
		t.Fatalf("the first Enter opens a tab: %d opens", opens)
	}
	// claude starts in it and stops at folder trust: a process with
	// --resume on that tab, no session file. The grace for a tab ccs just
	// opened has passed.
	ps = "4321 ttys042 /opt/bin/claude --resume sess-made-up --name made-up\n"
	clear(m.opened)
	res, _ := m.Update(liveMsg{live: map[string]bool{}, starting: resumesStarting()})
	m = res.(model)
	if _, ok := m.starting["sess-made-up"]; !ok {
		t.Fatal("the live tick reads it as starting")
	}
	if v := strip2(m.View()); !strings.Contains(v, startingText) {
		t.Errorf("the row and preview say it's starting:\n%s", v)
	}

	m = enter(m)
	if opens != 1 {
		t.Errorf("a second Enter opened another copy: %d opens", opens)
	}
	if focused != 4321 {
		t.Errorf("a second Enter focuses the starting tab: focused %d", focused)
	}
	if !strings.Contains(m.errorMsg, "still starting in its tab") || !strings.Contains(m.errorMsg, "belongs to another account") {
		t.Errorf("the note says why: %q", m.errorMsg)
	}

	// Trust answered: claude writes its session file and is live.
	if err := os.WriteFile(filepath.Join(dir, "4321.json"), []byte(`{"sessionId":"sess-made-up","pid":4321}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if s := resumesStarting(); len(s) != 0 {
		t.Fatalf("a session file ends starting: %+v", s)
	}
	live["sess-made-up"] = 4321
	res, _ = m.Update(liveMsg{live: map[string]bool{"sess-made-up": true}, starting: resumesStarting()})
	m = res.(model)
	if len(m.starting) != 0 {
		t.Errorf("no longer starting once live: %+v", m.starting)
	}
	if v := strip2(m.View()); strings.Contains(v, startingText) {
		t.Errorf("a live session doesn't say it's starting:\n%s", v)
	}
}

// A session ccs just opened counts as live (m.opened) only until its resume
// shows as still starting in its tab: from then the row says starting, the
// session isn't live, and once it has been starting past
// launchNeedsYouAfter it needs you, as a stuck launch does.
func TestOpenedGivesWayToAResumeStillStarting(t *testing.T) {
	m := initialModel(buildItems([]transcript.Conversation{{
		SessionID: "sess-opened", Title: "made up", Cwd: "/tmp/demo-project",
		FirstTimestamp: "2026-11-02T10:00:00Z", LastTimestamp: "2026-11-02T10:00:00Z",
		Messages: []transcript.Message{{Role: "user", Text: "hello"}},
	}}), "", nil)
	m.width, m.height = 120, 30
	conv := m.items[0].conv
	m.opened["sess-opened"] = time.Now()

	res, _ := m.Update(liveMsg{live: map[string]bool{}})
	m = res.(model)
	if !m.live["sess-opened"] {
		t.Fatal("just opened, nothing seen yet: kept live for the grace")
	}

	res, _ = m.Update(liveMsg{live: map[string]bool{}, starting: map[string]sessions.ResumeStart{
		"sess-opened": {PID: 4321, TTY: "ttys042", Since: time.Now().Add(-2 * time.Minute)},
	}})
	m = res.(model)
	if _, ok := m.opened["sess-opened"]; ok || m.live["sess-opened"] {
		t.Errorf("starting in its tab takes over from opened: opened %v, live %v", m.opened, m.live["sess-opened"])
	}
	if !m.launchStuck(conv) || m.attention(conv) != attentionWaits || m.waitingCount() != 1 {
		t.Errorf("a resume starting past the grace needs you: stuck %v, attention %d, waiting %d", m.launchStuck(conv), m.attention(conv), m.waitingCount())
	}
	if v := strip2(m.View()); !strings.Contains(v, startingText) {
		t.Errorf("the row says it's starting:\n%s", v)
	}

	res, _ = m.Update(liveMsg{live: map[string]bool{}, starting: map[string]sessions.ResumeStart{
		"sess-opened": {PID: 4321, TTY: "ttys042", Since: time.Now()},
	}})
	m = res.(model)
	if m.launchStuck(conv) || m.waitingCount() != 0 {
		t.Error("a resume that has only just started doesn't need you yet")
	}
}
