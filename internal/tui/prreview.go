package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Reviewing from the PR screen (^G): a approves the selected PR, x requests
// changes, c comments, on the diff line under the cursor when the diff has
// the keys, else on the PR's conversation. Each goes out as the user on
// GitHub and can't be taken back, so each opens a box: Enter sends what is in
// it, Esc drops it. An approval, which needs no text and can let the PR merge,
// asks after Enter, naming the PR and showing the note: y approves, n or Esc
// goes back to the box, and no other key does anything.
// The box is in the right pane, with the keyboard (prReviewBox): under the diff
// line it's about, else at the pane's foot. The outcome is above the hint row. Posting is github.PostReview through ghCall, one at a time,
// off the UI goroutine; the outcome is shown as a PR action's is (prActNote)
// and logged to the activity log without its text, and the page is read again
// so the post shows. A post that failed keeps its text for the same key
// (prUnsent).

// prReview is a review action being written.
type prReview struct {
	post github.ReviewPost
	what string // what it is: "comment on acme/widgets#11 · widget.go:12"
	box  textinput.Model
	// Enter on an approval: y or n is awaited, the box waiting under it.
	asking    bool
	asComment bool // asking to post a draft after the PR ended
}

type reviewDraft struct{ body, commit string }

func (m *model) keepReview(p github.ReviewPost, body string) {
	key := unsentKey(p)
	if strings.TrimSpace(body) == "" {
		delete(m.prUnsent, key)
		return
	}
	if m.prUnsent == nil {
		m.prUnsent = map[string]reviewDraft{}
	}
	// Saving again is not consent to reuse a draft on the new commit.
	// Explicit confirmation clears the saved entry before we try the post.
	if original := m.prUnsent[key].commit; original != "" {
		p.Commit = original
	}
	m.prUnsent[key] = reviewDraft{body: body, commit: p.Commit}
}

func (r *prReview) verdict() bool {
	return r.post.Kind == github.ReviewApprove || r.post.Kind == github.ReviewChanges
}

// All displayed sources have to agree on what is being reviewed.
// A draft PR can be reviewed even when it cannot be merged.
func (m model) reviewHead(u string) string {
	info := m.prs[u]
	if info.State != "OPEN" {
		return ""
	}
	head := info.MergeHead()
	if page := m.prPages[u]; page != nil && page.page.Head != "" {
		if head != "" && head != page.page.Head {
			return ""
		}
		head = page.page.Head
	}
	if w := info.Watched; w != nil && w.Head != "" && w.Head != head {
		return ""
	}
	if files := m.prFiles[u]; files != nil && !files.at.IsZero() && files.head != head {
		return ""
	}
	return head
}

func (m model) changedReview(r *prReview) bool {
	return r.verdict() && m.endedDraft(r) == "" && m.reviewHead(r.post.URL) != r.post.Commit
}

func (m model) earlierReview(r *prReview) string {
	if r.verdict() {
		if old := m.prUnsent[unsentKey(r.post)].commit; old != r.post.Commit {
			return old
		}
	}
	return ""
}

func reviewSHA(commit string) string { return commit[:min(len(commit), 8)] }

// unsentKey is where a post that failed keeps its text: the same action on
// the same PR, and line.
func unsentKey(p github.ReviewPost) string {
	return fmt.Sprintf("%s %s %s:%d %s", p.Kind, p.URL, p.Path, p.Line, p.Side) + " " + p.Thread + " " + p.ReplyTarget
}

// prReviewDoneMsg is a review post's outcome.
type prReviewDoneMsg struct {
	post github.ReviewPost
	info github.PRInfo
	err  error
}

// postReview posts a review action; stubbed in tests.
var postReview = github.PostReview

func (m model) reviewEnded(url string) string {
	switch m.prs[url].State {
	case "MERGED":
		return "merged"
	case "CLOSED":
		return "closed"
	}
	return ""
}

func (m model) endedDraft(r *prReview) string {
	if r.post.Kind == github.ReviewApprove || r.post.Kind == github.ReviewChanges {
		return m.reviewEnded(r.post.URL)
	}
	return ""
}

