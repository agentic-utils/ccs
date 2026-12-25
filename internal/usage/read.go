package usage

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/fnv"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// version is raised when the rules change enough to add everything up again.
const version = 1

// fileRead is how far one transcript was read.
type fileRead struct {
	Size int64 `json:"size"`
	Mod  int64 `json:"mod"` // its time, in nanoseconds
	At   int64 `json:"at"`  // where the next read starts
	// What the next lines carry on from: the last reply (its later lines
	// repeat it, the last with the full output count), and whether a notice
	// started the turn.
	Last   *reply `json:"last,omitempty"`
	Notice bool   `json:"notice,omitempty"`
	Turns  int    `json:"turns,omitempty"` // started, with no reply yet
}

// reply is one of Claude's replies, as far as it's counted.
type reply struct {
	ID      string `json:"id"`
	At      int64  `json:"at"`
	Model   string `json:"model,omitempty"`
	Account string `json:"account,omitempty"`
	Output  int64  `json:"output"`
	Notice  bool   `json:"notice,omitempty"`
	Skip    bool   `json:"skip,omitempty"` // counted from another transcript

	tokens tokens
	old    bool // from an earlier read
	turns  int
	resent bool
	more   int64 // output beyond what an earlier read counted, for a reply it had
}

// ReadResult is what one run did.
type ReadResult struct {
	Files   int
	Replies int
	First   bool // nothing had been read before
	Busy    bool // another ccs is reading: nothing was done
	Took    time.Duration
}

// workers is how many transcripts are read at once: few, since the first run
// reads gigabytes behind whatever the user is doing.
var workers = min(max(runtime.NumCPU()/4, 1), 3)

// accountFresh: a reply this recent is on the account its session runs on
// now. An older one may have come before a switch, so its account isn't
// known.
const accountFresh = 5 * time.Minute

// timeNow is stubbed in tests.
var timeNow = time.Now

// Read brings the record up to date with the transcripts, one process at a
// time. accounts, if given, is the account each running session is on. stop,
// if given, is asked between transcripts.
func Read(accounts func() map[string]string, stop func() bool) (ReadResult, error) {
	start, now := time.Now(), timeNow()
	var res ReadResult
	if err := os.MkdirAll(Dir(), 0o700); err != nil {
		return res, err
	}
	lf, err := os.OpenFile(filepath.Join(Dir(), "read.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return res, err
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		res.Busy = true
		return res, nil
	}
	rec, err := Load()
	if err != nil {
		return res, err
	}
	seen := seenReplies{}
	if rec.Version == version {
		if seen, err = loadSeen(); err != nil {
			return res, err
		}
	} else {
		rec = Record{Version: version}
	}
	res.First = len(rec.Files) == 0
	if rec.Files == nil {
		rec.Files = map[string]fileRead{}
	}
	if rec.Names == nil {
		rec.Names = map[string]Name{}
	}

	oldest := now.Add(-Keep)
	files := transcript.AskFiles()
	var todo []string
	for p, info := range files {
		if transcript.IsAgyTranscript(p) || strings.HasPrefix(filepath.Base(p), "rollout-") || info.ModTime().Before(oldest) {
			delete(files, p) // Codex and agy have allowances of their own
			continue
		}
		if was, ok := rec.Files[p]; !ok || was.Size != info.Size() || was.Mod != info.ModTime().UnixNano() {
			todo = append(todo, p)
		}
	}
	for p := range rec.Files {
		if _, ok := files[p]; !ok {
			delete(rec.Files, p)
		}
	}
	if len(todo) == 0 {
		return res, nil
	}
	on := map[string]string{}
	if accounts != nil {
		on = accounts()
	}

	got := readAll(todo, files, rec.Files, oldest, stop)
	// A reply copied into another transcript counts once, for the session
	// itself before a subagent, and always for the same one of two.
	slices.SortFunc(got, func(a, b fileUse) int {
		return cmp.Or(cmpBool(a.sub, b.sub), cmp.Compare(a.path, b.path))
	})
	rows := map[key]*Sums{}
	for _, r := range rec.Rows {
		sumOf(rows, r.key).Add(r.Sums)
	}
	for _, f := range got {
		res.Files++
		res.Replies += f.count(rows, seen, on[f.session], now)
		rec.Files[f.path] = f.now
		if n := f.name; n.Name != "" || n.Cwd != "" {
			was := rec.Names[f.session]
			if was.Custom && !n.Custom { // the user's name for it stays
				n.Name, n.Custom = was.Name, true
			}
			rec.Names[f.session] = Name{cmp.Or(n.Name, was.Name), n.Custom, cmp.Or(n.Cwd, was.Cwd)}
		}
	}
	rec.Rows = tidy(rows, now)
	kept := map[string]bool{}
	for _, r := range rec.Rows {
		kept[r.Session] = true
	}
	for id := range rec.Names {
		if !kept[id] {
			delete(rec.Names, id)
		}
	}
	rec.ReadAt = now
	// The sums and how far each file was read are one write. A crash before
	// the ids are saved costs only the check on copies of these replies.
	if err := state.SaveRecord(recordPath(), rec); err != nil {
		return res, err
	}
	if err := seen.save(oldest); err != nil {
		return res, err
	}
	res.Took = time.Since(start)
	return res, nil
}

func cmpBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case b:
		return -1
	}
	return 1
}

