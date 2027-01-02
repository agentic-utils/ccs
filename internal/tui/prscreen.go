package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// The PR screen (^G): a screen of its own over the session list, as the
// list is ccs's other screen, with every open PR of yours on the left
// (board.go's rows, grouped ready, needs you, waiting, draft) and the
// selected PR on the right. Esc goes back a level and, from the list,
// closes it; ^G closes it from anywhere in it.
//
// The screen is a focused pane: it owns the keyboard, so its keys are
// single letters, and the ^X chords act on the selected PR as in ^O's PRs
// tab (^X M/D/C/O/S, practions.go). The keys go to the list or to the right
// pane (prScreen.pane). The selected tab persists while ccs runs.
//
//   - the right pane follows the selection with no Enter: what ccs holds of
//     the PR shows at once (its details, the page saved on disk, files read
//     this run), and GitHub is asked once the selection has rested
//     previewDebounce (prSettledMsg), as the session preview waits.
//   - f cycles through conversation, description, diff and actions, keeping each view's place. Tab and
//     Shift+Tab do the same except in ^O, where they switch session tabs.
//   - list: ↑↓ (j/k, ^P/^N) move, Enter or → gives the right pane the keys,
//     / filters the rows (Enter or Esc leaves the box), r asks for the rows
//     again, Esc clears the filter, then closes the screen.
//   - right pane: ↑↓ j k scroll a line, PgUp/PgDn a page, g/G top and bottom,
//     ^P/^N the previous / next PR in the same view, r reads it again, Esc or
//     ← gives the list the keys back.
//   - from either: n/p the next / previous file and ]/[ the next / previous
//     hunk (from the conversation they flip to the diff), Space/b a page down
//     / up, ^D/^U half a page, t shows or folds resolved threads, so a PR can
//     be read without leaving the list.
//   - the conversation pins details above activity, newest first. The
//     description has its own scroll position. Press d to read it and return.
//   - the diff: every file in one stream as GitHub's Files tab draws it, a
//     header row before each, patches coloured (red, green, hunk headers),
//     review threads at their lines; the heading names the file and hunk the
//     view is in. A file GitHub gives no patch for (binary, too large) or one
//     over diffMaxLines is summarised, not drawn.
//
// GitHub is asked only for the selected PR once it has rested, on Tab to
// the diff, or when r is pressed: github.FetchPRPage, one GraphQL query
// saved by the PR's updatedAt, so a PR the shared state says is unchanged
// costs nothing, and github.FetchPRFiles (only while the diff is shown),
// REST through the ETag cache. Never polled: the selected page is read again
// only when the shared state (m.prs, from the board's fetch or a session's
// PR round) says its updatedAt moved (prScreenFollow). The title row says as
// of when, and GitHub's back-off when it is refusing.

// diffMaxLines is the most patch lines drawn for one file; a larger one is
// summarised.
const diffMaxLines = 4000

// prScreen is the PR screen's state while it is open.
type prScreen struct {
	remaining    bool
	actions      *actionView
	jobs         *jobMenu
	typing       webTyping
	editRev      uint64 // distinguish cancelling an edit and re-entering the same text
	sel          string // the selected PR's address
	want         string // the PR to select once an answer lists it (seekPR), until another is selected
	filter       textinput.Model
	navigating   bool // moving through rows with the filter still open
	filtering    bool // the filter box has the keys
	pane         bool // the right pane has the keys
	follow       bool // the page being read shows from its newest: a PR just selected, r at the top, your own comment
	showResolved bool
	threadFlips  map[string]bool
	settle       tea.Cmd            // what the mouse or ccs itself began, which Update starts: a moved selection's rest, a clicked link
	review       *prReview          // a review action being written or asked about (prreview.go)
	parkedReview *interruptedReview // keep an interrupted review from turning typing into commands

	prPlace         // where whoever is being drawn or heard is: the terminal, but for the length of asPage
	web     prPlace // the web page's, which wraps rows at its own width
}

// prPlace is one reader's place on the screen, the terminal's or the web
// page's: a row number means nothing at another width.
type prPlace struct {
	actionCur, actionAt int
	actCur              int
	top                 int    // the first list row in view
	pageScroll          int    // the activity's first line in view
	descScroll          int    // the description's
	newerThan           string // the entry that was the newest when others came in above the view
	anchor              int    // the activity row that stays put when its lines are drawn again: a clicked one, else the top
	wantThread          bool   // waiting for the files to jump to the first unresolved comment
	diffScroll          int
	diffCur             int          // the diff row the cursor is on while the pane has the keys: what c comments on
	cache               *prPageCache // the page's drawn lines, kept between frames
	diffCache           *prDiffCache // the diff's drawn lines
	size                webSize      // the web page's size, zero for the terminal, whose own is the model's
}

// places is both readers' places, for what moves each: another PR, say.
func (sc *prScreen) places() [2]*prPlace { return [2]*prPlace{&sc.prPlace, &sc.web} }

// diffTop puts the diff back at its first line, for both readers.
func (sc *prScreen) diffTop() {
	for _, p := range sc.places() {
		p.diffScroll, p.diffCur, p.wantThread = 0, 0, false
	}
}

// prDiffCache is the diff stream drawn for one key: its lines and where
// each hunk and each file starts.
type prDiffCache struct {
	source       []int // indices of visible files, excluding threads on removed paths
	key          string
	url          string // the PR, "" until its files have been read
	lines        []string
	hunks, files []int
	targets      map[int]diffTarget // the code line on each row that shows one, for a line comment
	place        string             // what the lines are of but for their threads: the PR, its files, the width (keepDiffPlace)
	names        []string           // each file's path
	threads      map[int]string     // the thread on each row that shows one (PRThread.Key)
	open         []int              // the row each unresolved thread starts on
}

// prSettledMsg comes back previewDebounce after the selection moved to url.
type prSettledMsg struct{ url string }

// prPageState is a PR's page as read this run.
type prPageState struct {
	checkedHead, checkedUpdated string // list snapshot at last request, even if GitHub was ahead
	reread                      bool   // a post finished during this read
	page                        github.PRPage
	err                         string
	busy                        bool
}

// prFilesState is a PR's files as read this run.
type prFilesState struct {
	marks       github.FileReviews
	markVersion uint64
	marking     bool
	files       []github.PRFile
	err         string
	busy        bool
	head        string // the page's head they were read at
	at          time.Time
}

// prPageMsg is a page read, or why it couldn't be.
type prPageMsg struct {
	url  string
	page github.PRPage
	err  error
}

// prFilesMsg is a PR's files read, or why they couldn't be.
type prFilesMsg struct {
	marks github.FileReviews
	url   string
	head  string // captured when the read started
	files []github.PRFile
	err   error
}

// Stubbed in tests.
var (
	fetchPRPage  = github.FetchPRPage
	fetchPRFiles = github.FetchPRFiles
	cachedPRPage = github.CachedPRPage
	ghBackoff    = github.Backoff
)

// newPRScreen is a screen with its list focused and nothing selected.
func newPRScreen() *prScreen {
	f := newTextBox()
	f.Prompt = "/ "
	f.Placeholder = "filter"
	f.Cursor.SetMode(cursor.CursorStatic)
	f.Focus()
	place := func() prPlace { return prPlace{cache: &prPageCache{}, diffCache: &prDiffCache{}} }
	return &prScreen{filter: f, prPlace: place(), web: place()}
}

// openPRScreen opens the PR screen on what it last had and asks for the
// rows afresh.
func (m *model) openPRScreen() tea.Cmd {
	m.closeNeeds(false)
	m.prScr = newPRScreen()
	m.chatFocus = false
	return tea.Batch(m.boardCmd(), m.moveScreen(0))
}

// seekPR selects u, the PR the screen was opened on, now if it's listed, else
// when the answer being waited for lists it (applyBoard).
func (m *model) seekPR(u string) tea.Cmd {
	if u == "" || m.prScr == nil {
		return nil
	}
	if !m.prListed(u) {
		m.prScr.want = u
		return nil
	}
	return m.selectPR(u)
}

func (m model) prListed(u string) bool {
	return slices.ContainsFunc(m.prScreenRows(), func(l linkItem) bool { return l.url == u })
}

type interruptedReview struct{ url, note string }

// setPRRow changes only local state, so a background update cannot
// start a lookup. A review still belongs to its original PR even when
// that PR disappears while the editor has the keys.
func (m *model) setPRRow(u string) {
	sc := m.prScr
	if r := sc.review; r != nil {
		body := r.box.Value()
		post := r.post
		if r.commentOnly {
			// The user resumed it with c. Park the edited comment in the
			// (previously empty) comment slot, even if the PR reopens.
			m.dropReview(post)
			post.Kind, post.Commit = github.ReviewComment, ""
		}
		m.keepReview(post, body)
		sc.review = nil
		sc.editRev++
		m.prActBad = true
		m.prActNote = "Selection changed · cancelled " + map[bool]string{true: "the message about ", false: "review of "}[r.tell != nil] + github.PRName(r.post.URL)
		if strings.TrimSpace(body) != "" {
			m.prActNote = "Selection changed · draft kept on " + github.PRName(r.post.URL)
		}
		sc.parkedReview = &interruptedReview{url: r.post.URL, note: m.prActNote}
	}
	if a := m.prAsk; a != nil && a.url == sc.sel {
		m.prAsk = nil
		m.prActNote, m.prActBad = "Selection changed · cancelled action on "+github.PRName(a.url), true
	}
	sc.jobs = nil
	sc.actions = nil
	sc.remaining = false
	sc.sel = u
	m.sel = previewSel{}
	sc.threadFlips = nil
	sc.diffTop()
	sc.pageTop()
}

