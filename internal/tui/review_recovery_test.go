package tui

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/state"
)

func reloadReviewDrafts(t *testing.T, before model) model {
	t.Helper()
	data, err := json.Marshal(before.uiState())
	if err != nil {
		t.Fatal(err)
	}
	var saved uiState
	if err = json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	after := listModel(t)
	after.restore(saved)
	if after.prPosting != "" || after.prScr != nil {
		t.Fatal("restart restored a posting action or an editor")
	}
	return openBoardKey(t, after)
}

func TestFailedConvertedReviewKeepsOtherComment(t *testing.T) {
	for _, finish := range []string{"discard", "success", "restart"} {
		t.Run(finish, func(t *testing.T) {
			stubBoard(t, false)
			stubPage(t)
			posts := stubReview(t, errors.New("offline"))
			m := openBoardKey(t, listModel(t))
			enter, esc := tea.KeyMsg{Type: tea.KeyEnter}, tea.KeyMsg{Type: tea.KeyEsc}
			m = tap(t, m, runes("c"), runes("first"), enter, runes("x"), runes("second"))
			u := m.prScr.sel
			p := m.prs[u]
			p.State = "MERGED"
			m.prs[u] = p
			m = tap(t, m, enter, esc)
			if m.prScr.review == nil || m.prScr.review.box.Value() != "second" {
				t.Fatal("back lost the edit")
			}
			m = tap(t, m, enter, runes("y"))
			if len(*posts) != 2 || (*posts)[1].Kind != github.ReviewComment {
				t.Fatal("missing conversion")
			}
			if finish == "restart" {
				m = reloadReviewDrafts(t, m)
			}
			m = tap(t, m, runes("c"))
			if got := m.prScr.review.box.Value(); got != "first" {
				t.Fatalf("earlier comment replaced by %q", got)
			}
			m = tap(t, m, runes(" edited"), enter, runes("c"))
			if got := m.prScr.review.box.Value(); got != "first edited" {
				t.Fatalf("retry changed draft order %q", got)
			}
			if finish == "success" {
				stubReview(t, nil)
				m = tap(t, m, enter)
			} else {
				m = tap(t, m, esc)
			}
			m = tap(t, m, runes("c"))
			if got := m.prScr.review.box.Value(); got != "second" {
				t.Fatalf("lost converted comment: %q", got)
			}
			m = tap(t, m, esc, runes("c"))
			if got := m.prScr.review.box.Value(); got != "" {
				t.Fatalf("duplicated on retry: %q", got)
			}
		})
	}
}

