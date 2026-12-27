package mcp

import (
	"errors"
	"time"
)

// Outstanding inbox work prevents a session closing. Neither a busy
// neighbour nor a burst of notifications should make it disappear.
func (m storedMsg) awaitingDelivery() bool {
	if !m.Read.IsZero() {
		return false
	}
	if m.queuedInput() {
		return m.QueueArrived.IsZero()
	}
	return m.Pushed == ""
}

// A receipt may be the only evidence that an input already settled a
// different message. Keep that evidence while another matching send can
// still claim it, at Codex's millisecond precision. Expired message bodies
// and sender details are never retained.
func (s *msgStore) trimMessages(now time.Time) error {
	cutoff := now.Add(-msgKeep)
	// Most writes are well below the cap with no expired entries.
	if len(s.Messages) <= msgKeepMax {
		fresh := true
		for i := range s.Messages {
			if !s.Messages[i].At.After(cutoff) {
				fresh = false
				break
			}
		}
		if fresh {
			return nil
		}
	}
	type identity struct{ thread, digest string }
	key := func(m storedMsg) identity { return identity{m.To.ID, string(m.QueueDigest)} }
	earliest := map[identity]time.Time{}
	for _, m := range s.Messages {
		if !m.At.After(cutoff) || !m.queuedInput() || !m.awaitingDelivery() {
			continue
		}
		k, at := key(m), m.At.Truncate(time.Millisecond)
		if first, ok := earliest[k]; !ok || at.Before(first) {
			earliest[k] = at
		}
	}
	kept := s.Messages[:0]
	protected := make([]bool, 0, len(s.Messages))
	for _, m := range s.Messages {
		reserved := false
		if !m.QueueArrived.IsZero() && m.queuedInput() {
			first, ok := earliest[key(m)]
			reserved = ok && (!m.QueueArrived.Before(first) || !m.QueueOther.Before(first))
		}
		if !m.At.After(cutoff) {
			if !reserved {
				continue
			}
			m = storedMsg{
				ID: m.ID, At: m.At, To: msgParty{ID: m.To.ID, Kind: m.To.Kind},
				Pushed: m.Pushed, QueueUncertain: m.QueueUncertain,
				QueueArrived: m.QueueArrived, QueueOther: m.QueueOther, QueueDigest: m.QueueDigest,
			}
		}
		kept = append(kept, m)
		protected = append(protected, reserved || m.sending() || m.awaitingDelivery())
	}
	excess := len(kept) - msgKeepMax
	if excess > 0 {
		out := kept[:0]
		for i, m := range kept {
			if excess > 0 && !protected[i] {
				excess--
				continue
			}
			out = append(out, m)
		}
		if excess > 0 {
			return errors.New("ccs inbox full of outstanding messages, read pending messages before sending more")
		}
		kept = out
	}
	s.Messages = kept
	return nil
}

// Expired receipts can still reserve an overlapping input before the
// next inbox write compacts them. Expired sends never acquire a receipt.
func (m storedMsg) receiptCandidate(id string, cutoff time.Time) bool {
	return m.To.ID == id && m.queuedInput() && (!m.QueueArrived.IsZero() || m.At.After(cutoff))
}
