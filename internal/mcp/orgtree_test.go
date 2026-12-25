package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// orgFixture writes recs as launch-parents.json, puts "boss-id" in
// orchestrator.json, and says the child ids in spawned are claude -p runs
// or teammates.
func orgFixture(t *testing.T, recs map[string]sessions.ParentRec, spawned map[string]bool) {
	t.Helper()
	dir := t.TempDir()
	oldParents, oldTop, oldSpawned, oldProjects := sessions.ParentsPath, reportTopID, reportChildSpawned, transcript.GetProjectsDir
	t.Cleanup(func() {
		sessions.ParentsPath, reportTopID, reportChildSpawned, transcript.GetProjectsDir = oldParents, oldTop, oldSpawned, oldProjects
	})
	transcript.GetProjectsDir = func() string { return filepath.Join(dir, "projects") }
	sessions.ParentsPath = func() string { return filepath.Join(dir, "launch-parents.json") }
	reportTopID = func() (string, string) { return "boss-id", "boss" }
	reportChildSpawned = func(id string) bool { return spawned[id] }
	data, _ := json.Marshal(sessions.ParentsFile{Parents: recs})
	os.WriteFile(sessions.ParentsPath(), data, 0o600)
}

// Only the orchestrator in orchestrator.json and sessions that launched or
// adopted another through ccs get a scorecard. A parent only of claude -p
// runs, teammates, sessions a handoff brief or a command named, or of a
// SessionStart record from before ccs kept how it was found, is a worker:
// kept in the tree, so what is under it counts for the orchestrator above.
func TestOrgTreeOnlyRealOrchestrators(t *testing.T) {
	rec := func(child, parent, source, via string) sessions.ParentRec {
		return sessions.ParentRec{Child: child, ChildID: child + "-id", Parent: parent, ParentID: parent + "-id", Source: source, Via: via}
	}
	orgFixture(t, map[string]sessions.ParentRec{
		"launcher-a":  rec("launcher-a", "boss", "", ""),
		"kid-a":       rec("kid-a", "launcher-a", "", ""), // launch_session or ccs launch
		"adopter":     rec("adopter", "boss", "", ""),
		"kid-adopted": rec("kid-adopted", "adopter", "", ""), // ccs adopt writes the same
		"forker":      rec("forker", "boss", "", ""),
		"kid-fork":    rec("kid-fork", "forker", "start", sessions.ViaProcess),
		"caller":      rec("caller", "boss", "", ""),
		"kid-called":  rec("kid-called", "caller", "start", sessions.ViaLaunchSession),
		"switcher":    rec("switcher", "boss", "", ""),
		"kid-switch":  rec("kid-switch", "switcher", "switch", ""),
		"reorged":     rec("reorged", "boss", "", ""),
		"kid-reorg":   rec("kid-reorg", "reorged", "reorg", ""),

		"scripter":    rec("scripter", "boss", "", ""),
		"run-1":       rec("run-1", "scripter", "start", sessions.ViaProcess), // claude -p, from before the hook skipped them
		"run-2":       rec("run-2", "scripter", "", ""),
		"lead":        rec("lead", "boss", "", ""),
		"teammate":    rec("teammate", "lead", "start", sessions.ViaProcess),
		"briefer":     rec("briefer", "boss", "", ""),
		"kid-brief":   rec("kid-brief", "briefer", "brief", ""),
		"opener":      rec("opener", "boss", "", ""),
		"kid-opened":  rec("kid-opened", "opener", "start", sessions.ViaCommand),
		"oldhook":     rec("oldhook", "boss", "", ""),
		"kid-oldhook": rec("kid-oldhook", "oldhook", "start", ""),
		"reorg-run":   rec("reorg-run", "boss", "reorg-run", ""),
	}, map[string]bool{"run-1-id": true, "run-2-id": true, "teammate-id": true})

	nodes, parentOf, top := orgTree(nil)
	if top != "boss" || !nodes["boss"].Orchestrator {
		t.Fatalf("the one in orchestrator.json is the top orchestrator: %q %+v", top, nodes["boss"])
	}
	for _, name := range []string{"launcher-a", "adopter", "forker", "caller", "switcher", "reorged"} {
		if n := nodes[name]; n == nil || !n.Orchestrator {
			t.Errorf("%s launched or adopted a session through ccs: an orchestrator: %+v", name, n)
		}
	}
	for _, name := range []string{"scripter", "lead", "briefer", "opener", "oldhook"} {
		if n := nodes[name]; n == nil || n.Orchestrator {
			t.Errorf("%s is a worker: in the tree, not an orchestrator: %+v", name, n)
		}
	}
	if parentOf["run-1"] != "scripter" || parentOf["scripter"] != "boss" {
		t.Errorf("a worker's children stay in the tree: %v", parentOf)
	}
	if names, _ := sessions.Subtree(nodes, "boss", func(string) bool { return true }); !names["run-1"] || !names["kid-brief"] {
		t.Errorf("what is under a worker counts for the orchestrator above: %v", names)
	}
}

