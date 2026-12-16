package github

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"
)

// ccs watch stops on SIGTERM, SIGINT or SIGHUP within stopGrace: the signal
// cancels one context, and every wait, sleep, back-off and gh call in the
// package honours it. gh calls go through RunGH, which can't take a context
// without changing every test's stub, so the context they honour is the
// package's (ghContext), set by runWatch for as long as it runs.

// ErrStopped is a gh call not made, or cut short, because ccs watch is
// stopping.
var ErrStopped = errors.New("ccs watch is stopping")

type ctxBox struct{ ctx context.Context }

var ghCtx atomic.Pointer[ctxBox]

// ghContext is the context gh calls honour: ccs watch's stop while it runs,
// else one that never ends.
func ghContext() context.Context {
	if b := ghCtx.Load(); b != nil {
		return b.ctx
	}
	return context.Background()
}

// setGHContext makes ctx the one gh calls honour, until restore.
func setGHContext(ctx context.Context) (restore func()) {
	prev := ghCtx.Swap(&ctxBox{ctx})
	return func() { ghCtx.Store(prev) }
}

// ghStopped says gh calls are no longer to be made.
func ghStopped() bool { return ghContext().Err() != nil }

// stopGrace bounds what ccs watch waits for once told to stop: a session
// tick still running, and deleting the stream subscriptions (what isn't
// deleted by then is recorded for the next run).
const stopGrace = 2 * time.Second

// watchStopContext is the context a signal cancels; tests replace it.
var watchStopContext = func() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
}

// waitBy waits for done until by, and says whether it closed.
func waitBy(done <-chan struct{}, by time.Time) bool {
	t := time.NewTimer(time.Until(by))
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-t.C:
		return false
	}
}

// sleepCtx sleeps d, or until ctx ends; it says whether the sleep was whole.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
