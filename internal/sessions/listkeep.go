package sessions

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// Keeping what an older ccs doesn't know. Every running session has its own
// ccs mcp, which keeps running the ccs it started with across updates, so a
// session started before a field existed rewrites lists.json without it on
// its next list change. Blockers (blocked_by) were lost that way: an older
// server's list_add dropped every item's blockers, so triage and the idle
// nudge counted blocked items as work to do again.
//
// Two guards. An Item keeps any JSON field this build doesn't know and
// writes it back (extra), so a field added later survives any writer from
// v0.250.1 on. And every save also writes each open item's blockers to
// list-blockers.json and every item's notes to list-notes.json, which no
// ccs from before that field reads or writes; LoadLists puts them back on an
// item that has lost them, matched by owner (by name, else owner id), list,
// item id and created time. Only a ccs that knows the field clears it, and
// it rewrites both files when it does. A file per field, since a ccs that
// knows one field and not the next rewrites the files it knows.

// BlockersPath is list-blockers.json beside lists.json, NotesPath
// list-notes.json. Stubbed through ListsPath in tests.
var (
	BlockersPath = func() string { return filepath.Join(filepath.Dir(ListsPath()), "list-blockers.json") }
	NotesPath    = func() string { return filepath.Join(filepath.Dir(ListsPath()), "list-notes.json") }
)

// keptFile is one field of the items that have it, by owner (lists.json's
// key).
type keptFile[V any] struct {
	Owners map[string]*keptOwner[V] `json:"owners"`
}

type keptOwner[V any] struct {
	OwnerID string                  `json:"owner_id,omitempty"`
	Lists   map[string]map[string]V `json:"lists"` // list -> item id -> its field
}

type blockersKept struct {
	Created   time.Time `json:"created"`
	BlockedBy []Blocker `json:"blocked_by"`
}

type notesKept struct {
	Created time.Time `json:"created"`
	Notes   string    `json:"notes"`
}

// saveBlockers writes lf's open items' blockers to list-blockers.json,
// under the lists lock.
func saveBlockers(lf ListsFile) {
	saveKept(lf, BlockersPath(), "blockers", func(it Item) (blockersKept, bool) {
		return blockersKept{Created: it.Created, BlockedBy: it.BlockedBy}, it.Open() && len(it.BlockedBy) > 0
	})
}

// saveNotes writes lf's items' notes to list-notes.json, under the lists
// lock.
func saveNotes(lf ListsFile) {
	saveKept(lf, NotesPath(), "notes", func(it Item) (notesKept, bool) {
		return notesKept{Created: it.Created, Notes: it.Notes}, it.Notes != ""
	})
}

// saveKept writes what pick gives of each item (false: nothing to keep) to
// path. If the write fails the file is removed, so a stale copy can never put
// back what has since been cleared; but one that was left alone because it
// couldn't be read stays (state.ErrNotReplaced): it may be the only copy of
// what an older ccs dropped.
func saveKept[V any](lf ListsFile, path, what string, pick func(Item) (V, bool)) {
	out := keptFile[V]{Owners: map[string]*keptOwner[V]{}}
	for owner, s := range lf.Sessions {
		for kind, l := range s.Lists {
			for _, it := range l.Items {
				v, ok := pick(it)
				if !ok {
					continue
				}
				o := out.Owners[owner]
				if o == nil {
					o = &keptOwner[V]{OwnerID: s.OwnerID, Lists: map[string]map[string]V{}}
					out.Owners[owner] = o
				}
				if o.Lists[kind] == nil {
					o.Lists[kind] = map[string]V{}
				}
				o.Lists[kind][strconv.Itoa(it.ID)] = v
			}
		}
	}
	if err := state.SaveRecord(path, out); err != nil {
		state.LogActivity("list %s: not kept beside lists.json: %v", what, err)
		if errors.Is(err, state.ErrNotReplaced) {
			return
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			state.LogActivity("list %s: stale copy not removed: %v", what, err)
		}
	}
}

// restoreBlockers puts back the blockers an older ccs dropped, on each open
// item with none.
func restoreBlockers(lf *ListsFile) {
	restoreKept(lf, BlockersPath(), func(it *Item, k blockersKept) {
		if !it.blockersKnown && it.Open() && len(it.BlockedBy) == 0 && k.Created.Equal(it.Created) {
			it.BlockedBy = k.BlockedBy
			it.blockersKnown = len(k.BlockedBy) > 0
			if len(it.BlockedBy) > 0 {
				it.InProgress = false
			}
		}
	})
}

