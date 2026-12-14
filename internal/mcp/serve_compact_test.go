package mcp

import (
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// ccs serve draws a compaction's summary as the preview does: one folded
// note, never a "You" bubble.
func TestServeFoldsCompactSummary(t *testing.T) {
	conv := transcript.Conversation{Messages: []transcript.Message{
		{Role: transcript.RoleCompact, Text: "This session is being continued from a previous conversation. Secret quokka details.", Ts: "2026-11-03T10:00:00Z"},
		{Role: "user", Text: "carry on", Ts: "2026-11-03T10:01:00Z"},
	}}
	views := messageViews(conv, 0, len(conv.Messages))
	var note *msgView
	for i := range views {
		if views[i].Kind == "note" && views[i].Who == "compacted" {
			note = &views[i]
		}
		for _, s := range views[i].Segments {
			if strings.Contains(s.Text, "quokka") {
				t.Errorf("the summary's body stays folded: %+v", views[i])
			}
		}
		if views[i].Kind == "you" && strings.Contains(views[i].Summary+views[i].Who, "continued") {
			t.Errorf("never drawn as typed by you: %+v", views[i])
		}
	}
	if note == nil {
		t.Errorf("one compacted note: %+v", views)
	}
}
