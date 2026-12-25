package github

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
)

// network is a stubbed way to GitHub: down fails every gh call as a lost
// connection does, and Reachable with it.
type network struct {
	down   atomic.Bool
	calls  atomic.Int64 // gh calls made
	checks atomic.Int64 // Reachable calls
}

// offlineWorld puts n between ccs and run, with its own settings folder and
// activity log; logged reads the log.
func offlineWorld(t *testing.T, run func(args ...string) ([]byte, error)) (n *network, logged func() string) {
	t.Helper()
	n = &network{}
	dir := t.TempDir()
	oldRun, oldReach, oldSettings, oldLog, oldEvery := RunGH, Reachable, state.SettingsPath, state.ActivityLogPath, offlineRecheck
	t.Cleanup(func() {
		RunGH, Reachable, state.SettingsPath, state.ActivityLogPath, offlineRecheck = oldRun, oldReach, oldSettings, oldLog, oldEvery
	})
	state.SettingsPath, state.ActivityLogPath = filepath.Join(dir, "settings.json"), filepath.Join(dir, "activity.log")
	RunGH = func(args ...string) ([]byte, error) {
		n.calls.Add(1)
		if n.down.Load() {
			return nil, errors.New("exit status 1: error connecting to api.github.com")
		}
		return run(args...)
	}
	Reachable = func() bool { n.checks.Add(1); return !n.down.Load() }
	return n, func() string { b, _ := os.ReadFile(state.ActivityLogPath); return string(b) }
}

func answers(...string) ([]byte, error) { return []byte("{}"), nil }

func TestTransportFailed(t *testing.T) {
	for _, s := range []string{
		"exit status 1: error connecting to api.github.com\ncheck your internet connection or https://githubstatus.com",
		`exit status 1: Get "https://api.github.com/x": net/http: TLS handshake timeout`,
		`exit status 1: Get "https://api.github.com/x": dial tcp: lookup api.github.com: no such host`,
		`exit status 1: Post "https://api.github.com/graphql": EOF`,
	} {
		if !transportFailed(nil, errors.New(s)) {
			t.Errorf("a failed connection: %s", s)
		}
	}
	if !transportFailed(nil, fmt.Errorf("gh api x: %w", proc.ErrTimedOut)) {
		t.Error("a call past its deadline got no answer")
	}
	for _, s := range []string{"exit status 1: gh: Not Found (HTTP 404)", "exit status 1: gh: unexpected EOF upstream (HTTP 502)", "exit status 4: gh auth login"} {
		if transportFailed(nil, errors.New(s)) {
			t.Errorf("an answer, or not the network: %s", s)
		}
	}
	if transportFailed([]byte("HTTP/2.0 304 Not Modified\r\n\r\n"), errors.New("exit status 1")) || transportFailed(nil, nil) || transportFailed(nil, ErrStopped) {
		t.Error("a 304, a success and a stop aren't failed connections")
	}
}

func TestIsRead(t *testing.T) {
	for want, calls := range map[bool][][]string{
		true:  {{"search", "prs"}, {"api", "repos/o/r/pulls/1", "-i"}, {"api", "graphql", "-f", "query=query{viewer{login}}"}},
		false: {{"api", "event-subscriptions", "-X", "POST"}, {"api", "x", "--method=DELETE"}, {"api", "graphql", "-f", "query=mutation{x}"}, {"pr", "merge", "1"}},
	} {
		for _, args := range calls {
			if isRead(args) != want {
				t.Errorf("isRead(%v) = %v", args, !want)
			}
		}
	}
}

// A read whose connection failed while GitHub answers (the Mac slept through
// it) is made once more; a write never is, since it may have landed.
func TestReadIsRetriedOnceWhenGitHubAnswers(t *testing.T) {
	fails := 1
	n, logged := offlineWorld(t, func(...string) ([]byte, error) {
		if fails > 0 {
			fails--
			return nil, fmt.Errorf("gh: %w", proc.ErrTimedOut)
		}
		return []byte("{}"), nil
	})
	if out, err := ghCall("api", "repos/o/r/pulls/1"); err != nil || string(out) != "{}" || n.calls.Load() != 2 {
		t.Errorf("read again: %q %v, %d calls", out, err, n.calls.Load())
	}
	fails, _ = 5, n.calls.Swap(0)
	if _, err := ghCall("api", "repos/o/r/pulls/1"); !errors.Is(err, proc.ErrTimedOut) || errors.Is(err, ErrUnreachable) || n.calls.Load() != 2 {
		t.Errorf("only once more: %v, %d calls", err, n.calls.Load())
	}
	fails, _ = 1, n.calls.Swap(0)
	if _, err := ghCall("api", "repos/o/r/issues/1/comments", "-X", "POST"); err == nil || n.calls.Load() != 1 {
		t.Errorf("a write isn't repeated: %v, %d calls", err, n.calls.Load())
	}
	if loadOutage() != nil || logged() != "" {
		t.Errorf("no outage: %q", logged())
	}
}

