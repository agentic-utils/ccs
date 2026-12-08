package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
)

// wait_until and `ccs wait-until`: a session says it is waiting on purpose
// until a time (a dated check-in, a reply due tomorrow), so triage reports
// it waiting_on_external and ccs watch stops calling it done or stalled
// until then. A pending ScheduleWakeup or CronCreate says the same without
// a mark (transcript.PendingSchedules).

// waitMark is one session's mark: until when, why, and its name when set.
type waitMark struct {
	Until time.Time `json:"until"`
	Why   string    `json:"why,omitempty"`
	Name  string    `json:"name,omitempty"`
	At    time.Time `json:"at"`
}

// waitMax is the furthest ahead a mark may be.
const waitMax = 30 * 24 * time.Hour

// waitWhyRunes caps a mark's reason.
const waitWhyRunes = 200

// waitsPath is waits.json beside the settings: each mark by session id.
var waitsPath = func() string { return filepath.Join(filepath.Dir(state.SettingsPath), "waits.json") }

// withWaits reads and, when f says so, writes waits.json under a flock;
// marks that have passed are dropped on every write.
func withWaits(now time.Time, f func(w map[string]waitMark) bool) error {
	path := waitsPath()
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
	w := readWaits()
	if !f(w) {
		return nil
	}
	for id, m := range w {
		if !m.Until.After(now) {
			delete(w, id)
		}
	}
	return github.WriteJSON(path, w)
}

func readWaits() map[string]waitMark {
	w := map[string]waitMark{}
	if data, err := os.ReadFile(waitsPath()); err == nil {
		json.Unmarshal(data, &w)
	}
	if w == nil {
		w = map[string]waitMark{}
	}
	return w
}

// activeWaits is every mark still ahead of now, by session id.
func activeWaits(now time.Time) map[string]waitMark {
	w := readWaits()
	for id, m := range w {
		if !m.Until.After(now) {
			delete(w, id)
		}
	}
	return w
}

// setWait marks session id as waiting until `until`; a zero until clears it.
func setWait(id, name string, until time.Time, why string, now time.Time) error {
	if id == "" {
		return errors.New("no session to mark")
	}
	return withWaits(now, func(w map[string]waitMark) bool {
		if until.IsZero() {
			delete(w, id)
		} else {
			w[id] = waitMark{Until: until, Why: cut(strings.Join(strings.Fields(why), " "), waitWhyRunes), Name: name, At: now}
		}
		return true
	})
}

var (
	daysRe    = regexp.MustCompile(`^(\d+)d$`)
	dateWord  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	clockWord = regexp.MustCompile(`^\d{1,2}:\d{2}$`)
)

// parseUntil reads a mark's time, relative to now (local time): a duration
// (90m, 2h, 3d), an RFC3339 time, a date and time (2026-12-10 14:00 or
// 2026-12-10T14:00), a date alone (09:00 that day), or a time of day alone
// (today, else tomorrow once it has passed). It must be ahead of now and at
// most waitMax away.
func parseUntil(s string, now time.Time) (time.Time, error) {
	s = strings.TrimSpace(s)
	loc := now.Location()
	var t time.Time
	if m := daysRe.FindStringSubmatch(s); m != nil {
		n, _ := strconv.Atoi(m[1])
		t = now.Add(time.Duration(n) * 24 * time.Hour)
	} else if d, err := time.ParseDuration(s); err == nil {
		t = now.Add(d)
	} else if v, err := time.Parse(time.RFC3339, s); err == nil {
		t = v
	} else if v, err := time.ParseInLocation("2006-01-02 15:04", s, loc); err == nil {
		t = v
	} else if v, err := time.ParseInLocation("2006-01-02T15:04", s, loc); err == nil {
		t = v
	} else if v, err := time.ParseInLocation("2006-01-02", s, loc); err == nil {
		t = v.Add(9 * time.Hour)
	} else if v, err := time.ParseInLocation("15:04", s, loc); err == nil {
		t = time.Date(now.Year(), now.Month(), now.Day(), v.Hour(), v.Minute(), 0, 0, loc)
		if !t.After(now) {
			t = t.AddDate(0, 0, 1)
		}
	} else {
		return time.Time{}, fmt.Errorf("can't read %q as a time: give a duration (90m, 2h, 3d), a date (2026-12-10), a date and time (2026-12-10 14:00), a time of day (14:00) or RFC3339", s)
	}
	switch {
	case !t.After(now):
		return time.Time{}, fmt.Errorf("%s has already passed", t.Format("2006-01-02 15:04"))
	case t.Sub(now) > waitMax:
		return time.Time{}, fmt.Errorf("%s is more than %d days away", t.Format("2006-01-02 15:04"), int(waitMax.Hours()/24))
	}
	return t, nil
}