// prReviewStart starts the review action key k names on the selected PR,
// ok false for a key that isn't one.
func (m *model) prReviewStart(k string) (tea.Cmd, bool) {
	sc := m.prScr
	if k != "a" && k != "x" && k != "c" && k != "R" {
		return nil, false
	}
	if sc.sel == "" {
		return nil, true
	}
	if m.prPosting != "" {
		m.prActNote, m.prActBad = "still posting the last review: wait for it", true
		return nil, true
	}
	if state := m.reviewEnded(sc.sel); state != "" && (k == "a" || k == "x") {
		m.prActNote, m.prActBad = prAddress(sc.sel)+" is "+state+" · c to comment", false
		return nil, true
	}
	target := m.selectedActivity()
	t, onThread := m.selectedThread()
	if k == "R" {
		if !onThread {
			m.prActNote = "select a review thread in the pane first"
			return nil, true
		}
		if t.ID == "" || (!t.Resolved && !t.CanResolve) || (t.Resolved && !t.CanReopen) {
			m.prActNote = "cannot change this thread on GitHub (r refreshes permissions)"
			return nil, true
		}
		kind := github.ReviewResolve
		if t.Resolved {
			kind = github.ReviewReopen
		}
		return m.postReviewCmd(github.ReviewPost{URL: sc.sel, Thread: t.ID, Path: threadPlace(t), Kind: kind}), true
	}
	addr := prAddress(sc.sel)
	r := &prReview{post: github.ReviewPost{URL: sc.sel}}
	switch {
	case k == "a":
		r.post.Kind, r.what = github.ReviewApprove, "approve "+addr
	case k == "x":
		r.post.Kind, r.what = github.ReviewChanges, "request changes on "+addr
	case target.author != "" && strings.TrimSpace(target.body) != "":
		quote := strings.Join(strings.Fields(target.body), " ")
		if ansi.StringWidth(quote) > 96 {
			quote = ansi.Truncate(quote, 96, "…")
		}
		r.post.Kind = github.ReviewComment
		r.post.ReplyTarget = target.id
		r.post.QuotePrefix = "> " + quote + "\n\n@" + target.author + " "
		r.what = "reply to @" + target.author + " on " + addr
	case onThread:
		if !t.CanReply || t.ID == "" {
			m.prActNote = "cannot reply to this thread (r refreshes permissions)"
			return nil, true
		}
		r.post.Kind, r.post.Thread = github.ReviewReply, t.ID
		who := "thread"
		if n := len(t.Comments); n > 0 {
			who = "@" + t.Comments[0].Author
		}
		r.what = "reply to " + who + " on " + threadPlace(t) + " · " + addr
	case m.prDiffView && sc.pane:
		m.diffLines(m.prPaneWidth()) // as it is now, the cursor kept on its line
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
		r.what = fmt.Sprintf("comment on %s · %s:%d", addr, t.path, t.line)
		if t.side == "LEFT" {
			r.what += " (the removed line)"
		}
	default:
		r.post.Kind, r.what = github.ReviewComment, "comment on "+addr
	}
	if r.verdict() {
		r.post.Commit = m.reviewHead(sc.sel)
		if r.post.Commit == "" {
			m.prActNote, m.prActBad = "Check the current commit first · r refreshes the PR", true
			return nil, true
		}
	}
	r.box = newTextBox()
	r.box.Prompt = "› "
	if r.post.QuotePrefix != "" {
		r.box.Prompt = "@" + target.author + " "
	}
	r.box.Placeholder = "type it, then enter"
	if r.post.Kind == github.ReviewApprove {
		r.box.Placeholder = "a note, if you want one"
	}
	r.box.CharLimit = 0
	r.box.Cursor.SetMode(cursor.CursorStatic)
	r.box.Focus()
	r.box.SetValue(m.prUnsent[unsentKey(r.post)].body)
	r.box.CursorEnd()
	sc.editRev++
	sc.review = r
	return nil, true
}

