package mcp

import (
	"os"
	"testing"
	"time"
)

// stubHandoffFresh turns handoff waiting on for one test and clears any
// marker it leaves.
func stubHandoffFresh(t *testing.T, d time.Duration) {
	t.Helper()
	os.Remove(handoffPath())
	handoffFresh.Store(int64(d))
	t.Cleanup(func() {
		handoffFresh.Store(0)
		os.Remove(handoffPath())
	})
}

// restartGap is a holder that listened and handed off, as ccs does when it
// restarts into an update: no holder listens now.
func restartGap(t *testing.T) {
	t.Helper()
	a := tuiHolder(t, focusedNow(), time.Minute)
	a.Handoff("ccs restarting")
	if !handoffPending() {
		t.Fatal("a handoff leaves its marker")
	}
}

// A question asked between one holder handing off and the next listening
// (an update's restart) waits for the next and is held there, so ccs can
// answer it, rather than being left to its tab for good.
func TestQuestionAskedDuringARestartIsHeld(t *testing.T) {
	stubHandoffFresh(t, 30*time.Second)
	stubOwnFile(t, "waiting", time.Now())
	restartGap(t)
	out := runHook(t, askHook)
	time.Sleep(5 * hookRedial)
	select {
	case got := <-out:
		t.Fatalf("the hook gave up in the gap: %q", got)
	default:
	}
	b := tuiHolder(t, focusedNow(), time.Minute)
	if handoffPending() {
		t.Error("the next holder clears the marker")
	}
	answerBlue(t, b, out)
}

// With no handoff, no holder means the tab asks at once, as before.
func TestNoHolderNoHandoffLeavesItToTheTab(t *testing.T) {
	stubHandoffFresh(t, 30*time.Second)
	stubOwnFile(t, "waiting", time.Now())
	start := time.Now()
	if got := hookOutput(t, runHook(t, askHook)); got != "" || time.Since(start) > time.Second {
		t.Errorf("%q after %s", got, time.Since(start))
	}
}

// A handoff older than handoffFresh (a ccs that quit for good) isn't
// waited out.
func TestStaleHandoffIsntWaitedOut(t *testing.T) {
	stubHandoffFresh(t, 30*time.Second)
	stubOwnFile(t, "waiting", time.Now())
	restartGap(t)
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(handoffPath(), old, old); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if got := hookOutput(t, runHook(t, askHook)); got != "" || time.Since(start) > time.Second {
		t.Errorf("%q after %s", got, time.Since(start))
	}
}

// Answered in its tab while it waits for the next holder: the hook stops,
// printing nothing.
func TestTabAnswerInTheGapEndsTheHook(t *testing.T) {
	stubHandoffFresh(t, 30*time.Second)
	f := stubOwnFile(t, "waiting", time.Now())
	restartGap(t)
	out := runHook(t, askHook)
	time.Sleep(3 * hookRedial)
	f.set("busy", time.Now().UnixMilli())
	start := time.Now()
	if got := hookOutput(t, out); got != "" || time.Since(start) > time.Second {
		t.Errorf("%q after %s", got, time.Since(start))
	}
}

// The gap is bounded by the hook's own deadline too.
func TestGapWaitStopsAtTheDeadline(t *testing.T) {
	stubHandoffFresh(t, 30*time.Second)
	stubOwnFile(t, "waiting", time.Now())
	stubHookWait(t, 200*time.Millisecond)
	restartGap(t)
	if got := hookOutput(t, runHook(t, askHook)); got != "" {
		t.Errorf("the deadline prints nothing: %q", got)
	}
}
