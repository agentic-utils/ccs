package sessions

import (
	"cmp"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// A conversation can be branched into a new session, by the user or by
// Claude Code itself when a session is resumed. The branch has a new id and
// usually a new title, so no record names it, and it would lose its place in
// the tree. Its transcript says which session it was copied from
// (Conversation.ForkedFrom), so it is recorded under the same parent, once,
// as a record of its own (SourceBranch). Nothing else of the original's is
// taken over: its name, lists, claims and children stay with it, since it
// may still be running or be resumed beside the branch.

// SourceBranch is a ParentRec's Source when the session was branched from
// one with a parent and was put under the same one.
const SourceBranch = "branch"

// parentIndex is the records, and the loaded sessions by id.
type parentIndex struct {
	f    ParentsFile
	conv map[string]transcript.Conversation
}

func newParentIndex(convs []transcript.Conversation, f ParentsFile) parentIndex {
	x := parentIndex{f: f, conv: map[string]transcript.Conversation{}}
	for _, c := range convs {
		x.conv[c.SessionID] = c
	}
	return x
}

// nameOf is c's title when it can stand for it in the records, "" when it
// isn't a session name ("carry on (Branch)", made from a prompt, can be
// several sessions').
func nameOf(c transcript.Conversation) string {
	if state.SessionName.MatchString(c.Title) {
		return c.Title
	}
	return ""
}

// own is what is recorded for the session id itself: its record
// (RecordFor), or that it was detached since, by name or by id.
func (x parentIndex) own(id string) (rec ParentRec, found, detached bool) {
	name := nameOf(x.conv[id])
	rec, found = x.f.RecordFor(name, id)
	for _, key := range []string{name, id} {
		if t, ok := x.f.Detached[key]; ok && key != "" && (!found || !rec.At.After(t)) {
			return ParentRec{}, false, true
		}
	}
	return rec, found, false
}

// inherited is the record of the nearest session c was branched from that
// has one, following a branch of a branch; a detached one ends the walk
// with none and detached true, the orchestrator with none. seen ends a loop
// in what transcripts say.
func (x parentIndex) inherited(c transcript.Conversation) (rec ParentRec, found, detached bool) {
	seen := map[string]bool{c.SessionID: true}
	for id := c.ForkedFrom; id != "" && !seen[id]; id = x.conv[id].ForkedFrom {
		seen[id] = true
		if IsOrchestrator(x.conv[id].Title, id) {
			break // never under anyone, so nothing to inherit past it
		}
		if rec, found, detached = x.own(id); found || detached {
			return rec, found, detached
		}
	}
	return ParentRec{}, false, false
}

// above says whether c is rec's parent or anywhere above it, so recording
// rec's parent for c would make a loop.
func (x parentIndex) above(c transcript.Conversation, rec ParentRec) bool {
	name := nameOf(c)
	return rec.ParentID == c.SessionID || name != "" && rec.Parent == name || x.f.isAbove(name, c.SessionID, rec.Parent, rec.ParentID)
}

// inheritParents records each of convs that was branched from a session
// with a parent under that parent, when it has no record of its own and
// wasn't detached. Kept by id (recordByID) while its title isn't a session
// name or another record has it; once it's given a free one (/rename) the
// record moves to that name, so it holds through a /clear, or goes if that
// name was detached. Returns the records it added and whether f changed.
func inheritParents(convs []transcript.Conversation, f *ParentsFile) (added []ParentRec, changed bool) {
	x := newParentIndex(convs, *f)
	at := time.Now().UTC()
	for _, c := range convs {
		if c.ForkedFrom == "" || c.Kind != "" {
			continue
		}
		name := nameOf(c)
		if r, ok := f.Parents[c.SessionID]; ok && r.Source == SourceBranch && name != "" {
			if _, taken := f.Parents[name]; taken {
				continue // another session's, such as the original's: its own stays by id
			}
			delete(f.Parents, c.SessionID)
			changed = true
			if _, gone := f.Detached[name]; !gone {
				r.Child = name
				f.Parents[name] = r
			}
			continue
		}
		if _, found, detached := x.own(c.SessionID); found || detached {
			continue
		}
		from, ok, _ := x.inherited(c)
		if !ok || from.Parent == "" && from.ParentID == "" || x.above(c, from) {
			continue
		}
		r := ParentRec{Child: c.Title, ChildID: c.SessionID, Parent: from.Parent, ParentID: from.ParentID, ParentKind: from.ParentKind, At: at, Source: SourceBranch}
		if orchestratorChild(r) {
			continue
		}
		f.Parents[cmp.Or(name, c.SessionID)] = r
		added = append(added, r)
		changed = true
	}
	return added, changed
}

// RecordBranchParents is inheritParents on launch-parents.json, worked out
// under its lock so a launch or adoption written meanwhile wins; it doesn't
// touch the file when no session was branched. It returns the records it
// added. Each scan runs it, and ccs watch's session tick.
func RecordBranchParents(convs []transcript.Conversation) ([]ParentRec, error) {
	branched := false
	for _, c := range convs {
		branched = branched || c.ForkedFrom != ""
	}
	if !branched {
		return nil, nil
	}
	var added []ParentRec
	err := WithParents(func(f *ParentsFile) (changed bool) {
		added, changed = inheritParents(convs, f)
		return changed
	})
	if err != nil {
		return nil, err
	}
	for _, r := range added {
		state.LogActivity("branch parents: %s is under %s (the session it was branched from is)", cmp.Or(r.Child, r.ChildID), r.Parent)
	}
	return added, nil
}

// dropBranchRecord removes the record the session id was given as a branch,
// kept under its id or an old name, other than the one at key.
func (f *ParentsFile) dropBranchRecord(id, key string) {
	if id == "" {
		return
	}
	for k, r := range f.Parents {
		if k != key && r.ChildID == id && r.Source == SourceBranch {
			delete(f.Parents, k)
		}
	}
}
