package sessions

import (
	"fmt"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLiveNamesAcrossCodexScans(t *testing.T) {
	codexHomeFor(t)
	index := filepath.Join(transcript.CodexHome(), "session_index.jsonl")
	mod := time.Now().Add(-time.Hour)
	write := func(name string) {
		body := fmt.Sprintf("{\"id\":%q,\"thread_name\":\"index\"}\n{\"id\":%q,\"thread_name\":\"first\"}\ninvalid\n{\"id\":%q,\"thread_name\":%q}\n{\"id\":%q,\"thread_name\":\"\"}\n", cxMain, cxSub, cxSub, name, cxSub)
		if err := os.WriteFile(index, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(index, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	launch := func(stamp, name string, mt time.Time) {
		codexRollout(t, stamp, map[string]any{"id": cxMain, "runtime_workspace_roots": []string{filepath.Join(state.LaunchDir(), name)}, "cwd": "/w", "source": "cli", "long": strings.Repeat("a", 70000)}, mt)
	}
	live := map[string]LiveSession{cxMain: {Codex: true}, cxSub: {Codex: true}, cxGuard: {Codex: true}, "claude": {Stat: SessionStat{Name: "plain"}}, "": {Codex: true}}
	launch("12-00-00", "old", mod.Add(time.Hour))
	launch("13-00-00", "new", mod)
	for _, want := range []string{"title", "fresh"} {
		write(want)
		got := LiveNames(live)
		if len(got) != 4 || got[cxMain] != "new" || got[cxSub] != want || got["claude"] != "plain" {
			t.Fatalf("want new launch, %q and plain: %v", want, got)
		}
		for _, id := range []string{cxMain, cxSub, cxGuard} {
			if n, ok := got[id]; !ok || n != CodexName(id) {
				t.Fatalf("name of %s is %q, present %t", id, n, ok)
			}
		}
	}
	launch("14-00-00", "newer", mod)
	if got := LiveNames(live)[cxMain]; got != "newer" {
		t.Fatalf("stale rollout %q", got)
	}
}
