package sessions

// Who a name means, now that sessions are renamed. Records, lists and
// assignees keep the name a session had when they were written, most with
// its id beside it. The id decides whenever both ends have one: a rename
// keeps the id, and another session using the old name has a different one.
// The one honest change of id is /clear, which the transcripts show.

import (
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// RunningNames is each running session's name now, by session id: Claude
// Code's from their session files, Codex and agy ones as they go by.
// Sessions with no name are left out. Stubbed in tests.
var RunningNames = func() map[string]string {
	out := map[string]string{}
	add := func(id, name string) {
		if id != "" && name != "" {
			out[id] = name
		}
	}
	for _, p := range SessionFiles() {
		pid, err := strconv.Atoi(strings.TrimSuffix(filepath.Base(p), ".json"))
		if err != nil || pid <= 0 || !proc.PIDAlive(pid) {
			continue
		}
		var f SessionFile
		if data, err := os.ReadFile(p); err == nil && json.Unmarshal(data, &f) == nil {
			add(f.SessionID, f.cleaned().Name)
		}
	}
	for id := range LiveCodexSessions() {
		add(id, CodexName(id))
	}
	for id := range LiveAgySessions() {
		add(id, AgyName(id))
	}
	return out
}

// IDNamed is the id of the one running session called name, "" when none
// is or several are.
func IDNamed(running map[string]string, name string) string {
	id := ""
	for k, n := range running {
		if n == name {
			if id != "" {
				return ""
			}
			id = k
		}
	}
	return id
}

// lineageOf is session id's transcript.Lineage. Stubbed in tests.
var lineageOf = func(id string) transcript.Lineage {
	if path := transcript.TranscriptPath(id); path != "" {
		return transcript.LineageOf(path)
	}
	return transcript.Lineage{}
}

// identities answers who's who for one decision, reading the running
// sessions and any transcript it needs once.
type identities struct {
	parents ParentsFile
	running map[string]string
	past    map[string]transcript.Lineage
}

func newIdentities(p ParentsFile) *identities {
	return &identities{parents: p, past: map[string]transcript.Lineage{}}
}

func (x *identities) runningName(id string) (string, bool) {
	if x.running == nil {
		x.running = RunningNames()
	}
	n, ok := x.running[id]
	return n, ok
}

func (x *identities) lineage(id string) transcript.Lineage {
	l, ok := x.past[id]
	if !ok {
		l = lineageOf(id)
		x.past[id] = l
	}
	return l
}

// nameOf is what session id is called now, or was when it closed; "" when
// nothing says.
func (x *identities) nameOf(id string) string {
	if id == "" {
		return ""
	}
	if n, ok := x.runningName(id); ok {
		return n
	}
	return x.lineage(id).Name
}

// renamedFrom: session id is known to go by another name than this one.
func (x *identities) renamedFrom(id, name string) bool {
	n := x.nameOf(id)
	return n != "" && n != name
}

// same: a and b are one session. By id when both have one, else by name;
// two ids under one name are one session only across a /clear.
func (x *identities) same(a, b ListActor) bool {
	named := a.Name != "" && a.Name == b.Name
	if a.ID == "" || b.ID == "" || a.ID == b.ID {
		return named || a.ID != "" && a.ID == b.ID
	}
	return named && x.cleared(a.Name, a.ID, b.ID)
}

// cleared: of the sessions with ids a and b, the later began with a /clear
// and the earlier, no longer running, was called name to its end.
func (x *identities) cleared(name, a, b string) bool {
	was, now := x.lineage(a), x.lineage(b)
	if was.Began.IsZero() || now.Began.IsZero() {
		return false
	}
	if now.Began.Before(was.Began) {
		a, was, now = b, now, was
	}
	_, running := x.runningName(a)
	return now.Cleared && !running && was.Name == name
}

// recordOf is the latest record that is about who, under whatever name it
// was written.
func (x *identities) recordOf(who ListActor) (ParentRec, bool) {
	var best ParentRec
	var won claim
	found := false
	for key, r := range x.parents.Parents {
		if recordByID(key, r) && who.ID != "" && key != who.ID {
			continue // exactly that session's
		}
		if !x.same(ListActor{Name: cmp.Or(r.Child, key), ID: r.ChildID}, who) {
			continue
		}
		if c := (claim{at: r.At, key: key}); !found || c.beats(won) {
			best, won, found = r, c, true
		}
	}
	if found && who.ID != "" && x.parents.detachedSince(who.ID, best) {
		return ParentRec{}, false
	}
	return best, found
}

// above: a is among the parents above who in the records.
func (x *identities) above(a, who ListActor) bool {
	for range len(x.parents.Parents) + 1 {
		r, ok := x.recordOf(who)
		if !ok {
			return false
		}
		who = ListActor{Name: r.Parent, ID: r.ParentID}
		if x.same(who, a) {
			return true
		}
	}
	return false
}

// owns: the lists kept for owner (its name and, when known, its id) are
// a's own: a is that session, or has its name now and the session that
// kept them isn't known to have moved on to another.
func (x *identities) owns(a, owner ListActor) bool {
	return x.same(owner, a) || a.Name != "" && a.Name == owner.Name && !x.renamedFrom(owner.ID, owner.Name)
}

// mayChange: a may change owner's lists: owner itself, and every session
// above it in launch-parents.json. A list left by an earlier session of
// the name, one closed that began before the session the name's record is
// about, is open to those above that one too: nobody else is left to.
func (x *identities) mayChange(a, owner ListActor) bool {
	if x.owns(a, owner) || x.above(a, owner) {
		return true
	}
	r := x.parents.Parents[owner.Name]
	if owner.ID == "" || r.ChildID == "" || r.ChildID == owner.ID {
		return false
	}
	if _, running := x.runningName(owner.ID); running {
		return false
	}
	was, now := x.lineage(owner.ID).Began, x.lineage(r.ChildID).Began
	return !was.IsZero() && was.Before(now) && x.above(a, ListActor{Name: owner.Name, ID: r.ChildID})
}

// isAssignee: an item assigned to name is a's. Items keep the assignee's
// name alone, so the record under that name says whose it was.
func (x *identities) isAssignee(a ListActor, name string) bool {
	if name == "" {
		return false
	}
	return x.owns(a, ListActor{Name: name, ID: x.parents.Parents[name].ChildID})
}

// freeName moves the lists kept under name to the name the session that
// owns them goes by now, when that is another and has no lists yet, so the
// session with id using name now starts with its own. Whether it did.
func (x *identities) freeName(lf *ListsFile, name, id string) bool {
	s := lf.Sessions[name]
	if s == nil || id == "" || s.OwnerID == "" || s.OwnerID == id || !x.renamedFrom(s.OwnerID, name) {
		return false
	}
	now := x.nameOf(s.OwnerID)
	if lf.Sessions[now] != nil || !state.SessionName.MatchString(now) {
		return false
	}
	delete(lf.Sessions, name)
	lf.Sessions[now] = s
	return true
}