// selectPR makes u the selected PR: each view back at its top, the page
// saved on disk shown at once when none was read this run, and GitHub
// asked once the selection has rested (prRest).
func (m *model) selectPR(u string) tea.Cmd {
	if m.prScr == nil || u == m.prScr.sel {
		return nil
	}
	m.prScr.want = ""
	m.setPRRow(u)
	if r := m.prScr.parkedReview; r != nil && u == r.url {
		// Returning to the original row is also a deliberate way back.
		m.prScr.parkedReview = nil
		m.prScr.editRev++
	}
	if u == "" {
		return nil
	}
	if st := m.prPages[u]; st == nil || st.page.URL == "" {
		if p, ok := cachedPRPage(u); ok {
			if m.prPages == nil {
				m.prPages = map[string]*prPageState{}
			}
			if st == nil {
				st = &prPageState{}
				m.prPages[u] = st
			}
			st.page = p
		}
	}
	if m.sessionScreen() {
		if _, ok := m.prOwners[u]; !ok {
			return tea.Batch(ownersCmd(u), m.prRest())
		}
	}
	return m.prRest()
}

// prRest waits previewDebounce for the selection to rest, then reads
// what the right pane shows (prPaneFetch); with no debounce (tests), at
// once.
func (m *model) prRest() tea.Cmd {
	sc := m.prScr
	if sc == nil || sc.sel == "" {
		return nil
	}
	if previewDebounce == 0 {
		return m.prPaneFetch()
	}
	u := sc.sel
	return tea.Tick(previewDebounce, func(time.Time) tea.Msg { return prSettledMsg{u} })
}

// applyPRSettled reads the right pane's PR when the selection is still on
// the one that started the wait.
func (m *model) applyPRSettled(msg prSettledMsg) tea.Cmd {
	if m.prScr == nil || m.prScr.sel != msg.url {
		return nil // moved on since: that PR's own wait reads it
	}
	return m.prPaneFetch()
}

// prPaneFetch reads the selected PR's page, and its files while the diff
// is shown; each skips what it holds already current.
func (m *model) prPaneFetch() tea.Cmd {
	sc := m.prScr
	if sc == nil || sc.sel == "" {
		return nil
	}
	if m.actionsVisible() && m.pageHead(sc.sel) != "" {
		if a := sc.actions; a != nil && a.head == m.pageHead(sc.sel) && a.loaded && !a.suspended {
			return nil
		}
		if st := m.prPages[sc.sel]; st != nil && st.page.Head != "" && m.prs[sc.sel].MergeHead() != "" && m.prs[sc.sel].MergeHead() != st.page.Head {
			return m.pageCmd(sc.sel, true)
		}
		return m.actionsFetch()
	}
	page := m.pageCmd(sc.sel, false)
	if page == nil && !m.prPages[sc.sel].busy { // what's held is current: anything read later is news
		sc.follow = false
	}
	if m.showingDiff() {
		cmd := tea.Batch(page, m.filesCmd(sc.sel, false))
		if cmd == nil {
			// Both reads may have completed while another ^O tab was open.
			m.finishThreadJumps()
		}
		return cmd
	}
	return page
}

// closePRScreen goes back to the session list. A PR action still running
// carries on; its outcome is in the activity log.
func (m *model) closePRScreen() {
	if m.prScr == nil {
		return
	}
	m.prScr = nil
	m.dropMarks()
	m.popChord, m.prAsk, m.prActNote, m.prActBad = false, nil, "", false
}

// screenRow is one item of the screen's list: a PR's (url), or on the
// needs-you screen perhaps a session's (needs).
type screenRow struct {
	key, url, section, worker string
	needs                     *needsRow
}

// screenRows is the list's rows: the board's, or everything that needs you
// on that screen, less those the filter hides. The filter matches by the
// search's word rule, a PR over its row as drawn and its address.
func (m model) screenRows() []screenRow {
	rows := m.allScreenRows()
	if m.prScr == nil {
		return rows
	}
	terms := strings.Fields(strings.ToLower(m.prScr.filter.Value()))
	if len(terms) == 0 {
		return rows
	}
	now := time.Now()
	return slices.DeleteFunc(rows, func(r screenRow) bool { return !m.screenMatch(r, terms, now) })
}

func (m model) screenMatch(r screenRow, terms []string, now time.Time) bool {
	text := ""
	if r.url != "" {
		pr := m.screenPR(r)
		text = m.prSearchText(linkItem{url: r.url, from: r.worker}) + " " + m.boardText(pr, now) + " " + github.ShortTitle(m.prs[r.url]) + " " + m.prShort(r.url, m.prs[r.url])
	} else {
		text = r.needs.Name + " " + r.needs.Text + " " + r.section
	}
	return transcript.QueryMatches(strings.ToLower(ansi.Strip(text)+" "+r.url), "", terms)
}

// allScreenRows is screenRows whatever the filter says.
func (m model) allScreenRows() []screenRow {
	if m.sessionScreen() {
		return m.sessionRows()
	}
	if m.needs != nil {
		return m.needsScreenRows()
	}
	var out []screenRow
	for _, it := range m.boardItems() {
		out = append(out, screenRow{key: it.url, url: it.url, section: it.section})
	}
	return out
}

// prScreenRows is the PRs among screenRows.
func (m model) prScreenRows() []linkItem { return prItems(m.screenRows()) }

func prItems(rows []screenRow) []linkItem {
	var out []linkItem
	for _, r := range rows {
		if r.url != "" && (r.needs == nil || !r.needs.done) {
			out = append(out, linkItem{url: r.url, section: r.section})
		}
	}
	return out
}

// screenSel is the selected row's key.
func (m model) screenSel() string {
	if m.needs != nil {
		return m.needs.sel
	}
	return m.prScr.sel
}

// screenCursor is the selected row's index in rows, 0 when it isn't there.
func (m model) screenCursor(rows []screenRow) int {
	sel := m.screenSel()
	return max(slices.IndexFunc(rows, func(r screenRow) bool { return r.key == sel }), 0)
}

// selectRow selects r: its PR, or on the needs-you screen its session.
func (m *model) selectRow(r screenRow) tea.Cmd {
	if m.needs != nil {
		return m.selectNeed(r)
	}
	return m.selectPR(r.url)
}

// screenFilterChanged keeps the action target and the highlighted row
// together, including when the clipboard result arrives after the key.
func (m *model) screenFilterChanged() tea.Cmd {
	m.prScr.navigating = false
	m.prScr.top = 0
	return m.moveScreen(0)
}

// moveScreen moves the selection n rows, clamped, and starts the new
// selection's rest.
func (m *model) moveScreen(n int) tea.Cmd {
	rows := m.screenRows()
	if len(rows) == 0 {
		return m.selectRow(screenRow{})
	}
	return m.selectRow(rows[min(max(m.screenCursor(rows)+n, 0), len(rows)-1)])
}

// pageCmd reads the selected PR's page off the UI goroutine: the saved one
// when the shared state's updatedAt matches and force is false.
func (m *model) pageCmd(u string, force bool) tea.Cmd {
	if u == "" {
		return nil
	}
	if m.prPages == nil {
		m.prPages = map[string]*prPageState{}
	}
	st := m.prPages[u]
	if st == nil {
		st = &prPageState{}
		m.prPages[u] = st
	}
	if st.busy {
		return nil
	}
	p := m.prs[u]
	updated := p.UpdatedAt
	if !force && st.page.URL == u && st.err == "" && updated != "" && st.checkedHead == p.Head && st.checkedUpdated == updated {
		return nil
	}
	if st.headChanged(p) {
		force = true
	}
	if !force && st.page.URL == u && updated != "" && st.page.UpdatedAt == updated {
		return nil // what's held is current
	}
	st.checkedHead, st.checkedUpdated = p.Head, updated
	st.busy = true
	return func() tea.Msg {
		p, err := fetchPRPage(u, updated, force)
		return prPageMsg{url: u, page: p, err: err}
	}
}

