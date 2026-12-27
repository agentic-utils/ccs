package mcp

// Telling a session its list changed (sessions/listnotices.go keeps the
// changes): once an owner's lists have been quiet for listQuiet, its
// changes are taken and each recipient gets one automatic notice: the
// owner, of every change it didn't make itself, and each other assignee,
// of changes to its own items. Only a running session is told; one that
// isn't sees the changes when it next reads the list.

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

const (
	// listQuiet is how long nobody may have changed an owner's lists before
	// its changes are told, so a run of list tool calls is one notice.
	listQuiet = 5 * time.Second
	// listHelperMax is how long `ccs list-notices` keeps going while
	// changes keep coming; the next change or the TUI carries on after.
	listHelperMax = 10 * time.Minute
	listSender    = "ccs lists"
)

// ListNoticeNote opens every list notice.
const ListNoticeNote = "[Automatic notice from ccs lists: someone else changed a list you keep or an item assigned to you. Not typed by the user and not a conversation: there is no one to reply to.]\n\n"

// listNotice is one recipient's notice.
type listNotice struct {
	To   string
	Text string
	N    int // changes told
}

// listNotices turns the changes taken into one notice a recipient: the
// owner hears of every change it didn't make, an assignee (not the owner,
// not the changer) of changes to its items. A tick undone by its own maker
// within the batch is told as neither.
func listNotices(cs []sessions.ListChange) []listNotice {
	cs = cancelToggles(cs)
	type bucket struct {
		owner bool // the recipient's own lists
		lines []string
		ticks []string // owners of items ticked or cancelled, for the reopen hint
		n     int
	}
	buckets := map[string]*bucket{}
	var order []string
	add := func(to string, owner bool, c sessions.ListChange) {
		b := buckets[to]
		if b == nil {
			b = &bucket{owner: owner}
			buckets[to] = b
			order = append(order, to)
		}
		where := c.List
		if !owner {
			where = c.Owner + "'s " + c.List
		}
		line := fmt.Sprintf("- %s %s #%d on %s: %s", c.Who(), c.Verb, c.Item, where, quoteItem(c.Text))
		switch {
		case c.Verb == "cancelled" && c.Detail != "":
			line = fmt.Sprintf("- %s cancelled #%d on %s (%s): %s", c.Who(), c.Item, where, c.Detail, quoteItem(c.Text))
		case c.Verb == "unblocked":
			line = fmt.Sprintf("- #%d on %s is unblocked (%s): %s", c.Item, where, c.Detail, quoteItem(c.Text))
		case c.Detail != "":
			line = fmt.Sprintf("- %s edited #%d on %s: %s", c.Who(), c.Item, where, c.Detail)
		}
		b.lines = append(b.lines, line)
		b.n++
		if (c.Verb == "ticked" || c.Verb == "cancelled") && !slices.Contains(b.ticks, c.Owner) {
			b.ticks = append(b.ticks, c.Owner)
		}
	}
	for _, c := range cs {
		if !c.ByOwner {
			add(c.Owner, true, c)
		}
		for _, a := range c.Assignees {
			if a != c.Owner && a != c.By {
				add(a, false, c)
			}
		}
	}
	var out []listNotice
	for _, to := range order {
		b := buckets[to]
		var t strings.Builder
		if b.owner {
			t.WriteString("Your lists in ccs changed:\n")
		} else {
			t.WriteString("Items assigned to you on other sessions' lists changed:\n")
		}
		t.WriteString(strings.Join(b.lines, "\n"))
		t.WriteString("\n\n")
		if len(b.ticks) > 0 {
			if b.owner {
				t.WriteString("If you disagree with a tick or a cancel, reopen it with list_done (reopen: true) and tell the user why. ")
			} else {
				fmt.Fprintf(&t, "If you disagree with a tick or a cancel, reopen it with list_done (reopen: true, session: %s) and tell the user why. ", strings.Join(b.ticks, " or "))
			}
		}
		t.WriteString("Read the list with list_items.")
		out = append(out, listNotice{To: to, Text: t.String(), N: b.n})
	}
	return out
}

