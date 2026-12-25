package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Reviewing from the PR screen (^G): a approves the selected PR, x requests
// changes, c comments, on the diff line under the cursor when the diff has
// the keys, else on the PR's conversation. Each goes out as the user on
// GitHub, so each asks y/n first: an approval at once, the others once
// their text is typed (Enter ends the box, Esc drops it). The question, the
// box and the outcome sit above the hint row (prReviewLines) and own the
// keyboard while they're up. Posting is github.PostReview through ghCall,
// one at a time, off the UI goroutine; the outcome is shown as a PR
// action's is (prActNote) and logged to the activity log without its text,
// and the page is read again so the post shows.

// prReview is a review action being written or asked about.
type prReview struct {
	post   github.ReviewPost
	what   string // what it is, for the question: "comment on widget.go:12"
	box    textinput.Model
	typing bool // the box has the keys; else the y/n question does
}

// prReviewDoneMsg is a review post's outcome.
type prReviewDoneMsg struct {
	post github.ReviewPost
	err  error
}

// postReview posts a review action; stubbed in tests.
var postReview = github.PostReview

// prReviewStart starts the review action key k names on the selected PR,
// ok false for a key that isn't one.
func (m *model) prReviewStart(k string) (tea.Cmd, bool) {
	sc := m.prScr
	if k != "a" && k != "x" && k != "c" {
		return nil, false
	}
	if sc.sel == "" {
		return nil, true
	}
	if m.prPosting != "" {
		m.prActNote, m.prActBad = "still posting the last review: wait for it", true
		return nil, true
	}
	addr := prAddress(sc.sel)
	r := &prReview{post: github.ReviewPost{URL: sc.sel}}
	switch {
	case k == "a":
		r.post.Kind, r.what = github.ReviewApprove, "approve "+addr
	case k == "x":
		r.post.Kind, r.what, r.typing = github.ReviewChanges, "request changes on "+addr, true
	case m.prDiffView && sc.pane:
		t, ok := m.diffTargetAt(sc.diffCur)
		if !ok {
			m.prActNote, m.prActBad = "put the cursor on a code line to comment on it (from the list, c comments on the PR)", true
			return nil, true
		}
		head := m.pageHead(sc.sel)
		if head == "" {
			m.prActNote, m.prActBad = "its head commit isn't known yet: r reads it, then c again", true
			return nil, true
		}
		r.post.Kind, r.post.Path, r.post.Line, r.post.Side, r.post.Commit = github.ReviewLine, t.path, t.line, t.side, head
		r.what = fmt.Sprintf("comment on %s:%d", t.path, t.line)
		if t.side == "LEFT" {
			r.what += " (the removed line)"
		}
		r.typing = true
	default:
		r.post.Kind, r.what, r.typing = github.ReviewComment, "comment on "+addr, true
	}
	if r.typing {
		r.box = textinput.New()
		r.box.Prompt = "› "
		r.box.Placeholder = "type it, then enter"
		r.box.CharLimit = 0
		r.box.Cursor.SetMode(cursor.CursorStatic)
		r.box.Focus()
	}
	sc.review = r
	return nil, true
}

// prReviewKey is a key while a review action is up: its box takes every
// key but Enter (to the question) and Esc (drops it); the question takes
// y (post), n (back to the box, or drops an approval) and Esc (drops it),
// ignoring the rest so a stray key can't post or lose it.
func (m model) prReviewKey(k string, msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	sc := m.prScr
	r := sc.review
	m.prActNote, m.prActBad = "", false
	if r.typing {
		switch k {
		case "esc":
			sc.review = nil
			m.prActNote = "not posted"
			return m, nil
		case "enter":
			if strings.TrimSpace(r.box.Value()) == "" {
				m.prActNote, m.prActBad = "type it first, or esc to drop it", true
				return m, nil
			}
			r.post.Body = strings.TrimSpace(r.box.Value())
			r.typing = false
			return m, nil
		}
		var cmd tea.Cmd
		r.box, cmd = editKey(r.box, msg)
		return m, cmd
	}
	switch k {
	case "y":
		sc.review = nil
		return m, m.postReviewCmd(r.post)
	case "n":
		if r.post.Kind == github.ReviewApprove {
			sc.review = nil
			m.prActNote = "not approved"
			return m, nil
		}
		r.typing = true
	case "esc":
		sc.review = nil
		m.prActNote = "not posted"
	}
	return m, nil
}

