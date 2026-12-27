package sessions

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestResumesIDReadsTheCommandLine(t *testing.T) {
	for _, c := range []struct {
		cmd, kind string
		want      bool
	}{
		{"/usr/local/bin/claude --resume abc --name w", "", true},
		{"/usr/local/bin/claude --resume=abc", "", true},
		{"/usr/local/bin/claude -r abc", "", true},
		{"/usr/local/bin/claude --session-id abc brief", "", true},
		{"/usr/local/bin/cswap run 2 -- --resume abc --name w", "", true},
		{"/usr/local/bin/claude --resume abc --fork-session", "", false}, // a fork is a conversation of its own
		{"/usr/local/bin/claude --resume abcd", "", false},
		{"/usr/local/bin/claude --resume", "", false},
		{"/usr/local/bin/ccs launch --name w --resume abc", "", false}, // not the agent
		{"/usr/local/bin/codex resume abc -s workspace-write", transcript.KindCodex, true},
		{"/usr/local/bin/codex fork abc", transcript.KindCodex, false},
		{"/usr/local/bin/claude --resume abc", transcript.KindCodex, false},
		{"/usr/local/bin/agy --conversation abc", transcript.KindAgy, true},
	} {
		if got := resumesID(strings.Fields(c.cmd), "abc", c.kind); got != c.want {
			t.Errorf("resumesID(%q, %q) = %v, want %v", c.cmd, c.kind, got, c.want)
		}
	}
}

func stubPs(t *testing.T, out string) {
	t.Helper()
	old := proc.PsAll
	proc.PsAll = func() (string, error) { return out, nil }
	t.Cleanup(func() { proc.PsAll = old })
}

func TestResumeHolderFindsTheSessionFileAndTheCommandLine(t *testing.T) {
	write := sessionsFixture(t)
	stubPs(t, "")
	oldTTY := proc.TTYOf
	proc.TTYOf = func(int) string { return "/dev/ttys060" }
	t.Cleanup(func() { proc.TTYOf = oldTTY })
	child := exec.Command("sleep", "30") // a live pid that isn't this process, which is always skipped
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { child.Process.Kill(); child.Wait() })
	pid := child.Process.Pid
	write("held.json", pid, "worker-a")
	id := fmt.Sprintf("id-worker-a-%d", pid)

	h, held := ResumeHolder(id, "")
	if !held || h.PID != pid || h.TTY != "/dev/ttys060" || h.Name != "worker-a" {
		t.Fatalf("held by its session file: %+v %v", h, held)
	}
	if _, held := ResumeHolder(id, "", pid); held {
		t.Error("a skipped pid (the session a restart stops) holds nothing")
	}

	// A claude still at a folder-trust prompt: no session file yet, only ps.
	stubPs(t, "77 ttys061 /usr/local/bin/claude --resume trust-id --name worker-b\n")
	h, held = ResumeHolder("trust-id", "")
	if !held || h.PID != 77 || h.TTY != "ttys061" || !strings.Contains(h.How, "command line") {
		t.Errorf("held by its command line: %+v %v", h, held)
	}
	if _, held := ResumeHolder("other-id", ""); held {
		t.Error("nobody holds another id")
	}
	text := h.errText("trust-id", true)
	if !strings.Contains(text, "pid 77") || !strings.Contains(text, "ttys061") || !strings.Contains(text, "--force") {
		t.Errorf("names the pid, the tab and --force: %s", text)
	}
}

func TestLaunchRefusesAResumeAlreadyRunning(t *testing.T) {
	sessionsFixture(t)
	stubLaunch(t)
	projectsFixture(t, "held-id")
	stubPs(t, "77 ttys061 /usr/local/bin/claude --resume held-id --name first-copy\n")
	opened := 0
	OpenLaunchTab = func(string) (string, error) { opened++; return "/dev/ttys062", nil }
	_, err := LaunchSession(LaunchOpts{Name: "second-copy", Resume: "held-id", Cwd: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "already open in pid 77") || opened != 0 {
		t.Fatalf("refused before any tab opens: %v, %d tabs", err, opened)
	}
	// --force resumes it anyway.
	l, err := LaunchSession(LaunchOpts{Name: "second-copy", Resume: "held-id", Cwd: t.TempDir(), Force: true})
	if opened != 1 {
		t.Errorf("--force opens the tab: %+v %v, %d tabs", l, err, opened)
	}
}

func TestRestartRefusesWhenAnotherProcessHoldsTheConversation(t *testing.T) {
	r := newRestartFixture(t)
	stubPs(t, fmt.Sprintf("77 ttys061 /usr/local/bin/claude --resume %s --name copy\n", r.id))
	_, err := RestartSession(RestartOpts{Name: "worker"})
	if err == nil || !strings.Contains(err.Error(), "nothing was stopped") || !strings.Contains(err.Error(), "pid 77") {
		t.Errorf("refused: %v", err)
	}
	if strings.Contains(err.Error(), "--force") {
		t.Errorf("restart's --force means mid-turn, so it isn't offered: %v", err)
	}
	if r.signalled != 0 || len(r.launches) != 0 {
		t.Errorf("nothing stopped or resumed: %d stops, %d launches", r.signalled, len(r.launches))
	}
}

func TestCodexRestartChecksReusedPIDAfterExit(t *testing.T) {
	r := newRestartFixture(t)
	target := restartTarget{pid: r.pid, id: r.id, codex: true}
	stubPs(t, fmt.Sprintf("%d ttys060 codex resume %s\n", r.pid, r.id))
	launch = func(o LaunchOpts) (Launched, error) {
		if h, held := ResumeHolder(o.Resume, transcript.KindCodex); held && h.PID == r.pid && !o.Force {
			return Launched{}, fmt.Errorf("replacement holds transcript")
		}
		return Launched{}, nil
	}
	if _, err := stopAndResume(RestartOpts{Name: "worker", Force: true}, target, true); err == nil || !strings.Contains(err.Error(), "replacement holds transcript") {
		t.Fatalf("expected replacement to block resume, got %v", err)
	}
}

func TestCheckTranscriptClosed(t *testing.T) {
	write := sessionsFixture(t)
	stubPs(t, "")
	write("held.json", os.Getpid(), "worker")
	if CheckTranscriptClosed(fmt.Sprintf("id-worker-%d", os.Getpid())) == nil {
		t.Fatal("registered writer missed")
	}
	for _, cmd := range []string{"claude --resume abc", "claude -p --resume=abc", "node cli.js --session-id abc", "cswap -r abc", "zsh -c 'exec claude --resume abc'"} {
		proc.PsAll = func() (string, error) { return "987654 ?? " + cmd + "\n", nil }
		if CheckTranscriptClosed("abc") == nil {
			t.Errorf("missed %s", cmd)
		}
		if err := CheckTranscriptClosed("abcd"); err != nil {
			t.Errorf("another id blocked by %s: %v", cmd, err)
		}
	}
	proc.PsAll = func() (string, error) { return "987654 ?? claude --resume abc --fork-session\n", nil }
	if err := CheckTranscriptClosed("abc"); err != nil {
		t.Fatalf("fork: %v", err)
	}
	proc.PsAll = func() (string, error) { return "", fmt.Errorf("unavailable") }
	if CheckTranscriptClosed("abc") == nil {
		t.Fatal("could not verify writer and still replaced")
	}
}
