package mcp

import (
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestCodexDisplayLabels(t *testing.T) {
	peer := messageNote(storedMsg{ID: "m-123", From: msgParty{Kind: "codex", Name: "worker"}}) + "Ready?"
	for _, tt := range []struct{ role, text, phone, read string }{
		{"user", peer, "From worker", "From worker"},
		{"user", ListNoticeNote + "Changed", "From ccs lists", "From ccs lists"},
		{"user", "[Message m-123] Ready?", "You", "User"},
		{"assistant", "Yes", "Codex", "Codex"},
	} {
		m := transcript.Message{Role: tt.role, Text: tt.text}
		c := transcript.Conversation{Kind: transcript.KindCodex, Messages: []transcript.Message{m}}
		v, ok := messageView(c, m)
		var b strings.Builder
		writeEntry(&b, c, readEntry{msg: 0}, 1)
		if !ok || v.Who != tt.phone || !strings.Contains(b.String(), tt.read+":\n"+tt.text) || c.Messages[0].Role != tt.role {
			t.Errorf("want %s / %s, got %q / %q", tt.phone, tt.read, v.Who, b.String())
		}
	}
}