// Once GitHub is out of reach no further call is made until it answers, and
// the whole outage is one line.
func TestOutageFailsFastAndIsOneLine(t *testing.T) {
	n, logged := offlineWorld(t, answers)
	n.down.Store(true)
	for i := range 20 {
		if _, err := ghCall("api", fmt.Sprintf("repos/o/r/pulls/%d", i)); !errors.Is(err, ErrUnreachable) {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if n.calls.Load() != 1 || n.checks.Load() != 1 {
		t.Errorf("one call and one check for all 20: %d calls, %d checks", n.calls.Load(), n.checks.Load())
	}
	noteMissed([]string{"a", "b"}, 1)
	noteMissed([]string{"b", "c"}, 1)
	if logged() != "" {
		t.Errorf("nothing is logged during it: %q", logged())
	}

	n.down.Store(false)
	withOutage(func(o *ghOutage) *ghOutage {
		o.Since, o.Checked = o.Since.Add(-time.Hour), o.Checked.Add(-offlineRecheck)
		return o
	})
	if _, err := ghCall("api", "repos/o/r/pulls/1"); err != nil {
		t.Errorf("back: %v", err)
	}
	endOutage() // another process finding the same: nothing more to say
	got := logged()
	if strings.Count(got, "\n") != 1 || !strings.Contains(got, "couldn't be reached for 1h0m") || !strings.Contains(got, "3 PR(s) not read, 2 ccs watch pass(es) cut short") {
		t.Errorf("one line for the outage: %q", got)
	}
}

// A check that is wrong can't keep ccs off GitHub: a real call goes ahead
// every offlineTrial, and its answer ends the outage.
func TestOutageLetsARealCallTry(t *testing.T) {
	n, _ := offlineWorld(t, answers)
	Reachable = func() bool { return false }
	n.down.Store(true)
	ghCall("api", "x")
	n.down.Store(false)
	if _, err := ghCall("api", "x"); !errors.Is(err, ErrUnreachable) {
		t.Errorf("not due yet: %v", err)
	}
	withOutage(func(o *ghOutage) *ghOutage { o.Tried = o.Tried.Add(-offlineTrial); return o })
	if !waitReachable(t.Context()) {
		t.Error("the watcher goes on to make the call that is due")
	}
	if _, err := ghCall("api", "x"); err != nil || loadOutage() != nil {
		t.Errorf("the call let through ends it: %v %+v", err, loadOutage())
	}
}

func TestWaitReachable(t *testing.T) {
	n, _ := offlineWorld(t, answers)
	if !waitReachable(t.Context()) {
		t.Error("no outage: nothing to wait for")
	}
	offlineRecheck = time.Millisecond
	n.down.Store(true)
	ghCall("api", "x")
	time.AfterFunc(20*time.Millisecond, func() { n.down.Store(false) })
	if !waitReachable(t.Context()) || loadOutage() != nil {
		t.Error("returns once GitHub answers")
	}
	n.down.Store(true)
	ghCall("api", "x")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if waitReachable(ctx) {
		t.Error("told to stop")
	}
}

// A pass that meets an outage writes nothing, so the pass once GitHub is
// back reports what happened meanwhile, and no PR gets a line of its own.
func TestPassCutShortByAnOutageLosesNothing(t *testing.T) {
	g := watchWorld(t)
	n, logged := offlineWorld(t, g.run)
	now := time.Now()
	for i := range 6 {
		p := &fakePR{repo: "o/a", number: i + 1, state: "open", head: "h", mergeable: "clean"}
		pending(p)
		g.prs = append(g.prs, p)
	}
	passEvents(t, now)
	before, _ := os.ReadFile(PRWatchStatePath())
	for _, p := range g.prs {
		p.runs = [][3]string{{"test", "completed", "failure"}}
	}

	// The searches answer, then the network goes.
	online := RunGH
	RunGH = func(args ...string) ([]byte, error) {
		if args[0] != "search" {
			n.down.Store(true)
		}
		return online(args...)
	}
	n.calls.Store(0)
	if err := WatchPass("me", "o", now.Add(time.Minute)); !errors.Is(err, ErrUnreachable) {
		t.Fatalf("the pass says why it stopped: %v", err)
	}
	if after, _ := os.ReadFile(PRWatchStatePath()); string(after) != string(before) {
		t.Error("the state stays the last whole pass's")
	}
	if c := n.calls.Load(); c > 2+prWatchParallel {
		t.Errorf("%d calls: only those already under way are made", c)
	}
	if got := logged(); strings.Contains(got, "skipped this pass") {
		t.Errorf("a line per PR: %q", got)
	}

	RunGH = online
	n.down.Store(false)
	endOutage()
	if got := passEvents(t, now.Add(2*time.Minute)); len(got) != 6 || !strings.HasPrefix(got[0], "checks_failing") {
		t.Errorf("every change is told once it's back: %v", got)
	}
	if !strings.Contains(logged(), "PR(s) not read") {
		t.Errorf("the outage says what it cost: %q", logged())
	}
}
