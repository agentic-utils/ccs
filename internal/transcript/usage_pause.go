package transcript

import (
	"regexp"
	"strings"
	"time"
)

const usageGrace = 5 * time.Minute

// Claude labels several kinds of 429 alike. Only a usage-limit notice
// with an explicit clock and zone gives us a deadline.
var usageNotice = regexp.MustCompile(`(?i)hit your [^\n]{0,100}limit[^\n]{0,100}resets? (?:([a-z]{3,9} [0-9]{1,2}) at )?([0-9]{1,2}(?::[0-9]{2})?[ap]m) \(([a-z_+-]+(?:/[a-z_+-]+)*)\)`)

func usageReset(raw *RawMessage) time.Time {
	if raw.Error != "rate_limit" {
		return time.Time{}
	}
	m := usageNotice.FindStringSubmatch(extractText(raw.Message.Content))
	if m == nil {
		return time.Time{}
	}
	at, err := time.Parse(time.RFC3339Nano, raw.Timestamp)
	if err != nil {
		return time.Time{}
	}
	loc, err := time.LoadLocation(m[3])
	if err != nil {
		return time.Time{}
	}
	at = at.In(loc)
	layout := "3pm"
	if strings.Contains(m[2], ":") {
		layout = "3:04pm"
	}
	clock, err := time.Parse(layout, strings.ToLower(m[2]))
	if err != nil {
		return time.Time{}
	}
	year, month, day := at.Date()
	if m[1] != "" {
		date, err := time.Parse("Jan 2", m[1])
		if err != nil {
			date, err = time.Parse("January 2", m[1])
			if err != nil {
				return time.Time{}
			}
		}
		month, day = date.Month(), date.Day()
		if month < at.Month() {
			year++
		}
	}
	reset := time.Date(year, month, day, clock.Hour(), clock.Minute(), 0, 0, loc)
	if m[1] == "" && reset.Before(at.Truncate(time.Minute)) {
		reset = reset.AddDate(0, 0, 1)
	}
	if reset.Before(at.Truncate(time.Minute)) || reset.Sub(at) > 8*24*time.Hour {
		return time.Time{}
	}
	return reset
}

// UsagePaused gives Claude five minutes to resume before ordinary stall
// checks take over. The displayed clock is rounded to the minute.
func (c *Conversation) UsagePaused(now time.Time) bool {
	return c.Kind == "" && !c.UsageReset.IsZero() && now.Before(c.UsageReset.Add(usageGrace))
}

// UsagePauseText describes a forecast. Automatic continuation can be disabled.
func UsagePauseText(reset, now time.Time) string {
	if !now.Before(reset) {
		return "usage limit reset, waiting for Claude to resume"
	}
	layout := "15:04"
	if reset.Local().YearDay() != now.Local().YearDay() {
		layout = "Mon 2 Jan 15:04"
	}
	return "paused by the usage limit, expected to resume " + reset.Local().Format(layout)
}
