package tui

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// A transport result ends the send, not the wait for its input record.
// Keep each attempt independently until it arrives or the transport refuses it.
type codexDelivery struct {
	text, note     string
	digest         [sha256.Size]byte
	wireLen        int
	mark           transcript.CodexInputMark
	start          transcript.CodexInputMark // before dispatch, for a delayed display row
	used           *transcript.CodexInputUses
	since, typedAt time.Time
	first          int
	displayRead    time.Time // last parsed rollout checked for a typed suffix
	pid            int       // process the message was addressed to
	procStart      string    // distinguish a later reuse of that pid
	finished       bool
	earlyInput     bool            // an exact receipt arrived before the transport returned
	correction     *backCorrection // ^X B awaiting this receipt
}

// The transport carries the complete draft through a possible refusal.
// Keep only enough text for the one-line status while awaiting a receipt.
func codexPendingPreview(text string) string {
	const capBytes = 512
	if len(text) <= capBytes {
		return strings.Clone(text)
	}
	n := capBytes - len("…")
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n] + "…"
}

// Establish a separate starting point for each payload. A send waiting
// on unrelated text must not make an older input available to a new one.
func retainCodexInputs(q []codexDelivery) {
	exact := make(map[[sha256.Size]byte]transcript.CodexInputWindow)
	var joined transcript.CodexInputWindow
	for _, d := range q {
		w := transcript.CodexInputWindow{Start: d.start, Since: d.since}
		if !d.finished || !d.typedAt.IsZero() {
			joined = w // the transport can still report that it typed into a draft
			break
		}
		if _, ok := exact[d.digest]; !ok {
			exact[d.digest] = w
		}
	}
	q[0].used.Retain(exact, joined)
}

func (m *model) startCodexDelivery(id, text, wire string) {
	if m.codexPending == nil {
		m.codexPending = make(map[string][]codexDelivery)
	}
	// A rollout can grow before the queue command returns.
	d := codexDelivery{text: text, digest: sha256.Sum256([]byte(wire)), wireLen: len(wire), pid: m.livePIDs[id], since: time.Now().Truncate(time.Millisecond)}
	if d.pid > 0 {
		d.bindProcess(m.lastScan[id])
	}
	if q := m.codexPending[id]; len(q) > 0 {
		d.used = q[0].used
	} else {
		d.used = new(transcript.CodexInputUses)
	}
	var c transcript.Conversation
	if i, ok := m.itemAt(id); ok {
		c = m.items[i].conv
		d.first = len(c.Messages)
		d.mark = c.CodexInputMark()
		d.start = d.mark
	}
	q := append(m.codexPending[id], d)
	m.codexPending[id] = q
	retainCodexInputs(q)
	d.used.Observe(c)
}

// Keep the ordinary message box fields on the newest outstanding send.
// A more recent error (including a returned draft) keeps its own note.
func (m *model) showCodexPending(id string, q []codexDelivery, keepNote bool) {
	delete(m.typed, id)
	delete(m.typedAt, id)
	delete(m.sentAt, id)
	if len(q) == 0 {
		delete(m.pending, id)
		delete(m.codexPending, id)
		return
	}
	retainCodexInputs(q)
	m.codexPending[id] = q
	last := q[len(q)-1]
	m.pending[id] = last.text
	if !keepNote {
		m.sendNote[id] = last.note
	}
	if !last.typedAt.IsZero() {
		m.trackTyped(id, last.typedAt)
	}
}

func (m *model) finishCodexSend(msg sendDoneMsg) {
	id := msg.id
	q := m.codexPending[id]
	last := &q[len(q)-1]
	uncertainTyping := errors.Is(msg.err, sessions.ErrTypingUnconfirmed)
	failed := msg.err != nil && !uncertainTyping && !errors.Is(msg.err, sessions.ErrQueueUnconfirmed)
	if failed && errors.Is(msg.err, sessions.ErrUnsent) && !msg.keepDraft {
		m.sendNote[id] += " · " + m.giveBack(id, msg.text)
	}
	if last.finished { // a command used the same box
		return
	}
	if failed {
		*last = codexDelivery{}
		m.showCodexPending(id, q[:len(q)-1], true)
		return
	}
	last.note, last.finished = msg.note, true
	if uncertainTyping || typedNote(msg.note) {
		last.typedAt = time.Now()
	}
	m.showCodexPending(id, q, false)
}

