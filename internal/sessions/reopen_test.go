package sessions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
)

// fakeProcs stands in for the process table: pid to start (Unix seconds).
// Pids not in it aren't running.
func fakeProcs(t *testing.T, running map[int]int64) {
	t.Helper()
	oldAlive, oldStarts, oldRec, oldBoot, oldHost, oldGrace := pidAlive, proc.ProcessStartTimes, OpenRecordPath, BootID, HostProcOf, GoneGrace
	t.Cleanup(func() {
		pidAlive, proc.ProcessStartTimes, OpenRecordPath, BootID, HostProcOf, GoneGrace = oldAlive, oldStarts, oldRec, oldBoot, oldHost, oldGrace
		ForgetOpenRecord()
	})
	ForgetOpenRecord()
	OpenRecordPath = filepath.Join(t.TempDir(), "open-sessions.json")
	BootID = func() string { return "boot-1" }
	pidAlive = func(pid int) bool { _, ok := running[pid]; return ok }
	proc.ProcessStartTimes = func(pids map[string]int) map[int]time.Time {
		out := map[int]time.Time{}
		for _, pid := range pids {
			if s, ok := running[pid]; ok {
				out[pid] = time.Unix(s, 0)
			}
		}
		return out
	}
}

func host(pid int, start int64, name string) *HostProc {
	return &HostProc{PID: pid, Start: start, Name: name}
}

// On the same boot, a recorded session is offered only when its process and
// its terminal app (or tmux server) have both gone, and ccs close never
// stopped it.
func TestCrashedSince(t *testing.T) {
	running := map[int]int64{200: 2000, 300: 3000, 501: 9999} // 501 is a new process on a recycled pid
	fakeProcs(t, running)
	markClosed("closed-one", "id-closed", 13)
	rec := OpenRecord{
		Boot:     "boot-1",
		Sessions: []string{"id-crashed", "id-exited", "id-closed", "id-live", "id-old", "id-recycled", "id-running"},
		Procs: map[string]OpenProc{
			"id-crashed":  {PID: 11, Start: 1100, Host: host(100, 1000, "iTerm")},  // both gone
			"id-exited":   {PID: 12, Start: 1200, Host: host(200, 2000, "iTerm")},  // /exit: host still there
			"id-closed":   {PID: 13, Start: 1300, Host: host(100, 1000, "iTerm")},  // ccs close stopped it
			"id-live":     {PID: 14, Start: 1400, Host: host(100, 1000, "iTerm")},  // open again already
			"id-recycled": {PID: 15, Start: 1500, Host: host(501, 5000, "tmux")},   // the server restarted on its pid
			"id-running":  {PID: 300, Start: 3000, Host: host(100, 1000, "iTerm")}, // its process still runs
			// id-old: written by an older ccs, no process recorded
		},
	}
	got := CrashedSince(rec, map[string]int{"id-live": 99})
	if !slices.Equal(got.IDs, []string{"id-crashed", "id-recycled"}) {
		t.Errorf("offered %v, want [id-crashed id-recycled]", got.IDs)
	}
}

