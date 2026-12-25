package sessions

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestResumedID(t *testing.T) {
	for _, c := range []struct {
		cmd  []string
		want string
	}{
		{[]string{"/opt/bin/claude", "--resume", "sess-1", "--name", "demo"}, "sess-1"},
		{[]string{"claude", "--resume=sess-2"}, "sess-2"},
		{[]string{"claude", "-r", "sess-3"}, "sess-3"},
		{[]string{"/usr/local/bin/cswap", "run", "1", "--", "--resume", "sess-4"}, "sess-4"},
		{[]string{"/bin/zsh", "-lc", "cswap", "run", "1", "--", "--resume", "'sess-5'"}, "sess-5"}, // a shell's -c line, split into words
		{[]string{"claude", "--resume", "sess-6", "--fork-session"}, ""},                           // a fork is a new session
		{[]string{"/opt/bin/ccs", "launch", "--resume", "sess-7"}, ""},                             // ccs itself
		{[]string{"vim", "--resume", "sess-8"}, ""},                                                // not claude
		{[]string{"claude", "-p", "--resume", "sess-9", "hi"}, ""},                                 // headless: never registers
		{[]string{"claude", "--resume"}, ""},
		{[]string{"claude", "--resume", "--verbose"}, ""},
	} {
		if got := resumedID(c.cmd); got != c.want {
			t.Errorf("resumedID(%q) = %q, want %q", c.cmd, got, c.want)
		}
	}
}

func TestResumesStartingIn(t *testing.T) {
	listing := "" +
		"100 ttys001 /usr/local/bin/cswap run 1 -- --resume sess-a\n" + // cswap and the claude it runs, one tab
		"101 ttys001 /opt/bin/claude --resume sess-a\n" +
		"200 ttys002 /opt/bin/claude --resume sess-b\n" + // registered: its session file exists
		"300 ?? /opt/bin/claude --resume sess-c\n" + // no terminal: nothing to focus
		"400 ttys004 /bin/zsh -l\n" +
		"401 ttys004 /opt/bin/claude --resume sess-d\n" + // a cswap run in front, registered by the claude
		"402 ttys004 /opt/bin/claude-child\n" +
		"500 ttys005 /opt/bin/claude --resume sess-e --fork-session\n"
	got := resumesStartingIn(listing, map[string]bool{"200": true, "402": true}, func(int, string) bool { return true })
	want := map[string]ResumeStart{"sess-a": {PID: 100, TTY: "ttys001"}}
	if len(got) != len(want) || got["sess-a"] != want["sess-a"] {
		t.Errorf("resumesStartingIn = %+v, want %+v", got, want)
	}
}