func sumOf(rows map[key]*Sums, k key) *Sums {
	s := rows[k]
	if s == nil {
		s = &Sums{}
		rows[k] = s
	}
	return s
}

// tidy is the rows worth keeping, older ones an hour each.
func tidy(rows map[key]*Sums, now time.Time) []Row {
	out := map[key]*Sums{}
	for k, s := range rows {
		at := time.Unix(k.At, 0)
		if at.Before(now.Add(-Keep)) {
			continue
		}
		if at.Before(now.Add(-fineFor)) {
			k.At = at.Truncate(coarse).Unix()
		}
		sumOf(out, k).Add(*s)
	}
	list := make([]Row, 0, len(out))
	for k, s := range out {
		list = append(list, Row{k, *s})
	}
	slices.SortFunc(list, func(a, b Row) int {
		return cmp.Or(cmp.Compare(a.At, b.At), cmp.Compare(a.Session, b.Session), cmp.Compare(a.Model, b.Model),
			cmp.Compare(a.Account, b.Account), cmpBool(a.Sub, b.Sub), cmpBool(a.Notice, b.Notice))
	})
	return list
}

// fileUse is what one read of one transcript found.
type fileUse struct {
	path    string
	session string
	sub     bool
	now     fileRead
	replies []*reply
	name    Name
}

func readAll(todo []string, files map[string]fs.FileInfo, was map[string]fileRead, oldest time.Time, stop func() bool) []fileUse {
	jobs := make(chan string)
	var mu sync.Mutex
	var got []fileUse
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for p := range jobs {
				if u, err := readFile(p, files[p], was[p], oldest); err == nil {
					mu.Lock()
					got = append(got, u)
					mu.Unlock()
				} // else it's tried again next time
			}
		}()
	}
	for _, p := range todo {
		if stop != nil && stop() {
			break
		}
		jobs <- p
	}
	close(jobs)
	wg.Wait()
	return got
}

// count adds the file's replies to rows, but for those another transcript
// has already given, and says how many it added.
func (f *fileUse) count(rows map[key]*Sums, seen seenReplies, account string, now time.Time) int {
	n := 0
	for _, r := range f.replies {
		if r.Skip {
			continue
		}
		k := key{Session: f.session, At: time.Unix(r.At, 0).Truncate(bucket).Unix(), Model: r.Model, Sub: f.sub, Notice: r.Notice, Account: r.Account}
		if r.old { // an earlier read counted it, before its output was all there
			_, _, _, out := tokens{Output: r.more}.cost(r.Model)
			s := sumOf(rows, k)
			s.Cost += out
			s.Output += out
			continue
		}
		if !seen.add(r.ID, r.At) {
			r.Skip = true
			continue
		}
		if account != "" && now.Sub(time.Unix(r.At, 0)) < accountFresh {
			r.Account = account
			k.Account = account
		}
		in, write, read, out := r.tokens.cost(r.Model)
		s := Sums{Cost: in + write + read + out, Write: write, Read: read, Output: out, Replies: 1, Turns: r.turns, Context: r.tokens.context()}
		if r.resent {
			s.Resent, s.Resends = write, 1
		}
		sumOf(rows, k).Add(s)
		n++
	}
	return n
}

