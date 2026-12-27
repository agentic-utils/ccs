package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	tea "github.com/charmbracelet/bubbletea"
)

// No action command runs. Inspect the target which would have been used.
func TestBoardRefreshCannotActOnHiddenRow(t *testing.T) {
	for _, mode := range []string{"replacement", "empty", "mid chord", "same", "filtered", "older"} {
		t.Run(mode, func(t *testing.T) {
			stubBoard(t, true)
			stubPage(t)
			stubMerges(t, github.RepoMerges{Merge: true}, true, nil)
			stubPRActMethods(t, nil)
			m := openBoardKey(t, listModel(t))
			if m.prRow() != boardReady {
				t.Fatalf("selected %q", m.prRow())
			}
			m.prScr.pageScroll, m.prScr.web.pageScroll = 3, 4
			m.prScr.diffCur, m.prScr.web.diffCur = 5, 6
			old := m.webFocus()
			if mode == "mid chord" {
				m = keyType(m, tea.KeyCtrlX)
			}
			b, _ := boardFetch(time.Now())
			b.Updated = m.boardAt.Add(time.Minute)
			b.PRs = []github.PRRow{b.PRs[0]}
			want := boardFix
			switch mode {
			case "empty":
				b.PRs = nil
				want = ""
			case "same":
				b.PRs = append(b.PRs, m.board[1])
				want = boardReady
			case "older":
				b.Updated = m.boardAt.Add(-time.Minute)
				want = boardReady
			case "filtered":
				b.PRs = append(b.PRs, m.board[1])
				b.PRs[1].Info.Title = "renamed"
				b.PRs[1].Info.Read = time.Now().Add(time.Hour)
				m.prScr.filter.SetValue("add")
				want = ""
			}
			res, _ := m.Update(boardMsg{b: b})
			m = res.(model)
			if m.prRow() != want || m.screenSel() != want {
				t.Errorf("target %q, selection %q, want %q", m.prRow(), m.screenSel(), want)
			}
			// Check before rendering. A short page at the browser's own
			// dimensions legitimately clamps a synthetic offset to zero.
			sc := m.prScr
			pos := [4]int{sc.pageScroll, sc.web.pageScroll, sc.diffCur, sc.web.diffCur}
			if want == boardReady {
				if pos != [4]int{3, 4, 5, 6} {
					t.Errorf("reset the selection that stayed: %v", pos)
				}
			} else if old == m.webFocus() || pos != [4]int{} {
				t.Errorf("stale position %v or focus", pos)
			}
			snap := m.webSnapshot(webSnapReq{force: true, topCols: 120, paneCols: 80, rows: 32})
			var marked string
			for _, r := range snap.rows {
				if r.sel {
					marked = r.id
				}
			}
			if snap.sel != want || marked != want {
				t.Errorf("browser target %q, highlight %q, want %q", snap.sel, marked, want)
			}
			if want == boardReady {
				return
			}
			if mode == "mid chord" {
				m = listType(m, "m")
			} else {
				m, _ = chord(m, "m")
			}
			if _, ok := m.prActing[boardReady]; ok || m.prAsk != nil && m.prAsk.url == boardReady {
				t.Error("still tried to merge the hidden PR")
			}
		})
	}
}

func TestBoardRefreshParksReview(t *testing.T) {
	for _, mode := range []string{"watch", "empty", "foreground", "seek", "same"} {
		t.Run(mode, func(t *testing.T) {
			stubBoard(t, true)
			pages := stubPage(t)
			stubReview(t, nil)
			m := openBoardKey(t, listModel(t))
			m, _ = key(m, runes("c"))
			m, _ = key(m, runes("keep these words"))
			saved := m.prScr.review.post
			b, _ := boardFetch(time.Now())
			b.Updated = m.boardAt.Add(time.Minute)
			switch mode {
			case "empty":
				b.PRs = nil
			case "seek":
				m.prScr.want = boardFix
			case "same":
			default:
				b.PRs = b.PRs[:1]
			}
			var msg tea.Msg = savedBoardMsg{prev: m.watchFile, b: b}
			if mode == "foreground" || mode == "seek" {
				msg = boardMsg{b: b}
			}
			count := len(*pages)
			res, _ := m.Update(msg)
			m = res.(model)
			if mode == "same" {
				if m.prScr.review == nil || m.prScr.review.box.Value() != "keep these words" {
					t.Fatal("disturbed a visible editor")
				}
				return
			}
			if len(*pages) != count {
				t.Error("read an unexpected page")
			}
			if m.prScr.review != nil {
				t.Error("an editor for the previous selection still has the keys")
			}
			if m.prUnsent[unsentKey(saved)].body != "keep these words" || !strings.Contains(m.prActNote, "kept") {
				t.Errorf("lost the draft or explanation: %q", m.prActNote)
			}
			m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
			if m.prPosting != "" {
				t.Fatal("Enter posted to the previous selection")
			}
			full, _ := boardFetch(time.Now())
			full.Updated = b.Updated.Add(time.Minute)
			m.applySavedBoard(savedBoardMsg{prev: m.watchFile, b: full})
			m.selectPR(saved.URL)
			m.prScr.pane = false
			m.prReviewStart("c")
			if r := m.prScr.review; r == nil || r.post.URL != saved.URL || r.box.Value() != "keep these words" {
				t.Fatal("original target did not recover its comment")
			}
		})
	}
}

