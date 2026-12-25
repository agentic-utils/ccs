package tui

import (
	"os"
	"runtime/debug"
	"runtime/metrics"
	"sync/atomic"
	"time"
)

// tuiGCPercent is how far the heap may grow past what the last collection
// found live before the next one, in percent, in place of Go's 100. The list
// holds hundreds of megabytes for as long as it's open (every message and its
// search text) and makes little garbage beside it, so letting the heap double
// kept as much again in dead memory; at 50 collections come about twice as
// often, which costs next to nothing at that rate. GOGC, when set, wins.
const tuiGCPercent = 50

// tuiMemoryLimit is the floor of the soft memory limit the TUI runs under:
// below it the collector runs at tuiGCPercent, near it the
// collector runs more often rather than let the heap double after a big scan,
// so the resident size stays near what the list really holds. GOMEMLIMIT,
// when set, wins.
//
// The limit is never left below what even GOGC=100 would let the heap grow to
// (memoryLimitFor). A fixed limit under that, once the list's live heap
// outgrew it (about 680MB with two dozen live sessions and big transcripts),
// made the collector run almost without pause, held back only by Go's 50% GC
// CPU cap: two cores busy with an idle screen. Each collection also empties
// the ANSI parser pool lipgloss wraps text with, so every wrap then allocated
// a fresh 64KB buffer, which brought the next collection sooner.
const tuiMemoryLimit = 800 << 20

// memoryLimitSlack is room for what the runtime holds beside the heap the
// limit also counts: goroutine stacks, its own metadata, and freed spans not
// yet returned to the system.
const memoryLimitSlack = 128 << 20

// memoryLimitEvery is how often the limit follows the live heap.
const memoryLimitEvery = 10 * time.Second

// memoryLimitFor is the soft limit for a live heap of live bytes: the floor,
// or room for the live heap to double (GOGC=100; tuiGCPercent collects
// sooner) plus the runtime's own, so the
// limit only ever trims a heap's growth past that, never forces collections
// while it's within it.
func memoryLimitFor(live uint64) int64 {
	return max(int64(tuiMemoryLimit), 2*int64(live)+memoryLimitSlack)
}

// liveHeap is the heap the last collection found reachable, 0 before the
// first.
func liveHeap() uint64 {
	s := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
	metrics.Read(s)
	if s[0].Value.Kind() != metrics.KindUint64 {
		return 0
	}
	return s[0].Value.Uint64()
}

// tuneMemoryLimit sets the soft limit for a live heap of live bytes and
// returns it.
func tuneMemoryLimit(live uint64) int64 {
	limit := memoryLimitFor(live)
	debug.SetMemoryLimit(limit)
	return limit
}

// setTUIMemoryLimit sets how eagerly the collector runs (tuiGCPercent, unless
// GOGC is set), then the limit, and keeps it following the live heap for
// the life of the process, unless GOMEMLIMIT is set.
func setTUIMemoryLimit() {
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(tuiGCPercent)
	}
	if os.Getenv("GOMEMLIMIT") != "" {
		return
	}
	limitFollows.Store(true)
	tuneMemoryLimit(liveHeap())
	go func() {
		for range time.Tick(memoryLimitEvery) {
			tuneMemoryLimit(liveHeap())
		}
	}()
}

// limitFollows: setTUIMemoryLimit keeps the limit following the live heap
// (no GOMEMLIMIT), so a release may move it at once too.
var limitFollows atomic.Bool

// Returning memory after a scan. A full scan swaps in new parsed copies of
// every changed transcript; the old ones become garbage, and the runtime
// keeps their pages until its background scavenger gets to them, which it
// does slowly and only down towards the soft limit (twice the live heap), so
// the footprint macOS shows sits near that limit, not near what the list
// holds. releaseAfterScan collects and returns them once per applied scan.
//
// It doesn't fight the limit: the limit counts the memory the runtime
// keeps, so returning pages only moves the footprint further under it, and
// the forced collection measures the live heap the limit follows afresh.

// releaseDelay is how long after a scan is applied memory is returned: the
// frame showing the new list is drawn first, so the collection never runs
// under it.
var releaseDelay = 2 * time.Second

// releaseSlack is how far the memory the runtime keeps may sit above the
// live heap before a scan's release is worth a forced collection: below it,
// stacks, metadata and the scavenger's own lag, not old copies.
const releaseSlack = 256 << 20

// freeOSMemory collects and returns freed memory to the system; tests stub
// it.
var freeOSMemory = debug.FreeOSMemory

// footprint is the memory the runtime keeps from the system (mapped, less
// what it has returned) and the live heap the last collection found; tests
// stub it.
var footprint = func() (kept, live uint64) {
	s := []metrics.Sample{{Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
	metrics.Read(s)
	if s[0].Value.Kind() != metrics.KindUint64 || s[1].Value.Kind() != metrics.KindUint64 {
		return 0, 0
	}
	return s[0].Value.Uint64() - s[1].Value.Uint64(), liveHeap()
}

// releasing is set while a release is waiting or running, so a scan landing
// meanwhile adds none: at most one per scan, never two at once.
var releasing atomic.Bool

// worthReleasing: the runtime keeps more than releaseSlack beyond the live
// heap. A live heap of 0 (no collection yet) says nothing, so no.
func worthReleasing(kept, live uint64) bool {
	return live > 0 && kept > live+releaseSlack
}

// releaseAfterScan returns the memory a just-applied scan freed, off the UI
// goroutine and after releaseDelay. Called from applyRefresh; the stubs are
// read here, on the caller's goroutine, so the timer's goroutine reads no
// package variable a test may swap.
func releaseAfterScan() {
	if kept, live := footprint(); !worthReleasing(kept, live) {
		return
	}
	if !releasing.CompareAndSwap(false, true) {
		return
	}
	free, follow := freeOSMemory, limitFollows.Load()
	time.AfterFunc(releaseDelay, func() {
		defer releasing.Store(false)
		free()
		if follow {
			tuneMemoryLimit(liveHeap())
		}
	})
}
