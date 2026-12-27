package mcp

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// listTools are the list tools: each session's named lists in lists.json
// (sessions/lists.go), the calling session's own by default.
var listTools = []map[string]any{
	{
		"name":        "list_items",
		"description": "Read one of your lists (todos unless you name another, such as ideas): each item with its id and, in full, its notes, open items first, then counts of the done and the cancelled ones, and the names of your other lists. As an orchestrator, keep your plan and loose ends on your todos list, not in your head. Pass session to read another session's lists by name; anyone may read any list. As an orchestrator, pass tree to see your whole tree's work too: after your own list, the open items on that list of every session below you (your children, their children..., running or closed), grouped by session, each with its id, link and assignee, and whether it has notes (read them with session); act on one with list_done, list_cancel or list_edit, passing its session. Lists are kept by session name, so they survive /clear, a restart and a /rename.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"list":         listProp,
				"all":          map[string]any{"type": "boolean", "description": "every list instead of one; default false"},
				"session":      sessionProp,
				"include_done": map[string]any{"type": "boolean", "description": "also the closed items, done and cancelled (each kept 7 days after it was closed); default false"},
				"tree":         map[string]any{"type": "boolean", "description": "also the open items of every session below this one (launched or adopted, at any depth), grouped by session, saying which are running; default false"},
			},
		},
	},
	{
		"name":        "list_add",
		"description": "Add an item to one of your lists: text is a short title a person can read, notes your own working detail (todos unless you name another; a new name makes the list, at most 10 a session), or, with session, to a list of a session you're above (your child's, its child's...). Returns its id. Set in_progress to true if starting it now. Only a session and the sessions above it may change its lists. Lists are kept by sessions only: ccs shows them to the user but doesn't change them, so the user asks the session. When another session changes a list (you, or an assignee ticking its item), the owner is sent one automatic notice once nobody has changed its lists for 5 seconds, and an item's assignee hears of changes to its item; a session that isn't running sees them when it next reads the list.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"text":        map[string]any{"type": "string", "description": "the item's title: one plain sentence saying what will be done or checked, and for what, at most 120 characters (longer is refused). A person reads it at a glance in ccs without having followed the work, so no commit ids, Slack ids or timestamps, and no bare PR number in place of what the PR does; the detail goes in notes. Bad: \"infra#12, #15 and app-values#40: approved, clean at 15:35, Sam merges #12 then #40\". Good: \"Confirm the three registry changes go live after Sam merges them\""},
				"notes":       map[string]any{"type": "string", "description": notesText},
				"link":        map[string]any{"type": "string", "description": "a PR or ticket address it's about"},
				"assignee":    map[string]any{"type": "string", "description": "the session doing it, by name (usually a child of yours); it may tick this item done itself"},
				"in_progress": progressProp,
				"blocked_by":  blockedByProp,
				"list":        listProp,
				"session":     sessionProp,
			},
			"required": []string{"text"},
		},
	},
	{
		"name":        "list_done",
		"description": "Tick an item done: the work it names was done (if it no longer needs doing, list_cancel it instead). With reopen, open a done or cancelled item again. The list's session and the sessions above it may; an item's assignee may tick it done, so a worker finishing its item ticks it on its orchestrator's list, passing session, and may reopen it when another session closed it, never one it closed itself. If you disagree with a tick or a cancel you're told of, reopen it and tell the user why.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id":      map[string]any{"type": "integer", "description": "the item's id, from list_items or list_add"},
				"reopen":  map[string]any{"type": "boolean", "description": "open it again instead, whether it was done or cancelled; default false"},
				"list":    listProp,
				"session": sessionProp,
			},
			"required": []string{"id"},
		},
	},
	{
		"name":        "list_cancel",
		"description": "Cancel an item: close it without it being done, because it's no longer needed or another item or PR superseded it; say why in reason. It stays on the list, marked cancelled, for 7 days, as a done item does, and list_done with reopen opens it again. Use list_done when the work was done, and list_drop only for an item added by mistake. The same sessions may cancel an item as may tick it: the list's session, the sessions above it and the item's assignee.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id":      map[string]any{"type": "integer", "description": "the item's id, from list_items or list_add"},
				"reason":  map[string]any{"type": "string", "description": "why, short and optional (at most 200 characters), such as \"superseded by #592\""},
				"list":    listProp,
				"session": sessionProp,
			},
			"required": []string{"id"},
		},
	},
	{
		"name":        "list_edit",
		"description": "Set in_progress to true when starting or resuming an item, false when pausing. Change its text (the title), notes, link, assignee or what blocks it (those you give; empty notes, link or assignee clears it, and blocked_by [] unblocks it). Mark a todo blocked when it can't move until something else happens (another item, a PR, a reviewer), so it isn't counted as work you're sitting on. Only the list's session and the sessions above it may.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id":          map[string]any{"type": "integer", "description": "the item's id"},
				"text":        map[string]any{"type": "string", "description": "its new title, written as list_add's text is: one plain sentence for a person, at most 120 characters, the detail in notes"},
				"notes":       map[string]any{"type": "string", "description": "its new notes, replacing the old ones whole; empty clears them. " + notesText},
				"link":        map[string]any{"type": "string", "description": "its new link; empty clears it"},
				"assignee":    map[string]any{"type": "string", "description": "its new assignee; empty clears it"},
				"in_progress": progressProp,
				"blocked_by":  blockedByProp,
				"list":        listProp,
				"session":     sessionProp,
			},
			"required": []string{"id"},
		},
	},
	{
		"name":        "list_drop",
		"description": "Remove an item for good, leaving no record: only for one added by mistake. To close one, use list_done when it was done and list_cancel when it's no longer needed or was superseded. Only the list's session and the sessions above it may.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id":      map[string]any{"type": "integer", "description": "the item's id"},
				"list":    listProp,
				"session": sessionProp,
			},
			"required": []string{"id"},
		},
	},
}

