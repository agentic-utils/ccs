package mcp

import (
	"fmt"
	"os"
	"strings"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// read_session from the end of a big transcript: the usual call wants a
// session's newest messages (a negative offset), and parsing a transcript of
// hundreds of MB to number them takes longer than a client waits for a tool
// call. Only the end is parsed, in a window that grows until it holds the
// messages asked for, so the total isn't known and the entries are numbered
// back from the end ([-1] the newest).

var (
	tailMin    int64 = 32 << 20 // a smaller transcript is parsed whole, numbered as ever
	tailWindow int64 = 8 << 20  // the first window from the end; each try takes 4 times more
	headBytes  int64 = 1 << 20  // read from the start for the topic when the end names none
)

// readTail answers read_session from the end of the session's transcript,
// ok false when it doesn't apply: a query or an offset from the start, a
// session that isn't Claude Code's (Codex and agy transcripts are parsed
// whole) or whose transcript is under tailMin, or one whose window would
// take in the whole file anyway.
func readTail(id, query string, offset, limit int) (text string, ok bool, err error) {
	if offset >= 0 || strings.TrimSpace(query) != "" || id == "" {
		return "", false, nil
	}
	path := transcript.TranscriptPath(id)
	if path == "" {
		if ids := transcript.SessionIDsWithPrefix(id); len(ids) == 1 {
			path = transcript.TranscriptPath(ids[0])
		}
	}
	if path == "" {
		return "", false, nil
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() < tailMin {
		return "", false, nil
	}
	size, need := info.Size(), -offset
	for window := tailWindow; window < size; window *= 4 {
		c, err := transcript.ParseRange(path, size-window, 0)
		if err != nil {
			return "", true, err
		}
		if c == nil {
			continue
		}
		// The first entry may be a reply whose earlier lines fall before the
		// window, so it's never shown; the window must hold one more.
		entries := readEntries(*c)
		if len(entries)-1 < need {
			continue
		}
		return tailPage(*c, entries, path, size, need, limit), true, nil
	}
	return "", false, nil
}

// tailPage is the page of entries offset -need takes: limit entries from
// the need-th newest, numbered back from the end.
func tailPage(c transcript.Conversation, entries []readEntry, path string, size int64, need, limit int) string {
	if c.Title == "" { // the topic is the first message's, at the start
		if head, err := transcript.ParseRange(path, 0, headBytes); err == nil && head != nil {
			c.Title = transcript.GetTopic(*head)
		}
	}
	first := len(entries) - need
	page := entries[first:min(first+limit, len(entries))]
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n", headerWith(c, "transcript "+transcript.FormatBytes(size)))
	fmt.Fprintf(&b, "messages [%d] to [%d], counted back from the newest ([-1]): only the end of this %s transcript was read, so the total isn't known; older with offset=%d",
		-need, -need+len(page)-1, transcript.FormatBytes(size), -need-limit)
	if newer := -need + len(page); newer < 0 {
		fmt.Fprintf(&b, ", newer with offset=%d", newer)
	}
	b.WriteString("\n")
	for i, e := range page {
		writeEntry(&b, c, e, -need+i)
	}
	return b.String()
}
