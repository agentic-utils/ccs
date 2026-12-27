package sessions

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Direct messages from the user don't go through the agent inbox. A queue
// acknowledgement means accepted for delivery, so an idle worker may still
// have work coming. Share only fingerprints between the sender and watch.
type codexInputHold struct {
	Key     string
	Thread  string
	At      time.Time
	Digest  []byte
	Sending bool
	Arrived time.Time `json:",omitzero"`
	Other   time.Time `json:",omitzero"` // the paired record can survive alone
}

const holdLife = 7 * 24 * time.Hour // same horizon as the agent inbox

func inputHoldsPath() string {
	return filepath.Join(filepath.Dir(state.SettingsPath), "codex-inputs.json")
}

func inputHolds() ([]codexInputHold, error) {
	path := inputHoldsPath()
	var saved []codexInputHold
	if err := state.ReadRecord(path, &saved); err != nil {
		return nil, err
	}
	if saved == nil {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			return nil, errors.New("empty Codex inputs record")
		}
	}
	for _, h := range saved {
		if h.Key == "" || h.Thread == "" || h.At.IsZero() || len(h.Digest) != sha256.Size ||
			(!h.Arrived.IsZero() && h.Arrived.Before(h.At.Truncate(time.Millisecond))) || h.Arrived.IsZero() && !h.Other.IsZero() {
			return nil, errors.New("incomplete Codex inputs record")
		}
	}
	return trimInputHolds(saved), nil
}

// While identical sends overlap, keep their claimed receipts even if the
// original send ages out. Otherwise a replay could confirm another send.
func trimInputHolds(saved []codexInputHold) []codexInputHold {
	cutoff := time.Now().Add(-holdLife)
	if !slices.ContainsFunc(saved, func(h codexInputHold) bool { return !h.Arrived.IsZero() }) {
		return slices.DeleteFunc(saved, func(h codexInputHold) bool { return !h.At.After(cutoff) })
	}
	type identity struct {
		thread string
		digest [sha256.Size]byte
	}
	key := func(h codexInputHold) identity { return identity{h.Thread, [sha256.Size]byte(h.Digest)} }
	// Only an arrival at or after the earliest remaining send can be
	// reused. Match Codex's millisecond precision, including ties.
	earliest := make(map[identity]time.Time)
	for _, h := range saved {
		if h.Arrived.IsZero() && h.At.After(cutoff) {
			id, at := key(h), h.At.Truncate(time.Millisecond)
			if first, ok := earliest[id]; !ok || at.Before(first) {
				earliest[id] = at
			}
		}
	}
	return slices.DeleteFunc(saved, func(h codexInputHold) bool {
		if h.Arrived.IsZero() {
			return !h.At.After(cutoff)
		}
		first, ok := earliest[key(h)]
		return !ok || h.Arrived.Before(first) && h.Other.Before(first)
	})
}

// Serialise only the record update. Never wait on a queue or parse the
// rollout while holding the lock. A damaged record must stay intact.
func changeInputHolds(change func([]codexInputHold) ([]codexInputHold, error)) error {
	path := inputHoldsPath()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := state.LockRecord(lock); err != nil {
		return err
	}
	saved, err := inputHolds()
	if err != nil {
		return err
	}
	next, err := change(saved)
	if err != nil {
		return err
	}
	return state.SaveRecord(path, trimInputHolds(next))
}

func queueDirectInput(id, text string) error {
	if id == "" {
		return errors.New("missing Codex thread")
	}
	hold := codexInputHold{Key: rand.Text(), Thread: id, Digest: transcript.CodexInputDigest(text), Sending: true}
	if err := changeInputHolds(func(saved []codexInputHold) ([]codexInputHold, error) {
		hold.At = time.Now()
		return append(saved, hold), nil
	}); err != nil {
		return fmt.Errorf("could not protect queued input from automatic close: %w", err)
	}

	err := CodexQueue(id, text)
	if e := changeInputHolds(func(saved []codexInputHold) ([]codexInputHold, error) {
		for i, h := range saved {
			if h.Key == hold.Key {
				if err != nil && !errors.Is(err, proc.ErrTimedOut) {
					return slices.Delete(saved, i, i+1), nil
				}
				saved[i].Sending = false
				break
			}
		}
		return saved, nil
	}); e != nil {
		// The reservation remains. Never tell the user to repeat a send
		// because the local bookkeeping failed after dispatch.
		state.LogActivity("could not finish recording Codex input: %v", e)
	}
	return err
}

var errInputPending = errors.New("a queued message to Codex has no confirmed arrival yet, check the tab before closing")

// CheckCodexInputs is for automatic close only. Read the rollout afresh
// when needed. A confirmed input stays confirmed across rollout changes.
func CheckCodexInputs(id string) error {
	saved, err := inputHolds()
	if err != nil {
		return fmt.Errorf("could not check queued Codex inputs: %w", err)
	}
	return checkCodexInputs(id, saved)
}

func checkCodexInputs(id string, saved []codexInputHold) error {
	var queue []transcript.QueuedInput
	var thread []codexInputHold
	for _, h := range saved {
		if h.Thread != id {
			continue
		}
		thread = append(thread, h)
		queue = append(queue, transcript.QueuedInput{Digest: h.Digest, Since: h.At, Arrived: h.Arrived, Other: h.Other})
	}
	if len(thread) == 0 {
		return nil
	}
	transcript.ConfirmQueuedInputs(id, queue)
	matched := false
	for i, h := range thread {
		// Even positive proof must not release a sender inside the queue
		// call. Allow for a sender that died before recording the result.
		if h.Sending && time.Since(h.At) < time.Minute {
			queue[i].Arrived, queue[i].Other = time.Time{}, time.Time{}
		}
		if !h.Arrived.Equal(queue[i].Arrived) || !h.Other.Equal(queue[i].Other) {
			matched = true
		}
	}
	if !matched {
		return errInputPending
	}
	pending := false
	err := changeInputHolds(func(latest []codexInputHold) ([]codexInputHold, error) {
		n := 0
		for i, h := range latest {
			if h.Thread != id {
				continue
			}
			// Another process may have settled an entry or queued another
			// send. Recheck that thread on the next watch pass.
			if n >= len(thread) || h.Key != thread[n].Key || !h.Arrived.Equal(thread[n].Arrived) || !h.Other.Equal(thread[n].Other) || h.Sending != thread[n].Sending {
				return nil, errInputPending
			}
			latest[i].Arrived, latest[i].Other = queue[n].Arrived, queue[n].Other
			pending = pending || latest[i].Arrived.IsZero()
			n++
		}
		if n != len(thread) {
			return nil, errInputPending
		}
		return latest, nil
	})
	if err != nil {
		return err
	}
	if pending {
		return errInputPending
	}
	return nil
}
