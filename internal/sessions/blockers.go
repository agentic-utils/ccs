package sessions

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Blocked items. An open item can say what it waits on: another item (its
// own list's, or another session's todos), a PR, or something outside ccs
// in a few words. A blocked item doesn't count as work to do now: triage
// and the idle nudge skip a session whose open todos are all blocked.
//
// Blockers clear themselves, each with a notice to the item's session: an
// item one when that item is ticked or dropped (sweepBlockers, under the
// lists lock in the same save), a PR one when ccs watch sees it merge or
// close (ClearPRBlockers), and a free-text one after blockerTextKeep, so a
// wait nobody revisits can't hide an item for ever.

// Blocker is one thing an item waits on: an item (ID, on Session's todos, or
// on the item's own list when Session is ""), a PR (its address), or Text.
type Blocker struct {
	Session string `json:"session,omitempty"`
	// SessionID is that session's id as lists.json had it when the blocker
	// was set (its OwnerID), so a /rename since, which moves its lists to
	// the new name, still finds the item instead of reading it as dropped.
	SessionID string    `json:"session_id,omitempty"`
	ID        int       `json:"id,omitempty"`
	PR        string    `json:"pr,omitempty"`
	Text      string    `json:"text,omitempty"`
	At        time.Time `json:"at"` // when it was set
}

const (
	blockersMax     = 10                 // per item
	blockerTextMax  = 80                 // runes in a free-text blocker, when it's set (checkText)
	blockerTextKeep = 7 * 24 * time.Hour // a free-text blocker clears itself this long after it was set
)

var (
	ownItemRef   = regexp.MustCompile(`^#([0-9]{1,6})$`)
	otherItemRef = regexp.MustCompile(`^([A-Za-z0-9._-]{1,64})#([0-9]{1,6})$`)
)

// ParseBlocker reads one blocked_by entry: "#3" (an item on the same list),
// "name#3" (item 3 on session name's todos), a GitHub PR address, or any
// other text (a wait outside ccs, "reviewer approval").
func ParseBlocker(s string, now time.Time) (Blocker, error) {
	s = strings.Join(strings.Fields(transcript.CleanText(s)), " ")
	b := Blocker{At: now.UTC()}
	switch m := otherItemRef.FindStringSubmatch(s); {
	case s == "":
		return b, errors.New("an empty blocker: give #id, session#id, a PR address or a few words")
	case ownItemRef.MatchString(s):
		b.ID, _ = strconv.Atoi(s[1:])
	case m != nil && state.SessionName.MatchString(m[1]):
		b.Session = m[1]
		b.ID, _ = strconv.Atoi(m[2])
	case transcript.PRURL.MatchString(s):
		b.PR = s
	case strings.HasPrefix(s, "https://github.com/") && strings.Contains(s, "/pull/"):
		return b, fmt.Errorf("blocker %q: give a PR as https://github.com/owner/repo/pull/N", s)
	default:
		b.Text = s
	}
	if b.Text == "" && b.PR == "" && b.ID <= 0 {
		return b, fmt.Errorf("blocker %q: an item id starts at 1", s)
	}
	return b, nil
}

// checkText refuses words over blockerTextMax: for a blocker being set, not
// one an item already has.
func (b Blocker) checkText() error {
	if n := utf8.RuneCountInString(b.Text); n > blockerTextMax {
		return fmt.Errorf("blocked_by is %d characters, over %d: say in a few plain words who or what is awaited, and put the detail in notes", n, blockerTextMax)
	}
	return nil
}

// ParseBlockers reads every entry, dropping repeats; nil for none.
func ParseBlockers(in []string, now time.Time) ([]Blocker, error) {
	var out []Blocker
	for _, s := range in {
		b, err := ParseBlocker(s, now)
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(out, b.same) {
			out = append(out, b)
		}
	}
	if len(out) > blockersMax {
		return nil, fmt.Errorf("%d blockers, over %d: keep the ones that matter", len(out), blockersMax)
	}
	return out, nil
}

// same: b and o name the same thing, whenever set.
func (b Blocker) same(o Blocker) bool {
	return b.Session == o.Session && b.ID == o.ID && b.PR == o.PR && b.Text == o.Text
}

// String is the blocker as the tools and ccs show it: #3, name#3, the PR's
// owner/repo#N, or its text in quotes.
func (b Blocker) String() string {
	switch {
	case b.PR != "":
		if m := transcript.PRURL.FindStringSubmatch(b.PR); m != nil {
			return m[1] + "/" + m[2] + "#" + m[3]
		}
		return b.PR
	case b.Text != "":
		return strconv.Quote(b.Text)
	case b.Session != "":
		return fmt.Sprintf("%s#%d", b.Session, b.ID)
	}
	return fmt.Sprintf("#%d", b.ID)
}

// ExpiresAt is when a free-text blocker stops holding. References
// clear on events, so they have no expiry time.
func (b Blocker) ExpiresAt() time.Time {
	if b.Text == "" {
		return time.Time{}
	}
	return b.At.Add(blockerTextKeep)
}

// textExpired: a free-text blocker past blockerTextKeep.
func (b Blocker) textExpired(now time.Time) bool {
	return b.Text != "" && !now.Before(b.ExpiresAt())
}

// Holding is the blockers that still hold at now: all but free text past
// blockerTextKeep (swept on the next save, but never counted meanwhile).
func (t Item) Holding(now time.Time) []Blocker {
	var out []Blocker
	for _, b := range t.BlockedBy {
		if !b.textExpired(now) {
			out = append(out, b)
		}
	}
	return out
}

// Blocked: open and waiting on something that still holds.
func (t Item) Blocked(now time.Time) bool { return t.Open() && len(t.Holding(now)) > 0 }

// BlockedText is "blocked by #3, owner/repo#5", "" when nothing holds.
func (t Item) BlockedText(now time.Time) string {
	h := t.Holding(now)
	if !t.Open() || len(h) == 0 {
		return ""
	}
	names := make([]string, len(h))
	for i, b := range h {
		names[i] = b.String()
	}
	return "blocked by " + strings.Join(names, ", ")
}

// OpenSplit is how many items are open and, of those, how many are blocked.
func (l *List) OpenSplit(now time.Time) (open, blocked int) {
	if l == nil {
		return 0, 0
	}
	for _, t := range l.Items {
		if t.Open() {
			open++
			if t.Blocked(now) {
				blocked++
			}
		}
	}
	return open, blocked
}

// OpenItem identifies a number local to a list kept under an older name.
// Only the primary list can be changed by number alone.
type OpenItem struct {
	Item
	KeptAs string
}

// UnblockedOpen gives the primary list first, then each additional list.
func (l *ListLookup) UnblockedOpen(name, id, kind string, now time.Time) []OpenItem {
	var out []OpenItem
	for i, owner := range l.For(name, id) {
		key := ""
		if i > 0 {
			key = owner.Key
		}
		for _, t := range owner.List(kind).Sorted() {
			if t.Open() && !t.Blocked(now) {
				out = append(out, OpenItem{Item: t, KeptAs: key})
			}
		}
	}
	return out
}

// checkRefs refuses item blockers that name no item: on l (the item's own
// list, self excluded) or on another session's todos as lists.json has them.
func checkRefs(bs []Blocker, l *List, self int, others ListsFile) error {
	for i, b := range bs {
		switch {
		case b.ID == 0:
			continue
		case b.Session == "" && b.ID == self:
			return fmt.Errorf("#%d can't wait on itself", b.ID)
		case b.Session == "":
			if it := l.item(b.ID); it == nil || !it.Open() {
				return fmt.Errorf("%s isn't an open item on this list", b)
			}
		default:
			id := ""
			if others.Sessions[b.Session] == nil {
				id = IDNamed(RunningNames(), b.Session) // its lists may still be under an older name
			}
			_, s := others.Find(b.Session, id)
			if it := s.List(DefaultList).item(b.ID); it == nil || !it.Open() {
				return fmt.Errorf("%s isn't an open item on %s's todos", b, b.Session)
			}
			bs[i].SessionID = s.OwnerID
		}
	}
	return nil
}

// item is the item with id on l, nil if none (or l nil).
func (l *List) itemOrNil(id int) *Item {
	if l == nil {
		return nil
	}
	return l.item(id)
}

// blockerRule says why a blocker has cleared, "" while it holds.
type blockerRule func(owner, kind string, b Blocker) string

// sweepBlockers drops every blocker that has cleared (rule, plus the item
// refs and expired text every sweep checks), from every open item in lf,
// recording an unblocked change for each item so its session hears of it
// (unless it cleared its own blocker, by ticking or dropping its own item).
// Whether anything changed.
func (lf *ListsFile) sweepBlockers(now time.Time, rule blockerRule) bool {
	changed := false
	names := make([]string, 0, len(lf.Sessions))
	for n := range lf.Sessions {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, owner := range names {
		s := lf.Sessions[owner]
		for _, kind := range s.Names() {
			l := s.Lists[kind]
			for i := range l.Items {
				it := &l.Items[i]
				if !it.Open() || len(it.BlockedBy) == 0 {
					continue
				}
				var keep []Blocker
				var why []string
				own := true
				for _, b := range it.BlockedBy {
					w := lf.clearedRef(owner, kind, b)
					if w == "" && b.textExpired(now) {
						w = fmt.Sprintf("%s set over %d days ago, so it no longer counts: set it again if it still holds", b, int(blockerTextKeep.Hours()/24))
					}
					if w == "" && rule != nil {
						w = rule(owner, kind, b)
					}
					if w == "" {
						keep = append(keep, b)
						continue
					}
					why = append(why, w)
					if b.ID == 0 || b.Session != "" && b.Session != owner {
						own = false
					}
				}
				if len(why) == 0 {
					continue
				}
				it.BlockedBy = keep
				changed = true
				detail := strings.Join(why, "; ")
				if len(keep) > 0 {
					detail += "; still " + it.BlockedText(now)
				}
				c := ListChange{At: now.UTC(), Owner: owner, OwnerID: s.OwnerID, List: kind, By: "ccs", ByOwner: own, Detail: detail}
				c.note("unblocked", *it, it.Assignee)
				lf.changes = append(lf.changes, c)
			}
		}
	}
	return changed
}

// clearedRef says why item blocker b of owner's list kind has cleared (its
// item ticked or gone), "" while it holds or b isn't an item blocker.
func (lf *ListsFile) clearedRef(owner, kind string, b Blocker) string {
	if b.ID == 0 {
		return ""
	}
	it := lf.blockerList(owner, kind, b).itemOrNil(b.ID)
	switch {
	case it == nil:
		return b.String() + " was dropped"
	case it.IsCancelled():
		return b.String() + " was cancelled"
	case !it.Open():
		return b.String() + " was ticked done"
	}
	return ""
}

// blockerList is the list item blocker b of owner's list kind names: the
// item's own list, or b.Session's todos, found by the session id recorded
// with it first (its lists move to its new name on a /rename) and then by
// name. nil when there is none.
func (lf *ListsFile) blockerList(owner, kind string, b Blocker) *List {
	if b.Session == "" {
		return lf.Sessions[owner].List(kind)
	}
	if b.SessionID != "" {
		// The set of lists it named first: a session can have two (FindAll).
		if s := lf.Sessions[b.Session]; s != nil && s.OwnerID == b.SessionID {
			if l := s.List(DefaultList); l.itemOrNil(b.ID) != nil {
				return l
			}
		}
		for _, s := range lf.Sessions {
			if s.OwnerID == b.SessionID {
				if l := s.List(DefaultList); l.itemOrNil(b.ID) != nil {
					return l
				}
			}
		}
	}
	return lf.Sessions[b.Session].List(DefaultList)
}

// ClearPRBlockers drops the PR blockers whose PR has ended: ended says
// "merged" or "closed" for a PR known to have, "" otherwise. ccs watch runs
// it after each pass with its state.
func ClearPRBlockers(ended func(pr string) string, now time.Time) error {
	// ended can ask GitHub. Look each PR up once, without holding the
	// lock other sessions need to edit their lists. Never save this copy.
	snapshot, err := LoadListsChecked()
	if state.Unreadable(err) {
		return err
	}
	checked := make(map[string]string)
	cleared := make(map[Blocker]string)
	changed := snapshot.sweepBlockers(now, func(_, _ string, b Blocker) string {
		if b.PR == "" {
			return ""
		}
		end, ok := checked[b.PR]
		if !ok {
			end = ended(b.PR)
			checked[b.PR] = end
		}
		if end == "" {
			return ""
		}
		b.At = b.At.UTC()
		cleared[b] = b.String() + " " + end
		return cleared[b]
	})
	if !changed {
		return nil
	}
	// Replay against the latest lists. A wait removed and set again
	// while the lookup ran has a different At and needs a new check.
	return WithLists(func(lf *ListsFile) bool {
		return lf.sweepBlockers(now, func(_, _ string, b Blocker) string {
			b.At = b.At.UTC()
			return cleared[b]
		})
	})
}

// keepSetAt is bs with each blocker already in was keeping when it was
// first set, so an edit that repeats it doesn't restart a text one's clock.
func keepSetAt(was, bs []Blocker) []Blocker {
	for i, b := range bs {
		if j := slices.IndexFunc(was, b.same); j >= 0 {
			bs[i].At = was[j].At
		}
	}
	return bs
}

// blockersText is bs as String gives each, comma-separated.
func blockersText(bs []Blocker) string {
	names := make([]string, len(bs))
	for i, b := range bs {
		names[i] = b.String()
	}
	return strings.Join(names, ", ")
}
