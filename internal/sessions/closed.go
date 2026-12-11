package sessions

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// closedMark is a session ccs close set out to stop: its id, in the process
// it ran in (pid). RecordOpen leaves that process out of the open-sessions
// record, so a session that wouldn't stop is never offered for reopening
// after a restart as if it were open; the same id resumed in a new process
// (a restart) is recorded as usual.
type closedMark struct {
	PID int       `json:"pid"`
	At  time.Time `json:"at"`
}

// closedKeep is how long a mark is kept while its process still runs.
const closedKeep = 7 * 24 * time.Hour

// ClosedPath is closed-sessions.json beside the open-sessions record.
func ClosedPath() string {
	return filepath.Join(filepath.Dir(OpenRecordPath), "closed-sessions.json")
}

// withClosed runs f on the marks under closed-sessions.json's flock, saving
// them when f says they changed.
func withClosed(f func(map[string]closedMark) bool) error {
	path := ClosedPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	marks := readClosed()
	if !f(marks) {
		return nil
	}
	data, _ := json.Marshal(marks)
	return writeAtomic(path, data)
}

// readClosed is the marks as saved; none when there's no file.
func readClosed() map[string]closedMark {
	marks := map[string]closedMark{}
	if data, err := os.ReadFile(ClosedPath()); err == nil {
		json.Unmarshal(data, &marks)
	}
	if marks == nil {
		marks = map[string]closedMark{}
	}
	return marks
}

// writeAtomic writes data to path through a temp file of its own, so two
// writers never share one.
func writeAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), path)
	}
	if werr != nil {
		os.Remove(tmp.Name())
	}
	return werr
}

// markClosed notes that ccs close is stopping id in pid, then drops id from
// the open-sessions record as it stands, so the record never says it's open
// even if no ccs writes the record again before a restart.
func markClosed(name, id string, pid int) {
	err := withClosed(func(m map[string]closedMark) bool {
		m[id] = closedMark{PID: pid, At: time.Now()}
		return true
	})
	if err != nil {
		state.LogActivity("close %s: couldn't note it closed: %v", name, err)
	}
	data, err := os.ReadFile(OpenRecordPath)
	var rec OpenRecord
	if err != nil || json.Unmarshal(data, &rec) != nil || !slices.Contains(rec.Sessions, id) {
		return
	}
	rec.Sessions = slices.DeleteFunc(rec.Sessions, func(s string) bool { return s == id })
	delete(rec.Procs, id)
	data, _ = json.Marshal(rec)
	if err := writeAtomic(OpenRecordPath, data); err != nil {
		state.LogActivity("close %s: couldn't drop it from the open-sessions record: %v", name, err)
		return
	}
	state.LogActivity("close %s: dropped from the open-sessions record", name)
}

// openNow is live less the processes ccs close set out to stop. Marks whose
// process isn't that session's any more (exited, or the id resumed
// elsewhere), or older than closedKeep, are dropped.
func openNow(live map[string]int, marks map[string]closedMark) []string {
	stale := false
	ids := make([]string, 0, len(live))
	for id, pid := range live {
		if m, ok := marks[id]; ok && m.PID == pid && time.Since(m.At) < closedKeep {
			continue
		}
		ids = append(ids, id)
	}
	for id, m := range marks {
		if live[id] != m.PID || time.Since(m.At) >= closedKeep {
			stale = true
		}
	}
	if stale {
		withClosed(func(m map[string]closedMark) bool {
			changed := false
			for id, c := range m {
				if live[id] != c.PID || time.Since(c.At) >= closedKeep {
					delete(m, id)
					changed = true
				}
			}
			return changed
		})
	}
	slices.Sort(ids)
	return ids
}

// closedNamesPath is closed-names.json beside the open-sessions record: the
// names ccs close was asked to close when nothing by that name ran (its
// process had already gone, as when its tmux server was killed first), each
// with when. A reopen offer drops a session of that name whose last message
// came before it (ClosedByName).
func closedNamesPath() string {
	return filepath.Join(filepath.Dir(OpenRecordPath), "closed-names.json")
}

// markClosedName records that ccs close was asked to close name while
// nothing by that name ran, so a session that went before isn't offered for
// reopening. Marks older than closedKeep are dropped as it writes.
func markClosedName(name string) {
	path := closedNamesPath()
	if os.MkdirAll(filepath.Dir(path), 0o700) != nil {
		return
	}
	lock, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX) != nil {
		return
	}
	names := readClosedNames()
	for n, at := range names {
		if time.Since(at) >= closedKeep {
			delete(names, n)
		}
	}
	names[name] = time.Now()
	data, _ := json.Marshal(names)
	if err := writeAtomic(path, data); err != nil {
		state.LogActivity("close %s: couldn't note it closed: %v", name, err)
		return
	}
	state.LogActivity("close %s: not running; noted closed, so it isn't offered for reopening", name)
}

func readClosedNames() map[string]time.Time {
	names := map[string]time.Time{}
	if data, err := os.ReadFile(closedNamesPath()); err == nil {
		json.Unmarshal(data, &names)
	}
	if names == nil {
		names = map[string]time.Time{}
	}
	return names
}

// ClosedByName says whether ccs close was asked to close a session called
// name after last (its last message; zero when not known) and within
// closedKeep, so it isn't to be reopened. A session of the same name that ran
// again after the close has a later last message and isn't matched.
func ClosedByName(name string, last time.Time) bool {
	if name == "" {
		return false
	}
	at, ok := readClosedNames()[name]
	return ok && time.Since(at) < closedKeep && (last.IsZero() || at.After(last))
}

// ClosedID says whether ccs close set out to stop session id, in any process.
func ClosedID(id string) bool {
	_, ok := readClosed()[id]
	return ok
}

// notRunning is the error for closing name when no session by that name
// runs. It notes the name closed (markClosedName): the caller meant it to
// stop, so it is never offered for reopening. A launch of name still
// starting (stopped at a question before it registered) is said instead,
// and nothing is noted: it may still come up.
func notRunning(name string) error {
	if tty := startingOn(name); tty != "" {
		return errStarting(name, tty)
	}
	markClosedName(name)
	return fmt.Errorf("no running session named %s", name)
}