var (
	usageMark      = []byte(`"usage":`)
	assistantMark  = []byte(`"type":"assistant"`)
	userMark       = []byte(`"type":"user"`)
	toolResultMark = []byte(`"tool_result"`)
	customMark     = []byte(`"custom-title"`)
	aiTitleMark    = []byte(`"ai-title"`)
)

const (
	topicLines  = 5         // typed messages read for the topic of a session with no title
	resendGap   = time.Hour // idle this long, and what Claude kept of the conversation has lapsed
	resendLeast = 20_000    // tokens: a shorter conversation sent again isn't worth naming
)

type usageLine struct {
	Timestamp time.Time `json:"timestamp"`
	RequestID string    `json:"requestId"`
	IsMeta    bool      `json:"isMeta"`
	Origin    *struct {
		Kind string `json:"kind"`
	} `json:"origin"`
	Message struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage *struct {
			Input         int64 `json:"input_tokens"`
			Output        int64 `json:"output_tokens"`
			Read          int64 `json:"cache_read_input_tokens"`
			Write         int64 `json:"cache_creation_input_tokens"`
			CacheCreation struct {
				M5 int64 `json:"ephemeral_5m_input_tokens"`
				H1 int64 `json:"ephemeral_1h_input_tokens"`
			} `json:"cache_creation"`
		} `json:"usage"`
	} `json:"message"`
}

// readFile is what was added to the transcript at path since was.
func readFile(path string, info fs.FileInfo, was fileRead, oldest time.Time) (u fileUse, err error) {
	u = fileUse{path: path, session: strings.TrimSuffix(filepath.Base(path), ".jsonl")}
	if i := strings.Index(filepath.ToSlash(path), "/subagents/"); i >= 0 {
		u.session, u.sub = filepath.Base(path[:i]), true
	}
	at := fileRead{Size: info.Size(), Mod: info.ModTime().UnixNano(), At: was.At, Last: was.Last, Notice: was.Notice, Turns: was.Turns}
	if info.Size() < was.Size || was.At > info.Size() { // ccs prune rewrote it: what was counted is known by its ids
		at = fileRead{Size: at.Size, Mod: at.Mod}
	}
	defer func() { // a transcript that breaks the parser is left out, not fatal
		if r := recover(); r != nil {
			transcript.RecoverWorkerValue(r)
			u.replies, u.now, err = nil, fileRead{Size: info.Size(), Mod: info.ModTime().UnixNano(), At: info.Size()}, nil
		}
	}()
	f, err := os.Open(path)
	if err != nil {
		return u, err
	}
	defer f.Close()
	if at.At > 0 { // rewritten and grown past where it was since: no line ends there now
		var end [1]byte
		if _, err := f.ReadAt(end[:], at.At-1); err != nil || end[0] != '\n' {
			at = fileRead{Size: at.Size, Mod: at.Mod}
		}
	}
	if _, err := f.Seek(at.At, io.SeekStart); err != nil {
		return u, err
	}
	conv := &transcript.Conversation{SessionID: u.session, FilePath: path}
	topics, whole := 0, at.At == 0
	last := at.Last
	if last != nil {
		l := *last
		l.old = true
		last = &l
	}
	err = eachLine(f, func(line []byte) {
		at.At += int64(len(line))
		switch {
		case bytes.Contains(line, assistantMark) && bytes.Contains(line, usageMark):
			var d usageLine
			if json.Unmarshal(line, &d) != nil || d.Message.Usage == nil || d.Message.ID == "" || d.Message.Model == "<synthetic>" {
				return
			}
			g := d.Message.Usage
			if last != nil && last.ID == d.Message.ID {
				if g.Output > last.Output {
					if last.old {
						if last.more == 0 {
							u.replies = append(u.replies, last)
						}
						last.more += g.Output - last.Output
					}
					last.tokens.Output = max(last.tokens.Output, g.Output)
					last.Output = g.Output
				}
				return
			}
			t := tokens{g.Input, g.CacheCreation.M5, g.CacheCreation.H1, g.Read, g.Output}
			if t.Write5m+t.Write1h == 0 {
				t.Write5m = g.Write
			}
			r := &reply{ID: d.Message.ID, At: d.Timestamp.Unix(), Model: d.Message.Model, Output: g.Output, tokens: t, Notice: at.Notice, turns: at.Turns}
			wrote := t.Write5m + t.Write1h
			r.resent = last != nil && time.Duration(r.At-last.At)*time.Second >= resendGap && wrote >= resendLeast && wrote > t.Read
			at.Turns = 0
			last = r
			if d.Timestamp.Before(oldest) {
				r.Skip = true
			}
			u.replies = append(u.replies, r)
		case bytes.Contains(line, userMark) && !bytes.Contains(line, toolResultMark):
			var d usageLine
			if json.Unmarshal(line, &d) != nil {
				return
			}
			switch {
			case d.Origin != nil:
				at.Notice, at.Turns = d.Origin.Kind != "human", at.Turns+1
			case !d.IsMeta:
				at.Notice, at.Turns = false, at.Turns+1
			}
			if whole && !u.sub && topics < topicLines && conv.Title == "" && !at.Notice {
				topics++
				transcript.ParseLine(conv, line)
			}
		case !u.sub && (bytes.Contains(line, customMark) || bytes.Contains(line, aiTitleMark)):
			transcript.ParseLine(conv, line)
		}
	})
	if err != nil {
		return u, err
	}
	if !u.sub && (conv.Title != "" || len(conv.Messages) > 0) {
		u.name = Name{Name: transcript.ShortTopic(*conv), Custom: conv.IsCustomTitle, Cwd: conv.Cwd}
	}
	at.Last = last
	u.now = at
	return u, nil
}

