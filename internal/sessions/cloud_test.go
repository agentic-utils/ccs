package sessions

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// stubCloud points every cloud hook at the test: a claude that prints a
// made-up session address, a GitHub checkout, a calling session and its own
// records file. It returns what the stub claude was run with.
func stubCloud(t *testing.T, out string, runErr error) *[]string {
	t.Helper()
	oldRun, oldRepo, oldBin, oldCaller, oldPath := RunCloudCLI, GitHubRepoOf, LookBin, CallingSession, CloudPath
	t.Cleanup(func() {
		RunCloudCLI, GitHubRepoOf, LookBin, CallingSession, CloudPath = oldRun, oldRepo, oldBin, oldCaller, oldPath
	})
	records := filepath.Join(t.TempDir(), "cloud-sessions.json")
	CloudPath = func() string { return records }
	LookBin = func(string) (string, error) { return "/made/up/claude", nil }
	GitHubRepoOf = func(string) (string, error) { return "example-org/widgets", nil }
	CallingSession = func() (Caller, bool) { return Caller{ID: "parent-id-1", Name: "made-up-parent"}, true }
	var got []string
	RunCloudCLI = func(bin, dir, name, brief, log string) (string, error) {
		got = []string{bin, dir, name, brief, log}
		return out, runErr
	}
	return &got
}

// What claude --cloud prints, colour codes and all: the address after View:.
const madeUpCloudOutput = "\x1b[1mCreated cloud session\x1b[0m\r\nView: https://claude.ai/code/session_01MadeUpAbcDEF123?from=cli&m=0\r\nResume with: claude --teleport session_01MadeUpAbcDEF123\r\n"

func TestLaunchCloudRecordsTheSessionUnderItsParent(t *testing.T) {
	got := stubCloud(t, madeUpCloudOutput, nil)
	dir := t.TempDir()
	s, err := LaunchCloud(LaunchOpts{Name: "made-up-cloud", Brief: "fix the widget", Cwd: dir, Cloud: true, RecordParent: true})
	if err != nil {
		t.Fatal(err)
	}
	if s.ID != "session_01MadeUpAbcDEF123" || s.URL != "https://claude.ai/code/session_01MadeUpAbcDEF123" {
		t.Errorf("id %q url %q", s.ID, s.URL)
	}
	if s.Parent != "made-up-parent" || s.ParentID != "parent-id-1" || s.Repo != "example-org/widgets" || s.Cwd != dir {
		t.Errorf("record: %+v", s)
	}
	if (*got)[0] != "/made/up/claude" || (*got)[1] != dir || (*got)[2] != "made-up-cloud" || (*got)[3] != "fix the widget" {
		t.Errorf("claude --cloud run with %q", *got)
	}
	recs := LoadCloud().Sessions
	if len(recs) != 1 || recs[0].ID != s.ID || recs[0].Parent != "made-up-parent" {
		t.Fatalf("records: %+v", recs)
	}
	if r, ok := CloudByID(s.ID); !ok || r.Name != "made-up-cloud" {
		t.Errorf("CloudByID: %+v %v", r, ok)
	}
	if text := CloudText(s); !strings.Contains(text, s.URL) || !strings.Contains(text, "under made-up-parent") {
		t.Errorf("text: %q", text)
	}
	// The same name again the same day is refused, naming the first.
	if _, err := LaunchCloud(LaunchOpts{Name: "made-up-cloud", Brief: "again", Cwd: dir, Cloud: true}); err == nil || !strings.Contains(err.Error(), s.URL) {
		t.Errorf("a second launch of the name: %v", err)
	}
}

func TestLaunchCloudStartsTheBriefWithThePreamble(t *testing.T) {
	got := stubCloud(t, madeUpCloudOutput, nil)
	if err := os.WriteFile(PreamblePath(), []byte("made-up preamble"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(PreamblePath()) })
	if _, err := LaunchCloud(LaunchOpts{Name: "made-up-pre", Brief: "the ask", Cwd: t.TempDir(), Cloud: true}); err != nil {
		t.Fatal(err)
	}
	if (*got)[3] != "made-up preamble\n\nthe ask" {
		t.Errorf("brief: %q", (*got)[3])
	}
}