// prReviewKey is a key while a review action's box is open: it takes every key
// but Enter, which sends it (only an approval may be empty), and Esc, which
// drops it. An approval's Enter asks y/n first.
func (m model) prReviewKey(k string, msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	sc := m.prScr
	r := sc.review
	if isChord(k) { // the box has the keyboard: no chord does anything, nor types its letter
		return m, nil
	}
	ended := m.endedDraft(r) != ""
	if m.changedReview(r) {
		// A queued yes must never publish a note or become part of it.
		if k == "enter" {
			m.keepReview(r.post, r.box.Value())
			sc.review = nil
			m.prActNote, m.prActBad = "Commit changed. Check the new diff before reviewing again.", true
			return m, nil
		}
		if r.asking {
			r.asking, r.asComment = false, false
			return m, nil
		}
	}
	if r.asking && ended && !r.asComment {
		// A yes meant for an approval must never publish a comment.
		r.asking = false
		return m, nil
	}
	if r.asking {
		switch k {
		case "y", "Y":
			sc.review = nil
			delete(m.prUnsent, unsentKey(r.post))
			if r.asComment {
				r.post.Kind, r.post.Commit = github.ReviewComment, ""
			}
			return m, m.postReviewCmd(r.post)
		case "n", "N", "esc":
			r.asking, r.asComment = false, false // the note as it was
		}
		return m, nil
	}
	m.prActNote, m.prActBad = "", false
	switch k {
	case "esc":
		sc.review = nil
		delete(m.prUnsent, unsentKey(r.post))
		m.prActNote = "not posted"
		return m, nil
	case "enter":
		r.post.Body = strings.TrimSpace(r.box.Value())
		if r.post.Body == "" && (ended || r.post.Kind != github.ReviewApprove) {
			m.prActNote, m.prActBad = "type it first, or esc to drop it", true
			return m, nil
		}
		if ended || r.post.Kind == github.ReviewApprove || m.earlierReview(r) != "" {
			r.asComment = ended
			r.asking = true
			return m, nil
		}
		sc.review = nil
		delete(m.prUnsent, unsentKey(r.post))
		r.post.Body = r.post.QuotePrefix + r.post.Body
		return m, m.postReviewCmd(r.post)
	}
	var cmd tea.Cmd
	r.box, cmd = editKey(r.box, msg)
	return m, cmd
}

// postReviewCmd posts p off the UI goroutine.
func (m *model) postReviewCmd(p github.ReviewPost) tea.Cmd {
	m.prPosting = p.URL
	switch p.Kind {
	case github.ReviewResolve, github.ReviewReopen:
	// Changing a thread's state isn't posting a comment.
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
		done := prReviewDoneMsg{post: p}
		// The page and the PR status are separate reads. A watcher snapshot can
		// predate this write. Ask GitHub for the thread counts and verdict.
		// A failed read must never turn a successful write into a retry.
		switch p.Kind {
		case github.ReviewResolve, github.ReviewReopen, github.ReviewReply, github.ReviewLine, github.ReviewApprove, github.ReviewChanges:
			infos, _ := github.PRActLookup(p.URL)
			done.info = infos[p.URL]
		}
		return done, reviewDone(p)
	})
}

// reviewFailed is how a review that wasn't posted reads.
func reviewFailed(p github.ReviewPost, err error) string {
	what := "comment on "
	switch p.Kind {
	case github.ReviewResolve, github.ReviewReopen, github.ReviewReply:
		what = string(p.Kind) + " thread on "
	case github.ReviewApprove:
		what = "approve "
	case github.ReviewChanges:
		what = "request changes on "
	case github.ReviewLine:
		what = fmt.Sprintf("comment on %s:%d in ", p.Path, p.Line)
	}
	return "couldn't " + what + prAddress(p.URL) + ": " + err.Error()
}