// currentNames puts each change's sessions under the names they run under
// now, by the ids the change and the launch records have, so one renamed
// since is still told.
func currentNames(cs []sessions.ListChange, parents sessions.ParentsFile, running map[string]string) []sessions.ListChange {
	out := slices.Clone(cs)
	for i := range out {
		c := &out[i]
		c.Owner = cmp.Or(running[c.OwnerID], c.Owner)
		c.By = cmp.Or(running[c.ByID], c.By)
		c.Assignees = slices.Clone(c.Assignees)
		for j, a := range c.Assignees {
			c.Assignees[j] = cmp.Or(running[parents.Parents[a].ChildID], a)
		}
	}
	return out
}

// quoteItem is an item's text in a notice, quoted, at most 120 runes.
func quoteItem(s string) string {
	if r := []rune(s); len(r) > 120 {
		s = string(r[:119]) + "…"
	}
	return fmt.Sprintf("%q", s)
}

// cancelToggles drops a tick or a cancel and the reopen right after it (or
// the other way round) of one item by one maker, with nothing else to that item in
// between: a change taken back at once isn't news.
func cancelToggles(cs []sessions.ListChange) []sessions.ListChange {
	type key struct {
		owner, list string
		item        int
	}
	last := map[key]int{} // the last change kept to each item, by index in out
	var out []sessions.ListChange
	for _, c := range cs {
		k := key{c.Owner, c.List, c.Item}
		if i, ok := last[k]; ok && out[i].Who() == c.Who() && out[i].ByID == c.ByID &&
			(closes(out[i].Verb) && c.Verb == "reopened" || out[i].Verb == "reopened" && closes(c.Verb)) {
			out = slices.Delete(out, i, i+1)
			delete(last, k)
			for kk, j := range last {
				if j > i {
					last[kk] = j - 1
				}
			}
			continue
		}
		out = append(out, c)
		last[k] = len(out) - 1
	}
	return out
}

// closes: verb closes an item (ticks it done or cancels it).
func closes(verb string) bool { return verb == "ticked" || verb == "cancelled" }

// errNotRunning: the recipient isn't running, so it isn't told.
var errNotRunning = fmt.Errorf("not running")

// deliverListNotice puts a notice in the recipient's inbox (messages.json)
// and its conversation where its agent has a way in that types nothing:
// a Claude Code session's socket, a Codex session's queue; an agy session
// reads its inbox. Stubbed in tests.
var deliverListNotice = func(to, text string) (string, error) {
	found := github.LiveNamed(to)
	switch len(found) {
	case 0:
		return "", errNotRunning
	case 1:
	default:
		return "", fmt.Errorf("%d running sessions are named %s", len(found), to)
	}
	c := found[0]
	kind := c.Kind
	if kind == "" {
		kind = "claude"
	}
	m := storedMsg{ID: newMsgID(), From: msgParty{ID: "ccs-lists", Name: listSender, Kind: "ccs"}, To: msgParty{ID: c.Session, Name: to, Kind: kind}, At: time.Now(), Text: ListNoticeNote + text}
	how, perr := "", error(nil)
	var wire string
	switch kind {
	case transcript.KindCodex:
		wire = m.noticeWire()
		m.QueueUncertain = true
		m.QueueDigest = transcript.CodexInputDigest(wire)
		if err := beginNotice(m); err != nil {
			return "", fmt.Errorf("could not save list notice before queueing: %w", err)
		}
		if perr = sessions.CodexQueue(c.Session, wire); perr == nil {
			how = "codex queue"
		}
	case transcript.KindAgy:
	default:
		f, err := sessions.ReadSessionFile(c.PID)
		switch {
		case err != nil || f.SessionID != c.Session:
			perr = fmt.Errorf("its session file has changed")
		case f.Socket == "":
			perr = fmt.Errorf("it has no message socket")
		default:
			if _, perr = sessions.SendEnvelope(f.Socket, sessions.PeerToken(c.PID, f.Socket), listSender, ListNoticeNote, text, false); perr == nil {
				how = "socket"
			}
		}
	}
	m.Pushed = how
	m.QueueUncertain = uncertainQueue(kind, perr)
	if kind == transcript.KindCodex {
		if err := recordPush(m.ID, how, m.QueueUncertain, wire); err != nil {
			if how == "" {
				how = "inbox"
			}
			return fmt.Sprintf("%s (could not record dispatch result: %v)", how, err), nil
		}
	} else if err := withMessages(func(s *msgStore) bool { s.Messages = append(s.Messages, m); return true }); err != nil && how == "" {
		return "", fmt.Errorf("not pushed (%v) and not kept in its inbox: %v", perr, err)
	}
	if m.QueueUncertain {
		return "inbox (Codex queue unconfirmed)", nil
	}
	if how == "" {
		how = "inbox"
		if perr != nil {
			how += " (push failed: " + perr.Error() + ")"
		}
	}
	return how, nil
}

