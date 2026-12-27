package mcp

import (
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestServeShowsMarkup(t *testing.T) {
	const code = `<input name="search">`
	v, ok := messageView(transcript.Conversation{Kind: transcript.KindCodex}, transcript.Message{Role: "user", Text: code})
	if !ok || v.Kind != "you" || len(v.Segments) != 1 || v.Segments[0].Text != code {
		t.Fatalf("lost markup: %+v", v)
	}
}

func TestServeShowsShellCommands(t *testing.T) {
	conv := transcript.Conversation{SessionID: "s"}
	var got []string
	for _, text := range []string{"<bash-input>ls</bash-input>", "<bash-stdout>a &lt;b&gt;\nc</bash-stdout><bash-stderr></bash-stderr>"} {
		v, ok := messageView(conv, transcript.Message{Role: "user", Text: text})
		if !ok || strings.Contains(v.Who, "bash-") {
			t.Fatalf("%q: %+v", text, v)
		}
		for _, s := range v.Segments {
			got = append(got, s.Text)
		}
	}
	if all := strings.Join(got, "|"); !strings.Contains(all, "! ls") || !strings.Contains(all, "a <b>\nc") {
		t.Errorf("the command, then its output as printed: %q", all)
	}
}
