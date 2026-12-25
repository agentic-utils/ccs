package state

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
)

// ccs's records are the JSON files it reads, changes and writes back whole:
// who launched whom, the lists, the claims, the settings. One that can't be
// parsed reads as empty, so writing it back would lose everything in it.
// Every record is therefore read with ReadRecord and written with SaveRecord
// (or ReplaceRecord), which keeps a damaged file aside before replacing it and
// never replaces one it can't read. Caches GitHub can fill again, and files
// nothing reads back, don't need it.

// ErrDamaged: the file was read but isn't the JSON it should be.
var ErrDamaged = errors.New("damaged")

// ErrNotReplaced: the file there now was left as it is, since it couldn't be
// read, or is damaged and couldn't be kept aside. It may hold the only copy.
var ErrNotReplaced = errors.New("not replaced")

// damagedKeep is how many damaged copies of one file are kept, the newest.
const damagedKeep = 5

// damagedMark is what a kept copy's name has after the file's own.
const damagedMark = ".damaged-"

// unread is each record this process last failed to read (not for want of a
// file), with why: what it would write then was made from nothing, so
// SaveRecord refuses until a read works.
var unread sync.Map

// ReadRecord reads the record at path into v. No file yet, or an empty one,
// is no error and leaves v as it was. One that can't be parsed is ErrDamaged,
// with whatever could be read of it in v; any other error means the file
// couldn't be read at all (Unreadable), and says nothing about what it holds.
func ReadRecord(path string, v any) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		unread.Delete(path)
		return nil
	}
	if err != nil {
		unread.Store(path, err)
		return err
	}
	unread.Delete(path)
	return parseRecord(path, data, v)
}

func parseRecord(path string, data []byte, v any) error {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%s is %w: %v", path, ErrDamaged, err)
	}
	return nil
}

// Unreadable: err, from ReadRecord, says the file couldn't be read, so
// nothing may be written over it. A damaged one may be: it's kept aside.
func Unreadable(err error) bool { return err != nil && !errors.Is(err, ErrDamaged) }

// SaveRecord writes v to path as JSON, whole, as ReplaceRecord does; the file
// there now is damaged when it doesn't parse as v's type.
func SaveRecord(path string, v any) error {
	data, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	return ReplaceRecord(path, data, reflect.New(reflect.TypeOf(v)).Interface())
}

// ReplaceRecord writes data to path through a unique temp file and a rename.
// The file there now is looked at first: one that doesn't parse into as (a
// new value of the type path holds) is copied aside (KeepDamaged), and one
// that can't be read, or can't be kept, stays and is the error.
func ReplaceRecord(path string, data []byte, as any) error {
	err := replaceRecord(path, data, as)
	if err != nil {
		logOnce(path, "%s not written: %v", filepath.Base(path), err)
	}
	return err
}

func replaceRecord(path string, data []byte, as any) error {
	if err, ok := unread.Load(path); ok {
		return fmt.Errorf("%w, as it couldn't be read: %w", ErrNotReplaced, err.(error))
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	old, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w, as it can't be read: %w", ErrNotReplaced, err)
	}
	if err := parseRecord(path, old, as); err != nil {
		kept, kerr := keepAside(path, old)
		if kerr != nil {
			return fmt.Errorf("%w: %v, and couldn't be kept aside: %w", ErrNotReplaced, err, kerr)
		}
		LogActivity("%v: kept as %s, and a new one started", err, kept)
		tellDamaged(path, kept)
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// KeepCopy keeps a copy of the record at path as a damaged one is kept, for a
// good file about to be rewritten from a damaged one (the lists' notes, once
// lists.json is lost). No file is nothing to keep.
func KeepCopy(path string) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) || err == nil && len(data) == 0 {
		return nil
	}
	if err != nil {
		return err
	}
	kept, err := keepAside(path, data)
	if err == nil {
		LogActivity("%s: a copy kept as %s", filepath.Base(path), kept)
	}
	return err
}

// keepAside writes data beside path as <name>.damaged-<UTC time>, never over
// an earlier one, then drops all but the newest damagedKeep.
func keepAside(path string, data []byte) (string, error) {
	stamp := path + damagedMark + time.Now().UTC().Format("20060102T150405.000000Z")
	kept := stamp
	f, err := os.OpenFile(kept, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	for n := 2; errors.Is(err, fs.ErrExist) && n < 100; n++ {
		kept = fmt.Sprintf("%s-%02d", stamp, n)
		f, err = os.OpenFile(kept, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	}
	if err != nil {
		return "", err
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(kept)
		return "", err
	}
	all := damagedCopies(path)
	for _, old := range all[:max(len(all)-damagedKeep, 0)] {
		os.Remove(old)
	}
	return kept, nil
}

// damagedCopies is the copies of path kept aside, oldest first. Listed, not
// globbed: the folder's own name may hold a glob character.
func damagedCopies(path string) []string {
	entries, _ := os.ReadDir(filepath.Dir(path))
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), filepath.Base(path)+damagedMark) {
			out = append(out, filepath.Join(filepath.Dir(path), e.Name()))
		}
	}
	slices.Sort(out) // the time in the name sorts
	return out
}

