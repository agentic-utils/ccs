package selfupdate

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/agentic-utils/ccs/internal/proc"
)

func TestBrewUpgradeError(t *testing.T) {
	for _, tc := range []struct{ name, output, want string }{
		{"trace", "Warning: an unrelated tap\nError: no implicit conversion of false into String\n  source.rb:33 in IO.popen\nBefore reporting this issue, read:\n  https://docs.brew.sh/Troubleshooting\n", "no implicit conversion of false into String"},
		{"colour", "\x1b[31mError:\x1b[0m cannot link ccs\r\nSee the log\n", "cannot link ccs"},
		{"primary", "Error: missing formula\nError: failed to complete\n", "missing formula"},
		{"plain", "Preparing\n  curl: no response \n\n", "curl: no response"},
		{"silent", "", "exit status 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := brewFailure("upgrade", []byte(tc.output), errors.New("exit status 2"))
			if err == nil || err.Error() != "brew upgrade: "+tc.want {
				t.Errorf("got %v, want %q", err, tc.want)
			}
		})
	}
	if err := brewFailure("fetch", []byte("Error: transient failure"), proc.ErrTimedOut); !errors.Is(err, proc.ErrTimedOut) {
		t.Fatalf("lost timeout: %v", err)
	}
	if err := runBrew(filepath.Join(t.TempDir(), "missing"), "fetch", "agentic-utils/tap/ccs"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("lost launch failure: %v", err)
	}
}
