package tui

import (
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/github"
)

// stubReview records each review post instead of asking GitHub, failing
// with err when it isn't nil.
func stubReview(t *testing.T, err error) *[]github.ReviewPost {
	t.Helper()
	old := postReview
	var posts []github.ReviewPost
	postReview = func(p github.ReviewPost) error {
		posts = append(posts, p)
		return err
	}
	t.Cleanup(func() { postReview = old })
	return &posts
}

// a asks before approving; only y posts, any other key is ignored, n
// drops it. Once posted the outcome shows and the page is read again.
func TestPRScreenApprovesAfterYes(t *testing.T) {
	stubBoard(t, false)
	calls := stubPage(t)
	posts := stubReview(t, nil)
	m := openBoardKey(t, listModel(t))
	m, cmd := key(m, runes("a"))
	if cmd != nil || m.prScr.review == nil {
		t.Fatal("a asks first, posting nothing")
	}
	if v := strip2(m.View()); !strings.Contains(v, "Approve acme/widgets#11 on GitHub, as you?") || !strings.Contains(v, "y approve") {
		t.Errorf("the question:\n%s", v)
	}
	m, _ = key(m, runes("j"))
	if m.prScr.review == nil || m.prScr.sel != boardReady || len(*posts) != 0 {
		t.Fatal("other keys are ignored while it asks")
	}
	m, _ = key(m, runes("n"))
	if m.prScr.review != nil || len(*posts) != 0 || !strings.Contains(m.prActNote, "not approved") {
		t.Fatalf("n drops it: %q", m.prActNote)
	}
	m, _ = key(m, runes("a"))
	m, cmd = key(m, runes("y"))
	if cmd == nil || m.prPosting != boardReady {
		t.Fatal("y posts it")
	}
	m = runAll(t, m, cmd)
	if len(*posts) != 1 || (*posts)[0] != (github.ReviewPost{Kind: github.ReviewApprove, URL: boardReady}) {
		t.Errorf("one approval: %+v", *posts)
	}
	if m.prPosting != "" || m.prActNote != "approved acme/widgets#11" || m.prActBad {
		t.Errorf("the outcome shown: %q", m.prActNote)
	}
	if n := len(*calls); n != 2 || !(*calls)[1].force {
		t.Errorf("the page read again so the approval shows: %v", *calls)
	}
}

