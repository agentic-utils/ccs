package mcp

import (
	"github.com/charmbracelet/x/ansi"
	"strings"
	"testing"
)

func TestSessionWidth(t *testing.T) {
	s := "  " + strings.Repeat("界", 50) + "\nshort\n"
	if sessionWidth(s, 0) != s || ansi.StringWidth(strings.Split(sessionWidth(s, 80), "\n")[0]) > 80 || !strings.HasSuffix(sessionWidth(s, 80), "…\nshort\n") {
		t.Fatal("expected only terminal lines to be clipped")
	}
}