// postReviewCmd posts p off the UI goroutine.
func (m *model) postReviewCmd(p github.ReviewPost) tea.Cmd {
	m.prPosting = p.URL
	switch p.Kind {
	case github.ReviewApprove:
		stats.Record("tui.pr_approve", stats.Key)
	case github.ReviewChanges:
		stats.Record("tui.pr_request_changes", stats.Key)
	case github.ReviewLine:
		stats.Record("tui.pr_line_comment", stats.Key)
	default:
		stats.Record("tui.pr_comment", stats.Key)
	}
	return prSeenThrough(func() (tea.Msg, string) {
		err := postReview(p)
		if err != nil {
			return prReviewDoneMsg{post: p, err: err}, reviewFailed(p, err)
		}
		return prReviewDoneMsg{post: p}, reviewDone(p)
	})
}

// reviewFailed is how a review that wasn't posted reads.
func reviewFailed(p github.ReviewPost, err error) string {
	return "couldn't " + strings.ReplaceAll(string(p.Kind), "_", " ") + " " + prAddress(p.URL) + ": " + err.Error()
}

// reviewDone is how a posted review reads.
func reviewDone(p github.ReviewPost) string {
	addr := prAddress(p.URL)
	switch p.Kind {
	case github.ReviewApprove:
		return "approved " + addr
	case github.ReviewChanges:
		return "requested changes on " + addr
	case github.ReviewLine:
		return fmt.Sprintf("commented on %s:%d in %s", p.Path, p.Line, addr)
	}
	return "commented on " + addr
}

// applyPRReview shows a review post's outcome, logs it (never its text),
// and reads the page again so the post shows.
func (m *model) applyPRReview(msg prReviewDoneMsg) tea.Cmd {
	m.prPosting = ""
	p := msg.post
	if msg.err != nil {
		state.LogActivity("pr review: %s on %s failed: %v", p.Kind, p.URL, msg.err)
		m.prActNote, m.prActBad = reviewFailed(p, msg.err), true
		return nil
	}
	state.LogActivity("pr review: %s on %s posted", p.Kind, p.URL)
	m.prActNote, m.prActBad = reviewDone(p), false
	if m.prScr == nil {
		return nil
	}
	return m.pageCmd(p.URL, true)
}

// prReviewLines is the review action above the hint row: its box with
// what it is, or the y/n question quoting its text, or that one is
// posting; nothing otherwise.
func (m model) prReviewLines(width int) []string {
	sc := m.prScr
	if sc == nil || sc.review == nil {
		if m.prPosting != "" && sc != nil {
			return []string{"\033[90mposting to GitHub…\033[0m"}
		}
		return nil
	}
	r := sc.review
	if r.typing {
		head := "\033[1m" + r.what + "\033[0m \033[90m(as you, on GitHub)\033[0m"
		box := r.box
		box.Width = max(width-4, 10)
		return []string{ansi.Truncate(head, width, "…"), box.View(), "\033[90m" + hints(keyEnter, "review it", keyEsc, "drop it") + "\033[0m"}
	}
	q := strings.ToUpper(r.what[:1]) + r.what[1:] + " on GitHub, as you?"
	lines := wrapIndent("", "\033[1m", q, width)
	if r.post.Body != "" {
		for i, l := range wrapPlain(transcript.CleanText(r.post.Body), max(width-4, 10)) {
			if i == 4 {
				lines = append(lines, "  \033[90m…\033[0m")
				break
			}
			lines = append(lines, "  \033[90m│\033[0m "+l)
		}
	}
	keys := []string{"y", "post it", "n", "edit", keyEsc, "drop it"}
	if r.post.Kind == github.ReviewApprove {
		keys = []string{"y", "approve", "n", "no"}
	}
	return append(lines, "\033[90m"+hints(keys...)+"\033[0m")
}
