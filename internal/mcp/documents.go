package mcp

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/agentic-utils/ccs/internal/sessions"
)

func init() {
	for _, t := range []struct {
		name, desc string
		fields     []string
	}{
		{"document_add", "Declare a Markdown plan, design, review or report you wrote for the user to read in ^O Documents. Never declare scratch notes or files they didn't ask for. Give an absolute .md or .markdown path and a short title. Repeating a path updates its title.", []string{"path", "title"}},
		{"document_drop", "Remove your declaration by the id from document_add. Leaves the file alone.", []string{"id"}},
	} {
		props := map[string]any{}
		for _, k := range t.fields {
			props[k] = map[string]string{"type": "string"}
		}
		mcpTools = append(mcpTools, map[string]any{"name": t.name, "description": t.desc, "inputSchema": map[string]any{"type": "object", "properties": props, "required": t.fields, "additionalProperties": false}})
	}
}

func documentCall(name string, raw json.RawMessage) (string, error) {
	var a struct{ Path, Title, ID string }
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", err
	}
	c, ok := sessions.CallingSession()
	if !ok || c.Name == "" || c.ID == "" {
		return "", errors.New("need a named calling session")
	}
	owner := sessions.ListActor{Name: c.Name, ID: c.ID}
	if name == "document_drop" {
		if err := sessions.DropDocument(owner, a.ID); err != nil {
			return "", err
		}
		return "Declaration removed. File unchanged.", nil
	}
	d, err := sessions.AddDocument(owner, a.Path, a.Title)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Declared %s at %s (id %s)", d.Title, d.Path, d.ID), nil
}
