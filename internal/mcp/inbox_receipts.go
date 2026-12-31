package mcp

import (
	"bytes"
	"errors"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Older senders did not save a wire fingerprint. Keep their behaviour
// to avoid stranding a session after an upgrade.
func (m storedMsg) queuedInput() bool {
	return len(m.QueueDigest) > 0 && (m.Pushed == "codex queue" || m.QueueUncertain)
}

// Only look for receipts on threads with an outstanding send. The
// caller indexes the shared inbox once, even with many live workers.
func (s msgStore) pendingCodexRecipients() map[string]bool {
	pending := make(map[string]bool)
	for _, m := range s.Messages {
		if m.queuedInput() && m.QueueArrived.IsZero() && m.Read.IsZero() && time.Since(m.At) < msgKeep {
			pending[m.To.ID] = true
		}
	}
	return pending
}

var errInboxChanged = errors.New("Codex inbox changed while checking delivery, check again before closing")

// A concurrent append invalidates the set of candidate inputs. Make
// one fresh observation before a rollout can rotate away. Never use
// partially updated rows from an unsuccessful save.
func (s msgStore) confirmCodexInbox(id string) (msgStore, error) {
	latest, err := s.matchCodexInbox(id)
	if !errors.Is(err, errInboxChanged) {
		return latest, err
	}
	fresh, err := readInbox()
	if err != nil {
		return msgStore{}, err
	}
	return fresh.matchCodexInbox(id)
}

// queuedArrivals records which of a Codex session's queued messages have
// arrived in its conversation, before read_messages offers the rest, and
// returns those it can only tell by their text. Outside the writer lock;
// an uncertain match must not mark the body read.
func queuedArrivals(self msgParty) (map[string]bool, error) {
	box, err := readInbox()
	if err != nil {
		return nil, err
	}
	confirm := false
	var ids []string
	var sends []transcript.QueuedText
	for _, m := range box.Messages {
		if !m.To.same(self) || m.sending() || !m.QueueArrived.IsZero() || time.Since(m.At) >= msgKeep {
			continue
		}
		if m.queuedInput() {
			confirm = confirm || m.Read.IsZero()
			continue
		}
		if m.Pushed != "codex queue" {
			continue
		}
		// No fingerprint: an older ccs sent it, or rewrote the store and
		// dropped the field. A session's message opens with its id; ccs's
		// own notices are tagged with theirs or sent as they are.
		q := transcript.QueuedText{Since: m.At, Opens: "[Message " + m.ID + " from "}
		if m.From.Kind == "ccs" {
			q = transcript.QueuedText{Since: m.At, Tag: "[ccs message " + m.ID + "]", Exact: m.Text}
		}
		ids, sends = append(ids, m.ID), append(sends, q)
	}
	if confirm {
		if _, err := box.confirmCodexInbox(self.ID); err != nil {
			return nil, err
		}
	}
	arrived := make(map[string]bool)
	for i, ok := range transcript.QueuedTextsArrived(self.ID, sends) {
		if ok {
			arrived[ids[i]] = true
		}
	}
	return arrived, nil
}

// A receipt survives the next Codex rollout, independently of whether
// the recipient has explicitly read the message. Reserve confirmed
// inputs before matching outstanding sends, including identical notices.
func (s msgStore) matchCodexInbox(id string) (msgStore, error) {
	var entries []storedMsg
	var queue []transcript.QueuedInput
	pending := false
	cutoff := time.Now().Add(-msgKeep)
	for _, m := range s.Messages {
		if !m.receiptCandidate(id, cutoff) {
			continue
		}
		pending = pending || m.QueueArrived.IsZero() && m.Read.IsZero()
		entries = append(entries, m)
		queue = append(queue, transcript.QueuedInput{Since: m.At, Digest: m.QueueDigest, Arrived: m.QueueArrived, Other: m.QueueOther})
	}
	if !pending {
		return s, nil
	}
	transcript.ConfirmQueuedInputs(id, queue)
	for i, m := range entries {
		if !m.QueueArrived.Equal(queue[i].Arrived) || !m.QueueOther.Equal(queue[i].Other) {
			return saveInboxArrivals(id, entries, queue)
		}
	}
	return s, nil
}

// Only hold the writer lock while validating the same thread and
// updating its matches. No rollout parsing or queue I/O under the lock.
func saveInboxArrivals(id string, entries []storedMsg, queue []transcript.QueuedInput) (msgStore, error) {
	var latest msgStore
	path := messagesPath()
	unlock, err := state.LockRecord(path + ".lock")
	if err != nil {
		return latest, err
	}
	defer unlock()
	latest, err = readInbox()
	if err != nil {
		return latest, err
	}
	changed := errInboxChanged
	dirty := false
	n := 0
	cutoff := time.Now().Add(-msgKeep)
	for i, m := range latest.Messages {
		if !m.receiptCandidate(id, cutoff) {
			continue
		}
		if n >= len(entries) {
			return latest, changed
		}
		old := entries[n]
		if old.ID != m.ID || !old.At.Equal(m.At) || !bytes.Equal(old.QueueDigest, m.QueueDigest) {
			return latest, changed
		}
		// A concurrent pass may have seen the very same receipt.
		if !m.QueueArrived.Equal(queue[n].Arrived) || !m.QueueOther.Equal(queue[n].Other) {
			if !old.QueueArrived.Equal(m.QueueArrived) || !old.QueueOther.Equal(m.QueueOther) {
				return latest, changed
			}
			latest.Messages[i].QueueArrived, latest.Messages[i].QueueOther = queue[n].Arrived, queue[n].Other
			dirty = true
		}
		n++
	}
	if n != len(entries) {
		return latest, changed
	}
	if !dirty {
		return latest, nil
	}
	return latest, state.SaveRecord(path, latest)
}
