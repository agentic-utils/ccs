package tui

import (
	"github.com/agentic-utils/ccs/internal/github"
	"github.com/charmbracelet/x/ansi"
	"strings"
	"testing"
)

func TestApprovalNotes(t *testing.T) {
	p := github.PRInfo{State: "OPEN", MergeState: "CLEAN", Review: "APPROVED"}
	page := github.PRPage{URL: boardReady, Author: "dev", AuthorName: "Dev Example", Head: "123456789", OpinionsRead: true, Approvals: []github.PageApproval{
		{Login: "a"}, {Login: "b", Commit: "123456789"}, {Login: "c", Commit: "abcdefghi", Behind: 2}, {Login: "d", Commit: "987654321", Behind: -1},
	}}
	render := func() string {
		var lines []string
		for _, n := range (model{}).pageNotes(linkItem{url: boardReady}, p, page, false) {
			for _, l := range n.lines(" ", 18, true) {
				if ansi.StringWidth(l) > 19 {
					t.Errorf("overflow %q", l)
				}
			}
			lines = append(lines, n.label+" "+n.value)
		}
		return strings.Join(lines, "\n")
	}
	got := render()
	for _, want := range []string{"author dev (Dev Example)", "owned by", "status approval unverified", "a · commit unknown", "b · 1234567 · current head", "c · abcdefg · 2 behind", "distance unknown"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	page.Approvals = page.Approvals[1:]
	if s := render(); strings.Contains(s, "ready to merge") || !strings.Contains(s, "stale approval") {
		t.Error(s)
	}
	page.Approvals = page.Approvals[:1]
	if s := render(); !strings.Contains(s, "current head") {
		t.Error(s)
	}
	page.Head = ""
	if s := render(); strings.Contains(s, "current head") || strings.Contains(s, "ready to merge") {
		t.Error(s)
	}
}