func TestParkedVerdictSurvivesUpdateAsText(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	posts := stubReview(t, nil)
	m := openBoardKey(t, listModel(t))
	u := m.prScr.sel
	m = tap(t, m, runes("a"), runes("keep this note"), tea.KeyMsg{Type: tea.KeyEnter})
	if !m.prScr.review.asking {
		t.Fatal("expected confirmation")
	}
	m.setPRRow(boardFix)
	m = reloadReviewDrafts(t, m)
	m.setPRRow(boardFix)
	m = tap(t, m, runes("c"))
	if m.prScr.review.box.Value() != "" {
		t.Error("wrong PR inherited draft")
	}
	m = tap(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	m.setPRRow(u)
	m = tap(t, m, runes("a"))
	if r := m.prScr.review; r == nil || r.asking || r.box.Value() != "keep this note" || len(*posts) != 0 {
		t.Fatal("did not recover just the text")
	}
	m = tap(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	m = reloadReviewDrafts(t, m)
	m = tap(t, m, runes("a"))
	if m.prScr.review.box.Value() != "" {
		t.Fatal("discarded text came back")
	}
}

func TestAutomaticRestartWaitsForReviewDrafts(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	m := openBoardKey(t, listModel(t))
	m = tap(t, m, runes("c"), runes("still typing"))
	m.blurred = true
	if m.updateBlocker() == "" {
		t.Error("an automatic restart could interrupt a review")
	}
	m.prScr.review.box.SetValue(strings.Repeat("x", draftCarryMax+1))
	m.setPRRow(boardFix)
	m.prScr = nil
	if m.waitReason() == "" {
		t.Error("oversize review ignored")
	}
}

func TestRecoveredLineNeedsFreshConfirmation(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	stubFiles(t)
	posts := stubReview(t, errors.New("offline"))
	m := listModel(t)
	m.height = 60
	m = openBoardKey(t, m)
	enter := tea.KeyMsg{Type: tea.KeyEnter}
	m = tap(t, m, tea.KeyMsg{Type: tea.KeyShiftTab}, enter, runes("j"), runes("j"), runes("c"), runes("remove this?"), enter)
	if len(*posts) != 1 || (*posts)[0].Kind != github.ReviewLine {
		t.Fatalf("no failed line comment: %+v", *posts)
	}
	u := m.prScr.sel
	move := func(head string) {
		p := m.prs[u]
		p.Head = head
		m.prs[u] = p
		m.prPages[u].page.Head = head
		m.prFiles[u].head = head
	}
	move("def456")
	m = tap(t, m, runes("c"), enter)
	if len(*posts) != 1 || m.prScr.review == nil || !m.prScr.review.asking {
		t.Fatal("recovered draft sent without consent")
	}
	v := strip2(m.View())
	for _, want := range []string{"abc123", "def456", "widget.go:1", "LEFT", "remove this?", "y post"} {
		if !strings.Contains(v, want) {
			t.Errorf("missing %q in confirmation", want)
		}
	}
	seen := m.webFocus()
	move("ghi789")
	if seen == m.webFocus() {
		t.Fatal("stale confirmation still accepted by browser")
	}
	m = tap(t, m, runes("y"))
	if len(*posts) != 1 || m.prScr.review == nil || m.prScr.review.asking || m.prScr.review.box.Value() != "remove this?" {
		t.Error("a queued yes acted on a different revision")
	}
	m = tap(t, m, enter, runes("c"), enter)
	if m.prScr.review == nil || !m.prScr.review.asking || !strings.Contains(strip2(m.View()), "abc123") {
		t.Fatal("lost first revision")
	}
	m = tap(t, m, runes("y"))
	if len(*posts) != 2 || (*posts)[1].Commit != "ghi789" || (*posts)[1].Path != "widget.go" || (*posts)[1].Line != 1 || (*posts)[1].Side != "LEFT" || (*posts)[1].Body != "remove this?" {
		t.Fatalf("posts %+v", *posts)
	}
}

func TestParkedReviewOnFinishedPRRemainsRecoverable(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	posts := stubReview(t, nil)
	m := openBoardKey(t, listModel(t))
	u := m.prScr.sel
	m = tap(t, m, runes("x"), runes("ask about this"))
	m.setPRRow(boardFix)
	m = reloadReviewDrafts(t, m)
	info := m.prs[u]
	info.State = "MERGED"
	m.prs[u] = info
	m = tap(t, m, runes("c"))
	if r := m.prScr.review; r == nil || r.box.Value() != "ask about this" || r.asking {
		t.Fatal("draft stranded after merge")
	}
	// Reopening a closed PR while c has the keyboard must never turn a
	// recovered comment back into a request for changes.
	info.State = "OPEN"
	m.prs[u] = info
	m = tap(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if len(*posts) != 0 || m.prScr.review == nil || !m.prScr.review.asComment {
		t.Fatal("comment did not ask for confirmation")
	}
	m = tap(t, m, runes("y"))
	if len(*posts) != 1 || (*posts)[0].Kind != github.ReviewComment || (*posts)[0].Body != "ask about this" {
		t.Fatalf("posts %+v", *posts)
	}
}

func TestRecoveredCommentCannotReturnAsVerdict(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	posts := stubReview(t, nil)
	m := openBoardKey(t, listModel(t))
	u := m.prScr.sel
	m = tap(t, m, runes("x"), runes("maybe"))
	m.setPRRow(boardFix)
	m = reloadReviewDrafts(t, m)
	p := m.prs[u]
	p.State = "CLOSED"
	m.prs[u] = p
	m = tap(t, m, runes("c"), runes(" later"))
	if r := m.prScr.review; r == nil || !r.commentOnly {
		t.Fatal("missing recovered comment")
	}
	m.setPRRow(boardFix)
	m = reloadReviewDrafts(t, m)
	m = tap(t, m, runes("x"))
	if r := m.prScr.review; r == nil || r.box.Value() != "" {
		t.Fatal("recovered comment became a request for changes")
	}
	m = tap(t, m, tea.KeyMsg{Type: tea.KeyEsc}, runes("c"))
	if r := m.prScr.review; r == nil || r.box.Value() != "maybe later" || len(*posts) != 0 {
		t.Fatal("comment not kept after parking again")
	}
}

func TestReadyRestartWaitsForReviewResult(t *testing.T) {
	defer func(v string) { state.Version = v }(state.Version)
	state.Version = "0.24.1"
	for _, result := range []string{"edit", "success", "failure"} {
		t.Run(result, func(t *testing.T) {
			stubBoard(t, false)
			stubPage(t)
			stubReview(t, errors.New("offline"))
			m := openBoardKey(t, listModel(t))
			enter := tea.KeyMsg{Type: tea.KeyEnter}
			m = tap(t, m, runes("c"), runes("old"), enter, runes("c"), runes(" edit"))
			p := m.prScr.review.post
			var post tea.Cmd
			if result != "edit" {
				if result == "success" {
					stubReview(t, nil)
				}
				m, post = key(m, enter)
				if post == nil || m.prPosting == "" {
					t.Fatal("missing post")
				}
			}
			now := latestMsg{kind: checkNow, installed: "0.25.0", path: "/brew/bin/ccs"}
			v, _ := m.Update(now)
			m = v.(model)
			if m.quitting || m.restart != "" || !m.readyNow() {
				t.Errorf("restarted before %s finished", result)
			}
			if result == "edit" {
				m.setPRRow(boardFix)
			} else {
				m = runAll(t, m, post)
			}
			want := "old edit"
			if result == "success" {
				want = ""
			}
			v, _ = m.Update(now)
			m = v.(model)
			if !m.quitting || m.restart != now.path || m.firstReview(p).Body != want {
				t.Fatalf("restart %q saved %q want %q", m.restart, m.firstReview(p).Body, want)
			}
		})
	}
}
