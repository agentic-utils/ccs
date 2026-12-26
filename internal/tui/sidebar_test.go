package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// The list takes a third of a wide terminal, up to sidebarMax, while the pane
// beside it keeps room for full-width replies; under that it takes what it
// always did (narrowCols), and never under sidebarMin.
func TestSidebarWidthGrowsOnAWideTerminal(t *testing.T) {
	for width, want := range map[int]int{280: 60, 189: 60, 170: 56, 150: 46, 140: 36, 130: 32, 119: 30, 79: 30, 60: 30} {
		if got := sidebarCols(width); got != want {
			t.Errorf("sidebarCols(%d) = %d, want %d", width, got, want)
		}
	}
	m := model{width: 280, height: 40}
	if m.sidebarWidth() != 60 || m.paneWidth() != 280-60-1 {
		t.Errorf("sidebar %d, pane %d", m.sidebarWidth(), m.paneWidth())
	}
}

// Short of room the grey row drops the context first, then once the project
// is down to projectMin the todos and last the PRs, and the age always stays.
func TestGreyRowDropsContextThenCounts(t *testing.T) {
	w := ansi.StringWidth
	age, ctx, project, todos, prCount := "5m", " · 92k ctx", " · demo-application-repo", "☐ 7", "✓1 ◷2"
	cell := todos + " " + prCount
	full := age + ctx + project
	stub := w(age) + w(" · ") + projectMin + w(cell) // the project at projectMin, with the counts
	for _, c := range []struct {
		room        int
		stats, prs  string
		description string
	}{
		{80, full, cell, "everything fits"},
		{w(full) + w(cell), full, cell, "exactly fits"},
		{w(full) + w(cell) - 1, age + project, cell, "the context goes first"},
		{stub, age + project, cell, "the project may be cut to projectMin with the counts kept"},
		{stub - 1, age + project, prCount, "then the todos go, the PRs staying"},
		{stub - 4, age + project, prCount, "the PRs alone just fit"},
		{stub - 5, age + project, "", "then the PRs go"},
		{4, age + project, "", "the age is always there for the caller's cut"},
	} {
		stats, prs := greyRow(age, ctx, "", project, todos, prCount, c.room)
		if stats != c.stats || prs != c.prs {
			t.Errorf("%s (room %d): got %q %q, want %q %q", c.description, c.room, stats, prs, c.stats, c.prs)
		}
	}
}

// The sidebar's grey row counts open PRs only: merged ones are in the
// preview and ^O.
func TestSidebarRowLeavesOutMergedPRs(t *testing.T) {
	merged, open := "https://github.com/o/r/pull/1", "https://github.com/o/r/pull/2"
	conv := transcript.Conversation{SessionID: "s", Title: "work", Cwd: "/work/demo", PRs: []string{merged, open}}
	m := initialModel([]listItem{{conv: conv}}, "", nil)
	m.width, m.height = 200, 30
	m.prs = map[string]github.PRInfo{merged: {State: "MERGED"}, open: {State: "OPEN", MergeState: "CLEAN"}}
	r := m.sidebarRow(m.filtered[0], false, m.sidebarWidth())
	if grey := strings.TrimRight(strip2(r[1]), " "); !strings.HasSuffix(grey, "✓1") || strings.Contains(grey, "+1") {
		t.Errorf("the grey row counts the open PR, not the merged one: %q", grey)
	}
}

// A compaction's summary is one dim folded note, never the user's ❯ row;
// a search hit in it unfolds it.
func TestCompactSummaryFoldsInThePreview(t *testing.T) {
	summary := "This session is being continued from a previous conversation.\nIt covered the quokka migration in detail."
	conv := transcript.Conversation{Messages: []transcript.Message{
		{Role: transcript.RoleCompact, Text: summary, Ts: "2026-11-03T10:00:00Z"},
		{Role: "user", Text: "carry on", Ts: "2026-11-03T10:01:00Z"},
	}}
	plain := strip2(strings.Join(buildPreviewLines(conv, "", 80), "\n"))
	if !strings.Contains(plain, transcript.CompactNote) || strings.Contains(plain, "quokka") || strings.Contains(plain, "❯ This session") {
		t.Errorf("folded to one note:\n%s", plain)
	}
	if !strings.Contains(plain, "❯ carry on") {
		t.Errorf("what the user typed is still theirs:\n%s", plain)
	}
	hit := strip2(strings.Join(buildPreviewLines(conv, "quokka", 80), "\n"))
	if !strings.Contains(hit, "quokka migration") {
		t.Errorf("a search hit unfolds it:\n%s", hit)
	}
}