// reviewDone is how a posted review reads.
func reviewDone(p github.ReviewPost) string {
	addr := prAddress(p.URL)
	switch p.Kind {
	case github.ReviewApprove:
		return "approved " + addr
	case github.ReviewResolve:
		return "resolved " + p.Path + " in " + addr
	case github.ReviewReopen:
		return "reopened " + p.Path + " in " + addr
	case github.ReviewReply:
		return "replied on " + addr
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
		if p.Body != "" {
			m.keepReview(p, strings.TrimPrefix(p.Body, p.QuotePrefix))
			m.prActNote += " (your text is kept: the same key opens it again)"
		}
		return nil
	}
	state.LogActivity("pr review: %s on %s posted", p.Kind, p.URL)
	if msg.info.State != "" && !msg.info.Older(m.prs[p.URL]) {
		m.takeActInfo(p.URL, msg.info)
	}
	m.prActNote, m.prActBad = reviewDone(p), false
	if p.Kind == github.ReviewResolve || p.Kind == github.ReviewReopen {
		inverse := p
		inverse.Kind = github.ReviewResolve
		if p.Kind == github.ReviewResolve {
			inverse.Kind = github.ReviewReopen
		}
		m.keepThreadUndo(inverse)
		m.prActNote += " · ^Z undo"
	}
	if m.prScr == nil {
		return nil
	}
	if m.prScr.sel == p.URL {
		if p.Kind == github.ReviewReply && p.Thread != "" {
			if t, ok := m.threadByKey(p.Thread); ok && !m.prScr.threadOpen(t) {
				m.prScr.flipThread(p.Thread)
			}
		}
		m.prScr.follow = p.Kind != github.ReviewResolve && p.Kind != github.ReviewReopen
	}
	if st := m.prPages[p.URL]; st != nil && st.busy {
		st.reread = true
		return nil
	}
	return m.pageCmd(p.URL, true)
}

// reviewOnLine: the review being written is on a line of the diff, so its box
// goes under that line, not at the pane's foot.
func (m model) reviewOnLine() bool {
	return m.prScr != nil && m.prScr.review != nil && m.prScr.review.post.Kind == github.ReviewLine && m.prDiffView
}

// prReviewBox is the review being written, for a pane width wide: what it is,
// its text wrapped to a few rows that follow the cursor (fieldRows), its keys
// and what it said, or an approval's question; nothing when none is.
func (m model) prReviewBox(width int) []string {
	if m.prScr == nil || m.prScr.review == nil {
		return nil
	}
	r := m.prScr.review
	inner := max(width-6, 10) // a column clear either side, the border and its padding
	send := "post it"
	if r.post.Kind == github.ReviewApprove {
		send = "approve"
	}
	changed := m.changedReview(r)
	if r.asking && !changed {
		if state := m.endedDraft(r); state != "" && !r.asComment {
			rows := strings.Split(ansi.Wrap(prAddress(r.post.URL)+" is "+state+". Your note is still here.", inner, ""), "\n")
			return reviewFrame(append(rows, "enter back to the note"), inner)
		}
		p := r.post
		if r.asComment {
			p.Kind = github.ReviewComment
		}
		return reviewFrame(reviewQuestion(p, inner), inner)
	}
	rows := []string{ansi.Truncate("\033[1m"+r.what+"\033[0m \033[90m(as you, on GitHub)", inner, "…") + "\033[0m"}
	if changed {
		if r.asking {
			rows = strings.Split(ansi.Wrap("Commit changed. Your note is still here.", inner, ""), "\n")
			return reviewFrame(append(rows, ansi.Truncate(hints(keyEnter, "keep draft", keyEsc, "back"), inner, "…")), inner)
		}
		rows = strings.Split(ansi.Wrap("Commit changed since "+reviewSHA(r.post.Commit)+". Check the new diff.", inner, ""), "\n")
		send = "keep draft"
	} else if state := m.endedDraft(r); state != "" {
		rows = strings.Split(ansi.Wrap(prAddress(r.post.URL)+" is "+state, inner, ""), "\n")
		send = "preview comment"
	} else if r.verdict() {
		label := "Commit " + reviewSHA(r.post.Commit)
		if old := m.earlierReview(r); old != "" {
			label += " · draft from " + reviewSHA(old)
			send = "preview"
		}
		rows = append(rows, strings.Split(ansi.Wrap(label, inner, ""), "\n")...)
	}
	if r.post.QuotePrefix != "" {
		quote, _, _ := strings.Cut(r.post.QuotePrefix, "\n")
		rows = append(rows, strings.Split(ansi.Hardwrap(quote, inner, false), "\n")...)
		rows = append(rows, "")
	}
	val := []rune(r.box.Value())
	prompt := r.box.Prompt
	if r.post.QuotePrefix != "" && ansi.StringWidth(prompt) > inner-10 {
		rows = append(rows, strings.Split(ansi.Hardwrap(strings.TrimSpace(prompt), inner, false), "\n")...)
		prompt = ""
	}
	placeholder := r.box.Placeholder
	if m.endedDraft(r) != "" {
		placeholder = "type a comment"
	}
	rows = append(rows, fieldRows(prompt, val, min(max(r.box.Position(), 0), len(val)), placeholder, inner, true)...)
	if m.prActNote != "" {
		rows = append(rows, noteLines(m.prActNote, m.prActBad, inner)...)
	}
	rows = append(rows, "\033[90m"+ansi.Truncate(hints(keyEnter, send, keyEsc, "drop it"), inner, "…")+"\033[0m")
	return reviewFrame(rows, inner)
}

