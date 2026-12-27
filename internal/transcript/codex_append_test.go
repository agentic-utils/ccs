package transcript

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func writeMoreCodex(t testing.TB, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(s)
	if e := f.Close(); e != nil {
		t.Fatal(e)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestCodexAppendReusesOldMessages(t *testing.T) {
	const at = "2026-12-20T10:00:00Z"
	path := writeRolloutLines(t, codexLine(at, "session_meta", map[string]any{"id": "synthetic", "cwd": "/work"}), codexUser(at, "keep this"))
	old, err := ParseCodexFile(path, time.Time{}, 0)
	if err != nil || old == nil {
		t.Fatal(old, err)
	}
	writeMoreCodex(t, path, codexLine(at, "event_msg", map[string]any{"type": "task_started"})+"\n")
	next, err := ParseAppended(old)
	if err != nil || next == nil || !next.CodexBusy || old.CodexBusy || len(next.Messages) != 1 {
		t.Fatal(next, err)
	}
	if &old.Messages[0] != &next.Messages[0] {
		t.Fatal("parsed the old conversation again on a new activity record")
	}
}

func TestCodexAppendMatchesWhole(t *testing.T) {
	const at = "2026-12-20T10:00:00Z"
	const later = "2026-12-20T10:00:02Z"
	meta := codexLine(at, "session_meta", map[string]any{"id": "synthetic", "cwd": "/work"})
	start := codexUser(at, "original")
	path := writeRolloutLines(t, meta, start)
	check := func() *Conversation {
		t.Helper()
		got, err := ParseCodexFile(path, time.Time{}, 0)
		if err != nil || got == nil {
			t.Fatal(got, err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		want, err := parseCodexUncached(path, info)
		if err != nil || want == nil {
			t.Fatal(want, err)
		}
		want.ReadAt = got.ReadAt
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("at %d bytes, incremental %+v, want %+v", info.Size(), got, want)
		}
		return got
	}
	check()
	usage := codexLine(at, "event_msg", map[string]any{"type": "token_count", "info": map[string]any{
		"total_token_usage": map[string]any{"input_tokens": 23}, "last_token_usage": map[string]any{"input_tokens": 23, "output_tokens": 3}}})
	q := codexCall(at, "request_user_input_async", "a1", asyncQ("Ship?", "Yes", "No"))
	writeMoreCodex(t, path, q+"\r\n"+usage+"\n")
	first := check()
	writeMoreCodex(t, path, codexLine(later, "event_msg", map[string]any{"type": "user_message", "message": "original"})+"\n"+codexOutput(later, "a1", "Tool call blocked by PreToolUse hook: "+AnsweredInCCS+"\nA1: Yes. Tool: request_user_input_async")+"\n"+usage+"\n")
	second := check()
	if first.Asks[0].Answered || !first.codexInputs[0].other.IsZero() || !second.Asks[0].Answered || second.codexInputs[0].other.IsZero() || second.Usage.Output != 3 {
		t.Fatal("cached questions, receipts or usage changed")
	}
	next := codexUser(later, "another message")
	for _, part := range []string{next[:12], next[12:], "\r\n", codexLine(later, "event_msg", map[string]any{"type": "task_complete", "duration_ms": 450}) + "\n"} {
		writeMoreCodex(t, path, part)
		check()
	}
	// A resume can rewrite an earlier record and then append to the same path.
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range []string{strings.Replace(string(b), "original", "modified", 1) + next + "\n", meta + "\n" + start + "\n", meta + "\n" + codexUser(at, "replaced") + "\n"} {
		if err := os.WriteFile(path, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
		stamp := time.Unix(1780000000+int64(i), 0)
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		check()
	}
}

func TestCodexAppendConcurrentReaders(t *testing.T) {
	const ts = "2026-12-20T10:00:00Z"
	meta := codexLine(ts, "session_meta", map[string]any{"id": "synthetic"})
	raw := codexLine(ts, "event_msg", map[string]any{"type": "user_message", "message": "one"})
	path := writeRolloutLines(t, meta, raw)
	if visible, err := ParseCodexFile(path, time.Time{}, 0); visible != nil || err != nil {
		t.Fatal("raw input became visible", visible, err)
	}
	held, err := parseCodexWithInputs(path, time.Time{}, 0)
	if err != nil || held == nil || len(held.codexInputs) != 1 {
		t.Fatal("missing receipt", held, err)
	}
	const when = "2026-12-20T10:00:05Z"
	tool := codexLine(when, "event_msg", map[string]any{"type": "item_completed", "item": map[string]any{"type": "CommandExecution", "command": "pwd", "status": "failed"}})
	writeMoreCodex(t, path, codexUser(when, "one")+"\n"+tool+"\n")
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			c, err := ParseAppended(held)
			if err != nil || c == nil || len(c.Tools) != 1 || !c.Tools[0].Failed || len(c.Messages) != 1 || len(c.codexInputs) != 1 || c.codexInputs[0].other.IsZero() || !held.codexInputs[0].other.IsZero() {
				t.Errorf("append changed old evidence or lost a record: %v, %v", c, err)
			}
		})
	}
	wg.Wait()
}

func BenchmarkCodexLiveAppend(b *testing.B) {
	const at = "2026-12-20T10:00:00Z"
	path := filepath.Join(b.TempDir(), "synthetic.jsonl")
	meta := codexLine(at, "session_meta", map[string]any{"id": "synthetic", "cwd": "/work"})
	pad := codexOutput(at, "tool", strings.Repeat("z", 32768)) + "\n"
	body := meta + "\n" + codexUser(at, "hi") + "\n" + strings.Repeat(pad, 256)
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		b.Fatal(err)
	}
	old, err := ParseCodexFile(path, time.Time{}, 0)
	if err != nil || old == nil {
		b.Fatal(err)
	}
	event := codexLine(at, "event_msg", map[string]any{"type": "task_started"}) + "\n"
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		writeMoreCodex(b, path, event)
		old, err = ParseAppended(old)
		if err != nil || old == nil || !old.CodexBusy {
			b.Fatal(err)
		}
	}
}

func TestCodexAskScanSharesOnlyWarmRollouts(t *testing.T) {
	const at = "2026-12-20T10:00:00Z"
	path := writeRolloutLines(t, codexLine(at, "session_meta", map[string]any{"id": "synthetic"}), codexUser(at, "question"))
	if _, err := ReadAsks(path, 0); err != nil {
		t.Fatal(err)
	}
	ParseCacheMu.Lock()
	_, stored := ParseCache[path]
	ParseCacheMu.Unlock()
	if stored {
		t.Fatal("cold history retained by decisions scan")
	}
	c, err := ParseCodexFile(path, time.Time{}, 0)
	if err != nil || c == nil {
		t.Fatal(c, err)
	}
	for _, update := range []bool{false, true} {
		if update {
			writeMoreCodex(t, path, codexCall(at, "request_user_input_async", "one", asyncQ("Continue?", "Yes", "No"))+"\n")
		}
		s, err := ReadAsks(path, 0)
		if err != nil || s.Conv == nil || len(s.Conv.Messages) != 1 {
			t.Fatal(err)
		}
		if &s.Conv.Messages[0] != &c.Messages[0] {
			t.Errorf("redecoded loaded conversation, grew=%v", update)
		}
		if (len(s.Conv.Asks) == 1) != update || len(c.Asks) != 0 {
			t.Fatal("new question missed or old view changed")
		}
	}
}
