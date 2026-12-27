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
		if h.Key == "" || h.Thread == "" || h.At.IsZero() || len(h.Digest) != sha256.Size {
			return nil, errors.New("incomplete Codex inputs record")
		}
	}
	return slices.DeleteFunc(saved, func(h codexInputHold) bool { return time.Since(h.At) >= holdLife }), nil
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
	return state.SaveRecord(path, next)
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
// when needed. Settle the thread together so a single input can never
// release two identical pending messages.
func CheckCodexInputs(id string) error {
	saved, err := inputHolds()
	if err != nil {
		return fmt.Errorf("could not check queued Codex inputs: %w", err)
	}
	var c *transcript.Conversation
	seen := map[string]bool{}
	used := map[int]bool{}
	for _, h := range saved {
		if h.Thread != id {
			continue
		}
		// A sender that died before recording the result must still be
		// releasable on positive proof after the bounded queue call.
		if h.Sending && time.Since(h.At) < time.Minute {
			return errInputPending
		}
		if c == nil {
			c, err = transcript.ParseCodexFile(transcript.CodexRollout(id), time.Time{}, 0)
			if err != nil || c == nil || c.SessionID != id {
				return errInputPending
			}
		}
		if !c.ConsumeQueuedInput(h.Digest, h.At, used) {
			return errInputPending
		}
		seen[h.Key] = true
	}
	if len(seen) == 0 {
		return nil
	}
	return changeInputHolds(func(latest []codexInputHold) ([]codexInputHold, error) {
		for _, h := range latest {
			if h.Thread == id && !seen[h.Key] {
				return nil, errInputPending
			}
		}
		return slices.DeleteFunc(latest, func(h codexInputHold) bool { return seen[h.Key] }), nil
	})
}
