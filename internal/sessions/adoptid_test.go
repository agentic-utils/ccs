package sessions

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/transcript"
)

const (
	copyA = "aaaaaaaa-1111-4111-8111-000000000001"
	copyB = "aaaaaaaa-2222-4222-8222-000000000002"
	kidID = "bbbbbbbb-3333-4333-8333-000000000003"
	hubID = "cccccccc-4444-4444-8444-000000000004"

	awkward = "tidy up (Copy)"
)

// adoptIDFixture has two closed sessions sharing a title that is no session
// name, a closed one called kid, and hub running (as this process).
func adoptIDFixture(t *testing.T) []transcript.Conversation {
	t.Helper()
	sessionsFixture(t)
	projects := t.TempDir()
	os.MkdirAll(filepath.Join(projects, "-w"), 0o700)
	old := transcript.GetProjectsDir
	transcript.GetProjectsDir = func() string { return projects }
	t.Cleanup(func() { transcript.GetProjectsDir = old })
	convs := []transcript.Conversation{}
	for i, c := range [][2]string{{copyA, awkward}, {copyB, awkward}, {kidID, "kid"}, {hubID, "hub"}} {
		body := fmt.Sprintf(`{"type":"user","sessionId":%[1]q,"cwd":"/w","timestamp":"2026-11-02T09:00:00Z","message":{"role":"user","content":"hi"}}
{"type":"custom-title","customTitle":%[2]q,"sessionId":%[1]q}
`, c[0], c[1])
		if err := os.WriteFile(filepath.Join(projects, "-w", c[0]+".jsonl"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		convs = append(convs, transcript.Conversation{SessionID: c[0], Title: c[1], IsCustomTitle: true, LastTimestamp: fmt.Sprintf("2026-11-02T0%d:00:00Z", i+1)})
	}
	runAs(t, hubID, "hub")
	callAs(t, Caller{ID: hubID, Name: "hub"}, true)
	return convs
}

// runAs gives this process a session file for session id called name.
func runAs(t *testing.T, id, name string) {
	t.Helper()
	body := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"name":%q}`, os.Getpid(), id, name)
	if err := os.WriteFile(filepath.Join(GetSessionsDir(), fmt.Sprintf("%d.json", os.Getpid())), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAdoptByIDKeepsSessionsWithOneTitleApart(t *testing.T) {
	convs := adoptIDFixture(t)
	other := Caller{ID: kidID, Name: "kid"}

	if msg, err := Adopt(copyA, ""); err != nil || !strings.Contains(msg, "is under hub now") || !strings.Contains(msg, awkward) {
		t.Fatalf("a whole id: %q %v", msg, err)
	}
	CallingSession = func() (Caller, bool) { return other, true } // callAs's cleanup puts it back
	if _, err := Adopt("aaaaaaaa-2222", ""); err != nil {
		t.Fatalf("a unique prefix: %v", err)
	}
	want := func(when, a, b string) {
		t.Helper()
		got := ResolveParents(convs, LoadParents())
		if got[copyA] != a || got[copyB] != b {
			t.Errorf("%s: %v", when, got)
		}
	}
	want("each its own parent", hubID, kidID)
	if got := ParentNamesLoaded(convs[:2], nil); got[copyA] != "hub" || got[copyB] != "kid" {
		t.Errorf("with only the children loaded: %v", got)
	}
	convs[0].Title = "tidier"
	want("after a /rename", hubID, kidID)
	convs[0].Title = awkward

	if msg, err := Adopt(copyB, "none"); err != nil || !strings.Contains(msg, "no parent now") {
		t.Errorf("detach by id: %q %v", msg, err)
	}
	want("only that one detached", hubID, "")
	if msg, err := Adopt(copyB, "none"); err != nil || !strings.Contains(msg, "had no parent") {
		t.Errorf("detached already: %q %v", msg, err)
	}
	if _, err := Adopt(copyB, "hub"); err != nil {
		t.Fatal(err)
	}
	want("adopted again after a detach", hubID, hubID)
}

func TestAdoptByIDRefusals(t *testing.T) {
	adoptIDFixture(t)
	for _, c := range []struct{ child, parent, want string }{
		{"aaaaaaaa", "", copyA + ", " + copyB},                          // ambiguous: both listed
		{"dddddddd-5555-4555-8555-000000000005", "", "no session with"}, // no such id
		{awkward, "", "session id"},                                     // says what to give instead
		{hubID, "", "its own parent"},
		{copyA, kidID, "no running session"}, // a parent must be running
	} {
		if _, err := Adopt(c.child, c.parent); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("Adopt(%q, %q): %v", c.child, c.parent, err)
		}
	}
	if len(LoadParents().Parents) != 0 {
		t.Errorf("nothing recorded: %v", LoadParents().Parents)
	}

	// hub is under copyA: adopting copyA under hub would loop.
	SetParents([]ParentRec{{Child: "hub", ChildID: hubID, Parent: awkward, ParentID: copyA}})
	if _, err := Adopt(copyA, ""); err == nil || !strings.Contains(err.Error(), "loop") {
		t.Errorf("a loop: %v", err)
	}
	if _, err := Adopt(copyB, ""); err != nil {
		t.Errorf("the other session of that title isn't above hub: %v", err)
	}

	old := IsOrchestrator
	t.Cleanup(func() { IsOrchestrator = old })
	IsOrchestrator = func(_, id string) bool { return id == kidID }
	if _, err := Adopt(kidID, ""); err == nil || !strings.Contains(err.Error(), "is the orchestrator") {
		t.Errorf("the orchestrator is never a child: %v", err)
	}
}

func TestAdoptParentByID(t *testing.T) {
	adoptIDFixture(t)
	runAs(t, hubID, awkward)
	if _, err := Adopt("kid", "cccccccc"); err != nil {
		t.Fatal(err)
	}
	if r := LoadParents().Parents["kid"]; r.ParentID != hubID || r.Parent != awkward {
		t.Errorf("kid's parent: %+v", r)
	}
}

// A running session with a good name of its own is recorded by name even
// when given by id, so its parent still follows it through a /clear.
func TestAdoptByIDUsesAGoodName(t *testing.T) {
	adoptIDFixture(t)
	CallingSession = func() (Caller, bool) { return Caller{ID: copyA, Name: "lead"}, true }
	if _, err := Adopt(hubID, ""); err != nil {
		t.Fatal(err)
	}
	if r, ok := LoadParents().Parents["hub"]; !ok || r.ChildID != hubID || r.Parent != "lead" {
		t.Errorf("recorded by name: %+v", LoadParents().Parents)
	}
}

// Names win over ids: a session whose name looks like the start of an id.
func TestAdoptNameThatLooksLikeAnID(t *testing.T) {
	adoptIDFixture(t)
	runAs(t, hubID, "aaaaaaaa")
	CallingSession = func() (Caller, bool) { return Caller{ID: kidID, Name: "kid"}, true }
	if _, err := Adopt("aaaaaaaa", ""); err != nil {
		t.Fatal(err)
	}
	if r := LoadParents().Parents["aaaaaaaa"]; r.ChildID != hubID {
		t.Errorf("the running session of that name: %+v", r)
	}
}

func TestRecordFor(t *testing.T) {
	at := func(m int) time.Time { return time.Date(2026, 11, 2, 9, m, 0, 0, time.UTC) }
	f := ParentsFile{Parents: map[string]ParentRec{
		"kid":  {Child: "kid", Parent: "old", At: at(1)},
		kidID:  {Child: "kid", ChildID: kidID, Parent: "new", At: at(2)},
		"was":  {Child: "was", ChildID: copyA, Parent: "lead", At: at(1)},
		"lead": {Child: "lead", Parent: "top", At: at(1)},
	}, Detached: map[string]time.Time{copyB: at(3)}}
	for _, c := range []struct{ name, id, want string }{
		{"kid", kidID, "new"}, // adopted by id since
		{"kid", "", "old"},
		{"kid", copyB, ""}, // detached by id: its name's record isn't its own
		{awkward, copyA, "lead"},
		{"nobody", hubID, ""},
	} {
		if r, _ := f.RecordFor(c.name, c.id); r.Parent != c.want {
			t.Errorf("RecordFor(%q, %q) = %q, want %q", c.name, c.id, r.Parent, c.want)
		}
	}
	if !f.isAbove("top", "", "now-called", copyA) {
		t.Error("top is two above a renamed session")
	}
}

// A close hands a session adopted by id to its parent, whichever way the
// close names it.
func TestHandoverOfASessionAdoptedByID(t *testing.T) {
	h := newHandoverFixture(t)
	os.Remove(ParentsPath())
	if err := (adoptee{id: h.id, name: "worker", byID: true}).setParent(Caller{ID: "id-lead", Name: "lead"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := LoadParents().Parents[h.id]; !ok {
		t.Fatalf("kept by id: %v", LoadParents().Parents)
	}
	for _, id := range []string{h.id, ""} {
		if p, err := parentOf("worker", id); err != nil || p.Name != "lead" {
			t.Errorf("parentOf(worker, %q): %+v %v", id, p, err)
		}
	}
	if _, err := parentOf("worker", "id-someone-else"); err == nil {
		t.Error("another session of that name has no parent")
	}
}
