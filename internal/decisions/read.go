package decisions

import (
	"cmp"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Reading the user's answers out of the transcripts. The same read does new
// answers and past ones: it goes over every transcript, remembering how far
// it got in each (read.json), so the first run fills in the past, a run cut
// short carries on, and a later one reads only what was added. An answer
// read twice is one decision, since its id comes from the question call.

// readVersion is raised when the rules change enough that every transcript
// is worth reading again.
const readVersion = 1

// readState is read.json: how far each transcript has been read.
type readState struct {
	Version int                 `json:"version"`
	Files   map[string]fileRead `json:"files"`
}

type fileRead struct {
	Size int64  `json:"size"`
	Mod  int64  `json:"mod"`            // its time, in nanoseconds
	At   int64  `json:"at"`             // where the next read starts
	Name string `json:"name,omitempty"` // the session's, from the part already read
	Cwd  string `json:"cwd,omitempty"`
}

func readPath() string { return filepath.Join(Dir(), "read.json") }

const (
	batchFiles = 200             // transcripts between saves, so a run cut short loses little
	batchEvery = 3 * time.Second //
	quietSave  = 5 * time.Minute // how often a run that found nothing still saves how far it got
)

// readWorkers is how many transcripts are read at once: a few, since the
// first run goes over gigabytes behind whatever the user is doing.
var readWorkers = min(max(runtime.NumCPU()/4, 1), 3)

// ReadResult is what one run did.
type ReadResult struct {
	Files int  // transcripts read
	Added int  // decisions that weren't kept yet
	First bool // nothing had been read before
	Busy  bool // another ccs is reading: nothing was done
	Took  time.Duration
}

// forgotten: a damaged month was started again, so everything is to be read
// again.
var forgotten atomic.Bool

func forgetRead() {
	forgotten.Store(true)
	os.Remove(readPath())
}

// Forget makes the next Read go over every transcript again. It adds
// nothing twice.
func Forget() error {
	err := os.Remove(readPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// Read brings the record up to date with the transcripts, one process at a
// time. stop, if given, is asked between transcripts.
func Read(stop func() bool) (ReadResult, error) {
	start := time.Now()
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
	var st readState
	if err := state.ReadRecord(readPath(), &st); state.Unreadable(err) {
		return res, err
	}
	res.First = len(st.Files) == 0
	if st.Version != readVersion || st.Files == nil {
		st = readState{Version: readVersion, Files: map[string]fileRead{}}
	}
	forgotten.Store(false)

	files := transcript.AskFiles()
	var todo []string
	for p, info := range files {
		if was, ok := st.Files[p]; !ok || was.Size != info.Size() || was.Mod != info.ModTime().UnixNano() {
			todo = append(todo, p)
		}
	}
	gone := false
	for p := range st.Files {
		if _, ok := files[p]; !ok {
			delete(st.Files, p)
			gone = true
		}
	}
	if len(todo) == 0 && !gone {
		return res, nil
	}
	slices.SortFunc(todo, func(a, b string) int { // the latest first: what's most likely to be looked for
		return cmp.Or(files[b].ModTime().Compare(files[a].ModTime()), cmp.Compare(a, b))
	})

	type read struct {
		path string
		now  fileRead
		ds   []Decision
	}
	jobs, results := make(chan string), make(chan read)
	was := make(map[string]fileRead, len(todo)) // the workers', as the collector writes st
	for _, p := range todo {
		was[p] = st.Files[p]
	}
	var wg sync.WaitGroup
	for range readWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for p := range jobs {
				if ds, now, err := readFile(p, files[p], was[p]); err == nil {
					results <- read{p, now, ds}
				} // else it's tried again next time
			}
		}()
	}
	quit := make(chan struct{})
	go func() {
		defer func() { close(jobs); wg.Wait(); close(results) }()
		for _, p := range todo {
			if stop != nil && stop() {
				return
			}
			select {
			case jobs <- p:
			case <-quit:
				return
			}
		}
	}()

	var batch []Decision
	done := map[string]fileRead{}
	last := time.Now()
	var failed error
	flush := func(end bool) {
		if failed != nil {
			return
		}
		n, err := Add(batch...)
		if err != nil {
			failed = err // what was read isn't kept, so neither is how far
			close(quit)
			return
		}
		res.Added += n
		for p, f := range done {
			st.Files[p] = f
		}
		res.Files += len(done)
		found := len(batch) > 0
		batch, last = nil, time.Now()
		clear(done)
		if forgotten.Load() {
			return // read.json is gone, for the next run to start over
		}
		if end && !found && !gone && !res.First && savedLately() {
			return // only how far it got changed: reading that little again costs nothing
		}
		if err := state.SaveRecord(readPath(), st); err != nil {
			state.LogActivity("decisions: how far the transcripts were read wasn't saved: %v", err)
		}
	}
	for r := range results {
		batch = append(batch, r.ds...)
		done[r.path] = r.now
		if len(done) >= batchFiles || time.Since(last) > batchEvery {
			flush(false)
		}
	}
	flush(true)
	res.Took = time.Since(start)
	return res, failed
}

// savedLately: read.json was written within quietSave.
func savedLately() bool {
	info, err := os.Stat(readPath())
	return err == nil && time.Since(info.ModTime()) < quietSave
}

// readFile is the decisions in what was added to the transcript at path
// since was, and how far that got.
func readFile(path string, info fs.FileInfo, was fileRead) (ds []Decision, now fileRead, err error) {
	defer func() { // a transcript that breaks the parser is left out, not fatal
		if r := recover(); r != nil {
			transcript.RecoverWorkerValue(r)
			ds, now, err = nil, fileRead{Size: info.Size(), Mod: info.ModTime().UnixNano(), At: info.Size(), Name: was.Name, Cwd: was.Cwd}, nil
		}
	}()
	from := was.At
	if info.Size() < was.Size || from > info.Size() { // ccs prune rewrote it
		from = 0
	}
	s, err := transcript.ReadAsks(path, from)
	if err != nil {
		return nil, now, err
	}
	now = fileRead{Size: info.Size(), Mod: info.ModTime().UnixNano(), At: s.Resume, Name: was.Name, Cwd: was.Cwd}
	c := s.Conv
	if c == nil {
		return nil, now, nil
	}
	if c.IsCustomTitle || was.Name == "" && (c.Title != "" || len(c.Messages) > 0) {
		now.Name = transcript.ShortTopic(*c)
	}
	now.Cwd = cmp.Or(c.Cwd, was.Cwd)
	for i, a := range c.Asks {
		if !a.Answered || a.Failed {
			continue
		}
		at := s.Around[i]
		session := *c
		session.Title, session.Cwd = now.Name, now.Cwd
		if at.From != "" && at.From != c.SessionID {
			if transcript.TranscriptPath(at.From) != "" {
				continue // a branch's copy: its own transcript has it
			}
			session.SessionID = at.From
		}
		ds = append(ds, fromAsk(&session, a, at)...)
	}
	if len(c.Asks) == 0 { // most have none: only how far
		now.Name = Cut(now.Name, 120)
	}
	return ds, now, nil
}