// x opens a box: Enter on nothing says so, letters type (y included), Enter
// asks, n goes back to the box with the text kept, y posts it.
func TestPRScreenRequestsChanges(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	posts := stubReview(t, nil)
	m := openBoardKey(t, listModel(t))
	m, _ = key(m, runes("x"))
	if m.prScr.review == nil || !m.prScr.review.typing || m.keyboardBox() != &m.prScr.review.box {
		t.Fatal("x opens a box with the keys")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if !m.prScr.review.typing || !m.prActBad {
		t.Error("enter on an empty box says to type first")
	}
	m = listType(m, "yes, rename it")
	if len(*posts) != 0 || m.prScr.review.box.Value() != "yes, rename it" {
		t.Fatalf("letters type, y included: %q", m.prScr.review.box.Value())
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	v := strip2(m.View())
	if m.prScr.review.typing || !strings.Contains(v, "Request changes on acme/widgets#11 on GitHub, as you?") || !strings.Contains(v, "│ yes, rename it") {
		t.Fatalf("enter asks, quoting the text:\n%s", v)
	}
	m, _ = key(m, runes("n"))
	if !m.prScr.review.typing || m.prScr.review.box.Value() != "yes, rename it" {
		t.Fatal("n goes back to the box, the text kept")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m, cmd := key(m, runes("y"))
	m = runAll(t, m, cmd)
	if len(*posts) != 1 || (*posts)[0].Kind != github.ReviewChanges || (*posts)[0].Body != "yes, rename it" {
		t.Errorf("posted: %+v", *posts)
	}
	if m.prActNote != "requested changes on acme/widgets#11" {
		t.Errorf("outcome: %q", m.prActNote)
	}
}

// c from the list comments on the PR; Esc in its box drops it.
func TestPRScreenCommentsOnThePR(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	posts := stubReview(t, nil)
	m := openBoardKey(t, listModel(t))
	m, _ = key(m, runes("c"))
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.prScr == nil || m.prScr.review != nil || m.prActNote != "not posted" {
		t.Fatalf("esc drops it, the screen staying: %q", m.prActNote)
	}
	m, _ = key(m, runes("c"))
	m = listType(m, "looks good")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m, cmd := key(m, runes("y"))
	m = runAll(t, m, cmd)
	if len(*posts) != 1 || (*posts)[0] != (github.ReviewPost{Kind: github.ReviewComment, URL: boardReady, Body: "looks good"}) {
		t.Errorf("a comment on the PR: %+v", *posts)
	}
}

// With the diff's keys, ↑↓ move a cursor and c comments on its line: the
// file, the line on its side, and the head commit. A row that isn't code
// says so.
func TestPRScreenCommentsOnADiffLine(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	stubFiles(t)
	posts := stubReview(t, nil)
	m := listModel(t)
	m.height = 60
	m = openBoardKey(t, m)
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyTab})
	m = runAll(t, m, cmd)
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m = runAll(t, m, cmd)
	if !m.prScr.pane || !strings.Contains(m.View(), "▌") {
		t.Fatal("the diff has the keys, its cursor drawn")
	}
	m, _ = key(m, runes("c"))
	if m.prScr.review != nil || !strings.Contains(m.prActNote, "put the cursor on a code line") {
		t.Fatalf("the file header isn't a line to comment on: %q", m.prActNote)
	}
	m, _ = key(m, runes("j")) // the hunk header
	m, _ = key(m, runes("j")) // -old line
	if m.prScr.diffCur != 2 {
		t.Fatalf("j moves the cursor: %d", m.prScr.diffCur)
	}
	m, _ = key(m, runes("c"))
	if r := m.prScr.review; r == nil || r.post.Side != "LEFT" || r.post.Line != 1 || !strings.Contains(r.what, "the removed line") {
		t.Fatalf("a removed line is commented on its old side: %+v", m.prScr.review)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	m, _ = key(m, runes("j")) // the folded resolved thread under -old line
	m, _ = key(m, runes("c"))
	if m.prScr.review != nil {
		t.Fatal("a thread row isn't a line to comment on")
	}
	m, _ = key(m, runes("j")) // +new line, new line 1
	m, _ = key(m, runes("j")) // +another, new line 2
	m, _ = key(m, runes("c"))
	if v := strip2(m.View()); !strings.Contains(v, "comment on widget.go:2") {
		t.Errorf("the box names the line:\n%s", v)
	}
	m = listType(m, "name this better")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m, cmd = key(m, runes("y"))
	m = runAll(t, m, cmd)
	want := github.ReviewPost{Kind: github.ReviewLine, URL: boardReady, Body: "name this better", Path: "widget.go", Line: 2, Side: "RIGHT", Commit: "abc123"}
	if len(*posts) != 1 || (*posts)[0] != want {
		t.Errorf("a line comment at the head commit: %+v", *posts)
	}
	if m.prActNote != "commented on widget.go:2 in acme/widgets#11" {
		t.Errorf("outcome: %q", m.prActNote)
	}
}

// A refused post says why in red, and one at a time.
func TestPRScreenReviewFailureAndOneAtATime(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	stubReview(t, errors.New("GitHub refused it: can not approve your own pull request"))
	m := openBoardKey(t, listModel(t))
	m, _ = key(m, runes("a"))
	m, cmd := key(m, runes("y"))
	m, _ = key(m, runes("a"))
	if m.prScr.review != nil || !strings.Contains(m.prActNote, "still posting") {
		t.Fatalf("a second review waits for the first: %q", m.prActNote)
	}
	m = runAll(t, m, cmd)
	if !m.prActBad || !strings.Contains(m.prActNote, "couldn't approve acme/widgets#11") || !strings.Contains(m.prActNote, "your own pull request") {
		t.Errorf("the refusal, in red: %q", m.prActNote)
	}
}
