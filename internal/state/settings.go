package state

import (
	"encoding/json"
	"strconv"
)

// KeyLayout is the current shortcut layout. The TUI keeps migration
// messages for users who have seen earlier layouts.
const KeyLayout = 8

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
