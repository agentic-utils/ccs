package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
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
	for _, want := range []string{"author dev (Dev Example)", "owned by", "status approval unverified", "a (commit unverified)", "b on the latest commit", "c 2 commits ago", "d on an older commit"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	page.Approvals = page.Approvals[1:]
	if s := render(); !strings.Contains(s, "ready to merge") || strings.Contains(s, "stale approval") {
		t.Error(s)
	}
	page.Approvals = page.Approvals[:1]
	if s := render(); !strings.Contains(s, "latest commit") {
		t.Error(s)
	}
	page.Head = ""
	if s := render(); strings.Contains(s, "latest commit") || strings.Contains(s, "ready to merge") {
		t.Error(s)
	}
}

func TestPRApprovalLayout(t *testing.T) {
	for _, width := range []int{190, 100} {
		page := longPage(boardReady, 1, 1)
		page.Approvals = []github.PageApproval{{Login: "ana", Commit: "old", OnlyBase: "main"}, {Login: "sam", Commit: "old2", Behind: 3}, {Login: "checks", Commit: page.Head, Bot: true}, {Login: "ghost", Deleted: true, Commit: page.Head}}
		m := openPage(t, page, width, 54)
		p := m.prs[boardReady]
		p.Watched = nil
		p.Head = page.Head
		p.HumanApproval = "approved, older commit"
		m.prs[boardReady] = p
		m.prsGen++
		v := strip2(m.View())
		snap := m.webSnapshot(webSnapReq{force: true, topCols: width, listCols: width / 3, paneCols: width - width/3 - 2, rows: 54})
		var parts []string
		for _, part := range snap.screen.parts {
			parts = append(parts, part.lines...)
		}
		if !strings.Contains(strip2(strings.Join(parts, "\n")), "bot approvals") {
			t.Fatal("missing approval details in browser")
		}
		for _, want := range []string{"approved, older commit", "only merges from main since", "3 commits ago", "bot approvals", "deleted account on the latest commit", "checks on the latest commit"} {
			if !strings.Contains(v, want) {
				t.Errorf("width %d missing %q", width, want)
			}
		}
	}
}

func TestPageFollowsChangedHeadAtSameTimestamp(t *testing.T) {
	page := longPage(boardReady, 1, 1)
	m := openPage(t, page, 100, 54)
	p := m.prs[boardReady]
	p.Head, p.UpdatedAt = "next", page.UpdatedAt
	m.prs[boardReady] = p
	calls := 0
	fetchPRPage = func(url, updated string, force bool) (github.PRPage, error) {
		if !force || url != boardReady {
			t.Fatal("expected fresh selected head")
		}
		calls++
		page.Head = p.Head
		return page, nil
	}
	m = runAll(t, m, m.prScreenFollow())
	if calls != 1 || m.prScreenFollow() != nil {
		t.Fatal("expected one read for the new head")
	}
}

func TestApprovalFilter(t *testing.T) {
	m := openPage(t, longPage(boardReady, 1, 1), 100, 54)
	p := m.prs[boardReady]
	p.Watched = nil
	p.HumanApproval = "approved, older commit"
	m.prs[boardReady] = p
	m.prScr.filter.SetValue("approved older")
	for _, r := range m.screenRows() {
		if r.url == boardReady {
			return
		}
	}
	t.Fatal("filter hid the visible approval label")
}

func TestApprovalPageAheadOfList(t *testing.T) {
	page := longPage(boardReady, 1, 1)
	m := openPage(t, page, 100, 54)
	p := m.prs[boardReady]
	p.Head, p.UpdatedAt = "next", "t1"
	m.prs[boardReady] = p
	calls := 0
	fetchPRPage = func(url, updated string, force bool) (github.PRPage, error) {
		calls++
		page.Head, page.UpdatedAt = "newest", "t2"
		return page, nil
	}
	m = runAll(t, m, m.prScreenFollow())
	if calls != 1 || m.prScreenFollow() != nil || m.pageCmd(boardReady, false) != nil {
		t.Fatal("repeated read against unchanged list")
	}
	m.prPages[boardReady].err = "failed"
	if m.prScreenFollow() == nil {
		t.Fatal("failed read must be retried")
	}
	m.prPages[boardReady].busy = false
	m.prPages[boardReady].err = ""
	if m.pageCmd(boardReady, true) == nil {
		t.Fatal("manual refresh suppressed")
	}
}