// ccs watch's daily scorecard goes to running orchestrators only: never to
// a running worker whose only child is a claude -p run its Bash started.
func TestDailyScorecardSkipsWorkers(t *testing.T) {
	live := map[string]sessions.LiveSession{
		"boss-id":   {PID: 11, Stat: sessions.SessionStat{Name: "boss"}},
		"sub-id":    {PID: 12, Stat: sessions.SessionStat{Name: "sub"}},
		"runner-id": {PID: 13, Stat: sessions.SessionStat{Name: "runner"}},
	}
	sent, _, _ := scorecardFixture(t, live)
	oldSpawned := reportChildSpawned
	t.Cleanup(func() { reportChildSpawned = oldSpawned })
	reportChildSpawned = func(id string) bool { return id == "run-id" }
	sessions.SetParents([]sessions.ParentRec{
		{Child: "runner", ChildID: "runner-id", Parent: "boss", ParentID: "boss-id"},
		{Child: "run", ChildID: "run-id", Parent: "runner", ParentID: "runner-id", Source: "start", Via: sessions.ViaProcess},
	})
	tickScorecards(t, localAt(15, 9, 0))
	if len(*sent) != 2 || slices.Contains(*sent, "runner-id") {
		t.Fatalf("boss and sub only, not the worker: %v", *sent)
	}
}

// Only a worker under the top one: the report has just the top one, and a
// tree with no orchestrator at all says so.
func TestBuildReportSkipsWorkers(t *testing.T) {
	orgFixture(t, map[string]sessions.ParentRec{
		"worker": {Child: "worker", ChildID: "worker-id", Parent: "boss", ParentID: "boss-id"},
		"run":    {Child: "run", ChildID: "run-id", Parent: "worker", ParentID: "worker-id", Source: "start", Via: sessions.ViaProcess},
	}, map[string]bool{"run-id": true})
	now := time.Now()
	opts := ReportOpts{From: now.Add(-48 * time.Hour), To: now.Add(-24 * time.Hour), Now: now} // a past period: no live scan
	cards, err := BuildReport(opts)
	if err != nil || len(cards) != 1 || cards[0].Orchestrator != "boss" {
		t.Fatalf("boss only, not the worker that ran claude -p: %v %+v", err, cards)
	}
	if cards[0].Sessions != 2 {
		t.Errorf("boss answers for the worker and its run: %d", cards[0].Sessions)
	}
	if _, err := BuildReport(ReportOpts{From: opts.From, To: opts.To, Now: now, Orchestrator: "worker"}); err == nil {
		t.Error("asking for a worker's scorecard is an error: it has none")
	}

	orgFixture(t, map[string]sessions.ParentRec{
		"run":  {Child: "run", ChildID: "run-id", Parent: "worker", ParentID: "worker-id", Source: "start", Via: sessions.ViaProcess},
		"kid":  {Child: "kid", ChildID: "kid-id", Parent: "worker", ParentID: "worker-id", Source: "brief"},
		"kid2": {Child: "kid2", ChildID: "kid2-id", Parent: "worker", ParentID: "worker-id", Source: "start", Via: sessions.ViaCommand},
	}, map[string]bool{"run-id": true})
	reportTopID = func() (string, string) { return "", "" }
	if _, err := BuildReport(opts); err != errNoOrchestrator {
		t.Errorf("no orchestrator.json and only workers: %v", err)
	}
}
