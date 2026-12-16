package sessions

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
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

// Made-up ids: one login (accountA) in two organisations, and a second
// login (accountB) in the team one, as cswap keeps them in three slots.
const (
	accountA = "aaaaaaaa-0000-4000-8000-000000000001"
	accountB = "bbbbbbbb-0000-4000-8000-000000000002"
	orgHome  = "11111111-0000-4000-8000-000000000001"
	orgTeam  = "22222222-0000-4000-8000-000000000002"
)

var (
	ownerHome = transcript.Owner{Account: accountA, Org: orgHome}
	ownerTeam = transcript.Owner{Account: accountA, Org: orgTeam}
	ownerB    = transcript.Owner{Account: accountB, Org: orgTeam}
)

// cswapSequence is cswap's sequence.json for the three made-up slots, slot
// 1 active.
const cswapSequence = `{"activeAccountNumber": 1, "accounts": {
 "1": {"email": "pat@example.test", "uuid": "` + accountA + `", "organizationUuid": "` + orgHome + `", "organizationName": "Example Home"},
 "2": {"email": "pat@example.test", "uuid": "` + accountA + `", "organizationUuid": "` + orgTeam + `", "organizationName": "Example Team"},
 "3": {"email": "sam@example.test", "uuid": "` + accountB + `", "organizationUuid": "` + orgTeam + `", "organizationName": "Example Team"}}}`

// loginJSON is a .claude.json logged in as o.
func loginJSON(o transcript.Owner, email, org string) []byte {
	return []byte(fmt.Sprintf(`{"oauthAccount":{"accountUuid":%q,"organizationUuid":%q,"emailAddress":%q,"organizationName":%q}}`, o.Account, o.Org, email, org))
}

// accountFixture is one made-up cswap profile, 2-pat_example.test, logged in
// as slot 2's account (pat@example.test in Example Team), cswap's slots in
// a temp file, the default login slot 1's, a fake cswap on PATH and the
// account records in a temp folder. It returns the profile's sessions
// folder and cswap's path.
func accountFixture(t *testing.T) (profileSessions, cswap string) {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "2-pat_example.test")
	profileSessions = filepath.Join(home, "sessions")
	os.MkdirAll(profileSessions, 0o700)
	os.WriteFile(filepath.Join(home, ".claude.json"), loginJSON(ownerTeam, "pat@example.test", "Example Team"), 0o600)
	seq := filepath.Join(root, "sequence.json")
	os.WriteFile(seq, []byte(cswapSequence), 0o600)
	def := filepath.Join(root, "default.claude.json")
	os.WriteFile(def, loginJSON(ownerHome, "pat@example.test", "Example Home"), 0o600)
	bin := t.TempDir()
	cswap = filepath.Join(bin, "cswap")
	os.WriteFile(cswap, []byte("#!/bin/sh\nexit 0\n"), 0o700)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	oldHomes, oldLook, oldSettings, oldSeq, oldDef := ProfileHomes, LookCswap, state.SettingsPath, CswapSequencePath, DefaultClaudeJSON
	ProfileHomes = func() []string { return []string{home} }
	LookCswap = func() (string, error) { return exec.LookPath("cswap") }
	CswapSequencePath = func() string { return seq }
	DefaultClaudeJSON = func() string { return def }
	state.SettingsPath = filepath.Join(t.TempDir(), "settings.json")
	noted, profileOwners, transcriptPaths = sync.Map{}, sync.Map{}, sync.Map{}
	t.Cleanup(func() {
		ProfileHomes, LookCswap, state.SettingsPath, CswapSequencePath, DefaultClaudeJSON = oldHomes, oldLook, oldSettings, oldSeq, oldDef
		noted, profileOwners, transcriptPaths = sync.Map{}, sync.Map{}, sync.Map{}
	})
	return profileSessions, cswap
}

