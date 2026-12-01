package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// todoTools are the todo list tools: each session's list in todos.json
// (sessions/todos.go), the calling session's own by default.
var todoTools = []map[string]any{
	{
		"name":        "todo_list",
		"description": "Your todo list (as an orchestrator, keep your plan and loose ends here, not in your head): each item with its id, open items first, then a count of the done ones. Pass orchestrator to read another session's list by name; anyone may read any list. Lists are kept by session name, so they survive /clear, a restart and a /rename.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"orchestrator": map[string]any{"type": "string", "description": "whose list, by session name; default your own"},
				"include_done": map[string]any{"type": "boolean", "description": "also list the done items (kept 7 days after they're ticked); default false"},
			},
		},
	},
	{
		"name":        "todo_add",
		"description": "Add an item to your todo list (or, with orchestrator, to the list of a session you're above: your child's, its child's...). Returns its id. Only a list's owner and the sessions above it may change it.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"text":         map[string]any{"type": "string", "description": "the item, one line (at most 500 characters)"},
				"link":         map[string]any{"type": "string", "description": "a PR or ticket address it's about"},
				"assignee":     map[string]any{"type": "string", "description": "the session doing it, by name (usually a child of yours); it may tick this item done itself"},
				"orchestrator": map[string]any{"type": "string", "description": "whose list, by session name; default your own"},
			},
			"required": []string{"text"},
		},
	},
	{
		"name":        "todo_done",
		"description": "Tick an item on your todo list done (reopen: open it again). The owner and the sessions above it may; an item's assignee may tick it done (not reopen it), so a worker finishing its item ticks it on its orchestrator's list, passing orchestrator.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id":           map[string]any{"type": "integer", "description": "the item's id, from todo_list or todo_add"},
				"reopen":       map[string]any{"type": "boolean", "description": "open it again instead; default false"},
				"orchestrator": map[string]any{"type": "string", "description": "whose list, by session name; default your own"},
			},
			"required": []string{"id"},
		},
	},
	{
		"name":        "todo_edit",
		"description": "Change an item on your todo list: its text, link or assignee (those you give; an empty link or assignee clears it). Only the owner and the sessions above it may.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id":           map[string]any{"type": "integer", "description": "the item's id"},
				"text":         map[string]any{"type": "string", "description": "its new text"},
				"link":         map[string]any{"type": "string", "description": "its new link; empty clears it"},
				"assignee":     map[string]any{"type": "string", "description": "its new assignee; empty clears it"},
				"orchestrator": map[string]any{"type": "string", "description": "whose list, by session name; default your own"},
			},
			"required": []string{"id"},
		},
	},
	{
		"name":        "todo_drop",
		"description": "Remove an item from your todo list for good (to finish one, use todo_done). Only the owner and the sessions above it may.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id":           map[string]any{"type": "integer", "description": "the item's id"},
				"orchestrator": map[string]any{"type": "string", "description": "whose list, by session name; default your own"},
			},
			"required": []string{"id"},
		},
	},
}

func init() { mcpTools = append(mcpTools, todoTools...) }

// isTodoTool: name is one of todoTools.
func isTodoTool(name string) bool {
	for _, t := range todoTools {
		if t["name"] == name {
			return true
		}
	}
	return false
}

// todoArgs are every todo tool's arguments.
type todoArgs struct {
	Orchestrator string  `json:"orchestrator"`
	IncludeDone  bool    `json:"include_done"`
	Text         *string `json:"text"`
	Link         *string `json:"link"`
	Assignee     *string `json:"assignee"`
	ID           int     `json:"id"`
	Reopen       bool    `json:"reopen"`
}

// todoCall runs the todo tools for the calling session.
func todoCall(name string, raw json.RawMessage, now time.Time) (string, error) {
	var a todoArgs
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return "", fmt.Errorf("bad arguments: %v", err)
		}
	}
	c, called := sessions.CallingSession()
	actor := sessions.TodoActor{Name: c.Name, ID: c.ID}
	owner := sessions.TodoOwner{Name: strings.TrimSpace(a.Orchestrator)}
	switch {
	case owner.Name == "" && !called:
		return "", errors.New("couldn't tell which session is calling; pass orchestrator")
	case owner.Name == "" && c.Name == "":
		return "", errors.New("this session has no name, and lists are kept by name: /rename it first")
	case owner.Name == "" || owner.Name == c.Name:
		owner = sessions.TodoOwner{Name: c.Name, ID: c.ID}
	}
	if name != "todo_list" && name != "todo_add" && a.ID <= 0 {
		return "", errors.New("id is required: an item's id from todo_list")
	}
	switch name {
	case "todo_list":
		_, l := sessions.LoadTodos().Find(owner.Name, owner.ID)
		return todoListText(owner.Name, l, a.IncludeDone, now), nil
	case "todo_add":
		if a.Text == nil {
			return "", errors.New("text is required")
		}
		t, err := sessions.AddTodo(actor, owner, *a.Text, deref(a.Link), deref(a.Assignee), now)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("added #%d to %s's todo list: %s", t.ID, owner.Name, todoLine(t, now)), nil
	case "todo_done":
		t, err := sessions.TickTodo(actor, owner, a.ID, a.Reopen, now)
		if err != nil {
			return "", err
		}
		verb := "ticked"
		if a.Reopen {
			verb = "reopened"
		}
		return fmt.Sprintf("%s #%d on %s's todo list: %s", verb, t.ID, owner.Name, todoLine(t, now)), nil
	case "todo_edit":
		t, err := sessions.EditTodo(actor, owner, a.ID, sessions.TodoChange{Text: a.Text, Link: a.Link, Assignee: a.Assignee})
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("changed #%d on %s's todo list: %s", t.ID, owner.Name, todoLine(t, now)), nil
	case "todo_drop":
		t, err := sessions.DropTodo(actor, owner, a.ID)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("dropped #%d from %s's todo list: %s", t.ID, owner.Name, t.Text), nil
	}
	return "", fmt.Errorf("unknown tool %q", name)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// todoLine is one item as the tools print it: [ ] or [x], its text, then
// its assignee, link and, once done, when.
func todoLine(t sessions.Todo, now time.Time) string {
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

// todoListText is a list as todo_list prints it.
func todoListText(owner string, l *sessions.TodoList, withDone bool, now time.Time) string {
	open, done := l.OpenCount(), 0
	if l != nil {
		done = len(l.Items) - open
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s's todo list: %d open, %d done\n", owner, open, done)
	for _, t := range l.Sorted() {
		if !t.Open() && !withDone {
			continue
		}
		fmt.Fprintf(&b, "  #%d %s\n", t.ID, todoLine(t, now))
	}
	if open == 0 && (done == 0 || !withDone) {
		b.WriteString("  (nothing open)\n")
	}
	return b.String()
}

// todoName is the name a session's list is kept under: its own name, ""
// when it has none (its list, if any, is then found by its id).
func todoName(c transcript.Conversation) string {
	if c.IsCustomTitle {
		return c.Title
	}
	return ""
}
