package sessions

import (
	"os"
	"testing"
)

// Which records show their parent launched or adopted the child through
// ccs, the test of an orchestrator.
func TestParentRecLaunched(t *testing.T) {
	for _, c := range []struct {
		source, via string
		want        bool
	}{
		{"", "", true}, // ccs launch, launch_session, ccs adopt, adopt_session
		{SourceDefault, "", true},
		{"reorg", "", true},
		{"handover", "", true},
		{"switch", "", true},
		{"start", ViaProcess, true},
		{"start", ViaLaunchSession, true},
		{"start", ViaCommand, false}, // a command that named it: open-tab.sh, claude --name
		{"start", "", false},         // from a ccs that didn't keep how
		{"brief", "", false},
		{"reorg-run", "", false},
	} {
		if got := (ParentRec{Source: c.source, Via: c.via}).Launched(); got != c.want {
			t.Errorf("source %q via %q: %v, want %v", c.source, c.via, got, c.want)
		}
	}
}

// Moving a record (a handover close, a switch) never makes one that isn't a
// ccs launch into one: a handoff brief's record stays "brief", so the
// session it lands under isn't made an orchestrator by the move.
func TestMoveKeepsWhatARecordIs(t *testing.T) {
	os.Remove(ParentsPath())
	t.Cleanup(func() { os.Remove(ParentsPath()) })
	oldRunning := childRunning
	t.Cleanup(func() { childRunning = oldRunning })
	childRunning = func() func(name, id string) string {
		return func(string, string) string { return "idle" }
	}
	if err := SetParents([]ParentRec{
		{Child: "worker", ChildID: "worker-id", Parent: "lead", ParentID: "lead-id", Source: "brief"},
		{Child: "launched", ChildID: "launched-id", Parent: "worker", ParentID: "worker-id"},
		{Child: "briefed", ChildID: "briefed-id", Parent: "worker", ParentID: "worker-id", Source: "brief"},
		{Child: "named", ChildID: "named-id", Parent: "worker", ParentID: "worker-id", Source: "start", Via: ViaCommand},
	}); err != nil {
		t.Fatal(err)
	}
	moveChildren("worker", "worker-id", HandoverParent{Name: "lead", ID: "lead-id"}, "", "handover", true)
	p := LoadParents().Parents
	if r := p["launched"]; r.Parent != "lead" || r.Source != "handover" || !r.Launched() {
		t.Errorf("a launch moves as a handover: %+v", r)
	}
	if r := p["briefed"]; r.Parent != "lead" || r.Source != "brief" || r.Launched() {
		t.Errorf("a brief's record moves and stays a brief's: %+v", r)
	}
	if r := p["named"]; r.Parent != "lead" || r.Source != "start" || r.Via != ViaCommand || r.Launched() {
		t.Errorf("a command-named record moves and stays one: %+v", r)
	}

	retarget("worker", "worker-id", "worker-new", Agent{ID: "codex"})
	if r := LoadParents().Parents["worker"]; r.ChildID != "worker-new" || r.Source != "brief" {
		t.Errorf("a switch keeps a brief's record a brief's: %+v", r)
	}
}