// projectsFixture points the transcripts at a temp folder and writes one
// for id in it, with lines.
func projectsFixture(t *testing.T, id string, lines ...string) string {
	t.Helper()
	projects := t.TempDir()
	os.MkdirAll(filepath.Join(projects, "-w"), 0o700)
	path := filepath.Join(projects, "-w", id+".jsonl")
	body := `{"type":"user","sessionId":"` + id + `","cwd":"/w","message":{"role":"user","content":"hi"}}` + "\n"
	for _, l := range lines {
		body += l + "\n"
	}
	os.WriteFile(path, []byte(body), 0o600)
	old := transcript.GetProjectsDir
	transcript.GetProjectsDir = func() string { return projects }
	t.Cleanup(func() { transcript.GetProjectsDir = old })
	return path
}

func ownerLine(o transcript.Owner) string {
	return fmt.Sprintf(`{"type":"session-owner","accountUuid":%q,"organizationUuid":%q,"sessionId":"s"}`, o.Account, o.Org)
}

func TestScanFindsASessionInACswapProfileAndRemembersItsAccount(t *testing.T) {
	write := sessionsFixture(t)
	profile, _ := accountFixture(t)
	write(fmt.Sprintf("%d.json", os.Getpid()), os.Getpid(), "on-default") // named by its pid, as Claude Code names it, so pidOwner finds it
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
	if o := pidOwner(pid); o != ownerTeam {
		t.Errorf("its account is its profile's login, by its ids: %+v", o)
	}
	if o := pidOwner(os.Getpid()); o != ownerHome {
		t.Errorf("a default-login session's is the default login's, as ccs first saw its process: %+v", o)
	}
	if o := ClaudeOwner(transcript.Conversation{SessionID: "id-elsewhere", Owner: ownerHome}); o != ownerTeam {
		t.Errorf("the scan remembers its process's account, over its transcript's: %+v", o)
	}
	if o := ClaudeOwner(transcript.Conversation{SessionID: "id-on-default-" + fmt.Sprint(os.Getpid())}); o != ownerHome {
		t.Errorf("the default login's account is recorded too: %+v", o)
	}
	if a := AccountOf(transcript.Conversation{SessionID: "id-elsewhere"}); a.String() != "claude · slot 2 · Example Team" || a.Slot != 2 {
		t.Errorf("shown as its cswap slot and organisation: %+v", a)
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
	l, err := LaunchSession(LaunchOpts{Name: "helper", Brief: "look into it", Cwd: t.TempDir(), Account: "sam@example.test", RecordParent: true})
	if err != nil || l.PID != os.Getpid() {
		t.Fatalf("launched: %+v, %v", l, err)
	}
	body, _ := os.ReadFile(script)
	if !strings.Contains(string(body), "exec '"+cswap+"' run '3' -- ") {
		t.Errorf("an email only one slot has goes to cswap as that slot, so cswap never chooses:\n%s", body)
	}
	if p := LoadParents().Parents["helper"]; p.Parent != "boss" {
		t.Errorf("the parent is recorded as for any launch: %+v", p)
	}
}

func TestLaunchRefusesAnAccountItCantUse(t *testing.T) {
	sessionsFixture(t)
	stubLaunch(t)
	accountFixture(t)
	opened := false
	OpenLaunchTab = func(string) (string, error) { opened = true; return "", errors.New("no") }
	cwd := t.TempDir()
	for _, c := range []struct {
		o    LaunchOpts
		want string
	}{
		{LaunchOpts{Name: "x", Brief: "b", Cwd: cwd, Account: "--switch"}, "slot number, email or alias"},
		{LaunchOpts{Name: "x", Brief: "b", Cwd: cwd, Account: "a b"}, "slot number, email or alias"},
		{LaunchOpts{Name: "x", Brief: "b", Cwd: cwd, Account: "3", Codex: true}, "not with --codex"},
		{LaunchOpts{Name: "x", Brief: "b", Cwd: cwd, Account: "pat@example.test"}, "pat@example.test is in 2 cswap slots (1 · Example Home, 2 · Example Team): give the slot number"},
		{LaunchOpts{Name: "x", Brief: "b", Cwd: cwd, Account: "PAT@example.test"}, "in 2 cswap slots"},
	} {
		if _, err := LaunchSession(c.o); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: refused with %q, got %v", c.o, c.want, err)
		}
	}
	if opened {
		t.Error("a refused account opens no tab")
	}
	LookCswap = func() (string, error) { return "", exec.ErrNotFound }
	if _, err := LaunchSession(LaunchOpts{Name: "x", Brief: "b", Cwd: cwd, Account: "3"}); err == nil || !strings.Contains(err.Error(), "cswap isn't installed") {
		t.Errorf("no cswap: refused, saying so: %v", err)
	}
}