// filesCmd reads the selected PR's files off the UI goroutine, unless
// they're held at the page's head already and force is false.
func (m *model) filesCmd(u string, force bool) tea.Cmd {
	if u == "" {
		return nil
	}
	if m.prFiles == nil {
		m.prFiles = map[string]*prFilesState{}
	}
	st := m.prFiles[u]
	if st == nil {
		st = &prFilesState{}
		m.prFiles[u] = st
	}
	if st.busy {
		return nil
	}
	head := m.pageHead(u)
	if !st.at.IsZero() && st.head != head {
		*st = prFilesState{}
	}
	if head == "" && m.prPages[u] != nil && m.prPages[u].busy {
		// The first page can supply a missing head. Wait for its answer
		// instead of reading all the files twice.
		*st = prFilesState{}
		return nil
	}
	if !force && !st.at.IsZero() && st.err == "" {
		return nil
	}
	st.busy = true
	return func() tea.Msg {
		fs, err := fetchPRFiles(u)
		marks, _ := github.LoadFileReviews()
		return prFilesMsg{marks: marks, url: u, head: head, files: fs, err: err}
	}
}

// pageHead is the head commit of u as last read: its page's, else the
// shared PR state's.
func (m model) pageHead(u string) string {
	if st := m.prPages[u]; st != nil && st.page.Head != "" {
		return st.page.Head
	}
	return m.prs[u].MergeHead()
}

// applyPRPage takes a page read. A failed read keeps what was held (or the
// saved page FetchPRPage gave back) with the error beside it. Files held
// at another head are read again while they're on screen.
func (m *model) applyPRPage(msg prPageMsg) tea.Cmd {
	if m.prPages == nil {
		m.prPages = map[string]*prPageState{}
	}
	st := m.prPages[msg.url]
	if st == nil {
		st = &prPageState{}
		m.prPages[msg.url] = st
	}
	st.busy = false
	if st.reread {
		st.reread = false
		return m.pageCmd(msg.url, true)
	}
	st.err = ""
	if msg.err != nil {
		st.err = transcript.Truncate(strings.TrimSpace(transcript.CleanText(msg.err.Error())), 160)
	}
	if msg.page.URL == msg.url {
		st.page = msg.page
		if msg.err == nil {
			if marks, err := github.ObserveAsidePage(msg.page, m.asides[msg.url]); err == nil && marks != nil {
				m.asides = marks
			}
		}
	}
	fs := m.prFiles[msg.url]
	if fs != nil && (!fs.at.IsZero() || fs.err != "") && fs.head != m.pageHead(msg.url) {
		// Stop drawing and targeting the old lines even if the next read
		// fails, or the user has switched away while it was in flight.
		*fs = prFilesState{busy: fs.busy}
	}
	sc := m.prScr
	if sc == nil || sc.sel != msg.url {
		return nil
	}
	if m.actionsVisible() {
		if m.pageHead(msg.url) == "" {
			sc.actions = &actionView{problem: "PR head unavailable · r retry"}
			return nil
		}
		if a := sc.actions; a != nil && a.head == m.pageHead(msg.url) && a.loaded && !a.suspended {
			return nil
		}
		return m.actionsFetch()
	}
	if sc.follow {
		sc.pageTop()
		sc.follow = false
	}
	if !m.showingDiff() {
		return nil
	}
	if fs != nil && fs.at.IsZero() && !fs.busy && fs.err == "" {
		return m.filesCmd(msg.url, false)
	}
	m.finishThreadJumps()
	return nil
}

// applyPRFiles takes a PR's files read.
func (m *model) applyPRFiles(msg prFilesMsg) tea.Cmd {
	if m.prFiles == nil {
		m.prFiles = map[string]*prFilesState{}
	}
	st := m.prFiles[msg.url]
	if st == nil {
		st = &prFilesState{}
		m.prFiles[msg.url] = st
	}
	st.busy = false
	if msg.head != m.pageHead(msg.url) {
		if m.prScr != nil && m.prScr.sel == msg.url && m.showingDiff() {
			return m.filesCmd(msg.url, false)
		}
		return nil
	}
	st.head = msg.head
	if msg.err != nil {
		st.err = transcript.Truncate(strings.TrimSpace(transcript.CleanText(msg.err.Error())), 160)
		return nil
	}
	st.marks = msg.marks
	st.markVersion++
	st.marking = false
	st.err, st.files, st.at = "", msg.files, time.Now()
	m.finishThreadJumps()
	return nil
}

// GitHub timestamps have second precision. A new head can share the
// cached timestamp. Check it once even if the two reads disagree.
func (st *prPageState) headChanged(p github.PRInfo) bool {
	return p.Head != "" && st.page.Head != "" && p.Head != st.page.Head
}

// prScreenFollow reads the selected PR's page again when the shared state
// says it changed since it was read: never a poll, only a change someone
// else already saw.
func (m *model) prScreenFollow() tea.Cmd {
	sc := m.prScr
	if sc == nil || sc.sel == "" {
		return nil
	}
	st := m.prPages[sc.sel]
	if st == nil || st.busy || st.page.URL == "" {
		return nil
	}
	p := m.prs[sc.sel]
	if p.UpdatedAt != "" && p.UpdatedAt != st.page.UpdatedAt || st.headChanged(p) {
		return m.pageCmd(sc.sel, false)
	}
	return nil
}

// prScreenKey handles a key while the PR screen is open: it owns the
// keyboard. k is the key, "^x <letter>" for a chord.
func (m model) prScreenKey(k string, msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	sc := m.prScr
	if sc.review != nil || sc.filtering {
		sc.editRev++
	}
	if k == "ctrl+c" {
		m.quitting = true
		return m, tea.Quit
	}
	// The next letters (including a new "c" and Enter) can be the
	// rest of a comment the user was still typing during a refresh.
	if sc.parkedReview != nil {
		if k == "esc" {
			if m.prActNote == sc.parkedReview.note {
				m.prActNote, m.prActBad = "", false
			}
			sc.parkedReview = nil
			sc.editRev++
		}
		return m, nil
	}
	if k == "^t w" || k == "^t c" {
		m.openPreferences("list_offset")
		return m, nil
	}
	if sc.review != nil { // a review being written or asked about has the keys (prreview.go)
		return m.prReviewKey(k, msg)
	}
	if m.prAsk != nil || (m.mergeWaitHere() != nil && k == "esc") { // a question has the keys until answered
		m, cmd, _ := m.prPopKey(k)
		return m, cmd
	}
	if sc.jobs != nil {
		return m.jobKey(k)
	}
	m.keySeen() // shown until the next key
	if k == "ctrl+z" {
		return m, m.prUndo()
	}
	if letter, ok := strings.CutPrefix(k, "^x "); ok {
		if letter == "p" {
			m.toggleAside()
			return m, nil
		}
		if letter == " " && !m.needsSession() { // from the filter box too, where space is typed
			m.markPR()
			return m, nil
		}
		if letter == "a" { // as in ^O and on the needs-you screen
			m.markAllReady()
			return m, nil
		}
		if strings.Contains("mdcos", letter) && len(letter) == 1 {
			m.popChord = true
			m, cmd, _ := m.prPopKey(letter)
			return m, cmd
		}
		return m, nil // an unknown chord does nothing
	}
	if m.sessionScreen() {
		switch k {
		case "ctrl+o", "ctrl+g", needsChord:
			return m.popKey(k, msg)
		case "tab", "shift+tab":
			m.stepTab(map[string]int{"tab": 1, "shift+tab": -1}[k])
			return m, m.startPRTab()
		}
	}
	if k == needsChord { // straight to the needs-you screen, or closing it
		if m.needs == nil {
			m.closePRScreen()
		}
		return m, m.toggleNeeds()
	}
	if strings.HasPrefix(k, "^t ") {
		return m, nil
	}
	switch {
	case k == "ctrl+g":
		if m.needs != nil { // to every open PR
			stats.Record("tui.all_prs", stats.Key)
			return m, m.openPRScreen()
		}
		m.closePRScreen()
		return m, nil
	case k == "?" && (!sc.filtering || sc.filter.Value() == ""): // after text it's typed, as in the search
		m.helpOpen, m.helpScroll = true, 0
		return m, nil
	}
	if sc.filtering {
		switch k {
		case "enter", "esc":
			sc.filtering = false
			return m, nil
		case "up", "down", "ctrl+p", "ctrl+n":
			rows := m.screenRows()
			down := k == "down" || k == "ctrl+n"
			if len(rows) == 0 || (!down && (!sc.navigating || m.screenCursor(rows) == 0)) {
				sc.navigating = false
				return m, nil
			}
			if !sc.navigating {
				sc.navigating = true
				return m, m.selectRow(rows[0])
			}
			if down {
				return m, m.moveScreen(1)
			}
			return m, m.moveScreen(-1)
		}
		sc.navigating = false
		before := sc.filter.Value()
		var cmd tea.Cmd
		sc.filter, cmd = editKey(sc.filter, msg)
		if sc.filter.Value() != before {
			cmd = tea.Batch(cmd, m.screenFilterChanged())
		}
		return m, cmd
	}
	if m.needsSession() { // the right side is a session's
		return m.needsSessionKey(k, msg)
	}
	if m.actionsVisible() && sc.pane {
		switch k {
		case "o", "enter":
			return m, m.actionChoose(k == "o")
		case "esc":
			if a := sc.actions; a != nil && a.id != 0 {
				sc.actions = &actionView{head: a.head, jobs: a.jobs, loaded: true}
				sc.actions.build()
				for i, j := range a.jobs {
					if j.ID == a.id {
						sc.actionTop(i)
						break
					}
				}
				return m, m.actionsFetch()
			}
		case "r":
			if m.pageHead(sc.sel) == "" {
				return m, m.pageCmd(sc.sel, true)
			}
			return m, m.actionsFetch()
		case "c", "R", "t", "{", "}":
			return m, nil
		}
	}
	switch k {
	case "m": // mark or unmark the selected PR (prbatch.go)
		m.markPR()
		return m, nil
	case "M": // ^X A, which works on every screen, as one key
		m.markAllReady()
		return m, nil
	case "ctrl+o":
		return m, m.sessionFromPR()
	case "o":
		if sc.sel != "" {
			if items := m.jobTargets(); len(items) > 1 {
				sc.jobs = &jobMenu{items: items}
				return m, nil
			}
			stats.Record("tui.link_open", stats.Key)
			return m, openLinkCmd(sc.sel)
		}
		return m, nil
	}
	if k == "i" {
		return m, m.prTellStart()
	}
	if cmd, ok := m.prReviewStart(k); ok {
		return m, cmd
	}
	if k == " " && !sc.pane { // as in ^O; in the right pane it reads a page on
		m.markPR()
		return m, nil
	}
	if cmd, ok := m.prEitherKey(k); ok {
		return m, cmd
	}
	if sc.pane {
		return m.prPaneKey(k)
	}
	return m.prListKey(k)
}

