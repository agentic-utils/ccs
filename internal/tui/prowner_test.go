package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/mcp"
)

// A PR nobody claims whose opener still runs reads the same in every view:
// unclaimed in ^G and in its details, and not one ^Y calls sessionless.
// Once the opener stops, all of them say nobody has it.
func TestPRViewsAgreeOnTheOwner(t *testing.T) {
	m := listModel(t)
	r := github.PRRow{PR: boardFix, OpenedBy: &github.PRActor{Name: "boss", Session: "o"}}
	p := github.PRInfo{Number: 12, Title: "fix the flaky widget", State: "OPEN", MergeState: "DIRTY"}
	for _, c := range []struct {
		running        bool
		row, detail    string
		needsNoSession bool
	}{
		{true, "boss (no owner)", "nobody yet: boss opened it and is running, but hasn't claimed it", false},
		{false, "unowned, from boss", "nobody: boss opened it and isn't running", true},
	} {
		m.live = map[string]bool{"o": c.running}
		if _, l := m.boardLines(r, "", frameNow(), 80); !strings.Contains(ansi.Strip(l), c.row) {
			t.Errorf("^G: %q, want %q", ansi.Strip(l), c.row)
		}
		if s := m.ownerText(boardFix, r, true); s != c.detail {
			t.Errorf("details: %q, want %q", s, c.detail)
		}
		if _, ok := mcp.NeedPR(r, p, m.sessionRuns); ok != c.needsNoSession {
			t.Errorf("^Y lists it: %v", ok)
		}
	}
}
