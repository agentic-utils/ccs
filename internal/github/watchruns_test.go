package github

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

func TestWatchGaps(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 3, 2, h, m, 0, 0, time.UTC) }
	run := func(a, b time.Time) WatchRun { return WatchRun{a, b} }
	for _, tc := range []struct {
		name  string
		since time.Time
		runs  []WatchRun
		want  time.Duration
	}{
		{"never recorded says nothing", time.Time{}, nil, 0},
		{"one run throughout, the Mac asleep or not", at(1, 0), []WatchRun{run(at(1, 0), at(18, 0))}, 0},
		{"still there: its last beat was a moment ago", at(1, 0), []WatchRun{run(at(1, 0), at(17, 59))}, 0},
		{"a restart is no gap", at(1, 0), []WatchRun{run(at(1, 0), at(12, 0)), run(at(12, 5), at(18, 0))}, 0},
		{"stopped for a while", at(1, 0), []WatchRun{run(at(1, 0), at(12, 0)), run(at(14, 2), at(18, 0))}, 2 * time.Hour},
		{"stopped for good", at(1, 0), []WatchRun{run(at(1, 0), at(15, 58))}, 2 * time.Hour},
		{"stopped before it began", at(1, 0), []WatchRun{run(at(1, 0), at(2, 0))}, 9 * time.Hour},
		{"nothing is known of before the first record", at(17, 0), []WatchRun{run(at(17, 0), at(18, 0))}, 0},
	} {
		if got := (WatchRuns{tc.since, tc.runs}).Unwatched(at(9, 0), at(18, 0), 10*time.Minute); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestWatchRunIsRecorded(t *testing.T) {
	old := state.SettingsPath
	state.SettingsPath = filepath.Join(t.TempDir(), "settings.json")
	t.Cleanup(func() { state.SettingsPath = old })
	long := time.Now().Add(-watchRunKeep - time.Hour).UTC().Round(0)
	if err := noteWatchRun(long, long); err != nil {
		t.Fatal(err)
	}
	recordWatchRun(context.Background())()
	r := LoadWatchRuns()
	if len(r.Runs) != 1 || !r.Since.Equal(long) || time.Since(r.Runs[0].Last) > time.Minute || r.Runs[0].Last.Before(r.Runs[0].Start) {
		t.Errorf("one run, the old one dropped and Since kept: %+v", r)
	}
}

// A big file is read only as far back as needed, whole lines across block
// ends included.
func TestEventsSince(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if l, cut, err := EventsSince(path, time.Now(), 1<<20, "merged"); l != nil || cut || err != nil {
		t.Errorf("no file: %d %v %v", len(l), cut, err)
	}
	start := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	var b bytes.Buffer
	pad := strings.Repeat("x", 700)
	const n = 6000 // about 5 MB, a line a second
	for i := range n {
		kind := "checks_passed"
		if i%10 == 0 {
			kind = "merged"
		}
		// at is GitHub's time, long before the line was written.
		fmt.Fprintf(&b, `{"at":"2026-01-01T00:00:00Z","event":"%s","number":%d,"title":"%s","logged_at":"%s"}`+"\n",
			kind, i, pad, start.Add(time.Duration(i)*time.Second).Format(loggedAtLayout))
	}
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	from := start.Add(2000 * time.Second)
	lines, cut, err := EventsSince(path, from, 32<<20, "merged")
	if err != nil || cut || len(lines) != (n-2000)/10 {
		t.Fatalf("%d lines, cut %v, %v", len(lines), cut, err)
	}
	for i, l := range lines {
		if !bytes.Contains(l, fmt.Appendf(nil, `"number":%d,`, 2000+10*i)) || l[len(l)-1] != '}' {
			t.Fatalf("line %d out of order or cut: %.60s", i, l)
		}
	}
	if lines, cut, _ = EventsSince(path, from, 1<<20, "merged"); !cut || len(lines) == 0 || len(lines) >= (n-2000)/10 {
		t.Errorf("the limit came first: %d lines, cut %v", len(lines), cut)
	}
	if lines, cut, _ = EventsSince(path, time.Time{}, 32<<20, "merged"); cut || len(lines) != n/10 {
		t.Errorf("the whole file: %d lines, cut %v", len(lines), cut)
	}
}
