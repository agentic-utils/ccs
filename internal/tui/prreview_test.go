package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/github"
)

// stubReview records each review post instead of asking GitHub, failing
// with err when it isn't nil.
func stubReview(t *testing.T, err error) *[]github.ReviewPost {
	t.Helper()
	oldLookup := github.PRActLookup
	github.PRActLookup = func(string) (map[string]github.PRInfo, error) { return nil, nil }
	t.Cleanup(func() { github.PRActLookup = oldLookup })
	old := postReview
	var posts []github.ReviewPost
	postReview = func(p github.ReviewPost) error {
		posts = append(posts, p)
		return err
	}
	t.Cleanup(func() { postReview = old })
	return &posts
}

// a opens a box, Enter asks and only y sends the approval, so typing at the
// wrong screen can't approve. Esc drops it. The page is then read again.
func TestPRScreenApprovesOnYes(t *testing.T) {
	stubBoard(t, false)
	calls := stubPage(t)
	posts := stubReview(t, nil)
	m := openBoardKey(t, listModel(t))
	m, cmd := key(m, runes("a"))
	if cmd != nil || m.prScr.review == nil {
		t.Fatal("a opens the box, posting nothing")
	}
	if v := strip2(m.View()); !strings.Contains(v, "approve acme/widgets#11 (as you, on GitHub)") || !strings.Contains(v, "enter approve") {
		t.Errorf("the box:\n%s", v)
	}
	for range 5 {
		if m, _ = key(m, runes("a")); m.prScr.review == nil || len(*posts) != 0 {
			t.Fatal("a held down only types")
		}
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.prScr.review != nil || len(*posts) != 0 || !strings.Contains(m.prActNote, "not posted") {
		t.Fatalf("esc drops it: %q", m.prActNote)
	}
	m, _ = key(m, runes("a"))
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil || m.prPosting != "" {
		t.Fatal("enter asks, posting nothing")
	}
	if v := strip2(m.View()); !strings.Contains(v, "approve acme/widgets#11?") || !strings.Contains(v, "with no note") || !strings.Contains(v, "y approve") {
		t.Errorf("the question:\n%s", v)
	}
	m, cmd = key(m, runes("y"))
	if cmd == nil || m.prPosting != boardReady {
		t.Fatal("y approves")
	}
	m = runAll(t, m, cmd)
	if len(*posts) != 1 || (*posts)[0] != (github.ReviewPost{Kind: github.ReviewApprove, Commit: "abc123", URL: boardReady}) {
		t.Errorf("one approval: %+v", *posts)
	}
	if m.prPosting != "" || m.prActNote != "approved acme/widgets#11" || m.prActBad {
		t.Errorf("the outcome shown: %q", m.prActNote)
	}
	if n := len(*calls); n != 2 || !(*calls)[1].force {
		t.Errorf("the page read again so the approval shows: %v", *calls)
	}
}

// The approval's question shows the note that will be posted; n and Esc go
// back to it as it was, and no other key, nor a paste, does anything.
func TestPRScreenApprovalQuestion(t *testing.T) {
	posts := stubReview(t, nil)
	stubBoard(t, false)
	stubPage(t)
	m := openBoardKey(t, listModel(t))
	m = typeIn(m, "api") // meant for somewhere else
	enter := tea.KeyMsg{Type: tea.KeyEnter}
	m, _ = key(m, enter)
	if v := strip2(m.View()); !strings.Contains(v, "with the note: pi") || !strings.Contains(v, "n back to the note") {
		t.Fatalf("the note is shown:\n%s", v)
	}
	for _, k := range []tea.KeyMsg{enter, runes("x"), runes(" "), runes("a"), {Type: tea.KeyTab}, {Type: tea.KeyDown}, {Type: tea.KeyRunes, Runes: []rune("yes"), Paste: true}, {Type: tea.KeyRunes, Runes: []rune("y"), Paste: true}} {
		var cmd tea.Cmd
		if m, cmd = key(m, k); cmd != nil || m.prScr.review == nil || !m.prScr.review.asking || m.prScr.review.box.Value() != "pi" {
			t.Fatalf("%q does nothing", k)
		}
	}
	for _, k := range []tea.KeyMsg{runes("n"), {Type: tea.KeyEsc}} {
		if m, _ = key(m, k); m.prScr.review == nil || m.prScr.review.asking || m.prScr.review.box.Value() != "pi" {
			t.Fatalf("%q goes back to the note", k)
		}
		m, _ = key(m, enter)
	}
	m, cmd := key(m, runes("y"))
	runAll(t, m, cmd)
	if len(*posts) != 1 || (*posts)[0].Body != "pi" {
		t.Errorf("one approval with its note: %+v", *posts)
	}
}

// x opens a box: Enter on nothing says so, letters type (y included), Enter
// posts it.
func TestPRScreenRequestsChanges(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	posts := stubReview(t, nil)
	m := openBoardKey(t, listModel(t))
	m, _ = key(m, runes("x"))
	if m.prScr.review == nil || m.keyboardBox() != &m.prScr.review.box {
		t.Fatal("x opens a box with the keys")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.prScr.review == nil || !m.prActBad {
		t.Error("enter on an empty box says to type first")
	}
	m = listType(m, "yes, rename it")
	if len(*posts) != 0 || m.prScr.review.box.Value() != "yes, rename it" {
		t.Fatalf("letters type, y included: %q", m.prScr.review.box.Value())
	}
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m = runAll(t, m, cmd)
	if len(*posts) != 1 || (*posts)[0].Kind != github.ReviewChanges || (*posts)[0].Body != "yes, rename it" {
		t.Errorf("posted: %+v", *posts)
	}
	if m.prActNote != "requested changes on acme/widgets#11" {
		t.Errorf("outcome: %q", m.prActNote)
	}
}

// Text GitHub refused is there again under the same key, and only for that PR.
func TestPRScreenKeepsTextThatFailedToPost(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	stubReview(t, errors.New("GitHub refused it: made-up"))
	m := openBoardKey(t, listModel(t))
	m, _ = key(m, runes("c"))
	m = listType(m, "a long comment")
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m = runAll(t, m, cmd)
	if !m.prActBad || !strings.Contains(m.prActNote, "your text is kept") {
		t.Errorf("it says so: %q", m.prActNote)
	}
	m, _ = key(m, runes("x"))
	if v := m.prScr.review.box.Value(); v != "" {
		t.Errorf("another action starts empty: %q", v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	m, _ = key(m, runes("c"))
	if v := m.prScr.review.box.Value(); v != "a long comment" {
		t.Errorf("c has it again: %q", v)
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
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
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
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyShiftTab})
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
	if v := strip2(m.View()); !strings.Contains(v, "comment on acme/widgets#11 · widget.go:2") {
		t.Errorf("the box names the line:\n%s", v)
	}
	m = listType(m, "name this better")
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyEnter})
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
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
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

func TestReviewThreadKeys(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	posts := stubReview(t, nil)
	m := openBoardKey(t, listModel(t))
	sc := m.prScr
	th := &m.prPages[sc.sel].page.Threads[0]
	th.ID, th.CanReply, th.CanResolve = "T1", true, true
	sc.pane = true
	sc.cache = &prPageCache{}
	c := m.pageParts(m.prPaneWidth())
	sc.actCur = c.starts[1]
	m, _ = key(m, runes("c"))
	if sc.review == nil || !strings.Contains(sc.review.what, "@dave on widget.go:2") {
		t.Fatalf("reply: %+v", sc.review)
	}
	m = listType(m, "fixed")
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m = runAll(t, m, cmd)
	if len(*posts) != 1 || (*posts)[0].Thread != "T1" || (*posts)[0].Body != "fixed" {
		t.Fatal(*posts)
	}
	th = &m.prPages[sc.sel].page.Threads[0]
	th.ID, th.CanResolve = "T1", true
	m.prTab = partDiff
	sc.diffCache.threads = map[int]string{0: "T1"}
	m, cmd = key(m, runes("R"))
	m = runAll(t, m, cmd)
	if len(*posts) != 2 || (*posts)[1].Kind != github.ReviewResolve || !strings.Contains(m.prActNote, "^Z") {
		t.Fatalf("%v %s", *posts, m.prActNote)
	}
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyCtrlZ})
	m = runAll(t, m, cmd)
	if len(*posts) != 3 || (*posts)[2].Kind != github.ReviewReopen || (*posts)[2].Thread != "T1" {
		t.Fatal(*posts)
	}
}

