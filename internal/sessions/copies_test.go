package sessions

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
)

// One conversation resumed three times through cswap run: three live
// processes, their session files in a cswap profile's folder. Every scan
// reports the same copy, the oldest, with the others in Copies, so the
// status, message box and focus don't flit between them.
func TestScanSessionsPicksTheOldestCopyEveryTime(t *testing.T) {
	home, profile := t.TempDir(), t.TempDir()
	oldDir, oldHomes, oldStarts := GetSessionsDir, ProfileHomes, proc.ProcessStartTimes
	t.Cleanup(func() { GetSessionsDir, ProfileHomes, proc.ProcessStartTimes = oldDir, oldHomes, oldStarts })
	GetSessionsDir = func() string { return filepath.Join(home, "sessions") }
	ProfileHomes = func() []string { return []string{profile} }
	dir := filepath.Join(profile, "sessions")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Three pids that are alive for the test's whole run.
	newest, oldest, middle := os.Getpid(), os.Getppid(), 1
	base := time.Date(2026, 11, 2, 21, 20, 3, 0, time.UTC)
	starts := map[int]time.Time{oldest: base, middle: base.Add(17 * time.Second), newest: base.Add(34 * time.Second)}
	proc.ProcessStartTimes = func(map[string]int) map[int]time.Time { return starts }
	write := func(pid int, status string) {
		body := fmt.Sprintf(`{"pid":%d,"sessionId":"sess-dup","procStart":%q,"status":%q,"name":"made-up-dup"}`,
			pid, starts[pid].Format(time.ANSIC), status)
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.json", pid)), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(newest, "waiting")
	write(oldest, "idle")
	write(middle, "waiting")

	var prev map[string]LiveSession
	for i := range 20 { // map order differs run to run: every scan must agree
		live := ScanSessions(prev)
		s, ok := live["sess-dup"]
		if !ok {
			t.Fatalf("scan %d: not live", i)
		}
		if s.PID != oldest || !slices.Equal(s.Copies, []int{middle, newest}) {
			t.Fatalf("scan %d: pid %d copies %v, want pid %d copies %v", i, s.PID, s.Copies, oldest, []int{middle, newest})
		}
		if s.Stat.Status != "idle" {
			t.Errorf("scan %d: the status is the chosen copy's: %q", i, s.Stat.Status)
		}
		prev = live
	}
	if pid := LiveSessionPIDs()["sess-dup"]; pid != oldest {
		t.Errorf("LiveSessionPIDs gives the same copy: %d", pid)
	}
	if got := LiveAmong([]int{newest, middle, oldest})["sess-dup"]; got.PID != oldest {
		t.Errorf("LiveAmong gives the same copy: %d", got.PID)
	}

	// The oldest copy's file can't be read for a moment: it is still the
	// copy in use, kept from the last scan, not handed to another.
	if err := os.Remove(filepath.Join(dir, fmt.Sprintf("%d.json", oldest))); err != nil {
		t.Fatal(err)
	}
	if s := ScanSessions(prev)["sess-dup"]; s.PID != oldest || !slices.Equal(s.Copies, []int{middle, newest}) {
		t.Errorf("a briefly unreadable file keeps its copy in use: pid %d copies %v", s.PID, s.Copies)
	}

	// One process left: no copies.
	if err := os.Remove(filepath.Join(dir, fmt.Sprintf("%d.json", middle))); err != nil {
		t.Fatal(err)
	}
	if s := ScanSessions(nil)["sess-dup"]; s.PID != newest || len(s.Copies) != 0 {
		t.Errorf("a single process has no copies: pid %d copies %v", s.PID, s.Copies)
	}
}

func TestPickCopy(t *testing.T) {
	at := func(s int) time.Time { return time.Date(2026, 11, 2, 21, 20, s, 0, time.UTC) }
	cs := []liveCopy{
		{ls: LiveSession{PID: 30}, started: at(5)},
		{ls: LiveSession{PID: 40}},                 // start unknown: last
		{ls: LiveSession{PID: 20}, started: at(5)}, // same start: the lower pid first
		{ls: LiveSession{PID: 10}, started: at(9)},
	}
	if c := pickCopy(cs); c.ls.PID != 20 || !slices.Equal(c.ls.Copies, []int{30, 10, 40}) {
		t.Errorf("pickCopy = pid %d copies %v", c.ls.PID, c.ls.Copies)
	}
	if c := pickCopy([]liveCopy{{ls: LiveSession{PID: 7}}}); c.ls.PID != 7 || c.ls.Copies != nil {
		t.Errorf("one process: pid %d copies %v", c.ls.PID, c.ls.Copies)
	}
}
