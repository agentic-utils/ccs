package sessions

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Each session can keep named lists in ccs (todos, ideas, risks, ...): an
// orchestrator's plan and loose ends where neither /clear nor a restart
// loses them. They live in lists.json beside the marks, by session name.

// Item is one entry on a list.
type Item struct {
	ID int `json:"id"` // unique within its list, never reused while the list exists
	// Text is its title: one plain sentence a person can read without having
	// followed the work, at most itemTitleMax runes when set (one written
	// before that limit, or marked "(from <name>)" by a move, may be longer).
	Text string `json:"text"`
	// Notes is the session's working detail behind the title (ids, commits,
	// steps, thread links), several lines if need be. list_items gives it
	// back in full; ccs draws it only under the highlighted item in ^O.
	Notes    string    `json:"notes,omitempty"`
	Link     string    `json:"link,omitempty"`     // a PR or ticket address
	Assignee string    `json:"assignee,omitempty"` // a child session's name
	Created  time.Time `json:"created"`
	Done     time.Time `json:"done,omitzero"` // zero while open
	// DoneBy is who ticked it: a session's name (its id when it had none),
	// or "" (open, or ticked before ccs kept it); "@user" on items ticked in
	// ccs's own popup before lists became view-only there. Its assignee may
	// reopen it only when someone else ticked it.
	DoneBy string `json:"done_by,omitempty"`
	// Cancelled: it was closed without being done (no longer needed, or
	// superseded); Done and DoneBy then say when and by whom, so it's kept
	// and swept as a done item is, and an older ccs, which keeps this field
	// without knowing it (listkeep.go), still reads it as closed.
	// CancelReason is the optional why ("superseded by #592").
	Cancelled    bool   `json:"cancelled,omitempty"`
	CancelReason string `json:"cancel_reason,omitempty"`
	// InProgress is set when a session explicitly starts work. A named
	// assignee can have several items waiting their turn.
	InProgress bool `json:"in_progress,omitempty"`
	// BlockedBy is what it waits on (blockers.go): it doesn't count as work
	// to do now while any holds.
	BlockedBy []Blocker `json:"blocked_by,omitempty"`
	// A field seen on load can be deliberately cleared. An absent field
	// may instead be waiting for an unreadable companion file.
	notesKnown, blockersKnown bool
	// extra is the fields it was read with that this build doesn't know,
	// written back as they were (listkeep.go).
	extra map[string]json.RawMessage
}

// Open: neither ticked done nor cancelled yet.
func (t Item) Open() bool { return t.Done.IsZero() }

// Working reports work explicitly underway. Older writers preserve unknown
// fields, so closed or blocked items may still carry an old marker.
func (t Item) Working(now time.Time) bool { return t.InProgress && t.Open() && !t.Blocked(now) }

// setProgress applies the marker to a proposed change, before it is saved.
func (t *Item) setProgress(start *bool, now time.Time) error {
	if start != nil && *start {
		if !t.Open() {
			return fmt.Errorf("#%d is closed: reopen it before starting work", t.ID)
		}
		if t.Blocked(now) {
			return fmt.Errorf("#%d is blocked: clear its blockers before starting work", t.ID)
		}
	}
	if start != nil {
		t.InProgress = *start
	} else {
		t.InProgress = t.Working(now)
	}
	return nil
}

// IsCancelled: closed by list_cancel, not done. An open item is never
// cancelled, whatever an older ccs's reopen left in the field.
func (t Item) IsCancelled() bool { return !t.Open() && t.Cancelled }

// IsDone: ticked done, not cancelled.
func (t Item) IsDone() bool { return !t.Open() && !t.Cancelled }

// OpenBox and DoneBox mark an open and a done item wherever ccs draws a list
// (the preview, ^O, the MCP tools' text). Both are East Asian neutral, one
// cell in go-runewidth and lipgloss, and not emoji (☑ U+2611 is, so it isn't
// used). Coding fonts such as 0xProto lack them, so macOS draws them from
// Apple Symbols: about 0.9 cells of ink that ends a fraction past its cell,
// so each is always followed by a space, never by text. ▢ (U+25A2, from
// Hiragino Sans at 1.6 cells) overlapped what followed it; ⎕ (U+2395) read as
// an empty rectangle.
const (
	OpenBox = "☐"
	DoneBox = "☒"
	// CancelledBox marks a cancelled item: a different shape from both,
	// so it reads without colour. ⊘ (U+2298) is East Asian neutral, one
	// cell, and not emoji, as the boxes are.
	CancelledBox = "⊘"
)

// Box is OpenBox, DoneBox or CancelledBox, as t is open, done or cancelled.
func (t Item) Box() string {
	switch {
	case t.Open():
		return OpenBox
	case t.Cancelled:
		return CancelledBox
	}
	return DoneBox
}

// List is one named list of a session's.
type List struct {
	Next  int    `json:"next"` // the id the next item gets
	Items []Item `json:"items"`
}

