package sessions

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// branchOf is briefConv for a session branched from the one with id from.
func branchOf(from, id, title string) transcript.Conversation {
	c := briefConv(id, title, "carry on")
	c.ForkedFrom = from
	return c
}

func recordBranches(t *testing.T, convs ...transcript.Conversation) []ParentRec {
	t.Helper()
	added, err := RecordBranchParents(convs)
	if err != nil {
		t.Fatal(err)
	}
	return added
}

func TestBranchGoesUnderTheOriginalsParent(t *testing.T) {
	freshParents(t)
	SetParents([]ParentRec{{Child: "worker", ChildID: "w-id", Parent: "lead", ParentID: "l-id"}})
	lead, worker := briefConv("l-id", "lead", "x"), briefConv("w-id", "worker", "x")
	branch := branchOf("w-id", "b-id", "carry on (Branch)")
	convs := []transcript.Conversation{lead, worker, branch}
	if added := recordBranches(t, convs...); len(added) != 1 {
		t.Fatalf("the branch only: %+v", added)
	}
	f := LoadParents()
	r := f.Parents["b-id"]
	if r.Child != "carry on (Branch)" || r.ChildID != "b-id" || r.Parent != "lead" || r.ParentID != "l-id" || r.Source != SourceBranch || r.Launched() {
		t.Errorf("recorded by id, as a branch: %+v", r)
	}
	if w := f.Parents["worker"]; w.ChildID != "w-id" || w.Source != "" {
		t.Errorf("the original's record is untouched: %+v", w)
	}
	got := ResolveParents(convs, f)
	if got["b-id"] != "l-id" || got["w-id"] != "l-id" {
		t.Errorf("both under lead: %v", got)
	}
	if n := ParentNamesLoaded([]transcript.Conversation{branch}, nil)["b-id"]; n != "lead" {
		t.Errorf("named with only the branch loaded: %q", n)
	}
	if again := recordBranches(t, convs...); len(again) != 0 {
		t.Errorf("recorded once: %+v", again)
	}
}

// Two branches whose prompts gave them one title keep a parent each.
func TestBranchesSharingATitle(t *testing.T) {
	freshParents(t)
	SetParents([]ParentRec{
		{Child: "one", ChildID: "1-id", Parent: "lead-a", ParentID: "a-id"},
		{Child: "two", ChildID: "2-id", Parent: "lead-b", ParentID: "b-id"},
	})
	convs := []transcript.Conversation{
		briefConv("a-id", "lead-a", "x"), briefConv("b-id", "lead-b", "x"),
		branchOf("1-id", "1b-id", "carry on (Branch)"), branchOf("2-id", "2b-id", "carry on (Branch)"),
	}
	recordBranches(t, convs...)
	if got := ResolveParents(convs, LoadParents()); got["1b-id"] != "a-id" || got["2b-id"] != "b-id" {
		t.Errorf("each under its own original's parent: %v", got)
	}
}

func TestBranchOfABranch(t *testing.T) {
	freshParents(t)
	SetParents([]ParentRec{{Child: "worker", ChildID: "w-id", Parent: "lead", ParentID: "l-id"}})
	first, second := branchOf("w-id", "b1-id", "go (Branch)"), branchOf("b1-id", "b2-id", "go (Branch 2)")
	if added := recordBranches(t, second, first); len(added) != 2 {
		t.Fatalf("both, whatever their order: %+v", added)
	}
	if r := LoadParents().Parents["b2-id"]; r.Parent != "lead" {
		t.Errorf("through the chain: %+v", r)
	}
	// Transcripts naming each other, and one naming itself, end the walk.
	if added := recordBranches(t, branchOf("y-id", "x-id", "x y"), branchOf("x-id", "y-id", "y x"), branchOf("z-id", "z-id", "z z")); len(added) != 0 {
		t.Errorf("no parent anywhere in the loop: %+v", added)
	}
}

// A record or a detach of the branch's own wins, before or after.
func TestBranchOwnRecordWins(t *testing.T) {
	freshParents(t)
	SetParents([]ParentRec{
		{Child: "worker", ChildID: "w-id", Parent: "lead", ParentID: "l-id"},
		{Child: "moved", ChildID: "m-id", Parent: "other", ParentID: "o-id"},
	})
	if added := recordBranches(t, branchOf("w-id", "m-id", "moved")); len(added) != 0 {
		t.Errorf("it has its own: %+v", added)
	}
	branch := branchOf("w-id", "b-id", "carry on (Branch)")
	recordBranches(t, branch)
	SetParents([]ParentRec{{Child: "fresh-name", ChildID: "b-id", Parent: "other", ParentID: "o-id"}})
	branch.Title = "fresh-name"
	recordBranches(t, branch)
	f := LoadParents()
	if _, ok := f.Parents["b-id"]; ok || f.Parents["fresh-name"].Parent != "other" {
		t.Errorf("the adoption replaced the inherited record: %+v", f.Parents)
	}
	if r, _ := f.RecordFor("fresh-name", "b-id"); r.Source == SourceBranch {
		t.Errorf("the adoption is what is looked up: %+v", r)
	}
	if _, err := Adopt("fresh-name", "none"); err != nil {
		t.Fatal(err)
	}
	if added := recordBranches(t, branch); len(added) != 0 {
		t.Errorf("detached stays detached: %+v", added)
	}
}

