package selfupdate

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOnlyCCSUpgradeRunsUnattended(t *testing.T) {
	t.Setenv("HOMEBREW_NO_ASK", "")
	brew := filepath.Join(t.TempDir(), "brew")
	const script = `#!/bin/sh
if [ "$HOMEBREW_NO_ASK" != "$EXPECTED_NO_ASK" ]; then
    echo "Error: unexpected prompt mode for $*" >&2
    exit 1
fi
`
	if err := os.WriteFile(brew, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		need string
	}{
		{"upgrade", []string{"upgrade", "agentic-utils/tap/ccs"}, "1"},
		{"warm cache", []string{"fetch", "agentic-utils/tap/ccs"}, ""},
		{"tap", []string{"update", "--quiet"}, ""},
		{"another package", []string{"upgrade", "some-package"}, ""},
		{"all packages", []string{"upgrade"}, ""},
		{"extra target", []string{"upgrade", "agentic-utils/tap/ccs", "some-package"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("EXPECTED_NO_ASK", tc.need)
			if err := runBrew(brew, tc.args...); err != nil {
				t.Fatal(err)
			}
			if os.Getenv("HOMEBREW_NO_ASK") != "" {
				t.Fatal("changed the calling environment")
			}
		})
	}
}
