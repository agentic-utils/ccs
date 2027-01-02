package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
)

func TestDocumentTools(t *testing.T) {
	listSetup(t, sessions.Caller{Name: "writer", ID: "one"}, true)
	file := filepath.Join(t.TempDir(), "design.md")
	if err := os.WriteFile(file, []byte("Design"), 0600); err != nil {
		t.Fatal(err)
	}
	reply, err := listTool(t, "document_add", map[string]any{"path": file, "title": "Design"})
	if err != nil {
		t.Fatal(err)
	}
	ds, err := sessions.CheckDocuments(time.Now())
	if err != nil || len(ds) != 1 || !strings.Contains(reply, ds[0].Path) || !strings.Contains(reply, ds[0].ID) {
		t.Fatal(ds, reply, err)
	}
	args := map[string]any{"id": ds[0].ID}
	if _, err = listTool(t, "document_drop", args); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(file); err != nil {
		t.Fatal(err)
	}
	if _, _, err = sessions.ReadDocument(ds[0].ID); err == nil {
		t.Fatal("still declared")
	}
	sessions.CallingSession = func() (sessions.Caller, bool) { return sessions.Caller{}, false }
	if _, err = listTool(t, "document_add", map[string]any{"path": file, "title": "Design", "session": "writer"}); err == nil {
		t.Fatal("spoofed caller")
	}
}
