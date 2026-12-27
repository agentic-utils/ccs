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

func waitInGap(t *testing.T, f *ownFile, out <-chan string) {
	t.Helper()
	// First the hook sees the wait, then it checks it again in the
	// restart gap. A fixed delay can expire before the hook even starts.
	for range 2 {
		select {
		case <-f.reads:
		case got := <-out:
			t.Fatalf("hook left the gap before the next holder or tab answer: %q", got)
		case <-time.After(5 * time.Second):
			t.Fatal("hook never checked the wait during handoff")
		}
	}
}

// A question asked between one holder handing off and the next listening
// (an update's restart) waits for the next and is held there, so ccs can
// answer it, rather than being left to its tab for good.
func TestQuestionAskedDuringARestartIsHeld(t *testing.T) {
	stubHandoffFresh(t, 30*time.Second)
	f := stubOwnFile(t, "waiting", time.Now())
	restartGap(t)
	out := runHook(t, askHook)
	waitInGap(t, f, out)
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
	waitInGap(t, f, out)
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

func TestPromptListenerChangesDuringMiss(t *testing.T) {
	for _, tc := range []struct {
		name     string
		readyAt  int
		answered bool
	}{
		{"initial probe", 1, false}, {"redial", 2, false}, {"answered during redial", 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubHandoffFresh(t, 30*time.Second)
			now := time.Now()
			f := stubOwnFile(t, "waiting", now)
			own := &ownWait{session: "s-1", start: now}
			own.observe()
			markHandoff()
			calls := 0
			_, held, miss := awaitPromptHolder(own, now.Add(time.Second), func() (*hookReply, bool, string) {
				calls++
				if calls == tc.readyAt {
					// A new listener starts after the socket lookup misses but
					// before the hook checks the marker left by the old holder.
					if err := os.Remove(handoffPath()); err != nil {
						t.Fatal(err)
					}
					if tc.answered {
						f.set("busy", now.UnixMilli())
					}
				}
				if calls <= tc.readyAt {
					return nil, false, CallNoHolder
				}
				return &hookReply{}, true, ""
			})
			if tc.answered {
				if held || calls != tc.readyAt || miss != CallOver {
					t.Fatalf("answered in tab: held=%t calls=%d result=%q", held, calls, miss)
				}
			} else if !held || calls != tc.readyAt+1 {
				t.Fatalf("listener missed: held=%t calls=%d result=%q", held, calls, miss)
			}
		})
	}
}

func TestPromptHandoverLastProbeIsBounded(t *testing.T) {
	for _, miss := range []string{CallNoHolder, CallUntrusted, CallNoAck} {
		t.Run(miss, func(t *testing.T) {
			stubHandoffFresh(t, 30*time.Second)
			now := time.Now()
			stubOwnFile(t, "waiting", now)
			own := &ownWait{session: "s-1", start: now}
			own.observe()
			markHandoff()
			calls := 0
			_, held, why := awaitPromptHolder(own, now.Add(time.Second), func() (*hookReply, bool, string) {
				calls++
				if calls == 1 {
					if err := os.Remove(handoffPath()); err != nil {
						t.Fatal(err)
					}
				}
				return nil, false, miss
			})
			want := 1
			if miss == CallNoHolder {
				want++
			}
			if calls != want || held || why != miss {
				t.Errorf("calls=%d want=%d held=%t result=%q", calls, want, held, why)
			}
		})
	}
}
