package mcp

import (
	"encoding/json"
	"errors"
	"os"
	"syscall"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// checkEventDeliveries runs before a close can discard a Codex event book.
// FinishPRs may still owe the child comments and a final notice after the
// PR itself has disappeared from its subscriptions and open claims. Skip
// empty subscriptions, avoid renewing the lease and never wait on a sender.
func checkEventDeliveries(id string) error {
	if !transcript.CodexThreadID.MatchString(id) {
		return nil
	}
	path := sessions.EventFile(id)
	lock, err := eventReadLock(path + ".lock")
	if err != nil {
		return err
	}
	if lock != nil {
		defer lock.Close()
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	var b *sessions.EventBook
	if err != nil || json.Unmarshal(data, &b) != nil || b == nil {
		return errors.New("could not read pending event deliveries")
	}
	now := time.Now()
	for _, n := range b.Pending {
		if now.Sub(n.At) < 72*time.Hour {
			return errors.New("PR comments or a final PR notice still await delivery")
		}
	}
	checkedPublisher := false
	for _, c := range b.Subs {
		if c == nil {
			return errors.New("could not read pending event deliveries")
		}
		if now.Sub(b.Renewed) >= 72*time.Hour {
			continue
		}
		if c.Retry != nil || c.Failed {
			return errors.New("an event still awaits delivery")
		}
		if eventPR.MatchString(c.Target) {
			// FinishPRs takes these locks in the other order, so only
			// try once. Keep one publication lock for all PR cursors.
			if !checkedPublisher {
				f, err := eventReadLock(github.PRWatchStatePath() + ".publish")
				if err != nil {
					return err
				}
				if f != nil {
					defer f.Close()
				}
				checkedPublisher = true
			}
			if err := unreadPRNotice(*c); err != nil {
				return err
			}
		}
	}
	return nil
}

// A pass can have appended the log but not yet retired the subscription.
// Never wait for publication under the event lock. Check one normal block
// on a private cursor. This neither sends nor advances the real cursor.
func unreadPRNotice(c sessions.EventCursor) error {
	path := eventPath(c.Target)
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("could not read PR events")
	}
	pending := errors.New("PR events still await delivery")
	(*eventCursor)(&c).step(path, func(string, string) error { return pending })
	if c.Failed || c.Offset < info.Size() {
		return pending
	}
	return nil
}

func eventReadLock(path string) (*os.File, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("could not check event deliveries")
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil {
		f.Close()
		return nil, errors.New("event delivery in progress, wait for it to finish")
	}
	return f, nil
}
