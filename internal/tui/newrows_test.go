package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// A running session nobody has written to yet has a row, found by its name,
// which becomes the session's own once it has a message.
func TestSessionWithNoMessageIsListed(t *testing.T) {
	m := chatModel(t)
	projects := t.TempDir()
	old := transcript.GetProjectsDir
	transcript.GetProjectsDir = func() string { return projects }
	t.Cleanup(func() { transcript.GetProjectsDir = old })
	scan := map[string]sessions.LiveSession{
		"fresh-id": {PID: os.Getpid(), Start: "Mon Nov  2 10:00:00 2026", Stat: sessions.SessionStat{Status: "idle", Name: "made-up-fresh", Cwd: "/tmp/demo-app"}},
		"sdk-id":   {PID: os.Getpid(), Entrypoint: "sdk-cli", Stat: sessions.SessionStat{Status: "busy", Name: "made-up-script"}},
	}
	tick := func(ids ...string) {
		live, stats := map[string]bool{"live": true}, map[string]sessions.SessionStat{}
		for _, id := range ids {
			live[id], stats[id] = true, scan[id].Stat
		}
		res, _ := m.Update(liveMsg{live: live, stats: stats, scan: scan, newRows: newRowsFor(ids, scan), newKnown: true, gen: m.gen})
		m = res.(model)
	}
	tick("fresh-id", "sdk-id")
	if got := search(&m, "made-up"); len(got) != 1 || got[0] != "fresh-id" {
		t.Fatalf("found by its name, and a script's run isn't listed: %q", got)
	}
	m.cursor = m.cursorOf("fresh-id")
	if v := strip2(m.View()); !strings.Contains(v, "made-up-fresh") || !strings.Contains(v, "no message yet") {
		t.Errorf("the screen says it has no message yet:\n%s", v)
	}
	search(&m, "")
	if id, _, ok := m.nextWaiting(); ok && id == "fresh-id" {
		t.Error("nothing to read, so it isn't a stop of Tab's")
	}
	m.cursor = m.cursorOf("fresh-id")
	if !m.refuseNewRow() || m.errorMsg != newRowNote {
		t.Errorf("nothing to fork, delete or shrink: %q", m.errorMsg)
	}

	// A full scan knows nothing of it, and keeps it.
	m.applyRefresh(refreshMsg{items: buildItems([]transcript.Conversation{{SessionID: "live", Title: "Busy one", LastTimestamp: "2026-09-29T10:00:00Z"}})})
	if m.cursorOf("fresh-id") < 0 {
		t.Fatal("a refresh keeps the row")
	}

	// Its first message: the next tick lists the session itself.
	line, _ := json.Marshal(map[string]any{"type": "user", "timestamp": time.Now().UTC().Format(time.RFC3339), "cwd": "/tmp/demo-app", "message": map[string]any{"role": "user", "content": "paint the fence"}})
	path := filepath.Join(projects, "demo", "fresh-id.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	tick("fresh-id")
	i, ok := m.itemAt("fresh-id")
	if !ok || isNewRow(m.items[i].conv) || len(m.items[i].conv.Messages) != 1 {
		t.Fatalf("the session's own row: %v %+v", ok, m.items)
	}
	tick("fresh-id") // still handed over, before the scan has it: once
	n := 0
	for _, it := range m.items {
		if it.conv.SessionID == "fresh-id" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("listed %d times", n)
	}
}

// A session that ended with nothing said leaves no row.
func TestNewRowGoesWithItsSession(t *testing.T) {
	m := chatModel(t)
	row := newRowConv("fresh-id", sessions.LiveSession{Stat: sessions.SessionStat{Name: "made-up-fresh"}})
	res, _ := m.Update(liveMsg{live: map[string]bool{"fresh-id": true}, newRows: []transcript.Conversation{row}, newKnown: true, gen: m.gen})
	m = res.(model)
	if m.cursorOf("fresh-id") < 0 {
		t.Fatal("listed while it runs")
	}
	res, _ = m.Update(liveMsg{live: map[string]bool{}, newKnown: true, gen: m.gen})
	if m = res.(model); m.cursorOf("fresh-id") >= 0 {
		t.Error("gone with its session")
	}
}
