package transcript

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestForkedFrom(t *testing.T) {
	path := filepath.Join(t.TempDir(), "b-id.jsonl")
	copied := `{"type":"user","sessionId":"b-id","timestamp":"2024-01-15T10:00:00Z","forkedFrom":{"sessionId":"%","messageUuid":"m"},"message":{"role":"user","content":"hello"}}` + "\n"
	line := func(from string) string {
		return strings.Replace(copied, "%", from, 1)
	}
	own := `{"type":"user","sessionId":"b-id","timestamp":"2024-01-15T11:00:00Z","message":{"role":"user","content":"carry on"}}` + "\n"
	odd := `{"type":"user","sessionId":"b-id","timestamp":"2024-01-15T11:01:00Z","forkedFrom":"w-id","message":{"role":"user","content":"still read"}}` + "\n"
	if err := os.WriteFile(path, []byte(line("old-id")+line("w-id")+own), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := ParseConversationFile(path, time.Time{}, 0)
	if err != nil || c == nil {
		t.Fatal(c, err)
	}
	if c.ForkedFrom != "w-id" {
		t.Errorf("the latest copied line's: %q", c.ForkedFrom)
	}
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(odd)
	f.Close()
	c, err = ParseAppended(c)
	if err != nil {
		t.Fatal(err)
	}
	if c.ForkedFrom != "w-id" || c.Messages[len(c.Messages)-1].Text != "still read" {
		t.Errorf("kept through an append, and an unexpected shape loses only itself: %q %+v", c.ForkedFrom, c.Messages)
	}
}
