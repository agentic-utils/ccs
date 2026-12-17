package sessions

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stubAgyLive makes an agy session called name run as pid for the test.
func stubAgyLive(t *testing.T, name string, pid int) {
	t.Helper()
	old := LiveAgySessions
	LiveAgySessions = func() map[string]LiveSession {
		return map[string]LiveSession{"0e5a1b2c-0000-4000-8000-000000000001": {PID: pid, Agy: true, Stat: SessionStat{Name: name, Status: "idle"}}}
	}
	t.Cleanup(func() { LiveAgySessions = old })
}

// A graceful close refuses an agy session, naming it as one and saying
// why, and stops nothing (it has no socket for the notice).
func TestGracefulCloseRefusesAgy(t *testing.T) {
	stubAgyLive(t, "gem-worker", 987654)
	_, _, err := closeGraceful("gem-worker", "", time.Second, nil, func(string) string { return "" })
	if err == nil || !strings.Contains(err.Error(), "(an agy session)") || !strings.Contains(err.Error(), "nothing was stopped") {
		t.Errorf("graceful close: %v", err)
	}
}

// ccs restart resumes an agy session's own conversation with agy, in its
// folder, as it does a Codex one: refused mid-turn unless forced, refused
// restarting itself or on another account, and refused with no folder.
func TestRestartAnAgySession(t *testing.T) {
	r := newRestartFixture(t)
	os.Remove(filepath.Join(GetSessionsDir(), fmt.Sprintf("%d.json", r.pid))) // agy writes no session file
	const conv = "0e5a1b2c-0000-4000-8000-000000000002"
	status := "busy"
	old := LiveAgySessions
	LiveAgySessions = func() map[string]LiveSession {
		return map[string]LiveSession{conv: {PID: r.pid, Agy: true, Stat: SessionStat{Name: "worker", Status: status}}}
	}
	t.Cleanup(func() { LiveAgySessions = old })
	cwd := "/w"
	oldCwd := agyCwd
	agyCwd = func(id string) string {
		if id != conv {
			t.Errorf("folder of %s, not its own conversation", id)
		}
		return cwd
	}
	t.Cleanup(func() { agyCwd = oldCwd })

	if _, err := RestartSession(RestartOpts{Name: "worker"}); err == nil || !strings.Contains(err.Error(), "mid-turn") || r.signalled != 0 {
		t.Fatalf("busy: refused, nothing stopped: %v (%d stops)", err, r.signalled)
	}
	status = "idle"
	IsCaller = func(int) bool { return true }
	if _, err := RestartSession(RestartOpts{Name: "worker"}); err == nil || !strings.Contains(err.Error(), "agy session itself") || len(r.spawned) != 0 {
		t.Fatalf("itself: refused: %v", err)
	}
	IsCaller = func(int) bool { return false }
	if _, err := RestartSession(RestartOpts{Name: "worker", Account: "2"}); err == nil || r.signalled != 0 {
		t.Fatalf("--account is cswap's, refused for agy: %v", err)
	}
	cwd = ""
	if _, err := RestartSession(RestartOpts{Name: "worker"}); err == nil || !strings.Contains(err.Error(), "which folder") || r.signalled != 0 {
		t.Fatalf("no folder: refused, nothing stopped: %v", err)
	}
	cwd = "/w"
	if _, err := RestartSession(RestartOpts{Name: "worker"}); err != nil {
		t.Fatal(err)
	}
	if r.signalled != 1 || len(r.launches) != 1 {
		t.Fatalf("stopped then resumed once: %d stops, %d launches", r.signalled, len(r.launches))
	}
	if o := r.launches[0]; !o.Agy || o.Codex || o.Resume != conv || o.Cwd != "/w" || o.Name != "worker" {
		t.Errorf("resumes its own conversation with agy, in its folder: %+v", o)
	}
}

// A pid neither scan knows is still told apart from Claude Code, as a guess.
func TestNotClaudeGuesses(t *testing.T) {
	if got := notClaude(987655); got != "a Codex or agy session, perhaps" {
		t.Errorf("got %q", got)
	}
}

// Adopting under a running agy session records its kind, so a handover to it
// is refused up front instead of failing on a missing socket.
func TestAdoptUnderAgyRecordsItsKind(t *testing.T) {
	newHandoverFixture(t)
	stubAgyLive(t, "gem-lead", 987656)
	if _, err := Adopt("worker", "gem-lead"); err != nil {
		t.Fatal(err)
	}
	if rec := LoadParents().Parents["worker"]; rec.Parent != "gem-lead" || rec.ParentKind != "agy" {
		t.Fatalf("record: %+v", rec)
	}
	if _, err := HandoverParentName("worker"); err == nil || !strings.Contains(err.Error(), "is an agy session, which can't be sent a handover") {
		t.Errorf("handover: %v", err)
	}
}