var progressProp = map[string]any{"type": "boolean", "description": "true while actually working on this item, false to put it back in the queue. Blocking, reassigning or closing clears it. Clear blockers in the same edit to resume."}

// blockedByProp is list_add's and list_edit's blocked_by.
var blockedByProp = map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "what the item waits on, so it doesn't count as work to do now: \"#3\" (an open item on the same list), \"name#3\" (an open item on session name's todos, e.g. a reviewer's or your parent's), a PR address (https://github.com/owner/repo/pull/N), or a few plain words, at most 80 characters, on who or what is awaited outside ccs, with the detail in notes (bad: \"C0123 thread 1700000000.0001, S. to ack 4f2a9c1 after 15:35\"; good: \"Sam's approval of the registry change\"). Each clears itself: an item when it's ticked, cancelled or dropped, a PR when it merges or closes, words after 7 days (set them again if still true); you're told when one clears. On list_edit it replaces the item's blockers; [] clears them. While every open todo of yours is blocked, triage calls you waiting_on_external and ccs watch neither reports you stalled nor nudges you"}

// notesText is what notes are for, in list_add's and list_edit's schema.
const notesText = "your working detail behind the title, for you after a compaction or restart: ids, commits, steps, thread links, times; line breaks are kept, at most 4000 characters. list_items gives it back in full; the user sees it only under the item they highlight"

var (
	listProp    = map[string]any{"type": "string", "description": "which list: todos (the default), ideas, or any short lower-case name"}
	sessionProp = map[string]any{"type": "string", "description": "whose lists, by session name; default your own"}
)

// listAliases are the first release's todo tools, still answered (not
// listed) as their list_ tool, so a session that learnt them keeps working.
var listAliases = map[string]string{
	"todo_list": "list_items",
	"todo_add":  "list_add",
	"todo_done": "list_done",
	"todo_edit": "list_edit",
	"todo_drop": "list_drop",
}

func init() { mcpTools = append(mcpTools, listTools...) }

// isListTool: name is one of listTools or an alias of one.
func isListTool(name string) bool {
	if _, ok := listAliases[name]; ok {
		return true
	}
	for _, t := range listTools {
		if t["name"] == name {
			return true
		}
	}
	return false
}

