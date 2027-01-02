package transcript

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// The bin: where a deleted conversation waits, whole, until BinKeep has
// passed. Each deletion is a folder of its own (binEntryName) holding what
// was moved and meta.json, which says where each part goes back to.

// BinKeep is how long the bin keeps a deleted conversation: 30 days, or
// bin_days in settings.json.
func BinKeep() time.Duration { return time.Duration(state.BinDays()) * 24 * time.Hour }

// BinDir is beside the projects folder, never in it: nothing in the projects
// folder is safe from Claude Code's own clean-up, and beside it is the same
// disk, so a move there is a rename. Symlinks are followed for that reason.
// Stubbed in tests.
var BinDir = func() string {
	root := GetProjectsDir()
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	return filepath.Join(filepath.Dir(root), "ccs-bin")
}

// binEntryName is an entry's folder: when it was deleted, then the session.
// Nothing else in the bin is ever read or removed.
var binEntryName = regexp.MustCompile(`^\d{8}T\d{6}\.\d{9}-[A-Za-z0-9_-]+$`)

// BinPart is one file or folder of a deleted conversation.
type BinPart struct {
	Name string `json:"name"` // in the entry's folder
	From string `json:"from"` // where it was
}

// BinEntry is one deleted conversation.
type BinEntry struct {
	SessionID string    `json:"session_id"`
	Topic     string    `json:"topic"`
	Cwd       string    `json:"cwd"`
	Size      int64     `json:"size"` // the transcripts'
	Deleted   time.Time `json:"deleted"`
	Parts     []BinPart `json:"parts"`
	// Shrunk is set on a conversation's original, kept when it was shrunk
	// (^X X): the file that took its place. Nothing was deleted.
	Shrunk *FileStamp `json:"shrunk,omitempty"`
	Dir    string     `json:"-"`
}

// FileStamp tells whether a file is still as it was.
type FileStamp struct {
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time"`
}

// Expires is when the bin empties itself of e.
func (e BinEntry) Expires() time.Time {
	if e.Shrunk != nil {
		return e.Deleted.Add(OriginalKeep)
	}
	return e.Deleted.Add(BinKeep())
}

// ErrNotInBin: the entry isn't there any more.
var ErrNotInBin = errors.New("it isn't in the bin any more")

// withBin runs f holding the bin's lock, so two ccs processes never move the
// same conversation at once.
func withBin(f func(dir string) error) error {
	dir := BinDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	return f(dir)
}

// sessionParts is everything Claude Code keeps for conv in the projects
// folder: its transcript, any copy of it under another project folder (which
// would otherwise take its place in the list), and beside each the folder of
// its subagents and saved tool output.
func sessionParts(conv Conversation) (files, dirs []string) {
	id := conv.SessionID
	files = []string{conv.FilePath}
	if filepath.Base(conv.FilePath) == id+".jsonl" {
		root := GetProjectsDir()
		entries, _ := os.ReadDir(root)
		for _, e := range entries {
			if p := filepath.Join(root, e.Name(), id+".jsonl"); !HiddenProjectDir(e.Name()) && !slices.Contains(files, p) {
				if info, err := os.Lstat(p); err == nil && info.Mode().IsRegular() {
					files = append(files, p)
				}
			}
		}
	}
	for _, f := range files {
		d := strings.TrimSuffix(f, ".jsonl")
		if info, err := os.Lstat(d); d != f && err == nil && info.IsDir() {
			dirs = append(dirs, d)
		}
	}
	return files, dirs
}

// BinConversation moves a Claude conversation into the bin. Nothing is copied:
// if any part can't be moved, those that were go back and it fails.
func BinConversation(conv Conversation, now time.Time, checkClosed func(string) error) (e BinEntry, err error) {
	if conv.SessionID == "" || conv.FilePath == "" {
		return e, errors.New("it has no transcript")
	}
	err = withBin(func(dir string) error {
		files, dirs := sessionParts(conv)
		e = BinEntry{SessionID: conv.SessionID, Topic: ShortTopic(conv), Cwd: conv.Cwd, Deleted: now}
		for i, f := range files {
			info, err := os.Stat(f)
			if err != nil {
				return err
			}
			e.Size += info.Size()
			e.Parts = append(e.Parts, BinPart{fmt.Sprintf("transcript-%d", i), f})
		}
		for i, d := range dirs {
			e.Parts = append(e.Parts, BinPart{fmt.Sprintf("folder-%d", i), d})
		}
		e.Dir = filepath.Join(dir, now.UTC().Format("20060102T150405.000000000")+"-"+safeID(conv.SessionID))
		if err := os.Mkdir(e.Dir, 0o700); err != nil {
			return err
		}
		// What it is goes first: a crash part way leaves an entry that says
		// where its parts belong.
		meta, err := json.Marshal(e)
		if err == nil {
			err = os.WriteFile(filepath.Join(e.Dir, "meta.json"), meta, 0o600)
		}
		if err == nil && checkClosed != nil {
			err = checkClosed(conv.SessionID)
		}
		var moved []BinPart
		for _, p := range e.Parts {
			if err != nil {
				break
			}
			to := filepath.Join(e.Dir, p.Name)
			if err = os.Rename(p.From, to); err == nil {
				moved = append(moved, p)
			}
		}
		if err == nil {
			for _, p := range e.Parts[:len(files)] { // the folder keeps others out; so does each transcript
				os.Chmod(filepath.Join(e.Dir, p.Name), 0o600)
			}
			return nil
		}
		for _, p := range moved {
			if back := os.Rename(filepath.Join(e.Dir, p.Name), p.From); back != nil {
				return fmt.Errorf("%w (and part of it is still in %s: %v)", err, e.Dir, back)
			}
		}
		os.RemoveAll(e.Dir)
		return err
	})
	return e, err
}

