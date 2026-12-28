package selfupdate

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFormulaDownloadReason(t *testing.T) {
	brew := filepath.Join(t.TempDir(), "brew")
	if err := os.WriteFile(brew, []byte("#!/bin/sh\necho 'Error: Too many open files' >&2\necho trace >&2\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := CheckFormula(brew); err == nil || err.Error() != "brew info: Too many open files" {
		t.Fatalf("got %v", err)
	}
}
