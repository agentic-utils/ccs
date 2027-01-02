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
	m := model{filtered: []listItem{{conv: c}}, sentLabels: map[string]string{"m-0123456789": "socket 10:00:00"}, width: 120, height: 40}
	term, _, _, ok := m.previewInput()
	if !ok {
		t.Fatal("no preview")
	}
	var web webSnap
	m.webSessionSnap(&web)
	server := webServer{prev: &previewCache{}}
	page := server.page(&web, 120, 40, nil)
	if got := strings.Join(page.Body, " "); !strings.Contains(got, "socket 10:00:00") {
		t.Fatal(got)
	}
	for _, v := range []transcript.Conversation{term, *web.conv} {
		if got := strings.Join(buildPreviewLines(v, "", 120), " "); !strings.Contains(got, "socket 10:00:00") || strings.Contains(got, "arrived") {
			t.Fatal(got)
		}
	}
}
