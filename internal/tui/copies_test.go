package tui

import (
	"fmt"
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

// A resume through cswap run: claude runs under a cswap profile, so its
// session file lands in that profile's folder, and until a question in its
// tab is answered there is none at all. Enter again never opens a second
// copy: before the file appears it focuses the starting tab, after it the
// live session.
func TestEnterOnACswapResumeNeverOpensASecondCopy(t *testing.T) {
	home, profile := t.TempDir(), t.TempDir()
	writtenHere(t, "sess-cswap-made-up")
	oldDir, oldHomes, oldPs, oldOpen, oldLive, oldFocus, oldStarts :=
		sessions.GetSessionsDir, sessions.ProfileHomes, proc.PsAll, openResumeTab, liveSessionPIDs, focusPID, proc.ProcessStartTimes
	t.Cleanup(func() {
		sessions.GetSessionsDir, sessions.ProfileHomes, proc.PsAll, openResumeTab, liveSessionPIDs, focusPID, proc.ProcessStartTimes =
			oldDir, oldHomes, oldPs, oldOpen, oldLive, oldFocus, oldStarts
	})
	sessions.GetSessionsDir = func() string { return filepath.Join(home, "sessions") }
	sessions.ProfileHomes = func() []string { return []string{profile} }
	proc.ProcessStartTimes = func(map[string]int) map[int]time.Time { return nil } // unknown: not checked
	pid := os.Getpid()                                                             // alive for the whole test
	ps := ""
	proc.PsAll = func() (string, error) { return ps, nil }
	opens, focused := 0, 0
	openResumeTab = func(transcript.Conversation, []string) (bool, error) { opens++; return true, nil }
	liveSessionPIDs = sessions.LiveSessionPIDs // the real lookup, across every profile
	focusPID = func(p int, _ bool) bool { focused = p; return true }

	m := initialModel(buildItems([]transcript.Conversation{{
		SessionID: "sess-cswap-made-up", Title: "made up", Cwd: "/tmp/demo-project",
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
	// cswap has exec'd claude, which waits at a question: its command line
	// resumes the session, and no profile has a session file for it. The
	// grace for a tab ccs just opened has passed.
	ps = fmt.Sprintf("%d ttys042 /opt/bin/claude --resume sess-cswap-made-up --channels plugin:made-up\n", pid)
	clear(m.opened)
	res, _ := m.Update(liveMsg{live: map[string]bool{}, starting: resumesStarting()}) // the live tick: not live, starting
	m = res.(model)
	m = enter(m)
	if opens != 1 || focused != pid {
		t.Fatalf("before its session file, a second Enter focuses the starting tab: %d opens, focused %d", opens, focused)
	}

	// The question answered: claude writes its file into the profile.
	dir := filepath.Join(profile, "sessions")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"pid":%d,"sessionId":"sess-cswap-made-up","status":"idle"}`, pid)
	if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.json", pid)), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	focused = 0
	m = enter(m)
	if opens != 1 || focused != pid {
		t.Errorf("after its session file, Enter focuses the live session: %d opens, focused %d", opens, focused)
	}
}

// With three live copies of one session the row and the preview say so,
// and the preview's details name the copy in use and the others to close.
func TestDuplicateCopiesAreFlagged(t *testing.T) {
	conv := transcript.Conversation{
		SessionID: "sess-dup-made-up", Title: "made up", Cwd: "/tmp/demo-project",
		FirstTimestamp: "2026-11-02T10:00:00Z", LastTimestamp: "2026-11-02T10:00:00Z",
		Messages: []transcript.Message{{Role: "user", Text: "hello"}},
	}
	m := initialModel(buildItems([]transcript.Conversation{conv}), "", nil)
	m.width, m.height = 200, 40
	scan := map[string]sessions.LiveSession{conv.SessionID: {PID: 501, Copies: []int{502, 503}}}
	res, _ := m.Update(liveMsg{live: map[string]bool{conv.SessionID: true}, pids: map[string]int{conv.SessionID: 501}, scan: scan})
	m = res.(model)
	v := strip2(m.View())
	if strings.Count(v, "running 3 times") < 2 {
		t.Errorf("the row and the preview's summary say it runs three times:\n%s", v)
	}
	if !strings.Contains(v, "Copies: running 3 times: ccs uses pid 501 (the oldest); close the others (pid 502, 503)") {
		t.Errorf("the details name the copies:\n%s", v)
	}

	// The extras closed: nothing said.
	scan = map[string]sessions.LiveSession{conv.SessionID: {PID: 501}}
	res, _ = m.Update(liveMsg{live: map[string]bool{conv.SessionID: true}, pids: map[string]int{conv.SessionID: 501}, scan: scan})
	m = res.(model)
	if v := strip2(m.View()); strings.Contains(v, "running 3 times") || strings.Contains(v, "Copies:") {
		t.Errorf("one process left: no flag:\n%s", v)
	}
}
