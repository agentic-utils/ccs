package mcp

import (
	"errors"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
)

func TestParentQueueFullPreservesAutomaticDelay(t *testing.T) {
	for _, test := range []struct {
		name   string
		err    error
		direct bool
	}{
		{"parent", &refusedReport{cause: errParentQueueFull, fingerprint: reportFingerprint("HANDOVER-MARK All done.")}, true},
		{"child", sessions.ErrCodexQueueFull, false},
		{"unconfirmed", sessions.ErrQueueUnconfirmed, false},
		{"timeout", proc.ErrTimedOut, false},
		{"plain text", errors.New("parent refused handover"), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			stubReap(t)
			start := time.Now().Add(-12 * time.Minute)
			a := reapAttempt{PID: 101, Parent: "garden", ParentID: receiptLead, At: start}
			if ok, err := a.reserve(receiptChild); err != nil || !ok {
				t.Fatal("initial", err)
			}
			if err := a.finishWatch(receiptChild, test.err, start.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			var delays reapDelays
			if err := state.ReadRecord(reapDelayPath(), &delays); err != nil {
				t.Fatal(err)
			}
			last := delays[receiptChild]
			next := a
			next.At = time.Now()
			if !last.holds(next) || last.refusedFor(next) != test.direct {
				t.Fatalf("bad delay %+v", last)
			}
			if ok, err := next.reserve(receiptChild); err != nil || ok {
				t.Fatal("unexpected automatic retry", err)
			}
			if !test.direct {
				return
			}
			for _, change := range []func(*reapAttempt){
				func(r *reapAttempt) { r.PID++ }, func(r *reapAttempt) { r.ParentID = "" }, func(r *reapAttempt) { r.Parent = "other" }, func(r *reapAttempt) { r.At = start },
			} {
				other := next
				change(&other)
				if last.refusedFor(other) {
					t.Fatal("refusal applied to another process, parent or earlier read")
				}
			}
			if ok, err := next.reserveAfter(receiptChild, last); err != nil || !ok {
				t.Fatal("direct reservation", err)
			}
			if ok, err := next.reserveAfter(receiptChild, last); err != nil || ok {
				t.Fatal("duplicate reservation", err)
			}
			if err := next.replace(receiptChild, last); err != nil {
				t.Fatal(err)
			}
			if ok, err := next.reserve(receiptChild); err != nil || ok {
				t.Fatal("lost retry delay after unsuccessful close", err)
			}
			next.At = last.At.Add(reapRetry)
			if ok, err := next.reserve(receiptChild); err != nil || !ok {
				t.Fatal("retry blocked past original deadline", err)
			}
		})
	}
}
