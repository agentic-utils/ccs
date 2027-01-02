package transcript

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const agyPromptLine = `{"type":"USER_INPUT","created_at":"2026-01-01T00:00:00Z","content":"hello"}` + "\n"

func agyHistory(t testing.TB) string {
	p := filepath.Join(t.TempDir(), "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(agyPromptLine+strings.Repeat(`{"type":"SYSTEM_MESSAGE","content":"`+strings.Repeat("x", 1024)+`"}`+"\n", 2048)), 0600); err != nil {
		t.Fatal(err)
	}
	readAgyGrowth(t, p)
	t.Cleanup(func() { ParseCacheMu.Lock(); delete(ParseCache, p); ParseCacheMu.Unlock() })
	return p
}
func readAgyGrowth(t testing.TB, p string) *Conversation {
	c, err := ParseAgyFile(p, time.Time{}, 0)
	if err != nil || c == nil {
		t.Fatalf("parse: %v", err)
	}
	return c
}
func growAgy(t testing.TB, p, line string) *Conversation {
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(line)
	if e := f.Close(); err != nil || e != nil {
		t.Fatal(err, e)
	}
	return readAgyGrowth(t, p)
}
func BenchmarkAgyGrowth(b *testing.B) {
	p := agyHistory(b)
	for b.Loop() {
		growAgy(b, p, agyPromptLine)
	}
}
func TestAgyGrowth(t *testing.T) {
	p := agyHistory(t)
	if n := testing.AllocsPerRun(2, func() { growAgy(t, p, agyPromptLine) }); n > 1000 {
		t.Fatalf("append allocated %.0f times", n)
	}
	for _, line := range []string{
		`{"type":"PLANNER_RESPONSE","created_at":"2026-01-01T00:00:03Z","thinking":"work","tool_calls":[{"name":"run_command"}]}` + "\n",
		`{"type":"RUN_COMMAND","status":"ERROR","created_at":"2026-01-01T00:00:04Z"}` + "\n",
		`{"type":"PLANNER_RESPONSE","created_at":"2026-01-01T00:00:05Z","thinking":"done","content":"answer"}` + "\n",
		agyPromptLine, agyPromptLine[:20], agyPromptLine[20:], "rewrite"} {
		if line == "rewrite" {
			if err := os.WriteFile(p, []byte(strings.Replace(agyPromptLine, "hello", "changed", 1)+strings.Repeat(" ", 3<<20)+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		got := growAgy(t, p, line)
		info, _ := os.Stat(p)
		want, err := parseAgyUncached(p, info)
		copy := *got
		copy.ReadAt = time.Time{}
		if err != nil || !reflect.DeepEqual(&copy, want) {
			t.Fatalf("different after %q: %v", line, err)
		}
	}
}