// listArgs are every list tool's arguments; orchestrator is the first
// release's name for session.
type listArgs struct {
	Session      string    `json:"session"`
	Orchestrator string    `json:"orchestrator"`
	List         string    `json:"list"`
	All          bool      `json:"all"`
	IncludeDone  bool      `json:"include_done"`
	Tree         bool      `json:"tree"`
	Text         *string   `json:"text"`
	Notes        *string   `json:"notes"`
	Link         *string   `json:"link"`
	Assignee     *string   `json:"assignee"`
	ID           int       `json:"id"`
	Reopen       bool      `json:"reopen"`
	Reason       string    `json:"reason"`
	InProgress   *bool     `json:"in_progress"`
	BlockedBy    *[]string `json:"blocked_by"`
}

// listCall runs the list tools for the calling session.
func listCall(name string, raw json.RawMessage, now time.Time) (string, error) {
	if to, ok := listAliases[name]; ok {
		name = to
	}
	var a listArgs
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return "", fmt.Errorf("bad arguments: %v", err)
		}
	}
	c, called := sessions.CallingSession()
	actor := sessions.ListActor{Name: c.Name, ID: c.ID}
	owner := sessions.ListOwner{Name: strings.TrimSpace(cmp.Or(a.Session, a.Orchestrator))}
	switch {
	case owner.Name == "" && !called:
		return "", errors.New("couldn't tell which session is calling; pass session")
	case owner.Name == "" && c.Name == "":
		return "", errors.New("this session has no name, and lists are kept by name: /rename it first")
	case owner.Name == "" || owner.Name == c.Name:
		owner = sessions.ListOwner{Name: c.Name, ID: c.ID}
	}
	var running map[string]string
	if owner.ID == "" || name == "list_items" && a.Tree {
		running = sessions.RunningNames()
	}
	if owner.ID == "" { // another session: its lists may still be under an older name
		owner.ID = sessions.IDNamed(running, owner.Name)
	}
	owner.List = a.List
	kind := cmp.Or(strings.ToLower(strings.TrimSpace(a.List)), sessions.DefaultList)
	if name != "list_items" && name != "list_add" && a.ID <= 0 {
		return "", errors.New("id is required: an item's id from list_items")
	}
	switch name {
	case "list_items":
		lf := sessions.LoadLists()
		var all []sessions.OwnedLists
		if running == nil {
			all = lf.Lookup().For(owner.Name, owner.ID)
		} else {
			all = lf.OwnedBy(owner.Name, owner.ID, running)
		}
		var s *sessions.SessionLists
		if len(all) > 0 {
			s = all[0].SessionLists
		}
		out := listsText(owner.Name, s, kind, a.All, a.IncludeDone, now)
		if len(all) > 1 {
			if running == nil {
				running = sessions.RunningNames()
			}
			for _, o := range all[1:] {
				hint := fmt.Sprintf("pass session %q for these", o.Key)
				for id, n := range running {
					if n == o.Key && id != owner.ID {
						hint = fmt.Sprintf("%q now belongs to another session. Do not edit by this name or by number alone", o.Key)
						break
					}
				}
				out += fmt.Sprintf("\n%s also has lists kept under its older name (%s):\n", owner.Name, hint) + listsText(o.Key, o.SessionLists, kind, a.All, a.IncludeDone, now)
			}
		}
		if a.Tree {
			treeKind := kind
			if a.All {
				treeKind = ""
			}
			out += "\n" + treeText(owner.Name, owner.ID, treeKind, now, lf, running)
		}
		return out, nil
	case "list_add":
		if a.Text == nil {
			return "", errors.New("text is required")
		}
		t, err := sessions.AddItemWith(actor, owner, sessions.ItemChange{Text: a.Text, Notes: a.Notes, Link: a.Link, Assignee: a.Assignee, BlockedBy: a.BlockedBy, InProgress: a.InProgress}, now)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("added #%d to %s's %s: %s", t.ID, owner.Name, kind, itemLine(t, now)), nil
	case "list_done":
		t, err := sessions.TickItem(actor, owner, a.ID, a.Reopen, now)
		if err != nil {
			return "", err
		}
		verb := "ticked"
		if a.Reopen {
			verb = "reopened"
		}
		return fmt.Sprintf("%s #%d on %s's %s: %s", verb, t.ID, owner.Name, kind, itemLine(t, now)), nil
	case "list_cancel":
		t, err := sessions.CancelItem(actor, owner, a.ID, a.Reason, now)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("cancelled #%d on %s's %s: %s", t.ID, owner.Name, kind, itemLine(t, now)), nil
	case "list_edit":
		t, err := sessions.EditItem(actor, owner, a.ID, sessions.ItemChange{Text: a.Text, Notes: a.Notes, Link: a.Link, Assignee: a.Assignee, BlockedBy: a.BlockedBy, InProgress: a.InProgress})
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("changed #%d on %s's %s: %s", t.ID, owner.Name, kind, itemLine(t, now)), nil
	case "list_drop":
		t, err := sessions.DropItem(actor, owner, a.ID)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("dropped #%d from %s's %s: %s", t.ID, owner.Name, kind, t.Text), nil
	}
	return "", fmt.Errorf("unknown tool %q", name)
}