func TestLaunchCloudRefusals(t *testing.T) {
	stubCloud(t, madeUpCloudOutput, nil)
	dir := t.TempDir()
	for _, o := range []LaunchOpts{
		{Name: "a", Brief: "b", Cwd: dir, Codex: true},
		{Name: "a", Brief: "b", Cwd: dir, Agy: true},
		{Name: "a", Resume: "x", Cwd: dir},
		{Name: "a", Brief: "b", Cwd: dir, Account: "2"},
		{Name: "bad name", Brief: "b", Cwd: dir},
		{Name: "a", Cwd: dir},
		{Name: "a", Brief: "b", Cwd: filepath.Join(dir, "missing")},
	} {
		if _, err := LaunchCloud(o); err == nil {
			t.Errorf("%+v launched", o)
		}
	}
	// A folder whose origin isn't on GitHub: the cloud can't clone it.
	GitHubRepoOf = func(string) (string, error) { return "", errors.New("not a GitHub repo") }
	if _, err := LaunchCloud(LaunchOpts{Name: "a", Brief: "b", Cwd: dir}); err == nil || !strings.Contains(err.Error(), "GitHub") {
		t.Errorf("no GitHub origin: %v", err)
	}
	if len(LoadCloud().Sessions) != 0 {
		t.Error("a refused launch recorded something")
	}
}

