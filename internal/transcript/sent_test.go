package transcript

import (
	"testing"
	"time"
)

func TestMessageStatusCodex(t *testing.T) {
	const at = "2026-12-20T10:00:00Z"
	call := func(id string) string {
		return codexLine(at, "response_item", map[string]any{"type": "function_call", "name": "mcp__ccs__send_message", "arguments": `{"to":"worker","text":"sample"}`, "call_id": id})
	}
	result := func(id, msg string) string {
		return codexLine(at, "response_item", map[string]any{"type": "function_call_output", "call_id": id, "output": "Queued " + msg + " for worker"})
	}
	path := writeRolloutLines(t, codexLine(at, "session_meta", map[string]any{"id": "synthetic", "cwd": "/work"}), codexUser(at, "start"), call("a"), call("b"), result("b", "m-1111111111"), result("a", "m-2222222222"))
	c, err := ParseCodexFile(path, time.Time{}, 0)
	if err != nil || c == nil || len(c.Peers) != 2 || c.Peers[0].MessageID != "m-1111111111" || c.Peers[1].MessageID != "m-2222222222" {
		t.Fatal(c, err)
	}
}