// itemLine is itemTitle, saying "has notes" when it has some: for a tool's
// answer and the tree, where the notes themselves would be too much.
func itemLine(t sessions.Item, now time.Time) string {
	if t.Notes == "" {
		return itemTitle(t, now)
	}
	return itemTitle(t, now) + " · has notes"
}

// itemFull is itemTitle with its notes in full under it, each line indented
// past the items' ids, so none reads as an item.
func itemFull(t sessions.Item, now time.Time) string {
	if t.Notes == "" {
		return itemTitle(t, now)
	}
	return itemTitle(t, now) + "\n      notes: " + strings.ReplaceAll(t.Notes, "\n", "\n        ")
}

// itemTitle is one item as the tools print it: ☐, ☒ or ⊘ (Item.Box), its
// text, then its assignee, link and, once closed, when, by whom when known
// and a cancel's reason.
func itemTitle(t sessions.Item, now time.Time) string {
	parts := []string{t.Box() + " " + t.Text}
	if t.Working(now) {
		parts = append(parts, "in progress")
	}
	if t.Assignee != "" {
		parts = append(parts, "→ "+t.Assignee)
	}
	if t.Link != "" {
		parts = append(parts, t.Link)
	}
	if b := t.BlockedText(now); b != "" {
		parts = append(parts, b)
	}
	if !t.Open() {
		verb := "done"
		if t.IsCancelled() {
			verb = "cancelled"
		}
		closed := verb + " " + transcript.FormatAgo(t.Done.Format(time.RFC3339), now)
		if t.IsCancelled() && t.DoneBy != "" {
			closed += " by " + t.DoneBy
		}
		if t.IsCancelled() && t.CancelReason != "" {
			closed += ": " + t.CancelReason
		}
		parts = append(parts, closed)
	}
	return strings.Join(parts, " · ")
}

// listsText is what list_items prints: the list kind (every list with all),
// then the session's other lists by name with their open counts.
func listsText(owner string, s *sessions.SessionLists, kind string, all, withDone bool, now time.Time) string {
	var b strings.Builder
	kinds := []string{kind}
	if all {
		kinds = s.Names()
		if len(kinds) == 0 {
			fmt.Fprintf(&b, "%s has no lists\n", owner)
		}
	}
	for i, k := range kinds {
		if i > 0 {
			b.WriteString("\n")
		}
		l := s.List(k)
		open, blocked := l.OpenSplit(now)
		done, cancelled := l.ClosedCounts()
		openText := fmt.Sprintf("%d open", open)
		if blocked > 0 {
			openText += fmt.Sprintf(" (%d blocked)", blocked)
		}
		closedText := fmt.Sprintf("%d done", done)
		if cancelled > 0 {
			closedText += fmt.Sprintf(", %d cancelled", cancelled)
		}
		fmt.Fprintf(&b, "%s's %s: %s, %s\n", owner, k, openText, closedText)
		for _, t := range l.Sorted() {
			if !t.Open() && !withDone {
				continue
			}
			fmt.Fprintf(&b, "  #%d %s\n", t.ID, itemFull(t, now))
		}
		if open == 0 && (done+cancelled == 0 || !withDone) {
			b.WriteString("  (nothing open)\n")
		}
	}
	if !all {
		var others []string
		for _, k := range s.Names() {
			if k != kind {
				others = append(others, fmt.Sprintf("%s (%d open)", k, s.List(k).OpenCount()))
			}
		}
		if len(others) > 0 {
			fmt.Fprintf(&b, "other lists: %s\n", strings.Join(others, ", "))
		}
	}
	return b.String()
}