// restoreNotes puts back the notes an older ccs dropped, on each item with
// none, closed ones too: one may be reopened.
func restoreNotes(lf *ListsFile) {
	restoreKept(lf, NotesPath(), func(it *Item, k notesKept) {
		if !it.notesKnown && it.Notes == "" && k.Created.Equal(it.Created) {
			it.Notes = k.Notes
			it.notesKnown = k.Notes != ""
		}
	})
}

// restoreKept calls put on each item path keeps something for, under the
// same owner (by name, else owner id), list and id.
func restoreKept[V any](lf *ListsFile, path string, put func(*Item, V)) {
	var kept keptFile[V]
	if state.ReadRecord(path, &kept) != nil {
		return
	}
	for owner, s := range lf.Sessions {
		o := kept.Owners[owner]
		if o == nil && s.OwnerID != "" {
			for key, c := range kept.Owners {
				if c == nil || c.OwnerID != s.OwnerID {
					continue
				}
				// A list still present under its own name is not a rename.
				if original := lf.Sessions[key]; original != nil && original.OwnerID == s.OwnerID {
					continue
				}
				if o != nil {
					o = nil
					break
				} // No unique former name.
				o = c
			}
		}
		if o == nil {
			continue
		}
		for kind, l := range s.Lists {
			byID := o.Lists[kind]
			for i := range l.Items {
				if k, ok := byID[strconv.Itoa(l.Items[i].ID)]; ok {
					put(&l.Items[i], k)
				}
			}
		}
	}
}

// itemFields is the JSON names Item's own fields use.
var itemFields = func() map[string]bool {
	m := map[string]bool{"progress_for": true, "notes_cleared": true, "blockers_cleared": true}
	t := reflect.TypeFor[itemJSON]()
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" {
			name = f.Name
		}
		if name != "-" {
			m[name] = true
		}
	}
	return m
}()

// itemJSON is Item without its JSON methods.
type itemJSON Item

// An older writer may copy fields it doesn't understand to a new
// assignment or a parent's handover item. Record which assignment
// actually started. The first release wrote only in_progress.
type savedItem struct {
	NotesCleared    bool `json:"notes_cleared,omitempty"`
	BlockersCleared bool `json:"blockers_cleared,omitempty"`
	itemJSON
	ProgressFor *progressAssignment `json:"progress_for,omitempty"`
}

type progressAssignment struct {
	Created  time.Time `json:"created"`
	Assignee string    `json:"assignee,omitempty"`
}

// UnmarshalJSON reads an item, keeping the fields this build doesn't know.
func (t *Item) UnmarshalJSON(data []byte) error {
	var a savedItem
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return err
	}
	for k := range all {
		if itemFields[k] {
			delete(all, k)
		}
	}
	*t = Item(a.itemJSON)
	t.notesKnown = a.NotesCleared || t.Notes != ""
	t.blockersKnown = a.BlockersCleared || len(t.BlockedBy) > 0
	// Pre-progress writers preserve unknown fields even when blocking or
	// closing a task. Don't restart it when the blocker expires.
	if p := a.ProgressFor; !t.Open() || len(t.BlockedBy) > 0 || p != nil && (p.Assignee != t.Assignee || !p.Created.Equal(t.Created)) {
		t.InProgress = false
	}
	t.extra = nil
	if len(all) > 0 {
		t.extra = all
	}
	return nil
}

// MarshalJSON writes an item with any fields it was read with that this
// build doesn't know.
func (t Item) MarshalJSON() ([]byte, error) {
	saved := savedItem{itemJSON: itemJSON(t),
		NotesCleared:    t.notesKnown && t.Notes == "",
		BlockersCleared: t.blockersKnown && len(t.BlockedBy) == 0,
	}
	if t.InProgress {
		saved.ProgressFor = &progressAssignment{Created: t.Created, Assignee: t.Assignee}
	}
	data, err := json.Marshal(saved)
	if err != nil || len(t.extra) == 0 {
		return data, err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, err
	}
	for k, v := range t.extra {
		if _, ok := all[k]; !ok {
			all[k] = v
		}
	}
	return json.Marshal(all)
}
