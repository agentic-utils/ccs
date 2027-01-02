package sessions

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"time"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// StatNow is the one rule for whether a live session is busy: st as its
// file says, except that a Claude Code session left on busy after its turn
// ended is idle since that end. Claude Code can leave busy in the file once
// the turn is over; the transcript says when it really ended
// (transcript.Conversation.TurnOver). Waiting is never overridden, and
// Codex's and agy's status already comes from their own records. conv may
// be nil (no transcript read): st is then as the file says. Every path that
// judges busy or idle (the list, ccs sessions, triage, restart, close
// --graceful, switch, handover) goes through this or FileStat, never the
// raw status.
func StatNow(st SessionStat, conv *transcript.Conversation) SessionStat {
	if st.Status != "busy" || conv == nil || conv.Kind == transcript.KindCodex || conv.Kind == transcript.KindAgy {
		return st
	}
	if end, over := conv.TurnOver(st.Since); over {
		st.Status, st.Since = "idle", end
	}
	return st
}

// statTail is how much of a transcript's end FileStat reads: the last turn
// end and everything after it. A turn end before it can't be judged, so the
// file's busy stands.
const statTail = 1 << 20

// FileStat is f's status by StatNow, for a caller with no parsed
// transcript: a busy file has its transcript's tail read. Stubbed in tests.
func FileStat(f SessionFile) SessionStat { return statByTail(f.Stat(), f.SessionID) }

// LiveStat is ls's status by StatNow, reading its transcript's tail when it
// is a busy Claude Code session; id is its session id.
func LiveStat(id string, ls LiveSession) SessionStat {
	if ls.Codex || ls.Agy {
		return ls.Stat
	}
	return statByTail(ls.Stat, id)
}

// statByTail is st by StatNow against the tail of session id's transcript,
// read only when st is busy. Stubbed in tests.
var statByTail = func(st SessionStat, id string) SessionStat {
	if st.Status != "busy" || id == "" {
		return st
	}
	path := transcriptOf(id)
	if path == "" {
		return st
	}
	conv, err := tailConversation(path, id, statTail)
	if err != nil {
		return st
	}
	return StatNow(st, &conv)
}

// tailConversation parses the last n bytes of the transcript at path.
func tailConversation(path, id string, n int64) (transcript.Conversation, error) {
	conv := transcript.Conversation{SessionID: id}
	f, err := os.Open(path)
	if err != nil {
		return conv, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return conv, err
	}
	start := max(info.Size()-n, 0)
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return conv, err
	}
	r := bufio.NewReaderSize(f, 1<<16)
	if start > 0 {
		r.ReadBytes('\n') // a line cut by the seek
	}
	for {
		line, err := r.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 && line[len(line)-1] == '\n' {
			transcript.ParseLine(&conv, line)
		}
		if err != nil {
			break
		}
	}
	transcript.FinishParse(&conv)
	return conv, nil
}

// UsagePaused checks only when a PR nudge would otherwise be sent.
func UsagePaused(id string, now time.Time) bool {
	path := transcript.TranscriptPath(id)
	if path == "" {
		return false
	}
	c, err := tailConversation(path, id, statTail)
	return err == nil && c.UsagePaused(now)
}
