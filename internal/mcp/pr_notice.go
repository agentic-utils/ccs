package mcp

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Different events can have identical labels. Give each a stable wire
// identity, independently of the text shown in read_messages. Retries
// of older untagged notices must match their original delivery too.
func (m storedMsg) noticeWire() string {
	if len(m.QueueDigest) > 0 && bytes.Equal(m.QueueDigest, transcript.CodexInputDigest(m.Text)) {
		return m.Text
	}
	tag := "[ccs message " + m.ID + "]"
	if header, body, ok := strings.Cut(m.Text, "\n\n"); ok {
		return header + "\n\n" + tag + "\n" + body
	}
	return m.Text + "\n" + tag
}

// A PR event can be retired immediately after the queue accepts it.
// Keep the inbox copy as evidence for ordinary closes and the last
// automatic close check, even if the event subscription has since gone.
func queuePRNotice(id, name, sender, text string) error {
	return sendPRNotice(id, name, sender, text, "")
}

func eventSender(id string) func(msg, key string) error {
	return func(msg, key string) error { return sendPRNotice(id, id, "ccs watch", msg, key) }
}

// A cursor can be retried after the queue accepted a notice but before
// its position was saved. The inbox belongs to the same thread and keeps
// one entry for that event, even when the first command timed out.
func sendPRNotice(id, name, sender, text, key string) error {
	if id == "" {
		return errors.New("missing Codex notice recipient")
	}
	m := storedMsg{ID: newMsgID(), From: msgParty{ID: strings.ReplaceAll(sender, " ", "-"), Name: sender, Kind: "ccs"},
		To: msgParty{ID: id, Name: name, Kind: transcript.KindCodex}, Text: text}
	if key == "" {
		m.QueueUncertain = true
		m.QueueDigest = transcript.CodexInputDigest(m.Text)
		if err := beginNotice(m); err != nil {
			return err
		}
	} else {
		m.PRKey = key
		pending, err := reservePREvent(m)
		if err != nil || pending == nil {
			return err
		}
		m = *pending
	}
	wire := m.Text
	if key != "" {
		wire = m.noticeWire()
	}
	err := sessions.CodexQueue(id, wire)
	uncertain := uncertainQueue(transcript.KindCodex, err)
	var saveErr error
	if err != nil && !uncertain && !m.RetryAt.IsZero() {
		// A refusal now cannot settle the earlier timeout.
		err = errors.Join(err, sessions.ErrQueueUnconfirmed)
		uncertain = true
	}
	if err != nil && !uncertain {
		// The caller still owns definite failures and their retries.
		saveErr = withMessages(func(s *msgStore) bool {
			i := slices.IndexFunc(s.Messages, func(entry storedMsg) bool { return entry.ID == m.ID && entry.Pushing })
			if i < 0 {
				return false
			}
			s.Messages = slices.Delete(s.Messages, i, i+1)
			return true
		})
	} else {
		how := "codex queue"
		if uncertain {
			how = ""
		}
		saveErr = recordPush(m.ID, how, uncertain, wire)
	}
	if saveErr != nil {
		// Leave the recoverable in-flight entry. An accepted queue command
		// must not be retried just because the result could not be saved.
		state.LogActivity("PR notice %s: could not record dispatch result: %v", m.ID, saveErr)
	}
	return err
}

// Check fresh receipts without holding the inbox lock, then reserve the
// retry against the latest read/arrival state. The event lock serialises
// dispatches for this thread. Never count two heads with the same label
// as one event, or a different target or recipient as an acknowledgement.
// A nil reservation with no error means delivery has already succeeded.
func reservePREvent(m storedMsg) (*storedMsg, error) {
	matches := func(old storedMsg) bool {
		return old.PRKey == m.PRKey && old.To.same(m.To) && old.From.same(m.From) && old.Text == m.Text && time.Since(old.At) < msgKeep
	}
	snapshot, err := readInbox()
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(snapshot.Messages, matches); i >= 0 {
		old := snapshot.Messages[i]
		if old.Pushed == "" && old.Read.IsZero() && old.QueueArrived.IsZero() {
			if _, err := snapshot.confirmCodexInbox(m.To.ID); err != nil {
				return nil, err
			}
		}
	}
	var entry *storedMsg
	var busy bool
	err = withMessages(func(s *msgStore) bool {
		if i := slices.IndexFunc(s.Messages, matches); i >= 0 {
			old := &s.Messages[i]
			if old.Pushed != "" || !old.Read.IsZero() || !old.QueueArrived.IsZero() {
				return false
			}
			if old.sending() {
				busy = true
				return false
			}
			old.Pushing = true
			old.RetryAt = time.Now()
			// withMessages compacts this slice before returning.
			// Keep the reserved ID independent of later rows.
			m = *old
			entry = &m
			return true
		}
		m.At = time.Now()
		m.Pushing = true
		// A crash between queuing and saving the result also leaves an
		// uncertain notice. Its original wire and timestamp can still match.
		m.QueueUncertain = true
		m.QueueDigest = transcript.CodexInputDigest(m.noticeWire())
		s.Messages = append(s.Messages, m)
		entry = &m
		return true
	})
	if busy {
		return nil, sessions.ErrQueueUnconfirmed
	}
	return entry, err
}
