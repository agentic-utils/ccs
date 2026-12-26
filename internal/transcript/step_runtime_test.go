package transcript

import (
	"encoding/json"
	"testing"
	"time"
)

func TestCompletedToolRuntime(t *testing.T) {
	for _, tc := range []struct {
		fields string
		want   time.Duration
	}{
		{`"duration_ms":22000`, 22 * time.Second},
		{`"duration":{"secs":1,"nanos":500000000}`, 1500 * time.Millisecond},
		{`"duration_ms":-2`, 0},
		{`"duration_ms":"unknown"`, 0},
		{`"duration_ms":9223372036854775807`, 0},
		{`"duration":{"secs":1}`, 0},
		{`"other":0`, 0},
	} {
		var p codexPayload
		if err := json.Unmarshal([]byte(`{"item":{"type":"CommandExecution","command":"pwd",`+tc.fields+`}}`), &p); err != nil {
			t.Fatal(err)
		}
		var c Conversation
		noteCodexTool(&c, p, "2026-01-01T00:01:00Z")
		if len(c.Tools) != 1 || c.Tools[0].Runtime != tc.want || ToolStep(c, c.Tools[0]) != StepTool {
			t.Errorf("%s: %+v", tc.fields, c.Tools)
		}
	}
}

func TestCodexCommandFailed(t *testing.T) {
	for _, tc := range []struct {
		fields string
		failed bool
	}{
		{`"status":"failed","exit_code":1`, true},
		{`"status":"completed","exit_code":0`, false},
		{`"status":"future"`, false},
	} {
		var p codexPayload
		if err := json.Unmarshal([]byte(`{"item":{"type":"CommandExecution","command":["false"],`+tc.fields+`}}`), &p); err != nil {
			t.Fatal(err)
		}
		var c Conversation
		noteCodexTool(&c, p, "")
		if len(c.Tools) != 1 || c.Tools[0].Failed != tc.failed {
			t.Errorf("%s: got %+v", tc.fields, c.Tools)
		}
	}
}
