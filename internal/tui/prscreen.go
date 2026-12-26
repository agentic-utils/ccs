package tui

import (
	"fmt"
	"slices"
	"sort"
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
// pane (prScreen.pane), and the right pane shows the PR's conversation or
// its diff (model.prDiffView, kept while ccs runs, so ^G reopens on the
// view last used):
//
//   - the right pane follows the selection with no Enter: what ccs holds of
//     the PR shows at once (its details, the page saved on disk, files read
//     this run), and GitHub is asked once the selection has rested
//     previewDebounce (prSettledMsg), as the session preview waits.
//   - Tab (or Shift+Tab) flips the right pane between the conversation and
//     the diff, wherever the keys are, keeping each view's place.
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
//   - the conversation: its details, its description rendered as the
//     preview renders a message, and its conversation (issue comments,
//     reviews, review threads) in time order, resolved threads folded.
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
	sel          string // the selected PR's address
	want         string // the PR to select once an answer lists it (seekPR), until another is selected
	top          int    // the first list row in view
	filter       textinput.Model
	navigating   bool // moving through rows with the filter still open
	filtering    bool // the filter box has the keys
	pane         bool // the right pane has the keys
	pageScroll   int
	showResolved bool
	diffScroll   int
	diffCur      int          // the diff row the cursor is on while the pane has the keys: what c comments on
	settle       tea.Cmd      // a selection the mouse or ccs itself moved: its rest, which Update starts
	review       *prReview    // a review action being written or asked about (prreview.go)
	cache        *prPageCache // the page's drawn lines, kept between frames
	diffCache    *prDiffCache // the diff's drawn lines
}

// prPageCache is the right pane's lines for one key, so a frame redrawn
// for anything else renders no markdown.
type prPageCache struct {
	key   string
	lines []string
}

// prDiffCache is the diff stream drawn for one key: its lines and where
// each hunk and each file starts.
type prDiffCache struct {
	key          string
	lines        []string
	hunks, files []int
	targets      map[int]diffTarget // the code line on each row that shows one, for a line comment
}

// prSettledMsg comes back previewDebounce after the selection moved to url.
type prSettledMsg struct{ url string }

// prPageState is a PR's page as read this run.
type prPageState struct {
	page github.PRPage
	err  string
	busy bool
}

// prFilesState is a PR's files as read this run.
type prFilesState struct {
	files []github.PRFile
	err   string
	busy  bool
	head  string // the page's head they were read at
	at    time.Time
}

// prPageMsg is a page read, or why it couldn't be.
type prPageMsg struct {
	url  string
	page github.PRPage
	err  error
}

