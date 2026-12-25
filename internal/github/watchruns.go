package github

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// When ccs watch ran, so a reader of pr-events.jsonl can tell "nothing
// happened" from "nobody was watching" (the list's while-you-were-away
// summary). Each run records when it started and, every watchBeat, that it
// is still there. A Mac that slept through a run leaves no gap: nothing
// happened here meanwhile, and the next pass catches up on GitHub.

// WatchRun is one run of ccs watch: when it started and was last there.
type WatchRun struct {
	Start time.Time `json:"start"`
	Last  time.Time `json:"last"`
}

// WatchRuns is watch-runs.json: Since is when runs were first recorded, and
// nothing is known of any time before it.
type WatchRuns struct {
	Since time.Time  `json:"since"`
	Runs  []WatchRun `json:"runs"`
}

const (
	watchBeat    = time.Minute
	watchRunKeep = 30 * 24 * time.Hour
)

func watchRunsPath() string {
	return filepath.Join(filepath.Dir(state.SettingsPath), "watch-runs.json")
}

// LoadWatchRuns reads the runs; none recorded yet is a zero Since.
func LoadWatchRuns() (r WatchRuns) {
	state.ReadRecord(watchRunsPath(), &r)
	return r
}

// noteWatchRun records that the run begun at start is there at now. Only the
// one ccs watch that holds the lock writes it.
func noteWatchRun(start, now time.Time) error {
	r := LoadWatchRuns()
	if r.Since.IsZero() {
		r.Since = start
	}
	kept := r.Runs[:0]
	found := false
	for _, x := range r.Runs {
		if x.Start.Equal(start) {
			x.Last, found = now, true
		}
		if now.Sub(x.Last) < watchRunKeep {
			kept = append(kept, x)
		}
	}
	if !found {
		kept = append(kept, WatchRun{start, now})
	}
	r.Runs = kept
	return state.SaveRecord(watchRunsPath(), r)
}

// recordWatchRun notes the run now and every watchBeat until ctx ends, then
// once more. The returned func ends it.
func recordWatchRun(ctx context.Context) (end func()) {
	start := time.Now().Round(0).UTC()
	note := func() {
		if err := noteWatchRun(start, time.Now().Round(0).UTC()); err != nil {
			state.LogActivity("pr watch: its run isn't recorded: %v", err)
		}
	}
	note()
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(watchBeat)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				note()
				return
			case <-t.C:
				note()
			}
		}
	}()
	return func() { cancel(); <-done }
}

// Unwatched is how long in [from, to] no run of ccs watch covers, counting
// only gaps of at least short, and only the time since runs were recorded.
// A run seen within two beats of to is taken to be there still.
func (r WatchRuns) Unwatched(from, to time.Time, short time.Duration) time.Duration {
	if r.Since.IsZero() {
		return 0
	}
	if from.Before(r.Since) {
		from = r.Since
	}
	var total time.Duration
	gap := func(a, b time.Time) {
		if d := b.Sub(a); d >= short {
			total += d
		}
	}
	at := from
	for _, x := range r.Runs { // in the order they started: one runs at a time
		last := x.Last.Add(2 * watchBeat)
		if last.Before(at) || x.Start.After(to) {
			continue
		}
		if x.Start.After(at) {
			gap(at, x.Start)
		}
		if last.After(at) {
			at = last
		}
	}
	if at.Before(to) {
		gap(at, to)
	}
	return total
}

// tailBlock is how much of the events file is read at a time, from its end.
const tailBlock = 1 << 20

// EventsSince returns the lines of the events file at path that hold one of
// kinds, oldest first, reading back from its end only as far as a line
// written before from, and at most limit bytes: cut says the limit came
// first. No file is no lines.
func EventsSince(path string, from time.Time, limit int64, kinds ...string) (lines [][]byte, cut bool, err error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	pos, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, false, err
	}
	stop := max(pos-limit, 0)
	var rest []byte // the start of a line whose beginning is in the block before
	for pos > stop {
		n := min(int64(tailBlock), pos-stop)
		pos -= n
		buf := make([]byte, n, n+int64(len(rest)))
		if _, err := f.ReadAt(buf, pos); err != nil && err != io.EOF {
			return nil, false, err
		}
		buf = append(buf, rest...)
		for {
			i := bytes.LastIndexByte(buf, '\n')
			line := buf[i+1:]
			if i < 0 {
				if pos > 0 {
					rest = line
					break
				}
				rest = nil
			}
			if len(line) > 0 {
				if t, ok := writtenAt(line); ok && t.Before(from) {
					reverseLines(lines)
					return lines, false, nil
				}
				if holdsKind(line, kinds) {
					lines = append(lines, bytes.Clone(line))
				}
			}
			if i < 0 {
				break
			}
			buf = buf[:i]
		}
	}
	reverseLines(lines)
	return lines, pos > 0, nil
}

func reverseLines(l [][]byte) {
	for i, j := 0, len(l)-1; i < j; i, j = i+1, j-1 {
		l[i], l[j] = l[j], l[i]
	}
}

func holdsKind(line []byte, kinds []string) bool {
	for _, k := range kinds {
		if bytes.Contains(line, []byte(`"event":"`+k+`"`)) {
			return true
		}
	}
	return false
}

// writtenAt is when an events line was appended: its logged_at, the last
// field, else (an older ccs's line) its at.
func writtenAt(line []byte) (time.Time, bool) {
	for _, field := range []string{`"logged_at":"`, `"at":"`} {
		i := bytes.LastIndex(line, []byte(field))
		if field[1] == 'a' {
			i = bytes.Index(line, []byte(field)) // the first field
		}
		if i < 0 {
			continue
		}
		v := line[i+len(field):]
		if j := bytes.IndexByte(v, '"'); j > 0 {
			if t, err := time.Parse(time.RFC3339, string(v[:j])); err == nil {
				return t, true
			}
		}
	}
	return time.Time{}, false
}
