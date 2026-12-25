package tui

import (
	"errors"
	"runtime"
	"runtime/debug"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// The limit must never sit below what GOGC lets the heap grow to: a fixed
// 800MB limit with a 680MB live heap kept the collector running nonstop.
func TestMemoryLimitLeavesRoomForGOGC(t *testing.T) {
	for _, live := range []uint64{0, 100 << 20, 400 << 20, 680 << 20, 2 << 30} {
		limit := memoryLimitFor(live)
		if limit < tuiMemoryLimit {
			t.Errorf("live %dMB: limit %dMB below the floor", live>>20, limit>>20)
		}
		if goal := 2 * int64(live); limit < goal+memoryLimitSlack {
			t.Errorf("live %dMB: limit %dMB leaves no room for GOGC's heap goal %dMB and the runtime's own", live>>20, limit>>20, goal>>20)
		}
	}
	if got := memoryLimitFor(100 << 20); got != tuiMemoryLimit {
		t.Errorf("a small heap keeps the floor: got %dMB", got>>20)
	}
}

// The TUI collects at tuiGCPercent, unless GOGC says otherwise. GOMEMLIMIT is
// set so no goroutine is left following the heap.
func TestTUICollectsSoonerThanGoDoes(t *testing.T) {
	old := debug.SetGCPercent(100)
	t.Cleanup(func() { debug.SetGCPercent(old) })
	t.Setenv("GOMEMLIMIT", "off")
	percent := func() int {
		p := debug.SetGCPercent(100)
		debug.SetGCPercent(p)
		return p
	}
	t.Setenv("GOGC", "100")
	setTUIMemoryLimit()
	if got := percent(); got != 100 {
		t.Errorf("GOGC=100 set: collecting at %d, want it left alone", got)
	}
	t.Setenv("GOGC", "")
	setTUIMemoryLimit()
	if got := percent(); got != tuiGCPercent {
		t.Errorf("collecting at %d, want %d", got, tuiGCPercent)
	}
}

func TestTuneMemoryLimitSetsTheRuntimeLimit(t *testing.T) {
	old := debug.SetMemoryLimit(-1)
	t.Cleanup(func() { debug.SetMemoryLimit(old) })
	want := tuneMemoryLimit(700 << 20)
	if got := debug.SetMemoryLimit(-1); got != want {
		t.Fatalf("runtime limit %d, want %d", got, want)
	}
	if want != memoryLimitFor(700<<20) {
		t.Fatalf("tuneMemoryLimit returned %d, want memoryLimitFor's %d", want, memoryLimitFor(700<<20))
	}
}

func TestLiveHeapReadsTheRuntime(t *testing.T) {
	keep := make([]byte, 8<<20)
	runtime.GC()
	if got := liveHeap(); got < 8<<20 {
		t.Fatalf("liveHeap %d after a collection holding 8MB", got)
	}
	runtime.KeepAlive(keep)
}

// A release is worth a forced collection only when the runtime keeps well
// beyond the live heap, and never before the first collection has measured it.
func TestWorthReleasing(t *testing.T) {
	for _, c := range []struct {
		kept, live uint64
		want       bool
	}{
		{0, 0, false},
		{2 << 30, 0, false},                           // no collection yet
		{500 << 20, 400 << 20, false},                 // within the slack
		{400<<20 + releaseSlack, 400 << 20, false},    // at it
		{1800 << 20, 800 << 20, true},                 // near the soft limit: the old copies
		{400<<20 + releaseSlack + 1, 400 << 20, true}, // just past it
	} {
		if got := worthReleasing(c.kept, c.live); got != c.want {
			t.Errorf("worthReleasing(%d, %d) = %v, want %v", c.kept, c.live, got, c.want)
		}
	}
}

// waitReleased waits until no release is waiting or running, so a test
// restores its stubs only once the timer's goroutine has ended.
func waitReleased(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for releasing.Load() {
		if time.Now().After(deadline) {
			t.Fatal("a release never finished")
		}
		time.Sleep(time.Millisecond)
	}
}

// An applied scan returns memory once, off the caller's goroutine; a scan
// landing while one waits adds none, and one that left little garbage
// forces no collection.
func TestApplyRefreshReleasesMemoryOncePerScan(t *testing.T) {
	waitReleased(t)
	oldFree, oldFoot, oldDelay := freeOSMemory, footprint, releaseDelay
	t.Cleanup(func() { freeOSMemory, footprint, releaseDelay = oldFree, oldFoot, oldDelay })

	var calls atomic.Int32
	gate := make(chan struct{})
	freed := make(chan struct{}, 4)
	freeOSMemory = func() { <-gate; calls.Add(1); freed <- struct{}{} }
	footprint = func() (uint64, uint64) { return 1800 << 20, 800 << 20 }
	releaseDelay = 0

	m := initialModel(buildItems([]transcript.Conversation{{SessionID: "a"}}), "", nil)
	m.applyRefresh(refreshMsg{items: []listItem{{conv: transcript.Conversation{SessionID: "a"}}}})
	m.applyRefresh(refreshMsg{items: []listItem{{conv: transcript.Conversation{SessionID: "a"}}}}) // while the first waits
	close(gate)
	select {
	case <-freed:
	case <-time.After(5 * time.Second):
		t.Fatal("an applied scan returned no memory")
	}
	waitReleased(t)
	if n := calls.Load(); n != 1 {
		t.Errorf("released %d times for two overlapping scans, want 1", n)
	}

	m.applyRefresh(refreshMsg{items: []listItem{{conv: transcript.Conversation{SessionID: "a"}}}}) // the next scan: again
	select {
	case <-freed:
	case <-time.After(5 * time.Second):
		t.Fatal("the next scan returned no memory")
	}
	waitReleased(t)

	footprint = func() (uint64, uint64) { return 500 << 20, 400 << 20 }
	m.applyRefresh(refreshMsg{items: []listItem{{conv: transcript.Conversation{SessionID: "a"}}}})
	waitReleased(t)
	if n := calls.Load(); n != 2 {
		t.Errorf("released %d times, want 2: a scan leaving little garbage forces no collection", n)
	}

	// A failed scan applies nothing and frees nothing.
	footprint = func() (uint64, uint64) { return 1800 << 20, 800 << 20 }
	m.applyRefresh(refreshMsg{err: errors.New("scan failed")})
	waitReleased(t)
	if n := calls.Load(); n != 2 {
		t.Errorf("a failed scan released memory (%d calls)", n)
	}
}
