package sessions

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// A resume stuck before registering is put down to the account question
// only when the session's account isn't the login its process was started
// on and the folder is trusted there; to folder trust when only that is
// open; and to either when ccs can't tell.
func TestResumeAsks(t *testing.T) {
	accountFixture(t)
	old := ClaudeEnv
	t.Cleanup(func() { ClaudeEnv = old })
	home := t.TempDir()
	config := func(o transcript.Owner) {
		t.Helper()
		login := strings.TrimSpace(string(loginJSON(o, "pat@example.test", "Example Home")))
		body := strings.TrimSuffix(login, "}") + `,"projects":{"/w/trusted":{"hasTrustDialogAccepted":true}}}`
		if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	config(ownerHome)
	onHome := map[string]string{"HOME": home}
	inProfile := map[string]string{"HOME": "/nowhere", "CLAUDE_CONFIG_DIR": home}
	off := map[string]string{"HOME": home, "CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG": "1"}
	for _, c := range []struct {
		name  string
		env   map[string]string
		owner transcript.Owner
		cwd   string
		want  StartQuestion
	}{
		{"another account, trusted folder", onHome, ownerTeam, "/w/trusted/app", AsksAccount},
		{"the same in a cswap profile's folder", inProfile, ownerTeam, "/w/trusted", AsksAccount},
		{"same account, folder not trusted", onHome, ownerHome, "/w/new", AsksTrust},
		{"another account, folder not trusted", onHome, ownerTeam, "/w/new", AsksEither},
		{"same account, trusted folder", onHome, ownerHome, "/w/trusted", AsksEither},
		{"account not known", onHome, transcript.Owner{}, "/w/trusted", AsksEither},
		{"folder not known", onHome, ownerTeam, "", AsksEither},
		{"process not readable", nil, ownerTeam, "/w/trusted", AsksEither},
		{"config not readable", map[string]string{"HOME": "/nowhere"}, ownerTeam, "/w/trusted", AsksEither},
		{"account question off, folder not trusted", off, ownerTeam, "/w/new", AsksTrust},
		{"account question off, trusted folder", off, ownerTeam, "/w/trusted", AsksOther},
	} {
		ClaudeEnv = func(pid int) (map[string]string, bool) { return c.env, pid == 77 && c.env != nil }
		conv := transcript.Conversation{SessionID: "made-up-asks", Owner: c.owner}
		if got := ResumeAsks(77, conv, c.cwd); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// With only an id to go by, as a launch has, the account comes from the
// session's transcript.
func TestResumeAsksReadsTheTranscript(t *testing.T) {
	accountFixture(t)
	projectsFixture(t, "made-up-by-id", ownerLine(ownerTeam))
	old := ClaudeEnv
	t.Cleanup(func() { ClaudeEnv = old })
	home := t.TempDir()
	login := strings.TrimSpace(string(loginJSON(ownerHome, "pat@example.test", "Example Home")))
	os.WriteFile(filepath.Join(home, ".claude.json"), []byte(strings.TrimSuffix(login, "}")+`,"projects":{"/w":{"hasTrustDialogAccepted":true}}}`), 0o600)
	ClaudeEnv = func(int) (map[string]string, bool) { return map[string]string{"HOME": home}, true }
	if got := ResumeAsks(77, transcript.Conversation{SessionID: "made-up-by-id"}, "/w"); got != AsksAccount {
		t.Errorf("%q, want the account question", got)
	}
}

func TestClaudeEnvIsOnlyForClaude(t *testing.T) {
	for _, pid := range []int{0, os.Getpid()} { // no process, and a test binary
		if env, ok := ClaudeEnv(pid); ok {
			t.Errorf("pid %d: %v", pid, env)
		}
	}
}

func TestLaunchedTextNamesTheQuestion(t *testing.T) {
	l := Launched{TTY: "/dev/ttys041", Starting: true, Script: "/x/launch.sh", Asks: AsksAccount}
	if got := l.Text("made-up"); !strings.Contains(got, "belongs to another account") || strings.Contains(got, "folder-trust") {
		t.Errorf("%q", got)
	}
	l.Asks = AsksEither
	if got := fmt.Sprint(l.Text("made-up")); !strings.Contains(got, "belongs to another account") || !strings.Contains(got, "folder-trust") {
		t.Errorf("both are named: %q", got)
	}
}
