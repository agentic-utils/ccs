package sessions

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/agentic-utils/ccs/internal/transcript"
)

type rolloutCall struct {
	explicit bool
	name     string
	at       time.Time
	handBack time.Duration // codexHandBack
}

type rolloutAsk struct {
	at    time.Time
	async bool
}

type rolloutStatus struct {
	info     os.FileInfo
	boundary []byte
	offset   int64
	turn     SessionStat
	sawUser  bool
	calls    map[string]rolloutCall
	asks     map[string]rolloutAsk
}

type rolloutEntry struct {
	sync.Mutex
	state *rolloutStatus
}

var rolloutCache = struct {
	sync.Mutex
	files map[string]*rolloutEntry
}{files: make(map[string]*rolloutEntry)}

func entryForRollout(path string) *rolloutEntry {
	rolloutCache.Lock()
	defer rolloutCache.Unlock()
	if e := rolloutCache.files[path]; e != nil {
		return e
	}
	if len(rolloutCache.files) >= 256 {
		for old := range rolloutCache.files {
			delete(rolloutCache.files, old)
			break
		}
	}
	e := new(rolloutEntry)
	rolloutCache.files[path] = e
	return e
}

// Check the previous end too: a file truncated and rewritten between
// ticks may already be longer and still have the same inode.
func rolloutBoundary(f *os.File, n int64) []byte {
	b := make([]byte, min(n, 1024))
	if _, err := f.ReadAt(b, n-int64(len(b))); err != nil {
		return nil
	}
	return b
}

// CodexStat reads only appended records after the first lookup. On a cold
// start double the lookback until both the turn and questions are known.
// Async questions can survive a turn boundary, but not a typed message.
func CodexStat(path string) SessionStat {
	unknown := SessionStat{Status: "busy"}
	e := entryForRollout(path)
	e.Lock()
	defer e.Unlock()
	f, err := os.Open(path)
	if err != nil {
		return unknown
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return unknown
	}
	n := info.Size()
	c := e.state
	if c != nil && os.SameFile(c.info, info) && n >= c.info.Size() && bytes.Equal(c.boundary, rolloutBoundary(f, c.info.Size())) {
		if n == c.info.Size() && info.ModTime().Equal(c.info.ModTime()) {
			return c.status()
		}
		if n > c.info.Size() {
			if !c.read(f, n, false) {
				e.state = nil
				return unknown
			}
			c.info = info
			c.boundary = rolloutBoundary(f, n)
			return c.status()
		}
	}
	for size := int64(256 << 10); ; size *= 2 {
		start := max(0, n-size)
		c = &rolloutStatus{info: info, offset: start, calls: make(map[string]rolloutCall), asks: make(map[string]rolloutAsk)}
		if !c.read(f, n, start != 0) {
			return unknown
		}
		if start == 0 || c.turn.Status != "" && c.sawUser {
			break
		}
	}
	c.boundary = rolloutBoundary(f, n)
	e.state = c
	return c.status()
}

// Keep a partial last line for the next tick. Discard the first fragment
// when the cold lookup begins partway through a record.
func (c *rolloutStatus) read(f *os.File, n int64, skip bool) bool {
	sc := bufio.NewScanner(io.NewSectionReader(f, c.offset, n-c.offset))
	sc.Buffer(make([]byte, 64<<10), 64<<20)
	sc.Split(func(data []byte, eof bool) (int, []byte, error) {
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			return i + 1, data[:i], nil
		}
		return 0, nil, nil
	})
	for sc.Scan() {
		c.offset += int64(len(sc.Bytes()) + 1)
		if !skip {
			c.record(sc.Bytes())
		}
		skip = false
	}
	return sc.Err() == nil
}

func (c *rolloutStatus) record(b []byte) {
	if !bytes.Contains(b, []byte(`"call_id"`)) && !bytes.Contains(b, []byte(`"role"`)) && !bytes.Contains(b, []byte(`"event_msg"`)) {
		return
	}
	var rec struct {
		Timestamp, Type string
		Payload         struct {
			Type, Name, Role, Input, Arguments string
			CallID                             string `json:"call_id"`
			Output                             json.RawMessage
			Content                            []struct{ Text string }
		}
	}
	if json.Unmarshal(b, &rec) != nil {
		return
	}
	p := rec.Payload
	at, _ := time.Parse(time.RFC3339Nano, rec.Timestamp)
	if rec.Type == "event_msg" {
		switch p.Type {
		case "task_started", "task_complete", "turn_aborted":
			clear(c.calls)
			c.turn = SessionStat{Status: "idle", Since: at}
			if p.Type == "task_started" {
				c.turn.Status = "busy"
			}
		}
		return
	}
	if rec.Type != "response_item" {
		return
	}
	switch p.Type {
	case "function_call", "custom_tool_call":
		if p.Type == "function_call" && transcript.IsCodexQuestionTool(p.Name) {
			c.asks[p.CallID] = rolloutAsk{at: at, async: p.Name == transcript.CodexQuestionTools[0]}
		}
		if p.CallID == "" || at.IsZero() {
			return
		}
		explicit := codexEscalation(p.Name, p.Input, p.Arguments)
		if !explicit && (codexTimedWait(p.Name, p.Input) || codexTimedWait(p.Name, p.Arguments)) {
			return
		}
		c.calls[p.CallID] = rolloutCall{explicit, transcript.CleanText(p.Name), at, codexHandBack(p.Type, p.Name, p.Input)}
	case "function_call_output", "custom_tool_call_output":
		delete(c.calls, p.CallID)
		if ask, ok := c.asks[p.CallID]; ok {
			var output string
			if json.Unmarshal(p.Output, &output) != nil {
				output = string(p.Output)
			}
			if !ask.async || !transcript.CodexQuestionAccepted(output) {
				delete(c.asks, p.CallID)
			}
		}
	case "message":
		if p.Role != "user" {
			return
		}
		for _, part := range p.Content {
			text := strings.TrimSpace(part.Text)
			if text == "" || transcript.CodexNotice(text) {
				continue // even a notice quoting the call ID is no answer
			}
			if !transcript.CodexHarness(text) {
				clear(c.asks)
				c.sawUser = true
				continue
			}
			if len(c.asks) > 0 {
				replies, _ := transcript.CodexReplies(text)
				for _, r := range replies {
					if r.CallID != "" {
						delete(c.asks, r.CallID)
					}
				}
			}
		}
	}
}

func (c *rolloutStatus) status() SessionStat {
	if c.offset != c.info.Size() {
		return SessionStat{Status: "busy"}
	}
	st := c.turn
	if len(c.asks) > 0 {
		var oldest time.Time
		for _, ask := range c.asks {
			if oldest.IsZero() || ask.at.Before(oldest) {
				oldest = ask.at
			}
		}
		return SessionStat{Status: "waiting", Since: oldest, Pending: "AskUserQuestion", PendingAt: oldest}
	}
	if st.Status == "" {
		st.Status = "busy"
	}
	if st.Status == "busy" {
		var oldest rolloutCall
		for _, call := range c.calls {
			if oldest.name == "" || call.explicit && !oldest.explicit || call.explicit == oldest.explicit && call.at.Before(oldest.at) {
				oldest = call
			}
		}
		st.Pending, st.PendingAt, st.ambiguousCodexCall = oldest.name, oldest.at, oldest.name != "" && !oldest.explicit
		st.handBack = oldest.handBack
	}
	return st
}
