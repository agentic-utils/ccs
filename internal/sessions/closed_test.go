package sessions

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
)

// stuckClose sets up a session in a sleep this test started, whose SIGTERM
// onTerm handles (the stub never passes SIGTERM on, so it "ignores" it) and
// whose SIGKILL really kills the child. It returns the pid, the session id,
// the signals sent, and the tabs closed. Nothing but the child is signalled.
func stuckClose(t *testing.T, onTerm func(pid int)) (pid int, id string, sent *[]syscall.Signal, tabs *[]string) {
	t.Helper()
	write := sessionsFixture(t)
	child := exec.Command("sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { child.Wait(); close(exited) }()
	pid = child.Process.Pid
	id = fmt.Sprintf("id-stuck-%d", pid)
	write(fmt.Sprintf("%d.json", pid), pid, "stuck")
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	oldTTY, oldSig, oldTab, oldWait, oldKill, oldStarts, oldRec, oldLog := proc.TTYOf, proc.SignalPID, CloseTab, CloseWait, KillWait, proc.ProcessStartTimes, OpenRecordPath, state.ActivityLogPath
	t.Cleanup(func() {
		child.Process.Kill()
		<-exited // the reaper goroutine reads nothing stubbed, but wait for it anyway
		proc.TTYOf, proc.SignalPID, CloseTab, CloseWait, KillWait, proc.ProcessStartTimes, OpenRecordPath, state.ActivityLogPath = oldTTY, oldSig, oldTab, oldWait, oldKill, oldStarts, oldRec, oldLog
	})
	dir := t.TempDir()
	OpenRecordPath = filepath.Join(dir, "open-sessions.json")
	state.ActivityLogPath = filepath.Join(dir, "activity.log")
	proc.ProcessStartTimes = func(m map[string]int) map[int]time.Time {
		out := map[int]time.Time{}
		for _, p := range m {
			if p == pid {
				out[p] = started
			}
		}
		return out
	}
	proc.TTYOf = func(int) string { return "/dev/ttys051" }
	CloseWait, KillWait = 150*time.Millisecond, 2*time.Second
	var signals []syscall.Signal
	var closed []string
	proc.SignalPID = func(p int, sig syscall.Signal) error {
		if p != pid {
			t.Fatalf("signalled %d, not the session's %d", p, pid)
		}
		signals = append(signals, sig)
		if sig == syscall.SIGKILL {
			err := syscall.Kill(p, sig)
			<-exited // reaped, so PIDAlive sees it gone
			return err
		}
		if onTerm != nil {
			onTerm(p)
		}
		return nil
	}
	CloseTab = func(t Tab) TabClose { closed = append(closed, t.TTY); return TabClosed }
	rec, _ := json.Marshal(OpenRecord{Boot: "b", Sessions: []string{"id-other", id}})
	os.WriteFile(OpenRecordPath, rec, 0o600)
	return pid, id, &signals, &closed
}

func openRecordHas(t *testing.T, id string) bool {
	t.Helper()
	var rec OpenRecord
	data, err := os.ReadFile(OpenRecordPath)
	if err != nil || json.Unmarshal(data, &rec) != nil {
		t.Fatalf("open record: %v", err)
	}
	if !slices.Contains(rec.Sessions, "id-other") {
		t.Errorf("another session was dropped from the record: %v", rec.Sessions)
	}
	return slices.Contains(rec.Sessions, id)
}

// A session that ignores SIGTERM gets SIGKILL after CloseWait, and is then
// closed as usual: its tab closed and its entry gone from the record.
func TestCloseKillsWhatSIGTERMLeft(t *testing.T) {
	pid, id, sent, tabs := stuckClose(t, nil)
	msg, err := CloseSession("stuck", pid, id)
	if err != nil || !strings.Contains(msg, "closed stuck") {
		t.Fatalf("close: %q, %v", msg, err)
	}
	if !slices.Equal(*sent, []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL}) || len(*tabs) != 1 {
		t.Errorf("signals %v, tabs %v", *sent, *tabs)
	}
	if openRecordHas(t, id) {
		t.Error("a closed session stays on the open-sessions record")
	}
	log, _ := os.ReadFile(state.ActivityLogPath)
	for _, want := range []string{"sent SIGTERM", "still running", "sent SIGKILL", "gone after SIGKILL", "closed its tab", "dropped from the open-sessions record"} {
		if !strings.Contains(string(log), want) {
			t.Errorf("activity log lacks %q:\n%s", want, log)
		}
	}
}

// claude removes its session file as it shuts down: the same process (by
// its start time) still gets SIGKILL.
func TestCloseKillsTheSameProcessWithItsFileGone(t *testing.T) {
	pid, id, sent, _ := stuckClose(t, func(p int) { os.Remove(filepath.Join(GetSessionsDir(), fmt.Sprintf("%d.json", p))) })
	if _, err := CloseSession("stuck", pid, id); err != nil {
		t.Fatalf("close: %v", err)
	}
	if !slices.Equal(*sent, []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL}) {
		t.Errorf("signals %v", *sent)
	}
}

