package tui

import (
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestMessageStatusPreviews(t *testing.T) {
	c := transcript.Conversation{SessionID: "sender"}
	transcript.ParseLine(&c, []byte(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"call","name":"mcp__ccs__send_message","input":{"to":"worker","text":"sample"}}]}}`))
	transcript.ParseLine(&c, []byte(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call","content":"Sent m-0123456789 to worker"}]}}`))
	if !c.HasSends {
		t.Fatal("missing send")
	}
	server := webServer{prev: &previewCache{}}
	for _, label := range []string{"queued 12:01", "✓ arrived 12:01", "read 12:02", "answered 12:03", ""} {
		m := model{filtered: []listItem{{conv: c}}, width: 120, height: 40}
		want := "To worker"
		if label != "" {
			m.sentLabels = map[string]string{"m-0123456789": label}
			want += " · " + label
		}
		term, _, _, ok := m.previewInput()
		if !ok {
			t.Fatal("no preview")
		}
		var web webSnap
		m.webSessionSnap(&web)
		page := server.page(&web, 120, 40, nil)
		for surface, lines := range map[string][]string{"terminal": buildPreviewLines(term, "", 120), "browser": page.Body} {
			got := strings.Join(lines, " ")
			if !strings.Contains(got, want) || strings.Contains(got, "unknown") || label == "" && strings.Contains(got, "worker ·") {
				t.Errorf("%s want %q in %q", surface, want, got)
			}
		}
	}
}
