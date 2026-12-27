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

// identityFixture is fresh list files with these sessions running (name by
// id) and these transcripts.
func identityFixture(t *testing.T, running map[string]string, past map[string]transcript.Lineage, recs ...ParentRec) {
	t.Helper()
	listFiles(t)
	oldR, oldL := RunningNames, lineageOf
	RunningNames = func() map[string]string { return running }
	lineageOf = func(id string) transcript.Lineage { return past[id] }
	t.Cleanup(func() { RunningNames, lineageOf = oldR, oldL })
	if err := WithParents(func(f *ParentsFile) bool {
		for _, r := range recs {
			f.Parents[r.Child] = r
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
}

func mustAdd(t *testing.T, a ListActor, o ListOwner, text, assignee string) {
	t.Helper()
	if _, err := AddItem(a, o, text, "", assignee, listNow); err != nil {
		t.Fatalf("%s adding to %s: %v", a.Name, o.Name, err)
	}
}

func refused(t *testing.T, a ListActor, o ListOwner, why string) {
	t.Helper()
	if _, err := AddItem(a, o, "nope", "", "", listNow); err == nil || !strings.Contains(err.Error(), "may not change") {
		t.Errorf("%s: %s (%s) changed %s's list: %v", why, a.Name, a.ID, o.Name, err)
	}
}

var (
	topRec    = ParentRec{Child: "mid", ChildID: "id-mid", Parent: "top", ParentID: "id-top"}
	midRec    = ParentRec{Child: "kid", ChildID: "id-kid", Parent: "mid", ParentID: "id-mid"}
	stranger2 = ListActor{Name: "stranger", ID: "id-x"}
)

func TestListRightsAfterRenames(t *testing.T) {
	for _, c := range []struct {
		name          string
		top, mid, kid string // their names now
	}{
		{"child", "top", "mid", "kid-new"},
		{"parent", "top-new", "mid", "kid"},
		{"middle", "top", "mid-new", "kid"},
		{"all", "top-new", "mid-new", "kid-new"},
	} {
		t.Run(c.name, func(t *testing.T) {
			identityFixture(t, map[string]string{"id-top": c.top, "id-mid": c.mid, "id-kid": c.kid}, nil, topRec, midRec)
			own := ListOwner{Name: c.kid, ID: "id-kid"}
			for _, a := range []ListActor{{c.kid, "id-kid"}, {c.mid, "id-mid"}, {c.top, "id-top"}} {
				mustAdd(t, a, own, "from "+a.Name, "")
			}
			refused(t, stranger2, own, "not above it")
			refused(t, ListActor{c.kid, "id-kid"}, ListOwner{Name: c.mid, ID: "id-mid"}, "a child")
		})
	}
}

// Another session that takes a renamed one's old name gains nothing over
// it, and nobody gains anything over that session.
func TestListRightsOldNameReused(t *testing.T) {
	identityFixture(t, map[string]string{"id-top": "top", "id-mid": "mid", "id-kid": "kid-new", "id-other": "kid", "id-mid2": "mid-too"}, nil, topRec, midRec)
	kid, other := ListActor{"kid-new", "id-kid"}, ListActor{"kid", "id-other"}
	mustAdd(t, ListActor{"kid", "id-kid"}, ListOwner{Name: "kid", ID: "id-kid"}, "written before the rename", "")

	mustAdd(t, other, ListOwner{Name: "kid", ID: "id-other"}, "its own", "") // the old list moves out of its way
	if f := LoadLists(); f.OpenFor("kid", "", "todos") != 1 || f.OpenFor("kid-new", "", "todos") != 1 {
		t.Fatalf("each has its own list: %+v", f.Sessions)
	}
	refused(t, ListActor{"mid", "id-mid"}, ListOwner{Name: "kid", ID: "id-other"}, "the old holder's parent")
	refused(t, kid, ListOwner{Name: "kid", ID: "id-other"}, "the old holder")
	refused(t, other, ListOwner{Name: "kid-new", ID: "id-kid"}, "the new holder")
	mustAdd(t, ListActor{"mid", "id-mid"}, ListOwner{Name: "kid-new", ID: "id-kid"}, "from its parent", "")
	refused(t, ListActor{"mid", "id-mid2"}, ListOwner{Name: "kid-new", ID: "id-kid"}, "a session with its parent's name")
}

// Two ids under one name are one session across a /clear only.
func TestListRightsAcrossClear(t *testing.T) {
	began := func(h int) time.Time { return listNow.Add(time.Duration(h) * time.Hour) }
	past := map[string]transcript.Lineage{
		"id-kid":    {Name: "kid", Began: began(-5)},
		"id-clear":  {Name: "kid", Began: began(-3), Cleared: true},
		"id-kid2":   {Name: "kid", Began: began(-2)},
		"id-mid-cl": {Name: "mid", Began: began(-1), Cleared: true},
		"id-mid":    {Name: "mid", Began: began(-6)},
	}
	identityFixture(t, map[string]string{"id-clear": "kid", "id-mid-cl": "mid"}, past, topRec, midRec)
	mid := ListActor{"mid", "id-mid-cl"}
	mustAdd(t, ListActor{"kid", "id-clear"}, ListOwner{Name: "kid", ID: "id-clear"}, "own", "")
	mustAdd(t, mid, ListOwner{Name: "kid", ID: "id-clear"}, "both cleared since the launch", "")
	WithLists(func(lf *ListsFile) bool { lf.Sessions["kid"].OwnerID = "id-kid2"; return true })
	refused(t, mid, ListOwner{Name: "kid"}, "a new session of the name, no /clear")
}

// A list left under the old name by an earlier session: those above the
// name's session may still change it, the renamed session may not.
func TestListLeftByEarlierSession(t *testing.T) {
	past := map[string]transcript.Lineage{
		"id-first": {Name: "kid", Began: listNow.Add(-9 * time.Hour)},
		"id-kid":   {Name: "kid-new", Began: listNow.Add(-5 * time.Hour)},
	}
	identityFixture(t, map[string]string{"id-mid": "mid", "id-kid": "kid-new"}, past, topRec, midRec)
	mustAdd(t, ListActor{"kid", "id-first"}, ListOwner{Name: "kid", ID: "id-first"}, "left behind", "")
	mustAdd(t, ListActor{"mid", "id-mid"}, ListOwner{Name: "kid"}, "tidied by the parent", "")
	refused(t, ListActor{"kid-new", "id-kid"}, ListOwner{Name: "kid"}, "another session's list")
	mustAdd(t, ListActor{"kid-new", "id-kid"}, ListOwner{Name: "kid-new", ID: "id-kid"}, "own", "")
	if f := LoadLists(); f.OpenFor("kid", "", "todos") != 2 || f.OpenFor("kid-new", "", "todos") != 1 {
		t.Errorf("lists kept apart: %+v", f.Sessions)
	}
}

// A renamed session changes the list still under its old name, one only
// its parent has written to included; its old name then leads to it.
func TestRenamedSessionKeepsItsList(t *testing.T) {
	running := map[string]string{"id-mid": "mid", "id-kid": "kid"}
	identityFixture(t, running, nil, topRec, midRec)
	mid, kid := ListActor{"mid", "id-mid"}, ListActor{"kid-new", "id-kid"}
	mustAdd(t, mid, ListOwner{Name: "kid"}, "do this", "")
	running["id-kid"] = "kid-new"
	if _, err := TickItem(kid, ListOwner{Name: "kid"}, 1, false, listNow); err != nil {
		t.Errorf("by the old name: %v", err)
	}
	mustAdd(t, kid, ListOwner{Name: "kid-new", ID: "id-kid"}, "and this", "")
	mustAdd(t, mid, ListOwner{Name: "kid"}, "asked by the old name", "")
	if f := LoadLists(); f.Sessions["kid"] != nil || f.OpenFor("kid-new", "", "todos") != 2 {
		t.Errorf("one list, under the new name: %+v", f.Sessions)
	}
}

func TestAssigneeAfterRename(t *testing.T) {
	identityFixture(t, map[string]string{"id-mid": "mid", "id-kid": "kid-new", "id-other": "kid"}, nil, topRec, midRec)
	own := ListOwner{Name: "mid", ID: "id-mid"}
	mustAdd(t, ListActor{"mid", "id-mid"}, own, "yours", "kid")
	if _, err := TickItem(ListActor{"kid", "id-other"}, own, 1, false, listNow); err == nil {
		t.Error("another session with the assignee's old name ticked its item")
	}
	if _, err := TickItem(ListActor{"kid-new", "id-kid"}, own, 1, false, listNow); err != nil {
		t.Errorf("the renamed assignee ticks its item: %v", err)
	}
}

func TestDescendantsAfterRenames(t *testing.T) {
	rec := func(child, id, parent, pid string, h int) ParentRec {
		return ParentRec{Child: child, ChildID: id, Parent: parent, ParentID: pid, At: listNow.Add(time.Duration(h) * time.Hour)}
	}
	f := ParentsFile{Parents: map[string]ParentRec{}}
	for _, r := range []ParentRec{
		rec("mid", "id-mid", "top", "id-top", 0),
		rec("kid", "id-kid", "mid", "id-mid", 1),
		rec("early", "", "mid", "", 1),
		rec("twice", "id-two", "elsewhere", "id-e", 1),
		rec("twice-new", "id-two", "top", "id-top", 2), // adopted after its rename
		rec("closed", "id-c", "top", "id-top", 1),
	} {
		f.Parents[r.Child] = r
	}
	running := map[string]string{"id-mid": "mid-new", "id-kid": "kid-new", "id-two": "twice-new", "id-y": "mid"}
	show := func(ds []Descendant) string {
		var out []string
		for _, d := range ds {
			out = append(out, fmt.Sprintf("%s<%s:%v", d.Name, d.Parent, d.Running))
		}
		return strings.Join(out, " ")
	}
	if got, want := show(f.Descendants("top-new", "id-top", running)), "closed<top-new:false mid-new<top-new:true twice-new<top-new:true early<mid-new:false kid-new<mid-new:true"; got != want {
		t.Errorf("tree:\n got %s\nwant %s", got, want)
	}
	if got := show(f.Descendants("mid", "id-y", running)); strings.Contains(got, "kid") {
		t.Errorf("a session using the old name has none of its children: %s", got)
	}
	if got := f.Descendants("elsewhere", "id-e", running); len(got) != 0 {
		t.Errorf("the older record of one adopted since: %+v", got)
	}
}

// A record's parent goes by the name its session has now, followed through
// a /clear before the rename; one only using the old name is another.
func TestParentNow(t *testing.T) {
	rec := func(child, parent, pid string, h int) ParentRec {
		return ParentRec{Child: child, ChildID: "id-" + child, Parent: parent, ParentID: pid, At: listNow.Add(time.Duration(h) * time.Hour)}
	}
	f := ParentsFile{Parents: map[string]ParentRec{}}
	for _, r := range []ParentRec{
		rec("a", "hub", "id-h0", 0), // before the hub's /clear
		rec("b", "hub", "id-h1", 1),
		rec("c", "hub-new", "id-h1", 2),
		rec("d", "hub", "id-other", 3), // another session, using the old name
		rec("e", "gone", "id-g", 0),
	} {
		f.Parents[r.Child] = r
	}
	running := map[string]string{"id-h1": "hub-new", "id-other": "hub", "id-x": "gone-too"}
	parent := f.ParentNow(running)
	for child, want := range map[string]string{"a": "hub-new id-h1", "b": "hub-new id-h1", "c": "hub-new id-h1", "d": "hub id-other", "e": "gone id-g"} {
		name, id := parent(f.Parents[child])
		if got := name + " " + id; got != want {
			t.Errorf("%s is under %s, want %s", child, got, want)
		}
	}
	nodes, parentOf, top := OrgTree(f.Current(running), "id-h1", "hub", ParentRec.Launched)
	if top != "hub-new" || len(nodes["hub-new"].Kids) != 3 || nodes["hub-new"].ID != "id-h1" || parentOf["d"] != "hub" {
		t.Errorf("one node for the renamed one: top %q, %+v, %v", top, nodes["hub-new"], parentOf)
	}
}

// session_triage and the session events name a renamed parent as it is now,
// whether or not another session uses its old name.
func TestParentNamesAfterARename(t *testing.T) {
	identityFixture(t, nil, nil, topRec, midRec)
	convs := []transcript.Conversation{{SessionID: "id-kid", Title: "kid"}, {SessionID: "id-x", Title: "mid"}}
	running := map[string]string{"id-kid": "kid", "id-mid": "mid-new", "id-x": "mid"}
	if got := ParentNamesLoaded(convs, running); got["id-kid"] != "mid-new" || got["id-x"] != "" {
		t.Errorf("kid is under mid-new, and the one using mid's old name under nobody: %v", got)
	}
}

// A session that takes a renamed one's old name gets none of its standing:
// not its parent, nor its children, todos or place above others.
func TestOldNameReusedGainsNothing(t *testing.T) {
	running := map[string]string{"id-top": "top", "id-mid": "mid-new", "id-kid": "kid", "id-x": "mid"}
	identityFixture(t, running, nil, topRec, midRec)
	old := childRunning
	t.Cleanup(func() { childRunning = old })
	childRunning = func() func(name, id string) string {
		return func(name, id string) string {
			if running[id] != "" {
				return "idle"
			}
			return ""
		}
	}
	mustAdd(t, ListActor{"mid", "id-mid"}, ListOwner{Name: "mid", ID: "id-mid"}, "the renamed one's", "")

	if r, ok := recordOf("mid", "id-x"); ok {
		t.Errorf("its record: %+v", r)
	}
	if r, _ := recordOf("mid-new", "id-mid"); r.Parent != "top" {
		t.Errorf("the renamed one keeps its record: %+v", r)
	}
	if IsAncestor("mid", "id-x", "kid", "id-kid") {
		t.Error("it is above the renamed one's child")
	}
	if !IsAncestor("mid-new", "id-mid", "kid", "id-kid") || !IsAncestor("top", "id-top", "kid", "id-kid") {
		t.Error("the renamed one and its parent are above kid")
	}
	if open := openTodos("mid", "id-x"); len(open) != 0 {
		t.Errorf("its close is held by another's todos: %+v", open)
	}
	if moved, err := MoveOpenTodos("mid", "id-x", HandoverParent{Name: "top", ID: "id-top"}); err != nil || len(moved) != 0 {
		t.Errorf("moved another's todos: %+v %v", moved, err)
	}
	lead := HandoverParent{Name: "elsewhere", ID: "id-e"}
	if moved, _, _ := moveChildren("mid", "id-x", lead, "", "handover", true); len(moved) != 0 {
		t.Errorf("moved another's children: %+v", moved)
	}
	if open := openTodos("mid-new", "id-mid"); len(open) != 1 {
		t.Errorf("the renamed one's own todos hold its close: %+v", open)
	}
	if moved, _, _ := moveChildren("mid-new", "id-mid", lead, "", "handover", true); len(moved) != 1 || LoadParents().Parents["kid"].Parent != "elsewhere" {
		t.Errorf("the renamed one's children move: %+v", moved)
	}
}

// A new record under a name its old session has left leaves that one its own.
func TestNewRecordKeepsTheRenamedOnes(t *testing.T) {
	identityFixture(t, nil, nil, midRec)
	dir := t.TempDir()
	old := GetSessionsDir
	t.Cleanup(func() { GetSessionsDir = old })
	GetSessionsDir = func() string { return dir }
	pid := os.Getpid()
	os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.json", pid)), []byte(fmt.Sprintf(`{"pid":%d,"sessionId":"id-kid","name":"kid-new"}`, pid)), 0o600)
	if err := SetParents([]ParentRec{{Child: "kid", ChildID: "id-second", Parent: "other", ParentID: "id-o"}}); err != nil {
		t.Fatal(err)
	}
	f := LoadParents()
	if r := f.Parents["kid"]; r.ChildID != "id-second" || r.Parent != "other" {
		t.Errorf("the new one's: %+v", r)
	}
	if r := f.Parents["kid-new"]; r.ChildID != "id-kid" || r.Parent != "mid" {
		t.Errorf("the renamed one's, under its name now: %+v", r)
	}
}

// Lists under both a session's old and new names show under it in the tree,
// each with its own ids, and a blocker goes by the name it was written with.
func TestTreeShowsListsUnderBothNames(t *testing.T) {
	running := map[string]string{"id-mid": "mid", "id-kid": "kid-new"}
	identityFixture(t, running, nil, topRec, midRec)
	todo := func(id int, text string, by ...Blocker) *List {
		return &List{Next: id + 1, Items: []Item{{ID: id, Text: text, Created: listNow, BlockedBy: by}}}
	}
	if err := WithLists(func(lf *ListsFile) bool {
		lf.Sessions["kid"] = &SessionLists{OwnerID: "id-kid", Lists: map[string]*List{DefaultList: todo(1, "written before")}}
		lf.Sessions["kid-new"] = &SessionLists{OwnerID: "id-kid", Lists: map[string]*List{DefaultList: todo(1, "written since")}}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	groups := LoadLists().TreeOpen(LoadParents(), "mid", "id-mid", DefaultList, running)
	if len(groups) != 2 || groups[0].Name != "kid-new" || groups[0].KeptAs != "" || groups[0].Items[0].Text != "written since" ||
		groups[1].Name != "kid-new" || groups[1].KeptAs != "kid" || groups[1].Items[0].Text != "written before" || groups[1].Items[0].ID != 1 {
		t.Fatalf("both, ids unchanged: %+v", groups)
	}
	if open := openTodos("kid-new", "id-kid"); len(open) != 2 {
		t.Errorf("both hold its close: %+v", open)
	}
	lf := LoadLists()
	for name, want := range map[string]string{"kid": "written before", "kid-new": "written since"} {
		if it := lf.blockerList("mid", DefaultList, Blocker{ID: 1, Session: name, SessionID: "id-kid"}).item(1); it.Text != want {
			t.Errorf("%s#1 is %q, want %q", name, it.Text, want)
		}
	}
}

func TestListsOwnedByDistinguishesRenamesFromRestarts(t *testing.T) {
	lf := ListsFile{Sessions: map[string]*SessionLists{"worker": {OwnerID: "old"}}}
	for _, tc := range []struct {
		name, current, last string
		ok                  bool
	}{
		{"renamed", "worker-new", "", false}, {"old still running", "worker", "", false}, {"previous rename", "", "worker-new", false}, {"same name restart", "", "worker", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			names := map[string]string{"new": "worker"}
			if tc.current != "" {
				names["old"] = tc.current
			}
			identityFixture(t, names, map[string]transcript.Lineage{"old": {Name: tc.last}})
			got := lf.OwnedBy("worker", "new", names)
			if (len(got) > 0) != tc.ok {
				t.Fatalf("lists visible to new holder: %v", got)
			}
			if original := lf.OwnedBy("worker-new", "old", names); len(original) != 1 || original[0].Key != "worker" {
				t.Fatalf("missing original %v", original)
			}
		})
	}
}
