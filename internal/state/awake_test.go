package state

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fakeMac is a machine whose clocks a test moves: awake and asleep.
type fakeMac struct {
	now        time.Time
	up, asleep time.Duration
}

func (m *fakeMac) awake(d time.Duration) { m.now, m.up = m.now.Add(d), m.up+d }
func (m *fakeMac) sleep(d time.Duration) { m.awake(d); m.asleep += d }

// run is d of awake time with ccs noting the clocks every 10 seconds.
func (m *fakeMac) run(d time.Duration) {
	for ; d > 0; d -= 10 * time.Second {
		NoteSleep(m.now)
		m.awake(min(d, 10*time.Second))
	}
	NoteSleep(m.now)
}

func (m *fakeMac) awakeSince(from time.Time) time.Duration {
	s, _ := readSleep(m.now)
	return m.now.Sub(from) - asleepOver(append(loadSleep(), s), from, m.now)
}

func newFakeMac(t *testing.T) *fakeMac {
	t.Helper()
	oldPath, oldClock, oldUpdate, oldActivity := SettingsPath, SleepClock, UpdateLogPath, ActivityLogPath
	dir := t.TempDir()
	SettingsPath = filepath.Join(dir, "settings.json")
	UpdateLogPath, ActivityLogPath = filepath.Join(dir, "update.log"), filepath.Join(dir, "activity.log")
	m := &fakeMac{now: time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC), up: time.Hour}
	SleepClock = func() (time.Duration, time.Duration, bool) { return m.asleep, m.up, true }
	t.Cleanup(func() {
		SettingsPath, SleepClock, UpdateLogPath, ActivityLogPath = oldPath, oldClock, oldUpdate, oldActivity
	})
	return m
}

func near(t *testing.T, what string, got, want, slack time.Duration) {
	t.Helper()
	if got > want || got < want-slack {
		t.Errorf("%s = %s, want %s (at most %s under, never over)", what, got, want, slack)
	}
}

func TestAwakeLeavesOutTheSleep(t *testing.T) {
	m := newFakeMac(t)
	m.run(20 * time.Minute)
	from := m.now
	m.run(10 * time.Minute)
	m.sleep(6 * time.Hour)
	near(t, "just woken", m.awakeSince(from), 10*time.Minute, sleepNoteEvery)
	m.run(5 * time.Minute)
	near(t, "after the wake", m.awakeSince(from), 15*time.Minute, 2*sleepNoteEvery)
	woke := m.now
	m.run(30 * time.Minute)
	if got := m.awakeSince(woke); got != 30*time.Minute {
		t.Errorf("with no sleep since, awake for %s, want all 30m", got)
	}
}

func TestDarkWakesCountAsAsleep(t *testing.T) {
	m := newFakeMac(t)
	m.run(10 * time.Minute)
	from := m.now
	for range 40 { // a night with the lid shut
		m.sleep(10 * time.Minute)
		m.run(20 * time.Second)
	}
	if got := m.awakeSince(from); got > time.Minute {
		t.Errorf("a night of dark wakes counts as %s awake", got)
	}
}

func TestShortSleepsInAWorkingDayKeepTheWork(t *testing.T) {
	m := newFakeMac(t)
	m.run(time.Minute)
	from := m.now
	for range 4 {
		m.run(time.Hour)
		m.sleep(10 * time.Minute)
	}
	m.run(time.Minute)
	near(t, "four hours' work", m.awakeSince(from), 4*time.Hour+time.Minute, 8*sleepNoteEvery)
}

func TestSleepNobodyNotedIsNeverCountedAsAwake(t *testing.T) {
	m := newFakeMac(t)
	m.up, m.asleep = 10*time.Hour, 3*time.Hour // ccs starts on a machine that has slept
	if got := m.awakeSince(m.now.Add(-2 * time.Hour)); got != 0 {
		t.Errorf("2h that may all have been asleep count as %s awake", got)
	}
	if got := m.awakeSince(m.now.Add(-8 * time.Hour)); got != 5*time.Hour {
		t.Errorf("8h with 3h asleep somewhere = %s awake, want 5h", got)
	}
}

