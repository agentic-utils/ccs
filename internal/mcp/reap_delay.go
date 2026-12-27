package mcp

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// An upgrade can stop the watcher between queueing a notice and seeing
// the receipt. A saved attempt can defer a close, never authorise one.
var reapDelayPath = func() string { return filepath.Join(filepath.Dir(state.SettingsPath), "reap-delays.json") }

type reapAttempt struct {
	PID           int       `json:"pid"`
	Parent        string    `json:"parent"`
	ParentID      string    `json:"parent_id,omitempty"`
	At            time.Time `json:"at"`
	RefusedReport string    `json:"refused_report,omitempty"` // fingerprint, never report text
}

type reapDelays map[string]reapAttempt

func (c reapContext) attempt(r TriageRow) reapAttempt {
	return reapAttempt{PID: r.PID, Parent: r.Parent, ParentID: c.parentIDs[r.Parent], At: c.now}
}

func (a reapAttempt) holds(next reapAttempt) bool {
	if a.At.IsZero() || next.At.Sub(a.At) >= reapRetry || a.At.Sub(next.At) > reapRetry {
		return false
	}
	if a.PID != 0 && next.PID != 0 && a.PID != next.PID {
		return false
	}
	if a.ParentID != "" && next.ParentID != "" {
		return a.ParentID == next.ParentID
	}
	return a.Parent == next.Parent
}

func (c reapContext) codexHandover(r TriageRow) bool {
	_, parentIsCodex := c.busyCodex[r.Parent]
	return parentIsCodex || r.Kind == transcript.KindCodex
}

func (c reapContext) handoverDelay(r TriageRow) string {
	if !c.codexHandover(r) {
		return ""
	}
	if c.delayErr != nil {
		return "could not read previous handover attempts"
	}
	last := c.delays[r.Session]
	if !last.holds(c.attempt(r)) {
		return ""
	}
	return fmt.Sprintf("a handover was already attempted, retry after %s", last.At.Add(reapRetry).Local().Format("15:04"))
}

// A refused report was never queued. The watcher still backs off, but
// the very same Codex parent may read the idle child's final turn itself.
func (a reapAttempt) refusedFor(next reapAttempt) bool {
	return a.RefusedReport != "" && a.PID > 0 && a.PID == next.PID &&
		a.ParentID != "" && a.ParentID == next.ParentID && a.Parent == next.Parent &&
		!next.At.Before(a.At) && a.holds(next)
}

func (a reapAttempt) sameAttempt(b reapAttempt) bool {
	return a.At.Equal(b.At) && a.PID == b.PID && a.Parent == b.Parent && a.ParentID == b.ParentID
}

// reserve saves the attempt before either agent can receive a notice.
// Recheck under the file lock even though the scan already read the file.
func (a reapAttempt) reserve(id string) (bool, error) {
	return a.reserveAfter(id, reapAttempt{})
}

// A direct acknowledgement can replace just the refusal seen at read.
// Replacing it with an ordinary reservation excludes every other closer.
func (a reapAttempt) reserveAfter(id string, refused reapAttempt) (bool, error) {
	var delays reapDelays
	ok := false
	err := state.UpdateRecord(reapDelayPath(), &delays, func() bool {
		last := delays[id]
		if !refused.At.IsZero() {
			if !refused.sameAttempt(last) || refused.RefusedReport != last.RefusedReport || !last.refusedFor(a) {
				return false
			}
		} else if last.holds(a) {
			return false
		}
		if delays == nil {
			delays = make(reapDelays)
		}
		for k, d := range delays {
			if a.At.Sub(d.At) >= reapRetry || d.At.Sub(a.At) > reapRetry {
				delete(delays, k)
			}
		}
		delays[id] = a
		ok = true
		return true
	})
	return ok && err == nil, err
}

func (a reapAttempt) finish(id string, failed bool, now time.Time) error {
	next := reapAttempt{}
	if failed {
		next = a
		next.At = now
	}
	return a.replace(id, next)
}

func (a reapAttempt) replace(id string, next reapAttempt) error {
	var delays reapDelays
	return state.UpdateRecord(reapDelayPath(), &delays, func() bool {
		current, ok := delays[id]
		if !ok || !current.sameAttempt(a) {
			return false
		}
		if !next.At.IsZero() {
			delays[id] = next
		} else {
			delete(delays, id)
		}
		return true
	})
}
