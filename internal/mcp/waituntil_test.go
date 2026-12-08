package mcp

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
)

func TestParseUntil(t *testing.T) {
	loc := time.FixedZone("here", 3600)
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, loc)
	for in, want := range map[string]time.Time{
		"90m":                  now.Add(90 * time.Minute),
		"3d":                   now.Add(72 * time.Hour),
		"2026-11-19":           time.Date(2026, 11, 19, 9, 0, 0, 0, loc),
		"2026-11-19 14:30":     time.Date(2026, 11, 19, 14, 30, 0, 0, loc),
		"2026-11-19T14:30":     time.Date(2026, 11, 19, 14, 30, 0, 0, loc),
		"2026-11-19T14:30:00Z": time.Date(2026, 11, 19, 14, 30, 0, 0, time.UTC),
		"15:00":                time.Date(2026, 11, 17, 15, 0, 0, 0, loc),
		"09:00":                time.Date(2026, 11, 18, 9, 0, 0, 0, loc), // passed today: tomorrow
	} {
		got, err := parseUntil(in, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("%s: %v %v, want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"soon", "2026-11-16", "-1h", "40d"} {
		if _, err := parseUntil(in, now); err == nil {
			t.Errorf("%s should be refused", in)
		}
	}
}

// The tool and the CLI mark the calling session, show its mark and clear it.
func TestWaitUntilToolAndCLI(t *testing.T) {
	path := filepath.Join(t.TempDir(), "waits.json")
	oldPath, oldCaller := waitsPath, sessions.CallingSession
	waitsPath = func() string { return path }
	t.Cleanup(func() { waitsPath, sessions.CallingSession = oldPath, oldCaller })

	if _, err := waitUntilCall(json.RawMessage(`{"until":"2h"}`)); err == nil {
		t.Error("no calling session: refused")
	}
	sessions.CallingSession = func() (sessions.Caller, bool) { return sessions.Caller{ID: "s-1", Name: "made-up-check"}, true }
	out, err := waitUntilCall(json.RawMessage(`{"until":"2h","why":"a reply from the vendor"}`))
	if err != nil || !strings.Contains(out, "made-up-check waits until") || !strings.Contains(out, "a reply from the vendor") {
		t.Fatalf("set: %q %v", out, err)
	}
	if m, ok := activeWaits(time.Now())["s-1"]; !ok || m.Name != "made-up-check" || m.Why != "a reply from the vendor" {
		t.Errorf("recorded: %+v", m)
	}
	if out, _ := waitUntilCall(nil); !strings.Contains(out, "waits until") {
		t.Errorf("shown: %q", out)
	}
	if _, err := waitUntilCall(json.RawMessage(`{"until":"whenever"}`)); err == nil {
		t.Error("an unreadable time is refused")
	}
	var o, e bytes.Buffer
	if code := RunWaitUntil([]string{"--clear"}, &o, &e); code != 0 || !strings.Contains(o.String(), "no longer marked") {
		t.Errorf("cleared: %d %q %q", code, o.String(), e.String())
	}
	if _, ok := activeWaits(time.Now())["s-1"]; ok {
		t.Error("gone once cleared")
	}
	o.Reset()
	day := time.Now().Add(48 * time.Hour).Format("2006-01-02")
	if code := RunWaitUntil([]string{day, "10:15", "the", "call"}, &o, &e); code != 0 || !strings.Contains(o.String(), "10:15") || !strings.Contains(o.String(), ": the call") {
		t.Errorf("a date and time as two words: %d %q %q", code, o.String(), e.String())
	}
	o.Reset()
	if code := RunWaitUntil(nil, &o, &e); code != 0 || !strings.Contains(o.String(), "waits until") {
		t.Errorf("no argument shows it: %q", o.String())
	}
}