func TestReviewQuotedReply(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	posts := stubReview(t, errors.New("offline"))
	m := openBoardKey(t, listModel(t))
	sc := m.prScr
	sc.pane = true
	m.pageParts(m.prPaneWidth())
	m, _ = key(m, runes("c"))
	m = listType(m, "Thank you")
	if v := strip2(m.View()); !strings.Contains(v, "> Ship it.") || !strings.Contains(v, "@carol") {
		t.Fatal("missing quote preview")
	}
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m = runAll(t, m, cmd)
	if len(*posts) != 1 || (*posts)[0].Body != "> Ship it.\n\n@carol Thank you" || (*posts)[0].Kind != github.ReviewComment {
		t.Fatal(*posts)
	}
	sc.actCur = sc.cache.starts[2]
	m, _ = key(m, runes("c"))
	if sc.review.box.Value() != "" || !strings.Contains(strip2(m.View()), "> Looks handy.") {
		t.Fatal("comment reused another draft")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	sc.actCur = 0
	m, _ = key(m, runes("c"))
	if sc.review.box.Value() != "Thank you" {
		t.Fatal("failed reply lost")
	}
}

func TestReviewThreadCountsAfterResolveAndUndo(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	posts := stubReview(t, nil)
	m := openBoardKey(t, listModel(t))
	u := m.prScr.sel
	p := m.prs[u]
	p.Unresolved = 8
	m.prs[u] = p
	stale := p
	stale.AsOf = time.Now().Add(-time.Minute)
	github.PRActLookup = func(url string) (map[string]github.PRInfo, error) {
		if (*posts)[len(*posts)-1].Kind == github.ReviewResolve {
			p.Unresolved = 7
		} else {
			p.Unresolved = 8
		}
		return map[string]github.PRInfo{url: p}, nil
	}
	m.prScr.pane = true
	m.prTab = partDiff
	th := &m.prPages[u].page.Threads[0]
	th.ID, th.CanResolve = "T1", true
	m.prScr.diffCache.threads = map[int]string{0: "T1"}
	for i, k := range []tea.KeyMsg{runes("R"), {Type: tea.KeyCtrlZ}} {
		var cmd tea.Cmd
		m, cmd = key(m, k)
		m = runAll(t, m, cmd)
		stale.Unresolved = 8 - i
		m.applyPRs(prDoneMsg{infos: map[string]github.PRInfo{u: stale}})
		want := []string{"7", "8"}[i]
		_, row := m.boardLines(github.PRRow{PR: u}, "", time.Now(), 140)
		facts := strip2(strings.Join(m.pageParts(140).facts, " "))
		if !strings.Contains(facts, "threads "+want+" unresolved") {
			t.Errorf("wrong facts: %s", facts)
		}
		if !strings.Contains(strip2(row), want+" threads answered") {
			t.Errorf("want %s, got %s", want, strip2(row))
		}
	}
}

func TestPRScreenFinishedReview(t *testing.T) {
	for _, state := range []string{"MERGED", "CLOSED"} {
		t.Run(state, func(t *testing.T) {
			stubBoard(t, false)
			stubPage(t)
			posts := stubReview(t, nil)
			m := openBoardKey(t, listModel(t))
			u := m.prScr.sel
			p := m.prs[u]
			p.State = state
			m.prs[u] = p
			for _, w := range []int{80, 190} {
				m.width = w
				for _, pane := range []bool{false, true} {
					m.prScr.pane = pane
					h := strip2(m.prScreenHints())
					if strings.Contains(h, "approve") || strings.Contains(h, "request changes") {
						t.Errorf("obsolete hints: %s", h)
					}
				}
			}
			m.prScr.pane = false
			for _, k := range []string{"a", "x"} {
				m, _ = key(m, runes(k))
				if m.prScr.review != nil || !strings.Contains(m.prActNote, strings.ToLower(state)) {
					t.Fatalf("unexpected %s: %s", k, m.prActNote)
				}
			}
			m, _ = key(m, runes("c"))
			if m.prScr.review == nil || m.prScr.review.post.Kind != github.ReviewComment {
				t.Fatal("comment unavailable")
			}
			if len(*posts) != 0 {
				t.Fatal("unexpected post")
			}
		})
	}
}

func TestPRScreenFinishedDraft(t *testing.T) {
	for _, k := range []string{"a", "x"} {
		t.Run(k, func(t *testing.T) {
			stubBoard(t, false)
			stubPage(t)
			posts := stubReview(t, nil)
			m := openBoardKey(t, listModel(t))
			u := m.prScr.sel
			enter := tea.KeyMsg{Type: tea.KeyEnter}
			m, _ = key(m, runes(k))
			m, _ = key(m, runes("keep this"))
			if k == "a" {
				m, _ = key(m, enter)
			}
			focus := m.webFocus()
			p := m.prs[u]
			p.State = "MERGED"
			m.prs[u] = p
			if focus == m.webFocus() {
				t.Error("stale browser keys still match")
			}
			if k == "a" {
				m, _ = key(m, runes("y"))
			}
			m, cmd := key(m, enter)
			if cmd != nil || m.prScr.review == nil || !strings.Contains(strip2(m.View()), "as a comment") {
				t.Fatal("missing comment confirmation")
			}
			m, cmd = key(m, runes("y"))
			m = runAll(t, m, cmd)
			if len(*posts) != 1 || (*posts)[0].Kind != github.ReviewComment || (*posts)[0].Body != "keep this" || (*posts)[0].URL != u {
				t.Fatalf("posts: %+v", *posts)
			}
		})
	}
}