// A prompt freezes the list, not the delivery check. The live tick
// that drops the process can also be the last one to carry its input.
// Use only current evidence and never apply these rows to the list.
func (m *model) checkLiveDelivery(id string, gen int, updated []transcript.Conversation) {
	if gen == m.gen && m.prompting() && len(m.codexPending[id]) != 0 {
		for i := len(updated) - 1; i >= 0; i-- {
			c := updated[i]
			if c.SessionID != id || c.Kind != transcript.KindCodex {
				continue
			}
			if j, ok := m.itemAt(id); ok && m.items[j].conv.ReadAt.After(c.ReadAt) {
				break
			}
			m.checkCodexDelivered(c)
			return
		}
	}
	m.checkDelivered(id)
}

// A resumed thread may take a message before the first live scan.
// Attach it to the first unique verified process, even if the queue
// command is still running. Never reassign an existing attempt.
func (d *codexDelivery) bindProcess(p sessions.LiveSession) {
	if d.procStart == "" && (d.pid <= 0 || d.pid == p.PID) && p.PID > 0 && p.Codex && !p.Unverified && p.Start != "" && len(p.Copies) == 0 {
		d.pid, d.procStart = p.PID, p.Start
	}
}

// retireCodexSends runs after the final transcript read. Missing from
// one scan does not mean a process exited. Forget the text only after
// the command returned and the original process is known to have gone.
func (m *model) retireCodexSends(id string, pids map[string]int) {
	q := m.codexPending[id]
	if len(q) == 0 || pids == nil {
		return
	}
	p := m.lastScan[id]
	if p.PID == pids[id] {
		for i := range q {
			q[i].bindProcess(p)
		}
	}
	last := q[len(q)-1]
	if !last.finished {
		return
	}
	kept := q[:0]
	seen := map[int]bool{}
	for _, d := range q {
		if d.pid > 0 && d.procStart != "" && d.pid == pids[id] && p.PID == d.pid && !p.Unverified && p.Start != "" && p.Start != d.procStart {
			if d.correction != nil {
				delete(m.backWaiting, d.correction.old.ID)
			}
			continue // the same pid now belongs to a later process
		}
		if d.pid <= 0 || d.pid == pids[id] {
			kept = append(kept, d)
			continue
		}
		alive, ok := seen[d.pid]
		if !ok {
			alive = deliveryPIDAlive(d.pid)
			seen[d.pid] = alive
		}
		if alive {
			kept = append(kept, d)
		} else if d.correction != nil {
			delete(m.backWaiting, d.correction.old.ID)
		}
	}
	n := len(q) - len(kept)
	if n == 0 {
		return
	}
	clear(q[len(kept):])
	m.showCodexPending(id, kept, true)
	s := fmt.Sprintf("⚠ %d unconfirmed when Codex exited · check the thread before retrying", n)
	if note := m.sendNote[id]; note != "" && note != last.note {
		s += " · " + note
	}
	m.sendNote[id] = s
}

// Check oldest first, consuming each input at most once. Advance every
// surviving attempt past this read so a later tick cannot reuse evidence.
func (m *model) checkCodexDelivered(c transcript.Conversation) {
	id := c.SessionID
	q := m.codexPending[id]
	latest := q[len(q)-1]
	keepNote := m.sendNote[id] != "" && m.sendNote[id] != latest.note
	rawUsed, shownUsed := q[0].used, map[int]bool{}
	rawUsed.Observe(c)
	var delivered codexDelivery
	var exact bool
	// A queued message such as “do not go” must not stand in for a
	// later typed “go” joined to a draft.
	var exactInputs map[[sha256.Size]byte]bool
	if len(q) > 1 && slices.ContainsFunc(q, func(d codexDelivery) bool { return !d.typedAt.IsZero() }) {
		exactInputs = make(map[[sha256.Size]byte]bool, len(q))
		for _, a := range q {
			exactInputs[a.digest] = true
		}
	}
	kept := q[:0]
	for i := range q {
		d := q[i]
		if d.earlyInput {
			if d.finished {
				if d.correction != nil {
					d.correction.arrived = true
				}
				delivered, exact = d, true
			} else {
				kept = append(kept, d)
			}
			continue
		}
		found, raw := d.mark.MatchDigest(c, d.since, d.digest, rawUsed)
		joined := false
		if !found && (!raw || !d.typedAt.IsZero()) {
			found, joined = d.matchDisplay(c, raw, rawUsed, shownUsed, exactInputs)
		}
		if !d.finished {
			// A tick before the command ends may be the only one to see the
			// input. Remember the match without retaining the transcript or
			// claiming success until we know the transport outcome.
			d.earlyInput = found
			kept = append(kept, d)
			continue
		}
		if found {
			if d.correction != nil {
				d.correction.arrived = true
			}
			delivered, exact = d, !joined
			continue
		}
		d.first = len(c.Messages)
		d.displayRead = c.ReadAt
		kept = append(kept, d)
	}
	if len(kept) == len(q) {
		return
	}
	clear(q[len(kept):])
	if len(kept) > 0 || keepNote {
		m.showCodexPending(id, kept, keepNote)
		return
	}
	if !delivered.typedAt.IsZero() {
		m.trackTyped(id, delivered.typedAt)
	} else {
		delete(m.typed, id)
	}
	m.confirmDelivery(c, exact)
}

