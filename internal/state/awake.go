package state

import (
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"
)

// How long the machine was awake: everything that judges a session idle,
// stalled, hung or overdue counts awake time, since nothing works or waits
// while the Mac sleeps. The kernel keeps one clock that stops in a sleep and
// one that doesn't, so their difference (SleepClock) is the time asleep since
// boot: two cheap reads, right on macOS and Linux, and untouched by a change
// of the wall clock. Within a process that is enough (MarkSleep). A time read
// from a transcript or a file needs to know when the sleeps were, so the ccs
// processes that look at the sessions anyway note a reading about once a
// minute (NoteSleep) in one small shared file, and Awake adds up what lies
// between two times.

// SleepClock is how long the machine has been asleep since it booted, and
// how long ago that was, sleep included; not ok where the kernel doesn't
// say. Stubbed in tests.
var SleepClock = sleepClock

// sleepNoise is a difference between the clocks too small to be a sleep.
const sleepNoise = 2 * time.Second

// SleepMark is a moment in this process, to ask later how much of the time
// since the machine slept.
type SleepMark struct {
	asleep time.Duration
	ok     bool
}

// MarkSleep marks now.
func MarkSleep() SleepMark {
	asleep, _, ok := SleepClock()
	return SleepMark{asleep, ok}
}

// Slept is how long the machine has been asleep since the mark: 0 when it
// hasn't, or the kernel doesn't say.
func (m SleepMark) Slept() time.Duration {
	asleep, _, ok := SleepClock()
	if d := asleep - m.asleep; ok && m.ok && d >= sleepNoise {
		return d
	}
	return 0
}

// sleepSample is one reading: at At, the machine, booted at Boot, had been
// asleep for Asleep since.
type sleepSample struct {
	At     time.Time     `json:"at"`
	Boot   time.Time     `json:"boot"`
	Asleep time.Duration `json:"asleep"`
}

const (
	// sleepNoteEvery is the least awake time between two samples kept.
	sleepNoteEvery = time.Minute
	// sleepKeep is how long samples are kept: longer than any span judged
	// (a scorecard's day, a session idle for days).
	sleepKeep = 8 * 24 * time.Hour
	// sameBoot is how far two boot times worked out from the wall clock may
	// be apart (it is set now and then) and still be one boot.
	sameBoot = time.Minute
	// darkWake is the most awake time in a stretch that was otherwise asleep
	// which still counts as asleep: a Mac with its lid shut wakes for some
	// seconds every few minutes all night, and nothing gets done in those.
	darkWake = 5 * time.Minute
)

func sleepPath() string { return filepath.Join(filepath.Dir(SettingsPath), "sleep.json") }

// sleepCache is the samples as last read, read again when the file changes.
var sleepCache struct {
	sync.Mutex
	path    string
	mod     time.Time
	size    int64
	samples []sleepSample
}

func loadSleep() []sleepSample {
	path := sleepPath()
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	c := &sleepCache
	c.Lock()
	defer c.Unlock()
	if c.path == path && c.mod.Equal(info.ModTime()) && c.size == info.Size() {
		return c.samples
	}
	var s []sleepSample
	if err := ReadRecord(path, &s); Unreadable(err) {
		return nil
	} else if err != nil {
		s = nil // damaged: SaveRecord keeps it aside
	}
	slices.SortStableFunc(s, func(a, b sleepSample) int { return a.At.Compare(b.At) })
	c.path, c.mod, c.size, c.samples = path, info.ModTime(), info.Size(), s
	return s
}

// readSleep is a sample of now.
func readSleep(now time.Time) (sleepSample, bool) {
	asleep, up, ok := SleepClock()
	now = now.Round(0)
	return sleepSample{At: now, Boot: now.Add(-up), Asleep: asleep}, ok
}

// asleepIn is how long the machine was asleep, or off, between two samples.
func asleepIn(a, b sleepSample) time.Duration {
	d := b.At.Sub(a.At)
	x := b.Asleep - a.Asleep
	if b.Boot.Sub(a.Boot).Abs() > sameBoot {
		x = b.Boot.Sub(a.At) + b.Asleep
	}
	if x < sleepNoise {
		return 0
	}
	if d-x <= darkWake && x >= d/2 {
		return d
	}
	return min(x, d)
}