func TestLaunchCloudWithNoAddressFails(t *testing.T) {
	stubCloud(t, "Error: not logged in\n", errors.New("exit status 1"))
	_, err := LaunchCloud(LaunchOpts{Name: "made-up-fail", Brief: "b", Cwd: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "exit status 1") || !strings.Contains(err.Error(), "cloud.log") {
		t.Errorf("err: %v", err)
	}
	if len(LoadCloud().Sessions) != 0 {
		t.Error("a failed launch recorded something")
	}
}

func TestRunLaunchCloud(t *testing.T) {
	stubCloud(t, madeUpCloudOutput, nil)
	brief := filepath.Join(t.TempDir(), "brief.md")
	os.WriteFile(brief, []byte("the ask\n"), 0o600)
	var out, errs bytes.Buffer
	if code := RunLaunch([]string{"--name", "made-up-cli", "--brief", brief, "--cwd", t.TempDir(), "--cloud"}, &out, &errs); code != 0 {
		t.Fatalf("exit %d: %s", code, errs.String())
	}
	if !strings.Contains(out.String(), "https://claude.ai/code/session_01MadeUpAbcDEF123") {
		t.Errorf("output: %q", out.String())
	}
}

func TestCloudIDIn(t *testing.T) {
	for text, want := range map[string]string{
		"---\n_Generated by [Claude Code](https://claude.ai/code/session_01AbcDEF4567)_":                           "session_01AbcDEF4567",
		"https://claude.ai/code/session_01AbcDEF4567\n\n---\n_Generated by [Claude Code](https://claude.ai/code)_": "session_01AbcDEF4567",
		"_Generated with [Claude Code](https://claude.com/claude-code)_":                                           "",
		"https://claude.ai/code/artifact/abc":                                                                      "",
	} {
		if got := CloudIDIn(text); got != want {
			t.Errorf("CloudIDIn(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestIsCloudLaunch(t *testing.T) {
	for _, c := range []struct {
		args []string
		want bool
	}{
		{[]string{"/usr/local/bin/claude", "--cloud", "fix it", "--name", "x"}, true},
		{[]string{"claude", "--cloud=fix it"}, true},
		{[]string{"node", "/opt/claude/cli.js", "--cloud", "x"}, true},
		{[]string{"claude", "--name", "x"}, false},
		{[]string{"grep", "--cloud"}, false},
		{[]string{"claude"}, false},
	} {
		if got := IsCloudLaunch(c.args); got != c.want {
			t.Errorf("IsCloudLaunch(%q) = %v", c.args, got)
		}
	}
}

func TestGitHubRepo(t *testing.T) {
	for remote, want := range map[string]string{
		"https://github.com/example-org/widgets.git": "example-org/widgets",
		"https://github.com/example-org/widgets":     "example-org/widgets",
		"git@github.com:example-org/widgets.git":     "example-org/widgets",
		"ssh://git@github.com/example-org/widgets":   "example-org/widgets",
		"https://gitlab.com/example-org/widgets.git": "",
		"https://github.com/example-org":             "",
	} {
		got, err := githubRepo(remote, "/made/up")
		if got != want || (want == "") != (err != nil) {
			t.Errorf("githubRepo(%q) = %q, %v", remote, got, err)
		}
	}
}

// claude --cloud writes a session file for the seconds it runs: the scan
// leaves it out, so it never shows as a stray session. A session whose
// brief only mentions --cloud is a session like any other: its arguments
// are read whole (proc.Argv), never split from a listing's text.
func TestScanSessionsHidesClaudeCloud(t *testing.T) {
	home := t.TempDir()
	oldDir, oldHomes, oldStarts, oldArgv := GetSessionsDir, ProfileHomes, proc.ProcessStartTimes, proc.Argv
	t.Cleanup(func() {
		GetSessionsDir, ProfileHomes, proc.ProcessStartTimes, proc.Argv = oldDir, oldHomes, oldStarts, oldArgv
	})
	dir := filepath.Join(home, "sessions")
	GetSessionsDir = func() string { return dir }
	ProfileHomes = func() []string { return nil }
	os.MkdirAll(dir, 0o755)
	// Each alive for the whole test.
	sleeper := exec.Command("sleep", "60")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sleeper.Process.Kill(); sleeper.Wait() })
	cloud, local, mentions := os.Getpid(), os.Getppid(), sleeper.Process.Pid
	start := time.Date(2026, 11, 2, 21, 20, 3, 0, time.UTC)
	proc.ProcessStartTimes = func(map[string]int) map[int]time.Time {
		return map[int]time.Time{cloud: start, local: start, mentions: start}
	}
	proc.Argv = func(pid int) ([]string, error) {
		switch pid {
		case cloud:
			return []string{"/made/up/claude", "--cloud", "fix it", "--name", "made-up"}, nil
		case local:
			return []string{"/made/up/claude", "--name", "made-up-local"}, nil
		case mentions:
			return []string{"/made/up/claude", "--name", "made-up-worker", "Teach ccs launch --cloud a preamble.\nRun claude --cloud only through ccs."}, nil
		}
		return nil, errors.New("no such process")
	}
	for pid, id := range map[int]string{cloud: "sess-cloud-launch", local: "sess-local", mentions: "sess-mentions-cloud"} {
		body := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"procStart":%q,"status":"idle","name":"auto-name"}`, pid, id, start.Format(time.ANSIC))
		os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.json", pid)), []byte(body), 0o600)
	}
	live := ScanSessions(nil)
	if _, ok := live["sess-cloud-launch"]; ok {
		t.Error("claude --cloud's own session file is listed")
	}
	if _, ok := live["sess-local"]; !ok {
		t.Error("the local session is gone too")
	}
	if _, ok := live["sess-mentions-cloud"]; !ok {
		t.Error("a session whose brief mentions --cloud was dropped as a cloud launch")
	}
}

func TestCloudLaunchPIDsReadsWholeArguments(t *testing.T) {
	old := proc.Argv
	t.Cleanup(func() { proc.Argv = old })
	proc.Argv = func(pid int) ([]string, error) {
		switch pid {
		case 10:
			return []string{"claude", "--cloud", "x"}, nil
		case 11: // the brief names the option, as one argument
			return []string{"claude", "--name", "w", "use claude --cloud via ccs launch --cloud"}, nil
		}
		return nil, errors.New("unreadable")
	}
	got := cloudLaunchPIDs(map[int]bool{10: true, 11: true, 12: true})
	if len(got) != 1 || !got[10] {
		t.Errorf("cloudLaunchPIDs = %v, want only 10", got)
	}
}

func TestCloudParentsNestByRowID(t *testing.T) {
	f := ParentsFile{Parents: map[string]ParentRec{"kid": {Child: "kid", Parent: "boss"}}}
	c := CloudFile{Sessions: []CloudSession{
		{Name: "made-up-cloud", ID: "session_01MadeUpAbcDEF123", Parent: "boss", ParentID: "boss-id", Started: time.Now()},
		{Name: "orphan", ID: "session_01MadeUpOrphan999"},
	}}
	out := CloudParents(f, c, func(id string) string { return "cloud:" + id })
	if len(f.Parents) != 1 {
		t.Error("CloudParents changed the file it was given")
	}
	r, ok := out.Parents["cloud:session_01MadeUpAbcDEF123"]
	if !ok || r.ChildID != "cloud:session_01MadeUpAbcDEF123" || r.Parent != "boss" || !r.Launched() {
		t.Errorf("record: %+v %v", r, ok)
	}
	if _, ok := out.Parents["cloud:session_01MadeUpOrphan999"]; ok {
		t.Error("a cloud session with no parent got a record")
	}
	convs := []transcript.Conversation{
		{SessionID: "boss-id", Title: "boss"},
		{SessionID: "cloud:session_01MadeUpAbcDEF123", Title: "made-up-cloud", Kind: transcript.KindCloud},
	}
	if got := ResolveParents(convs, out)["cloud:session_01MadeUpAbcDEF123"]; got != "boss-id" {
		t.Errorf("resolved parent %q", got)
	}
}

func TestWithCloudDropsOldRecords(t *testing.T) {
	stubCloud(t, "", nil)
	err := WithCloud(func(c *CloudFile) bool {
		c.Sessions = []CloudSession{
			{Name: "old", ID: "session_01MadeUpOld00001", Started: time.Now().Add(-CloudKeep - time.Hour)},
			{Name: "new", ID: "session_01MadeUpNew00001", Started: time.Now()},
		}
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	if s := LoadCloud().Sessions; len(s) != 1 || s[0].Name != "new" {
		t.Errorf("kept %+v", s)
	}
}

func TestLaunchCloudPrefersTheCloudPreamble(t *testing.T) {
	got := stubCloud(t, madeUpCloudOutput, nil)
	os.WriteFile(PreamblePath(), []byte("local rules"), 0o600)
	t.Cleanup(func() { os.Remove(PreamblePath()) })
	if err := os.WriteFile(CloudPreamblePath(), []byte("cloud rules"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(CloudPreamblePath()) })
	if _, err := LaunchCloud(LaunchOpts{Name: "made-up-cloud-pre", Brief: "the ask", Cwd: t.TempDir(), Cloud: true}); err != nil {
		t.Fatal(err)
	}
	if (*got)[3] != "cloud rules\n\nthe ask" {
		t.Errorf("cloud brief: %q", (*got)[3])
	}
	// A local launch still takes the local preamble.
	if b := withPreamble(LaunchOpts{Brief: "the ask"}); b != "local rules\n\nthe ask" {
		t.Errorf("local brief: %q", b)
	}
	// NoPreamble still means none.
	if b := withPreamble(LaunchOpts{Brief: "the ask", Cloud: true, NoPreamble: true}); b != "the ask" {
		t.Errorf("no preamble: %q", b)
	}
}

func TestRecordTranscriptCloudsMergesWithLaunchRecords(t *testing.T) {
	stubCloud(t, madeUpCloudOutput, nil)
	now := time.Now().UTC()
	at := now.Add(-time.Hour).Format(time.RFC3339Nano)
	// ccs launch --cloud recorded one id already: its record wins.
	WithCloud(func(c *CloudFile) bool {
		c.Sessions = []CloudSession{{Name: "made-up-launched", ID: "session_01MadeUpKnown0001", URL: CloudURL("session_01MadeUpKnown0001"), Parent: "made-up-orch", ParentID: "orch-id", Started: now, Repo: "example-org/widgets"}}
		return true
	})
	convs := []transcript.Conversation{
		{SessionID: "orch-id", Title: "made-up-orch", IsCustomTitle: true, Cwd: "/made/up/orch", CloudLaunches: []transcript.CloudLaunch{
			{ID: "session_01MadeUpKnown0001", At: at, Name: "other-name"},
			{ID: "session_01MadeUpFound0002", At: at, Name: "fix-widgets"},
			{ID: "session_01MadeUpNoName003", At: at},
			{ID: "session_01MadeUpTooOld004", At: now.Add(-CloudKeep - time.Hour).Format(time.RFC3339Nano)},
		}},
		// A session with no name of its own still parents by id.
		{SessionID: "plain-id", Title: "a first prompt, not a name", Cwd: "/made/up/plain", CloudLaunches: []transcript.CloudLaunch{
			{ID: "session_01MadeUpPlain0005", At: at, Name: "bad name!"},
		}},
	}
	added, err := RecordTranscriptClouds(convs)
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 3 {
		t.Fatalf("added %+v", added)
	}
	byID := map[string]CloudSession{}
	for _, s := range LoadCloud().Sessions {
		byID[s.ID] = s
	}
	if k := byID["session_01MadeUpKnown0001"]; k.Name != "made-up-launched" || k.Repo != "example-org/widgets" || k.Source != "" {
		t.Errorf("the launch record was changed: %+v", k)
	}
	if f := byID["session_01MadeUpFound0002"]; f.Name != "fix-widgets" || f.Parent != "made-up-orch" || f.ParentID != "orch-id" || f.Cwd != "/made/up/orch" || f.Source != SourceTranscript || f.URL != CloudURL(f.ID) {
		t.Errorf("found: %+v", f)
	}
	if n := byID["session_01MadeUpNoName003"]; n.Name != "cloud-01MadeUp" {
		t.Errorf("unnamed: %+v", n)
	}
	if _, ok := byID["session_01MadeUpTooOld004"]; ok {
		t.Error("recorded a launch older than CloudKeep")
	}
	if p := byID["session_01MadeUpPlain0005"]; p.Parent != "" || p.ParentID != "plain-id" || p.Name != "cloud-01MadeUp" {
		t.Errorf("plain: %+v", p)
	}
	// Again: nothing new, nothing written.
	if added, err := RecordTranscriptClouds(convs); err != nil || len(added) != 0 {
		t.Errorf("second pass added %+v, %v", added, err)
	}
	// A cloud row with only a parent id still nests.
	f := CloudParents(ParentsFile{Parents: map[string]ParentRec{}}, LoadCloud(), func(id string) string { return "cloud:" + id })
	if r, ok := f.Parents["cloud:session_01MadeUpPlain0005"]; !ok || r.ParentID != "plain-id" {
		t.Errorf("parents: %+v", f.Parents)
	}
}
