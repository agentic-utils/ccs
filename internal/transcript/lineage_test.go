package transcript

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLineageOf(t *testing.T) {
	name := func(n string) string { return `{"type":"custom-title","customTitle":"` + n + `"}` }
	caveat := `{"type":"user","isMeta":true,"timestamp":"2026-01-02T03:04:05Z","message":{"content":"caveat"}}`
	clear := `{"type":"user","timestamp":"2026-01-02T03:04:06Z","message":{"content":"<command-name>/clear</command-name>\n<command-message>clear</command-message>"}}`
	said := `{"type":"user","timestamp":"2026-01-02T03:04:07Z","message":{"content":"hello"}}`
	filler := strings.Repeat(`{"type":"system","content":"`+strings.Repeat("x", 1000)+`"}`+"\n", 6000)
	began := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, c := range []struct {
		what, text string
		want       Lineage
	}{
		{"begun by a /clear", strings.Join([]string{name("a"), caveat, clear, said}, "\n"), Lineage{"a", began, true}},
		{"a /clear typed later", strings.Join([]string{name("a"), said, clear, name("b")}, "\n"), Lineage{"b", began.Add(2 * time.Second), false}},
		{"renamed near the end of a big one", name("a") + "\n" + said + "\n" + filler + name("b") + "\n", Lineage{"b", began.Add(2 * time.Second), false}},
		{"nothing", "", Lineage{}},
	} {
		path := filepath.Join(t.TempDir(), "s.jsonl")
		if err := os.WriteFile(path, []byte(c.text), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := LineageOf(path); got.Name != c.want.Name || !got.Began.Equal(c.want.Began) || got.Cleared != c.want.Cleared {
			t.Errorf("%s: %+v, want %+v", c.what, got, c.want)
		}
	}
	if got := LineageOf("/nonexistent"); got != (Lineage{}) {
		t.Errorf("no file: %+v", got)
	}
}
