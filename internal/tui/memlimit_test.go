package tui

import (
	"runtime"
	"runtime/debug"
	"testing"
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