func TestBoardRefreshAfterTabsOrStatus(t *testing.T) {
	for _, mode := range []string{"parent", "status", "pending merge"} {
		t.Run(mode, func(t *testing.T) {
			stubBoard(t, true)
			stubPage(t)
			m := openBoardKey(t, listModel(t))
			if mode == "status" {
				m.prScr.filter.SetValue("add")
				info := m.prs[boardReady]
				info.Title = "different"
				info.Read = time.Now().Add(time.Hour)
				res, _ := m.Update(prDoneMsg{infos: map[string]github.PRInfo{boardReady: info}})
				m = res.(model)
				if m.prRow() != "" || len(m.screenRows()) > 0 {
					t.Fatal("a rename hid the row but kept its target")
				}
				return
			}
			if mode == "parent" {
				m.beginTabs(m.filtered[m.cursor].conv, nil)
				m.linksOpen = true
			} else {
				stubMerges(t, github.RepoMerges{Merge: true}, true, nil)
				info := m.prs[boardReady]
				info.BlockedBy = []string{boardFix}
				m.prs[boardReady] = info
				m, _ = chord(m, "m")
				if m.prAsk == nil || m.prAsk.url != boardReady {
					t.Fatal("wanted dependency confirmation")
				}
			}
			b, _ := boardFetch(time.Now())
			b.Updated = m.boardAt.Add(time.Minute)
			b.PRs = b.PRs[:1]
			res, _ := m.Update(savedBoardMsg{prev: m.watchFile, b: b})
			m = res.(model)
			if mode == "parent" {
				m.closePopup()
			}
			if m.prRow() != boardFix || m.prAsk != nil {
				t.Fatal("retained the old target")
			}
			m, _ = key(m, runes("y"))
			if len(m.prActing) > 0 {
				t.Fatal("accepted a stale yes")
			}
		})
	}
}

func TestBoardTypingAfterRefresh(t *testing.T) {
	for _, empty := range []bool{true, false} {
		stubBoard(t, true)
		stubPage(t)
		stubReview(t, nil)
		m := openBoardKey(t, listModel(t))
		m.width, m.height = 80, 24
		m, _ = key(m, runes("c"))
		if !empty {
			m, _ = key(m, runes("before "))
		}
		original := m.prScr.review.post
		b, _ := boardFetch(time.Now())
		b.Updated = m.boardAt.Add(time.Minute)
		b.PRs = b.PRs[:1]
		n, _ := m.Update(savedBoardMsg{prev: m.watchFile, b: b})
		m = n.(model)
		if m.prRow() != boardFix {
			t.Fatalf("target %s", m.prRow())
		}
		for _, r := range "check this" {
			m, _ = key(m, runes(string(r)))
		}
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
		if m.prPosting != "" || m.prScr.review != nil {
			t.Errorf("typing became a post on %q, editor open %t", m.prPosting, m.prScr.review != nil)
		}
		if !empty && m.prUnsent[unsentKey(original)].body != "before " {
			t.Error("original draft was lost")
		}
		if !strings.Contains(strings.ToLower(strip2(m.View())), "esc") {
			t.Error("missing recovery key")
		}
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
		if m.prScr == nil || m.prRow() != boardFix {
			t.Fatal("Esc must leave the replacement selected")
		}
		m, _ = key(m, runes("c"))
		if r := m.prScr.review; r == nil || r.post.URL != boardFix || r.box.Value() != "" {
			t.Fatal("deliberate comment unavailable or carried over text")
		}
	}
}
