//go:build darwin

package proc

import (
	"encoding/binary"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestParseProcArgs(t *testing.T) {
	buf := binary.LittleEndian.AppendUint32(nil, 3)
	buf = append(buf, "/usr/bin/codex\x00\x00\x00codex\x00resume\x00line one\nline two\x00HOME=/x\x00"...)
	if got, want := parseProcArgs(buf), `codex resume line one\012line two`; got != want {
		t.Errorf("parseProcArgs = %q, want %q", got, want)
	}
	if got := parseProcArgs([]byte{1, 0}); got != "" {
		t.Errorf("short buffer: %q", got)
	}
}

// procArgv keeps each argument whole, spaces and all.
func TestProcArgv(t *testing.T) {
	buf := binary.LittleEndian.AppendUint32(nil, 4)
	buf = append(buf, "/made/up/claude\x00\x00claude\x00--name\x00w\x00a brief about --cloud\x00HOME=/x\x00"...)
	got := procArgv(buf)
	if want := []string{"claude", "--name", "w", "a brief about --cloud"}; strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("procArgv = %q, want %q", got, want)
	}
	// This test's own process.
	if args, err := Argv(os.Getpid()); err != nil || len(args) == 0 || args[0] != os.Args[0] {
		t.Errorf("Argv(self) = %q, %v; want it to start %q", args, err, os.Args[0])
	}
}

// The in-process listing has this test's own process as ps would print it.
func TestSysListingHasThisProcess(t *testing.T) {
	rows, err := sysListing()
	if err != nil {
		t.Fatal(err)
	}
	pid := strconv.Itoa(os.Getpid())
	for _, r := range rows {
		if r.pid != pid {
			continue
		}
		if r.ppid != strconv.Itoa(os.Getppid()) {
			t.Errorf("ppid %s, want %d", r.ppid, os.Getppid())
		}
		if want := psVis(strings.Join(os.Args, " ")); r.cmd != want {
			t.Errorf("cmd %q, want %q", r.cmd, want)
		}
		return
	}
	t.Fatalf("pid %s not listed among %d", pid, len(rows))
}

// A command line is read once its process has settled and kept while that
// process lives; a young process, or a pid used again, is read afresh.
func TestArgsReadOncePerProcess(t *testing.T) {
	reads := map[int]int{}
	old := readArgs
	readArgs = func(pid int) string { reads[pid]++; return "cmd " + strconv.Itoa(pid) }
	t.Cleanup(func() { readArgs = old; args.byPID = nil })
	args.byPID = nil
	now := time.Now()
	young, settled := now.Add(-time.Second), now.Add(-time.Minute)
	list := func(at time.Time, procs map[int]time.Time) {
		seen := map[int]argsEntry{}
		for pid, start := range procs {
			if got := argsOf(pid, start, at, seen); got != "cmd "+strconv.Itoa(pid) {
				t.Fatalf("pid %d: %q", pid, got)
			}
		}
		args.byPID = seen
	}
	for range 3 {
		list(now, map[int]time.Time{1: settled, 2: young})
	}
	if reads[1] != 1 || reads[2] != 3 {
		t.Fatalf("a settled process read %d times (want 1), a young one %d (want 3)", reads[1], reads[2])
	}
	list(now.Add(time.Minute), map[int]time.Time{2: young}) // 2 has settled since; 1 is gone
	list(now.Add(time.Minute), map[int]time.Time{1: now, 2: young})
	if reads[1] != 2 || reads[2] != 4 {
		t.Fatalf("a reused pid or a newly settled process wasn't read again as it should be: %v", reads)
	}
}
