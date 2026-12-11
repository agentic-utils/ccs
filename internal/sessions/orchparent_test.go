package sessions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// writeOrchRecord writes orchestrator.json for the rest of the test.
func writeOrchRecord(t *testing.T, body string) {
	t.Helper()
	path := state.OrchestratorPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(path, []byte(body), 0o600)
	t.Cleanup(func() { os.Remove(path) })
}

func TestIsOrchestrator(t *testing.T) {
	os.Remove(state.OrchestratorPath())
	if !IsOrchestrator("orchestrator", "") || IsOrchestrator("worker", "") {
		t.Error("with no record, ccs orchestrator's default name is the orchestrator")
	}
	writeOrchRecord(t, `{"session_id":"boss-id","name":"boss"}`)
	if !IsOrchestrator("boss", "") || !IsOrchestrator("", "boss-id") || !IsOrchestrator("renamed", "boss-id") {
		t.Error("the recorded session, by name or id")
	}
	if IsOrchestrator("orchestrator", "") || IsOrchestrator("worker", "w-id") {
		t.Error("only the recorded one")
	}
	writeOrchRecord(t, `{"session_id":"","name":"boss","released":true}`)
	if IsOrchestrator("", "boss-id") {
		t.Error("a released record names no session")
	}
}

// A ccs launch of the orchestrator's name from inside another session (a
// one-off relaunch session, say) never records that session as its parent.
func TestOrchestratorLaunchRecordsNoParent(t *testing.T) {
	writeOrchRecord(t, `{"session_id":"boss-id","name":"boss"}`)
	callAs(t, Caller{ID: "relaunch-id", Name: "relaunch"}, true)
	if _, ok := recordLaunchParent("boss", 0); ok {
		t.Error("a launch of the orchestrator's name records no parent")
	}
	if _, ok := LoadParents().Parents["boss"]; ok {
		t.Error("nothing written for it")
	}
	if _, ok := recordLaunchParent("worker", 0); !ok {
		t.Error("anyone else still gets its parent")
	}
}

// SetParents is the last guard for every writer: a record making the
// orchestrator a child, by name or by id, is never written.
func TestSetParentsNeverPutsTheOrchestratorUnderAnyone(t *testing.T) {
	writeOrchRecord(t, `{"session_id":"boss-id","name":"boss"}`)
	callAs(t, Caller{}, false)
	SetParents([]ParentRec{
		{Child: "boss", Parent: "relaunch"},
		{Child: "renamed", ChildID: "boss-id", Parent: "relaunch"},
		{Child: "worker", Parent: "boss"},
	})
	f := LoadParents()
	if _, ok := f.Parents["boss"]; ok {
		t.Error("not by name")
	}
	if _, ok := f.Parents["renamed"]; ok {
		t.Error("not by id")
	}
	if f.Parents["worker"].Parent != "boss" {
		t.Error("its children are recorded as ever")
	}
}

func TestAdoptRefusesTheOrchestratorAsAChild(t *testing.T) {
	writeOrchRecord(t, `{"session_id":"boss-id","name":"boss"}`)
	callAs(t, Caller{ID: "relaunch-id", Name: "relaunch"}, true)
	if _, err := Adopt("boss", ""); err == nil || !strings.Contains(err.Error(), "is the orchestrator") {
		t.Errorf("refused: %v", err)
	}
	if _, ok := LoadParents().Parents["boss"]; ok {
		t.Error("nothing written")
	}
}

// A record from before the guard (or written by hand) is dropped by the
// next scan, and logged.
func TestScanDropsTheOrchestratorsParent(t *testing.T) {
	writeOrchRecord(t, `{"session_id":"boss-id","name":"boss"}`)
	callAs(t, Caller{}, false)
	oldLog := state.ActivityLogPath
	state.ActivityLogPath = filepath.Join(t.TempDir(), "activity.log")
	t.Cleanup(func() { state.ActivityLogPath = oldLog })
	WithParents(func(f *ParentsFile) bool {
		f.Parents["boss"] = ParentRec{Child: "boss", ChildID: "boss-id", Parent: "relaunch"}
		f.Parents["worker"] = ParentRec{Child: "worker", Parent: "boss"}
		return true
	})
	if _, err := RecordBriefParents([]transcript.Conversation{{SessionID: "boss-id", Title: "boss", IsCustomTitle: true}}); err != nil {
		t.Fatal(err)
	}
	f := LoadParents()
	if _, ok := f.Parents["boss"]; ok {
		t.Error("the scan drops the orchestrator's parent")
	}
	if _, ok := f.Parents["worker"]; !ok {
		t.Error("and keeps its children")
	}
	if log, _ := os.ReadFile(state.ActivityLogPath); !strings.Contains(string(log), "dropped the record putting the orchestrator boss under relaunch") {
		t.Errorf("logged: %s", log)
	}

	WithParents(func(f *ParentsFile) bool {
		f.Parents["boss"] = ParentRec{Child: "boss", Parent: "relaunch"}
		return true
	})
	if n := DropOrchestratorParents(); n != 1 {
		t.Errorf("ccs watch's tick drops it too: %d", n)
	}
}

// A brief naming a parent never puts the orchestrator under it.
func TestBriefNeverParentsTheOrchestrator(t *testing.T) {
	writeOrchRecord(t, `{"session_id":"boss-id","name":"boss"}`)
	callAs(t, Caller{}, false)
	convs := []transcript.Conversation{
		{SessionID: "relaunch-id", Title: "relaunch", IsCustomTitle: true},
		{SessionID: "boss-id", Title: "boss", IsCustomTitle: true, Messages: []transcript.Message{{Role: "user", Text: "Parent session: `relaunch`.\n\ncarry on"}}},
	}
	added, err := RecordBriefParents(convs)
	if err != nil || len(added) != 0 {
		t.Errorf("nothing added: %+v %v", added, err)
	}
}