// reviewQuestion is what y answers before an approval or converted comment goes out: the PR, and
// the note as it will be posted.
func reviewQuestion(p github.ReviewPost, inner int) []string {
	action, question := "approve", "approve "+prAddress(p.URL)
	if p.Kind == github.ReviewChanges {
		action, question = "request changes", "request changes on "+prAddress(p.URL)
	}
	if p.Kind == github.ReviewComment {
		action, question = "post", "post on "+prAddress(p.URL)+" as a comment"
	}
	rows := strings.Split(ansi.Wrap("\033[1m"+question+"?\033[0m \033[90mas you, on GitHub\033[0m", inner, ""), "\n")
	if p.Kind != github.ReviewComment && p.Commit != "" {
		rows = append(rows, "Commit "+reviewSHA(p.Commit))
	}
	if p.Body == "" {
		rows = append(rows, "with no note")
	} else {
		note := strings.Split(ansi.Wrap("with the note: "+transcript.CleanText(p.Body), inner, ""), "\n")
		if len(note) > menuBoxMaxLines {
			note = append(note[:menuBoxMaxLines-1], ansi.Truncate(note[menuBoxMaxLines-1], inner-2, "")+" …")
		}
		rows = append(rows, note...)
	}
	return append(carryStyles(rows), "\033[90m"+ansi.Truncate(hints("y", action, "n", "back to the note"), inner, "…")+"\033[0m")
}

// reviewFrame is the box round rows, inner wide.
func reviewFrame(rows []string, inner int) []string {
	box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(palAccent).
		Padding(0, 1).Width(inner + 2).Render(strings.Join(rows, "\n"))
	out := strings.Split(box, "\n")
	for i := range out {
		out[i] = " " + out[i]
	}
	return out
}

func (m model) selectedActivity() activityTarget {
	sc := m.prScr
	if !sc.pane || sc.descOpen || m.prDiffView || sc.cache == nil {
		return activityTarget{}
	}
	return sc.cache.targets[sc.actCur]
}

func (m model) selectedThread() (github.PRThread, bool) {
	return m.threadAt(m.prScr.prPlace)
}

func (m model) threadAt(p prPlace) (github.PRThread, bool) {
	if m.prScr.pane {
		if m.prDiffView && p.diffCache != nil {
			return m.threadByKey(p.diffCache.threads[p.diffCur])
		}
		if !m.prDiffView && !m.prScr.descOpen && p.cache != nil {
			return m.threadByKey(p.cache.targets[p.actCur].thread)
		}
	}
	return github.PRThread{}, false
}

func (m *model) keepThreadUndo(p github.ReviewPost) {
	m.didUndoable(string(p.Kind)+" "+p.Path+" in "+prAddress(p.URL), func(m *model) tea.Cmd {
		if m.prPosting != "" {
			m.keepThreadUndo(p)
			m.note("still posting, try undo again shortly")
			return nil
		}
		return m.postReviewCmd(p)
	})
}
