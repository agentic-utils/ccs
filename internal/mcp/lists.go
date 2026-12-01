package mcp

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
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
		"description": "Read one of your lists (todos unless you name another, such as ideas): each item with its id, open items first, then a count of the done ones, and the names of your other lists. As an orchestrator, keep your plan and loose ends on your todos list, not in your head. Pass session to read another session's lists by name; anyone may read any list. Lists are kept by session name, so they survive /clear, a restart and a /rename.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"list":         listProp,
				"all":          map[string]any{"type": "boolean", "description": "every list instead of one; default false"},
				"session":      sessionProp,
				"include_done": map[string]any{"type": "boolean", "description": "also the done items (kept 7 days after they're ticked); default false"},
			},
		},
	},
	{
		"name":        "list_add",
		"description": "Add an item to one of your lists (todos unless you name another; a new name makes the list, at most 10 a session), or, with session, to a list of a session you're above (your child's, its child's...). Returns its id. Only a session and the sessions above it may change its lists.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"text":     map[string]any{"type": "string", "description": "the item, one line (at most 500 characters)"},
				"link":     map[string]any{"type": "string", "description": "a PR or ticket address it's about"},
				"assignee": map[string]any{"type": "string", "description": "the session doing it, by name (usually a child of yours); it may tick this item done itself"},
				"list":     listProp,
				"session":  sessionProp,
			},
			"required": []string{"text"},
		},
	},
	{
		"name":        "list_done",
		"description": "Tick an item done (reopen: open it again). The list's session and the sessions above it may; an item's assignee may tick it done (not reopen it), so a worker finishing its item ticks it on its orchestrator's list, passing session.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id":      map[string]any{"type": "integer", "description": "the item's id, from list_items or list_add"},
				"reopen":  map[string]any{"type": "boolean", "description": "open it again instead; default false"},
				"list":    listProp,
				"session": sessionProp,
			},
			"required": []string{"id"},
		},
	},
	{
		"name":        "list_edit",
		"description": "Change an item: its text, link or assignee (those you give; an empty link or assignee clears it). Only the list's session and the sessions above it may.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id":       map[string]any{"type": "integer", "description": "the item's id"},
				"text":     map[string]any{"type": "string", "description": "its new text"},
				"link":     map[string]any{"type": "string", "description": "its new link; empty clears it"},
				"assignee": map[string]any{"type": "string", "description": "its new assignee; empty clears it"},
				"list":     listProp,
				"session":  sessionProp,
			},
			"required": []string{"id"},
		},
	},
	{
		"name":        "list_drop",
		"description": "Remove an item for good (to finish one, use list_done). Only the list's session and the sessions above it may.",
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
	Session      string  `json:"session"`
	Orchestrator string  `json:"orchestrator"`
	List         string  `json:"list"`
	All          bool    `json:"all"`
	IncludeDone  bool    `json:"include_done"`
	Text         *string `json:"text"`
	Link         *string `json:"link"`
	Assignee     *string `json:"assignee"`
	ID           int     `json:"id"`
	Reopen       bool    `json:"reopen"`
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
	owner.List = a.List
	kind := cmp.Or(strings.ToLower(strings.TrimSpace(a.List)), sessions.DefaultList)
	if name != "list_items" && name != "list_add" && a.ID <= 0 {
		return "", errors.New("id is required: an item's id from list_items")
	}
	switch name {
	case "list_items":
		_, s := sessions.LoadLists().Find(owner.Name, owner.ID)
		return listsText(owner.Name, s, kind, a.All, a.IncludeDone, now), nil
	case "list_add":
		if a.Text == nil {
			return "", errors.New("text is required")
		}
		t, err := sessions.AddItem(actor, owner, *a.Text, deref(a.Link), deref(a.Assignee), now)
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
	case "list_edit":
		t, err := sessions.EditItem(actor, owner, a.ID, sessions.ItemChange{Text: a.Text, Link: a.Link, Assignee: a.Assignee})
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

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// itemLine is one item as the tools print it: [ ] or [x], its text, then
// its assignee, link and, once done, when.
func itemLine(t sessions.Item, now time.Time) string {
	box := "[ ]"
	if !t.Open() {
		box = "[x]"
	}
	parts := []string{box + " " + t.Text}
	if t.Assignee != "" {
		parts = append(parts, "→ "+t.Assignee)
	}
	if t.Link != "" {
		parts = append(parts, t.Link)
	}
	if !t.Open() {
		parts = append(parts, "done "+transcript.FormatAgo(t.Done.Format(time.RFC3339), now))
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
		open, done := l.OpenCount(), 0
		if l != nil {
			done = len(l.Items) - open
		}
		fmt.Fprintf(&b, "%s's %s: %d open, %d done\n", owner, k, open, done)
		for _, t := range l.Sorted() {
			if !t.Open() && !withDone {
				continue
			}
			fmt.Fprintf(&b, "  #%d %s\n", t.ID, itemLine(t, now))
		}
		if open == 0 && (done == 0 || !withDone) {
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
