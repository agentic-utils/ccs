package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
)

// KeyLayout is the current shortcut layout. The TUI keeps migration
// messages for users who have seen earlier layouts.
const KeyLayout = 10

// NewSettings is for first writes only. An existing settings object
// without auto_update or key_layout belongs to an older installation,
// even if it is otherwise empty. Preserve that distinction when only
// one preference is written, including from outside the TUI.
func NewSettings() map[string]json.RawMessage {
	return map[string]json.RawMessage{
		"auto_update": json.RawMessage("false"),
		"key_layout":  json.RawMessage(strconv.Itoa(KeyLayout)),
	}
}

// WithSettingsLock serialises the whole read, merge and replacement.
// A rename alone cannot prevent two CCS processes losing a choice.
func WithSettingsLock(edit func() error) error {
	if err := os.MkdirAll(filepath.Dir(SettingsPath), 0700); err != nil {
		return err
	}
	unlock, err := LockRecord(SettingsPath + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	return edit()
}

// SetPreference changes only one key, preserving the most recent choices
// from other windows, and first-write defaults for a new settings file.
func SetPreference(key string, value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return WithSettingsLock(func() error {
		var raw map[string]json.RawMessage
		if err := ReadRecord(SettingsPath, &raw); Unreadable(err) {
			return err
		}
		if raw == nil {
			raw = NewSettings()
		}
		raw[key] = encoded
		data, err := json.Marshal(raw)
		if err != nil {
			return err
		}
		return ReplaceRecord(SettingsPath, data, &map[string]json.RawMessage{})
	})
}
