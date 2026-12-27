package transcript

import (
	"crypto/sha256"
	"encoding/json"
	"slices"
	"time"
)

// Record only a fingerprint, never a second copy of a potentially large
// input. A displayed message may omit a wrapper, a pasted image path or
// an entire code snippet. None of those transformations prove delivery.
type codexInput struct {
	other  time.Time // the second format, if its timestamp differs
	at     time.Time
	digest [sha256.Size]byte
}

// Codex can record each input as both a user_message event and a user
// response item, in either order. Count the first record of each pair.
// Pair in occurrence order within each turn. Two records of the same
// kind are two inputs, even in the same millisecond.
type codexInputPairs map[[sha256.Size]byte]struct {
	response bool
	pending  []int
}

// first is the stable part of a record, before its counterpart turns up.
func (in codexInput) first() codexInput {
	in.other = time.Time{}
	return in
}

func (pairs codexInputPairs) note(c *Conversation, kind, ts string, p *codexPayload, raw json.RawMessage) {
	var text string
	response := false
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
		response = true
	default:
		return
	}
	if text == "" {
		return
	}
	if at, err := time.Parse(time.RFC3339Nano, ts); err == nil {
		digest := sha256.Sum256([]byte(text))
		at = at.UTC()
		group := pairs[digest]
		if len(group.pending) > 0 && group.response != response {
			first := &c.codexInputs[group.pending[0]]
			if at != first.at {
				first.other = at
			}
			group.pending = group.pending[1:]
		} else {
			group.response = response
			group.pending = append(group.pending, len(c.codexInputs))
			c.codexInputs = append(c.codexInputs, codexInput{at: at, digest: digest})
		}
		pairs[digest] = group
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
		mark.last = c.codexInputs[n-1].first()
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
	fresh := m.path == c.FilePath && m.size <= c.Size && m.count <= len(inputs) && (m.count == 0 || inputs[m.count-1].first() == m.last)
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
				key := in.first()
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

// QueuedInput is one saved send and the time of the raw input that
// confirmed it. A replacement rollout may omit or repeat that input.
type QueuedInput struct {
	Digest         []byte
	Since, Arrived time.Time
	Other          time.Time // other timestamp of the same logical input
}

// ConfirmQueuedInputs fills in new arrival times for a single thread, in
// send order. Reserve earlier confirmations by fingerprint, UTC time and
// occurrence, even if the corresponding record moved within the file.
func ConfirmQueuedInputs(id string, queue []QueuedInput) {
	c, err := parseCodexWithInputs(CodexRollout(id), time.Time{}, 0)
	if err != nil || c == nil || c.SessionID != id {
		return
	}
	c.confirmQueuedInputs(queue)
}

// reserveInputs gives each earlier receipt at most one place in a
// replacement rollout. Prefer complete pairs. For partial copies, two
// receipts can share a timestamp, so the first fit may need to move.
// An unpaired receipt can learn its missing time on a later read.
func reserveInputs(inputs, receipts []codexInput) map[int]bool {
	if len(receipts) == 0 {
		return nil
	}
	reserved := make(map[int]bool, len(receipts))
	owner := make([]int, len(receipts)) // one plus the input index, zero for unused

	// A replay can reverse the order of the event and response.
	pairs := make(map[codexInput][]int)
	for j, r := range receipts {
		if !r.other.IsZero() {
			pairs[r] = append(pairs[r], j)
		}
	}
	for i, in := range inputs {
		if in.other.IsZero() {
			continue
		}
		if len(pairs[in]) == 0 {
			in.at, in.other = in.other, in.at
		}
		if list := pairs[in]; len(list) > 0 {
			owner[list[0]] = i + 1
			pairs[in] = list[1:]
			reserved[i] = true
		}
	}

	// Index remaining receipts by either timestamp. Keep the first free
	// position for repeated identical inputs in the same millisecond.
	type bucket struct {
		indices     []int
		next, visit int
	}
	byTime := make(map[codexInput]*bucket)
	add := func(stamp codexInput, j int) {
		b := byTime[stamp]
		if b == nil {
			b = &bucket{}
			byTime[stamp] = b
		}
		b.indices = append(b.indices, j)
	}
	for j, r := range receipts {
		if owner[j] != 0 {
			continue
		}
		key := r.first()
		add(key, j)
		if !r.other.IsZero() {
			key.at = r.other
			add(key, j)
		}
	}

	// If an earlier match took the only receipt for this time, try its
	// other candidates before treating this occurrence as new.
	var claim func(i, visit int) bool
	claim = func(i, visit int) bool {
		in := inputs[i]
		for _, at := range [2]time.Time{in.at, in.other} {
			if at.IsZero() {
				continue
			}
			b := byTime[codexInput{at: at, digest: in.digest}]
			if b == nil || b.visit == visit {
				continue
			}
			b.visit = visit
			for b.next < len(b.indices) {
				j := b.indices[b.next]
				b.next++
				if owner[j] == 0 {
					owner[j] = i + 1
					return true
				}
			}
			for _, j := range b.indices {
				if claim(owner[j]-1, visit) {
					owner[j] = i + 1
					return true
				}
			}
		}
		return false
	}
	for i := range inputs {
		if len(reserved) == len(receipts) {
			break
		}
		if !reserved[i] && claim(i, i+1) {
			reserved[i] = true
		}
	}
	for j, n := range owner {
		if n == 0 || !receipts[j].other.IsZero() {
			continue
		}
		in := inputs[n-1]
		receipts[j].other = in.other
		if in.other == receipts[j].at {
			receipts[j].other = in.at
		}
	}
	return reserved
}

func (c *Conversation) confirmQueuedInputs(queue []QueuedInput) {
	available := make(map[[sha256.Size]byte][]codexInput)
	var receipts []codexInput
	var confirmed []int
	for i, q := range queue {
		if len(q.Digest) != sha256.Size {
			continue
		}
		digest := [sha256.Size]byte(q.Digest)
		if q.Arrived.IsZero() {
			available[digest] = nil
			continue
		}
		receipts = append(receipts, codexInput{at: q.Arrived.UTC(), other: q.Other.UTC(), digest: digest})
		confirmed = append(confirmed, i)
	}
	reserved := reserveInputs(c.codexInputs, receipts)
	for j, i := range confirmed {
		queue[i].Other = receipts[j].other
	}
	for i, in := range c.codexInputs {
		if entries, ok := available[in.digest]; ok && !reserved[i] {
			available[in.digest] = append(entries, in)
		}
	}
	for _, entries := range available {
		slices.SortStableFunc(entries, func(a, b codexInput) int { return a.at.Compare(b.at) })
	}
	for i, q := range queue {
		if len(q.Digest) != sha256.Size || !q.Arrived.IsZero() {
			continue
		}
		digest := [sha256.Size]byte(q.Digest)
		entries := available[digest]
		since := q.Since.Truncate(time.Millisecond)
		for len(entries) > 0 && entries[0].at.Before(since) {
			entries = entries[1:]
		}
		if len(entries) > 0 {
			queue[i].Arrived, queue[i].Other = entries[0].at, entries[0].other
			entries = entries[1:]
		}
		available[digest] = entries
	}
}