// Parsed rollouts normally use exact records alone. Check the display
// for a typed suffix, or as a fallback when there are no raw records.
func (d codexDelivery) matchDisplay(c transcript.Conversation, raw bool, rawUsed *transcript.CodexInputUses, shownUsed map[int]bool, exactInputs map[[sha256.Size]byte]bool) (found, joined bool) {
	first := d.first
	// A freshly parsed rollout can replace the prefix without getting
	// shorter, even at the same path. Recheck its display rows once.
	// The raw mark and shared ledger below still gate every match.
	if first > len(c.Messages) || raw && (c.ReadAt.IsZero() || c.ReadAt != d.displayRead) {
		first = 0
	}
	for j := first; j < len(c.Messages); j++ {
		msg := c.Messages[j]
		if msg.Role != "user" || shownUsed[j] || raw && len(msg.Text) <= d.wireLen {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, msg.Ts)
		if err != nil || at.Before(d.since) {
			continue
		}
		if !raw && len(msg.Text) == d.wireLen && sha256.Sum256([]byte(msg.Text)) == d.digest {
			shownUsed[j] = true
			return true, false
		}
		if !d.joined(msg.Text, at) {
			continue
		}
		key := sha256.Sum256([]byte(msg.Text))
		if exactInputs[key] {
			continue
		}
		if raw {
			// The raw event may have arrived one refresh before the
			// display row. Check from dispatch and honour every input
			// already used by an exact match or an earlier joined send.
			cursor := d.start
			if ok, _ := cursor.MatchDigest(c, d.since, key, rawUsed); !ok {
				continue
			}
		}
		shownUsed[j] = true
		return true, true
	}
	return false, false
}

func (d codexDelivery) joined(line string, at time.Time) bool {
	if d.typedAt.IsZero() || at.Before(d.typedAt.Add(-joinedSlack)) {
		return false
	}
	// Notices enter Codex as user lines too. Their final words are never
	// evidence of text joined to the user's draft.
	s := strings.TrimSpace(line)
	if strings.HasPrefix(s, "[Automatic notice from ccs") {
		header, _, _ := strings.Cut(s, "\n")
		if strings.HasSuffix(header, "]") && strings.Contains(header, "Not typed by the user") {
			return false
		}
	}
	if transcript.CodexNotice(s) || strings.HasPrefix(s, "[ccs watch]") || strings.HasPrefix(s, "[ccs close]") ||
		strings.HasPrefix(s, sessions.CodexNudgeNote) || strings.HasPrefix(s, "[Message m-") && strings.Contains(s, ", sent through ccs mcp") {
		return false
	}
	return len(s) > d.wireLen && sha256.Sum256([]byte(s[len(s)-d.wireLen:])) == d.digest
}

func (m model) codexQueueSummary(id string, busy bool) string {
	q := m.codexPending[id]
	if len(q) == 0 {
		return ""
	}
	last := q[len(q)-1]
	note := m.sendNote[id]
	other := last.finished && note != "" && note != last.note
	if len(q) == 1 && !other {
		return ""
	}
	queued, unknown := 0, 0
	for _, d := range q {
		switch {
		case d.note == sessions.CodexQueueUnconfirmed, d.note == sessions.CodexTypingUnconfirmed,
			!busy && !d.typedAt.IsZero() && time.Since(d.typedAt) > heldTimeout:
			unknown++
		case strings.HasPrefix(d.note, "✓ Queued for "):
			queued++
		}
	}
	switch {
	case other && unknown > 0:
		return fmt.Sprintf("%d pending · %d unconfirmed · check Codex tab · %s", len(q), unknown, note)
	case other:
		return fmt.Sprintf("%d pending · %s", len(q), note)
	case unknown > 0:
		return fmt.Sprintf("%d pending · %d unconfirmed · check Codex tab before retrying", len(q), unknown)
	case queued == len(q):
		s := fmt.Sprintf("%d queued", queued)
		if busy {
			s += " until the current turn ends"
		}
		return s + " · latest: " + chatSnippet(last.text, 32)
	case !last.finished:
		return fmt.Sprintf("%d pending · sending: %s", len(q), chatSnippet(last.text, 32))
	default:
		return fmt.Sprintf("%d pending · latest: %s", len(q), chatSnippet(last.text, 32))
	}
}
