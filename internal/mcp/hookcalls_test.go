package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// asSession is a hook input for a session of the test's own: hooks other
// tests leave running write their records into the same folder (never
// swapped, since they read it), so a test reads only its own session's.
func asSession(t *testing.T, input string) (string, string) {
	t.Helper()
	id := "s-" + strings.NewReplacer("/", "-", " ", "-", "'", "", ",", "").Replace(t.Name())
	if len(id) > 80 {
		id = id[:80]
	}
	os.Remove(filepath.Join(hookCallsDir(), id+".json")) // an earlier run's (-count)
	return strings.Replace(input, `"session_id":"s-1"`, `"session_id":"`+id+`"`, 1), id
}

func TestHookCallRecordsTheLastCall(t *testing.T) {
	_, id := asSession(t, bashHook)
	if _, ok := LastHookCall(id); ok {
		t.Fatal("a record before any call")
	}
	noteHookCall(id, HookCall{At: 1000, Tool: "Bash", Outcome: CallStarted})
	noteHookCall(id, HookCall{At: 1000, Tool: "Bash", WaitAt: 1500, Outcome: CallNoHolder})
	got, ok := LastHookCall(id)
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
	dir := hookCallsDir()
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
