package proc

import (
	"os"
	"strings"
	"testing"
)

func TestSplitCmdline(t *testing.T) {
	got := splitCmdline("claude\x00--name\x00w\x00a brief about --cloud\x00")
	if want := []string{"claude", "--name", "w", "a brief about --cloud"}; strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("splitCmdline = %q, want %q", got, want)
	}
	if got := splitCmdline(""); got != nil {
		t.Errorf("empty: %q", got)
	}
	if args, err := Argv(os.Getpid()); err != nil || len(args) == 0 || args[0] != os.Args[0] {
		t.Errorf("Argv(self) = %q, %v; want it to start %q", args, err, os.Args[0])
	}
}
