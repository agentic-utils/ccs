package sessions

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/agentic-utils/ccs/internal/proc"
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
	got := resumesStartingIn(listing, map[string]bool{"200": true, "402": true})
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
	proc.PsAll = func() (string, error) {
		return "700 ttys007 /opt/bin/claude --resume sess-x\n", nil
	}
	if got := ResumesStarting(); got["sess-x"] != (ResumeStart{PID: 700, TTY: "ttys007"}) {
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
