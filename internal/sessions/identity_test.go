package sessions

import (
	"fmt"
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
