package mcp

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
)

func stubReloads(t *testing.T, live map[string]sessions.LiveSession) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "hook-reloads")
	oldDir, oldLive, oldNow, oldSleep, oldWait := reloadDir, reloadSessions, reloadNow, reloadSleep, reloadWait
	reloadDir = func() string { return dir }
	reloadSessions = func() map[string]sessions.LiveSession { return live }
	t.Cleanup(func() {
		reloadDir, reloadSessions, reloadNow, reloadSleep, reloadWait = oldDir, oldLive, oldNow, oldSleep, oldWait
	})
	return dir
}

func configChange(t *testing.T, id string, at time.Time) {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"hook_event_name": "ConfigChange", "session_id": id, "source": "user_settings"})
	configChangeHook(bytes.NewReader(b), at)
}

// Every hook gets the one longest timeout, so a future ccs never has to
// change the settings for a new limit; the limits are the binary's own.
func TestEveryHookHasTheLongestTimeout(t *testing.T) {
	for _, h := range ourHooks {
		if h.Timeout != hookTimeout {
			t.Errorf("%s: timeout %d, want %d", h.Event, h.Timeout, hookTimeout)
		}
		if _, ok := hookWatchdog[h.Sub]; !ok {
			t.Errorf("%s: no watchdog in the binary", h.Sub)
		}
		if d := hookWatchdog[h.Sub]; d >= HookTimeout {
			t.Errorf("%s: watchdog %s must end it before Claude Code would", h.Sub, d)
		}
	}
	path := claudeSettingsPath()
	t.Cleanup(func() { os.Remove(path); os.Remove(path + backupSuffix); os.Remove(path + removedSuffix) })
	if _, err := editHookSettings(path, true); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if n := strings.Count(string(b), `"timeout": 2000000`); n != len(ourHooks) {
		t.Errorf("%d hooks with the longest timeout, want %d: %s", n, len(ourHooks), b)
	}
}

func TestConfigChangeHookRecordsTheSession(t *testing.T) {
	dir := stubReloads(t, nil)
	at := time.Now().Add(-time.Minute).Truncate(time.Second)
	configChange(t, "5bc78757-8c93-4766-8c76-6f3903e2d1f5", at)
	configChange(t, "../escape", at)
	b, _ := json.Marshal(map[string]string{"hook_event_name": "Stop", "session_id": "other"})
	configChangeHook(bytes.NewReader(b), at)
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 || ents[0].Name() != "5bc78757-8c93-4766-8c76-6f3903e2d1f5" {
		t.Fatalf("records: %v", ents)
	}
	if got := reloadedSince(at); !got["5bc78757-8c93-4766-8c76-6f3903e2d1f5"] {
		t.Errorf("reloaded at %s: %v", at, got)
	}
	if got := reloadedSince(at.Add(time.Second)); len(got) != 0 {
		t.Errorf("nothing since: %v", got)
	}
	var out bytes.Buffer
	if code := RunHook([]string{"config-change"}, strings.NewReader("{}"), &out, &out); code != 0 || out.Len() != 0 {
		t.Errorf("config-change never fails or prints: %d %q", code, out.String())
	}
}

func TestReloadReport(t *testing.T) {
	live := map[string]sessions.LiveSession{
		"aaaaaaaa-1": {PID: 1, Stat: sessions.SessionStat{Name: "worker"}},
		"bbbbbbbb-2": {PID: 2},
	}
	stubReloads(t, live)
	changedAt := time.Now().Truncate(time.Second)
	reloadSleep = func(time.Duration) {}

	var out bytes.Buffer
	reloadReport(hookEdit{Changed: []string{"ConfigChange"}}, changedAt, &out)
	if !strings.Contains(out.String(), "No restart needed") || !strings.Contains(out.String(), "From the next change") {
		t.Errorf("the edit that adds ConfigChange can't confirm: %s", out.String())
	}

	// One reloads, the other never says so before the wait ends.
	configChange(t, "aaaaaaaa-1", changedAt)
	now := changedAt
	reloadNow = func() time.Time { now = now.Add(time.Second); return now }
	out.Reset()
	reloadReport(hookEdit{Changed: []string{"Stop"}, ConfirmsReload: true}, changedAt, &out)
	if s := out.String(); !strings.Contains(s, "1 of 2") || !strings.Contains(s, "bbbbbbbb") || strings.Contains(s, "worker") {
		t.Errorf("names the one that didn't reload: %s", s)
	}

	configChange(t, "bbbbbbbb-2", changedAt.Add(time.Second))
	out.Reset()
	reloadReport(hookEdit{Changed: []string{"Stop"}, ConfirmsReload: true}, changedAt, &out)
	if !strings.Contains(out.String(), "No restart needed: all 2") {
		t.Errorf("both reloaded: %s", out.String())
	}
}

func TestEditReportsWhatItChanged(t *testing.T) {
	path := claudeSettingsPath()
	t.Cleanup(func() { os.Remove(path); os.Remove(path + backupSuffix); os.Remove(path + removedSuffix) })
	os.WriteFile(path, []byte(`{"hooks":{"PermissionRequest":[{"matcher":"*","hooks":[{"type":"command","command":"/opt/homebrew/bin/ccs hook permission","timeout":1860}]}]}}`), 0o600)
	_, edit, err := editHookSettingsReport(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if edit.ConfirmsReload || edit.OldPermission != 31*time.Minute || len(edit.Changed) != len(ourHooks) {
		t.Errorf("first install: %+v", edit)
	}
	b, _ := os.ReadFile(path)
	os.WriteFile(path, []byte(strings.Replace(string(b), "hook stop", "hook stop-old", 1)), 0o600)
	_, edit, _ = editHookSettingsReport(path, true)
	if !edit.ConfirmsReload || edit.OldPermission != HookTimeout {
		t.Errorf("with ConfigChange installed: %+v", edit)
	}
}

func TestWatchdogEndsAStuckHook(t *testing.T) {
	exited := make(chan int, 1)
	oldExit, oldDog := hookExit, hookWatchdog
	hookExit = func(code int) { exited <- code }
	hookWatchdog = map[string]time.Duration{"fast": 10 * time.Millisecond, "slow": time.Hour}
	t.Cleanup(func() { hookExit, hookWatchdog = oldExit, oldDog })

	stop := armWatchdog("slow")
	stop()
	armWatchdog("nothing")()
	defer armWatchdog("fast")()
	select {
	case code := <-exited:
		if code != 0 {
			t.Errorf("exits 0, no decision: %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the watchdog never fired")
	}
}
