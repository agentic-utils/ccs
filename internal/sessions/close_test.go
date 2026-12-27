package sessions

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// gracefulFixture is a running "session" (a sleep) called worker, with a
// session file and a transcript, a terminal, and a close that really stops
// it. setStatus rewrites its session file; say appends a line to its
// transcript; signalled counts the stops.
type gracefulFixture struct {
	pid        int
	id         string
	transcript string
	signalled  int
	exit       func()
	tabs       []string
	setStatus  func(status string, at time.Time)
	say        func(role, text string)
}

func newGracefulFixture(t *testing.T) *gracefulFixture {
	t.Helper()
	sessionsFixture(t)
	child := exec.Command("sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { child.Wait(); close(exited) }()
	g := &gracefulFixture{pid: child.Process.Pid}
	g.exit = func() {
		if err := child.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		<-exited
	}
	oldLists, listsDir := ListsPath, t.TempDir()
	ListsPath = func() string { return filepath.Join(listsDir, "lists.json") }
	t.Cleanup(func() { ListsPath = oldLists })
	g.id = fmt.Sprintf("id-worker-%d", g.pid)
	projects := t.TempDir()
	os.MkdirAll(filepath.Join(projects, "-code-app"), 0o700)
	g.transcript = filepath.Join(projects, "-code-app", g.id+".jsonl")
	g.setStatus = func(status string, at time.Time) {
		body := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"name":"worker","status":%q,"statusUpdatedAt":%d,"messagingSocketPath":"/tmp/none.sock"}`, g.pid, g.id, status, at.UnixMilli())
		os.WriteFile(filepath.Join(GetSessionsDir(), fmt.Sprintf("%d.json", g.pid)), []byte(body), 0o600)
	}
	g.say = func(role, text string) {
		f, err := os.OpenFile(g.transcript, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		stop := ""
		if role == "assistant" {
			stop = `"stop_reason":"end_turn",`
		}
		fmt.Fprintf(f, `{"type":%q,"sessionId":%q,"cwd":"/code/app","timestamp":%q,"message":{"role":%q,%s"content":[{"type":"text","text":%q}]}}`+"\n",
			role, g.id, time.Now().UTC().Format(time.RFC3339), role, stop, text)
	}
	g.say("user", "do the thing")
	g.say("assistant", "Working on it.")
	g.setStatus("idle", time.Now().Add(-time.Hour))

	oldProjects, oldTTY, oldSig, oldTab, oldWait, oldPoll, oldSend := transcript.GetProjectsDir, proc.TTYOf, proc.SignalPID, CloseTab, CloseWait, GracefulPoll, SendCloseNotice
	t.Cleanup(func() {
		transcript.GetProjectsDir, proc.TTYOf, proc.SignalPID, CloseTab, CloseWait, GracefulPoll, SendCloseNotice = oldProjects, oldTTY, oldSig, oldTab, oldWait, oldPoll, oldSend
		child.Process.Kill()
	})
	transcript.GetProjectsDir = func() string { return projects }
	proc.TTYOf = func(int) string { return "/dev/ttys050" }
	CloseWait, GracefulPoll = 2*time.Second, 10*time.Millisecond
	CloseTab = func(t Tab) TabClose { g.tabs = append(g.tabs, t.TTY); return TabClosed }
	proc.SignalPID = func(p int, sig syscall.Signal) error {
		g.signalled++
		err := syscall.Kill(p, sig)
		<-exited // reaped, so PIDAlive sees it gone
		return err
	}
	SendCloseNotice = func(int, SessionFile, string) error { return errors.New("no notice stubbed") }
	return g
}

func TestGracefulCloseWaitsForTheSessionToWrapUp(t *testing.T) {
	g := newGracefulFixture(t)
	var notice string
	SendCloseNotice = func(pid int, f SessionFile, text string) error {
		if pid != g.pid || f.SessionID != g.id {
			t.Errorf("sent to pid %d, session %s", pid, f.SessionID)
		}
		notice = text
		// It reads the notice, wraps up, says what's left and goes idle.
		g.say("user", "<cross-session-message from-name=\"ccs close\">\n"+CloseNote+text+"\n</cross-session-message>")
		g.say("assistant", "Committed the fix; the docs are left undone.")
		g.setStatus("idle", time.Now().Add(time.Second))
		return nil
	}
	msg, err := CloseGracefully("worker", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"closed worker", "it went idle", "Its last message:\nCommitted the fix; the docs are left undone."} {
		if !strings.Contains(msg, want) {
			t.Errorf("result lacks %q: %s", want, msg)
		}
	}
	if g.signalled != 1 || len(g.tabs) != 1 || g.tabs[0] != "/dev/ttys050" {
		t.Errorf("stopped once and its tab closed: %d, %v", g.signalled, g.tabs)
	}
	for _, want := range []string{"about to be closed", "Step 1, required, before anything else", "list_done", "worktrees", "what is left undone", "1m0s"} {
		if !strings.Contains(notice, want) {
			t.Errorf("the notice lacks %q: %s", want, notice)
		}
	}
	if strings.Contains(CloseNote, "typed by the user") && !strings.Contains(CloseNote, "Not typed by the user") {
		t.Error("the note never claims the user typed it")
	}
}

func TestGracefulCloseStopsNothingWhenTheNoticeCantBeSent(t *testing.T) {
	g := newGracefulFixture(t)
	SendCloseNotice = func(int, SessionFile, string) error { return ErrNotConnected }
	_, err := CloseGracefully("worker", time.Minute)
	if err == nil || !strings.Contains(err.Error(), "couldn't ask worker") || !strings.Contains(err.Error(), "nothing was stopped") {
		t.Errorf("says the notice failed and nothing was stopped: %v", err)
	}
	if g.signalled != 0 || len(g.tabs) != 0 || !proc.PIDAlive(g.pid) {
		t.Errorf("the session is left running: signalled %d, tabs %v", g.signalled, g.tabs)
	}
}

func TestGracefulCloseStopsAnywayAtTheTimeout(t *testing.T) {
	// The notice never shows (held for approval, say).
	g := newGracefulFixture(t)
	SendCloseNotice = func(int, SessionFile, string) error { return nil }
	msg, err := CloseGracefully("worker", 60*time.Millisecond)
	if err != nil || !strings.Contains(msg, "never showed in its transcript") || !strings.Contains(msg, "closed worker") || strings.Contains(msg, "Its last message") || g.signalled != 1 {
		t.Errorf("stopped at the timeout, saying the notice never arrived: %q, %v, signalled %d", msg, err, g.signalled)
	}

	// It arrived, but the idle it is in is the one from before the notice.
	g = newGracefulFixture(t)
	SendCloseNotice = func(_ int, _ SessionFile, text string) error {
		g.say("user", text)
		return nil
	}
	msg, err = CloseGracefully("worker", 60*time.Millisecond)
	if err != nil || !strings.Contains(msg, "hadn't gone idle") || g.signalled != 1 {
		t.Errorf("an idle from before the notice doesn't count: %q, %v", msg, err)
	}

	// No status time in its file (older Claude Code): seen busy since, then idle.
	g = newGracefulFixture(t)
	SendCloseNotice = func(_ int, _ SessionFile, text string) error {
		g.say("user", text)
		g.setStatus("busy", time.Time{})
		go func() {
			time.Sleep(40 * time.Millisecond)
			g.setStatus("idle", time.Time{})
		}()
		return nil
	}
	msg, err = CloseGracefully("worker", 5*time.Second)
	if err != nil || !strings.Contains(msg, "it went idle") {
		t.Errorf("busy then idle after the notice: %q, %v", msg, err)
	}
}

// A session file caught mid-rewrite (empty, or cut short) isn't the session
// ending: the close keeps waiting for it to go idle.
func TestGracefulCloseWaitsThroughAnUnreadableSessionFile(t *testing.T) {
	g := newGracefulFixture(t)
	file := filepath.Join(GetSessionsDir(), fmt.Sprintf("%d.json", g.pid))
	SendCloseNotice = func(_ int, _ SessionFile, text string) error {
		g.say("user", text)
		os.WriteFile(file, []byte(`{"pid":`), 0o600)
		go func() {
			time.Sleep(60 * time.Millisecond)
			g.setStatus("idle", time.Now().Add(time.Second))
		}()
		return nil
	}
	msg, err := CloseGracefully("worker", 5*time.Second)
	if err != nil || !strings.Contains(msg, "it went idle") {
		t.Errorf("waited through the half-written file: %q, %v", msg, err)
	}
}

func TestGracefulCloseRefusals(t *testing.T) {
	sessionsFixture(t)
	if _, err := CloseGracefully("nobody", time.Second); err == nil || !strings.Contains(err.Error(), "no running session") {
		t.Errorf("unknown name: %v", err)
	}
	// A Codex session ccs launched: found by its launch folder, no session file.
	old, oldSig := proc.PsAll, proc.SignalPID
	t.Cleanup(func() { proc.PsAll, proc.SignalPID = old, oldSig })
	proc.PsAll = func() (string, error) {
		return "  101 ttys001 /bin/codex --add-dir " + filepath.Join(state.LaunchDir(), "cx") + " do it\n", nil
	}
	proc.SignalPID = func(int, syscall.Signal) error { t.Error("nothing is stopped"); return nil }
	if _, err := CloseGracefully("cx", time.Second); err == nil || !strings.Contains(err.Error(), "Codex") || !strings.Contains(err.Error(), "nothing was stopped") {
		t.Errorf("a Codex session can't be asked: %v", err)
	}
}

func TestRunCloseArguments(t *testing.T) {
	sessionsFixture(t)
	for _, c := range []struct {
		args []string
		code int
		want string
	}{
		{nil, 2, "usage: ccs close"},
		{[]string{"--graceful"}, 2, "usage: ccs close"},
		{[]string{"a", "b"}, 2, "usage: ccs close"},
		{[]string{"--nope", "a"}, 2, "nope"},
		{[]string{"ghost"}, 1, "no running session named ghost"},
		{[]string{"--graceful", "ghost"}, 1, "no running session named ghost"},
		{[]string{"ghost", "--graceful", "--timeout", "5s"}, 1, "no running session named ghost"},
	} {
		var out, errs strings.Builder
		if code := RunClose(c.args, &out, &errs); code != c.code || !strings.Contains(errs.String(), c.want) {
			t.Errorf("ccs close %v: exit %d, %q", c.args, code, errs.String())
		}
	}
}

// Its conversation ends while the process lives on (/clear, or a resume in
// place): what runs there now wasn't asked to wrap up, so it's left running.
func TestGracefulCloseLeavesAReplacedConversationRunning(t *testing.T) {
	g := newGracefulFixture(t)
	file := filepath.Join(GetSessionsDir(), fmt.Sprintf("%d.json", g.pid))
	SendCloseNotice = func(_ int, _ SessionFile, text string) error {
		g.say("user", text)
		os.WriteFile(file, []byte(fmt.Sprintf(`{"pid":%d,"sessionId":"a-new-one","name":"worker","status":"idle"}`, g.pid)), 0o600)
		return nil
	}
	_, err := CloseGracefully("worker", 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "now runs another conversation") || !strings.Contains(err.Error(), "nothing was stopped") {
		t.Errorf("says it was left running: %v", err)
	}
	if g.signalled != 0 || len(g.tabs) != 0 || !proc.PIDAlive(g.pid) {
		t.Errorf("the new conversation must keep running: signalled %d, tabs %v", g.signalled, g.tabs)
	}
}

// The graceful close's deadline passes with its session file unreadable:
// the final stop can't tell which session the pid runs, so nothing is stopped.
func TestGracefulCloseStopsNothingWhenItCantTellTheSession(t *testing.T) {
	g := newGracefulFixture(t)
	file := filepath.Join(GetSessionsDir(), fmt.Sprintf("%d.json", g.pid))
	SendCloseNotice = func(_ int, _ SessionFile, text string) error {
		g.say("user", text)
		os.WriteFile(file, []byte(`{"pid":`), 0o600)
		return nil
	}
	_, err := CloseGracefully("worker", 60*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "nothing was stopped") || g.signalled != 0 || !proc.PIDAlive(g.pid) {
		t.Errorf("an unreadable session at the deadline is left running: %v, signalled %d", err, g.signalled)
	}
}

// A restart checks the session again at the stop, not only when it found it.
func TestRestartStopsNothingOnceThePIDRunsAnotherSession(t *testing.T) {
	g := newGracefulFixture(t)
	_, err := stopAndResume(RestartOpts{Name: "worker"}, restartTarget{pid: g.pid, id: "id-before", tty: "/dev/ttys050", cwd: "/code/app"}, false)
	if err == nil || !strings.Contains(err.Error(), "nothing was stopped") || g.signalled != 0 {
		t.Errorf("restart of a pid that now runs another session: %v, signalled %d", err, g.signalled)
	}
}

func TestCloseChecksChosenProcess(t *testing.T) {
	for _, mode := range []string{"different pid", "reused pid", "at force", "at stop", "after notice", "todo answer", "unknown now", "same"} {
		t.Run(mode, func(t *testing.T) {
			g := newGracefulFixture(t)
			t.Cleanup(func() {
				if g.signalled == 0 {
					g.exit()
				}
			})
			original := time.Now().UTC().Truncate(time.Second)
			current := original
			was := proc.ProcessStartTimes
			t.Cleanup(func() { proc.ProcessStartTimes = was })
			proc.ProcessStartTimes = func(map[string]int) map[int]time.Time { return map[int]time.Time{g.pid: current} }
			o := CloseOpts{ID: g.id, Process: CloseProcess{PID: g.pid, Start: original.Format(time.ANSIC)}, Timeout: 500 * time.Millisecond}
			changed := original.Add(time.Hour)
			switch mode {
			case "different pid":
				o.Process.PID++
			case "reused pid":
				current = changed
			case "unknown now":
				current = time.Time{}
			case "at force":
				o.Force = true
			case "todo answer":
				o.Todos = TodosLeave
				o.SkipTurn = true
			}
			notices := 0
			SendCloseNotice = func(pid int, f SessionFile, text string) error {
				notices++
				g.say("user", "<cross-session-message from-name=\"ccs close\">\n"+CloseNote+text+"\n</cross-session-message>")
				g.say("assistant", "Done")
				g.setStatus("idle", time.Now().Add(time.Second))
				if mode == "after notice" {
					current = changed
				}
				return nil
			}
			ttyCalls := 0
			proc.TTYOf = func(int) string {
				ttyCalls++
				if mode == "at force" || mode == "todo answer" || mode == "at stop" && ttyCalls == 2 {
					current = changed
				}
				return "/dev/ttys050"
			}
			_, err := Close("worker", o)
			if mode == "same" {
				if err != nil || g.signalled != 1 || notices != 1 {
					t.Fatalf("valid close err=%v signals=%d notices=%d", err, g.signalled, notices)
				}
				return
			}
			if err == nil || g.signalled != 0 || len(g.tabs) != 0 {
				t.Errorf("replacement reached err=%v signals=%d tabs=%v", err, g.signalled, g.tabs)
			}
			if (mode == "different pid" || mode == "reused pid" || mode == "unknown now") && notices != 0 {
				t.Error("notice reached replacement")
			}
		})
	}
}
