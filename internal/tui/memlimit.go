package tui

import (
	"os"
	"runtime/debug"
	"runtime/metrics"
	"time"
)

// tuiMemoryLimit is the floor of the soft memory limit the TUI runs under
// (GOGC is left as it is): below it the collector runs as usual, near it the
// collector runs more often rather than let the heap double after a big scan,
// so the resident size stays near what the list really holds. GOMEMLIMIT,
// when set, wins.
//
// The limit is never left below what GOGC would let the heap grow to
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
// or room for GOGC's doubling of the live heap plus the runtime's own, so the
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

// setTUIMemoryLimit sets the limit and keeps it following the live heap for
// the life of the process, unless GOMEMLIMIT is set.
func setTUIMemoryLimit() {
	if os.Getenv("GOMEMLIMIT") != "" {
		return
	}
	tuneMemoryLimit(liveHeap())
	go func() {
		for range time.Tick(memoryLimitEvery) {
			tuneMemoryLimit(liveHeap())
		}
	}()
}
