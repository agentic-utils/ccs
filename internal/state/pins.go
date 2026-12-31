package state

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"slices"
)

// MovePin gives session from's pin (^X P, in MarksPath) to session to, in its
// place among the others, for a session that carries on under a new id. It
// reports whether from was pinned. The rest of the file, which tui's
// sessionMarks owns, is written back as it was.
func MovePin(from, to string) (bool, error) {
	if from == "" || to == "" || from == to {
		return false, nil
	}
	path := MarksPath
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return false, nil // nothing was ever pinned
	}
	unlock, err := LockRecord(path + ".lock")
	if err != nil {
		return false, err
	}
	defer unlock()
	marks := map[string]json.RawMessage{}
	if err := ReadRecord(path, &marks); err != nil {
		return false, err
	}
	var pins []string
	if raw := marks["pinned"]; raw != nil {
		if err := json.Unmarshal(raw, &pins); err != nil {
			return false, err
		}
	}
	i := slices.Index(pins, from)
	if i < 0 {
		return false, nil
	}
	if slices.Contains(pins, to) {
		pins = slices.Delete(pins, i, i+1)
	} else {
		pins[i] = to
	}
	if marks["pinned"], err = json.Marshal(pins); err != nil {
		return false, err
	}
	data, err := json.Marshal(marks)
	if err != nil {
		return false, err
	}
	return true, ReplaceRecord(path, data, &map[string]json.RawMessage{})
}
