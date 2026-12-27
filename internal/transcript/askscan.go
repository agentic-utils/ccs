package transcript

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Reading only the questions out of a transcript, for the decisions record
// (internal/decisions). A whole parse of the history decodes gigabytes of
// JSON, of which questions are a few thousand lines, so ReadAsks looks at
// each line's bytes and hands ParseLine only the ones that matter: a
// question call, its answer, the session's name and the text said just
// before the question.

// AskScan is the questions in part of a transcript.
type AskScan struct {
	Conv   *Conversation     // Asks, and the names, folder and model the lines read gave
	Around map[int]AskAround // what each of Conv.Asks came with, by its index
	// Resume is where the next read starts: the end of the last whole line,
	// or earlier, at the text before a question still waiting for its answer
	// (or before one that may follow).
	Resume int64
}

// AskAround is what a question came with.
type AskAround struct {
	Before string // what the session said right before it, "" when something came between
	Model  string // the model that asked
	// From is the session a branch copied it from, "" for one asked here.
	From string
}

// topicLines is how many typed messages are read for a session's topic.
const topicLines = 5

var (
	askCallMark    = []byte(`"AskUserQuestion"`)
	toolUseMark    = []byte(`"tool_use"`)
	toolResultMark = []byte(`"tool_result"`)
	customMark     = []byte(`"custom-title"`)
	aiTitleMark    = []byte(`"ai-title"`)
	assistantMark  = []byte(`"type":"assistant"`)
	userMark       = []byte(`"type":"user"`)
	textMark       = []byte(`"type":"text"`)
)

// ReadAsks reads the questions in the transcript at path from offset from
// (0: all of it), of whichever agent wrote it. For Codex and agy the
// caller receives the complete set of questions on each change.
func ReadAsks(path string, from int64) (AskScan, error) {
	if isCodexRollout(path) || IsAgyTranscript(path) {
		return readAsksWhole(path)
	}
	f, err := os.Open(path)
	if err != nil {
		return AskScan{}, err
	}
	defer f.Close()
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return AskScan{}, err
	}
	return readClaudeAsks(f, path, from)
}

// Reuse a Codex rollout already in the conversation list, including its
// parser checkpoint for new answers. A decisions-only history scan must
// not fill ParseCache with every conversation on disk.
func readAsksWhole(path string) (AskScan, error) {
	info, err := os.Stat(path)
	if err != nil {
		return AskScan{}, err
	}
	var conv *Conversation
	if IsAgyTranscript(path) {
		conv, err = parseAgyUncached(path, info)
	} else {
		ParseCacheMu.Lock()
		_, known := ParseCache[path]
		ParseCacheMu.Unlock()
		if known {
			conv, err = ParseCodexFile(path, time.Time{}, 0)
		} else {
			conv, err = parseCodexUncached(path, info)
		}
	}
	s := AskScan{Conv: conv, Around: map[int]AskAround{}, Resume: info.Size()}
	if err != nil || conv == nil {
		return s, err
	}
	for i, a := range conv.Asks {
		x := AskAround{Model: conv.ActiveModel}
		if a.At > 0 && a.At <= len(conv.Messages) && conv.Messages[a.At-1].Role == "assistant" {
			x.Before = conv.Messages[a.At-1].Text
		}
		s.Around[i] = x
	}
	return s, nil
}

func readClaudeAsks(r io.Reader, path string, from int64) (AskScan, error) {
	conv := &Conversation{SessionID: askSessionID(path), FilePath: path}
	s := AskScan{Conv: conv, Around: map[int]AskAround{}, Resume: from}
	br := bigReaders.Get().(*bufio.Reader)
	br.Reset(r)
	defer func() { br.Reset(nil); bigReaders.Put(br) }()

	pending := map[string]int64{} // each question call with no answer yet: where to start again for it
	var said []byte               // the last text line, while nothing has come after it
	saidAt := int64(-1)
	at, end := from, from // the line's start, and the end of the last whole one
	topics := 0
	var long []byte
	for {
		chunk, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			long = append(long, chunk...)
			continue
		}
		line := chunk
		if len(long) > 0 {
			long = append(long, chunk...)
			line = long
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return s, err
		}
		if err != nil { // the end; a last line without its newline may still be being written
			break
		}
		end = at + int64(len(line))
		switch {
		case bytes.Contains(line, askCallMark) && bytes.Contains(line, toolUseMark) && bytes.Contains(line, assistantMark):
			n := len(conv.Asks)
			before := ""
			if saidAt >= 0 {
				m := len(conv.Messages)
				ParseLine(conv, said)
				if len(conv.Messages) > m {
					before = conv.Messages[len(conv.Messages)-1].Text
				}
			}
			conv.ForkedFrom = "" // a copied line says so itself
			ParseLine(conv, line)
			for i := n; i < len(conv.Asks); i++ {
				s.Around[i] = AskAround{Before: before, Model: conv.ActiveModel, From: conv.ForkedFrom}
				start := at
				if saidAt >= 0 {
					start = saidAt
				}
				pending[conv.Asks[i].ID] = start
			}
		case bytes.Contains(line, userMark):
			switch {
			case bytes.Contains(line, toolResultMark):
				if hasPending(line, pending) {
					ParseLine(conv, line)
					for _, a := range conv.Asks {
						if a.Answered {
							delete(pending, a.ID)
						}
					}
				}
			case topics < topicLines && conv.Title == "" && from == 0:
				topics++
				ParseLine(conv, line)
				clear(pending)
			default: // typed: whatever was asked before is over
				clear(pending)
			}
			saidAt = -1
		case bytes.Contains(line, assistantMark) && bytes.Contains(line, textMark):
			said, saidAt = append(said[:0], line...), at
		case bytes.Contains(line, customMark), bytes.Contains(line, aiTitleMark),
			len(pending) > 0 && hasPending(line, pending): // a hook's decision on it
			ParseLine(conv, line)
		}
		at, long = end, long[:0]
	}
	s.Resume = end
	if saidAt >= 0 {
		s.Resume = saidAt
	}
	for _, start := range pending {
		s.Resume = min(s.Resume, start)
	}
	setCwd(conv)
	return s, nil
}

