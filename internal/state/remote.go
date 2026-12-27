package state

import (
	"encoding/json"
	"fmt"
	"os"
)

// RemoteControlKey is the settings.json key for ^T V: Claude Code sessions
// ccs starts or resumes get Remote Control on, under their ccs name.
const RemoteControlKey = "remote_control"

// RemoteControl reports whether ^T V is on. Off unless chosen.
func RemoteControl() bool {
	b, err := os.ReadFile(SettingsPath)
	if err != nil {
		return false
	}
	var s map[string]json.RawMessage
	if json.Unmarshal(b, &s) != nil {
		return false
	}
	var on bool
	return json.Unmarshal(s[RemoteControlKey], &on) == nil && on
}

// SetRemoteControl writes RemoteControlKey into settings.json, keeping every
// other key as it is.
func SetRemoteControl(on bool) error {
	return WithSettingsLock(func() error {
		var raw map[string]json.RawMessage
		if b, err := os.ReadFile(SettingsPath); err == nil {
			if err := json.Unmarshal(b, &raw); err != nil {
				return fmt.Errorf("decode %s: %w", SettingsPath, err)
			}
			if raw == nil {
				return fmt.Errorf("decode %s: expected a JSON object, got null", SettingsPath)
			}
		} else if !os.IsNotExist(err) {
			return err
		} else {
			raw = NewSettings()
		}
		raw[RemoteControlKey], _ = json.Marshal(on)
		data, err := json.Marshal(raw)
		if err != nil {
			return err
		}
		return ReplaceRecord(SettingsPath, data, &map[string]json.RawMessage{})
	})
}

// RemoteControlArgs are the claude flags that turn Remote Control on under
// name: `--remote-control <name>`. The name has to be given here: Claude
// Code ignores the session's --name or /rename title for Remote Control when
// it has suppressed the conversation's history (one started under another
// organisation, say after a cswap switch), and falls back to
// <hostname>-<random words> or a title made from a message. An explicit
// Remote Control name is the one thing it always uses. Nil when neither on
// (ask for it) nor RemoteControl() is set, or name isn't a session name.
func RemoteControlArgs(name string, on bool) []string {
	if !SessionName.MatchString(name) || !(on || RemoteControl()) {
		return nil
	}
	return []string{"--remote-control", name}
}
