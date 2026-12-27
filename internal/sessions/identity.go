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
	"slices"
	"strconv"
	"strings"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// RunningNames is each running session's name now, by session id: Claude
// Code's from their session files, Codex and agy ones as they go by.
// Keep even unnamed ids. A live id rules out a restart under another id.
// Stubbed in tests.
var RunningNames = func() map[string]string {
	out := claudeNames()
	add := func(id, name string) {
		if id != "" {
			out[id] = name
		}
	}
	var codex transcript.CodexLookup
	for id := range LiveCodexSessions() {
		add(id, codex.Name(id))
	}
	for id := range LiveAgySessions() {
		add(id, AgyName(id))
	}
	return out
}

// claudeNames is RunningNames for Claude Code sessions alone: their session
// files and a check that each pid is alive, never a process listing, so a
// hook may ask.
func claudeNames() map[string]string {
	out := map[string]string{}
	for _, p := range SessionFiles() {
		pid, err := strconv.Atoi(strings.TrimSuffix(filepath.Base(p), ".json"))
		if err != nil || pid <= 0 || !proc.PIDAlive(pid) {
			continue
		}
		var f SessionFile
		if data, err := os.ReadFile(p); err == nil && json.Unmarshal(data, &f) == nil {
			if n := f.cleaned().Name; f.SessionID != "" {
				out[f.SessionID] = n
			}
		}
	}
	return out
}

// LiveNames is RunningNames from a scan the caller already has.
func LiveNames(live map[string]LiveSession) map[string]string {
	var codex transcript.CodexLookup
	out := map[string]string{}
	for id, s := range live {
		switch {
		case id == "":
			continue
		case s.Codex:
			out[id] = codex.Name(id)
		default:
			out[id] = liveName(id, s)
		}
	}
	return out
}

// ParentNow says who a record's parent is now, by name and id: the running
// session with its id, under the name it has now. One closed is followed to
// the session recorded under its name after it (a /clear, or the name used
// again once it had closed), so a parent cleared and then renamed is still
// one session; else it keeps the last name recorded for it. It reads only
// the records and running (the running sessions' names by id), so ccs
// watch and the hooks may ask.
func (f ParentsFile) ParentNow(running map[string]string) func(ParentRec) (name, id string) {
	last := map[string]ParentRec{}      // the latest record naming each parent id
	holders := map[string][]ParentRec{} // each name's parents, a first record an id
	for _, r := range f.Parents {
		if r.Parent == "" || r.ParentID == "" {
			continue
		}
		if l, ok := last[r.ParentID]; !ok || r.At.After(l.At) || r.At.Equal(l.At) && r.Parent > l.Parent {
			last[r.ParentID] = r
		}
		hs := holders[r.Parent]
		if i := slices.IndexFunc(hs, func(h ParentRec) bool { return h.ParentID == r.ParentID }); i < 0 {
			holders[r.Parent] = append(hs, r)
		} else if r.At.Before(hs[i].At) {
			hs[i] = r
		}
	}
	for _, hs := range holders {
		slices.SortFunc(hs, func(a, b ParentRec) int {
			return cmp.Or(a.At.Compare(b.At), strings.Compare(a.ParentID, b.ParentID))
		})
	}
	return func(r ParentRec) (string, string) {
		name, id := r.Parent, r.ParentID
		if id == "" {
			return name, ""
		}
		for range len(last) + 1 {
			if n := running[id]; n != "" {
				return n, id
			}
			name = cmp.Or(last[id].Parent, name)
			hs := holders[name]
			i := slices.IndexFunc(hs, func(h ParentRec) bool { return h.ParentID == id })
			if i < 0 || i+1 == len(hs) || !hs[i+1].At.After(hs[i].At) {
				break
			}
			id = hs[i+1].ParentID
		}
		return name, id
	}
}

// Current is f as it reads now: each record's parent as ParentNow says, each
// running child under the name it has now, and one record a session. For
// counting and drawing the tree by name; never saved.
func (f ParentsFile) Current(running map[string]string) ParentsFile {
	parent := f.ParentNow(running)
	out := ParentsFile{Parents: map[string]ParentRec{}, Detached: f.Detached}
	add := func(key string, r ParentRec) {
		if r.Parent != "" {
			r.Parent, r.ParentID = parent(r)
		}
		out.Parents[key] = r
	}
	for _, t := range f.currentRecs(running) {
		add(t.key, t.ParentRec)
	}
	for key, r := range f.Parents {
		if r.Child == "" && running[r.ChildID] == "" { // named by its key alone
			add(key, r)
		}
	}
	return out
}

// StillIs: a session a now is the one recorded as was (identities.stillIs),
// given the running sessions' names by id.
func StillIs(running map[string]string, a, was ListActor) bool {
	x := newIdentities(ParentsFile{})
	x.running = running
	return x.stillIs(a, was)
}

// keepRenamed moves the record under key, about to be written for childID,
// to the name its own session runs under now when that is another: a new
// session using an old name mustn't cost the renamed one its parent.
func (f *ParentsFile) keepRenamed(key, childID string) {
	old, ok := f.Parents[key]
	if !ok || old.ChildID == "" || old.ChildID == childID || recordByID(key, old) {
		return
	}
	now := claudeNames()[old.ChildID]
	if now == "" || now == key {
		return
	}
	if _, taken := f.Parents[now]; taken {
		return
	}
	old.Child = now
	f.Parents[now] = old
}

// IDNamed is the id of the one running session called name, "" when none
// is or several are.
func IDNamed(running map[string]string, name string) string {
	if name == "" {
		return ""
	}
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

// stillIs: a is the session recorded as was. By id when both have one; two
// ids under one name are one session (a /clear, or a session started again
// under its name) unless was still runs, or is known to have gone on to
// another name: then a only uses its old one.
func (x *identities) stillIs(a, was ListActor) bool {
	if a.ID != "" && a.ID == was.ID {
		return true
	}
	if a.Name == "" || a.Name != was.Name {
		return false
	}
	if was.ID == "" {
		return true
	}
	if n, running := x.runningName(was.ID); running {
		return a.ID == "" && n == was.Name
	}
	return !x.renamedFrom(was.ID, was.Name)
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
