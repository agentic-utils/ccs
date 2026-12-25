package mcp

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/decisions"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// decisionTools are the tools agents record their own choices with.
var decisionTools = []map[string]any{{
	"name": "log_decision",
	"description": "Record a choice you made yourself instead of asking the user, once you've made it. This only reports: it never asks you to decide anything you would otherwise have asked about, " +
		"and whether to ask first is up to your own instructions, exactly as without this tool. The bar is a choice the user might reasonably want to know about, not every name or format. " +
		"Don't log what the user decided: ccs saves their answers to your questions itself, and everything logged here is recorded as yours. " +
		"Write for a person who hasn't followed the work. Returns what was recorded, with its id.",
	"inputSchema": map[string]any{
		"type": "object",
		"properties": map[string]any{
			"title":   map[string]any{"type": "string", "description": "the choice in one plain sentence, at most 120 characters, naming what you chose and not the question. Good: \"Kept retries in the job queue, not the caller\". Bad: \"Retry strategy\", \"Fixed #412 per a1b2c3d\""},
			"context": map[string]any{"type": "string", "description": "why it came up, in a sentence or two"},
			"options": map[string]any{"type": "array", "description": "every option you weighed, the chosen one included", "items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"label":       map[string]any{"type": "string", "description": "the option in a few words"},
					"description": map[string]any{"type": "string", "description": "what it means or costs, if the label doesn't say"},
				},
				"required": []string{"label"},
			}},
			"chosen":   map[string]any{"type": "string", "description": "the label of the one you took"},
			"why":      map[string]any{"type": "string", "description": "the reason, in a sentence"},
			"link":     map[string]any{"type": "string", "description": "optional: its PR or ticket address"},
			"replaces": map[string]any{"type": "string", "description": "optional: the id of an earlier decision of an agent's that this one changes"},
		},
		"required": []string{"title", "context", "options", "chosen", "why"},
	},
}}

func init() { mcpTools = append(mcpTools, decisionTools...) }

// logDecisionCall is log_decision: the caller gives the choice, ccs who made
// it and when.
func logDecisionCall(raw json.RawMessage, now time.Time) (string, error) {
	var a struct {
		Title    string             `json:"title"`
		Context  string             `json:"context"`
		Options  []decisions.Option `json:"options"`
		Chosen   string             `json:"chosen"`
		Why      string             `json:"why"`
		Link     string             `json:"link"`
		Replaces string             `json:"replaces"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return "", fmt.Errorf("bad arguments: %v", err)
		}
	}
	c, ok := sessions.CallingSession()
	if !ok {
		return "", errors.New("couldn't tell which session is calling, so there's nobody to record this under")
	}
	cwd, _ := os.Getwd() // ccs mcp runs in its session's folder
	d, added, err := decisions.Log(decisions.Decision{
		Title: a.Title, Context: a.Context, Options: a.Options, Why: a.Why, Link: a.Link, Replaces: a.Replaces,
		At: now.UTC(), Session: c.Name, SessionID: c.ID, Agent: cmp.Or(c.Kind, "claude"),
		Model: transcript.LastModel(c.Kind, c.ID), Cwd: cwd,
	}, a.Chosen)
	if err != nil {
		return "", err
	}
	if !added {
		return fmt.Sprintf("already recorded today, id %s: %s", d.ID, d.Title), nil
	}
	return "recorded as your decision, not the user's:\n" + decisionText(d, "the user"), nil
}

// decisionText is a decision in full; user is what to call the user: "you"
// would be the agent when a tool shows it.
func decisionText(d decisions.Decision, user string) string {
	var b strings.Builder
	who := d.Who()
	if d.By == decisions.ByUser {
		who = user + ", asked by " + cmp.Or(d.Session, "a session")
	}
	fmt.Fprintf(&b, "%s\n  id %s · %s · %s\n", d.Title, d.ID, d.At.Local().Format("2 Jan 2006 15:04"), who)
	if d.Subject != "" {
		fmt.Fprintf(&b, "  about: %s\n", indented(d.Subject))
	}
	if d.Context != "" {
		fmt.Fprintf(&b, "  why it came up: %s\n", indented(d.Context))
	}
	if d.Question != "" {
		fmt.Fprintf(&b, "  asked: %s\n", indented(d.Question))
	}
	for _, o := range d.Options {
		mark := "○"
		if o.Chosen {
			mark = "●"
		}
		fmt.Fprintf(&b, "  %s %s", mark, o.Label)
		if o.Description != "" {
			fmt.Fprintf(&b, ": %s", indented(o.Description))
		}
		b.WriteByte('\n')
	}
	if d.Other != "" {
		fmt.Fprintf(&b, "  ● in their own words: %s\n", indented(d.Other))
	}
	if d.Why != "" {
		fmt.Fprintf(&b, "  why: %s\n", indented(d.Why))
	}
	if d.Link != "" {
		fmt.Fprintf(&b, "  link: %s\n", d.Link)
	}
	if d.Replaces != "" {
		fmt.Fprintf(&b, "  replaces: %s\n", d.Replaces)
	}
	if d.ChangedBy != "" {
		fmt.Fprintf(&b, "  changed since by: %s\n", d.ChangedBy)
	}
	return b.String()
}

func indented(s string) string { return strings.ReplaceAll(s, "\n", "\n    ") }
