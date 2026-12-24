package mcp

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// outdatedFixture is one session, worker, idle three hours on 2.1.9 with
// 2.1.10 installed, whose restart is stubbed to come back as pid 200.
type outdatedFixture struct {
	guard     *OutdatedGuard
	conv      transcript.Conversation
	live      sessions.LiveSession
	version   map[int]string
	installed string
	prompt    string
	starting  []sessions.StartingTab
	restarts  int
	restart   func(o sessions.RestartOpts) error // after its check passed
	now       time.Time
}

func newOutdatedFixture(t *testing.T) *outdatedFixture {
	t.Helper()
	stubReap(t)
	oldSettings, oldMarks := state.SettingsPath, state.MarksPath
	state.SettingsPath, state.MarksPath = t.TempDir()+"/settings.json", t.TempDir()+"/sessions.json"
	oldLive, oldInst, oldFile, oldPrompt, oldAsks, oldRestart, oldParse, oldWait, oldPoll, oldTTY, oldStarting :=
		liveSessions, outdatedInstalled, outdatedFile, outdatedPrompt, outdatedAsks, outdatedRestart, outdatedParse, outdatedWait, outdatedPoll, proc.TTYOf, startingTabs
	t.Cleanup(func() {
		state.SettingsPath, state.MarksPath = oldSettings, oldMarks
		liveSessions, outdatedInstalled, outdatedFile, outdatedPrompt, outdatedAsks, outdatedRestart, outdatedParse, outdatedWait, outdatedPoll, proc.TTYOf, startingTabs =
			oldLive, oldInst, oldFile, oldPrompt, oldAsks, oldRestart, oldParse, oldWait, oldPoll, oldTTY, oldStarting
	})
	now := time.Now()
	ts := func(ago time.Duration) string { return now.Add(-ago).UTC().Format(time.RFC3339Nano) }
	f := &outdatedFixture{guard: &OutdatedGuard{}, version: map[int]string{100: "2.1.9", 200: "2.1.10"}, installed: "2.1.10", now: now}
	f.conv = transcript.Conversation{SessionID: "s-worker", Title: "worker", FilePath: "/made/up.jsonl", LastTimestamp: ts(3 * time.Hour), Messages: []transcript.Message{
		{Role: "user", Text: "tidy the docs", Ts: ts(4 * time.Hour)}, {Role: "assistant", Text: "Tidied the docs.", Ts: ts(3 * time.Hour)},
	}}
	f.live = sessions.LiveSession{PID: 100, Kind: "interactive", Start: now.Add(-5 * time.Hour).UTC().Format(time.ANSIC), Stat: sessions.SessionStat{Status: "idle", Since: now.Add(-3 * time.Hour), Name: "worker"}}
	f.guard.Set(true, nil)
	liveSessions = func() map[string]sessions.LiveSession {
		if f.live.PID == 0 {
			return map[string]sessions.LiveSession{}
		}
		return map[string]sessions.LiveSession{"s-worker": f.live}
	}
	outdatedInstalled = func() (string, error) { return f.installed, nil }
	outdatedFile = func(pid int) (sessions.SessionFile, error) {
		return sessions.SessionFile{SessionID: "s-worker", Name: "worker", Cwd: "/code/app", Version: f.version[pid]}, nil
	}
	outdatedPrompt = func(string) string { return f.prompt }
	outdatedAsks = func(transcript.Conversation, string) string { return "" }
	outdatedParse = func(string) (*transcript.Conversation, error) { c := f.conv; return &c, nil }
	outdatedWait, outdatedPoll = 20*time.Millisecond, time.Millisecond
	proc.TTYOf = func(int) string { return "/dev/ttys050" }
	startingTabs = func() []sessions.StartingTab { return f.starting }
	f.restart = func(sessions.RestartOpts) error { f.comeBack(); return nil }
	outdatedRestart = func(o sessions.RestartOpts) (string, error) {
		if err := o.Check(); err != nil {
			return "", err
		}
		f.restarts++
		return "restarted", f.restart(o)
	}
	return f
}

func (f *outdatedFixture) comeBack() {
	now := time.Now()
	f.live.PID, f.live.Start, f.live.Stat.Since = 200, now.UTC().Format(time.ANSIC), now
}

func (f *outdatedFixture) look() OutdatedResult {
	return RestartOutdated(f.guard, map[string]transcript.Conversation{"s-worker": f.conv})
}