// prEitherKey is a key that does the same with the keys on the list or on
// the right pane: flipping the view, reading the right pane (a page, half a
// page, file to file, hunk to hunk) and folding resolved threads, so a PR
// can be read without leaving the list. Space is only the pane's: on the list
// it marks. ok is false for any other key.
func (m *model) prEitherKey(k string) (tea.Cmd, bool) {
	if m.showingDiff() && m.prScr.sel != "" && (k == "v" || k == "V") {
		return m.reviewFile(k), true
	}
	sc := m.prScr
	switch k {
	case "tab", "shift+tab", "f":
		return m.showPRView(m.nextPRView(k == "shift+tab")), true
	case " ", "b", "ctrl+d", "ctrl+u", "t", "d", "n", "p", "]", "[", "}", "{":
		if sc.sel == "" {
			return nil, true // nothing to read
		}
	}
	switch k {
	case " ":
		m.scrollPane(m.paneRows() - 1)
	case "b":
		m.scrollPane(-(m.paneRows() - 1))
	case "ctrl+d":
		m.scrollPane(max(m.paneRows()/2, 1))
	case "ctrl+u":
		m.scrollPane(-max(m.paneRows()/2, 1))
	case "t":
		if !m.showingDescription() {
			m.toggleResolved()
		}
	case "}", "{":
		return m.nextThread(k == "}"), true
	case "d":
		return m.toggleDescription(), true
	case "n", "p", "]", "[":
		if !m.showingDiff() { // the diff first, where it was left
			return m.showPRView(partDiff), true
		}
		_, hunks, files := m.diffLines(m.prPaneWidth())
		stops := files
		if k == "]" || k == "[" {
			stops = hunks
		}
		from := sc.diffPosition()
		if to := nextStop(stops, from, k == "n" || k == "]"); to != from {
			sc.diffScroll, sc.diffCur = to, to
		}
	default:
		return nil, false
	}
	return nil, true
}

// In the diff the line under review can be well below the top. When
// the list has focus there is no visible cursor, so use the top line.
func (sc *prScreen) diffPosition() int {
	if sc.pane {
		return sc.diffCur
	}
	return sc.diffScroll
}

// nextStop is the first of stops (ascending) after at, or with forward
// false the last before it; at itself when there's none that way.
func nextStop(stops []int, at int, forward bool) int {
	if forward {
		for _, s := range stops {
			if s > at {
				return s
			}
		}
		return at
	}
	for i := len(stops) - 1; i >= 0; i-- {
		if stops[i] < at {
			return stops[i]
		}
	}
	return at
}

func (m model) prView() string {
	if m.prTab == "" {
		return partAct
	}
	return m.prTab
}
func (m model) showingDiff() bool        { return m.prView() == partDiff }
func (m model) showingDescription() bool { return m.prView() == partDesc }

var prViews = []string{partAct, partDesc, partDiff, partActions}
var prTabNames = map[string]string{partAct: "conversation", partDesc: "description", partDiff: "diff", partActions: "actions"}

func (m model) nextPRView(reverse bool) string {
	i := slices.Index(prViews, m.prView())
	if reverse {
		i += len(prViews) - 2
	}
	return prViews[(i+1)%len(prViews)]
}
func (m *model) showPRView(view string) tea.Cmd {
	if view == m.prView() {
		return nil
	}
	if view == partDesc {
		m.prDescBack = m.prView()
	}
	m.prScr.actions = nil
	m.prTab = view
	if m.showingDiff() {
		stats.Record("tui.pr_diff", stats.Key)
	} else {
		// Leaving the diff cancels a jump even if the reader comes back
		// before a pending read completes.
		for _, p := range m.prScr.places() {
			p.wantThread = false
		}
		if m.showingDescription() {
			stats.Record("tui.pr_description", stats.Key)
		} else {
			stats.Record("tui.pr_page", stats.Key)
		}
	}
	return m.prPaneFetch()
}

// prListKey is a key with the list focused.
func (m model) prListKey(k string) (tea.Model, tea.Cmd) {
	sc := m.prScr
	switch k {
	case "esc":
		if sc.filter.Value() != "" {
			sc.filter.SetValue("")
			return m, m.moveScreen(0)
		}
		if m.sessionScreen() {
			m.closePopup()
			return m, nil
		}
		if m.needs != nil {
			m.closeNeeds(false)
		}
		m.closePRScreen()
	case "up", "k", "ctrl+p":
		return m, m.moveScreen(-1)
	case "down", "j", "ctrl+n":
		return m, m.moveScreen(1)
	case "pgup", "pgdown":
		dir := 1
		if k == "pgup" {
			dir = -1
		}
		l := m.prList()
		w := m.prListWidth()
		d := l.layout(w)
		height := m.prBodyRows()
		if d.wrapped {
			height = min(height, m.sideRows()-len(m.prListHead(w)))
		}
		return m, m.moveScreen(d.pageStep(l.cur, dir, height))
	case "home", "g":
		return m, m.moveScreen(-1 << 20)
	case "end", "G":
		return m, m.moveScreen(1 << 20)
	case "/":
		sc.navigating = false
		sc.editRev++
		sc.filtering = true
	case "s": // the selection stays on its PR
		stats.Record("tui.pr_screen_sort", stats.Key)
		m.prOldest = !m.prOldest
		if m.needs != nil {
			m.syncNeeds()
			return m, nil
		}
		return m, m.moveScreen(0)
	case "r":
		stats.Record("tui.pr_screen_refresh", stats.Key)
		return m, m.boardCmd()
	case "enter", "right", "l":
		if sc.sel == "" {
			return m, nil
		}
		sc.pane = true
		return m, m.prPaneFetch() // no wait: it's the one wanted
	}
	return m, nil
}

// prPaneKey is a key with the right pane focused, the conversation or the
// diff.
func (m model) prPaneKey(k string) (tea.Model, tea.Cmd) {
	sc := m.prScr
	page := m.paneRows() - 1
	// move is a key's movement: of the cursor in the diff (the view
	// following it), of the view in the conversation
	move := func(n int) {
		if m.actionsVisible() {
			m.actionMove(n)
			return
		}
		if m.showingDiff() {
			m.moveDiffCursor(n)
		} else if !m.showingDescription() {
			v := m.pageView(m.prPaneWidth(), m.prBodyRows())
			sc.actCur = max(0, min(sc.actCur+n, len(v.act)-1))
			sc.pageScroll = max(0, min(sc.actCur, max(sc.pageScroll, sc.actCur-v.actRows+1)))
			sc.follow = false
		} else {
			m.scrollPage(n)
		}
	}
	switch k {
	case "esc", "left", "h":
		sc.pane = false
	case "up", "k":
		move(-1)
	case "down", "j":
		move(1)
	case "pgup":
		move(-page)
	case "pgdown":
		move(page)
	case "home", "g":
		move(-1 << 30)
	case "end", "G":
		move(1 << 30)
	case "enter":
		if t, ok := m.selectedThread(); ok && t.Resolved && !m.showingDiff() {
			sc.flipThread(t.Key())
		} else {
			m.toggleThreadAt(sc.diffCur)
		}
	case "ctrl+p", "ctrl+n": // the next PR in the same view, as the list would show it
		return m, m.moveScreen(map[string]int{"ctrl+p": -1, "ctrl+n": 1}[k])
	case "r":
		stats.Record("tui.pr_screen_refresh", stats.Key)
		sc.follow = sc.pageScroll == 0
		if m.showingDiff() {
			return m, tea.Batch(m.pageCmd(sc.sel, true), m.filesCmd(sc.sel, true))
		}
		return m, m.pageCmd(sc.sel, true)
	}
	return m, nil
}