// flushMu keeps one flush a process at a time.
var flushMu sync.Mutex

// FlushListNotices tells what's gone quiet, logging every outcome to the
// activity log; it returns how many notices it tried. The TUI's live tick
// and `ccs list-notices` call it.
func FlushListNotices(now time.Time) int {
	if !flushMu.TryLock() {
		return 0
	}
	defer flushMu.Unlock()
	cs, err := sessions.TakeQuietListChanges(listQuiet, now)
	if err != nil {
		state.LogActivity("list notices: couldn't take the waiting changes: %v", err)
		return 0
	}
	if len(cs) == 0 {
		return 0
	}
	notices := listNotices(currentNames(cs, sessions.LoadParents(), sessions.RunningNames()))
	state.LogActivity("list notices: took %d change(s), %d notice(s) to send", len(cs), len(notices))
	for _, n := range notices {
		how, err := deliverListNotice(n.To, n.Text)
		switch {
		case err == errNotRunning:
			state.LogActivity("list notice to %s (%d change(s)): not running, not told", n.To, n.N)
		case err != nil:
			state.LogActivity("list notice to %s (%d change(s)) failed: %v", n.To, n.N, err)
		default:
			stats.Record("mcp.list_notice", "")
			state.LogActivity("list notice to %s (%d change(s)): %s", n.To, n.N, how)
		}
	}
	return len(notices)
}

// listHelperSleep and listHelperNow are the helper's wait and clock;
// stubbed in tests.
var (
	listHelperSleep = time.Sleep
	listHelperNow   = time.Now
)

// RunListNotices is `ccs list-notices`, the detached helper a list change
// starts: while changes wait, it sleeps until the first owner's go quiet
// and tells them. One runs at a time (sessions.HoldListNotices). Before it
// ends it lets the lock go and looks once more, so a change made while it
// held the lock (whose maker started no helper) is never left behind.
func RunListNotices() int {
	release, ok := sessions.HoldListNotices()
	if !ok {
		return 0
	}
	start := listHelperNow()
	for {
		FlushListNotices(listHelperNow())
		n, at := sessions.ListChangesWaiting(listQuiet)
		if n == 0 {
			release()
			if n, _ := sessions.ListChangesWaiting(listQuiet); n == 0 {
				return 0
			}
			if release, ok = sessions.HoldListNotices(); !ok {
				return 0 // another helper has them
			}
			continue
		}
		if listHelperNow().Sub(start) > listHelperMax {
			state.LogActivity("list notices: helper stopping after %s with %d change(s) waiting; the next change or the TUI tells them", listHelperMax, n)
			release()
			return 0
		}
		listHelperSleep(min(max(at.Sub(listHelperNow()), 200*time.Millisecond), listQuiet))
	}
}