func TestTimeOffCountsAsAsleep(t *testing.T) {
	m := newFakeMac(t)
	m.run(10 * time.Minute)
	from := m.now
	m.now = m.now.Add(5 * time.Hour) // off, then started again
	m.up, m.asleep = 0, 0
	m.run(20 * time.Minute)
	near(t, "after a restart", m.awakeSince(from), 20*time.Minute, sleepNoteEvery)
}

func TestSleepSamplesStayFew(t *testing.T) {
	m := newFakeMac(t)
	m.run(12 * time.Hour)
	if n := len(loadSleep()); n > 3 {
		t.Errorf("12h awake throughout keeps %d samples", n)
	}
	for range 12 {
		m.sleep(20 * time.Hour)
		m.run(4 * time.Hour)
	}
	if s := loadSleep(); m.now.Sub(s[0].At) > sleepKeep+time.Hour {
		t.Errorf("a sample %s old is kept", m.now.Sub(s[0].At))
	}
}

func TestUnreadableSleepFile(t *testing.T) {
	m := newFakeMac(t)
	if err := os.WriteFile(sleepPath(), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	from := m.now
	m.run(5 * time.Minute)
	if got := m.awakeSince(from); got != 5*time.Minute {
		t.Errorf("awake %s, want 5m", got)
	}
}

func TestMarkSleep(t *testing.T) {
	m := newFakeMac(t)
	mark := MarkSleep()
	m.awake(time.Hour)
	m.asleep += time.Second // the two reads are never quite together
	if d := mark.Slept(); d != 0 {
		t.Errorf("slept %s while awake", d)
	}
	m.sleep(9 * time.Minute)
	if d := mark.Slept().Round(time.Minute); d != 9*time.Minute {
		t.Errorf("slept %s, want 9m", d)
	}
	SleepClock = func() (time.Duration, time.Duration, bool) { return 0, 0, false }
	if d := mark.Slept(); d != 0 {
		t.Errorf("slept %s with no clock to say", d)
	}
}

func TestSleepClockReadsTheKernel(t *testing.T) {
	asleep, up, ok := sleepClock()
	if !ok {
		t.Skip("this system doesn't say")
	}
	if up <= 0 || asleep < 0 || asleep > up {
		t.Errorf("asleep %s of %s since boot", asleep, up)
	}
}

func TestAwakeOfNoTime(t *testing.T) {
	old := AsleepBetween
	t.Cleanup(func() { AsleepBetween = old })
	AsleepBetween = func(from, to time.Time) time.Duration { return 40 * time.Minute }
	now := time.Now()
	if d := Awake(now, now.Add(-time.Minute)); d != 0 {
		t.Errorf("backwards: %s", d)
	}
	if d := Awake(now, now.Add(time.Hour)); d != 20*time.Minute {
		t.Errorf("an hour with 40m asleep: %s", d)
	}
	if d := Awake(now, now.Add(time.Minute)); d != 0 {
		t.Errorf("more asleep than there was: %s", d)
	}
}

func TestAwakeForAndAgo(t *testing.T) {
	now := time.Date(2026, 3, 2, 7, 0, 0, 0, time.UTC)
	slept, woke := now.Add(-9*time.Hour), now.Add(-10*time.Minute)
	old := AsleepBetween
	t.Cleanup(func() { AsleepBetween = old })
	AsleepBetween = func(from, to time.Time) time.Duration {
		if from.Before(slept) {
			from = slept
		}
		if to.After(woke) {
			to = woke
		}
		return max(to.Sub(from), 0)
	}
	if AwakeFor(slept.Add(-time.Minute), now, 15*time.Minute) || !AwakeFor(slept.Add(-5*time.Minute), now, 15*time.Minute) {
		t.Error("15m awake is 10m since the wake and 5m before the sleep")
	}
	if at := AwakeAgo(now, 15*time.Minute); at.Sub(slept.Add(-5*time.Minute)).Abs() > time.Minute {
		t.Errorf("15m of awake time ago = %s", at)
	}
	if at := AwakeAgo(now, 5*time.Minute); !at.Equal(now.Add(-5 * time.Minute)) {
		t.Errorf("5m of awake time ago = %s", at)
	}
}