// OpenCount is how many items aren't done.
func (l *List) OpenCount() int {
	if l == nil {
		return 0
	}
	n := 0
	for _, t := range l.Items {
		if t.Open() {
			n++
		}
	}
	return n
}

// ClosedCounts is how many items are done and how many cancelled.
func (l *List) ClosedCounts() (done, cancelled int) {
	if l == nil {
		return 0, 0
	}
	for _, t := range l.Items {
		switch {
		case t.IsCancelled():
			cancelled++
		case t.IsDone():
			done++
		}
	}
	return done, cancelled
}

// Sorted is the items open first, each part in the order added.
func (l *List) Sorted() []Item {
	if l == nil {
		return nil
	}
	out := slices.Clone(l.Items)
	slices.SortStableFunc(out, func(a, b Item) int {
		if a.Open() != b.Open() {
			if a.Open() {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out
}

// item is the item with id, nil if none.
func (l *List) item(id int) *Item {
	for i := range l.Items {
		if l.Items[i].ID == id {
			return &l.Items[i]
		}
	}
	return nil
}

// SessionLists is one session's lists, by list name.
type SessionLists struct {
	// OwnerID is the session's id when it (or the TUI, which knows it) last
	// changed a list: a session renamed since is found by it (and its lists
	// moved to its new name on its next change), as launch-parents.json's
	// ids do.
	OwnerID string           `json:"owner_id,omitempty"`
	Lists   map[string]*List `json:"lists"`
}

// List is the list named kind, nil if it has none.
func (s *SessionLists) List(kind string) *List {
	if s == nil {
		return nil
	}
	return s.Lists[kind]
}

// Names is its lists' names, todos first, then by name.
func (s *SessionLists) Names() []string {
	if s == nil {
		return nil
	}
	var out []string
	for k := range s.Lists {
		out = append(out, k)
	}
	slices.SortFunc(out, func(a, b string) int {
		if (a == DefaultList) != (b == DefaultList) {
			if a == DefaultList {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	return out
}

// ListsFile is lists.json: each session's lists by its name. A name, not a
// session id, so they survive /clear, a restart and a resume.
type ListsFile struct {
	Sessions map[string]*SessionLists `json:"sessions"`

	changes []ListChange // made under this lock, kept for the notices once saved
}

const (
	// DefaultList is the list a call naming none is about.
	DefaultList  = "todos"
	itemTitleMax = 120                // runes in an item's text, when it's set
	itemNotesMax = 4000               // runes in its notes
	itemLinkMax  = 2048               // bytes in its link
	listItemsMax = 500                // items in one list, done ones included
	listsMax     = 10                 // lists one session may have
	itemDoneKeep = 7 * 24 * time.Hour // a done or cancelled item is dropped this long after it was closed
	reasonMax    = 200                // runes in a cancel reason
)

// ListName is what a list may be called: short, lower case, so todos and
// Todos are one list.
var ListName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// ListsPath is lists.json beside the session marks; LegacyTodosPath the
// todos.json the first release of todo lists wrote, which a missing
// lists.json is made from. Stubbed in tests.
var (
	ListsPath       = func() string { return filepath.Join(filepath.Dir(state.MarksPath), "lists.json") }
	LegacyTodosPath = func() string { return filepath.Join(filepath.Dir(state.MarksPath), "todos.json") }
)

// legacyTodos reads todos.json, which kept one list a session:
// {"lists": {name: {owner_id, next, items}}}.
func legacyTodos() (ListsFile, bool) {
	data, err := os.ReadFile(LegacyTodosPath())
	if err != nil {
		return ListsFile{}, false
	}
	var old struct {
		Lists map[string]*struct {
			OwnerID string `json:"owner_id"`
			Next    int    `json:"next"`
			Items   []Item `json:"items"`
		} `json:"lists"`
	}
	if json.Unmarshal(data, &old) != nil {
		return ListsFile{}, false
	}
	f := ListsFile{Sessions: map[string]*SessionLists{}}
	for name, l := range old.Lists {
		if l != nil && len(l.Items) > 0 {
			f.Sessions[name] = &SessionLists{OwnerID: l.OwnerID, Lists: map[string]*List{DefaultList: {Next: l.Next, Items: l.Items}}}
		}
	}
	return f, true
}

// LoadLists reads every session's lists without the lock (a reader sees the
// old or the new file, never half of one). With no lists.json yet, the
// todos.json of the first release stands in.
func LoadLists() ListsFile {
	f, _ := LoadListsChecked()
	return f
}

// LoadListsChecked is LoadLists saying why lists.json could not be read
// (state.ReadRecord).
func LoadListsChecked() (ListsFile, error) {
	var f ListsFile
	err := state.ReadRecord(ListsPath(), &f)
	if _, serr := os.Stat(ListsPath()); errors.Is(serr, os.ErrNotExist) {
		f, _ = legacyTodos()
	}
	if f.Sessions == nil {
		f.Sessions = map[string]*SessionLists{}
	}
	for k, s := range f.Sessions {
		if s == nil {
			delete(f.Sessions, k)
			continue
		}
		if s.Lists == nil {
			s.Lists = map[string]*List{}
		}
		for n, l := range s.Lists {
			if l == nil {
				delete(s.Lists, n)
			}
		}
	}
	restoreBlockers(&f)
	restoreNotes(&f)
	f.fillOwners()
	return f, err
}

// fillOwners gives lists with no owner id (only ever changed by a session
// above, say) the one launch-parents.json has for their name, so a session
// renamed since still finds them.
func (f ListsFile) fillOwners() {
	var parents ParentsFile
	for name, s := range f.Sessions {
		if s.OwnerID != "" {
			continue
		}
		if parents.Parents == nil {
			parents = LoadParents()
		}
		s.OwnerID = parents.Parents[name].ChildID
	}
}

// Find is the lists of the session named name with id: by its name, else
// those last changed by that session id under another name (a /rename
// since), which also win over lists another session left under the name.
// key is where they're kept, "" when there are none.
func (f ListsFile) Find(name, id string) (key string, s *SessionLists) {
	if name != "" {
		s = f.Sessions[name]
	}
	if s != nil && (id == "" || s.OwnerID == "" || s.OwnerID == id) {
		return name, s
	}
	if id != "" {
		for k, l := range f.Sessions {
			if l.OwnerID == id && (key == "" || k < key) { // never the map's order
				key = k
			}
		}
		if key != "" {
			return key, f.Sessions[key]
		}
	}
	if s != nil {
		return name, s
	}
	return "", nil
}

// keepAt is where lists found under key are kept once changed: under the
// name their session has now (a /rename since), taken off key; but at key
// while another session's lists are under that name.
func (f ListsFile) keepAt(key, name string) string {
	if key == "" || key == name {
		return name
	}
	if f.Sessions[name] != nil {
		return key
	}
	delete(f.Sessions, key)
	return name
}

// ListLookup shares the live identity check across one batch of reads.
// Callers with an existing scan use OwnedBy directly.
type ListLookup struct {
	file    ListsFile
	running map[string]string
}

func (f ListsFile) Lookup() *ListLookup { return &ListLookup{file: f} }

// For needs a live scan only if another session last wrote under this name.
func (l *ListLookup) For(name, id string) []OwnedLists {
	if s := l.file.Sessions[name]; l.running == nil && s != nil && id != "" && s.OwnerID != "" && id != s.OwnerID {
		l.running = RunningNames()
	}
	return l.file.OwnedBy(name, id, l.running)
}

// OpenFor counts open items of kind under all the names the session
// has kept lists under. Item numbers stay local to each list.
func (f ListsFile) OpenFor(name, id, kind string) int {
	total := 0
	for _, owner := range f.Lookup().For(name, id) {
		total += owner.List(kind).OpenCount()
	}
	return total
}

// WithLists changes the lists under a flock, written through a unique temp
// file; f returns whether to save. Done and cancelled items past
// itemDoneKeep, empty
// lists and sessions with none are dropped on the way.
func WithLists(f func(l *ListsFile) bool) error {
	path := ListsPath()
	unlock, err := lockLists()
	if err != nil {
		return err
	}
	defer unlock()
	lf, rerr := LoadListsChecked()
	if state.Unreadable(rerr) {
		return rerr
	}
	changed := f(&lf)
	if swept := lf.sweepBlockers(time.Now(), nil); !changed && !swept {
		return nil
	}
	cutoff := time.Now().Add(-itemDoneKeep)
	for k, s := range lf.Sessions {
		for n, l := range s.Lists {
			l.Items = slices.DeleteFunc(l.Items, func(i Item) bool { return !i.Open() && i.Done.Before(cutoff) })
			if len(l.Items) == 0 {
				delete(s.Lists, n)
			}
		}
		if len(s.Lists) == 0 {
			delete(lf.Sessions, k)
		}
	}
	if err := state.SaveRecord(path, lf); err != nil {
		return err
	}
	if rerr != nil { // damaged: what follows drops the lost items' blockers and notes
		for _, p := range []string{BlockersPath(), NotesPath()} {
			if err := state.KeepCopy(p); err != nil {
				state.LogActivity("%s: no copy kept: %v", filepath.Base(p), err)
			}
		}
	}
	saveBlockers(lf)
	saveNotes(lf)
	if len(lf.changes) > 0 {
		if err := appendListChanges(lf.changes); err != nil {
			state.LogActivity("list changes: %d not kept for their notice: %v", len(lf.changes), err)
		}
	}
	return nil
}

// lockLists takes lists.json's flock, which list-changes.json shares.
func lockLists() (func(), error) {
	path := ListsPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	return state.LockRecord(path + ".lock")
}

// ListActor is who changes a list: a session, by Name and ID, from
// CallingSession. Only sessions change lists: a list is how a session
// tracks its own work, and ccs only shows them.
type ListActor struct {
	Name, ID string
}

// ListOwner is the session whose list a change is to: its name and, when
// known, its session id (the calling session's own, or the TUI's
// selection), and which of its lists.
type ListOwner struct {
	Name, ID string
	List     string // "" is DefaultList
}

// kind is the list's name as kept.
func (o ListOwner) kind() string {
	return cmp.Or(strings.ToLower(strings.TrimSpace(o.List)), DefaultList)
}

// ItemChange is one change to an item: the fields given replace its own.
type ItemChange struct {
	Text, Notes, Link, Assignee *string
	InProgress                  *bool
	// BlockedBy replaces its blockers (ParseBlocker's forms); empty clears them.
	BlockedBy *[]string
}

// cleanItemText is an item's text as kept: cleaned of escapes and control
// characters, on one line, trimmed; refused when empty. Its length is
// checkTitle's, only when it's new.
func cleanItemText(s string) (string, error) {
	s = strings.Join(strings.Fields(transcript.CleanText(s)), " ")
	if s == "" {
		return "", errors.New("text is empty")
	}
	return s, nil
}

// checkTitle refuses a new text over itemTitleMax: never cut, so nothing is
// lost without the session knowing.
func checkTitle(s string) error {
	if n := utf8.RuneCountInString(s); n > itemTitleMax {
		return fmt.Errorf("text is %d characters, over %d: make it one plain sentence saying what will be done and for what, and put the detail (ids, commits, steps, times) in notes", n, itemTitleMax)
	}
	return nil
}

// cleanItemNotes is an item's notes as kept: cleaned as its text is, but
// with their line breaks (at most one blank line in a row), tabs as spaces;
// "" stays "", and too long is refused, never cut.
func cleanItemNotes(s string) (string, error) {
	var out []string
	for _, l := range strings.Split(strings.ReplaceAll(transcript.CleanText(s), "\t", "    "), "\n") {
		l = strings.TrimRight(l, " ")
		if l == "" && (len(out) == 0 || out[len(out)-1] == "") {
			continue
		}
		out = append(out, l)
	}
	s = strings.TrimSpace(strings.Join(out, "\n"))
	if n := utf8.RuneCountInString(s); n > itemNotesMax {
		return "", fmt.Errorf("notes are %d characters, over %d: keep what you need to carry on, and link the rest", n, itemNotesMax)
	}
	return s, nil
}

// cleanItemLink is a link as kept: "" stays "", else an http(s) address.
func cleanItemLink(s string) (string, error) {
	s = strings.TrimSpace(transcript.CleanText(s))
	if s == "" {
		return "", nil
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || strings.ContainsAny(s, " \t\n") || len(s) > itemLinkMax {
		return "", fmt.Errorf("link %q: give an http or https address (a PR or ticket)", s)
	}
	return s, nil
}

// cleanItemAssignee is an assignee as kept: "" stays "", else a session name.
func cleanItemAssignee(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	if !state.SessionName.MatchString(s) {
		return "", fmt.Errorf("assignee %q isn't a session name: letters, digits, '.', '_' and '-' (at most 64)", transcript.CleanText(s))
	}
	return s, nil
}

func (c ItemChange) clean() (ItemChange, error) {
	out := ItemChange{InProgress: c.InProgress, BlockedBy: c.BlockedBy}
	if c.Text != nil {
		s, err := cleanItemText(*c.Text)
		if err != nil {
			return out, err
		}
		out.Text = &s
	}
	if c.Notes != nil {
		s, err := cleanItemNotes(*c.Notes)
		if err != nil {
			return out, err
		}
		out.Notes = &s
	}
	if c.Link != nil {
		s, err := cleanItemLink(*c.Link)
		if err != nil {
			return out, err
		}
		out.Link = &s
	}
	if c.Assignee != nil {
		s, err := cleanItemAssignee(*c.Assignee)
		if err != nil {
			return out, err
		}
		out.Assignee = &s
	}
	return out, nil
}

// blockers is c's BlockedBy parsed, checked against the item's own list l
// (self its id, 0 when new) and the other sessions' lists; nil when unset.
// was is what blocks the item now: words among them are taken again however
// long they are, since an edit has to repeat the blockers it keeps.
func (c ItemChange) blockers(l *List, self int, was []Blocker, now time.Time) (*[]Blocker, error) {
	if c.BlockedBy == nil {
		return nil, nil
	}
	bs, err := ParseBlockers(*c.BlockedBy, now)
	if err != nil {
		return nil, err
	}
	for _, b := range bs {
		if err := b.checkText(); err != nil && !slices.ContainsFunc(was, b.same) {
			return nil, err
		}
	}
	var others ListsFile
	if slices.ContainsFunc(bs, func(b Blocker) bool { return b.Session != "" }) {
		others = LoadLists() // read outside the lock: a check, not a promise
	}
	if err := checkRefs(bs, l, self, others); err != nil {
		return nil, err
	}
	return &bs, nil
}

// changeList runs f on o's list under the lock, once a has been allowed to
// (rule: item id's assignee may make this one change when rule allows it,
// and otherwise hears why not). Lists found by the owner's id under an old name move to its name
// now, and the owner's (or the TUI's) change records its id. create makes
// the list when there is none. f fills in the change it made (its Verb ""
// when it changed nothing), which is kept for the notices (listnotices.go)
// once the list is saved, and a helper is started to send them.
func changeList(a ListActor, o ListOwner, create bool, id int, rule assigneeRule, f func(l *List, c *ListChange) error) error {
	if !state.SessionName.MatchString(o.Name) {
		return fmt.Errorf("%q isn't a session name: name the session first (/rename), or pass the session's name", transcript.CleanText(o.Name))
	}
	kind := o.kind()
	if !ListName.MatchString(kind) {
		return fmt.Errorf("list %q: name a list in lower-case letters, digits and '-' (at most 32), such as todos or ideas", transcript.CleanText(kind))
	}
	x := newIdentities(LoadParents())
	var ferr error
	recorded := false
	err := WithLists(func(lf *ListsFile) bool {
		x.freeName(lf, o.Name, o.ID)
		key, s := lf.Find(o.Name, o.ID)
		if id := x.parents.Parents[o.Name].ChildID; s == nil && o.ID == "" && id != "" {
			// A name nobody has now: the session it was, under its new one.
			if n, ok := x.runningName(id); ok && state.SessionName.MatchString(n) {
				o.Name, o.ID = n, id
				key, s = lf.Find(n, id)
			}
		}
		owner := ListActor{Name: o.Name, ID: o.ID}
		if s != nil && s.OwnerID != "" {
			owner.ID = s.OwnerID
		}
		l := s.List(kind)
		if l == nil && !create {
			ferr = fmt.Errorf("%s has no %s list", o.Name, kind)
			return false
		}
		allowed := x.mayChange(a, owner)
		if !allowed && rule != nil && l != nil && a.Name != "" {
			if it := l.item(id); it != nil && x.isAssignee(a, it.Assignee) {
				why := rule(a, it)
				if why != "" {
					ferr = errors.New(why)
					return false
				}
				allowed = true
			}
		}
		if !allowed {
			who := cmp.Or(a.Name, "this session")
			ferr = fmt.Errorf("%s may not change %s's lists: only %s and the sessions above it may (an item's assignee may tick that item done or cancel it, and reopen it when someone else closed it). If %s should be under %s, adopt it first (adopt_session)", who, o.Name, o.Name, o.Name, who)
			return false
		}
		if s == nil {
			s = &SessionLists{Lists: map[string]*List{}}
		}
		if l == nil {
			if len(s.Lists) >= listsMax {
				ferr = fmt.Errorf("%s has %d lists, the most it can (%s): add to one of those", o.Name, len(s.Lists), strings.Join(s.Names(), ", "))
				return false
			}
			l = &List{Next: 1}
			s.Lists[kind] = l
		}
		byOwner := x.owns(a, owner)
		at := lf.keepAt(key, o.Name)
		lf.Sessions[at] = s
		if o.ID != "" && (a.Name == o.Name || s.OwnerID == "") {
			s.OwnerID = o.ID // follows a /clear's new id
		}
		c := ListChange{At: time.Now().UTC(), Owner: at, OwnerID: s.OwnerID, List: kind, By: a.Name, ByID: a.ID, ByOwner: byOwner}
		if ferr = f(l, &c); ferr != nil {
			return false
		}
		if c.Verb != "" {
			lf.changes = append(lf.changes, c)
			recorded = true
		}
		return true
	})
	if err == nil && ferr == nil && recorded {
		NoteListChanged()
	}
	return cmp.Or(err, ferr)
}

// assigneeRule says why item it's assignee a, not otherwise allowed to
// change the list, may not make this change: "" when it may.
type assigneeRule func(a ListActor, it *Item) string

// mayTick: an assignee may tick its item done, or cancel it.
func mayTick(ListActor, *Item) string { return "" }

// mayReopen: an assignee may reopen its item only when someone else closed
// it (ticked or cancelled it: another session); never one it closed
// itself, nor one whose closer isn't known.
func mayReopen(a ListActor, it *Item) string {
	verb := "ticked"
	if it.IsCancelled() {
		verb = "cancelled"
	}
	switch {
	case it.Open():
		return ""
	case it.DoneBy == a.Name || it.DoneBy != "" && it.DoneBy == it.Assignee: // its name before a rename
		return fmt.Sprintf("you %s #%d yourself, so only the list's session and those above it may reopen it", verb, it.ID)
	case it.DoneBy == "":
		return fmt.Sprintf("#%d was %s before ccs kept who closed items, so only the list's session and those above it may reopen it", it.ID, verb)
	}
	return ""
}

// doneBy is DoneBy for a: its name, else its id.
func doneBy(a ListActor) string {
	return cmp.Or(a.Name, a.ID)
}

// AddItem is AddItemWith for an item with no notes. blockedBy, when given,
// is what it waits on (ParseBlocker's forms).
func AddItem(a ListActor, o ListOwner, text, link, assignee string, now time.Time, blockedBy ...string) (Item, error) {
	return AddItemWith(a, o, ItemChange{Text: &text, Link: &link, Assignee: &assignee, BlockedBy: &blockedBy}, now)
}

// AddItemWith puts an item with c's fields on o's list, making the list if
// it has none.
func AddItemWith(a ListActor, o ListOwner, c ItemChange, now time.Time) (Item, error) {
	if c.Text == nil {
		return Item{}, errors.New("text is empty")
	}
	c, err := c.clean()
	if err != nil {
		return Item{}, err
	}
	if err := checkTitle(*c.Text); err != nil {
		return Item{}, err
	}
	var added Item
	err = changeList(a, o, true, 0, nil, func(l *List, ch *ListChange) error {
		if len(l.Items) >= listItemsMax {
			return fmt.Errorf("%s's %s list has %d items, the most it can: drop or tick some first", o.Name, o.kind(), len(l.Items))
		}
		l.Next = max(l.Next, 1)
		added = Item{ID: l.Next, Text: *c.Text, Created: now.UTC()}
		for to, from := range map[*string]*string{&added.Notes: c.Notes, &added.Link: c.Link, &added.Assignee: c.Assignee} {
			if from != nil {
				*to = *from
			}
		}
		bs, err := c.blockers(l, added.ID, nil, now)
		if err != nil {
			return err
		}
		if bs != nil {
			added.BlockedBy = *bs
		}
		if err := added.setProgress(c.InProgress, now); err != nil {
			return err
		}
		l.Next++
		l.Items = append(l.Items, added)
		ch.note("added", added, added.Assignee)
		return nil
	})
	return added, err
}

// TickItem marks item id done (reopen: open it again, whether it was done
// or cancelled). Its assignee may tick it done, and reopen it when someone
// else closed it. Ticking a cancelled item done makes it done.
func TickItem(a ListActor, o ListOwner, id int, reopen bool, now time.Time) (Item, error) {
	var got Item
	rule := assigneeRule(mayTick)
	if reopen {
		rule = mayReopen
	}
	err := changeList(a, o, false, id, rule, func(l *List, ch *ListChange) error {
		it := l.item(id)
		if it == nil {
			return fmt.Errorf("%s's %s list has no item %d", o.Name, o.kind(), id)
		}
		switch {
		case reopen && !it.Open():
			it.InProgress = false
			it.Done, it.DoneBy = time.Time{}, ""
			it.Cancelled, it.CancelReason = false, ""
			ch.note("reopened", *it, it.Assignee)
		case !reopen && (it.Open() || it.Cancelled):
			it.Done, it.DoneBy = now.UTC(), doneBy(a)
			it.Cancelled, it.CancelReason = false, ""
			it.InProgress = false
			ch.note("ticked", *it, it.Assignee)
		}
		got = *it
		return nil
	})
	return got, err
}

// cleanReason is a cancel reason as kept: cleaned and on one line as an
// item's text is, "" allowed; refused when too long.
func cleanReason(s string) (string, error) {
	s = strings.Join(strings.Fields(transcript.CleanText(s)), " ")
	if n := utf8.RuneCountInString(s); n > reasonMax {
		return "", fmt.Errorf("reason is %d characters, over %d: keep it short (\"superseded by #592\")", n, reasonMax)
	}
	return s, nil
}

// CancelItem closes item id without it being done: no longer needed, or
// superseded. reason, optional, says why. It's kept as a done item is
// (itemDoneKeep after it was cancelled), reopened with TickItem's reopen,
// and the same sessions may cancel it as may tick it: the list's session,
// those above it and the item's assignee. Cancelling a done item makes it
// cancelled; cancelling a cancelled one again changes only its reason.
func CancelItem(a ListActor, o ListOwner, id int, reason string, now time.Time) (Item, error) {
	reason, err := cleanReason(reason)
	if err != nil {
		return Item{}, err
	}
	var got Item
	err = changeList(a, o, false, id, mayTick, func(l *List, ch *ListChange) error {
		it := l.item(id)
		if it == nil {
			return fmt.Errorf("%s's %s list has no item %d", o.Name, o.kind(), id)
		}
		if it.IsCancelled() && it.CancelReason == reason {
			got = *it
			return nil
		}
		if !it.IsCancelled() {
			it.Done, it.DoneBy = now.UTC(), doneBy(a)
		}
		it.InProgress = false
		it.Cancelled, it.CancelReason = true, reason
		ch.note("cancelled", *it, it.Assignee)
		ch.Detail = reason
		got = *it
		return nil
	})
	return got, err
}

// EditItem changes item id's text, notes, link, assignee, progress or blockers (those
// given). Only a text or words it changes are held to their length, so an
// item from before the limits can still be edited.
func EditItem(a ListActor, o ListOwner, id int, c ItemChange) (Item, error) {
	c, err := c.clean()
	if err != nil {
		return Item{}, err
	}
	if c.Text == nil && c.Notes == nil && c.Link == nil && c.Assignee == nil && c.BlockedBy == nil && c.InProgress == nil {
		return Item{}, errors.New("nothing to change: give text, notes, link, assignee, in_progress or blocked_by")
	}
	now := time.Now()
	var got Item
	err = changeList(a, o, false, 0, nil, func(l *List, ch *ListChange) error {
		it := l.item(id)
		if it == nil {
			return fmt.Errorf("%s's %s list has no item %d", o.Name, o.kind(), id)
		}
		next := *it
		if c.Text != nil && *c.Text != it.Text {
			if err := checkTitle(*c.Text); err != nil {
				return err
			}
		}
		bs, err := c.blockers(l, id, it.BlockedBy, now)
		if err != nil {
			return err
		}
		if bs != nil {
			if !it.Open() && len(*bs) > 0 {
				return fmt.Errorf("#%d is closed: reopen it before marking it blocked", id)
			}
			next.BlockedBy = keepSetAt(it.BlockedBy, *bs)
		}
		if c.Text != nil {
			next.Text = *c.Text
		}
		if c.Notes != nil {
			next.Notes = *c.Notes
		}
		if c.Link != nil {
			next.Link = *c.Link
		}
		if c.Assignee != nil && *c.Assignee != it.Assignee {
			next.Assignee = *c.Assignee
			next.InProgress = false
		}
		// WithLists may still save an unrelated blocker sweep on an error.
		if err := next.setProgress(c.InProgress, now); err != nil {
			return err
		}
		if d := editDetail(*it, next); d != "" {
			ch.note("edited", next, it.Assignee, next.Assignee)
			ch.Detail = d
		}
		*it, got = next, next
		return nil
	})
	return got, err
}

// DropItem removes item id from o's list.
func DropItem(a ListActor, o ListOwner, id int) (Item, error) {
	var got Item
	err := changeList(a, o, false, 0, nil, func(l *List, ch *ListChange) error {
		i := slices.IndexFunc(l.Items, func(t Item) bool { return t.ID == id })
		if i < 0 {
			return fmt.Errorf("%s's %s list has no item %d", o.Name, o.kind(), id)
		}
		got = l.Items[i]
		l.Items = slices.Delete(l.Items, i, i+1)
		ch.note("dropped", got, got.Assignee)
		return nil
	})
	return got, err
}

// Descendant is a session below another in launch-parents.json: its name
// now, its session id when the record has one, the parent it's under, how
// deep (1 a child, 2 a grandchild...) and whether it's running.
type Descendant struct {
	Name, ID, Parent string
	Depth            int
	Running          bool
}

// treeDepthMax is how deep Descendants walks: far below any tree ccs makes
// (two deep), so only a broken file stops it.
const treeDepthMax = 8

// treeRec is a record as the tree reads it: Child the session's name now.
type treeRec struct {
	ParentRec
	was string // the name the record was written under
	claim
}

// treeRecs is the records with each running child under its name now, one
// a session: a rename followed by an adoption leaves two for one id, and
// the one ResolveParents would follow stands. Two sessions the records give
// one name are one too, the running one, since lists are kept by name.
func (f ParentsFile) treeRecs(running map[string]string) map[string]treeRec {
	out := map[string]treeRec{}
	for _, t := range f.currentRecs(running) {
		t.byName = running[t.ChildID] != ""
		if w, ok := out[t.Child]; !ok || t.beats(w.claim) {
			out[t.Child] = t
		}
	}
	return out
}

// currentRecs is treeRecs by session id (by its key for a record with none),
// two sessions of one name both kept.
func (f ParentsFile) currentRecs(running map[string]string) map[string]treeRec {
	byID := map[string]treeRec{}
	keep := func(m map[string]treeRec, k string, r treeRec) {
		if w, ok := m[k]; !ok || r.beats(w.claim) {
			m[k] = r
		}
	}
	for key, r := range f.Parents {
		t := treeRec{ParentRec: r, was: r.Child}
		if n := running[r.ChildID]; n != "" {
			t.Child = n
		}
		if t.Child == "" {
			continue
		}
		t.claim = claim{byName: t.was == t.Child || recordByID(key, r), at: r.At, key: key}
		keep(byID, cmp.Or(r.ChildID, "\x00"+key), t)
	}
	return byID
}

// Descendants is every session below root (by name, and by id when given)
// in f: its children, their children..., breadth first, each level in name
// order. running is the running sessions' names by id (RunningNames), so a
// renamed one is listed under the name it has now. A record is under a
// session when its parent is that session's id, or its name (a /clear gives
// it a new id) unless the parent it means runs on under another name. A
// session is listed once, at the first place it's reached, so a loop in
// the records ends.
func (f ParentsFile) Descendants(root, rootID string, running map[string]string) []Descendant {
	byName, byID := map[string][]treeRec{}, map[string][]treeRec{}
	for _, r := range f.treeRecs(running) {
		byName[r.Parent] = append(byName[r.Parent], r)
		if r.ParentID != "" {
			byID[r.ParentID] = append(byID[r.ParentID], r)
		}
	}
	names := map[string]bool{}
	for _, n := range running {
		names[n] = true
	}
	type node struct {
		Descendant
		was string
	}
	seen := map[string]bool{root: true}
	var out []Descendant
	level := []node{{Descendant: Descendant{Name: root, ID: rootID}}}
	for depth := 1; depth <= treeDepthMax && len(level) > 0; depth++ {
		var next []node
		for _, p := range level {
			var kids []treeRec
			for _, r := range byName[p.Name] {
				if n := running[r.ParentID]; p.ID == "" || r.ParentID == p.ID || n == "" || n == p.Name {
					kids = append(kids, r)
				}
			}
			if p.ID != "" {
				kids = append(kids, byID[p.ID]...)
			}
			if p.was != p.Name {
				for _, r := range byName[p.was] {
					if r.ParentID == "" { // written before p's rename, with only its name
						kids = append(kids, r)
					}
				}
			}
			slices.SortFunc(kids, func(a, b treeRec) int { return strings.Compare(a.Child, b.Child) })
			for _, r := range kids {
				if seen[r.Child] || r.ChildID != "" && r.ChildID == rootID {
					continue
				}
				seen[r.Child] = true
				next = append(next, node{Descendant{Name: r.Child, ID: r.ChildID, Parent: p.Name, Depth: depth, Running: names[r.Child]}, r.was})
			}
		}
		for _, n := range next {
			out = append(out, n.Descendant)
		}
		level = next
	}
	return out
}

// TreeList is one descendant's open items on a list, for a roll-up.
type TreeList struct {
	Descendant
	Key   string // storage name, even for the primary list
	List  string
	Items []Item // open only, in the order added
	// KeptAs is the older name these are kept under, when the session has
	// lists under the name it has now too; "" otherwise. Their ids are that
	// list's own, so they're read and changed under it.
	KeptAs string
}

// OwnedLists is one set of lists a session has and the name it's kept under.
type OwnedLists struct {
	Key string
	*SessionLists
}

// FindAll is Find, then every other set of lists the session with id has: a
// session renamed while lists were under its new name has some under both.
// They are never merged, since an item goes by its list and number.
func (f ListsFile) FindAll(name, id string) []OwnedLists {
	var out []OwnedLists
	key, s := f.Find(name, id)
	if s != nil {
		out = append(out, OwnedLists{key, s})
	}
	if id == "" {
		return out
	}
	// Session listings do this for every row. Sort only this session's
	// other names, preserving Find's first choice.
	first := len(out)
	for k, lists := range f.Sessions {
		if k != key && lists.OwnerID == id {
			out = append(out, OwnedLists{k, lists})
		}
	}
	slices.SortFunc(out[first:], func(a, b OwnedLists) int { return cmp.Compare(a.Key, b.Key) })
	return out
}

// OwnedBy is FindAll for a read-only view. A name may have been reused
// since the original owner moved on. Apply the same identity rule as
// close, including the normal case of a restart under the same name.
func (f ListsFile) OwnedBy(name, id string, running map[string]string) []OwnedLists {
	sets := f.FindAll(name, id)
	if len(sets) > 0 && id != "" && sets[0].OwnerID != "" && sets[0].OwnerID != id {
		if running == nil {
			running = map[string]string{}
		}
		if !StillIs(running, ListActor{Name: name, ID: id}, ListActor{Name: name, ID: sets[0].OwnerID}) {
			return nil
		}
	}
	return sets
}

// TreeOpen is the open items on list kind ("" every list) of each of
// root's descendants that has any, in Descendants' order.
func (f ListsFile) TreeOpen(parents ParentsFile, root, rootID, kind string, running map[string]string) []TreeList {
	var out []TreeList
	for _, d := range parents.Descendants(root, rootID, running) {
		for i, s := range f.OwnedBy(d.Name, d.ID, running) {
			as := ""
			if i > 0 {
				as = s.Key
			}
			kinds := []string{kind}
			if kind == "" {
				kinds = s.Names()
			}
			for _, k := range kinds {
				var open []Item
				for _, t := range s.List(k).Sorted() {
					if t.Open() {
						open = append(open, t)
					}
				}
				if len(open) > 0 {
					out = append(out, TreeList{Descendant: d, Key: s.Key, List: k, Items: open, KeptAs: as})
				}
			}
		}
	}
	return out
}
