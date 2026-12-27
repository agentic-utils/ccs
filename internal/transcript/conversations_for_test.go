package transcript

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// GetConversationsFor parses the running sessions in parallel (session_triage
// timed out parsing a GB of them one at a time): every asked session comes
// back once, newest first, whatever the number of workers, and an unknown
// id is skipped.
func TestGetConversationsForParallel(t *testing.T) {
	old, oldWorkers := GetProjectsDir, forWorkers
	dir := t.TempDir()
	GetProjectsDir = func() string { return dir }
	t.Cleanup(func() { GetProjectsDir, forWorkers = old, oldWorkers; DropParseCache() })
	os.MkdirAll(filepath.Join(dir, "p"), 0o755)
	line := `{"type":"user","timestamp":"2026-11-18T10:%02d:00Z","sessionId":"%s","cwd":"/r","message":{"role":"user","content":"hello %s"}}` + "\n"
	var ids []string
	for i := range 9 {
		id := fmt.Sprintf("cccc%04d-0000-0000-0000-000000000000", i)
		ids = append(ids, id)
		// Sizes differ, so the largest-first order isn't the id order.
		body := strings.Repeat(fmt.Sprintf(line, i, id, id), 1+(i*7)%5)
		os.WriteFile(filepath.Join(dir, "p", id+".jsonl"), []byte(body), 0o644)
	}
	for _, workers := range []int{1, 3, 16} {
		forWorkers = func() int { return workers }
		DropParseCache()
		got := GetConversationsFor(append([]string{"not-there"}, ids...))
		if len(got) != len(ids) {
			t.Fatalf("%d workers: every session once, got %d", workers, len(got))
		}
		for i, c := range got {
			if want := ids[len(ids)-1-i]; c.SessionID != want {
				t.Errorf("%d workers: newest first, #%d is %s, want %s", workers, i, c.SessionID, want)
			}
		}
	}
}

func TestGetConversationsForMixedPaths(t *testing.T) {
	ownCodexHome(t)
	old, root := GetProjectsDir, t.TempDir()
	GetProjectsDir = func() string { return root }
	t.Cleanup(func() { GetProjectsDir = old; DropParseCache() })
	for _, id := range []string{csParent, csKidA, csKidB} {
		writeCodexRollout(t, id, "", "", false)
	}
	if err := os.MkdirAll(filepath.Join(root, "p"), 0700); err != nil {
		t.Fatal(err)
	}
	claude := filepath.Join(root, "p", csParent+".jsonl")
	if err := os.WriteFile(claude, []byte(fmt.Sprintf(`{"type":"user","timestamp":"2026-11-18T10:00:00Z","sessionId":"%s","cwd":"/r","message":{"role":"user","content":"hello"}}`, csParent)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if i == 1 {
			path := CodexRollout(csKidA)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(filepath.Dir(path), "rollout-z-"+csKidA+".jsonl"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		got := GetConversationsFor([]string{csParent, csKidA, csKidB, csKidA, csOther, "*", ""})
		if len(got) != 3 {
			t.Fatalf("returned %d sessions", len(got))
		}
		for _, c := range got {
			want := CodexRollout(c.SessionID)
			if c.SessionID == csParent {
				want = claude
			}
			if c.FilePath != want {
				t.Errorf("got %q want %q", c.FilePath, want)
			}
		}
	}
}