// waitText says what a mark means, for the tool, the CLI and triage.
func waitText(m waitMark, now time.Time) string {
	s := "waits until " + m.Until.Local().Format("Mon 2 Jan 15:04") + " (in " + shortAgo(m.Until.Sub(now)) + ")"
	if m.Why != "" {
		s += ": " + m.Why
	}
	return s
}

// waitCall runs wait_until (and `ccs wait-until`) for the calling session:
// clear removes its mark, an empty until shows it.
func waitCall(until, why string, clear bool, now time.Time) (string, error) {
	c, ok := sessions.CallingSession()
	if !ok || c.ID == "" {
		return "", errors.New("couldn't tell which session is calling")
	}
	who := cmpOr(c.Name, c.ID)
	switch {
	case clear:
		if err := setWait(c.ID, c.Name, time.Time{}, "", now); err != nil {
			return "", err
		}
		return who + " no longer marked as waiting", nil
	case strings.TrimSpace(until) == "":
		if m, ok := activeWaits(now)[c.ID]; ok {
			return who + " " + waitText(m, now), nil
		}
		return who + " isn't marked as waiting", nil
	}
	t, err := parseUntil(until, now)
	if err != nil {
		return "", err
	}
	if err := setWait(c.ID, c.Name, t, why, now); err != nil {
		return "", err
	}
	m := waitMark{Until: t, Why: cut(strings.Join(strings.Fields(why), " "), waitWhyRunes)}
	return who + " " + waitText(m, now) + "; triage calls it waiting_on_external and ccs watch reports no session_done or session_stalled for it until then", nil
}

// waitUntilCall is the wait_until tool.
func waitUntilCall(raw json.RawMessage) (string, error) {
	var a struct {
		Until string `json:"until"`
		Why   string `json:"why"`
		Clear bool   `json:"clear"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return "", fmt.Errorf("bad arguments: %v", err)
		}
	}
	return waitCall(a.Until, a.Why, a.Clear, time.Now())
}

// RunWaitUntil is `ccs wait-until <time> [why...]`, `--clear`, or no
// argument to show the mark.
func RunWaitUntil(args []string, stdout, stderr io.Writer) int {
	clear := false
	var rest []string
	for _, a := range args {
		switch a {
		case "--clear":
			clear = true
		case "-h", "--help":
			fmt.Fprintln(stdout, "usage: ccs wait-until <time> [why...] | --clear\n  time: 90m, 2h, 3d, 2026-12-10, \"2026-12-10 14:00\", 14:00 or RFC3339")
			return 0
		default:
			rest = append(rest, a)
		}
	}
	until, why := "", ""
	if len(rest) > 0 {
		until, why = rest[0], strings.Join(rest[1:], " ")
		// "2026-12-10 14:00" given as two words
		if len(rest) > 1 && dateWord.MatchString(rest[0]) && clockWord.MatchString(rest[1]) {
			until, why = rest[0]+" "+rest[1], strings.Join(rest[2:], " ")
		}
	}
	out, err := waitCall(until, why, clear, time.Now())
	if err != nil {
		fmt.Fprintln(stderr, "ccs wait-until:", err)
		return 1
	}
	fmt.Fprintln(stdout, out)
	return 0
}
