package transcript

import (
	"crypto/sha256"
	"encoding/json"
	"time"
)

// Record only a fingerprint, never a second copy of a potentially large
// input. A displayed message may omit a wrapper, a pasted image path or
// an entire code snippet. None of those transformations prove delivery.
type codexInput struct {
	at     time.Time
	digest [sha256.Size]byte
}

// Codex can record each input as both a user_message event and a user
// response item, in either order. Count the first record of each pair.
// The balance per digest is positive for unmatched events and negative for
// unmatched responses. Two records of the same kind are two inputs, even
// in the same millisecond. A new turn starts with no unmatched records.
type codexInputPairs map[[sha256.Size]byte]int

func (pairs codexInputPairs) note(c *Conversation, kind, ts string, p *codexPayload, raw json.RawMessage) {
	var text string
	delta := 1
	switch {
	case kind == "event_msg" && p.Type == "user_message":
		var event struct {
			Message string
			Images  []json.RawMessage
			Local   []json.RawMessage `json:"local_images"`
		}
		if json.Unmarshal(raw, &event) != nil || len(event.Images)+len(event.Local) > 0 {
			return
		}
		text = event.Message
	case kind == "response_item" && p.Type == "message" && p.Role == "user" && len(p.Content) == 1 && p.Content[0].Type == "input_text":
		text = p.Content[0].Text
		delta = -1
	default:
		return
	}
	if text == "" {
		return
	}
	if at, err := time.Parse(time.RFC3339Nano, ts); err == nil {
		digest := sha256.Sum256([]byte(text))
		balance := pairs[digest]
		pairs[digest] = balance + delta
		if balance*delta >= 0 {
			c.codexInputs = append(c.codexInputs, codexInput{at, digest})
		}
	}
}

// CodexInputMark identifies the last input already considered. Keep no
// reference to the conversation itself as a refresh replaces the slice.
type CodexInputMark struct {
	path  string
	size  int64
	count int
	last  codexInput
}

func (c Conversation) CodexInputMark() CodexInputMark {
	n := len(c.codexInputs)
	mark := CodexInputMark{path: c.FilePath, size: c.Size, count: n}
	if n > 0 {
		mark.last = c.codexInputs[n-1]
	}
	return mark
}

// Matches checks newly parsed records and advances the mark. When a
// different rollout replaces this one the same timestamp is ambiguous.
// available is false for a conversation built only from display rows.
func (m *CodexInputMark) Matches(c Conversation, since time.Time, wire string) (found, available bool) {
	return m.MatchOnce(c, since, wire, nil)
}

// CodexInputUses remembers how many copies of a timestamped input have
// acknowledged sends while this thread still has outstanding messages.
// A replacement rollout can replay a record at a different index.
type CodexInputUses map[codexInput]int

// MatchOnce consumes at most one matching record. Call it oldest send
// first with the same ledger until all outstanding sends are settled.
func (m *CodexInputMark) MatchOnce(c Conversation, since time.Time, wire string, used CodexInputUses) (found, available bool) {
	inputs := c.codexInputs
	if inputs == nil {
		return false, false
	}
	fresh := m.path == c.FilePath && m.size <= c.Size && m.count <= len(inputs) && (m.count == 0 || inputs[m.count-1] == m.last)
	if fresh {
		inputs = inputs[m.count:]
	}
	*m = c.CodexInputMark()
	if len(inputs) == 0 {
		return false, true
	}
	digest := sha256.Sum256([]byte(wire))
	offset := len(c.codexInputs) - len(inputs)
	for i, in := range inputs {
		if in.digest == digest && (in.at.After(since) || fresh && in.at.Equal(since)) {
			if used != nil {
				key := in
				key.at = key.at.UTC()
				if count := used[key]; count > 0 {
					// Normally there is only one such record. Count earlier
					// identical occurrences only on a possible replay.
					for _, prev := range c.codexInputs[:offset+i] {
						if prev.digest == in.digest && prev.at.Equal(in.at) {
							count--
							if count == 0 {
								break
							}
						}
					}
					if count > 0 {
						continue
					}
				}
				used[key]++
			}
			return true, true
		}
	}
	return false, true
}

// CodexInputDigest fingerprints the exact text sent to the queue, including
// any non-persisted sender details. Never reconstruct it from a display row.
func CodexInputDigest(wire string) []byte {
	sum := sha256.Sum256([]byte(wire))
	return sum[:]
}

// ConsumeQueuedInput counts one matching input for a saved queue entry.
// Codex timestamps have millisecond precision. The caller checks the
// destination thread and shares used between entries in the same inbox.
func (c *Conversation) ConsumeQueuedInput(digest []byte, since time.Time, used map[int]bool) bool {
	if len(digest) != sha256.Size || used == nil {
		return false
	}
	want := [sha256.Size]byte(digest)
	since = since.Truncate(time.Millisecond)
	for i, in := range c.codexInputs {
		if in.digest == want && !in.at.Before(since) && !used[i] {
			used[i] = true
			return true
		}
	}
	return false
}