// Another session in the pid refuses the SIGKILL; the session still leaves
// the record, since it was asked to stop.
func TestCloseRefusesSIGKILLToAnotherSession(t *testing.T) {
	pid, id, sent, tabs := stuckClose(t, func(p int) {
		os.WriteFile(filepath.Join(GetSessionsDir(), fmt.Sprintf("%d.json", p)), []byte(fmt.Sprintf(`{"pid":%d,"sessionId":"id-else","name":"else"}`, p)), 0o600)
	})
	_, err := CloseSession("stuck", pid, id)
	if err == nil || !strings.Contains(err.Error(), "wasn't killed") || len(*tabs) != 0 {
		t.Fatalf("close: %v, tabs %v", err, *tabs)
	}
	if slices.Contains(*sent, syscall.SIGKILL) {
		t.Errorf("SIGKILL sent: %v", *sent)
	}
	if openRecordHas(t, id) {
		t.Error("a session asked to stop stays on the record as if open")
	}
}

// killCheck: the same session, or the same process by start time when its
// file is gone; never a process started at another time, or one it can't
// tell apart.
func TestKillCheck(t *testing.T) {
	pid, id, _, _ := stuckClose(t, nil)
	started := startOf(pid)
	if err := killCheck(pid, id, started); err != nil {
		t.Errorf("same session: %v", err)
	}
	if err := killCheck(pid, id, started.Add(time.Second)); err == nil {
		t.Error("another start time is another process")
	}
	os.Remove(filepath.Join(GetSessionsDir(), fmt.Sprintf("%d.json", pid)))
	if err := killCheck(pid, id, started); err != nil {
		t.Errorf("file gone, same process: %v", err)
	}
	if err := killCheck(pid, id, time.Time{}); err == nil {
		t.Error("file gone and start time unknown: can't tell, so no kill")
	}
}

// RecordOpen leaves out the process ccs close set out to stop, but not the
// same session resumed in another process, and forgets marks that no
// longer apply.
func TestRecordOpenLeavesOutClosed(t *testing.T) {
	oldRec, oldBoot := OpenRecordPath, BootID
	t.Cleanup(func() { OpenRecordPath, BootID, LastOpenRecord = oldRec, oldBoot, "" })
	OpenRecordPath = filepath.Join(t.TempDir(), "open-sessions.json")
	BootID = func() string { return "boot" }
	markClosed("x", "id-x", 42)
	read := func() []string {
		var rec OpenRecord
		data, _ := os.ReadFile(OpenRecordPath)
		json.Unmarshal(data, &rec)
		return rec.Sessions
	}
	RecordOpen(map[string]int{"id-x": 42, "id-y": 7})
	if got := read(); !slices.Equal(got, []string{"id-y"}) {
		t.Errorf("recorded %v, want [id-y]", got)
	}
	RecordOpen(map[string]int{"id-x": 43, "id-y": 7}) // resumed: a new process
	if got := read(); !slices.Equal(got, []string{"id-x", "id-y"}) {
		t.Errorf("recorded %v, want [id-x id-y]", got)
	}
	if len(readClosed()) != 0 {
		t.Errorf("a mark for an ended process is kept: %v", readClosed())
	}
}

func TestCloseRetiresEventsOnlyAfterExit(t *testing.T) {
	for _, automatic := range []bool{false, true} {
		t.Run(fmt.Sprintf("automatic=%t", automatic), func(t *testing.T) {
			pid, _, _, _ := stuckClose(t, nil)
			const id = "00000000-0000-0000-0000-000000000007"
			root := t.TempDir()
			old, slack := state.SettingsPath, SlackStateDir
			state.SettingsPath = filepath.Join(root, "settings")
			SlackStateDir = func() string { return root }
			t.Cleanup(func() { state.SettingsPath, SlackStateDir = old, slack })
			data := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"name":"stuck"}`, pid, id)
			if err := os.WriteFile(filepath.Join(GetSessionsDir(), fmt.Sprintf("%d.json", pid)), []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			if err := EditEvents(id, true, func(b *EventBook) error {
				b.Subs = []*EventCursor{{Target: "CABC:1700000000.000001"}}
				return nil
			}, nil); err != nil {
				t.Fatal(err)
			}
			paths := []string{EventFile(id), filepath.Join(root, "subscriptions", "ccs-codex-"+id+".json")}
			if _, err := CloseChecked("stuck", pid, id, func() error { return fmt.Errorf("veto") }); err == nil {
				t.Fatal("ignored veto")
			}
			for _, path := range paths {
				if _, err := os.Stat(path); err != nil {
					t.Fatal(err)
				}
			}
			var err error
			if automatic {
				_, err = CloseChecked("stuck", pid, id, func() error { return nil })
			} else {
				_, err = CloseSession("stuck", pid, id)
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range paths {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatal(path, err)
				}
			}
		})
	}
}