// scrollPane scrolls whichever view the right pane shows n rows.
func (m *model) scrollPane(n int) {
	if m.actionsVisible() {
		m.actionMove(n)
		return
	}
	if m.showingDiff() {
		m.scrollDiff(n)
	} else {
		m.scrollPage(n)
	}
}

// scrollDiff scrolls the diff n rows, clamped, the cursor kept in view.
func (m *model) scrollDiff(n int) {
	lines, _, _ := m.diffLines(m.prPaneWidth())
	sc := m.prScr
	sc.diffScroll = min(max(sc.diffScroll+n, 0), max(len(lines)-1, 0)) // past the end, so the last file can sit at the top
	body := max(m.prBodyRows()-1, 1)
	sc.diffCur = min(max(sc.diffCur, sc.diffScroll), sc.diffScroll+body-1, max(len(lines)-1, 0))
}

// moveDiffCursor moves the diff's cursor n rows, clamped, scrolling to keep
// it in view.
func (m *model) moveDiffCursor(n int) {
	lines, _, _ := m.diffLines(m.prPaneWidth())
	sc := m.prScr
	sc.diffCur = min(max(sc.diffCur+n, 0), max(len(lines)-1, 0))
	body := max(m.prBodyRows()-1, 1)
	if sc.diffCur < sc.diffScroll {
		sc.diffScroll = sc.diffCur
	}
	if sc.diffCur >= sc.diffScroll+body {
		sc.diffScroll = sc.diffCur - body + 1
	}
}

// The screen's layout: the title row, a rule, the panes, then the PR
// action line(s) and the hint row.

// prListWidth is the list pane's width: the session list's, wherever a drag
// or ^T W has put it, less where that leaves a pane under 20. ^T L hides the
// list on the main screen only.
func (m model) prListWidth() int {
	if m.prScr != nil && m.prScr.size.list > 0 { // the web page's own columns
		return m.prScr.size.list
	}
	return min(sidebarSized(m.width, m.sidebarOffset), max(m.width-21, 10))
}

// prPaneWidth is the right pane's width, its scrollbar's column included.
func (m model) prPaneWidth() int {
	if m.prScr != nil && m.prScr.size.pane > 0 {
		return m.prScr.size.pane
	}
	return paneBeside(m.width, m.prListWidth())
}

func (m model) boardChordRows() []string {
	if m.prScr == nil || m.needsSession() || !m.chordX || m.prAsk != nil || m.mergeWaitHere() != nil || m.prScr.review != nil || m.prScr.jobs != nil || m.prRow() == "" {
		return nil
	}
	// ^X space marks even in the pane, where plain space scrolls.
	sc := *m.prScr
	sc.pane = false
	m.prScr = &sc
	keys := strings.TrimSpace(ansi.Strip(m.markHints()) + "  " + ansi.Strip(m.prActHints(m.prRow())))
	if label := m.asideLabel(); label != "" {
		keys += "  P " + label
	}
	return wrapIndent("^X ", "\033[90m", keys, m.width)
}

// prFootLines always starts with the rule, also the browser's border.
func (m model) prFootLines() []string {
	width, rule := max(m.width-2, 10), sideRule(m.prListWidth(), m.width, "┴")
	if sc := m.prScr; sc != nil && sc.parkedReview != nil {
		return append([]string{rule}, wrapIndent("", "", sc.parkedReview.note+" · esc continue", width)...)
	}
	if sc := m.prScr; sc != nil && sc.review != nil { // its box, in the pane, has the keyboard, its keys and what it said
		return []string{rule}
	}
	if _, b := m.briefLine(); b.source == actionBrief {
		m.prActNote = ""
	} else if b.source == needsBrief {
		s := *m.needs
		s.note = ""
		m.needs = &s
	}
	lines := []string{rule}
	if m.prPosting != "" {
		lines = append(lines, "\033[90mposting to GitHub…\033[0m")
	}
	if m.prScr != nil && m.prScr.jobs != nil && m.prAsk == nil {
		return append(lines, m.prScreenHints())
	}
	if m.prScr != nil {
		m.chordX = false // the header owns keys, even while an outcome is visible
		u := m.prRow()
		_, done := m.prDone[u]
		_, busy := m.prActing[u]
		if m.prAsk != nil || m.prActNote != "" || m.mergeWaitHere() != nil || done || busy {
			lines = append(lines, m.prActLines(width)...)
		}
		if m.prAsk == nil {
			switch {
			case m.prScr.filtering || m.needsSession() && m.prScr.pane:
				lines = append(lines, m.prScreenHints())
			case !m.prScr.pane && m.prScr.filter.Value() != "":
				lines = append(lines, hints(keyEsc, "clear filter"))
			}
		}
	}
	return append(lines, m.needsNoteLines(width)...)
}

// sideRows is how many rows the panes have.
func (m model) sideRows() int { return max(m.height-sideHead-len(m.prFootLines()), 4) }

// prBodyRows is the rows of a PR's pane under its heading, less a review's
// box at its foot.
func (m model) prBodyRows() int {
	n := m.sideRows() - 1
	if !m.reviewOnLine() {
		n -= len(m.prReviewBox(m.prPaneWidth()))
	}
	return max(n, 1)
}

// prScreenCount is the title's count: every PR, or how many of them the
// filter shows.
func (m model) prScreenCount() string {
	all := len(m.allScreenRows())
	if strings.TrimSpace(m.prScr.filter.Value()) == "" {
		return strconv.Itoa(all)
	}
	return fmt.Sprintf("%d of %d", len(m.screenRows()), all)
}

func (m model) sortLabel() string {
	if m.prOldest {
		return " · oldest first"
	}
	return ""
}

func (m model) boardHeading(name, counts string) string {
	title := "\033[1m" + name + "\033[0m"
	title += "\033[90m" + counts + m.markedText() + m.sortLabel()
	return title
}
func (m model) prListTitle(name, counts, cue string) string {
	now := frameNow()
	title := m.boardHeading(name, counts)
	if warning := m.boardWarning(now); warning != "" {
		// Keep the warning visible even when group counts fill the header.
		room := max(0, m.width-min(ansi.StringWidth(warning), 32)-3)
		title = titlePrefix(room-ansi.StringWidth(title)) + title
		return ansi.Truncate(title, room, "…") + "\033[0m · " + warning
	}
	title = titlePrefix(m.width-ansi.StringWidth(title)) + title
	if cue != "" && ansi.StringWidth(title+" · "+cue) <= m.width {
		title += " · " + cue
	}
	// Leave room for help before adding optional refresh detail.
	room := m.width - ansi.StringWidth(title) - 7
	if room < 10 {
		return title + "\033[0m"
	}
	return title + " · " + m.boardStatus(room-3, now) + "\033[0m"
}

func (m model) withHelp(title string) string {
	gap := m.width - ansi.StringWidth(title) - 6
	if gap < 1 {
		return title
	}
	return title + strings.Repeat(" ", gap) + "\033[90m" + hints("?", "help") + "\033[0m"
}

// prScreenTitle is the title row.
func (m model) prScreenTitle() string {
	if line, _ := m.briefLine(); line != "" {
		return line
	}
	if m.sessionScreen() {
		return m.tabsTitle()
	}
	var title string
	if m.needs != nil {
		title = m.needsTitle()
	} else {
		title = m.prListTitle("all your open PRs", " "+m.prScreenCount(), "")
	}
	if b := ghBackoff(time.Now()); len(b) > 0 {
		title += " \033[33m· GitHub refusing: " + strings.Join(b, ", ") + "\033[0m"
	}
	return m.withHelp(title)
}

// prScreenView draws the PR screen, or the needs-you screen in its place.
func (m model) prScreenView() string {
	lw, pw, rows := m.prListWidth(), m.prPaneWidth(), m.sideRows()
	head := []string{ansi.Truncate(m.prScreenTitle(), m.width, "…") + "\033[0m", sideRule(lw, m.width, "┬")}
	if m.resizing || m.needs != nil && m.prompting() || m.chording() && m.chordOver() { // ^T W's keys, a session's prompt, or a chord's keys, as over the list
		copy(head, m.topRows(m.width))
	}
	left, thumb, size := m.prListPane(lw, rows)
	var right []string
	if m.needsSession() {
		right = m.sessionPane(rows)
	} else {
		right = m.prRightPane(pw, rows)
	}
	out := append(head, joinSides(left, right, lw, pw, rows, thumb, size)...)
	copy(out, m.boardChordRows())
	foot := m.prFootLines()
	out = append(out, foot[0])
	for _, f := range foot[1:] {
		out = append(out, " "+ansi.Truncate(f, m.width-1, "…")+"\033[0m")
	}
	return strings.Join(out, "\n")
}

