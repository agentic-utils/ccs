package mcp

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
)

// useTreeWidthFiles points the snapshot file and launch-parents.json at a
// temp folder for one test.
func useTreeWidthFiles(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	oldLog, oldParents, oldTop := state.TreeWidthLogPath, sessions.ParentsPath, reportTopID
	t.Cleanup(func() { state.TreeWidthLogPath, sessions.ParentsPath, reportTopID = oldLog, oldParents, oldTop })
	state.TreeWidthLogPath = filepath.Join(dir, "tree-width.jsonl")
	sessions.ParentsPath = func() string { return filepath.Join(dir, "launch-parents.json") }
	reportTopID = func() (string, string) { return "", "" }
	return dir
}

func TestTreeWidthLinesCountsRunningSessionsOnly(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	// boss (running) -> lead (running) -> w1, w2 (running); boss -> solo
	// (running, no children); gone (not running) -> orphan (running).
	// "parked" was recorded under boss but isn't running.
	rows := []TriageRow{
		{Name: "boss", Session: "boss-id"},
		{Name: "lead", Session: "lead-id", Parent: "boss"},
		{Name: "w1", Session: "w1-id", Parent: "lead"},
		{Name: "w2", Session: "w2-id", Parent: "lead"},
		{Name: "solo", Session: "solo-id", Parent: "boss"},
		{Name: "orphan", Session: "orphan-id", Parent: "gone"},
		{Name: "orphan-kid", Session: "ok-id", Parent: "orphan"},
	}
	parentOf := map[string]string{"lead": "boss", "solo": "boss", "parked": "boss", "gone": "root"}
	got := treeWidthLines(rows, parentOf, at)
	want := []TreeWidthLine{
		{At: "2026-12-01T10:00:00Z", Parent: "boss", ParentID: "boss-id", Top: "boss", Depth: 0, Children: 2, Descendants: 4, MaxDepthBelow: 2},
		{At: "2026-12-01T10:00:00Z", Parent: "lead", ParentID: "lead-id", Top: "boss", Depth: 1, Children: 2, Descendants: 2, MaxDepthBelow: 1},
		// orphan's parent isn't running, but the depth goes up through the
		// records: orphan -> gone -> root.
		{At: "2026-12-01T10:00:00Z", Parent: "orphan", ParentID: "orphan-id", Top: "root", Depth: 2, Children: 1, Descendants: 1, MaxDepthBelow: 1},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d lines, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// The scorecard and tree-stats measure one depth, past a closed session too.
func TestTreeWidthDepthAgreesWithTheScorecard(t *testing.T) {
	f := sessions.ParentsFile{Parents: map[string]sessions.ParentRec{}}
	for child, parent := range map[string]string{"solo": "boss", "gone": "boss", "orphan": "gone", "old": "orphan", "older": "old"} {
		f.Parents[child] = sessions.ParentRec{Child: child, Parent: parent, ParentID: parent + "-id"}
	}
	nodes, parentOf, _ := sessions.OrgTree(f, "boss-id", "boss", sessions.ParentRec.Launched)
	for _, tc := range []struct {
		running []string
		depth   int
	}{
		{[]string{"boss", "solo"}, 1},                  // everything deeper has closed
		{[]string{"boss", "solo", "orphan"}, 2},        // under a closed parent: where it was
		{[]string{"boss", "solo", "orphan", "old"}, 3}, // running, too deep
	} {
		run := map[string]bool{}
		var rows []TriageRow
		for _, n := range tc.running {
			run[n] = true
			rows = append(rows, TriageRow{Name: n, Session: n + "-id", Parent: parentOf[n]})
		}
		names, depth := sessions.Subtree(nodes, "boss", func(n string) bool { return run[n] })
		lines := treeWidthLines(rows, parentOf, time.Now())
		if len(names) != 5 || depth != tc.depth || lines[0].Parent != "boss" || lines[0].MaxDepthBelow != tc.depth || lines[0].Descendants != len(tc.running)-1 {
			t.Errorf("%v running: scorecard %d deep of %d sessions, tree-stats %+v; want %d deep", tc.running, depth, len(names), lines[0], tc.depth)
		}
	}
}

func TestTreeWidthLinesSurvivesALoop(t *testing.T) {
	rows := []TriageRow{{Name: "a", Parent: "b"}, {Name: "b", Parent: "a"}}
	got := treeWidthLines(rows, nil, time.Now())
	if len(got) != 2 {
		t.Fatalf("got %+v, want a line for each", got)
	}
	for _, l := range got {
		if l.Children != 1 || l.Descendants != 1 || l.Depth != 1 {
			t.Errorf("loop line = %+v", l)
		}
	}
}

func TestWriteTreeWidthAboutEveryTenMinutes(t *testing.T) {
	useTreeWidthFiles(t)
	rows := []TriageRow{{Name: "boss", Session: "boss-id"}, {Name: "kid", Session: "kid-id", Parent: "boss"}}
	now := time.Now()
	if err := writeTreeWidth(rows, now); err != nil {
		t.Fatal(err)
	}
	if err := writeTreeWidth(rows, now.Add(3*time.Minute)); err != nil { // the file was just written: not due
		t.Fatal(err)
	}
	lines, err := readTreeWidth(now.Add(-time.Hour))
	if err != nil || len(lines) != 1 {
		t.Fatalf("after two ticks 3m apart: %+v, %v; want one line", lines, err)
	}
	old := now.Add(-treeWidthEvery)
	os.Chtimes(state.TreeWidthLogPath, old, old)
	if err := writeTreeWidth(rows, now); err != nil {
		t.Fatal(err)
	}
	if lines, _ := readTreeWidth(now.Add(-time.Hour)); len(lines) != 2 {
		t.Fatalf("after ten minutes: %d lines, want 2", len(lines))
	}
}

func TestWriteTreeWidthNothingWithoutATree(t *testing.T) {
	useTreeWidthFiles(t)
	if err := writeTreeWidth([]TriageRow{{Name: "alone", Session: "alone-id"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(state.TreeWidthLogPath); !os.IsNotExist(err) {
		t.Fatalf("a snapshot with no parent wrote the file: %v", err)
	}
}

func TestWatchSessionsTreeWidthFlag(t *testing.T) {
	useTreeWidthFiles(t)
	oldLive := liveSessions
	t.Cleanup(func() { liveSessions = oldLive })
	liveSessions = func() map[string]sessions.LiveSession { return nil }
	// No running sessions: nothing to write either way; this checks the
	// option reaches the tick without error.
	for _, on := range []bool{false, true} {
		if err := WatchSessions(github.SessionTickOpts{StallAfter: DefaultStallAfter, Now: time.Now(), TreeWidth: on}); err != nil {
			t.Fatalf("TreeWidth %v: %v", on, err)
		}
	}
}

func TestTreeStatsAndReadingRotatedFile(t *testing.T) {
	useTreeWidthFiles(t)
	now := time.Now().UTC()
	line := func(ago time.Duration, parent string, kids, depth, below int) []byte {
		data, _ := json.Marshal(TreeWidthLine{At: now.Add(-ago).Format(time.RFC3339), Parent: parent, Top: "boss", Children: kids, Depth: depth, MaxDepthBelow: below})
		return append(data, '\n')
	}
	var older, newer bytes.Buffer
	older.Write(line(40*24*time.Hour, "boss", 99, 0, 1)) // outside the period
	for i := 1; i <= 10; i++ {
		older.Write(line(time.Duration(i)*time.Hour, "boss", i, 0, 1))
	}
	newer.WriteString("not json\n")
	newer.Write(line(time.Minute, "lead", 3, 1, 2)) // 1 + 2 levels: over MaxDepth
	os.WriteFile(state.TreeWidthLogPath+".1", older.Bytes(), 0o644)
	os.WriteFile(state.TreeWidthLogPath, newer.Bytes(), 0o644)

	lines, err := readTreeWidth(now.AddDate(0, 0, -30))
	if err != nil || len(lines) != 11 {
		t.Fatalf("read %d lines, %v; want 11", len(lines), err)
	}
	stats := treeStats(lines)
	if len(stats) != 3 || stats[0].Parent != "" || stats[1].Parent != "boss" || stats[2].Parent != "lead" {
		t.Fatalf("stats = %+v", stats)
	}
	boss := stats[1]
	if boss.Samples != 10 || boss.Median != 5 || boss.P90 != 9 || boss.Max != 10 || boss.OverSpan != 4 || boss.OverDepth != 0 {
		t.Errorf("boss = %+v", boss)
	}
	if all := stats[0]; all.Samples != 11 || all.Max != 10 || all.MaxDepth != 3 || all.OverDepth != 1 {
		t.Errorf("every parent = %+v", all)
	}

	var out, errOut bytes.Buffer
	if code := RunTreeStats([]string{"--days", "30"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "(every parent)") || !strings.Contains(out.String(), "boss") {
		t.Errorf("table:\n%s", out.String())
	}
	out.Reset()
	if code := RunTreeStats([]string{"--json"}, &out, &errOut); code != 0 {
		t.Fatalf("--json exit %d", code)
	}
	var got struct{ Stats []TreeStat }
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || len(got.Stats) != 3 {
		t.Errorf("--json = %s (%v)", out.String(), err)
	}
}

func TestTreeStatsNoSnapshots(t *testing.T) {
	useTreeWidthFiles(t)
	var out, errOut bytes.Buffer
	if code := RunTreeStats(nil, &out, &errOut); code != 0 || !strings.Contains(out.String(), "no snapshots") {
		t.Errorf("exit %d, out %q", code, out.String())
	}
	out.Reset()
	RunTreeStats([]string{"--json"}, &out, &errOut)
	if !strings.Contains(out.String(), `"stats": []`) {
		t.Errorf("--json with nothing = %s", out.String())
	}
}

func TestAppendLinesRotates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.jsonl")
	if err := state.AppendLines(path, []byte("one\n"), 2); err != nil {
		t.Fatal(err)
	}
	if err := state.AppendLines(path, []byte("two\n"), 2); err != nil { // over the limit: one goes to .1
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path + ".1"); string(b) != "one\n" {
		t.Errorf(".1 = %q", b)
	}
	if b, _ := os.ReadFile(path); string(b) != "two\n" {
		t.Errorf("file = %q", b)
	}
}

// A parent renamed between snapshots is one parent, under its last name.
func TestTreeStatsAfterARename(t *testing.T) {
	stats := treeStats([]TreeWidthLine{
		{Parent: "boss", ParentID: "boss-id", Children: 2},
		{Parent: "boss-new", ParentID: "boss-id", Children: 4},
		{Parent: "boss", ParentID: "other-id", Children: 1},
	})
	if len(stats) != 3 || stats[1].Parent != "boss-new" || stats[1].Samples != 2 || stats[2].Parent != "boss" || stats[2].Samples != 1 {
		t.Errorf("stats: %+v", stats)
	}
}
