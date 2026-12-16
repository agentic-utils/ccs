package transcript

import (
	"os"
	"path/filepath"
	"testing"
)

// StartedSpawned reads the first user line, as Conversation.Spawned is set:
// claude -p and teammates were started by something else.
func TestStartedSpawned(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name+".jsonl")
		os.WriteFile(p, []byte(body), 0o600)
		return p
	}
	snap := `{"type":"file-history-snapshot","messageId":"m"}` + "\n"
	for _, c := range []struct {
		name, body     string
		spawned, known bool
	}{
		{"typed", snap + `{"type":"user","entrypoint":"cli","message":{"content":"hi"}}` + "\n", false, true},
		{"print", snap + `{"type":"user","entrypoint":"sdk-cli","message":{"content":"run"}}` + "\n", true, true},
		{"teammate", `{"type":"user","entrypoint":"cli","teamName":"t","message":{"content":"x"}}` + "\n", true, true},
		{"later", `{"type":"user","entrypoint":"cli","message":{"content":"a"}}` + "\n" + `{"type":"user","entrypoint":"sdk-cli","message":{"content":"b"}}` + "\n", false, true},
		{"empty", snap, false, false},
	} {
		if s, k := StartedSpawned(write(c.name, c.body)); s != c.spawned || k != c.known {
			t.Errorf("%s: spawned %v known %v, want %v %v", c.name, s, k, c.spawned, c.known)
		}
	}
	if s, k := StartedSpawned(filepath.Join(dir, "missing.jsonl")); s || k {
		t.Error("no transcript: unknown")
	}
	if s, k := StartedSpawned(""); s || k {
		t.Error("no path: unknown")
	}
}