// listName is the name a session's lists are kept under: its own name, ""
// when it has none (its lists, if any, are then found by its id).
func listName(c transcript.Conversation) string {
	if c.IsCustomTitle {
		return c.Title
	}
	return ""
}

// treeSessionsMax and treeItemsMax cap list_items' tree: the sessions and
// the items it prints, so a large tree's answer stays readable; what's cut
// is counted, and readable with session.
const (
	treeSessionsMax = 30
	treeItemsMax    = 120
)

// treeText is list_items' tree part: the open items on list kind ("" every
// list) of each session below owner, grouped by session with whether it
// runs and where it sits, capped, saying what was cut.
func treeText(owner, ownerID, kind string, now time.Time, lists sessions.ListsFile, running map[string]string) string {
	parents := sessions.LoadParents()
	below := parents.Descendants(owner, ownerID, running)
	what := kind
	if kind == "" {
		what = "lists"
	}
	if len(below) == 0 {
		return fmt.Sprintf("below %s: no sessions (none launched or adopted under it)\n", owner)
	}
	groups := lists.TreeOpen(parents, owner, ownerID, kind, running)
	live := 0
	for _, d := range below {
		if d.Running {
			live++
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "below %s: %s (%d running); open items on their %s:\n", owner, plural(len(below), "session"), live, what)
	if len(groups) == 0 {
		b.WriteString("  (nothing open)\n")
		return b.String()
	}
	withItems := map[string]bool{}
	shownSessions, shownItems, cutItems := map[string]bool{}, 0, 0
	cutSessions := map[string]bool{}
	for _, g := range groups {
		withItems[g.Name] = true
		if shownItems >= treeItemsMax || !shownSessions[g.Name] && len(shownSessions) >= treeSessionsMax {
			cutItems += len(g.Items)
			cutSessions[g.Name] = true
			continue
		}
		shownSessions[g.Name] = true
		state := "closed"
		if g.Running {
			state = "running"
		}
		where := "child"
		if g.Depth > 1 {
			where = "under " + g.Parent
		}
		list := g.List
		if g.KeptAs != "" {
			list += fmt.Sprintf(" kept under its older name (session %q)", g.KeptAs)
		}
		fmt.Fprintf(&b, "\n%s (%s, %s) · %s: %d open\n", g.Name, state, where, list, len(g.Items))
		for _, t := range g.Items {
			if shownItems >= treeItemsMax {
				cutItems++
				cutSessions[g.Name] = true
				continue
			}
			shownItems++
			fmt.Fprintf(&b, "  #%d %s\n", t.ID, itemLine(t, now))
		}
	}
	if cutItems > 0 {
		names := slices.Sorted(maps.Keys(cutSessions))
		fmt.Fprintf(&b, "\ncut: %s on %s (at most %d items and %d sessions are shown); read them with list_items and session\n", plural(cutItems, "more open item"), strings.Join(names, ", "), treeItemsMax, treeSessionsMax)
	}
	if n := len(below) - len(withItems); n > 0 {
		fmt.Fprintf(&b, "%s below with nothing open\n", plural(n, "more session"))
	}
	b.WriteString("act on an item with list_done, list_cancel or list_edit, passing its session and id\n")
	return b.String()
}
