package transcript

import (
	"encoding/json"
	"testing"
	"time"
)

func TestLoginLapsedOnlyForTheLogin(t *testing.T) {
	for _, c := range []struct {
		err, kind, text string
		want            bool
	}{
		{"authentication_failed", "", "Login expired · Please run /login", true},
		{"authentication_failed", "", "Login expired · Sign in again to continue", true},
		{"authentication_failed", "", "Not logged in · Please run /login", true},
		{"authentication_failed", "token_revoked", "", true},
		{"authentication_failed", "", "API Error: 403 blocked by a proxy", false},
		{"authentication_failed", "", "Your account can't use this model", false},
		{"server_error", "connection_failed", "Unable to connect. Try /login later", false},
		{"rate_limit", "", "Please run /login to switch account", false},
	} {
		if got := LoginLapsed(c.err, c.kind, c.text); got != c.want {
			t.Errorf("%q %q %q = %v", c.err, c.kind, c.text, got)
		}
	}
}

func TestLoginAndOpenToolsFollowTheTranscript(t *testing.T) {
	at := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	var c Conversation
	line := func(typ string, content any, more map[string]any) {
		at = at.Add(time.Minute)
		l := map[string]any{"type": typ, "timestamp": at.Format(time.RFC3339Nano), "message": map[string]any{"content": content}}
		for k, v := range more {
			l[k] = v
		}
		b, _ := json.Marshal(l)
		ParseLine(&c, b)
	}
	call := func(id string) map[string]any {
		return map[string]any{"type": "tool_use", "id": id, "name": "Bash", "input": map[string]any{"command": "make"}}
	}
	result := func(id string) []any {
		return []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": "ok"}}
	}
	line("user", "build both", nil)
	line("assistant", []any{call("t1"), call("t2")}, nil)
	line("user", result("t2"), nil)
	if !c.ToolRunning() {
		t.Error("the first of two calls is still running, though the last one is back")
	}
	line("user", result("t1"), nil)
	if c.ToolRunning() || !c.LastTurnLine().Equal(at) {
		t.Errorf("both back: waiting on Claude since %s, got %s", at, c.LastTurnLine())
	}
	line("queue-operation", nil, map[string]any{"operation": "enqueue", "content": "hello?"})
	if c.LastTurnLine().Equal(at) {
		t.Error("a message queued meanwhile isn't the turn moving")
	}

	line("assistant", []any{map[string]any{"type": "text", "text": "Login expired · Please run /login"}}, map[string]any{"isApiErrorMessage": true, "error": "authentication_failed"})
	if !c.LoginLapsed || !c.LoginWorked().IsZero() {
		t.Error("its login has lapsed")
	}
	line("user", "<local-command-stdout>Login successful</local-command-stdout>", nil)
	if !c.LoginLapsed || !c.LoginWorked().Equal(at) {
		t.Error("logged in: the login works, but the turn it ended is still over")
	}
	at = at.Add(time.Minute)
	b, _ := json.Marshal(map[string]any{"type": "assistant", "timestamp": at.Format(time.RFC3339Nano), "message": map[string]any{"id": "m1", "content": []any{map[string]any{"type": "text", "text": "Carrying on."}}, "usage": map[string]any{"input_tokens": 5, "output_tokens": 3}}})
	ParseLine(&c, b)
	if c.LoginLapsed || c.LastError != "" {
		t.Error("a reply clears it")
	}
}