func TestOutdatedRestartsAnIdleSessionOnceAndKeepsItsIdleness(t *testing.T) {
	f := newOutdatedFixture(t)
	defer stubOwned(nil)()
	before := TriageRows([]transcript.Conversation{f.conv}, liveSessions(), f.now, DefaultStallAfter)[0]
	if res := f.look(); res.Name != "worker" || res.From != "2.1.9" || res.To != "2.1.10" || f.restarts != 1 {
		t.Fatalf("restarted: %+v, %d restarts", res, f.restarts)
	}
	if f.look(); f.restarts != 1 {
		t.Error("current now: not restarted again")
	}
	after := TriageRows([]transcript.Conversation{f.conv}, liveSessions(), time.Now(), DefaultStallAfter)[0]
	if after.IdleSince != before.IdleSince || after.Bucket != before.Bucket || after.resumeHold != "" {
		t.Errorf("the same idleness, no resume hold: %+v, was %+v", after, before)
	}
	prev := map[string]sessionEventRec{}
	sessionEvents([]TriageRow{before}, prev, f.now)
	if evs := sessionEvents([]TriageRow{after}, prev, time.Now()); len(evs) != 0 {
		t.Errorf("no session events for the restart: %+v", evs)
	}

	// Its next turn is new activity.
	f.conv.LastTimestamp = time.Now().Add(time.Second).UTC().Format(time.RFC3339Nano)
	f.live.Stat.Since = time.Now()
	if r := TriageRows([]transcript.Conversation{f.conv}, liveSessions(), time.Now(), DefaultStallAfter)[0]; r.IdleSince == before.IdleSince {
		t.Error("idle since its new turn, not since before the restart")
	}
}

func TestOutdatedLeavesASessionAlone(t *testing.T) {
	for name, set := range map[string]func(f *outdatedFixture){
		"current":            func(f *outdatedFixture) { f.version[100] = "2.1.10" },
		"newer than claude":  func(f *outdatedFixture) { f.version[100] = "2.1.11" },
		"version unknown":    func(f *outdatedFixture) { f.version[100] = "" },
		"busy":               func(f *outdatedFixture) { f.live.Stat.Status = "busy" },
		"waiting":            func(f *outdatedFixture) { f.live.Stat.Status = "waiting" },
		"a shell running":    func(f *outdatedFixture) { f.live.Stat.Status = "shell" },
		"idle under an hour": func(f *outdatedFixture) { f.live.Stat.Since = f.now.Add(-59 * time.Minute) },
		"started just now":   func(f *outdatedFixture) { f.live.Start = f.now.Add(-29 * time.Minute).UTC().Format(time.ANSIC) },
		"asks something":     func(f *outdatedFixture) { f.conv.Messages[1].Text = "Tidied. Shall I open the PR?" },
		"ended on an error": func(f *outdatedFixture) {
			f.conv.LastError, f.conv.LastErrorTs = "overloaded", f.now.UTC().Format(time.RFC3339Nano)
		},
		"two processes":       func(f *outdatedFixture) { f.live.Copies = []int{101} },
		"unverified":          func(f *outdatedFixture) { f.live.Unverified = true },
		"background":          func(f *outdatedFixture) { f.live.Kind = "background" },
		"codex":               func(f *outdatedFixture) { f.live.Codex = true },
		"unsent text":         func(f *outdatedFixture) { f.prompt = "its prompt holds unsent text" },
		"selected":            func(f *outdatedFixture) { f.guard.Set(true, map[string]string{"s-worker": "it is selected in ccs"}) },
		"turned off":          func(f *outdatedFixture) { f.guard.Set(false, nil) },
		"teammates":           func(*outdatedFixture) { teammateProcs = func() map[string]int { return map[string]int{"s-worker": 1} } },
		"the version unknown": func(f *outdatedFixture) { f.installed = "" },
		"a question to answer": func(*outdatedFixture) {
			outdatedAsks = func(transcript.Conversation, string) string { return "its folder isn't trusted" }
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOutdatedFixture(t)
			set(f)
			if res := f.look(); f.restarts != 0 || res != (OutdatedResult{}) {
				t.Errorf("restarted %d times: %+v", f.restarts, res)
			}
		})
	}
}