// A session file in a cswap profile's sessions folder counts as registered,
// as one in ~/.claude does.
func TestResumesStartingChecksEveryProfile(t *testing.T) {
	home, profile := t.TempDir(), t.TempDir()
	oldDir, oldHomes, oldPs := GetSessionsDir, ProfileHomes, proc.PsAll
	t.Cleanup(func() { GetSessionsDir, ProfileHomes, proc.PsAll = oldDir, oldHomes, oldPs })
	GetSessionsDir = func() string { return filepath.Join(home, "sessions") }
	ProfileHomes = func() []string { return []string{profile} }
	writtenHere(t, "sess-x")
	proc.PsAll = func() (string, error) {
		return "700 ttys007 /opt/bin/claude --resume sess-x\n", nil
	}
	if got := ResumesStarting(); got["sess-x"].PID != 700 || got["sess-x"].TTY != "ttys007" {
		t.Fatalf("with no session file, sess-x is starting: %+v", got)
	}
	if err := os.MkdirAll(filepath.Join(profile, "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "sessions", "700.json"), []byte(`{"sessionId":"sess-x","pid":700}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ResumesStarting(); len(got) != 0 {
		t.Errorf("once the profile's session file appears, nothing is starting: %+v", got)
	}
}

// Resumes still starting join the launches still starting: a launch whose
// tab runs a resume (ccs restart) takes its session id, any other resume is
// a tab of its own by id, and WithoutResumed leaves out the launches a
// resume covers.
func TestWithResumes(t *testing.T) {
	now := time.Now()
	tabs := []StartingTab{
		{Name: "made-up-restart", Kind: "claude", TTY: "/dev/ttys010", Since: now.Add(-time.Minute)},
		{Name: "made-up-new", Kind: "codex", TTY: "/dev/ttys011", Since: now},
	}
	resumes := map[string]ResumeStart{
		"sess-restart": {PID: 10, TTY: "ttys010", Since: now.Add(-time.Minute)},
		"sess-enter":   {PID: 12, TTY: "ttys012", Since: now.Add(-2 * time.Minute)},
		"sess-no-time": {PID: 13, TTY: "ttys013"},
	}
	got := WithResumes(tabs, resumes)
	if len(got) != 4 {
		t.Fatalf("two launches and two resumes of their own: %+v", got)
	}
	if got[0].SessionID != "sess-restart" || got[0].PID != 10 || got[0].Name != "made-up-restart" || got[1].SessionID != "" {
		t.Errorf("the restart's launch carries the session it resumes, the new launch none: %+v", got[:2])
	}
	if r := got[2]; r.SessionID != "sess-enter" || r.PID != 12 || r.Name != "" || r.Kind != "claude" || r.TTY != "/dev/ttys012" || !r.Since.Equal(now.Add(-2*time.Minute)) || !r.Stuck(now) {
		t.Errorf("a resume is a tab by its id, with its process's start: %+v", r)
	}
	if r := got[3]; r.SessionID != "sess-no-time" || r.Stuck(now) {
		t.Errorf("a resume ps gives no start for is never stuck: %+v", r)
	}
	if tabs[0].SessionID != "" {
		t.Error("the caller's tabs are left as they were")
	}
	if (ResumeStart{}).Stuck(now) || !resumes["sess-enter"].Stuck(now) {
		t.Error("ResumeStart.Stuck goes by its start, past StartingGrace")
	}
	left := WithoutResumed(tabs, resumes)
	if len(left) != 1 || left[0].Name != "made-up-new" {
		t.Errorf("only the launch no resume covers is left: %+v", left)
	}
	if len(WithResumes(tabs, nil)) != 2 || len(WithoutResumed(tabs, nil)) != 2 {
		t.Error("no resumes, nothing changes")
	}
}

// writtenHere gives each of ids a transcript in the projects folder ccs reads.
func writtenHere(t *testing.T, ids ...string) {
	t.Helper()
	root, old := t.TempDir(), transcript.GetProjectsDir
	t.Cleanup(func() { transcript.GetProjectsDir = old })
	transcript.GetProjectsDir = func() string { return root }
	if err := os.MkdirAll(filepath.Join(root, "-made-up"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if err := os.WriteFile(filepath.Join(root, "-made-up", id+".jsonl"), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// A claude running under a home or config folder ccs doesn't read (a test's
// throwaway home, say) is no resume of yours, nor is one of a session with no
// transcript here. One stopped at a question under your own home or a cswap
// profile still is, as is one whose environment can't be read.
func TestResumesStartingOnlyYours(t *testing.T) {
	home, profile := filepath.Join(t.TempDir(), "a home"), t.TempDir()
	oldDir, oldHomes, oldPs, oldEnv := GetSessionsDir, ProfileHomes, proc.PsAll, ClaudeEnv
	t.Cleanup(func() { GetSessionsDir, ProfileHomes, proc.PsAll, ClaudeEnv = oldDir, oldHomes, oldPs, oldEnv })
	GetSessionsDir = func() string { return filepath.Join(home, ".claude", "sessions") }
	ProfileHomes = func() []string { return []string{profile} }
	writtenHere(t, "own", "cut-short", "profile", "unreadable", "other-home", "other-config")
	cut, _, _ := strings.Cut(home, " ")
	envs := map[int]map[string]string{
		1: {"HOME": home},
		2: {"HOME": cut}, // ps can't show where a value with a space ends
		3: {"HOME": home, "CLAUDE_CONFIG_DIR": profile},
		5: {"HOME": "/made-up/throwaway"},
		6: {"HOME": home, "CLAUDE_CONFIG_DIR": "/made-up/config"},
		7: {"HOME": home},
	}
	ClaudeEnv = func(pid int) (map[string]string, bool) { e, ok := envs[pid]; return e, ok }
	proc.PsAll = func() (string, error) {
		return "1 ttys001 /opt/bin/claude --resume own\n" +
			"2 ttys002 /opt/bin/claude --resume cut-short\n" +
			"3 ttys003 /opt/bin/claude --resume profile\n" +
			"4 ttys004 /opt/bin/claude --resume unreadable\n" +
			"50 ttys005 /bin/zsh -lc claude --resume other-home\n" + // the shell in front of it goes with it
			"5 ttys005 /opt/bin/claude --resume other-home\n" +
			"6 ttys006 /opt/bin/claude --resume other-config\n" +
			"7 ttys007 /opt/bin/claude --resume no-transcript\n", nil
	}
	if got, want := slices.Sorted(maps.Keys(ResumesStarting())), []string{"cut-short", "own", "profile", "unreadable"}; !slices.Equal(got, want) {
		t.Errorf("resumes starting: %q, want %q", got, want)
	}
}
