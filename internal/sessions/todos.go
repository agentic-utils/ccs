package sessions

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Todo is one item on a session's todo list.
type Todo struct {
	ID       int       `json:"id"` // unique within its list, never reused while the list exists
	Text     string    `json:"text"`
	Link     string    `json:"link,omitempty"`     // a PR or ticket address
	Assignee string    `json:"assignee,omitempty"` // a child session's name
	Created  time.Time `json:"created"`
	Done     time.Time `json:"done,omitzero"` // zero while open
}

// Open: not ticked yet.
func (t Todo) Open() bool { return t.Done.IsZero() }

// TodoList is one session's list, kept under its name in todos.json.
type TodoList struct {
	// OwnerID is the owner's session id when it last changed the list: a
	// session renamed since is found by it (and the list moved to its new
	// name on its next change), as launch-parents.json's ids do.
	OwnerID string `json:"owner_id,omitempty"`
	Next    int    `json:"next"` // the id the next item gets
	Items   []Todo `json:"items"`
}

// OpenCount is how many items aren't done.
func (l *TodoList) OpenCount() int {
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

// Sorted is the items open first, each part in the order added.
func (l *TodoList) Sorted() []Todo {
	if l == nil {
		return nil
	}
	out := slices.Clone(l.Items)
	slices.SortStableFunc(out, func(a, b Todo) int {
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
func (l *TodoList) item(id int) *Todo {
	for i := range l.Items {
		if l.Items[i].ID == id {
			return &l.Items[i]
		}
	}
	return nil
}

// TodosFile is todos.json: each session's list by its name. A name, not a
// session id, so a list survives /clear, a restart and a resume.
type TodosFile struct {
	Lists map[string]*TodoList `json:"lists"`
}

const (
	todoTextMax  = 500                // runes in an item's text
	todoLinkMax  = 2048               // bytes in its link
	todoItemsMax = 500                // items in one list, done ones included
	todoDoneKeep = 7 * 24 * time.Hour // a done item is dropped this long after it was ticked
)

// TodosPath is todos.json beside the session marks. Stubbed in tests.
var TodosPath = func() string { return filepath.Join(filepath.Dir(state.MarksPath), "todos.json") }

// LoadTodos reads the lists without the lock (a reader sees the old or the
// new file, never half of one).
func LoadTodos() TodosFile {
	var f TodosFile
	if data, err := os.ReadFile(TodosPath()); err == nil {
		json.Unmarshal(data, &f)
	}
	if f.Lists == nil {
		f.Lists = map[string]*TodoList{}
	}
	for k, l := range f.Lists {
		if l == nil {
			delete(f.Lists, k)
		}
	}
	return f
}

// Find is the list of the session named name with id: by its name, else the
// list last changed by that session id under another name (a /rename since).
// key is where it's kept, "" when there's none.
func (f TodosFile) Find(name, id string) (key string, l *TodoList) {
	if l, ok := f.Lists[name]; ok && name != "" {
		return name, l
	}
	if id == "" {
		return "", nil
	}
	for k, l := range f.Lists {
		if l.OwnerID == id {
			return k, l
		}
	}
	return "", nil
}

// WithTodos changes the lists under a flock, written through a unique temp
// file; f returns whether to save. Done items past todoDoneKeep and empty
// lists are dropped on the way.
func WithTodos(f func(t *TodosFile) bool) error {
	path := TodosPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	t := LoadTodos()
	if !f(&t) {
		return nil
	}
	cutoff := time.Now().Add(-todoDoneKeep)
	for k, l := range t.Lists {
		l.Items = slices.DeleteFunc(l.Items, func(i Todo) bool { return !i.Open() && i.Done.Before(cutoff) })
		if len(l.Items) == 0 {
			delete(t.Lists, k)
		}
	}
	data, err := json.MarshalIndent(t, "", " ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "todos-*.tmp")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	tmp.Close()
	if err := os.Rename(tmp.Name(), path); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}

// TodoActor is who changes a list: a session (Name and ID, from
// CallingSession), or User, the person at ccs's keyboard, who may change
// any list.
type TodoActor struct {
	Name, ID string
	User     bool
}

// TodoOwner is the session whose list a change is to: its name and, when
// known, its session id (the calling session's own list).
type TodoOwner struct {
	Name, ID string
}

// mayChange: a may change the list of the session named owner (l nil when
// it has none yet). The owner may, and so may every session above it in
// launch-parents.json (its parent, that one's parent, ...), by name or id.
func mayChange(a TodoActor, owner string, l *TodoList, parents ParentsFile) bool {
	if a.User || a.Name != "" && a.Name == owner || l != nil && a.ID != "" && a.ID == l.OwnerID {
		return true
	}
	who := owner
	for range len(parents.Parents) + 1 {
		r, ok := parents.Parents[who]
		if !ok {
			return false
		}
		if a.Name != "" && r.Parent == a.Name || a.ID != "" && r.ParentID == a.ID {
			return true
		}
		who = r.Parent
	}
	return false
}

// TodoChange is one change to a list: the fields given replace the item's.
type TodoChange struct {
	Text, Link, Assignee *string
}

// cleanTodoText is an item's text as kept: cleaned of escapes and control
// characters, on one line, trimmed; refused when empty or too long.
func cleanTodoText(s string) (string, error) {
	s = strings.Join(strings.Fields(transcript.CleanText(s)), " ")
	if s == "" {
		return "", errors.New("text is empty")
	}
	if n := utf8.RuneCountInString(s); n > todoTextMax {
		return "", fmt.Errorf("text is %d characters, over %d: keep an item to a line and put the detail behind its link", n, todoTextMax)
	}
	return s, nil
}

// cleanTodoLink is a link as kept: "" stays "", else an http(s) address.
func cleanTodoLink(s string) (string, error) {
	s = strings.TrimSpace(transcript.CleanText(s))
	if s == "" {
		return "", nil
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || strings.ContainsAny(s, " \t\n") || len(s) > todoLinkMax {
		return "", fmt.Errorf("link %q: give an http or https address (a PR or ticket)", s)
	}
	return s, nil
}

// cleanTodoAssignee is an assignee as kept: "" stays "", else a session name.
func cleanTodoAssignee(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	if !state.SessionName.MatchString(s) {
		return "", fmt.Errorf("assignee %q isn't a session name: letters, digits, '.', '_' and '-' (at most 64)", transcript.CleanText(s))
	}
	return s, nil
}

func (c TodoChange) clean() (TodoChange, error) {
	var out TodoChange
	if c.Text != nil {
		s, err := cleanTodoText(*c.Text)
		if err != nil {
			return out, err
		}
		out.Text = &s
	}
	if c.Link != nil {
		s, err := cleanTodoLink(*c.Link)
		if err != nil {
			return out, err
		}
		out.Link = &s
	}
	if c.Assignee != nil {
		s, err := cleanTodoAssignee(*c.Assignee)
		if err != nil {
			return out, err
		}
		out.Assignee = &s
	}
	return out, nil
}

// changeList runs f on owner's list under the lock, once a has been allowed
// to (assigneeOK: an assignee of item id may do this one change too). A
// list found by the owner's id under an old name moves to its name now, and
// the owner's own change records its id. create makes the list when there
// is none.
func changeList(a TodoActor, o TodoOwner, create bool, assigneeOK int, f func(l *TodoList) error) error {
	if !state.SessionName.MatchString(o.Name) {
		return fmt.Errorf("%q isn't a session name: name the session first (/rename), or pass the orchestrator's name", transcript.CleanText(o.Name))
	}
	parents := LoadParents()
	var ferr error
	err := WithTodos(func(t *TodosFile) bool {
		key, l := t.Find(o.Name, o.ID)
		if l == nil && !create {
			ferr = fmt.Errorf("%s has no todo list", o.Name)
			return false
		}
		allowed := mayChange(a, o.Name, l, parents)
		if !allowed && assigneeOK > 0 && l != nil && a.Name != "" {
			if it := l.item(assigneeOK); it != nil && it.Assignee == a.Name {
				allowed = true
			}
		}
		if !allowed {
			who := cmp.Or(a.Name, "this session")
			ferr = fmt.Errorf("%s may not change %s's todo list: only %s and the sessions above it may (an item's assignee may tick that item done)", who, o.Name, o.Name)
			return false
		}
		if l == nil {
			l = &TodoList{Next: 1}
		}
		if key != "" && key != o.Name {
			delete(t.Lists, key) // a /rename since: keep it under the name it has now
		}
		t.Lists[o.Name] = l
		if o.ID != "" && !a.User && a.Name == o.Name {
			l.OwnerID = o.ID // follows a /clear's new id
		}
		if ferr = f(l); ferr != nil {
			return false
		}
		return true
	})
	return cmp.Or(err, ferr)
}

// AddTodo puts an item on owner's list, making the list if it has none.
func AddTodo(a TodoActor, o TodoOwner, text, link, assignee string, now time.Time) (Todo, error) {
	c, err := TodoChange{Text: &text, Link: &link, Assignee: &assignee}.clean()
	if err != nil {
		return Todo{}, err
	}
	var added Todo
	err = changeList(a, o, true, 0, func(l *TodoList) error {
		if len(l.Items) >= todoItemsMax {
			return fmt.Errorf("%s's list has %d items, the most it can: drop or tick some first", o.Name, len(l.Items))
		}
		l.Next = max(l.Next, 1)
		added = Todo{ID: l.Next, Text: *c.Text, Link: *c.Link, Assignee: *c.Assignee, Created: now.UTC()}
		l.Next++
		l.Items = append(l.Items, added)
		return nil
	})
	return added, err
}

// TickTodo marks item id done (reopen: open again). Its assignee may tick
// it done, but not reopen it.
func TickTodo(a TodoActor, o TodoOwner, id int, reopen bool, now time.Time) (Todo, error) {
	var got Todo
	assignee := id
	if reopen {
		assignee = 0
	}
	err := changeList(a, o, false, assignee, func(l *TodoList) error {
		it := l.item(id)
		if it == nil {
			return fmt.Errorf("%s's list has no item %d", o.Name, id)
		}
		if reopen {
			it.Done = time.Time{}
		} else if it.Open() {
			it.Done = now.UTC()
		}
		got = *it
		return nil
	})
	return got, err
}

// EditTodo changes item id's text, link or assignee (those given).
func EditTodo(a TodoActor, o TodoOwner, id int, c TodoChange) (Todo, error) {
	c, err := c.clean()
	if err != nil {
		return Todo{}, err
	}
	if c.Text == nil && c.Link == nil && c.Assignee == nil {
		return Todo{}, errors.New("nothing to change: give text, link or assignee")
	}
	var got Todo
	err = changeList(a, o, false, 0, func(l *TodoList) error {
		it := l.item(id)
		if it == nil {
			return fmt.Errorf("%s's list has no item %d", o.Name, id)
		}
		if c.Text != nil {
			it.Text = *c.Text
		}
		if c.Link != nil {
			it.Link = *c.Link
		}
		if c.Assignee != nil {
			it.Assignee = *c.Assignee
		}
		got = *it
		return nil
	})
	return got, err
}

// DropTodo removes item id from owner's list.
func DropTodo(a TodoActor, o TodoOwner, id int) (Todo, error) {
	var got Todo
	err := changeList(a, o, false, 0, func(l *TodoList) error {
		i := slices.IndexFunc(l.Items, func(t Todo) bool { return t.ID == id })
		if i < 0 {
			return fmt.Errorf("%s's list has no item %d", o.Name, id)
		}
		got = l.Items[i]
		l.Items = slices.Delete(l.Items, i, i+1)
		return nil
	})
	return got, err
}

// TodoOpenFor is the open count of the session named name with id, from f.
func (f TodosFile) TodoOpenFor(name, id string) int {
	_, l := f.Find(name, id)
	return l.OpenCount()
}