func TestOutdatedWaitsForASessionStartingUnderIt(t *testing.T) {
	f := newOutdatedFixture(t)
	if err := sessions.WithParents(func(p *sessions.ParentsFile) bool {
		p.Parents["helper"] = sessions.ParentRec{Parent: "worker"}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	f.starting = []sessions.StartingTab{{Name: "helper"}}
	if f.look(); f.restarts != 0 {
		t.Error("restarted while helper was starting under it")
	}
	f.starting = nil
	if f.look(); f.restarts != 1 {
		t.Error("its children alone hold nothing")
	}
}

// What changes between the choice and the stop is seen.
func TestOutdatedChecksAgainBeforeTheStop(t *testing.T) {
	for name, change := range map[string]func(f *outdatedFixture){
		"a turn began":      func(f *outdatedFixture) { f.live.Stat.Status = "busy" },
		"text was typed":    func(f *outdatedFixture) { f.prompt = "its prompt holds unsent text" },
		"it was selected":   func(f *outdatedFixture) { f.guard.Set(true, map[string]string{"s-worker": "it is selected in ccs"}) },
		"another process":   func(f *outdatedFixture) { f.live.PID = 150 },
		"a new message":     func(f *outdatedFixture) { f.live.Stat.Since = time.Now() },
		"it was turned off": func(f *outdatedFixture) { f.guard.Set(false, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newOutdatedFixture(t)
			inner := outdatedRestart
			outdatedRestart = func(o sessions.RestartOpts) (string, error) { change(f); return inner(o) }
			if res := f.look(); f.restarts != 0 || res != (OutdatedResult{}) {
				t.Errorf("restarted %d times: %+v", f.restarts, res)
			}
			if st := loadOutdated(); st.Pending != nil || st.Failed != nil || len(st.Restarts) != 0 {
				t.Errorf("nothing recorded: %+v", st)
			}
		})
	}
}

func TestOutdatedStopsAfterAFailure(t *testing.T) {
	for name, c := range map[string]struct {
		restart func(f *outdatedFixture) error
		want    string
	}{
		"the resume failed": {func(f *outdatedFixture) error {
			f.live.PID = 0
			return errors.New("stopped worker, but couldn't resume it. Bring it back with: ccs launch --name worker --resume s-worker")
		}, "Bring it back with"},
		"never registered":     {func(f *outdatedFixture) error { f.live.PID = 0; return nil }, "answer what its tab asks"},
		"back on the old one":  {func(f *outdatedFixture) error { f.version[200] = "2.1.9"; f.comeBack(); return nil }, "came back on Claude Code 2.1.9"},
		"back, version unsaid": {func(f *outdatedFixture) error { f.version[200] = ""; f.comeBack(); return nil }, "version unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOutdatedFixture(t)
			start := f.live
			f.restart = func(sessions.RestartOpts) error { return c.restart(f) }
			if res := f.look(); !strings.Contains(res.Failed, c.want) || res.Stopped != "worker" {
				t.Fatalf("reported: %+v", res)
			}
			again := func() { // as if it were outdated and idle again, the gap long past
				f.live = start
				st := loadOutdated()
				st.Last = time.Time{}
				st.save()
			}
			again()
			if res := f.look(); f.restarts != 1 || res.Failed != "" || res.Stopped != "worker" {
				t.Errorf("no more restarts, said once: %d, %+v", f.restarts, res)
			}
			f.restart = func(sessions.RestartOpts) error { f.version[200] = f.installed; f.comeBack(); return nil }
			if name == "never registered" { // a newer Claude Code starts them again
				f.installed = "2.1.11"
			} else if err := ResetOutdated(); err != nil { // and so does ^T K
				t.Fatal(err)
			}
			if res := f.look(); f.restarts != 2 || res.Name != "worker" {
				t.Errorf("started again: %d, %+v", f.restarts, res)
			}
		})
	}
}

func TestOutdatedKeepsTheGap(t *testing.T) {
	f := newOutdatedFixture(t)
	outdatedState{Last: time.Now().Add(-OutdatedGap / 2), Restarts: map[string]carriedRestart{}}.save()
	if f.look(); f.restarts != 0 {
		t.Error("restarted within the gap")
	}
	lock := lockOutdated() // another ccs has the turn
	outdatedState{Restarts: map[string]carriedRestart{}}.save()
	if f.look(); f.restarts != 0 {
		t.Error("two ccs restarting at once")
	}
	lock.Close()
	if f.look(); f.restarts != 1 {
		t.Error("restarted once it's free")
	}
}

func TestOutdatedReportsARestartCutShort(t *testing.T) {
	f := newOutdatedFixture(t)
	st := loadOutdated()
	st.Pending = &outdatedPending{ID: "s-gone", Name: "gone", Cwd: "/code/app", Version: "2.1.10"}
	st.save()
	if res := f.look(); f.restarts != 0 || !strings.Contains(res.Failed, "--name gone --resume s-gone") {
		t.Errorf("says how to bring it back, and restarts nothing: %+v", res)
	}
}