// prScreenHints is the hint row: what the keys do where the focus is.
func (m model) prScreenHints() string {
	sc := m.prScr
	var pairs []string
	decisions := []string{"a", "approve", "x", "request changes", "i", "tell its session"}
	if m.reviewEnded(sc.sel) != "" {
		decisions = nil
	}
	switch {
	case sc.jobs != nil:
		// The picker consumes the keys. A narrow screen or an active filter
		// must not replace these with actions on the underlying PR.
		return "\033[90m" + hints("↑↓", "choose", keyEnter, "open", keyEsc, "back") + "\033[0m"
	case m.actionsVisible() && sc.pane && !sc.filtering:
		return hints("↑↓", "move", keyEnter, "job / fold", "o", "GitHub", keyEsc, "back", "f", "conversation")
	case sc.filtering:
		pairs = []string{"type", "filter", keyEnter + "/" + keyEsc, "done"}
	case m.needs != nil && m.needsNoSession() && sc.sel == "": // nothing listed
		pairs = []string{"r", "refresh", keyEsc, "back"}
	case m.needsSession():
		pairs = m.needsSessionHints()
	default:
		other, here := prTabNames[m.nextPRView(false)], prTabNames[m.prView()]
		if other == "conversation" {
			if st := m.prPages[sc.sel]; st != nil && len(st.page.Approvals) > 0 {
				other += " (approvals)"
			}
		}
		if sc.pane {
			pairs = []string{"↑↓", map[bool]string{true: "line", false: "scroll"}[m.showingDiff()], "f", other}
		} else {
			pairs = []string{"↑↓", "move", "f", other, keyEnter, "into the " + here, "^D/^U", "scroll it"}
			if m.sessionScreen() {
				pairs = slices.Insert(pairs, 2, keyTab, "tabs")
			}
		}
		if len(m.jobTargets()) > 1 {
			pairs = append([]string{"o", "PR or job"}, pairs...)
		}
		if m.showingDiff() {
			pairs = append(pairs, "n/p", "file", "]/[", "hunk")
			if open, _ := m.openThreads(); open > 0 {
				pairs = append(pairs, "}/{", "unresolved")
			}
		} else {
			if m.showingDescription() {
				pairs = append(pairs, "d", "back")
			} else {
				pairs = append(pairs, "d", "description")
			}
			pairs = append(pairs, "n", "show diff")
		}
		if sc.pane {
			if t, ok := m.selectedThread(); ok {
				pairs = append([]string{"c", "reply", "R", map[bool]string{true: "reopen", false: "resolve"}[t.Resolved]}, pairs...)
			} else if a := m.selectedActivity(); a.author != "" && strings.TrimSpace(a.body) != "" {
				pairs = append([]string{"c", "quote and reply"}, pairs...)
			} else {
				pairs = append(pairs, "c", map[bool]string{true: "comment on line", false: "comment"}[m.showingDiff()])
			}
			pairs = append(pairs, decisions...)
			pairs = append(pairs, "^P/^N", "PR", "t", map[bool]string{true: "fold resolved", false: "resolved"}[sc.showResolved], "r", "refresh", keyEsc, "list")
		} else {
			pairs = append(pairs, "/", "filter")
			pairs = append(pairs, decisions...)
			pairs = append(pairs, "c", "comment")
			pairs = append(pairs, "s", map[bool]string{true: "usual order", false: "oldest first"}[m.prOldest])
			pairs = append(pairs, "r", "refresh", keyEsc, "back")
		}
	}
	if m.width < 110 && !sc.pane && !sc.filtering && !m.needsSession() && sc.sel != "" {
		pairs = []string{"f", prTabNames[m.nextPRView(false)]}
		pairs = append(pairs, decisions...)
		pairs = append(pairs, "d", "description or back", "c", "comment", keyEsc, "back")
	}
	if m.showingDiff() && !sc.filtering && !m.needsSession() && sc.sel != "" {
		pairs = append([]string{"v", "reviewed", "V", map[bool]string{true: "all files", false: "remaining"}[sc.remaining]}, pairs...)
	}
	if !sc.filtering {
		pairs = slices.Insert(pairs, len(pairs)-2, "^T C", "settings")
	}
	own := "^G"
	if m.sessionScreen() {
		own = "^O"
	}
	if m.needs != nil {
		own = "^Y"
	}
	if !sc.filtering && !sc.pane && sc.filter.Value() != "" { // what esc does first
		for i := 0; i+1 < len(pairs); i += 2 {
			if pairs[i] == keyEsc {
				pairs[i+1] = "clear filter"
			}
		}
	}
	pairs = append(pairs, own, "close")
	if !sc.filtering || sc.filter.Value() == "" {
		pairs = append(pairs, "?", "help")
	}
	for i := len(pairs) - 8; i >= 0 && ansi.StringWidth(hints(pairs...)) > m.width-1; i -= 2 { // the ways out and help stay; ? lists the rest
		pairs = slices.Delete(pairs, i, i+2)
	}
	return "\033[90m" + hints(pairs...) + "\033[0m"
}

// prListPane is the left pane's lines: the filter box when it's in use,
// then the rows under their headings, the selected one marked. thumb and size
// place the scrollbar's thumb on the divider beside them, in the pane's rows;
// size is 0 when everything fits.
func (m model) prListPane(width, rows int) (out []string, thumb, size int) {
	sc := m.prScr
	out = m.prListHead(width)
	l := m.prList()
	if len(l.sections) == 0 {
		return out, 0, 0
	}
	layout := l.layout(width)
	items := layout.items
	avail := max(rows-len(out), 1)
	sc.top = sideTop(items, l.cur, sc.top, avail)
	thumb, size, _ = scrollThumb(len(items), sc.top, avail)
	thumb += len(out) // under the filter box
	return append(out, l.draw(layout, sc.top, width, avail)...), thumb, size
}

// prListHead is what is over the list's rows: the filter box when it's in
// use, and why there are no rows when there are none.
func (m model) prListHead(width int) (out []string) {
	sc := m.prScr
	if sc.filtering || sc.filter.Value() != "" {
		in := fitBox(sc.filter, max(width-4, 4))
		if !sc.filtering || sc.navigating {
			in.Blur()
		} else {
			in.Prompt = "\033[1;36m" + in.Prompt + "\033[0m"
		}
		out = append(out, " "+in.View(), "")
	}
	if len(m.screenRows()) == 0 {
		switch {
		case sc.filter.Value() != "":
			out = append(out, " \033[90mnothing matches\033[0m")
		case m.boardBusy:
			out = append(out, " \033[90mrefreshing PRs…\033[0m")
		case m.needs != nil:
			out = append(out, " \033[90mnothing needs you\033[0m")
		case m.sessionScreen():
			out = append(out, " \033[90mno PRs\033[0m")
		case m.boardErr != "" || m.boardOutdated(frameNow()):
			out = append(out, " "+ansi.Truncate("No current list", max(1, width-1), "…"))
		default:
			out = append(out, " \033[90mno open PRs\033[0m")
		}
	}
	return out
}

// prList is the list itself: every row the filter shows.
func (m model) prList() sideList {
	rowsIn := m.screenRows()
	now := frameNow()
	return sideList{sections: sectionsOf(rowsIn), cur: m.screenCursor(rowsIn), focused: !m.prScr.pane,
		mark: func(i int) string { return m.markCell(rowsIn[i].url) },
		lines: func(i, w int) (string, string) {
			if r := rowsIn[i]; r.needs != nil && (r.url == "" || r.needs.done) {
				return needsLines(*r.needs, now, w)
			}
			pr := m.screenPR(rowsIn[i])
			return m.boardLines(pr, rowsIn[i].section, now, w)
		}}
}

// sectionsOf is each row's section, for the list layout.
func sectionsOf(rows []screenRow) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.section
	}
	return out
}

// prViewTabs shares the rendered tab labels with mouse hit testing.
func (m model) prViewTabs(width int) (string, map[string]string) {
	sc := m.prScr
	shortcut := ""
	if m.sessionScreen() && !sc.filtering && sc.review == nil && sc.parkedReview == nil && m.prAsk == nil && !m.chording() && !m.resizing {
		shortcut = " [f]"
	}
	labels := map[string]string{}
	var tabs []string
	for _, view := range prViews {
		name := prTabNames[view]
		if width < 54+len(shortcut) && m.showingDiff() || width < 48+len(shortcut) {
			name = map[string]string{partAct: "thread", partDesc: "desc", partDiff: "diff", partActions: "actions"}[view]
			if width < 32+len(shortcut) {
				name = map[string]string{partAct: "C", partDesc: "D", partDiff: "F", partActions: "A"}[view]
			}
		}
		switch {
		case view == m.prView() && sc.pane:
			name = "\033[1;7m " + name + " \033[0m"
		case view == m.prView():
			name = "\033[1;4m" + name + "\033[0m"
		default:
			name = "\033[90m" + name + "\033[0m"
			if view == m.nextPRView(false) {
				name += shortcut
			}
		}
		labels[view] = ansi.Strip(name)
		tabs = append(tabs, name)
	}
	return strings.Join(tabs, " ") + " \033[90m│\033[0m", labels
}