func TestAResumeGoesToTheSlotHoldingItsAccount(t *testing.T) {
	write := sessionsFixture(t)
	stubLaunch(t)
	_, cswap := accountFixture(t)
	projectsFixture(t, "id-team", ownerLine(ownerHome), ownerLine(ownerTeam)) // resumed later on the team org: the latest wins

	conv := transcript.Conversation{SessionID: "id-team"}
	if args, err := ResumeArgs("/bin/claude", conv, []string{"--fork-session"}); err != nil || !slices.Equal(args, []string{cswap, "run", "2", "--", "--resume", "id-team", "--fork-session"}) {
		t.Errorf("a tab's resume runs it through cswap on the slot with its account and organisation, never the shared email: %v, %v", args, err)
	}
	conv.Owner = ownerHome
	if args, err := ResumeArgs("/bin/claude", conv, nil); err != nil || !slices.Equal(args, []string{"/bin/claude", "--resume", "id-team"}) {
		t.Errorf("on the account the default login is: claude itself: %v, %v", args, err)
	}
	if args, err := ResumeArgs("/bin/claude", transcript.Conversation{SessionID: "id-never-seen"}, nil); err != nil || !slices.Equal(args, []string{"/bin/claude", "--resume", "id-never-seen"}) {
		t.Errorf("one that never said: claude itself: %v, %v", args, err)
	}
	stranger := transcript.Owner{Account: accountB, Org: orgHome}
	if _, err := ResumeArgs("/bin/claude", transcript.Conversation{SessionID: "id-x", Owner: stranger}, nil); !errors.Is(err, ErrAccount) || !strings.Contains(err.Error(), "no cswap slot holds") {
		t.Errorf("an account no slot holds: refused, never the default login: %v", err)
	}

	var script string
	OpenLaunchTab = func(s string) (string, error) {
		script = s
		write("1.json", os.Getpid(), "back")
		return "/dev/ttys042", nil
	}
	if _, err := LaunchSession(LaunchOpts{Name: "back", Resume: "id-team", Cwd: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	body, _ := os.ReadFile(script)
	if !strings.Contains(string(body), "run '2' -- --resume 'id-team'") {
		t.Errorf("ccs launch --resume with no --account takes the slot it last ran on:\n%s", body)
	}
}

// A session resumed with no CLAUDE_CONFIG_DIR while cswap had made slot 2
// the default login runs on slot 2, though its transcript still names slot
// 1, where it first ran: the list, a restart and a later resume all follow
// its process, and a cswap switch while it runs doesn't move it.
func TestADefaultLoginSessionRunsOnTheLoginItsProcessStartedWith(t *testing.T) {
	sessionsFixture(t)
	stubLaunch(t)
	_, cswap := accountFixture(t)
	def := DefaultClaudeJSON()
	os.WriteFile(def, loginJSON(ownerTeam, "pat@example.test", "Example Team"), 0o600) // cswap switch 2
	const id = "id-resumed"
	projectsFixture(t, id, ownerLine(ownerHome)) // first ran on slot 1
	pid := os.Getpid()
	file := filepath.Join(GetSessionsDir(), fmt.Sprintf("%d.json", pid))
	writeFile := func(start string) {
		os.WriteFile(file, []byte(fmt.Sprintf(`{"pid":%d,"sessionId":%q,"name":"resumed","status":"idle","procStart":%q}`, pid, id, start)), 0o600)
	}
	writeFile("Wed Dec  9 10:00:00 2026")
	conv := transcript.Conversation{SessionID: id, Owner: ownerHome}

	ScanSessions(nil)
	if a := AccountOf(conv); a.Slot != 2 {
		t.Errorf("shown on the slot its process runs on, not its transcript's: %+v", a)
	}
	if o := pidOwner(pid); o != ownerTeam {
		t.Errorf("a restart keeps the account it runs on: %+v", o)
	}

	os.WriteFile(def, loginJSON(ownerHome, "pat@example.test", "Example Home Org"), 0o600) // cswap switch 1 while it runs (a different size, so no cache can miss it)
	ScanSessions(nil)
	if a := AccountOf(conv); a.Slot != 2 {
		t.Errorf("a switch under a running session doesn't move it: %+v", a)
	}
	if args, err := ResumeArgs("/bin/claude", conv, nil); err != nil || !slices.Equal(args, []string{cswap, "run", "2", "--", "--resume", id}) {
		t.Errorf("a resume goes to the slot it last ran on, not its transcript's: %v, %v", args, err)
	}
	if acct, err := ResumeAccount(id, transcript.Owner{}); err != nil || acct != "2" {
		t.Errorf("by id alone too: %q, %v", acct, err)
	}

	writeFile("Thu Dec 10 09:00:00 2026") // resumed again, now on slot 1
	ScanSessions(nil)
	if a := AccountOf(conv); a.Slot != 1 {
		t.Errorf("a new process takes the default login it started with: %+v", a)
	}
}

func TestAResumeWithNoCswapIsClaudeItself(t *testing.T) {
	accountFixture(t)
	CswapSequencePath = func() string { return filepath.Join(t.TempDir(), "none.json") }
	if acct, err := ResumeAccount("id", ownerB); err != nil || acct != "" {
		t.Errorf("no cswap: nowhere else to start it: %q, %v", acct, err)
	}
}

func TestAnOlderRecordsSharedEmailIsRefused(t *testing.T) {
	accountFixture(t)
	withAccounts(func(m map[string]accountRec) bool {
		m["old-shared"] = accountRec{Account: "pat@example.test", At: time.Now()}
		m["old-single"] = accountRec{Account: "sam@example.test", At: time.Now()}
		return true
	})
	if _, err := ResumeAccount("old-shared", transcript.Owner{}); !errors.Is(err, ErrAccount) {
		t.Errorf("an email two slots share can't say which: %v", err)
	}
	if acct, err := ResumeAccount("old-single", transcript.Owner{}); err != nil || acct != "3" {
		t.Errorf("an email one slot has is that slot: %q, %v", acct, err)
	}
}

func TestNoteOwnerKeepsOthersAndDropsOldOnes(t *testing.T) {
	accountFixture(t)
	withAccounts(func(m map[string]accountRec) bool {
		m["ancient"] = accountRec{AccountUUID: accountA, OrgUUID: orgHome, At: time.Now().Add(-accountKeep - time.Hour)}
		m["recent"] = accountRec{AccountUUID: accountB, OrgUUID: orgTeam, At: time.Now()}
		return true
	})
	NoteOwner("new", ownerTeam)
	NoteOwner("ignored", transcript.Owner{Account: "not-a-uuid", Org: orgTeam})
	m := loadAccounts()
	if _, ok := m["ancient"]; ok || m["recent"].owner() != ownerB || m["new"].owner() != ownerTeam {
		t.Errorf("old records go, the rest stay: %+v", m)
	}
	if _, ok := m["ignored"]; ok {
		t.Errorf("only ids are recorded: %+v", m)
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
	if len(r.launches) != 1 || r.launches[0].Account != "2" {
		t.Errorf("a session on another account is resumed on its slot: %+v", r.launches)
	}

	r = newRestartFixture(t)
	r.launchErr = []error{fmt.Errorf("no"), fmt.Errorf("still no")}
	from = filepath.Join(GetSessionsDir(), fmt.Sprintf("%d.json", r.pid))
	os.Rename(from, filepath.Join(profile, filepath.Base(from)))
	_, err := RestartSession(RestartOpts{Name: "worker"})
	if err == nil || !strings.Contains(err.Error(), "--account '2'") {
		t.Errorf("the command that brings it back names the slot: %v", err)
	}
}

func TestRestartOnAnotherAccount(t *testing.T) {
	r := newRestartFixture(t)
	accountFixture(t)
	if _, err := RestartSession(RestartOpts{Name: "worker", Account: "sam@example.test"}); err != nil {
		t.Fatal(err)
	}
	if len(r.launches) != 1 || r.launches[0].Account != "3" {
		t.Errorf("moved to the account asked for, as its slot: %+v", r.launches)
	}

	r = newRestartFixture(t)
	if _, err := RestartSession(RestartOpts{Name: "worker", Account: "pat@example.test"}); err == nil || !strings.Contains(err.Error(), "nothing was stopped") || r.signalled != 0 || len(r.launches) != 0 {
		t.Errorf("a shared email is refused before anything stops: %v, %d stops", err, r.signalled)
	}
}

func TestASessionMovesItselfToAnotherAccountAfterItsTurn(t *testing.T) {
	r := newRestartFixture(t)
	accountFixture(t)
	IsCaller = func(int) bool { return true }
	r.setStatus("busy", time.Now()) // running ccs restart is its turn
	msg, err := RestartSession(RestartOpts{Name: "worker", Timeout: time.Minute, Account: "sam@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.spawnAcct) != 1 || r.spawnAcct[0] != "3" || r.signalled != 0 || !strings.Contains(msg, "on account 3") {
		t.Errorf("handed to the helper with the slot asked for, nothing stopped yet: %v, %d, %s", r.spawnAcct, r.signalled, msg)
	}

	r.setStatus("idle", time.Now().Add(time.Second)) // its turn ended
	if _, err := RestartAfterTurn("worker", r.pid, r.id, time.Minute, "3"); err != nil {
		t.Fatal(err)
	}
	if len(r.launches) != 1 || r.launches[0].Account != "3" {
		t.Errorf("the helper resumes it on that slot: %+v", r.launches)
	}

	r = newRestartFixture(t)
	IsCaller = func(int) bool { return true }
	if _, err := RestartSession(RestartOpts{Name: "worker", Account: "pat@example.test"}); err == nil || len(r.spawned) != 0 {
		t.Errorf("a shared email is refused before any helper starts: %v, %v", err, r.spawned)
	}
}

func TestRestartRefusesWhenItCantTellTheAccount(t *testing.T) {
	r := newRestartFixture(t)
	profile, _ := accountFixture(t)
	// Its process runs in a profile logged in as a login no slot holds.
	os.WriteFile(filepath.Join(filepath.Dir(profile), ".claude.json"), loginJSON(transcript.Owner{Account: accountB, Org: orgHome}, "sam@example.test", "Example Home"), 0o600)
	from := filepath.Join(GetSessionsDir(), fmt.Sprintf("%d.json", r.pid))
	if err := os.Rename(from, filepath.Join(profile, filepath.Base(from))); err != nil {
		t.Fatal(err)
	}
	if _, err := RestartSession(RestartOpts{Name: "worker"}); !errors.Is(err, ErrAccount) || r.signalled != 0 {
		t.Errorf("refused, and nothing stopped: %v, %d stops", err, r.signalled)
	}
}

func TestALaunchWhoseTabClosesFailsAtOnce(t *testing.T) {
	sessionsFixture(t)
	stubLaunch(t)
	accountFixture(t)
	LaunchRetype, LaunchWait = 0, time.Minute
	OpenLaunchTab = func(string) (string, error) { return "/dev/ttys041", nil }
	LauncherRunning = func(string, string) bool { return false }
	RetypeLauncher = func(tty, _ string) error { return fmt.Errorf("%w: no iTerm session on %s", ErrTabGone, tty) }
	start := time.Now()
	_, err := LaunchSession(LaunchOpts{Name: "gone", Brief: "b", Cwd: t.TempDir(), Account: "3"})
	if err == nil || !strings.Contains(err.Error(), "closed by itself") || !strings.Contains(err.Error(), "cswap run 3") {
		t.Errorf("says the launcher exited, and what it ran: %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Errorf("no wait for a session that can't come: %s", time.Since(start))
	}
}

// fakeIDToken is a JWT with claims and no real signature.
func fakeIDToken(claims string) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"none"}`)) + "." + enc([]byte(claims)) + ".sig"
}

func TestAccountOfEveryAgent(t *testing.T) {
	accountFixture(t)
	codex, agy := t.TempDir(), filepath.Join(t.TempDir(), "antigravity-cli")
	os.MkdirAll(agy, 0o700)
	oldCodex, oldAgy := transcript.CodexHome, transcript.AgyHome
	transcript.CodexHome = func() string { return codex }
	transcript.AgyHome = func() string { return agy }
	t.Cleanup(func() { transcript.CodexHome, transcript.AgyHome = oldCodex, oldAgy })

	claude := func(o transcript.Owner) string {
		return AccountOf(transcript.Conversation{SessionID: "c", Owner: o}).String()
	}
	if got := claude(ownerB); got != "claude · slot 3 · Example Team" {
		t.Errorf("a cswap slot: %q", got)
	}
	if got := claude(transcript.Owner{}); got != "claude · unknown" {
		t.Errorf("nothing says: %q", got)
	}
	CswapSequencePath = func() string { return filepath.Join(t.TempDir(), "none.json") }
	if got := claude(ownerHome); got != "claude · pat@example.test · Example Home" {
		t.Errorf("no cswap: the login that has it: %q", got)
	}

	conv := transcript.Conversation{Kind: transcript.KindCodex}
	if got := AccountOf(conv).String(); got != "codex · unknown" {
		t.Errorf("codex with no login: %q", got)
	}
	os.WriteFile(filepath.Join(codex, "auth.json"), []byte(`{"auth_mode":"chatgpt","tokens":{"id_token":"`+fakeIDToken(`{"email":"lee@example.test","https://api.openai.com/auth":{"chatgpt_plan_type":"pro"}}`)+`","access_token":"secret"}}`), 0o600)
	if got := AccountOf(conv).String(); got != "codex · lee@example.test · pro" {
		t.Errorf("codex's ChatGPT login and its plan: %q", got)
	}
	conv.Plan = "team"
	if got := AccountOf(conv).String(); got != "codex · lee@example.test · team" {
		t.Errorf("the plan its own rate limits named wins: %q", got)
	}
	os.WriteFile(filepath.Join(codex, "auth.json"), []byte(`{"auth_mode":"apikey","OPENAI_API_KEY":"sk-made-up-and-longer"}`), 0o600)
	if got := AccountOf(transcript.Conversation{Kind: transcript.KindCodex}).String(); got != "codex · API key" || strings.Contains(got, "sk-") {
		t.Errorf("an API key, never the key: %q", got)
	}

	gem := transcript.Conversation{Kind: transcript.KindAgy}
	if got := AccountOf(gem).String(); got != "agy · unknown" {
		t.Errorf("agy with nothing set: %q", got)
	}
	os.WriteFile(filepath.Join(filepath.Dir(agy), "google_accounts.json"), []byte(`{"active":"kim@example.test","old":[]}`), 0o600)
	if got := AccountOf(gem).String(); got != "agy · kim@example.test · Google account" {
		t.Errorf("agy's Google account: %q", got)
	}
	os.WriteFile(filepath.Join(agy, "settings.json"), []byte(`{"gcp":{"project":"example-project-1","location":"eu"}}`), 0o600)
	if got := AccountOf(gem).String(); got != "agy · project example-project-1 · Vertex AI eu" {
		t.Errorf("agy's Vertex AI project first: %q", got)
	}
}

// tsLine is a transcript line stamped ts.
func tsLine(ts string) string {
	return `{"type":"assistant","sessionId":"s","timestamp":"` + ts + `","message":{"role":"assistant","content":"ok"}}`
}

// A default-folder session whose record says slot 2, frozen when ccs first
// saw its process, but whose transcript has a session-owner for slot 1
// written since that process started, runs on slot 1: the label, a resume
// and a restart all follow Claude Code's own, newer record, and the scan
// writes it over the old one.
func TestASessionOwnerWrittenSinceItsProcessStartedBeatsTheRecord(t *testing.T) {
	sessionsFixture(t)
	stubLaunch(t)
	accountFixture(t) // the default login: slot 1, Example Home
	const id, run = "id-relabelled", "Wed Dec  9 10:00:00 2026"
	path := projectsFixture(t, id, tsLine("2026-12-09T09:00:00Z"), ownerLine(ownerHome), tsLine("2026-12-09T11:00:00Z"), ownerLine(ownerHome))
	noteOwner(id, processOwner{owner: ownerTeam, procStart: run})
	noted = sync.Map{}
	conv, err := transcript.ParseConversationFile(path, time.Time{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if a := AccountOf(*conv); a.Slot != 1 {
		t.Errorf("shown on the slot its transcript names since the process started: %+v", a)
	}
	if acct, err := ResumeAccountOf(*conv); err != nil || acct != "" {
		t.Errorf("resumed on the default login, which holds it: %q, %v", acct, err)
	}
	if acct, err := ResumeAccount(id, transcript.Owner{}); err != nil || acct != "" {
		t.Errorf("by id alone too: %q, %v", acct, err)
	}

	pid := os.Getpid()
	file := filepath.Join(GetSessionsDir(), fmt.Sprintf("%d.json", pid))
	os.WriteFile(file, []byte(fmt.Sprintf(`{"pid":%d,"sessionId":%q,"name":"relabelled","status":"idle","procStart":%q}`, pid, id, run)), 0o600)
	ScanSessions(nil)
	if o := pidOwner(pid); o != ownerHome {
		t.Errorf("a restart takes the same account: %+v", o)
	}
	if r := loadAccounts()[id]; r.owner() != ownerHome || r.ProcStart != run {
		t.Errorf("the scan writes it over the record: %+v", r)
	}
	if o := ClaudeOwner(transcript.Conversation{SessionID: id}); o != ownerHome {
		t.Errorf("so it holds for a copy not parsed: %+v", o)
	}
}

// With nothing written since its process started, the record still wins:
// a resume on another account doesn't always add a session-owner line, so
// the transcript's older one says where it ran before.
func TestTheRecordWinsWithNoLaterSessionOwner(t *testing.T) {
	sessionsFixture(t)
	stubLaunch(t)
	_, cswap := accountFixture(t)
	const id, run = "id-resumed-elsewhere", "Wed Dec  9 10:00:00 2026"
	path := projectsFixture(t, id, tsLine("2026-12-09T09:00:00Z"), ownerLine(ownerHome), tsLine("2026-12-09T11:00:00Z"))
	noteOwner(id, processOwner{owner: ownerTeam, procStart: run})
	noted = sync.Map{}
	conv, err := transcript.ParseConversationFile(path, time.Time{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if a := AccountOf(*conv); a.Slot != 2 {
		t.Errorf("the record's slot: %+v", a)
	}
	if args, err := ResumeArgs("/bin/claude", *conv, nil); err != nil || !slices.Equal(args, []string{cswap, "run", "2", "--", "--resume", id}) {
		t.Errorf("resumed where its process ran: %v, %v", args, err)
	}
	if acct, err := ResumeAccount(id, transcript.Owner{}); err != nil || acct != "2" {
		t.Errorf("by id alone too: %q, %v", acct, err)
	}
	pid := os.Getpid()
	file := filepath.Join(GetSessionsDir(), fmt.Sprintf("%d.json", pid))
	os.WriteFile(file, []byte(fmt.Sprintf(`{"pid":%d,"sessionId":%q,"name":"resumed-elsewhere","status":"idle","procStart":%q}`, pid, id, run)), 0o600)
	ScanSessions(nil)
	if o := pidOwner(pid); o != ownerTeam {
		t.Errorf("a restart keeps the record's account: %+v", o)
	}
}

// A cswap profile's process runs on its profile's login, whatever its
// transcript says since.
func TestAProfilesProcessIgnoresItsTranscript(t *testing.T) {
	sessionsFixture(t)
	profile, _ := accountFixture(t)
	const id, run = "id-in-profile", "Wed Dec  9 10:00:00 2026"
	projectsFixture(t, id, tsLine("2026-12-09T11:00:00Z"), ownerLine(ownerHome))
	file := filepath.Join(profile, "4242.json")
	if o := ownerAt(file, id, run); o != ownerTeam {
		t.Errorf("its profile's login: %+v", o)
	}
}

func TestOnDefaultLoginIsTheActiveSlotsAccount(t *testing.T) {
	accountFixture(t) // the default login: slot 1, Example Home
	for _, c := range []struct {
		conv transcript.Conversation
		want bool
	}{
		{transcript.Conversation{SessionID: "id-home", Owner: ownerHome}, true},
		{transcript.Conversation{SessionID: "id-team", Owner: ownerTeam}, false},
		{transcript.Conversation{SessionID: "id-unknown"}, false},
		{transcript.Conversation{SessionID: "id-codex", Kind: transcript.KindCodex, Owner: ownerHome}, false},
	} {
		if got := OnDefaultLogin(c.conv); got != c.want {
			t.Errorf("%s: %v, want %v", c.conv.SessionID, got, c.want)
		}
	}
}

// LoginName names the login a config holds as ccs shows accounts. When
// cswap's autoswitch moves the default login to slot 2 and back, a run
// started meanwhile is on slot 2, and its resume line says so: the session
// owner it recorded, not the default login now.
func TestLoginNameFollowsTheActiveSlot(t *testing.T) {
	accountFixture(t)
	root := t.TempDir()
	onTeam := filepath.Join(root, "team.claude.json")
	os.WriteFile(onTeam, loginJSON(ownerTeam, "pat@example.test", "Example Team"), 0o600)
	if got := LoginName(onTeam); got != "cswap slot 2 · Example Team" {
		t.Errorf("the default login switched to slot 2: %q", got)
	}
	if got := LoginName(DefaultClaudeJSON()); got != "cswap slot 1 · Example Home" {
		t.Errorf("slot 1: %q", got)
	}
	noSlot := filepath.Join(root, "other.claude.json")
	os.WriteFile(noSlot, loginJSON(transcript.Owner{Account: "cccccccc-0000-4000-8000-000000000003", Org: orgHome}, "kim@example.test", "Example Home"), 0o600)
	if got := LoginName(noSlot); got != "kim@example.test [Example Home]" {
		t.Errorf("a login no slot holds: %q", got)
	}
	if got := LoginName(filepath.Join(root, "missing.json")); got != "" {
		t.Errorf("no config: %q", got)
	}

	// The run recorded slot 2's owner; the default login is slot 1 again.
	id := "reorg-run-0000-4000-8000-000000000001"
	projectsFixture(t, id, ownerLine(ownerTeam))
	args, err := ResumeArgs("claude", transcript.Conversation{SessionID: id, Owner: ownerTeam}, nil)
	if err != nil || len(args) < 4 || args[1] != "run" || args[2] != "2" {
		t.Errorf("resumed on the slot it ran on: %v %v", args, err)
	}
}
