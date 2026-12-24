package github

import (
	"os"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

const (
	carryThread = "slack:C0AAAAAAA/1700000000.000100"
	oldStart    = "Tue Nov  3 08:00:00 2026"
	newStart    = "Tue Nov  3 09:00:00 2026"
)

// carryEnv is claimEnv with a session, worker, that owns claimA and a
// Slack thread in its process 501.
func carryEnv(t *testing.T) map[int]PRClaim {
	t.Helper()
	live := claimEnv(t)
	oldCodex, oldAgy := sessions.LiveCodexSessions, sessions.LiveAgySessions
	t.Cleanup(func() { sessions.LiveCodexSessions, sessions.LiveAgySessions = oldCodex, oldAgy })
	sessions.LiveCodexSessions = func() map[string]sessions.LiveSession { return nil }
	sessions.LiveAgySessions = func() map[string]sessions.LiveSession { return nil }
	worker := PRClaim{Session: "s-worker", Name: "worker", PID: 501, ProcStart: oldStart}
	live[501] = worker
	worker.ClaimedAt, worker.Notify = time.Now().Add(-time.Hour).UTC(), true
	WithClaims(func(c *ClaimsFile) bool {
		c.Claims[claimA] = []PRClaim{worker}
		c.Threads = map[string][]PRClaim{carryThread: {worker}}
		return true
	})
	return live
}

// resumeWorker is the restart's stop and resume: worker in a new process.
func resumeWorker(live map[int]PRClaim) {
	delete(live, 501)
	live[502] = PRClaim{Session: "s-worker", Name: "worker", PID: 502, ProcStart: newStart}
}

func TestARestartCarriesPRAndThreadClaims(t *testing.T) {
	live := carryEnv(t)
	if sessions.HoldClaims == nil || sessions.CarryClaims == nil || sessions.DropHeldClaims == nil {
		t.Fatal("the github package sets the restart's hooks")
	}
	if err := sessions.HoldClaims("s-worker", 501); err != nil {
		t.Fatal(err)
	}
	if err := CarryClaims(); err != nil { // a watch pass before the stop
		t.Fatal(err)
	}
	if len(loadHeldClaims()) != 1 {
		t.Fatal("held until another process has the session")
	}
	delete(live, 501)
	if _, err := Claims(true); err != nil { // someone lists the claims while it's stopped: its thread claim is pruned
		t.Fatal(err)
	}
	if len(LoadClaims().Threads) != 0 {
		t.Fatal("the stopped session's thread claim should have been pruned")
	}
	resumeWorker(live)
	if err := sessions.CarryClaims(); err != nil {
		t.Fatal(err)
	}
	c := LoadClaims()
	for what, cs := range map[string][]PRClaim{"PR": c.Claims[claimA], "thread": c.Threads[carryThread]} {
		if len(cs) != 1 || cs[0].PID != 502 || cs[0].ProcStart != newStart || !cs[0].Notify || time.Since(cs[0].ClaimedAt) < 50*time.Minute {
			t.Errorf("%s: worker's in its new process, as it was made: %+v", what, cs)
		}
	}
	if _, err := os.Stat(heldClaimsPath()); !os.IsNotExist(err) {
		t.Errorf("nothing left held: %v", err)
	}
}

func TestARestartNeverTakesAClaimMadeMeanwhile(t *testing.T) {
	live := carryEnv(t)
	HoldClaims("s-worker", 501)
	resumeWorker(live)
	other := PRClaim{Session: "s-other", Name: "other", PID: 601, ProcStart: newStart, ClaimedAt: time.Now()}
	live[601] = other
	WithClaims(func(c *ClaimsFile) bool { c.Claims[claimA] = []PRClaim{other}; return true })
	if err := CarryClaims(); err != nil {
		t.Fatal(err)
	}
	c := LoadClaims()
	if cs := c.Claims[claimA]; len(cs) != 1 || cs[0].Session != "s-other" {
		t.Errorf("the PR stays with the session that claimed it: %+v", cs)
	}
	if cs := c.Threads[carryThread]; len(cs) != 1 || cs[0].PID != 502 {
		t.Errorf("the thread nobody took comes back: %+v", cs)
	}
}

func TestHeldClaimsGoToTheSameSessionOnly(t *testing.T) {
	live := carryEnv(t)
	HoldClaims("s-worker", 501)
	delete(live, 501)
	live[502] = PRClaim{Session: "s-new", Name: "worker", PID: 502, ProcStart: newStart} // its name, another conversation
	if err := CarryClaims(); err != nil {
		t.Fatal(err)
	}
	if cs := LoadClaims().Claims[claimA]; len(cs) != 1 || cs[0].PID != 501 {
		t.Errorf("not given to a session of the same name: %+v", cs)
	}
	if !heldPRs(time.Now())[claimA] || heldPRs(time.Now().Add(heldClaimsGuard + time.Minute))[claimA] {
		t.Error("ccs watch leaves the PR alone for heldClaimsGuard")
	}

	// Past heldClaimsKeep they're forgotten.
	held := loadHeldClaims()
	h := held["s-worker"]
	h.At = time.Now().Add(-heldClaimsKeep - time.Minute)
	held["s-worker"] = h
	saveHeldClaims(held)
	CarryClaims()
	if len(loadHeldClaims()) != 0 {
		t.Error("held claims expire")
	}
}

func TestHoldClaimsKeepsOnlyThatProcesss(t *testing.T) {
	carryEnv(t)
	if err := HoldClaims("s-worker", 999); err != nil || len(loadHeldClaims()) != 0 {
		t.Errorf("a claim an earlier process left isn't its: %v, %v", loadHeldClaims(), err)
	}
	HoldClaims("s-worker", 501)
	dropHeldClaims("s-worker")
	if len(loadHeldClaims()) != 0 {
		t.Error("a session that couldn't be stopped has nothing held")
	}
}

func TestARestartedSessionKeepsItsPRFromTheOpener(t *testing.T) {
	live := carryEnv(t)
	live[701] = PRClaim{Session: "s-opener", Name: "opener", PID: 701, ProcStart: oldStart}
	st := &PRWatchState{PRs: map[string]*WatchedPR{claimA: {State: "open", OpenedBy: &PRActor{Session: "s-opener", Name: "opener"}}}}
	HoldClaims("s-worker", 501)
	delete(live, 501)
	if evs := claimOpeners(st, time.Now()); len(evs) != 0 {
		t.Errorf("not claimed for its opener while its owner restarts: %+v", evs)
	}
	resumeWorker(live)
	claimOpeners(st, time.Now()) // the next pass, for a resume that waited at a question
	if cs := LoadClaims().Claims[claimA]; len(cs) != 1 || cs[0].PID != 502 {
		t.Errorf("worker owns it again: %+v", cs)
	}
}

func TestARestartCarriesACodexClaim(t *testing.T) {
	carryEnv(t)
	x := PRClaim{Session: "th-1", Thread: "th-1", Kind: transcript.KindCodex, Name: "rover"}
	WithClaims(func(c *ClaimsFile) bool { c.Claims[claimB] = []PRClaim{x}; return true })
	pid := 801
	sessions.LiveCodexSessions = func() map[string]sessions.LiveSession {
		return map[string]sessions.LiveSession{"th-1": {PID: pid, Codex: true}}
	}
	HoldClaims("th-1", 801)
	CarryClaims()
	if len(loadHeldClaims()) != 1 {
		t.Fatal("still the old process: held")
	}
	WithClaims(func(c *ClaimsFile) bool { delete(c.Claims, claimB); return true }) // pruned while it was down
	pid = 802
	CarryClaims()
	if cs := LoadClaims().Claims[claimB]; len(cs) != 1 || cs[0].Thread != "th-1" {
		t.Errorf("the thread owns its PR again: %+v", cs)
	}
}
