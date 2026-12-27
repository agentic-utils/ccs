package sessions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWrapReplyIsCompleteAndForThisNotice(t *testing.T) {
	const notice = "Wrap up (notice 1234)"
	line := func(role, reason, text string) string {
		b, err := json.Marshal(map[string]any{"sessionId": "mine", "type": role, "message": map[string]any{"id": "r1", "role": role, "stop_reason": reason, "content": []map[string]string{{"type": "text", "text": text}}}})
		if err != nil {
			t.Fatal(err)
		}
		return string(b) + "\n"
	}
	request := line("user", "", "Another Claude session sent a message:\n<cross-session-message from-name=\"ccs close\">\n"+CloseNote+notice+"\n</cross-session-message>")
	answer := line("assistant", "end_turn", "All done.")
	note := line("assistant", "end_turn", "One file remains.")
	partial := line("assistant", "", "Provisional.")
	stop := "{\"type\":\"system\",\"subtype\":\"turn_duration\"}\n"
	queue := "{\"type\":\"queue-operation\",\"operation\":\"enqueue\"}\n"
	envelope := "<cross-session-message from-name=\"ccs close\">\n" + CloseNote + notice + "\n</cross-session-message>"
	attached, err := json.Marshal(map[string]any{"type": "attachment", "sessionId": "mine", "attachment": map[string]any{"type": "queued_command", "prompt": envelope, "commandMode": "prompt", "isMeta": true}})
	if err != nil {
		t.Fatal(err)
	}
	consumed := string(attached) + "\n"
	attachment := "{\"type\":\"attachment\",\"attachment\":{\"type\":\"queued_command\"}}\n"
	busy := "{\"type\":\"call-started\"}\n"
	tool := "{\"type\":\"user\",\"sessionId\":\"mine\",\"message\":{\"role\":\"user\",\"content\":[{\"type\":\"tool_result\"}]}}\n"
	image := strings.Replace(tool, "tool_result", "image", 1)
	for _, c := range []struct{ what, lines, want string }{
		{"answer", request + answer, "All done."},
		{"notice during a turn", queue + consumed + answer, "All done."},
		{"wrong attachment", strings.ReplaceAll(consumed, "1234", "4567") + answer, ""},
		{"queued only", queue + answer, ""},
		{"late prompt", request + answer + consumed, ""},
		{"old format", request + partial + stop, "Provisional."},
		{"same reply split", request + note + answer + stop, "One file remains.\nAll done."},
		{"tool during wrap", request + line("assistant", "tool_use", "Checking") + tool + answer, "All done."},
		{"new input", request + answer + line("user", "", "keep going"), ""},
		{"interrupted", request + line("assistant", "max_tokens", "pending") + stop, ""},
		{"tool not complete", request + answer + tool, ""},
		{"unexpected input", request + answer + image, ""},
		{"early answer", answer + request, ""},
		{"wrong session", request + strings.ReplaceAll(answer, "mine", "other"), ""},
		{"wrong notice", strings.ReplaceAll(request, "1234", "3210") + answer, ""},
		{"missing", request, ""},
		{"new queue", request + answer + queue, ""},
		{"new attachment", request + answer + attachment, ""},
		{"new call", request + answer + busy, ""},
		{"no completion", request + partial, ""},
		{"invalid", request + answer + "{\n", ""},
	} {
		t.Run(c.what, func(t *testing.T) {
			got, err := readWrapReply(strings.NewReader(c.lines), "mine", notice)
			if got != c.want || (err != nil) != (c.want == "") {
				t.Fatalf("read %q, %v, want %q", got, err, c.want)
			}
		})
	}
}

func TestClaudeReportRejectsIncompleteRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worker.jsonl")
	if err := os.WriteFile(path, []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	end, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	g := graceful{notice: "wrap up", path: path, end: end}
	if text, err := g.claudeReport(); err == nil || !strings.Contains(err.Error(), "incomplete") || text != "" {
		t.Fatal(text, err)
	}
}