// pageHeading is the page's heading: which PR, and how current its page is.
func (m model) pageHeading() string {
	sc := m.prScr
	s := "\033[1m" + prAddress(sc.sel) + "\033[0m"
	st := m.prPages[sc.sel]
	switch {
	case st != nil && st.busy:
		s += " \033[90m· reading from GitHub…\033[0m"
	case st != nil && st.err != "":
		s += " \033[31m· " + st.err + "\033[0m"
		if st.page.URL != "" {
			s += " \033[90m· showing what was read " + agoText(st.page.Fetched, time.Now()) + "\033[0m"
		}
	case st != nil && st.page.URL != "":
		s += " \033[90m· as of " + agoText(st.page.Fetched, time.Now()) + "\033[0m"
	}
	return s
}

// reviewWords is how a review's verdict reads, and its colour.
func reviewWords(state string) (string, string) {
	switch state {
	case "APPROVED":
		return "approved", "\033[32m"
	case "CHANGES_REQUESTED":
		return "requested changes", "\033[31m"
	case "DISMISSED":
		return "review dismissed", "\033[90m"
	}
	return "reviewed", "\033[37m"
}

// prFileStatus is a PR file's status letter and colour.
func prFileStatus(s string) (string, string) {
	switch s {
	case "added":
		return "A", "\033[32m"
	case "removed":
		return "D", "\033[31m"
	case "renamed":
		return "R", "\033[36m"
	case "copied":
		return "C", "\033[36m"
	}
	return "M", "\033[33m"
}

// diffHeading is the diff's heading: which PR (where there's room), how many
// files, lines and unresolved threads, the file and hunk at the active
// reading position and how current the files are.
func (m model) diffHeading() string {
	sc := m.prScr
	s := ""
	if sc.remaining {
		s = "remaining · "
	}
	if !sc.remaining && m.prPaneWidth() >= prHeadingWide { // the list beside it names it too
		s = "\033[1m" + prAddress(sc.sel) + "\033[0m "
	}
	st := m.prFiles[sc.sel]
	switch {
	case st == nil || (st.busy && st.at.IsZero()):
		return s + "\033[90m· reading its files…\033[0m"
	case st.err != "":
		s += "\033[31m· " + st.err + "\033[0m "
	}
	if st.at.IsZero() {
		return s
	}
	m.diffLines(m.prPaneWidth())
	c := sc.diffCache
	add, del := 0, 0
	for _, index := range c.source {
		f := st.files[index]
		add += f.Additions
		del += f.Deletions
	}
	totals := fmt.Sprintf("\033[90m%d files\033[0m \033[32m+%d\033[0m \033[31m−%d\033[0m", len(c.source), add, del)
	if threads := m.threadsHeading(); threads == "" || m.prPaneWidth() >= 60 {
		s += totals + threads
	} else { // no room for both
		s += strings.Replace(threads, "· ", "", 1)
	}
	at := sc.diffPosition()
	if f := stopIndex(c.files, at); f >= 0 {
		if f < len(c.source) {
			s += fmt.Sprintf(" \033[90m· file %d/%d\033[0m", f+1, len(c.source))
		}
		s += " \033[1m" + c.names[f] + "\033[0m"
	}
	if h := stopIndex(c.hunks, at); len(c.hunks) > 0 {
		s += fmt.Sprintf(" \033[90m· hunk %d/%d\033[0m", max(h+1, 1), len(c.hunks))
	}
	if st.busy {
		s += " \033[90m· reading…\033[0m"
	} else {
		s += " \033[90m· as of " + agoText(st.at, time.Now()) + "\033[0m"
	}
	return s
}

// stopIndex is the index of the last of stops (ascending) at or before at,
// -1 when at is before them all.
func stopIndex(stops []int, at int) int {
	i := -1
	for j, s := range stops {
		if s <= at {
			i = j
		}
	}
	return i
}

// diffTarget is the code line a diff row shows, as a line comment names it:
// its file, its line number on the side it's on, and the side (RIGHT, the
// PR's version, for an added or unchanged line; LEFT for a removed one).
type diffTarget struct {
	path string
	line int
	side string
}

// diffTargetAt is the code line on diff row i, ok false for a row that
// isn't one (a file header, a hunk header, a thread, a summary).
func (m model) diffTargetAt(i int) (diffTarget, bool) {
	m.diffLines(m.prPaneWidth())
	if m.prScr == nil || m.prScr.diffCache == nil {
		return diffTarget{}, false
	}
	t, ok := m.prScr.diffCache.targets[i]
	return t, ok
}

// diffWrapMax is the most rows one diff line takes: a minified file's line
// could otherwise fill the pane for pages.
const diffWrapMax = 20

// wrapCode is a diff line in rows of width columns, cut anywhere since it is
// code, each after the first starting under the text and not its +, - or
// space.
func wrapCode(l string, width int) []string {
	var out []string
	for pre := ""; ; pre = " " {
		if len(out) == diffWrapMax-1 {
			return append(out, ansi.Truncate(pre+l, width, "…"))
		}
		row := ansi.Truncate(pre+l, width, "")
		if len(row) <= len(pre) || len(row) == len(pre+l) { // all of it, or no room for one character
			return append(out, pre+l)
		}
		out, l = append(out, row), l[len(row)-len(pre):]
	}
}

// hunkStart is where a hunk header "@@ -a,b +c,d @@" starts: a and c.
func hunkStart(h string) (int, int) {
	f := strings.Fields(h)
	if len(f) < 3 {
		return 0, 0
	}
	start := func(s string) int {
		s = strings.TrimLeft(s, "-+")
		s, _, _ = strings.Cut(s, ",")
		n, _ := strconv.Atoi(s)
		return n
	}
	return start(f[1]), start(f[2])
}

// A click, like the wheel, starts navigating from this match. The
// filter stays editable until a click gives the pane the keys.
func (m *model) clickPRRow(row screenRow) {
	sc := m.prScr
	sc.settle = m.selectRow(row)
	sc.pane, sc.navigating = false, sc.filtering
}

// prScreenMouse is the mouse on the PR screen, a shortcut for its keys: the
// wheel moves the list or scrolls the right pane under the pointer, a click
// on a list row selects it as ↑↓ would (giving the list the keys), and a
// click on the right pane gives it the keys as Enter would. The divider is the
// list's scrollbar: the wheel over it moves the list, as on the main list, and
// dividerMouse handles a drag on it. A drag over the right pane selects its text and
// copies it, as over a conversation. A selection
// moved here starts its rest from Update (settle).
func (m model) prScreenMouse(msg tea.MouseMsg) model {
	if msg.Y < len(m.boardChordRows()) {
		return m
	}
	if menu := m.prScr.jobs; menu != nil {
		if msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft && m.prAsk == nil {
			lines := menu.lines(m.prPaneWidth(), m.sideRows())
			row := msg.Y - sideHead
			if row >= 1 && row < len(lines) && slices.Equal(menu.items, m.jobTargets()) {
				if u := linkAt(lines[row], msg.X-m.prListWidth()-1); u != "" {
					m.prScr.jobs = nil
					m.prScr.settle = openLinkCmd(u)
				}
			}
		}
		return m
	}
	if m.sel.pressed {
		switch msg.Action {
		case tea.MouseActionMotion:
			return m.selectDrag(msg)
		case tea.MouseActionRelease:
			return m.selectRelease()
		}
	}
	if msg.Action != tea.MouseActionPress {
		return m
	}
	m.sel = previewSel{} // any click or scroll clears a selection
	sc := m.prScr
	lw := m.prListWidth()
	up := msg.Button == tea.MouseButtonWheelUp
	if (sc.review != nil || m.prAsk != nil) && (msg.X <= lw || msg.Button == tea.MouseButtonLeft) {
		return m // what is being written or asked is about the PR on show: it stays, and only scrolls
	}
	switch msg.Button {
	case tea.MouseButtonWheelUp, tea.MouseButtonWheelDown:
		n := map[bool]int{true: -3, false: 3}[up]
		if msg.X <= lw {
			sc.navigating = sc.filtering
			sc.settle = m.moveScreen(n / 3)
			return m
		}
		if m.showingDiff() {
			m.scrollDiff(n)
		} else {
			m.scrollPage(n)
		}
	case tea.MouseButtonLeft:
		if msg.Y == 0 && msg.X >= m.width-6 && strings.HasSuffix(ansi.Strip(m.prScreenTitle()), "? help") && !m.chording() && !m.resizing {
			m.helpOpen, m.helpScroll = true, 0
			return m
		}
		if msg.Y < 2 || msg.X == lw {
			return m
		}
		if msg.X > lw { // a click or a drag, known once the button comes up (selection.go)
			if sc.sel != "" {
				m.sel = previewSel{pressed: true, pr: true, px: msg.X, py: msg.Y}
			}
			return m
		}
		header := sideHead
		if sc.filtering || sc.filter.Value() != "" {
			header += 2
		}
		v := listViewport{start: sc.top, body: m.sideRows() - (header - sideHead)}
		_, at, ok := v.hit(msg.Y-header, v.body)
		if !ok {
			return m
		}
		rows := m.screenRows()
		items := m.prList().layout(lw).items
		if at >= 0 && at < len(items) && items[at] >= 0 {
			m.clickPRRow(rows[items[at]])
		}
	}
	return m
}

