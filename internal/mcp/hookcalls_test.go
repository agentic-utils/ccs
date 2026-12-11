package mcp

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// callsIn points the hook's call records at a folder of the test's own. The
// hook a test runs has returned (hookOutput) before the cleanup puts it back.
func callsIn(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := hookCallsDir
	hookCallsDir = func() string { return dir }
	t.Cleanup(func() { hookCallsDir = old })
	return dir
}

func TestHookCallRecordsTheLastCall(t *testing.T) {
	callsIn(t)
	if _, ok := LastHookCall("s-1"); ok {
		t.Fatal("a record before any call")
	}
	noteHookCall("s-1", HookCall{At: 1000, Tool: "Bash", Outcome: CallStarted})
	noteHookCall("s-1", HookCall{At: 1000, Tool: "Bash", WaitAt: 1500, Outcome: CallNoHolder})
	got, ok := LastHookCall("s-1")
	if !ok || got != (HookCall{At: 1000, Tool: "Bash", WaitAt: 1500, Outcome: CallNoHolder}) {
		t.Errorf("got %+v %v", got, ok)
	}
	// A session id is a file name: anything but a plain id is never one.
	for _, bad := range []string{"", "../x", "a/b", "."} {
		noteHookCall(bad, HookCall{At: 1, Outcome: CallHeld})
		if _, ok := LastHookCall(bad); ok {
			t.Errorf("%q was recorded", bad)
		}
	}
}

func TestPruneHookCallsDropsOldRecords(t *testing.T) {
	dir := callsIn(t)
	noteHookCall("old", HookCall{At: 1, Outcome: CallHeld})
	noteHookCall("new", HookCall{At: 1, Outcome: CallHeld})
	past := time.Now().Add(-hookCallKeep - time.Hour)
	os.Chtimes(filepath.Join(dir, "old.json"), past, past)
	pruneHookCalls(time.Now())
	if _, ok := LastHookCall("old"); ok {
		t.Error("a record unwritten for longer than hookCallKeep stayed")
	}
	if _, ok := LastHookCall("new"); !ok {
		t.Error("a fresh record was dropped")
	}
}

// A call belongs to a wait by the wait it recorded, else by starting close
// to it: an earlier prompt's call never explains this one.
func TestHookCallForWait(t *testing.T) {
	since := time.UnixMilli(1_000_000)
	for _, c := range []struct {
		name string
		call HookCall
		want bool
	}{
		{"its recorded wait", HookCall{At: 999_000, WaitAt: 1_000_000}, true},
		{"another recorded wait", HookCall{At: 999_000, WaitAt: 900_000}, false},
		{"started a second before", HookCall{At: 999_000}, true},
		{"started a minute before", HookCall{At: 940_000}, false},
		{"started a minute after", HookCall{At: 1_060_000}, false},
	} {
		if got := c.call.ForWait(since); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
	if (HookCall{At: 1}).ForWait(time.Time{}) {
		t.Error("an unknown wait matched")
	}
}
