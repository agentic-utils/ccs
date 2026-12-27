package tui

import (
	"github.com/agentic-utils/ccs/internal/github"
	"github.com/charmbracelet/x/ansi"
	"net/url"
	"strings"
	"testing"
)

func TestWebNarrowDiff(t *testing.T) {
	size := webSizeOf(url.Values{"cols": {"20"}, "lcols": {"20"}, "tcols": {"41"}, "rows": {"28"}})
	m := threadsDiff(t, 190, 53, []github.PRFile{{Path: "x.go", Patch: "@@ -1 +1 @@\n-return account.isAdmin()\n+return account.isActive()"}})
	s := m.webSnapshot(webSnapReq{force: true, topCols: size.width, paneCols: size.pane, listCols: size.list, rows: size.rows})
	bySide := map[string]string{}
	for _, part := range s.screen.parts {
		if part.name != partDiff {
			continue
		}
		for i, l := range part.lines {
			line := strip2(l)
			target := m.prScr.web.diffCache.targets[i]
			if target.line == 0 {
				continue
			}
			if ansi.StringWidth(line) > 20 {
				t.Errorf("clipped %s row at 20 cells: %q", target.side, line)
			}
			_, code, found := strings.Cut(line, textMark)
			if !found {
				t.Errorf("missing code on %q", line)
			}
			bySide[target.side] += code
		}
	}
	for side, suffix := range map[string]string{"LEFT": "Admin()", "RIGHT": "Active()"} {
		if !strings.Contains(bySide[side], suffix) {
			t.Errorf("%s missing %s: %q", side, suffix, bySide[side])
		}
	}
	if m.width != 190 || size.width != 41 || size.pane != 20 {
		t.Errorf("size %+v, terminal %d", size, m.width)
	}
	if small := webSizeOf(url.Values{"tcols": {"1"}, "cols": {"1"}}); small.width != 40 || small.pane != 20 {
		t.Errorf("limits %+v", small)
	}
}