// clickPRPane is a click on the right pane at screen cell (x, y): it gives
// the pane the keys, and on a link opens it, in the diff puts the cursor on
// the line there, and on a resolved thread's own line shows or folds them, as
// t does, staying under the pointer.
func (m *model) clickPRPane(x, y int) {
	sc := m.prScr
	if sc == nil || sc.sel == "" {
		return
	}
	x, row := x-m.prListWidth()-1, y-sideHead
	if row == 0 {
		// Focusing the pane pads the active tab. Hit-test the old layout.
		tabs, other := m.prViewTabs(m.prPaneWidth())
		tabs = ansi.Strip(ansi.Truncate(tabs, m.prPaneWidth()-2, "…"))
		sc.pane = true
		sc.filtering, sc.navigating = false, false
		for view, label := range other {
			if start := strings.Index(tabs, label); start >= 0 && x >= 1+start && x < 1+start+len(label) {
				sc.settle = m.showPRView(view)
				break
			}
		}
		return
	}
	sc.pane = true
	sc.filtering, sc.navigating = false, false
	if row < 1 || row > m.prBodyRows() {
		return
	}
	if m.actionsVisible() {
		p := sc.actionPart(m.prBodyRows())
		if at := p.at + row - 1; at < len(p.lines) {
			sc.actionCur = at
			sc.settle = m.actionChoose(false)
		}
		return
	}
	var line string
	anchor := 0
	if m.showingDiff() {
		lines, _, _ := m.diffLines(m.prPaneWidth())
		at := row - 1 + min(max(sc.diffScroll, 0), max(len(lines)-1, 0))
		if at >= len(lines) {
			return
		}
		sc.diffCur = at
		line = cleanLine(lines[at])
	} else {
		v := m.pageView(m.prPaneWidth(), m.prBodyRows())
		line, anchor = v.at(row-1), row-1-v.top()-1
		if more := sc.cache.more; !m.showingDescription() && more != "" && row == len(v.head) && strings.TrimSpace(ansi.Strip(line)) == more && x >= 1 && x <= len(more) {
			sc.descScroll = 0
			sc.settle = m.showPRView(partDesc)
			return
		}
		if anchor >= 0 && anchor < v.actRows {
			sc.actCur = sc.pageScroll + anchor
		}
	}
	if u := linkAt(line, x); u != "" {
		stats.Record("tui.link_open", stats.Mouse)
		sc.settle = openLinkCmd(u)
		return
	}
	if m.showingDiff() {
		if first := sc.diffCur == 0 || sc.diffCache.threads[sc.diffCur-1] != sc.diffCache.threads[sc.diffCur]; first {
			m.toggleThreadAt(sc.diffCur) // its own line: inside an open one a click only puts the cursor there
		}
	} else if key := sc.cache.resolved[sc.pageScroll+anchor]; !m.showingDescription() && key != "" && anchor >= 0 {
		sc.flipThread(key)
		sc.anchor = anchor
	}
}

const prSortHelp = "order PRs within each group by oldest first, or restore the usual order"

// prScreenShortcuts is the ? popup's keys on the PR screen, for where the
// keys are.
func (m model) prScreenShortcuts() [][2]string {
	sc := m.prScr
	out := [][2]string{{"", "PR list and pane"}, {"", "Approval labels count people. The conversation shows each approval’s commit and lists bots separately."}}
	add := func(k, what string) { out = append(out, [2]string{k, what}) }
	switch {
	case sc.filtering:
		if m.sessionScreen() {
			add(keyTab+" shift+tab", "next / previous session tab")
		}
		add("type", "filter the list by status, repo#N, owner or title")
		add(keyEnter+" "+keyEsc, "leave the filter box, keeping what's typed")
	case !sc.pane:
		add("↑↓ j k", "move through the list; the right pane follows")
		add("g G", "the first / last item")
		add("pgup pgdn", "move a page through the list")
		add(keyEnter+" →", "give the right pane the keys")
		add("/", "filter the list (esc clears the filter, then closes the screen)")
		add("s", prSortHelp)
		add("r", "refresh PRs")
		add(keyEsc, "back to the session list")
	default:
		add("↑↓ j k", "scroll a line (in the diff, move the cursor a line, the view following)")
		add("pgup pgdn", "scroll a page (g top, G bottom)")
		add("^P ^N", "the previous / next PR, in the same view")
		add("r", "read it from GitHub again")
		add(keyEsc+" ←", "give the list the keys back")
	}
	if !sc.filtering {
		out = append(out, [2]string{"", "reading the selected PR, from the list or the pane"})
		add("drag", "copy text from the PR conversation, description, diff or actions on release")
		if m.sessionScreen() {
			add(keyTab+" shift+tab", "next / previous session tab")
			add("f", "cycle conversation, description, diff and actions")
		} else {
			add(keyTab+" f", "cycle conversation, description, diff and actions (Shift+Tab backwards)")
		}
		if !m.sessionScreen() {
			add("^O", "show session PRs")
		}
		if m.actionsVisible() && sc.pane {
			add(keyEnter, "open job or fold / unfold step")
			add(keyEsc, "return to jobs")
			add("o", "open job on GitHub")
		} else if len(m.jobTargets()) > 1 {
			add("o", "choose the PR or a failed job to open")
		} else {
			add("o", "open in the browser")
		}
		if sc.pane {
			add("space b", "a page down / up")
		}
		add("^D ^U", "half a page down / up")
		if m.showingDiff() {
			add("v", "mark or unmark the current file as reviewed locally")
			add("V", "show remaining files or all files")
		}
		add("n p", "the next / previous file in the diff (from the conversation, opens the diff)")
		add("] [", "the next / previous hunk")
		add("} {", "the next / previous unresolved review thread in the diff")
		add("t", "open or fold the resolved review threads (in the diff, with the cursor on one, only that one; "+keyEnter+" too)")
		add("d", "read the description, then return to the previous tab")
	}
	if !sc.filtering {
		out = append(out, [2]string{"", "reviewing it, as you on GitHub (a box opens; enter sends it, esc drops it)"})
		add("a", "approve it, with a note if you type one; enter asks y/n first")
		add("x", "request changes: type why")
		add("c", "reply on a thread, quote a comment or review, comment on code or comment from the list")
		add("R", "resolve or reopen the selected thread (^Z undoes it)")
	}
	out = append(out, [2]string{"", "the list"})
	add("^T C", "settings including list width")
	out = append(out, [2]string{"", "the selected PR"})
	if !sc.filtering {
		mark := "space"
		if sc.pane { // there space reads a page on
			mark = "m"
		}
		add(mark, "mark it to merge with others, or unmark it (only a ready PR)")
	}
	hidden := len(m.hiddenMarks())
	markAll := "mark every ready PR shown, or unmark them all"
	if hidden > 0 {
		markAll += fmt.Sprintf(" (%d hidden)", hidden)
	}
	add("^X A", markAll)
	if label := m.asideLabel(); label != "" {
		add("^X P", label+" · "+github.PRName(m.prRow())+" only (^Z undoes it)")
	}
	u := m.prRow()
	merge, draft, closing := prKeys(m.prs[u])
	pr := github.PRName(u) // the palette lists these over the row they act on
	if len(m.prMarks) > 0 {
		if n := len(m.prMarks) - hidden; n > 0 {
			text := "merge " + strconv.Itoa(n) + " marked"
			if hidden > 0 {
				text += fmt.Sprintf(" (%d hidden and excluded)", hidden)
			}
			add("^X M", text+" (lists them and asks first)")
		}
	} else if u != "" && merge != "" {
		switch {
		case merge == "admin merge" || len(m.prs[u].BlockedBy) > 0 || merge == "merge" && len(m.prs[u].OptionalFailing()) > 0:
			add("^X M", merge+" "+pr+" (asks first)")
		case merge == "auto-merge":
			add("^X M", "enable auto-merge immediately for "+pr+" if allowed")
		default:
			add("^X M", "merge "+pr+" immediately if allowed")
		}
	}
	if u != "" && draft != "" {
		add("^X D", "turn "+pr+" to a draft, or back to ready")
	}
	if u != "" && closing != "" {
		add("^X C", closing+" "+pr+"; ^Z takes it back")
	}
	if u != "" {
		text := "open " + pr + " in the browser"
		if len(m.jobTargets()) <= 1 {
			text += " (o too)"
		}
		add("^X O", text)
	}
	if u != "" && !sc.filtering && m.reviewEnded(u) == "" {
		text := "start a session on " + pr + ", in a checkout of its repo, with a message saying what's wrong (asks first)"
		if id := m.prOwnerSession(u); id != "" {
			text = "tell " + m.sessionNameByID(id) + " what's wrong with " + pr + ": a message to check, then " + keyEnter
			if !m.live[id] {
				text += " (it has closed: asks to reopen it)"
			}
		}
		add("i", text)
	}
	if u != "" && m.prOwnerSession(u) != "" {
		add("^X S", "go to the session that owns "+pr)
	}
	if m.needs != nil {
		add("^Y", "close it")
		add("^G", "every open PR of yours")
	} else {
		add("^G", "close the PR screen")
	}
	add("^C", "quit")
	return out
}