// eachLine calls f with each whole line of r. A last line without its
// newline may still be being written, so it waits for the next read.
func eachLine(r io.Reader, f func(line []byte)) error {
	br := bufio.NewReaderSize(r, 1<<20)
	var long []byte
	for {
		chunk, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			long = append(long, chunk...)
			continue
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if len(long) > 0 {
			long = append(long, chunk...)
			chunk = long
		}
		f(chunk)
		long = long[:0]
	}
}

// seenReplies is every reply counted within Keep, by a hash of its id, with
// the hour it came: a branch, a resume or a forked subagent copies earlier
// replies into a transcript of its own, mostly without saying so.
type seenReplies map[uint64]uint32

func seenPath() string { return filepath.Join(Dir(), "replies") }

// add notes a reply, false when it was already there.
func (s seenReplies) add(id string, at int64) bool {
	h := fnv.New64a()
	h.Write([]byte(id))
	k := h.Sum64()
	if _, ok := s[k]; ok {
		return false
	}
	s[k] = uint32(at / 3600)
	return true
}

const seenSize = 12 // bytes each: the hash, then the hour

func loadSeen() (seenReplies, error) {
	data, err := os.ReadFile(seenPath())
	if errors.Is(err, fs.ErrNotExist) {
		return seenReplies{}, nil
	}
	if err != nil {
		return nil, err
	}
	s := make(seenReplies, len(data)/seenSize)
	for ; len(data) >= seenSize; data = data[seenSize:] {
		s[binary.LittleEndian.Uint64(data)] = binary.LittleEndian.Uint32(data[8:])
	}
	return s, nil
}

// save writes the ids still worth keeping, through a temp file.
func (s seenReplies) save(oldest time.Time) error {
	first := uint32(oldest.Unix() / 3600)
	buf := make([]byte, 0, len(s)*seenSize)
	for k, hour := range s {
		if hour < first {
			continue
		}
		buf = binary.LittleEndian.AppendUint64(buf, k)
		buf = binary.LittleEndian.AppendUint32(buf, hour)
	}
	tmp, err := os.CreateTemp(Dir(), "replies-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(buf); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), seenPath())
}
