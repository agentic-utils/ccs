package sessions

import (
	"encoding/json"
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
