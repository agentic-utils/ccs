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
// writes it back (extra), so from here on a field added later survives an
// older writer. And every save also writes each open item's blockers to
// list-blockers.json, which no older ccs reads or writes; LoadLists puts
// them back on an open item that has lost them, matched by owner (by name,
// else owner id), list, item id and created time. Only a ccs that knows
// blockers clears one, and it rewrites both files when it does.

// BlockersPath is list-blockers.json beside lists.json. Stubbed in tests.
var BlockersPath = func() string { return filepath.Join(filepath.Dir(ListsPath()), "list-blockers.json") }

// blockersFile is every open item's blockers, by owner (lists.json's key).
type blockersFile struct {
	Owners map[string]*blockersOwner `json:"owners"`
}

type blockersOwner struct {
	OwnerID string                             `json:"owner_id,omitempty"`
	Lists   map[string]map[string]blockersKept `json:"lists"` // list -> item id -> its blockers
}

type blockersKept struct {
	Created   time.Time `json:"created"`
	BlockedBy []Blocker `json:"blocked_by"`
}

// blockersOf is lf's open items' blockers as list-blockers.json keeps them.
func blockersOf(lf ListsFile) blockersFile {
	out := blockersFile{Owners: map[string]*blockersOwner{}}
	for owner, s := range lf.Sessions {
		for kind, l := range s.Lists {
			for _, it := range l.Items {
				if !it.Open() || len(it.BlockedBy) == 0 {
					continue
				}
				o := out.Owners[owner]
				if o == nil {
					o = &blockersOwner{OwnerID: s.OwnerID, Lists: map[string]map[string]blockersKept{}}
					out.Owners[owner] = o
				}
				if o.Lists[kind] == nil {
					o.Lists[kind] = map[string]blockersKept{}
				}
				o.Lists[kind][strconv.Itoa(it.ID)] = blockersKept{Created: it.Created, BlockedBy: it.BlockedBy}
			}
		}
	}
	return out
}

// saveBlockers writes lf's blockers to list-blockers.json, under the lists
// lock. If that fails the file is removed, so a stale copy can never put
// back a blocker that has since cleared.
func saveBlockers(lf ListsFile) {
	path := BlockersPath()
	if err := writeListsFile(path, blockersOf(lf)); err != nil {
		state.LogActivity("list blockers: not kept beside lists.json: %v", err)
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			state.LogActivity("list blockers: stale copy not removed: %v", err)
		}
	}
}

// restoreBlockers puts back the blockers an older ccs dropped: on each open
// item with none, those list-blockers.json keeps for the same owner, list,
// id and created time. Whether any came back.
func restoreBlockers(lf *ListsFile) bool {
	data, err := os.ReadFile(BlockersPath())
	if err != nil {
		return false
	}
	var kept blockersFile
	if json.Unmarshal(data, &kept) != nil || len(kept.Owners) == 0 {
		return false
	}
	restored := false
	for owner, s := range lf.Sessions {
		o := kept.Owners[owner]
		if o == nil && s.OwnerID != "" {
			for _, c := range kept.Owners {
				if c.OwnerID == s.OwnerID {
					o = c
					break
				}
			}
		}
		if o == nil {
			continue
		}
		for kind, l := range s.Lists {
			byID := o.Lists[kind]
			for i := range l.Items {
				it := &l.Items[i]
				if !it.Open() || len(it.BlockedBy) > 0 {
					continue
				}
				if k, ok := byID[strconv.Itoa(it.ID)]; ok && k.Created.Equal(it.Created) && len(k.BlockedBy) > 0 {
					it.BlockedBy = k.BlockedBy
					restored = true
				}
			}
		}
	}
	return restored
}

// itemFields is the JSON names Item's own fields use.
var itemFields = func() map[string]bool {
	m := map[string]bool{}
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

// UnmarshalJSON reads an item, keeping the fields this build doesn't know.
func (t *Item) UnmarshalJSON(data []byte) error {
	var a itemJSON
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
	*t = Item(a)
	t.extra = nil
	if len(all) > 0 {
		t.extra = all
	}
	return nil
}

// MarshalJSON writes an item with any fields it was read with that this
// build doesn't know.
func (t Item) MarshalJSON() ([]byte, error) {
	data, err := json.Marshal(itemJSON(t))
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
