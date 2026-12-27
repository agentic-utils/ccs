package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	tea "github.com/charmbracelet/bubbletea"
)

func TestPRScreenReviewCommit(t *testing.T) {
	for _, mode := range []string{"approval", "between keys", "changes", "draft"} {
		t.Run(mode, func(t *testing.T) {
			stubBoard(t, false)
			stubPage(t)
			posts := stubReview(t, nil)
			m := openBoardKey(t, listModel(t))
			u := m.prScr.sel
			info := m.prs[u]
			info.Draft = mode == "draft"
			m.prs[u] = info
			k := "a"
			if mode == "changes" {
				k = "x"
			}
			m, _ = key(m, runes(k))
			m = listType(m, "check this")
			enter := tea.KeyMsg{Type: tea.KeyEnter}
			next := enter
			if mode == "between keys" || mode == "draft" {
				m, _ = key(m, enter)
				next = runes("y")
			}
			oldFocus := m.webFocus()
			if m.prScr.review == nil || !strings.Contains(strip2(m.View()), "abc123") {
				t.Error("the commit is missing")
			}
			info.Head = "def456"
			m.prs[u] = info
			m.prPages[u].page.Head = info.Head
			if oldFocus == m.webFocus() {
				t.Error("browser still targets original commit")
			}
			if v := strip2(m.View()); !strings.Contains(v, "changed") || strings.Contains(v, "y approve") {
				t.Error("old verdict still offered")
			}
			m, cmd := key(m, next)
			if cmd != nil || len(*posts) != 0 || m.prPosting != "" {
				t.Fatal("posted against replacement head")
			}
			if m.prScr.review != nil {
				if m.prScr.review.box.Value() != "check this" {
					t.Error("lost text")
				}
				m, cmd = key(m, enter)
			}
			if cmd != nil || m.prScr.review != nil {
				t.Fatal("cannot return to the diff without posting")
			}
			m, _ = key(m, runes(k))
			if m.prScr.review == nil || m.prScr.review.box.Value() != "check this" || !strings.Contains(strip2(m.View()), "abc123") {
				t.Fatal("missing earlier note and commit")
			}
			m, cmd = key(m, enter)
			if cmd != nil || m.prScr.review == nil || !m.prScr.review.asking {
				t.Fatal("reusing old text must ask for confirmation")
			}
			m, cmd = key(m, runes("y"))
			m = runAll(t, m, cmd)
			if len(*posts) != 1 || (*posts)[0].Commit != "def456" || (*posts)[0].Body != "check this" {
				t.Errorf("posts: %+v", *posts)
			}
		})
	}
}
func TestPRScreenReviewWithoutHead(t *testing.T) {
	for _, mode := range []string{"unknown", "board", "files", "watched"} {
		t.Run(mode, func(t *testing.T) {
			stubBoard(t, false)
			stubPage(t)
			stubReview(t, nil)
			m := openBoardKey(t, listModel(t))
			u := m.prScr.sel
			p := m.prs[u]
			switch mode {
			case "unknown":
				p.Head = ""
				p.Watched = nil
				m.prPages[u].page.Head = ""
			case "board":
				p.Head = "other"
			case "watched":
				p.Watched = &github.WatchedPR{Head: "other"}
			case "files":
				m.prFiles = map[string]*prFilesState{u: {head: "other", at: time.Now()}}
			}
			m.prs[u] = p
			for _, k := range []string{"a", "x"} {
				m, cmd := key(m, runes(k))
				if cmd != nil || m.prScr.review != nil || !m.prActBad {
					t.Fatalf("opened %s with unknown or conflicting heads", k)
				}
			}
			m, _ = key(m, runes("c"))
			if m.prScr.review == nil {
				t.Error("unrelated comment blocked")
			}
		})
	}
}
func TestPRScreenReviewPreparedCommit(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	posts := stubReview(t, nil)
	m := openBoardKey(t, listModel(t))
	u := m.prScr.sel
	m, _ = key(m, runes("x"))
	m = listType(m, "note")
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	p := m.prs[u]
	p.Head = "later"
	m.prs[u] = p
	runAll(t, m, cmd)
	if len(*posts) != 1 || (*posts)[0].Commit != "abc123" {
		t.Fatalf("lost commit after submission: %+v", *posts)
	}
}

func TestPRReviewRefreshesDecision(t *testing.T) {
	for _, k := range []string{"a", "x"} {
		stubBoard(t, false)
		stubPage(t)
		posts := stubReview(t, nil)
		m := openBoardKey(t, listModel(t))
		u := m.prScr.sel
		want := "CHANGES_REQUESTED"
		if k == "a" {
			want = "APPROVED"
		}
		info := m.prs[u]
		github.PRActLookup = func(url string) (map[string]github.PRInfo, error) {
			info.Review = want
			info.Read = time.Now()
			return map[string]github.PRInfo{url: info}, nil
		}
		m, _ = key(m, runes(k))
		m = listType(m, "note")
		m = tap(t, m, tea.KeyMsg{Type: tea.KeyEnter})
		if k == "a" {
			m = tap(t, m, runes("y"))
		}
		if len(*posts) != 1 || m.prs[u].Review != want {
			t.Errorf("did not refresh %s, got %q", k, m.prs[u].Review)
		}
	}
}

func TestPRScreenSavedReviewKeepsFirstCommit(t *testing.T) {
	for _, mode := range []string{"temporary mismatch", "moved twice", "board changed"} {
		t.Run(mode, func(t *testing.T) {
			stubBoard(t, true)
			stubPage(t)
			posted := stubReview(t, nil)
			m := openBoardKey(t, listModel(t))
			u := m.prRow()
			head := func(sha string) {
				info := m.prs[u]
				info.Head = sha
				m.prs[u] = info
				m.prPages[u].page.Head = sha
			}
			enter := tea.KeyMsg{Type: tea.KeyEnter}
			m, _ = key(m, runes("x"))
			m, _ = key(m, runes("original"))
			head("def456")
			m, _ = key(m, enter)
			m, _ = key(m, runes("x"))
			if m.prScr.review == nil || m.earlierReview(m.prScr.review) != "abc123" {
				t.Fatal("missing first draft")
			}
			m, _ = key(m, runes(" with edit"))
			switch mode {
			case "temporary mismatch":
				m.prPages[u].page.Head = "abc123"
				m, _ = key(m, enter)
				head("def456")
			case "moved twice":
				head("ghi789")
				m, _ = key(m, enter)
			case "board changed":
				m.selectPR(boardFix)
				m.selectPR(u)
			}
			if m.prPosting != "" || m.prScr.review != nil {
				t.Fatal("expected a second saved draft")
			}
			m, _ = key(m, runes("x"))
			r := m.prScr.review
			if r == nil || r.box.Value() != "original with edit" {
				t.Fatal("lost the edited body")
			}
			if old := m.earlierReview(r); old != "abc123" {
				t.Errorf("attributed to %q", old)
			}
			target := m.prs[u].Head
			m, cmd := key(m, enter)
			if cmd != nil || m.prScr.review == nil || !m.prScr.review.asking || m.prPosting != "" {
				t.Fatal("posted without confirming reuse")
			}
			m, cmd = key(m, runes("y"))
			m = runAll(t, m, cmd)
			if len(*posted) != 1 || (*posted)[0].Commit != target || (*posted)[0].Body != "original with edit" {
				t.Error("confirmation lost the target or text")
			}
		})
	}
}
