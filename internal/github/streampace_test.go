package github

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// testStreamer is a Streamer with no subscriptions, fed by markDirty.
func testStreamer() *Streamer {
	ctx, cancel := context.WithCancel(context.Background())
	return &Streamer{subs: map[string]*streamSub{}, bench: map[string]time.Time{}, dirty: map[string]time.Time{}, parts: map[string]readParts{}, wake: make(chan struct{}, 1), ctx: ctx, stop: cancel}
}

// paceWorld is a watch with one open PR and a full pass's state, its gh
// calls counted, and the stream pass pacing shortened for a test.
func paceWorld(t *testing.T) (pr string, calls *atomic.Int64, backedOff *atomic.Bool, pace *streamPace) {
	t.Helper()
	g := watchWorld(t)
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean", updatedAt: "2026-12-01T08:00:00Z"}
	pending(a)
	g.prs = []*fakePR{a}
	passEvents(t, time.Now())
	calls = new(atomic.Int64)
	run := RunGH
	RunGH = func(args ...string) ([]byte, error) { calls.Add(1); return run(args...) }
	t.Cleanup(func() { RunGH = run })
	backedOff = new(atomic.Bool)
	pace = &streamPace{debounce: 5 * time.Millisecond, gap: 100 * time.Millisecond, recheck: 20 * time.Millisecond, limited: func(now time.Time) (time.Time, bool) {
		if backedOff.Load() {
			return now.Add(time.Hour), true
		}
		return time.Time{}, false
	}}
	return a.url(), calls, backedOff, pace
}

// flood marks pr dirty every 2ms, as a busy stream would, until stop.
func flood(st *Streamer, pr string, stop <-chan struct{}) *sync.WaitGroup {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		parts := eventParts("com.github.pull_request.check_suite.status.changed.v1")
		tick := time.NewTicker(2 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				st.markDirty(pr, time.Now(), parts)
			}
		}
	}()
	return &wg
}

// A flood of stream events starts no pass while core is backed off, and
// at most one a gap once it isn't, each reading the PR once: passes and
// gh calls stay bounded however many events come.
func TestStreamEventsArePacedAndWaitOutABackoff(t *testing.T) {
	pr, calls, backedOff, pace := paceWorld(t)
	st := testStreamer()
	var passes, perPassMax atomic.Int64
	var readPR atomic.Bool
	quick := func(prs []string, parts map[string]readParts, first time.Time) {
		before := calls.Load()
		if err := watchPass("me", "o", time.Now(), passOpts{streams: st, quick: prs, parts: parts}); err != nil {
			t.Errorf("quick pass: %v", err)
		}
		passes.Add(1)
		for _, p := range prs {
			if p == pr {
				readPR.Store(true)
			}
		}
		if n := calls.Load() - before; n > perPassMax.Load() {
			perPassMax.Store(n)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool)
	go func() { done <- waitStreams(ctx, st, time.Hour, pace, quick) }()

	backedOff.Store(true)
	stop := make(chan struct{})
	wg := flood(st, pr, stop)
	time.Sleep(400 * time.Millisecond)
	if n, c := passes.Load(), calls.Load(); n != 0 || c != 0 {
		t.Errorf("while core is backed off, no pass and no gh call: %d passes, %d calls", n, c)
	}

	backedOff.Store(false) // read again within pace.recheck
	start := time.Now()
	time.Sleep(600 * time.Millisecond)
	close(stop)
	wg.Wait()
	elapsed := time.Since(start)
	cancel()
	if <-done {
		t.Error("waitStreams says stopped, not the interval")
	}

	n := passes.Load()
	most := int64(elapsed/pace.gap) + 2 // one at once, one a gap, one starting as the flood stops
	if n > most {
		t.Errorf("at most one stream pass a gap: %d passes in %s, want at most %d", n, elapsed, most)
	}
	if !readPR.Load() {
		t.Error("the PR that changed is read once the backoff ends")
	}
	if c := calls.Load(); c > n*perPassMax.Load() {
		t.Errorf("gh calls only from the passes: %d calls, %d passes of at most %d", c, n, perPassMax.Load())
	}
}

// A hold for a backoff re-reads it every recheck, not only at its end, since
// another ccs may clear it; the gap counts from the last stream pass.
func TestStreamPaceRechecksABackoff(t *testing.T) {
	now := time.Now()
	p := newStreamPace()
	p.limited = func(time.Time) (time.Time, bool) { return now.Add(time.Hour), true }
	if d, why := p.wait(now); d != streamLimitRecheck || why == "" {
		t.Errorf("backed off: wait %s (%q), want %s with a reason", d, why, streamLimitRecheck)
	}
	p.limited = func(time.Time) (time.Time, bool) { return time.Time{}, false }
	if d, _ := p.wait(now); d != 0 {
		t.Errorf("no backoff, no stream pass yet: wait %s", d)
	}
	p.lastQuick = now.Add(-5 * time.Second)
	if d, _ := p.wait(now); d != streamQuickGap-5*time.Second {
		t.Errorf("the gap counts from the last stream pass: wait %s", d)
	}
}

// PRs left dirty when a full pass came (held for a backoff) are read by
// the next wait without a new event.
func TestStreamDirtyLeftOverIsRead(t *testing.T) {
	pr, _, _, pace := paceWorld(t)
	st := testStreamer()
	st.markDirty(pr, time.Now(), partAll)
	<-st.Wake() // the wake went to the wait before the full pass
	got := make(chan []string, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		waitStreams(ctx, st, time.Hour, pace, func(prs []string, _ map[string]readParts, _ time.Time) {
			select {
			case got <- prs:
			default:
			}
		})
	}()
	select {
	case prs := <-got:
		if len(prs) != 1 || prs[0] != pr {
			t.Errorf("read %v, want %s", prs, pr)
		}
	case <-time.After(5 * time.Second):
		t.Error("a PR left dirty is never read")
	}
	cancel()
	<-done
}

// A stream pass becomes a catch-up pass only when no full pass has started
// for gapAfter by the wall clock (the watcher slept), never because full
// passes keep failing, and then once.
func TestStreamPassCatchesUpOnlyAfterASleep(t *testing.T) {
	now := time.Now().Round(0)
	gap := CatchUpAfter(3 * time.Minute)
	p := &streamPace{fullAt: now}
	if got := p.catchUpGap(now.Add(time.Minute), gap); got != 0 {
		t.Errorf("a full pass started a minute ago: %s, want 0", got)
	}
	if got := p.catchUpGap(now.Add(gap+time.Minute), gap); got != gap {
		t.Errorf("no full pass started for longer than %s: %s, want it to catch up", gap, got)
	}
	if got := p.catchUpGap(now.Add(gap+time.Minute+time.Second), gap); got != 0 {
		t.Errorf("the catch-up just made counts as a full pass: %s, want 0", got)
	}
}
