package state

import (
	"encoding/json"
	"os"
)

// WatchStreamsKey is the settings.json key that makes ccs watch --streams
// the default. GitHub Event Streams are a public preview not every account
// has, so it is off unless chosen; --streams=false still turns it off for
// one run.
const WatchStreamsKey = "watch_streams"

// WatchStreams reports whether WatchStreamsKey is set to true.
func WatchStreams() bool {
	b, err := os.ReadFile(SettingsPath)
	if err != nil {
		return false
	}
	var s map[string]json.RawMessage
	if json.Unmarshal(b, &s) != nil {
		return false
	}
	var on bool
	return json.Unmarshal(s[WatchStreamsKey], &on) == nil && on
}