// Renamed, a branch's record is kept under its name like any other; a name
// detached meanwhile drops it.
func TestRenamedBranch(t *testing.T) {
	freshParents(t)
	SetParents([]ParentRec{{Child: "worker", ChildID: "w-id", Parent: "lead", ParentID: "l-id"}})
	a, b := branchOf("w-id", "a-id", "go on (Branch)"), branchOf("w-id", "b-id", "go on (Branch 2)")
	recordBranches(t, a, b)
	if _, err := Adopt("loose", "none"); err != nil {
		t.Fatal(err)
	}
	a.Title, b.Title = "worker-two", "loose"
	recordBranches(t, a, b)
	recordBranches(t, a, b)
	f := LoadParents()
	if r := f.Parents["worker-two"]; r.Child != "worker-two" || r.ChildID != "a-id" || r.Parent != "lead" || r.Source != SourceBranch {
		t.Errorf("moved to its name: %+v", r)
	}
	if len(f.Parents) != 2 {
		t.Errorf("no record left by id, none for the detached one: %+v", f.Parents)
	}
}

// A branch renamed to its original's name keeps a record of its own, by id,
// and the original keeps its record.
func TestBranchRenamedToTheOriginalsName(t *testing.T) {
	freshParents(t)
	SetParents([]ParentRec{{Child: "worker", ChildID: "w-id", Parent: "lead", ParentID: "l-id"}})
	branch := branchOf("w-id", "b-id", "go on (Branch)")
	recordBranches(t, branch)
	branch.Title = "worker"
	recordBranches(t, branch)
	f := LoadParents()
	if f.Parents["worker"].ChildID != "w-id" || f.Parents["b-id"].Parent != "lead" {
		t.Errorf("one record each: %+v", f.Parents)
	}
}

func TestBranchOfADetachedSession(t *testing.T) {
	freshParents(t)
	if _, err := Adopt("worker", "none"); err != nil {
		t.Fatal(err)
	}
	branch := branchOf("w-id", "b-id", "carry on (Branch)")
	branch.Messages[0].Text = handoff
	convs := []transcript.Conversation{briefConv("p-id", "istiod-upgrade", "x"), briefConv("w-id", "worker", handoff), branch}
	if added := recordBranches(t, convs...); len(added) != 0 {
		t.Errorf("nothing to inherit: %+v", added)
	}
	if added, _ := RecordBriefParents(convs); len(added) != 0 {
		t.Errorf("nor from the original's brief, copied: %+v", added)
	}
}

// Nobody goes under the orchestrator's parent, the orchestrator under
// anyone, or a branch under itself.
func TestBranchNeverLoops(t *testing.T) {
	freshParents(t)
	writeOrchRecord(t, `{"session_id":"boss-id","name":"boss"}`)
	SetParents([]ParentRec{
		{Child: "worker", ChildID: "w-id", Parent: "mid", ParentID: "m-id"},
		{Child: "mid", ChildID: "m-id", Parent: "go (Branch)", ParentID: "b-id"},
	})
	convs := []transcript.Conversation{
		branchOf("w-id", "b-id", "go (Branch)"),    // the original is below it
		branchOf("boss-id", "bb-id", "x (Branch)"), // the orchestrator has no parent
		branchOf("w-id", "boss-id", "boss"),        // and never gets one
	}
	if added := recordBranches(t, convs...); len(added) != 0 {
		t.Errorf("none of them: %+v", added)
	}
}

// Closing a running branch hands over to the parent it was given, though
// its title is no session name.
func TestBranchHandsOverToItsParent(t *testing.T) {
	h := newHandoverFixture(t)
	title := "carry on (Branch)"
	body := fmt.Sprintf(`{"pid":%d,"sessionId":"b-id","name":%q,"status":"idle","messagingSocketPath":"/tmp/none.sock"}`, h.pid, title)
	os.WriteFile(filepath.Join(GetSessionsDir(), fmt.Sprintf("%d.json", h.pid)), []byte(body), 0o600)
	if _, err := HandoverParentName(title); err == nil {
		t.Fatal("no parent yet")
	}
	recordBranches(t, branchOf(h.id, "b-id", title))
	if got, err := HandoverParentName(title); err != nil || got != "lead" {
		t.Errorf("handed over to lead: %q %v", got, err)
	}
}
