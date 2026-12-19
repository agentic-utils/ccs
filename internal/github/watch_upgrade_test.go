package github

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWatchReplacement(t *testing.T) {
	dir := t.TempDir()
	old, next, link := filepath.Join(dir, "old"), filepath.Join(dir, "new"), filepath.Join(dir, "ccs")
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if watchReplacement(link)() {
		t.Fatal("missing at startup")
	}
	write(old, "one")
	write(next, "two")
	if err := os.Symlink(old, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	path := watchBinaryPath(old, "ccs")
	if path != link {
		t.Fatalf("lost launch link: %s", path)
	}
	changed := watchReplacement(path)
	if changed() {
		t.Fatal("unchanged")
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if changed() {
		t.Fatal("missing during upgrade")
	}
	if err := os.Symlink(next, link); err != nil {
		t.Fatal(err)
	}
	if !changed() || changed() {
		t.Fatal("expected one warning after relink")
	}
	if watchBinaryPath(old, "ccs") != old {
		t.Fatal("followed unrelated PATH binary")
	}
	direct := watchReplacement(old)
	if err := os.Rename(next, old); err != nil {
		t.Fatal(err)
	}
	if !direct() || direct() {
		t.Fatal("expected one warning after rename")
	}
	inplace := watchReplacement(old)
	write(old, "three")
	if !inplace() {
		t.Fatal("missed in-place change")
	}
}