// prFilesMsg is a PR's files read, or why they couldn't be.
type prFilesMsg struct {
	url   string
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
	return &prScreen{filter: f, cache: &prPageCache{}, diffCache: &prDiffCache{}}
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

// selectPR makes u the selected PR: each view back at its top, the page
// saved on disk shown at once when none was read this run, and GitHub
// asked once the selection has rested (prRest).
func (m *model) selectPR(u string) tea.Cmd {
	sc := m.prScr
	if sc == nil || u == sc.sel {
		return nil
	}
	sc.sel, sc.want = u, ""
	sc.pageScroll, sc.diffScroll, sc.diffCur = 0, 0, 0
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
	if m.prDiffView {
		return tea.Batch(m.pageCmd(sc.sel, false), m.filesCmd(sc.sel, false))
	}
	return m.pageCmd(sc.sel, false)
}

// closePRScreen goes back to the session list. A PR action still running
// carries on; its outcome is in the activity log.
func (m *model) closePRScreen() {
	if m.prScr == nil {
		return
	}
	m.prScr = nil
	m.dropMarks()
	m.popChord, m.prAsk, m.prActNote, m.prActBad, m.prMergesWait = false, nil, "", false, nil
}

// screenRow is one item of the screen's list: a PR's (url), or on the
// needs-you screen perhaps a session's (needs).
type screenRow struct {
	key, url, section string
	needs             *needsRow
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
	return slices.DeleteFunc(rows, func(r screenRow) bool {
		text := ""
		if r.url != "" {
			pr, _ := m.boardRow(r.url)
			text = m.boardText(pr, now) + " " + github.ShortTitle(m.prs[r.url]) + " " + m.prShort(r.url, m.prs[r.url])
		} else {
			text = r.needs.Name + " " + r.needs.Text + " " + r.section
		}
		return !transcript.QueryMatches(strings.ToLower(ansi.Strip(text)+" "+r.url), "", terms)
	})
}

// allScreenRows is screenRows whatever the filter says.
func (m model) allScreenRows() []screenRow {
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
	updated := m.prs[u].UpdatedAt
	if !force && st.page.URL == u && updated != "" && st.page.UpdatedAt == updated {
		return nil // what's held is current
	}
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
	if !force && !st.at.IsZero() && st.err == "" && st.head == head {
		return nil
	}
	st.busy = true
	return func() tea.Msg {
		fs, err := fetchPRFiles(u)
		return prFilesMsg{url: u, files: fs, err: err}
	}
}

// pageHead is the head commit of u as last read: its page's, else the
// watcher's.
func (m model) pageHead(u string) string {
	if st := m.prPages[u]; st != nil && st.page.Head != "" {
		return st.page.Head
	}
	if w := m.prs[u].Watched; w != nil {
		return w.Head
	}
	return ""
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
	st.err = ""
	if msg.err != nil {
		st.err = transcript.Truncate(strings.TrimSpace(transcript.CleanText(msg.err.Error())), 160)
	}
	if msg.page.URL == msg.url {
		st.page = msg.page
	}
	sc := m.prScr
	if sc == nil || sc.sel != msg.url || !m.prDiffView {
		return nil
	}
	if fs := m.prFiles[msg.url]; fs != nil && !fs.at.IsZero() && fs.head != st.page.Head {
		return m.filesCmd(msg.url, false)
	}
	return nil
}

// applyPRFiles takes a PR's files read.
func (m *model) applyPRFiles(msg prFilesMsg) {
	if m.prFiles == nil {
		m.prFiles = map[string]*prFilesState{}
	}
	st := m.prFiles[msg.url]
	if st == nil {
		st = &prFilesState{}
		m.prFiles[msg.url] = st
	}
	st.busy = false
	if msg.err != nil {
		st.err = transcript.Truncate(strings.TrimSpace(transcript.CleanText(msg.err.Error())), 160)
		return
	}
	st.err, st.files, st.head, st.at = "", msg.files, m.pageHead(msg.url), time.Now()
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
	if updated := m.prs[sc.sel].UpdatedAt; updated != "" && updated != st.page.UpdatedAt {
		return m.pageCmd(sc.sel, false)
	}
	return nil
}

// prScreenKey handles a key while the PR screen is open: it owns the
// keyboard. k is the key, "^x <letter>" for a chord.
func (m model) prScreenKey(k string, msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	sc := m.prScr
	if k == "ctrl+c" {
		m.quitting = true
		return m, tea.Quit
	}
	if sc.review != nil { // a review being written or asked about has the keys (prreview.go)
		return m.prReviewKey(k, msg)
	}
	if m.prAsk != nil || (m.prMergesWait != nil && k == "esc") { // a question has the keys until answered
		m, cmd, _ := m.prPopKey(k)
		return m, cmd
	}
	m.keySeen() // shown until the next key
	if k == "ctrl+z" {
		return m, m.prUndo()
	}
	if letter, ok := strings.CutPrefix(k, "^x "); ok {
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
			sc.top = 0
			return m, tea.Batch(cmd, m.moveScreen(0)) // onto a row still shown
		}
		return m, cmd
	}
	if m.needsSession() { // the right side is a session's
		return m.needsSessionKey(k, msg)
	}
	switch k {
	case "m": // mark or unmark the selected PR (prbatch.go)
		m.markPR()
		return m, nil
	case "M": // ^X A, which works on every screen, as one key
		m.markAllReady()
		return m, nil
	case "ctrl+o":
		if sc.sel != "" {
			stats.Record("tui.link_open", stats.Key)
			return m, openLinkCmd(sc.sel)
		}
		return m, nil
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
	sc := m.prScr
	half := max(m.prBodyRows()/2, 1)
	switch k {
	case "tab", "shift+tab":
		return m.flipPRView(), true
	case " ", "b", "ctrl+d", "ctrl+u", "t", "n", "p", "]", "[":
		if sc.sel == "" {
			return nil, true // nothing to read
		}
	}
	switch k {
	case " ":
		m.scrollPane(m.prBodyRows() - 1)
	case "b":
		m.scrollPane(-(m.prBodyRows() - 1))
	case "ctrl+d":
		m.scrollPane(half)
	case "ctrl+u":
		m.scrollPane(-half)
	case "t":
		sc.showResolved = !sc.showResolved
	case "n", "p", "]", "[":
		if !m.prDiffView { // the diff first, where it was left
			return m.flipPRView(), true
		}
		_, hunks, files := m.diffLines(m.prPaneWidth())
		stops := files
		if k == "]" || k == "[" {
			stops = hunks
		}
		sc.diffScroll = nextStop(stops, sc.diffScroll, k == "n" || k == "]")
		sc.diffCur = sc.diffScroll
	default:
		return nil, false
	}
	return nil, true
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

// flipPRView switches the right pane between the conversation and the
// diff, each keeping its place, and reads what the diff needs.
func (m *model) flipPRView() tea.Cmd {
	m.prDiffView = !m.prDiffView
	if m.prDiffView {
		stats.Record("tui.pr_diff", stats.Key)
	} else {
		stats.Record("tui.pr_page", stats.Key)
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
		if m.needs != nil {
			m.closeNeeds(false)
		}
		m.closePRScreen()
	case "up", "k", "ctrl+p":
		return m, m.moveScreen(-1)
	case "down", "j", "ctrl+n":
		return m, m.moveScreen(1)
	case "pgup":
		return m, m.moveScreen(-m.prBodyRows() / 2)
	case "pgdown":
		return m, m.moveScreen(m.prBodyRows() / 2)
	case "home", "g":
		return m, m.moveScreen(-1 << 20)
	case "end", "G":
		return m, m.moveScreen(1 << 20)
	case "/":
		sc.navigating = false
		sc.filtering = true
	case "s": // the selection stays on its PR
		if m.needs != nil {
			return m, nil // most pressing first, always
		}
		stats.Record("tui.pr_screen_sort", stats.Key)
		m.prOldest = !m.prOldest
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
	page := m.prBodyRows() - 1
	// move is a key's movement: of the cursor in the diff (the view
	// following it), of the view in the conversation
	move := func(n int) {
		if m.prDiffView {
			m.moveDiffCursor(n)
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
	case "ctrl+p", "ctrl+n": // the next PR in the same view, as the list would show it
		return m, m.moveScreen(map[string]int{"ctrl+p": -1, "ctrl+n": 1}[k])
	case "r":
		stats.Record("tui.pr_screen_refresh", stats.Key)
		if m.prDiffView {
			return m, tea.Batch(m.pageCmd(sc.sel, true), m.filesCmd(sc.sel, true))
		}
		return m, m.pageCmd(sc.sel, true)
	}
	return m, nil
}

// scrollPane scrolls whichever view the right pane shows n rows.
func (m *model) scrollPane(n int) {
	if m.prDiffView {
		m.scrollDiff(n)
	} else {
		m.scrollPage(n)
	}
}

// scrollPage scrolls the page n rows, clamped.
func (m *model) scrollPage(n int) {
	lines := m.pageLines(m.prPaneWidth())
	m.prScr.pageScroll = min(max(m.prScr.pageScroll+n, 0), max(len(lines)-(m.prBodyRows()-1), 0))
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

// prListWidth is the list pane's width: a third of the screen, 30 to 60, less
// where that leaves a pane under 20.
func (m model) prListWidth() int { return min(max(m.width/3, 30), 60, max(m.width-21, 10)) }

// prPaneWidth is the right pane's width, its scrollbar's column included.
func (m model) prPaneWidth() int { return max(m.width-m.prListWidth()-1, 20) }

// prFootLines is the lines under the panes: the PR action line(s) and the
// hint row.
func (m model) prFootLines() []string {
	width := max(m.width-2, 10)
	if sc := m.prScr; sc != nil && sc.review != nil { // its box has the keyboard: only its own keys, and what it said
		lines := m.prReviewLines(width)
		if m.prActNote != "" {
			lines = append(lines, noteLines(m.prActNote, m.prActBad, width)...)
		}
		return lines
	}
	lines := append(m.prReviewLines(width), m.prActLines(width)...)
	lines = append(lines, m.needsNoteLines(width)...)
	return append(lines, m.prScreenHints())
}

// sideRows is how many rows the panes have.
func (m model) sideRows() int { return max(m.height-sideHead-len(m.prFootLines()), 4) }

// prBodyRows is the rows of a PR's pane under its heading.
func (m model) prBodyRows() int { return m.sideRows() - 1 }

// prScreenCount is the title's count: every PR, or how many of them the
// filter shows.
func (m model) prScreenCount() string {
	all := len(m.allScreenRows())
	if strings.TrimSpace(m.prScr.filter.Value()) == "" {
		return strconv.Itoa(all)
	}
	return fmt.Sprintf("%d of %d", len(m.screenRows()), all)
}

// prScreenTitle is the title row.
func (m model) prScreenTitle() string {
	title := "\033[1mccs · your open PRs\033[0m \033[90m" + m.prScreenCount() + m.markedText() + map[bool]string{true: " · oldest first"}[m.prOldest] + " · " + ansi.Strip(m.boardStatus(m.width, time.Now())) + "\033[0m"
	if m.needs != nil {
		title = m.needsTitle()
	}
	if b := ghBackoff(time.Now()); len(b) > 0 {
		title += " \033[33m· GitHub refusing: " + strings.Join(b, ", ") + "\033[0m"
	}
	return title
}

// prScreenView draws the PR screen, or the needs-you screen in its place.
func (m model) prScreenView() string {
	lw, pw, rows := m.prListWidth(), m.prPaneWidth(), m.sideRows()
	head := []string{ansi.Truncate(m.prScreenTitle(), m.width, "…") + "\033[0m", sideRule(lw, m.width)}
	if m.needs != nil && (m.prompting() || m.chording() && m.chordOver()) { // a session's prompt, or a chord's keys, as over the list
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
	for _, f := range m.prFootLines() {
		out = append(out, " "+ansi.Truncate(f, m.width-1, "…")+"\033[0m")
	}
	return strings.Join(out, "\n")
}

// prScreenHints is the hint row: what the keys do where the focus is.
func (m model) prScreenHints() string {
	sc := m.prScr
	var pairs []string
	switch {
	case sc.filtering:
		pairs = []string{"type", "filter", keyEnter + "/" + keyEsc, "done"}
	case m.needs != nil && m.needsNoSession() && sc.sel == "": // nothing listed
		pairs = []string{"r", "refresh", keyEsc, "back"}
	case m.needsSession():
		pairs = m.needsSessionHints()
	default:
		other, here := "diff", "conversation"
		if m.prDiffView {
			other, here = "conversation", "diff"
		}
		if sc.pane {
			pairs = []string{"↑↓", map[bool]string{true: "line", false: "scroll"}[m.prDiffView], keyTab, other}
		} else {
			pairs = []string{"↑↓", "move", keyTab, other, keyEnter, "into the " + here, "^D/^U", "scroll it"}
		}
		if m.prDiffView {
			pairs = append(pairs, "n/p", "file", "]/[", "hunk")
		} else {
			pairs = append(pairs, "n", "files")
		}
		if sc.pane {
			pairs = append(pairs, "a/x", "approve/changes", "c", map[bool]string{true: "comment on line", false: "comment"}[m.prDiffView], "^P/^N", "PR", "t", map[bool]string{true: "fold resolved", false: "resolved"}[sc.showResolved], "r", "refresh", keyEsc, "list")
		} else {
			pairs = append(pairs, "a/x/c", "review", "/", "filter")
			if m.needs == nil { // what needs you is most pressing first, always
				pairs = append(pairs, "s", map[bool]string{true: "usual order", false: "oldest first"}[m.prOldest])
			}
			pairs = append(pairs, "r", "refresh", keyEsc, "back")
		}
	}
	own := "^G"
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
	if sc.filtering || sc.filter.Value() != "" {
		in := fitBox(sc.filter, max(width-4, 4))
		if !sc.filtering || sc.navigating {
			in.Blur()
		} else {
			in.Prompt = "\033[1;36m" + in.Prompt + "\033[0m"
		}
		out = append(out, " "+in.View(), "")
	}
	rowsIn := m.screenRows()
	if len(rowsIn) == 0 {
		switch {
		case m.needs != nil && sc.filter.Value() == "":
			out = append(out, " Nothing needs you.")
		case m.needs != nil:
			out = append(out, " \033[90mnothing matches\033[0m")
		case len(m.board) == 0 && m.boardBusy:
			out = append(out, " \033[90masking for your PRs…\033[0m")
		case len(m.board) == 0:
			out = append(out, " \033[90mno open PRs\033[0m")
		default:
			out = append(out, " \033[90mnothing matches\033[0m")
		}
		return out, 0, 0
	}
	now := frameNow()
	l := sideList{sections: sectionsOf(rowsIn), cur: m.screenCursor(rowsIn), focused: !sc.pane,
		mark: func(i int) string { return m.markCell(rowsIn[i].url) },
		lines: func(i, w int) (string, string) {
			if r := rowsIn[i]; r.needs != nil && (r.url == "" || r.needs.done) {
				return needsLines(*r.needs, now, w)
			}
			pr, _ := m.boardRow(rowsIn[i].url)
			return m.boardLines(pr, rowsIn[i].section, now, w)
		}}
	items := sideItems(l.sections)
	avail := max(rows-len(out), 1)
	sc.top = sideTop(items, l.cur, sc.top, avail)
	thumb, size, _ = scrollThumb(len(items), sc.top, avail)
	thumb += len(out) // under the filter box
	return append(out, l.draw(sc.top, width, avail)...), thumb, size
}

// sectionsOf is each row's section, for sideItems.
func sectionsOf(rows []screenRow) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.section
	}
	return out
}

// prRightPane is the right pane's lines: a heading naming the two views
// (the one shown marked, reversed while the pane has the keys) and saying
// what it shows, then the conversation or the diff, scrolled.
func (m model) prRightPane(width, rows int) []string {
	sc := m.prScr
	if sc.sel == "" {
		return []string{" \033[90mno PR selected\033[0m"}
	}
	body := rows - 1
	var head string
	var lines []string
	var scroll int
	if m.prDiffView {
		head = m.diffHeading()
		lines, _, _ = m.diffLines(width)
		scroll = min(max(sc.diffScroll, 0), max(len(lines)-1, 0))
	} else {
		head, lines = m.pageHeading(), m.pageLines(width)
		scroll = min(max(sc.pageScroll, 0), max(len(lines)-body, 0))
	}
	out := []string{" " + ansi.Truncate(m.prViewTabs()+" "+head, width-2, "…") + "\033[0m"}
	thumb, size, bar := scrollThumb(len(lines), scroll, body)
	for i := scroll; i < min(scroll+body, len(lines)); i++ {
		line := lines[i]
		if m.prDiffView && sc.pane && i == sc.diffCur { // the cursor: what c comments on
			line = "\033[1;33m▌\033[0m" + ansi.TruncateLeft(line, 1, "")
		}
		if bar {
			line = withBar(line, width, barCell(i-scroll, thumb, size))
		}
		out = append(out, line)
	}
	return out
}

// prViewTabs is the right pane's two views as tabs, Tab between them: the
// one shown bold and underlined, reversed while the pane has the keys.
func (m model) prViewTabs() string {
	tab := func(name string, on bool) string {
		switch {
		case on && m.prScr.pane:
			return "\033[1;7m " + name + " \033[0m"
		case on:
			return "\033[1;4m" + name + "\033[0m"
		}
		return "\033[90m" + name + "\033[0m"
	}
	return tab("conversation", !m.prDiffView) + " " + tab("diff", m.prDiffView) + " \033[90m│\033[0m"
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

// pageLines is the page as drawn width wide (its last column the
// scrollbar's): the PR's details, its description and its conversation.
// Kept in prScreen.cache until anything it's drawn from changes.
func (m model) pageLines(width int) []string {
	sc := m.prScr
	st := m.prPages[sc.sel]
	var page github.PRPage
	busy := false
	if st != nil {
		page, busy = st.page, st.busy
	}
	key := fmt.Sprint(sc.sel, width, page.Fetched.UnixNano(), page.URL, sc.showResolved, m.prsGen, len(m.board), busy, m.boardAt.UnixNano())
	if sc.cache != nil && sc.cache.key == key {
		return sc.cache.lines
	}
	lines := m.buildPageLines(width-1, page, busy)
	if sc.cache != nil {
		sc.cache.key, sc.cache.lines = key, lines
	}
	return lines
}

// buildPageLines draws the page width wide.
func (m model) buildPageLines(width int, page github.PRPage, busy bool) []string {
	sc := m.prScr
	it := linkItem{url: sc.sel}
	p := m.prs[sc.sel]
	open := !p.Final() && p.State != "GONE"
	var out []string
	title := p.Title
	if r, ok := m.boardRow(sc.sel); ok && title == "" {
		title = r.Title
	}
	if title := transcript.CleanText(title); title != "" {
		for _, l := range wrapPlain(title, width-2) {
			out = append(out, " \033[1m"+l+"\033[0m")
		}
		out = append(out, "")
	}
	for _, n := range m.pageNotes(it, p, page, busy) {
		if n.label == "title" {
			continue
		}
		out = append(out, n.lines(" ", width-2, open)...)
	}
	on, off := linkOn, linkOff
	out = append(out, " "+detailDim+"link"+detailOff(open)+" "+on+hyperlink(sc.sel, ansi.Truncate(sc.sel, max(width-8, 8), "…"))+off+"\033[0m")
	if page.URL != sc.sel {
		out = append(out, "", " \033[90mreading its description and conversation…\033[0m")
		return out
	}
	rule := func(s string) string {
		return " \033[90m── " + s + " " + strings.Repeat("─", max(width-6-ansi.StringWidth(s), 2)) + "\033[0m"
	}
	out = append(out, "", rule("description"+map[bool]string{true: " · by " + page.Author, false: ""}[page.Author != ""]))
	if strings.TrimSpace(page.Body) == "" {
		out = append(out, " \033[90mno description\033[0m")
	} else {
		for _, l := range renderBody(page.Body, "", width-2) {
			out = append(out, " "+l)
		}
	}
	out = append(out, "", rule(convSummary(page)))
	out = append(out, m.conversationLines(page, width)...)
	return out
}

// convSummary is the conversation's rule: how many of each it holds.
func convSummary(p github.PRPage) string {
	resolved := 0
	for _, t := range p.Threads {
		if t.Resolved {
			resolved++
		}
	}
	s := fmt.Sprintf("conversation · %s · %s · %s", plural(len(p.Comments)+p.MoreComments, "comment"), plural(len(p.Reviews)+p.MoreReviews, "review"), plural(len(p.Threads)+p.MoreThreads, "thread"))
	if resolved > 0 {
		s += fmt.Sprintf(" (%d resolved)", resolved)
	}
	return s
}

// convEntry is one thing said in a PR's conversation, placed by time.
type convEntry struct {
	at    string
	lines []string
}

// conversationLines is the PR's issue comments, reviews and review threads
// in time order, each under its author and time; a resolved thread is one
// folded line until t shows them.
func (m model) conversationLines(p github.PRPage, width int) []string {
	var es []convEntry
	body := func(text, pad string) []string {
		var out []string
		for _, l := range renderBody(text, "", max(width-len(pad)-1, 10)) {
			out = append(out, pad+l)
		}
		return out
	}
	head := func(glyph, colour, who, what, at string) string {
		s := " " + colour + glyph + "\033[0m \033[1m" + who + "\033[0m"
		if what != "" {
			s += " " + colour + what + "\033[0m"
		}
		if w := rfcWhen(at); w != "" {
			s += " \033[90m· " + w + "\033[0m"
		}
		return s
	}
	for _, c := range p.Comments {
		es = append(es, convEntry{c.At, append([]string{head("●", "\033[37m", c.Author, "commented", c.At)}, body(c.Body, "   ")...)})
	}
	for _, r := range p.Reviews {
		if r.State == "COMMENTED" && strings.TrimSpace(r.Body) == "" {
			continue // the shell of a review whose comments are its threads
		}
		what, colour := reviewWords(r.State)
		lines := []string{head("◆", colour, r.Author, what, r.At)}
		if strings.TrimSpace(r.Body) != "" {
			lines = append(lines, body(r.Body, "   ")...)
		}
		es = append(es, convEntry{r.At, lines})
	}
	for _, t := range p.Threads {
		es = append(es, convEntry{t.At(), m.threadLines(t, width, false)})
	}
	sort.SliceStable(es, func(i, j int) bool { return es[i].at < es[j].at })
	var out []string
	for _, e := range es {
		out = append(out, e.lines...)
		out = append(out, "")
	}
	for _, more := range []struct {
		n    int
		what string
	}{{p.MoreComments, "comments"}, {p.MoreReviews, "reviews"}, {p.MoreThreads, "threads"}} {
		if more.n > 0 {
			out = append(out, fmt.Sprintf(" \033[90m%d more %s on GitHub: ^X O opens it\033[0m", more.n, more.what))
		}
	}
	if len(es) == 0 {
		out = append(out, " \033[90mnothing said yet\033[0m")
	}
	return out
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

// threadPlace is where a thread sits: path:line.
func threadPlace(t github.PRThread) string {
	line := t.Line
	if line == 0 {
		line = t.OriginalLine
	}
	if line == 0 {
		return t.Path
	}
	return t.Path + ":" + strconv.Itoa(line)
}

// threadLines is a review thread drawn width wide: its place, then each
// comment under its author and time; resolved and not shown, one folded
// line. inDiff draws it boxed under a diff line, without its place.
func (m model) threadLines(t github.PRThread, width int, inDiff bool) []string {
	place := threadPlace(t)
	if t.Outdated {
		place += " · outdated"
	}
	if t.Resolved && !m.prScr.showResolved {
		s := fmt.Sprintf("▸ resolved thread on %s · %s · t shows", place, plural(len(t.Comments)+t.More, "comment"))
		if inDiff {
			s = fmt.Sprintf("▸ resolved thread · %s · t shows", plural(len(t.Comments)+t.More, "comment"))
		}
		return []string{" \033[90m" + ansi.Truncate(s, width-2, "…") + "\033[0m"}
	}
	bar := "\033[33m┃\033[0m "
	var out []string
	if !inDiff {
		s := "thread on " + place
		if t.Resolved {
			s = "resolved " + s
		}
		out = append(out, " \033[33m▾\033[0m \033[33m"+ansi.Truncate(s, width-4, "…")+"\033[0m")
	} else if t.Resolved {
		out = append(out, " "+bar+"\033[90mresolved\033[0m")
	}
	for _, c := range t.Comments {
		h := " " + bar + "\033[1m" + c.Author + "\033[0m"
		if w := rfcWhen(c.At); w != "" {
			h += " \033[90m· " + w + "\033[0m"
		}
		out = append(out, h)
		for _, l := range renderBody(c.Body, "", max(width-6, 10)) {
			out = append(out, " "+bar+"  "+l)
		}
	}
	if t.More > 0 {
		out = append(out, " "+bar+fmt.Sprintf("\033[90m%d more on GitHub\033[0m", t.More))
	}
	return out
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

// diffHeading is the diff's heading: which PR, how many files and lines,
// then the file and hunk the top of the view is in (a sticky header, as
// GitHub keeps the file's name in view), and how current the files are.
func (m model) diffHeading() string {
	sc := m.prScr
	s := "\033[1m" + prAddress(sc.sel) + "\033[0m"
	st := m.prFiles[sc.sel]
	switch {
	case st == nil || (st.busy && st.at.IsZero()):
		return s + " \033[90m· reading its files…\033[0m"
	case st.err != "":
		s += " \033[31m· " + st.err + "\033[0m"
	}
	if st.at.IsZero() {
		return s
	}
	files := st.files
	add, del := 0, 0
	for _, f := range files {
		add += f.Additions
		del += f.Deletions
	}
	s += fmt.Sprintf(" \033[90m%d files\033[0m \033[32m+%d\033[0m \033[31m−%d\033[0m", len(files), add, del)
	_, hunks, starts := m.diffLines(m.prPaneWidth())
	if f := stopIndex(starts, sc.diffScroll); f >= 0 && f < len(files) {
		s += fmt.Sprintf(" \033[90m· file %d/%d\033[0m \033[1m%s\033[0m", f+1, len(files), files[f].Path)
	}
	if h := stopIndex(hunks, sc.diffScroll); len(hunks) > 0 {
		s += fmt.Sprintf(" \033[90m· hunk %d/%d\033[0m", max(h+1, 1), len(hunks))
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

// diffLines is the selected PR's diff as one stream, every file in turn as
// GitHub's Files tab draws them, width wide (its last column the
// scrollbar's), with the lines its hunks and its files start on. Kept in
// prScreen.diffCache until anything it's drawn from changes.
func (m model) diffLines(width int) ([]string, []int, []int) {
	sc := m.prScr
	if sc == nil {
		return nil, nil, nil
	}
	st := m.prFiles[sc.sel]
	if st == nil || st.at.IsZero() {
		msg := "reading its files from GitHub…"
		if st != nil && st.err != "" && !st.busy {
			msg = "couldn't read its files: r tries again"
		}
		return []string{" \033[90m" + msg + "\033[0m"}, nil, nil
	}
	var page github.PRPage
	if ps := m.prPages[sc.sel]; ps != nil {
		page = ps.page
	}
	key := fmt.Sprint(sc.sel, width, st.at.UnixNano(), len(st.files), page.Fetched.UnixNano(), page.URL, sc.showResolved)
	if c := sc.diffCache; c != nil && c.key == key {
		return c.lines, c.hunks, c.files
	}
	var lines []string
	var hunks, starts []int
	targets := map[int]diffTarget{}
	if len(st.files) == 0 {
		lines = []string{" \033[90mno files changed\033[0m"}
	}
	for i, f := range st.files {
		if i > 0 {
			lines = append(lines, "")
		}
		starts = append(starts, len(lines))
		lines = append(lines, fileHeader(f, width-1))
		var threads []github.PRThread
		for _, t := range page.Threads {
			if t.Path == f.Path {
				threads = append(threads, t)
			}
		}
		body, hs, tg := m.fileDiffLines(f, threads, width-1)
		for _, h := range hs {
			hunks = append(hunks, len(lines)+h)
		}
		for at, t := range tg {
			targets[len(lines)+at] = t
		}
		lines = append(lines, body...)
	}
	if c := sc.diffCache; c != nil {
		c.key, c.lines, c.hunks, c.files, c.targets = key, lines, hunks, starts, targets
	}
	return lines, hunks, starts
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

// fileHeader is a file's row in the diff stream: its status letter, its
// path (and the one it was renamed from), its counts, then a rule.
func fileHeader(f github.PRFile, width int) string {
	letter, colour := prFileStatus(f.Status)
	name := f.Path
	if f.Previous != "" && f.Previous != f.Path {
		name = f.Previous + " → " + f.Path
	}
	counts := fmt.Sprintf("\033[32m+%d\033[0m \033[31m−%d\033[0m", f.Additions, f.Deletions)
	room := max(width-6-ansi.StringWidth(ansi.Strip(counts))-2, 8)
	name = ansi.Truncate(name, room, "…")
	s := " " + colour + "\033[1m" + letter + "\033[0m \033[1m" + name + "\033[0m " + counts + " "
	return s + "\033[90m" + strings.Repeat("─", max(width-ansi.StringWidth(ansi.Strip(s)), 0)) + "\033[0m"
}

// fileDiffLines is one file's patch drawn width wide and the lines its
// hunks start on: each line with its old and new line numbers, removed
// lines red, added green, hunk headers cyan, one too long for w wrapped onto
// rows with no numbers (wrapCode), and its review threads under
// the line each is on (one outdated or off the diff at the top, one on a
// line the patch doesn't show at the end). A file with no patch, or one
// over diffMaxLines, is a summary.
func (m model) fileDiffLines(f github.PRFile, threads []github.PRThread, w int) ([]string, []int, map[int]diffTarget) {
	if f.Patch == "" {
		why := "binary, or too large for GitHub to show"
		if f.Additions+f.Deletions == 0 {
			why = "no lines changed (a rename, or its mode)"
		}
		return []string{" \033[90m" + why + fmt.Sprintf(": +%d −%d · ^X O opens it on GitHub", f.Additions, f.Deletions) + "\033[0m"}, nil, nil
	}
	raw := strings.Split(strings.TrimRight(f.Patch, "\n"), "\n")
	if len(raw) > diffMaxLines {
		return []string{" \033[90m" + fmt.Sprintf("%d diff lines (+%d −%d): too large to draw here · ^X O opens it on GitHub", len(raw), f.Additions, f.Deletions) + "\033[0m"}, nil, nil
	}
	placed := map[int]bool{}
	var out []string
	var hunks []int
	targets := map[int]diffTarget{}
	for i, t := range threads {
		if t.Line == 0 { // outdated or off the diff: its comments at the top
			placed[i] = true
			out = append(out, m.threadLines(t, w, false)...)
		}
	}
	under := func(side string, line int) {
		for i, t := range threads {
			s := t.Side
			if s == "" {
				s = "RIGHT"
			}
			if !placed[i] && s == side && t.Line == line {
				placed[i] = true
				out = append(out, m.threadLines(t, w, true)...)
			}
		}
	}
	oldN, newN := 0, 0
	num := func(n int) string {
		if n <= 0 {
			return "     "
		}
		return fmt.Sprintf("%5d", n)
	}
	code := func(gutter, colour, l string, t diffTarget) {
		for i, r := range wrapCode(l, max(w-12, 4)) {
			if i > 0 {
				gutter = strings.Repeat(" ", 11)
			}
			targets[len(out)] = t // each of its rows is that line, to comment on
			out = append(out, "\033[90m"+gutter+"\033[0m "+colour+r+"\033[0m")
		}
	}
	for _, l := range raw {
		l = expandTabs(l)
		switch {
		case strings.HasPrefix(l, "@@"):
			oldN, newN = hunkStart(l)
			hunks = append(hunks, len(out))
			out = append(out, "\033[36m"+ansi.Truncate(l, w, "…")+"\033[0m")
		case strings.HasPrefix(l, "+"):
			code(num(0)+" "+num(newN), "\033[32m", l, diffTarget{f.Path, newN, "RIGHT"})
			under("RIGHT", newN)
			newN++
		case strings.HasPrefix(l, "-"):
			code(num(oldN)+" "+num(0), "\033[31m", l, diffTarget{f.Path, oldN, "LEFT"})
			under("LEFT", oldN)
			oldN++
		case strings.HasPrefix(l, `\`):
			out = append(out, "\033[90m"+strings.Repeat(" ", 12)+ansi.Truncate(l, max(w-12, 4), "…")+"\033[0m")
		default:
			code(num(oldN)+" "+num(newN), "", l, diffTarget{f.Path, newN, "RIGHT"}) // an unchanged line, commented on as it is now
			under("RIGHT", newN)
			under("LEFT", oldN)
			oldN++
			newN++
		}
	}
	for i, t := range threads { // on a line the patch doesn't show
		if !placed[i] {
			out = append(out, m.threadLines(t, w, false)...)
		}
	}
	return out, hunks, targets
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

// prScreenMouse is the mouse on the PR screen, a shortcut for its keys: the
// wheel moves the list or scrolls the right pane under the pointer, a click
// on a list row selects it as ↑↓ would (giving the list the keys), and a
// click on the right pane gives it the keys as Enter would. The divider is the
// list's scrollbar: the wheel over it moves the list, as on the main list, and
// a click on it does nothing. A selection
// moved here starts its rest from Update (settle).
func (m model) prScreenMouse(msg tea.MouseMsg) model {
	if msg.Action != tea.MouseActionPress {
		return m
	}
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
		m.scrollPane(n)
	case tea.MouseButtonLeft:
		if msg.Y < 2 || msg.X == lw {
			return m
		}
		if msg.X > lw {
			if sc.sel != "" {
				sc.pane = true
				m.clickPRPane(msg.Y - sideHead)
			}
			return m
		}
		row := msg.Y - sideHead
		if sc.filtering || sc.filter.Value() != "" {
			row -= 2
		}
		rows := m.screenRows()
		items := sideItems(sectionsOf(rows))
		if at := row + sc.top; row >= 0 && msg.Y < sideHead+m.sideRows() && at < len(items) && items[at] >= 0 {
			sc.settle = m.selectRow(rows[items[at]])
			sc.pane = false
		}
	}
	return m
}

// clickPRPane is a click on row of the right pane, its heading 0: the diff's
// cursor goes to the line there, and a resolved thread's own line shows or
// folds them, as t does.
func (m *model) clickPRPane(row int) {
	sc := m.prScr
	if row < 1 || row > m.prBodyRows() {
		return
	}
	var lines []string
	at := row - 1
	if m.prDiffView {
		lines, _, _ = m.diffLines(m.prPaneWidth())
		at += min(max(sc.diffScroll, 0), max(len(lines)-1, 0))
	} else {
		lines = m.pageLines(m.prPaneWidth())
		at += min(max(sc.pageScroll, 0), max(len(lines)-m.prBodyRows(), 0))
	}
	if at >= len(lines) {
		return
	}
	if m.prDiffView {
		sc.diffCur = at
	}
	if strings.HasPrefix(lines[at], resolvedFolded) || strings.HasPrefix(lines[at], resolvedShown) {
		sc.showResolved = !sc.showResolved
	}
}

// How threadLines starts a resolved thread's own line, folded and shown.
const (
	resolvedFolded = " \033[90m▸ resolved thread"
	resolvedShown  = " \033[33m▾\033[0m \033[33mresolved thread"
)

// prScreenShortcuts is the ? popup's keys on the PR screen, for where the
// keys are.
func (m model) prScreenShortcuts() [][2]string {
	sc := m.prScr
	name, prs := "the PR screen", "your PRs"
	if m.needs != nil {
		name, prs = "needs you", "what needs you, sessions and PRs"
	}
	out := [][2]string{{"", name}}
	add := func(k, what string) { out = append(out, [2]string{k, what}) }
	switch {
	case sc.filtering:
		add("type", "filter the PRs by status, repo#N, owner or title")
		add(keyEnter+" "+keyEsc, "leave the filter box, keeping what's typed")
	case !sc.pane:
		add("↑↓ j k", "move through "+prs+"; the right pane follows, no Enter needed")
		add("g G", "the first / last PR")
		add("pgup pgdn", "half a page of PRs")
		add(keyEnter+" →", "give the right pane the keys")
		add("/", "filter the PRs (esc clears the filter, then closes the screen)")
		if m.needs == nil {
			add("s", "the longest open first in each group, or back to the usual order")
		}
		add("r", "ask for your PRs again")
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
		add(keyTab, "flip between its conversation and its diff")
		if sc.pane {
			add("space b", "a page down / up")
		}
		add("^D ^U", "half a page down / up")
		add("n p", "the next / previous file in the diff (from the conversation, opens the diff)")
		add("] [", "the next / previous hunk")
		add("t", "show or fold resolved review threads")
	}
	if !sc.filtering {
		out = append(out, [2]string{"", "reviewing it, as you on GitHub (a box opens; enter sends it, esc drops it)"})
		add("a", "approve it, with a note if you type one")
		add("x", "request changes: type why")
		add("c", "comment: on the line under the cursor while the diff has the keys (↑↓ move it), else on the PR")
	}
	out = append(out, [2]string{"", "the selected PR"})
	if !sc.filtering {
		mark := "space"
		if sc.pane { // there space reads a page on
			mark = "m"
		}
		add(mark, "mark it to merge with others, or unmark it (only a ready PR)")
	}
	add("^X A", "mark every ready PR shown, or unmark them all")
	u := m.prRow()
	merge, draft, closing := prKeys(m.prs[u])
	pr := github.PRName(u) // the palette lists these over the row they act on
	if n := len(m.prMarks) - len(m.hiddenMarks()); n > 0 {
		add("^X M", "merge the "+strconv.Itoa(n)+" marked: lists them and asks first")
	} else if u != "" && merge != "" {
		add("^X M", merge+" "+pr+" (asks first when something holds it back)")
	}
	if u != "" && draft != "" {
		add("^X D", "turn "+pr+" to a draft, or back to ready")
	}
	if u != "" && closing != "" {
		add("^X C", closing+" "+pr+"; ^Z takes it back")
	}
	if u != "" {
		add("^X O", "open "+pr+" in the browser (^O too)")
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