// safeID is id as part of a file name.
func safeID(id string) string {
	return regexp.MustCompile(`[^A-Za-z0-9_-]`).ReplaceAllString(id, "_")
}

// Bin lists what's in the bin, the latest deletion first.
func Bin() ([]BinEntry, error) { return readBin(BinDir()) }

func readBin(dir string) ([]BinEntry, error) {
	names, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []BinEntry
	for _, n := range names {
		if !n.IsDir() || !binEntryName.MatchString(n.Name()) {
			continue
		}
		e := BinEntry{Dir: filepath.Join(dir, n.Name())}
		b, err := os.ReadFile(filepath.Join(e.Dir, "meta.json"))
		if err != nil || json.Unmarshal(b, &e) != nil || !slices.ContainsFunc(e.Parts, e.has) {
			continue
		}
		e.Topic, e.Cwd = CleanText(e.Topic), CleanText(e.Cwd)
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b BinEntry) int { return b.Deleted.Compare(a.Deleted) })
	return out, nil
}

// has reports whether part p is in the entry's folder.
func (e BinEntry) has(p BinPart) bool {
	if p.Name != filepath.Base(p.Name) {
		return false
	}
	_, err := os.Lstat(filepath.Join(e.Dir, p.Name))
	return err == nil
}

// Restore puts e back where it was. It never writes over anything: a
// conversation with that id there already stays, and e stays in the bin.
func (e BinEntry) Restore(checkClosed func(string) error) error {
	if e.Shrunk != nil {
		return e.unshrink(checkClosed)
	}
	return withBin(func(string) error {
		var parts []BinPart
		for _, p := range e.Parts {
			if e.has(p) {
				parts = append(parts, p)
			}
		}
		if len(parts) == 0 {
			return ErrNotInBin
		}
		for _, p := range parts {
			if _, err := os.Lstat(p.From); err == nil {
				return fmt.Errorf("%s is there already", p.From)
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		var done []BinPart
		for i := len(parts) - 1; i >= 0; i-- { // folders first, so a transcript never shows without its subagents
			p := parts[i]
			err := os.MkdirAll(filepath.Dir(p.From), 0o700)
			if err == nil {
				err = os.Rename(filepath.Join(e.Dir, p.Name), p.From)
			}
			if err != nil {
				for _, d := range done {
					os.Rename(d.From, filepath.Join(e.Dir, d.Name))
				}
				return err
			}
			done = append(done, p)
		}
		return os.RemoveAll(e.Dir) // only meta.json is left
	})
}

// Erase deletes e for good.
func (e BinEntry) Erase() error {
	return withBin(e.eraseLocked)
}

func (e BinEntry) eraseLocked(dir string) error {
	if filepath.Dir(e.Dir) != dir || !binEntryName.MatchString(filepath.Base(e.Dir)) {
		return fmt.Errorf("%s isn't in the bin", e.Dir)
	}
	if _, err := os.Lstat(e.Dir); errors.Is(err, fs.ErrNotExist) {
		return ErrNotInBin
	}
	return os.RemoveAll(e.Dir)
}

// SweepBin deletes expired entries and the oldest originals past OriginalsMax.
// Decide and erase under one lock. Otherwise a concurrent restore can remove
// the newest original while we are counting it against an older one.
func SweepBin(now time.Time) {
	err := withBin(func(dir string) error {
		entries, err := readBin(dir)
		if err != nil {
			return err
		}
		var originals int64
		haveOriginal := false
		for _, e := range entries {
			expired := !now.Before(e.Expires())
			if e.Shrunk != nil && !expired {
				originals += e.Size
				if !haveOriginal || originals <= OriginalsMax {
					haveOriginal = true
					continue // always keep the newest original, however big
				}
			} else if !expired {
				continue
			}
			err := e.eraseLocked(dir)
			state.LogActivity("bin: emptied of %s, deleted %s: %v", e.SessionID, e.Deleted.Format(time.DateOnly), state.ErrOrOK(err))
		}
		return nil
	})
	if err != nil {
		state.LogActivity("bin: can't be read: %v", err)
	}
}
