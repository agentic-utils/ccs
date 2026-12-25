package transcript

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
	"time"
)

const (
	lineageHead = 1 << 20 // read from a transcript's start for how it began
	lineageTail = 4 << 20 // and from its end for its latest name
)

// Lineage is what a transcript says of the session's own identity, from its
// start and end alone, however large it is.
type Lineage struct {
	Name    string    // its latest user-set name, "" when neither part has one
	Began   time.Time // its first timestamp
	Cleared bool      // a /clear began it: it carries on an earlier session in the same tab
}

// LineageOf reads the Claude Code transcript at path; zero when it can't.
func LineageOf(path string) Lineage {
	var l Lineage
	f, err := os.Open(path)
	if err != nil {
		return l
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return l
	}
	prompted := false
	lineageLines(io.NewSectionReader(f, 0, min(info.Size(), lineageHead)), func(line []byte) {
		if name := customTitle(line); name != "" {
			l.Name = name
		}
		if prompted {
			return
		}
		var raw struct {
			Type      string    `json:"type"`
			Timestamp time.Time `json:"timestamp"`
			IsMeta    bool      `json:"isMeta"`
			Message   struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &raw) != nil {
			return
		}
		if l.Began.IsZero() {
			l.Began = raw.Timestamp
		}
		if raw.Type != "user" || raw.IsMeta {
			return
		}
		prompted = true // only the first thing said tells how it began
		var text string
		json.Unmarshal(raw.Message.Content, &text)
		l.Cleared = strings.HasPrefix(strings.TrimSpace(text), "<command-name>/clear</command-name>")
	})
	if start := max(info.Size()-lineageTail, 0); start > 0 {
		lineageLines(io.NewSectionReader(f, start, info.Size()-start), func(line []byte) {
			if name := customTitle(line); name != "" {
				l.Name = name
			}
		})
	}
	return l
}

// customTitle is the name a custom-title line sets, "" for any other line.
func customTitle(line []byte) string {
	if !bytes.Contains(line, []byte(`"custom-title"`)) {
		return ""
	}
	var raw struct {
		Type  string `json:"type"`
		Title string `json:"customTitle"`
	}
	if json.Unmarshal(line, &raw) != nil || raw.Type != "custom-title" {
		return ""
	}
	return CleanText(raw.Title)
}

// lineageLines hands f each line of r; one cut at either end parses as
// nothing.
func lineageLines(r io.Reader, f func([]byte)) {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			f(line)
		}
		if err != nil {
			return
		}
	}
}
