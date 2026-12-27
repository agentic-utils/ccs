package usage

import (
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// Reading is the real allowance of one account at one time, as Claude gave it.
type Reading struct {
	At      time.Time `json:"at"`
	Account string    `json:"account,omitempty"`
	Session Limit     `json:"session"` // the 5-hour limit
	Week    Limit     `json:"week"`
}

// Limit is how much of one limit is used, and when it starts again.
type Limit struct {
	Percent  float64   `json:"percent"`
	Resets   time.Time `json:"resets,omitzero"`
	Measured bool      `json:"measured,omitempty"`
}

// Known distinguishes an absent window from an observed zero. Older
// records had no flag, so a percentage or reset is the only evidence.
func (l Limit) Known() bool { return l.Measured || l.Percent != 0 || !l.Resets.IsZero() }

type readingsFile struct {
	Readings []Reading `json:"readings"`
}

func readingsPath() string { return filepath.Join(Dir(), "allowance.json") }

// readingEvery is how often a reading that says nothing new is kept.
const readingEvery = 30 * time.Minute

// NoteReading keeps a reading, for the pace the limits move at.
func NoteReading(r Reading) error {
	if err := os.MkdirAll(Dir(), 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(readingsPath()+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	var f readingsFile
	if err := state.ReadRecord(readingsPath(), &f); state.Unreadable(err) {
		return err
	}
	for i := len(f.Readings) - 1; i >= 0; i-- {
		was := f.Readings[i]
		if was.Account != r.Account {
			continue
		}
		if !r.At.After(was.At) || r.At.Sub(was.At) < readingEvery && was.Session.same(r.Session) && was.Week.same(r.Week) {
			return nil
		}
		break
	}
	f.Readings = append(f.Readings, r)
	f.Readings = slices.DeleteFunc(f.Readings, func(x Reading) bool { return r.At.Sub(x.At) > Keep })
	return state.SaveRecord(readingsPath(), f)
}

// same: nothing moved. Claude gives a reset time to the microsecond, which
// differs a little from one answer to the next.
func (l Limit) same(o Limit) bool {
	return l.Known() == o.Known() && l.Percent == o.Percent && l.Resets.Sub(o.Resets).Abs() < time.Minute
}

// Readings is what was kept for account, oldest first.
func Readings(account string) []Reading {
	var f readingsFile
	_ = state.ReadRecord(readingsPath(), &f)
	return slices.DeleteFunc(f.Readings, func(r Reading) bool { return r.Account != account })
}
