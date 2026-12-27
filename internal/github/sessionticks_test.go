package github

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// The session tick runs at once, then every interval on its own clock, and
// stops when told: it never waits for a PR pass.
func TestSessionTicksOwnClock(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var n atomic.Int32
	third := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		sessionTicks(ctx, 5*time.Millisecond, func() ReapProbe {
			if n.Add(1) == 3 {
				close(third)
			}
			return nil
		})
	}()
	select {
	case <-third:
	case <-time.After(5 * time.Second):
		t.Fatalf("ticks didn't repeat: %d", n.Load())
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ticks didn't stop when told")
	}
	stopped := n.Load()
	time.Sleep(20 * time.Millisecond)
	if n.Load() != stopped {
		t.Error("a tick ran after the stop")
	}

	// The first tick doesn't wait for the period; a period of 0 is no panic.
	ctx, cancel = context.WithCancel(context.Background())
	first := make(chan struct{})
	done = make(chan struct{})
	var once atomic.Bool
	go func() {
		defer close(done)
		sessionTicks(ctx, 0, func() ReapProbe {
			if once.CompareAndSwap(false, true) {
				close(first)
			}
			return nil
		})
	}()
	select {
	case <-first:
	case <-time.After(5 * time.Second):
		t.Fatal("the first tick waited")
	}
	cancel()
	<-done
}

func TestSessionLoopProbesBetweenRegularPasses(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	full := make(chan time.Time, 1)
	wake := make(chan time.Time, 1)
	scans, timers, probes := 0, 0, 0
	after := func() <-chan time.Time {
		timers++
		if timers > 3 {
			t.Fatal("timer kept running after the probe finished")
		}
		wake <- time.Time{}
		if timers == 3 {
			full <- time.Time{}
		}
		return wake
	}
	sessionLoop(ctx, full, after, func() ReapProbe {
		scans++
		switch scans {
		case 1:
			return func(context.Context) bool {
				probes++
				if probes == 1 {
					return true
				}
				full <- time.Time{}
				return false
			}
		case 2:
			return func(context.Context) bool { t.Fatal("concurrent wake was not coalesced"); return false }
		default:
			cancel()
			return nil
		}
	})
	if scans != 3 || timers != 3 || probes != 2 {
		t.Fatalf("scans %d timers %d probes %d", scans, timers, probes)
	}
}

func TestSessionLoopDoesNotProbeAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ran := false
	sessionLoop(ctx, nil, func() <-chan time.Time {
		cancel()
		wake := make(chan time.Time, 1)
		wake <- time.Time{}
		return wake
	}, func() ReapProbe {
		return func(context.Context) bool { ran = true; return false }
	})
	if ran {
		t.Fatal("probe after cancellation")
	}
}
