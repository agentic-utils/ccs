package tui

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestCommandKeepsPastedPath(t *testing.T) {
	src := filepath.Join(t.TempDir(), "Screen Shot.png")
	writePNG(t, src)
	escaped := strings.ReplaceAll(src, " ", `\ `)
	for _, line := range []string{"!file ", "  !file ", "/read ", "!!file ", "//read ", "caption ", ""} {
		t.Run(line, func(t *testing.T) {
			m := boxModel(t, "idle", t.TempDir())
			m.chatInput.SetValue(line)
			m.chatInput.CursorEnd()
			m = update(m, paste(escaped))
			if line == "!file " || line == "  !file " || line == "/read " {
				if m.chatInput.Value() != line+escaped || m.pasted["live"] != nil {
					t.Errorf("command turned into %q", m.chatInput.Value())
				}
			} else if m.chatInput.Value() != line+"[Image #1] " || m.pasted["live"] == nil {
				t.Errorf("message lost attachment: %q", m.chatInput.Value())
			}
		})
	}
}
