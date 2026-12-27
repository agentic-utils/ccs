package sessions

// Notices of list changes. A change to a session's list by another session
// (an ancestor, or an assignee ticking its item, through the list tools) is
// kept in list-changes.json beside lists.json, under lists.json's
// flock, in the same step that saves the list. Once nobody has changed an
// owner's lists for a quiet spell, whichever ccs process looks first takes
// that owner's changes out of the file (under the lock, so only one does)
// and sends one notice: the mcp package's FlushListNotices, run by the
// detached `ccs list-notices` helper a change starts (NoteListChanged) and,
// as a backstop, by the TUI's live tick.

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
)

// ListChange is one change to a list's item, kept until it's been told.
type ListChange struct {
	At      time.Time `json:"at"`
	Owner   string    `json:"owner"` // the list's session, by name
	OwnerID string    `json:"owner_id,omitempty"`
	List    string    `json:"list"`
	Item    int       `json:"item"`
	Text    string    `json:"text"`             // the item's text after the change (a drop's, before)
	Verb    string    `json:"verb"`             // added, ticked, cancelled, reopened, edited, dropped, unblocked
	Detail  string    `json:"detail,omitempty"` // an edit's: what changed, old -> new; a cancel's: its reason
	By      string    `json:"by,omitempty"`     // the changing session's name
	ByID    string    `json:"by_id,omitempty"`
	ByOwner bool      `json:"by_owner,omitempty"` // the owner made it itself: it isn't told
	// Assignees are the item's assignees, before and after (an edit may
	// move it): each hears of changes to its items.
	Assignees []string `json:"assignees,omitempty"`
}

// note fills in what changed and to which item.
func (c *ListChange) note(verb string, it Item, assignees ...string) {
	c.Verb, c.Item, c.Text = verb, it.ID, it.Text
	for _, a := range assignees {
		if a != "" && !slices.Contains(c.Assignees, a) {
			c.Assignees = append(c.Assignees, a)
		}
	}
}

// Who is the change's maker as a notice names it.
func (c ListChange) Who() string {
	switch {
	case c.By != "":
		return c.By
	case c.ByID != "":
		return "session " + c.ByID
	}
	return "a session"
}

