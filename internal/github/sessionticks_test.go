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
		sessionTicks(ctx, 5*time.Millisecond, func() {
			if n.Add(1) == 3 {
				close(third)
			}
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
		sessionTicks(ctx, 0, func() {
			if once.CompareAndSwap(false, true) {
				close(first)
			}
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