// NoteSleep keeps a reading of now for every ccs process to judge by, at
// most one per sleepNoteEvery of awake time across them all. Cheap enough
// for a tick: usually two clock reads and a stat.
func NoteSleep(now time.Time) {
	s, ok := readSleep(now)
	if !ok {
		return
	}
	due := func(all []sleepSample) bool {
		if len(all) == 0 {
			return true
		}
		last := all[len(all)-1]
		d := s.At.Sub(last.At)
		return s.Boot.Sub(last.Boot).Abs() > sameBoot && d > 0 || d-(s.Asleep-last.Asleep) >= sleepNoteEvery
	}
	if !due(loadSleep()) {
		return
	}
	path := sleepPath()
	if os.MkdirAll(filepath.Dir(path), 0o700) != nil {
		return
	}
	lock, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return // another process is noting it now
	}
	all := loadSleep()
	if !due(all) {
		return
	}
	all = slices.DeleteFunc(slices.Clone(all), func(o sleepSample) bool { return s.At.Sub(o.At) > sleepKeep })
	// Awake throughout, only the first and last readings say anything.
	if n := len(all); n >= 2 && asleepIn(all[n-2], all[n-1]) == 0 && asleepIn(all[n-1], s) == 0 {
		all = all[:n-1]
	}
	all = append(all, s)
	if SaveRecord(path, all) != nil {
		return // logged there
	}
	// File times can be too coarse to tell this write from the last.
	if info, err := os.Stat(path); err == nil {
		c := &sleepCache
		c.Lock()
		defer c.Unlock()
		c.path, c.mod, c.size, c.samples = path, info.ModTime(), info.Size(), all
	}
}

// AsleepBetween is how much of the time from from to to the machine was
// asleep. Where the samples don't pin down when in a stretch it slept, as
// much as could have been is counted, so what is judged by awake time is
// never judged early. Time before the boot of the first sample is taken as
// awake. Stubbed in tests.
var AsleepBetween = asleepBetween

func asleepBetween(from, to time.Time) time.Duration {
	s, ok := readSleep(time.Now())
	if !ok {
		return 0
	}
	return asleepOver(append(slices.Clip(loadSleep()), s), from.Round(0), to.Round(0))
}

// asleepOver is asleepBetween over samples, the last the reading of now.
func asleepOver(all []sleepSample, from, to time.Time) time.Duration {
	// Nobody noted the first sample's boot, but it hadn't slept yet then.
	all = append([]sleepSample{{At: all[0].Boot, Boot: all[0].Boot}}, all...)
	var sum time.Duration
	for i := len(all) - 1; i > 0 && all[i].At.After(from); i-- {
		a, b := all[i-1], all[i]
		lo, hi := a.At, b.At
		if from.After(lo) {
			lo = from
		}
		if to.Before(hi) {
			hi = to
		}
		if part := hi.Sub(lo); part > 0 {
			sum += min(asleepIn(a, b), part)
		}
	}
	return sum
}

// Awake is how much of the time from from to to the machine was awake; 0
// when to isn't after from.
func Awake(from, to time.Time) time.Duration {
	d := to.Round(0).Sub(from.Round(0))
	if d <= 0 {
		return 0
	}
	return max(d-AsleepBetween(from, to), 0)
}

// AwakeFor: at least d of awake time lies between from and to. Asks about
// sleep only once the wall clock says so much time has passed.
func AwakeFor(from, to time.Time, d time.Duration) bool {
	return to.Sub(from) >= d && Awake(from, to) >= d
}

// AwakeAgo is the time d of awake time before now, or up to 5 minutes more,
// for judging many times against one limit.
func AwakeAgo(now time.Time, d time.Duration) time.Time {
	at := now.Add(-d)
	for range 2000 { // each step goes back over some sleep: a week at most
		short := d - Awake(at, now)
		if short <= 0 {
			break
		}
		at = at.Add(-max(short, 5*time.Minute))
	}
	return at
}