// editDetail says what an edit changed, "" when nothing did.
func editDetail(was, now Item) string {
	var parts []string
	if was.Text != now.Text {
		parts = append(parts, fmt.Sprintf("%q -> %q", was.Text, now.Text))
	}
	if was.Notes != now.Notes {
		what := "notes changed"
		switch {
		case was.Notes == "":
			what = "notes added"
		case now.Notes == "":
			what = "notes cleared"
		}
		parts = append(parts, what) // not what they say: they're long, and list_items has them
	}
	if was.Link != now.Link {
		parts = append(parts, "link "+orNone(was.Link)+" -> "+orNone(now.Link))
	}
	if was.InProgress != now.InProgress {
		if now.InProgress {
			parts = append(parts, "in progress")
		} else {
			parts = append(parts, "progress cleared")
		}
	}
	if was.Assignee != now.Assignee {
		parts = append(parts, "assignee "+orNone(was.Assignee)+" -> "+orNone(now.Assignee))
	}
	if b, n := blockersText(was.BlockedBy), blockersText(now.BlockedBy); b != n {
		parts = append(parts, "blocked by "+orNone(b)+" -> "+orNone(n))
	}
	return strings.Join(parts, ", ")
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// listChangesMax caps the file: a helper that never ran and a TUI that
// isn't open can't let it grow for ever. The oldest go first, logged.
const listChangesMax = 2000

// ListChangesPath is list-changes.json beside lists.json; ListNoticesLock
// the flock a running helper holds. Stubbed through ListsPath in tests.
var (
	ListChangesPath = func() string { return filepath.Join(filepath.Dir(ListsPath()), "list-changes.json") }
	ListNoticesLock = func() string { return filepath.Join(filepath.Dir(ListsPath()), "list-notices.lock") }
)

type listChangesFile struct {
	Changes []ListChange `json:"changes"`
}

func readListChanges() listChangesFile {
	var f listChangesFile
	state.ReadRecord(ListChangesPath(), &f)
	return f
}

// appendListChanges adds cs to the file; the caller holds lists.json's lock.
func appendListChanges(cs []ListChange) error {
	f := readListChanges()
	f.Changes = append(f.Changes, cs...)
	if n := len(f.Changes) - listChangesMax; n > 0 {
		state.LogActivity("list changes: %d oldest dropped untold, over %d waiting", n, listChangesMax)
		f.Changes = f.Changes[n:]
	}
	return state.SaveRecord(ListChangesPath(), f)
}

// quietAt is when each owner's changes have been quiet for quiet: its
// newest change's time plus quiet.
func quietAt(cs []ListChange, quiet time.Duration) map[string]time.Time {
	out := map[string]time.Time{}
	for _, c := range cs {
		if t := c.At.Add(quiet); t.After(out[c.Owner]) {
			out[c.Owner] = t
		}
	}
	return out
}

// TakeQuietListChanges takes out of the file, under the lock, the changes
// of every owner nobody has changed for quiet, in the order made. Once
// taken they're the caller's to tell: no other process sees them. A file
// that can't be written back gives nothing, so nothing is told twice.
func TakeQuietListChanges(quiet time.Duration, now time.Time) ([]ListChange, error) {
	if _, err := os.Stat(ListChangesPath()); errors.Is(err, os.ErrNotExist) {
		return nil, nil // the usual case: nothing waits, and no lock is taken
	}
	unlock, err := lockLists()
	if err != nil {
		return nil, err
	}
	defer unlock()
	f := readListChanges()
	if len(f.Changes) == 0 {
		return nil, nil
	}
	ready := quietAt(f.Changes, quiet)
	var taken, kept []ListChange
	for _, c := range f.Changes {
		if !ready[c.Owner].After(now) {
			taken = append(taken, c)
		} else {
			kept = append(kept, c)
		}
	}
	if len(taken) == 0 {
		return nil, nil
	}
	if len(kept) == 0 {
		err = os.Remove(ListChangesPath())
	} else {
		err = state.SaveRecord(ListChangesPath(), listChangesFile{Changes: kept})
	}
	if err != nil {
		return nil, err
	}
	return taken, nil
}

// ListChangesWaiting is how many changes wait to be told and when the
// first owner's go quiet (zero with none). Read without the lock.
func ListChangesWaiting(quiet time.Duration) (int, time.Time) {
	f := readListChanges()
	var first time.Time
	for _, t := range quietAt(f.Changes, quiet) {
		if first.IsZero() || t.Before(first) {
			first = t
		}
	}
	return len(f.Changes), first
}

// HoldListNotices takes the helper's flock without waiting: false when
// another helper holds it. release lets it go.
func HoldListNotices() (release func(), ok bool) {
	path := ListNoticesLock()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, false
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, false
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil, false
	}
	return func() { f.Close() }, true
}

// NoteListChanged starts the helper after a change was kept, unless one is
// running: that one looks at the file again after letting its lock go, so
// it can't miss a change made while it held it.
func NoteListChanged() {
	release, ok := HoldListNotices()
	if !ok {
		return
	}
	release()
	if err := SpawnListNotifier(); err != nil {
		state.LogActivity("list notices: couldn't start the helper (the TUI's live tick sends them instead): %v", err)
	}
}

// SpawnListNotifier starts `ccs list-notices` detached, so a ccs mcp or a
// TUI that exits within the quiet spell doesn't take the notice with it.
// Stubbed in tests.
var SpawnListNotifier = func() error {
	bin, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(bin, "list-notices")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Dir = "/"
	return proc.StartReaped(cmd) // never Release: that reaps nothing, and a long-running caller collects zombies
}