// A running ccs sees sessions go with their host, whichever goes first, and
// never one ended on its own or by ccs close.
func TestRecordOpenSeesSessionsGoWithTheirHost(t *testing.T) {
	running := map[int]int64{11: 1100, 12: 1200, 13: 1300, 14: 1400, 100: 1000, 200: 2000}
	fakeProcs(t, running)
	hosts := map[int]*HostProc{11: host(100, 1000, "tmux"), 12: host(100, 1000, "tmux"), 13: host(100, 1000, "tmux"), 14: host(200, 2000, "iTerm")}
	HostProcOf = func(pid int) *HostProc { return hosts[pid] }
	live := map[string]int{"id-a": 11, "id-b": 12, "id-c": 13, "id-d": 14}
	if c := RecordOpen(live); len(c.IDs) != 0 {
		t.Fatalf("nothing went yet, got %v", c.IDs)
	}
	var rec OpenRecord
	data, _ := os.ReadFile(OpenRecordPath)
	if json.Unmarshal(data, &rec) != nil || rec.Procs["id-a"].Host == nil || rec.Procs["id-a"].Start != 1100 {
		t.Fatalf("record lacks the process and host: %s", data)
	}

	// id-d ends with /exit: iTerm stays.
	delete(live, "id-d")
	delete(running, 14)
	if c := RecordOpen(live); len(c.IDs) != 0 {
		t.Errorf("an /exit was offered: %v", c.IDs)
	}
	// ccs close stops id-c, then the tmux server dies taking id-a and
	// id-b, which go a moment before the server does.
	markClosed("c", "id-c", 13)
	live = map[string]int{}
	delete(running, 11)
	delete(running, 12)
	delete(running, 13)
	if c := RecordOpen(live); len(c.IDs) != 0 {
		t.Errorf("offered %v while tmux still ran", c.IDs)
	}
	delete(running, 100)
	c := RecordOpen(live)
	if !slices.Equal(c.IDs, []string{"id-a", "id-b"}) || c.Host != "tmux" {
		t.Errorf("offered %v with %q, want [id-a id-b] with tmux", c.IDs, c.Host)
	}
	if c := RecordOpen(live); len(c.IDs) != 0 {
		t.Errorf("offered twice: %v", c.IDs)
	}
	// iTerm quitting long after id-d's /exit offers nothing.
	GoneGrace = 0
	time.Sleep(time.Millisecond)
	RecordOpen(live)
	delete(running, 200)
	if c := RecordOpen(live); len(c.IDs) != 0 {
		t.Errorf("an /exit was offered once its terminal quit: %v", c.IDs)
	}
}

// A session gone while its host runs is forgotten once GoneGrace passes.
func TestRecordOpenForgetsAfterGrace(t *testing.T) {
	running := map[int]int64{11: 1100, 100: 1000}
	fakeProcs(t, running)
	GoneGrace = 0
	HostProcOf = func(int) *HostProc { return host(100, 1000, "iTerm") }
	RecordOpen(map[string]int{"id-a": 11})
	delete(running, 11)
	RecordOpen(map[string]int{})
	time.Sleep(time.Millisecond)
	RecordOpen(map[string]int{}) // past the grace: dropped
	delete(running, 100)
	if c := RecordOpen(map[string]int{}); len(c.IDs) != 0 {
		t.Errorf("offered %v after the grace", c.IDs)
	}
}

// An older ccs's record (no procs) still reads, and offers nothing on the
// same boot.
func TestOldOpenRecordReads(t *testing.T) {
	fakeProcs(t, map[int]int64{})
	var rec OpenRecord
	if err := json.Unmarshal([]byte(`{"boot":"boot-1","sessions":["id-a"]}`), &rec); err != nil {
		t.Fatal(err)
	}
	if c := CrashedSince(rec, nil); len(c.IDs) != 0 {
		t.Errorf("an old record offered %v", c.IDs)
	}
}

func TestHostIn(t *testing.T) {
	tree := "1 0 /sbin/launchd\n" +
		"500 1 /Applications/iTerm.app/Contents/MacOS/iTerm2\n" +
		"501 500 /usr/bin/login -fp someone\n" +
		"502 501 -zsh\n" +
		"503 502 claude --resume x\n" +
		"600 1 tmux new -s work\n" +
		"601 600 -zsh\n" +
		"602 601 claude\n" +
		"700 1 /usr/sbin/sshd\n" +
		"701 700 claude\n"
	for pid, want := range map[int]string{503: "iTerm", 602: "tmux", 701: ""} {
		h := hostIn(tree, pid)
		switch {
		case want == "" && h != nil:
			t.Errorf("%d: host %+v, want none", pid, h)
		case want != "" && (h == nil || h.Name != want):
			t.Errorf("%d: host %+v, want %s", pid, h, want)
		}
	}
}

