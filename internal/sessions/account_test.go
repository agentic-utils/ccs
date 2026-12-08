package sessions

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// accountFixture is one made-up cswap profile, 4-pat_example.test, logged in
// as pat@example.test, with a fake cswap on PATH and the account records in
// a temp folder. It returns the profile's sessions folder.
func accountFixture(t *testing.T) (profileSessions, cswap string) {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "4-pat_example.test")
	profileSessions = filepath.Join(home, "sessions")
	os.MkdirAll(profileSessions, 0o700)
	os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"oauthAccount":{"emailAddress":"pat@example.test"}}`), 0o600)
	bin := t.TempDir()
	cswap = filepath.Join(bin, "cswap")
	os.WriteFile(cswap, []byte("#!/bin/sh\nexit 0\n"), 0o700)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	oldHomes, oldLook, oldSettings := ProfileHomes, LookCswap, state.SettingsPath
	ProfileHomes = func() []string { return []string{home} }
	LookCswap = func() (string, error) { return exec.LookPath("cswap") }
	state.SettingsPath = filepath.Join(t.TempDir(), "settings.json")
	noted, profileAccounts = sync.Map{}, sync.Map{}
	t.Cleanup(func() {
		ProfileHomes, LookCswap, state.SettingsPath = oldHomes, oldLook, oldSettings
		noted, profileAccounts = sync.Map{}, sync.Map{}
	})
	return profileSessions, cswap
}

func TestScanFindsASessionInACswapProfileAndRemembersItsAccount(t *testing.T) {
	write := sessionsFixture(t)
	profile, _ := accountFixture(t)
	write("1.json", os.Getpid(), "on-default")
	other := exec.Command("sleep", "30")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.Process.Kill(); other.Wait() })
	pid := other.Process.Pid
	os.WriteFile(filepath.Join(profile, fmt.Sprintf("%d.json", pid)),
		[]byte(fmt.Sprintf(`{"pid":%d,"sessionId":"id-elsewhere","name":"on-other-account","status":"idle"}`, pid)), 0o600)

	live := ScanSessions(nil)
	if live["id-elsewhere"].PID != pid || live["id-on-default-"+fmt.Sprint(os.Getpid())].PID != os.Getpid() {
		t.Fatalf("both profiles' sessions are live: %+v", live)
	}
	if pids, _ := Named("on-other-account"); !slices.Equal(pids, []int{pid}) {
		t.Errorf("found by name, so a launch can wait for it and a second copy is refused: %v", pids)
	}
	if f, err := ReadSessionFile(pid); err != nil || f.Name != "on-other-account" {
		t.Errorf("its file is read from its profile: %+v, %v", f, err)
	}
	if a := AccountOf(pid); a != "pat@example.test" {
		t.Errorf("its account is its profile's login: %q", a)
	}
	if a := AccountOf(os.Getpid()); a != "" {
		t.Errorf("a default-login session has none: %q", a)
	}
	if a := AccountFor("id-elsewhere"); a != "pat@example.test" {
		t.Errorf("the scan remembers its account for a later resume: %q", a)
	}
	if a := AccountFor("id-on-default-" + fmt.Sprint(os.Getpid())); a != "" {
		t.Errorf("nothing recorded for the default login: %q", a)
	}
}

func TestPeerTokenIsReadBesideTheProfilesSessionFile(t *testing.T) {
	sessionsFixture(t)
	profile, _ := accountFixture(t)
	pid := 31337
	os.WriteFile(filepath.Join(profile, "31337.json"), []byte(`{"pid":31337,"sessionId":"s"}`), 0o600)
	sock := "/tmp/made-up.sock"
	os.WriteFile(filepath.Join(profile, fmt.Sprintf("%d.%x.key", pid, sha256.Sum256([]byte(sock)))), []byte(`{"peerToken":"tok"}`), 0o600)
	if got := PeerToken(pid, sock); got != "tok" {
		t.Errorf("the key beside its session file: %q", got)
	}
}

func TestProfileAccountFallsBackToTheSlotNumber(t *testing.T) {
	home := filepath.Join(t.TempDir(), "7-sam_example.test")
	os.MkdirAll(home, 0o700)
	if a := profileAccount(home); a != "7" {
		t.Errorf("no readable login: the slot from the folder's name, got %q", a)
	}
	if a := profileAccount(filepath.Join(t.TempDir(), "no-slot")); a != "" {
		t.Errorf("not a cswap profile's name: nothing, got %q", a)
	}
}

func TestLaunchScriptStartsClaudeThroughCswapRun(t *testing.T) {
	got := launchScript(LaunchOpts{Name: "n", Brief: "do it", Cwd: "/w", Account: "pat@example.test", cswap: "/opt/cswap"}, "/bin/claude", "/c/launch/n")
	want := `exec '/opt/cswap' run 'pat@example.test' -- "$(cat '/c/launch/n/brief.md')" --name 'n' ${=CCS_CLAUDE_ARGS}`
	if !strings.Contains(got, want) || strings.Contains(got, "/bin/claude") {
		t.Errorf("cswap run then claude's own arguments, brief, name and CCS_CLAUDE_ARGS as ever:\n%s", got)
	}
	if !strings.Contains(got, "source ~/.claude.secret") {
		t.Errorf("the secrets file still comes first:\n%s", got)
	}
	got = launchScript(LaunchOpts{Name: "n", Resume: "abc", Cwd: "/w", Account: "3", cswap: "/opt/cswap"}, "/bin/claude", "/c/launch/n")
	if !strings.Contains(got, `exec '/opt/cswap' run '3' -- --resume 'abc' --name 'n' ${=CCS_CLAUDE_ARGS}`) {
		t.Errorf("a resume on an account:\n%s", got)
	}
}

func TestLaunchWithAnAccountRunsCswapAndRecordsTheParent(t *testing.T) {
	write := sessionsFixture(t)
	stubLaunch(t)
	_, cswap := accountFixture(t)
	parentsPath := filepath.Join(t.TempDir(), "launch-parents.json")
	oldParents, oldCaller := ParentsPath, CallingSession
	ParentsPath = func() string { return parentsPath }
	CallingSession = func() (Caller, bool) { return Caller{Name: "boss", ID: "boss-id"}, true }
	t.Cleanup(func() { ParentsPath, CallingSession = oldParents, oldCaller })
	var script string
	OpenLaunchTab = func(s string) (string, error) {
		script = s
		write("1.json", os.Getpid(), "helper")
		return "/dev/ttys042", nil
	}
	l, err := LaunchSession(LaunchOpts{Name: "helper", Brief: "look into it", Cwd: t.TempDir(), Account: "pat@example.test", RecordParent: true})
	if err != nil || l.PID != os.Getpid() {
		t.Fatalf("launched: %+v, %v", l, err)
	}
	body, _ := os.ReadFile(script)
	if !strings.Contains(string(body), "exec '"+cswap+"' run 'pat@example.test' -- ") {
		t.Errorf("the launcher runs claude through cswap:\n%s", body)
	}
	if p := LoadParents().Parents["helper"]; p.Parent != "boss" {
		t.Errorf("the parent is recorded as for any launch: %+v", p)
	}
}

func TestLaunchRefusesAnAccountItCantUse(t *testing.T) {
	sessionsFixture(t)
	stubLaunch(t)
	accountFixture(t)
	cwd := t.TempDir()
	for _, c := range []struct {
		o    LaunchOpts
		want string
	}{
		{LaunchOpts{Name: "x", Brief: "b", Cwd: cwd, Account: "--switch"}, "slot number, email or alias"},
		{LaunchOpts{Name: "x", Brief: "b", Cwd: cwd, Account: "a b"}, "slot number, email or alias"},
		{LaunchOpts{Name: "x", Brief: "b", Cwd: cwd, Account: "3", Codex: true}, "not with --codex"},
	} {
		if _, err := LaunchSession(c.o); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: refused with %q, got %v", c.o, c.want, err)
		}
	}
	LookCswap = func() (string, error) { return "", exec.ErrNotFound }
	if _, err := LaunchSession(LaunchOpts{Name: "x", Brief: "b", Cwd: cwd, Account: "3"}); err == nil || !strings.Contains(err.Error(), "cswap isn't installed") {
		t.Errorf("no cswap: refused, saying so: %v", err)
	}
}

func TestAResumeGoesToTheAccountTheSessionLastRanOn(t *testing.T) {
	write := sessionsFixture(t)
	stubLaunch(t)
	_, cswap := accountFixture(t)
	NoteAccount("id-earlier", "pat@example.test")

	if args := ResumeArgs("/bin/claude", "id-earlier", []string{"--fork-session"}); !slices.Equal(args, []string{cswap, "run", "pat@example.test", "--", "--resume", "id-earlier", "--fork-session"}) {
		t.Errorf("a tab's resume runs it through cswap on its account: %v", args)
	}
	if args := ResumeArgs("/bin/claude", "id-never-seen", nil); !slices.Equal(args, []string{"/bin/claude", "--resume", "id-never-seen"}) {
		t.Errorf("one never seen on another account: claude itself: %v", args)
	}

	projects := t.TempDir()
	os.MkdirAll(filepath.Join(projects, "-w"), 0o700)
	os.WriteFile(filepath.Join(projects, "-w", "id-earlier.jsonl"), []byte(`{"type":"user","sessionId":"id-earlier","cwd":"/w","message":{"role":"user","content":"hi"}}`+"\n"), 0o600)
	oldProjects := transcript.GetProjectsDir
	transcript.GetProjectsDir = func() string { return projects }
	t.Cleanup(func() { transcript.GetProjectsDir = oldProjects })
	var script string
	OpenLaunchTab = func(s string) (string, error) {
		script = s
		write("1.json", os.Getpid(), "back")
		return "/dev/ttys042", nil
	}
	if _, err := LaunchSession(LaunchOpts{Name: "back", Resume: "id-earlier", Cwd: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	body, _ := os.ReadFile(script)
	if !strings.Contains(string(body), "run 'pat@example.test' -- --resume 'id-earlier'") {
		t.Errorf("ccs launch --resume with no --account takes the one it last ran on:\n%s", body)
	}

	NoteAccount("id-earlier", "")
	if a := AccountFor("id-earlier"); a != "" {
		t.Errorf("seen on the default login again: forgotten, got %q", a)
	}
}

func TestNoteAccountKeepsOthersAndDropsOldOnes(t *testing.T) {
	accountFixture(t)
	withAccounts(func(m map[string]accountRec) bool {
		m["ancient"] = accountRec{Account: "1", At: time.Now().Add(-accountKeep - time.Hour)}
		m["recent"] = accountRec{Account: "2", At: time.Now()}
		return true
	})
	NoteAccount("new", "3")
	m := loadAccounts()
	if _, ok := m["ancient"]; ok || m["recent"].Account != "2" || m["new"].Account != "3" {
		t.Errorf("old records go, the rest stay: %+v", m)
	}
}

func TestRestartKeepsTheAccount(t *testing.T) {
	r := newRestartFixture(t)
	profile, _ := accountFixture(t)
	from := filepath.Join(GetSessionsDir(), fmt.Sprintf("%d.json", r.pid))
	if err := os.Rename(from, filepath.Join(profile, filepath.Base(from))); err != nil {
		t.Fatal(err)
	}
	if _, err := RestartSession(RestartOpts{Name: "worker"}); err != nil {
		t.Fatal(err)
	}
	if len(r.launches) != 1 || r.launches[0].Account != "pat@example.test" {
		t.Errorf("a session on another account is resumed on it: %+v", r.launches)
	}

	r = newRestartFixture(t)
	r.launchErr = []error{fmt.Errorf("no"), fmt.Errorf("still no")}
	from = filepath.Join(GetSessionsDir(), fmt.Sprintf("%d.json", r.pid))
	os.Rename(from, filepath.Join(profile, filepath.Base(from)))
	_, err := RestartSession(RestartOpts{Name: "worker"})
	if err == nil || !strings.Contains(err.Error(), "--account 'pat@example.test'") {
		t.Errorf("the command that brings it back names the account: %v", err)
	}
}