// loggedOnce is what logOnce has said, so a record saved every few seconds
// doesn't fill the log.
var loggedOnce sync.Map

func logOnce(path, format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	if was, ok := loggedOnce.Swap(path, line); !ok || was != line {
		LogActivity("%s", line)
	}
}

// Damaged is a record that was damaged: where it belongs, and where the
// damaged file is kept.
type Damaged struct{ Path, Kept string }

// recordHolds says what a record holds, in the user's words.
var recordHolds = map[string]string{
	"launch-parents.json":     "which session launched which",
	"lists.json":              "the sessions' todos and other lists",
	"list-blockers.json":      "what list items wait on",
	"list-notes.json":         "the notes on list items",
	"claims.json":             "which session owns each PR and Slack thread",
	"restart-claims.json":     "the claims of sessions being restarted",
	"depends.json":            "the order PRs must merge in",
	"messages.json":           "messages between sessions",
	"sessions.json":           "your pins, and which sessions you've read",
	"settings.json":           "your settings",
	"orchestrator.json":       "which session is the orchestrator",
	"session-accounts.json":   "the account each session runs on",
	"cloud-sessions.json":     "the cloud sessions",
	"waits.json":              "the sessions' wait-until marks",
	"child-notices.json":      "which orchestrators' notices are off",
	"pr-watch.json":           "what ccs watch knows of your PRs",
	"codex-exec-parents.json": "which session ran each codex exec",
	"oneshot-parents.json":    "which session started each one-shot run",
	"agy-print-runs.json":     "which agy conversations were one-shot runs",
	"sleep.json":              "when this machine slept",
	"usage.json":              "what each session used of Claude, which ccs adds up again by itself",
	"allowance.json":          "the allowance percentages ccs saw",
}

func (d Damaged) name() string {
	base := filepath.Base(d.Path)
	holds := recordHolds[base]
	if filepath.Base(filepath.Dir(d.Path)) == "decisions" {
		holds = "the decisions of one month"
		if base == "read.json" {
			holds = "how far the transcripts were read for decisions"
		}
	}
	if holds != "" {
		return base + " (" + holds + ")"
	}
	return base
}

// Short is one line for a header.
func (d Damaged) Short() string { return filepath.Base(d.Path) + " was damaged and kept aside" }

// Text says what happened and how to get the old records back.
func (d Damaged) Text() string {
	return fmt.Sprintf("%s was damaged, so ccs started a new one. The damaged file is kept at %s. To get its records back, quit ccs, mend that file and copy it over %s.", d.name(), d.Kept, d.Path)
}

// OnDamaged tells the user of a damaged record at once, set by a command
// someone runs in a terminal. Nil everywhere else (hooks, ccs mcp, the list,
// which owns its screen): it waits in damagedNotesPath for TakeDamaged, and
// nothing is printed.
var OnDamaged func(Damaged)

// damagedNotesPath holds the damaged records no one has been told of yet, a
// JSON line each, beside the logs.
func damagedNotesPath() string { return filepath.Join(filepath.Dir(UpdateLogPath), "damaged.unseen") }

func tellDamaged(path, kept string) {
	d := Damaged{Path: path, Kept: kept}
	if OnDamaged != nil {
		OnDamaged(d)
		return
	}
	line, _ := json.Marshal(d)
	if err := AppendLines(damagedNotesPath(), append(line, '\n'), 1<<20); err != nil {
		LogActivity("%s: couldn't leave a note of it: %v", filepath.Base(path), err)
	}
}

// TakeDamaged is the damaged records the user hasn't been told of, each given
// out once whichever ccs asks first.
func TakeDamaged() []Damaged {
	path := damagedNotesPath()
	if _, err := os.Stat(path); err != nil {
		return nil // the usual case
	}
	mine := fmt.Sprintf("%s.%d-%d", path, os.Getpid(), time.Now().UnixNano())
	if os.Rename(path, mine) != nil {
		return nil // another ccs has it
	}
	defer os.Remove(mine)
	data, _ := os.ReadFile(mine)
	var out []Damaged
	for line := range bytes.Lines(data) {
		var d Damaged
		if json.Unmarshal(line, &d) == nil && d.Path != "" {
			out = append(out, d)
		}
	}
	return out
}