func TestTmuxSocket(t *testing.T) {
	def := filepath.Join("/private/tmp", "tmux-"+strconv.Itoa(os.Getuid()), "default")
	for cmd, want := range map[string]string{
		"tmux":                                   "",
		"tmux new -s work":                       "",
		"tmux: server":                           "",
		"tmux -L ccsagytest new -d agy":          "ccsagytest",
		"tmux -Lccsagytest new":                  "ccsagytest",
		"tmux -f /x/tmux.conf -L lab new -d":     "lab",
		"tmux -S /tmp/my.sock new":               "/tmp/my.sock",
		"tmux -L default new":                    "",
		"tmux -S " + def + " new":                "",
		"tmux new -L notanoption":                "", // after the command: its own arguments
		"/opt/homebrew/bin/tmux -u -L t2 attach": "t2",
	} {
		if got := tmuxSocket(cmd); got != want {
			t.Errorf("tmuxSocket(%q) = %q, want %q", cmd, got, want)
		}
	}
	tree := "1 0 /sbin/launchd\n600 1 tmux -L ccsagytest new -d agy\n601 600 agy --conversation x\n"
	if h := hostIn(tree, 601); h == nil || h.Name != "tmux" || h.Socket != "ccsagytest" {
		t.Errorf("host %+v, want tmux on ccsagytest", h)
	}
}

// Sessions of a private tmux server (-L or -S) that goes are never offered:
// kill-server and a crash look the same, and private servers are what scripts
// and test runs start and kill on purpose. The default server's are, and so
// is a private server's that ccs itself ran in.
func TestPrivateTmuxServerNotOffered(t *testing.T) {
	running := map[int]int64{11: 1100, 12: 1200, 13: 1300, 100: 1000, 200: 2000, 300: 3000}
	fakeProcs(t, running)
	hosts := map[int]*HostProc{
		11: {PID: 100, Start: 1000, Name: "tmux", Socket: "ccsagytest"},
		12: {PID: 200, Start: 2000, Name: "tmux"},
		13: {PID: 300, Start: 3000, Name: "tmux", Socket: "mine", Mine: true},
	}
	HostProcOf = func(pid int) *HostProc { return hosts[pid] }
	live := map[string]int{"id-private": 11, "id-default": 12, "id-mine": 13}
	RecordOpen(live)
	data, _ := os.ReadFile(OpenRecordPath)
	var rec OpenRecord
	if json.Unmarshal(data, &rec) != nil || rec.Procs["id-private"].Host.Socket != "ccsagytest" {
		t.Fatalf("record lacks the socket: %s", data)
	}
	for _, pid := range []int{11, 12, 13, 100, 200, 300} {
		delete(running, pid)
	}
	c := RecordOpen(map[string]int{})
	if !slices.Equal(c.IDs, []string{"id-default", "id-mine"}) {
		t.Errorf("offered %v, want [id-default id-mine]", c.IDs)
	}
	// The same rule after a restart, from the record.
	if c := CrashedSince(rec, nil); !slices.Equal(c.IDs, []string{"id-default", "id-mine"}) {
		t.Errorf("after a restart offered %v, want [id-default id-mine]", c.IDs)
	}
}

// ccs close of a session that had already gone (its tmux server killed
// first) records its name, so the offer drops it; a session of that name
// that ran again after the close isn't matched.
func TestCloseOfGoneSessionNotesName(t *testing.T) {
	fakeProcs(t, map[int]int64{})
	before := time.Now().Add(-time.Minute)
	if ClosedByName("agy-test", before) {
		t.Fatal("matched with no mark")
	}
	if err := notRunning("agy-test"); err == nil || err.Error() != "no running session named agy-test" {
		t.Fatalf("error %v", err)
	}
	if !ClosedByName("agy-test", before) || !ClosedByName("agy-test", time.Time{}) {
		t.Error("a session that went before the close is still offered")
	}
	if ClosedByName("agy-test", time.Now().Add(time.Minute)) {
		t.Error("a session that ran again after the close is dropped")
	}
	if ClosedByName("other", before) || ClosedByName("", before) {
		t.Error("another name matched")
	}
	markClosed("c", "id-c", 13)
	if !ClosedID("id-c") || ClosedID("id-d") {
		t.Error("ClosedID wrong")
	}
}