func hasPending(line []byte, pending map[string]int64) bool {
	for id := range pending {
		if bytes.Contains(line, []byte(id)) {
			return true
		}
	}
	return false
}

// setCwd is the folder the lines read name last: where the session was when
// it asked.
func setCwd(conv *Conversation) {
	if conv.lastCwd != "" {
		conv.Cwd = conv.lastCwd
	}
}

// askSessionID is the session a transcript's questions were asked in: its
// file's id, or for a subagent's, the session it belongs to.
func askSessionID(path string) string {
	if i := strings.Index(filepath.ToSlash(path), "/subagents/"); i >= 0 {
		return filepath.Base(path[:i])
	}
	return strings.TrimSuffix(filepath.Base(path), ".jsonl")
}

// AskFiles is every transcript a question may be in: Claude Code's,
// subagents' included, Codex's and agy's, each with its size and time.
func AskFiles() map[string]fs.FileInfo {
	out := map[string]fs.FileInfo{}
	root := GetProjectsDir()
	filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if path != root && HiddenProjectDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, ".jsonl") && d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				out[path] = info
			}
		}
		return nil
	})
	for _, p := range append(CodexRollouts(), AgyTranscripts()...) {
		if info, err := os.Stat(p); err == nil {
			out[p] = info
		}
	}
	return out
}

// AnswersOf is each question of a's answer, in the order asked: from its
// result's structure, else, for a transcript whose lines have lost it (an
// older Claude Code, a pruned file), from the result's text. Nil when it
// wasn't answered.
func AnswersOf(a Ask) []AskAnswer {
	if !a.Answered || a.Failed {
		return nil
	}
	if len(a.Answers) > 0 {
		return a.Answers
	}
	// "<question>"="<answer>" selected preview: ... notes: ..., the next
	// question after ", ". Nothing in it is escaped, so it's cut at the
	// questions, which are known.
	type mark struct{ q, start, end int }
	var marks []mark
	from := 0
	for i, q := range a.Questions {
		m := `"` + q.Question + `"="`
		at := strings.Index(a.Result[from:], m)
		if at < 0 {
			continue
		}
		marks = append(marks, mark{i, from + at, from + at + len(m)})
		from += at + len(m)
	}
	var out []AskAnswer
	for k, m := range marks {
		text := a.Result[m.end:]
		if k+1 < len(marks) {
			text = strings.TrimSuffix(a.Result[m.end:marks[k+1].start], ", ")
		} else {
			for _, tail := range []string{". You can now continue with", ". Read the answers carefully"} {
				if i := strings.LastIndex(text, tail); i >= 0 {
					text = text[:i]
				}
			}
		}
		notes := ""
		if i := strings.Index(text, `" notes: `); i >= 0 {
			text, notes = text[:i], text[i+len(`" notes: `):]
		} else if i := strings.Index(text, "\" selected preview:"); i >= 0 {
			rest := text[i:]
			text = text[:i]
			if j := strings.LastIndex(rest, " notes: "); j >= 0 {
				notes = rest[j+len(" notes: "):]
			}
		}
		out = append(out, AskAnswer{Question: a.Questions[m.q].Question, Answer: strings.TrimSpace(strings.TrimSuffix(text, `"`)), Notes: strings.TrimSpace(notes)})
	}
	return out
}

// modelTail is how much of a transcript's end LastModel reads.
const modelTail = 1 << 20

var modelField = regexp.MustCompile(`"model":"([^"<>\\]{1,100})"`)

// LastModel is the model session id of agent kind last replied with, from
// the end of its transcript, "" when that doesn't say.
func LastModel(kind, id string) string {
	path := ""
	switch kind {
	case KindCodex:
		path = CodexRollout(id)
	case KindAgy:
		path = AgyTranscript(id)
	default:
		path = TranscriptPath(id)
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && info.Size() > modelTail {
		f.Seek(-modelTail, io.SeekEnd)
	}
	data, _ := io.ReadAll(io.LimitReader(f, 2*modelTail))
	// Text that quotes one has its quotes escaped, so only a field matches.
	if all := modelField.FindAllSubmatch(data, -1); len(all) > 0 {
		return CleanText(string(all[len(all)-1][1]))
	}
	return ""
}
