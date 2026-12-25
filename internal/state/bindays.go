package state

import (
	"encoding/json"
	"os"
)

// BinDaysKey is the settings.json key for how many days the bin keeps a
// deleted conversation; only the user writes it.
const BinDaysKey = "bin_days"

const defaultBinDays = 30

// BinDays is BinDaysKey, or 30 when it is missing or isn't a whole number of
// days above 0: a mistake there never empties the bin early.
func BinDays() int {
	b, err := os.ReadFile(SettingsPath)
	if err != nil {
		return defaultBinDays
	}
	var s map[string]json.RawMessage
	if json.Unmarshal(b, &s) != nil {
		return defaultBinDays
	}
	var days int
	if json.Unmarshal(s[BinDaysKey], &days) != nil || days < 1 || days > 36500 {
		return defaultBinDays
	}
	return days
}
