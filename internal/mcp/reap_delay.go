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
	PID      int       `json:"pid"`
	Parent   string    `json:"parent"`
	ParentID string    `json:"parent_id,omitempty"`
	At       time.Time `json:"at"`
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

// reserve saves the attempt before either agent can receive a notice.
// Recheck under the file lock even though the scan already read the file.
func (a reapAttempt) reserve(id string) (bool, error) {
	var delays reapDelays
	ok := false
	err := state.UpdateRecord(reapDelayPath(), &delays, func() bool {
		if delays[id].holds(a) {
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
	var delays reapDelays
	return state.UpdateRecord(reapDelayPath(), &delays, func() bool {
		current, ok := delays[id]
		if !ok || !current.At.Equal(a.At) || current.PID != a.PID || current.Parent != a.Parent || current.ParentID != a.ParentID {
			return false
		}
		if failed {
			current.At = now
			delays[id] = current
		} else {
			delete(delays, id)
		}
		return true
	})
}
