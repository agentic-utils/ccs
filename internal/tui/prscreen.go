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
// tab (^X M/D/C/O/S, practions.go). The focus (prScreen.focus) moves list →
// page → files → diff:
//
//   - list: ↑↓ (j/k, ^P/^N) move, Enter or → opens the PR's page, f its files,
//     / filters the rows (Enter or Esc leaves the box), r asks for the rows
//     again; the right pane shows what ccs already holds of it (prdetails.go's
//     notes, and its page if read this run), asking GitHub nothing.
//   - page: its details, its description rendered as the preview renders a
//     message, and its conversation (issue comments, reviews, review threads)
//     in time order, resolved threads folded until t; ↑↓ PgUp/PgDn scroll, r
//     reads it again, f its files, Esc or ← back to the list.
//   - files: each file changed with its additions and deletions; Enter or →
//     opens its diff, Esc or ← back to the page.
//   - diff: the file's patch coloured as GitHub does (red, green, hunk
//     headers), review threads at their lines; n/p next and previous file,
//     ]/[ next and previous hunk; Esc or ← back to the files. A file GitHub
//     gives no patch for (binary, too large) or one over diffMaxLines is
//     summarised, not drawn.
//
// GitHub is asked only when a PR is opened (Enter, f) or r is pressed:
// github.FetchPRPage, one GraphQL query saved by the PR's updatedAt, so
// opening one the shared state says is unchanged costs nothing, and
// github.FetchPRFiles, REST through the ETag cache. Never polled: an open
// page is read again only when the shared state (m.prs, from the board's
// fetch or a session's PR round) says its updatedAt moved (prScreenFollow).
// The title row says as of when, and GitHub's back-off when it is refusing.

// The screen's focus.
const (
	focusList = iota
	focusPage
	focusFiles
	focusDiff
)

// diffMaxLines is the most patch lines drawn for one file; a larger one is
// summarised.
const diffMaxLines = 4000

// prScreen is the PR screen's state while it is open.
type prScreen struct {
	sel          string // the selected PR's address
	top          int    // the first list row in view
	filter       textinput.Model
	filtering    bool // the filter box has the keys
	focus        int
	pageScroll   int
	showResolved bool
	fileCur      int
	fileTop      int
	diffScroll   int
	cache        *prPageCache // the page's drawn lines, kept between frames
}

// prPageCache is the right pane's lines for one key, so a frame redrawn
// for anything else renders no markdown.
type prPageCache struct {
	key   string
	lines []string
}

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
	ghBackoff    = github.Backoff
)

// openPRScreen opens the PR screen on what it last had and asks for the
// rows afresh.
func (m *model) openPRScreen() tea.Cmd {
	f := textinput.New()
	f.Prompt = "/ "
	f.Placeholder = "filter"
	f.Cursor.SetMode(cursor.CursorStatic)
	f.Focus()
	m.prScr = &prScreen{filter: f, cache: &prPageCache{}}
	if rows := m.prScreenRows(); len(rows) > 0 {
		m.prScr.sel = rows[0].url
	}
	m.chatFocus = false
	return m.boardCmd()
}

// closePRScreen goes back to the session list. A PR action still running
// carries on; its outcome is in the activity log.
func (m *model) closePRScreen() {
	if m.prScr == nil {
		return
	}
	m.prScr = nil
	m.popChord, m.prAsk, m.prActNote, m.prActBad, m.prMergesWait = false, nil, "", false, nil
}

// prScreenRows is the list's rows: the board's, filtered by the box with
// the search's word rule over the row as drawn and its address.
func (m model) prScreenRows() []linkItem {
	items := m.boardItems()
	if m.prScr == nil {
		return items
	}
	terms := strings.Fields(strings.ToLower(m.prScr.filter.Value()))
	if len(terms) == 0 {
		return items
	}
	now := time.Now()
	var out []linkItem
	for _, it := range items {
		r, _ := m.boardRow(it.url)
		if transcript.QueryMatches(strings.ToLower(ansi.Strip(m.boardText(r, now))+" "+it.url), "", terms) {
			out = append(out, it)
		}
	}
	return out
}

// prScreenCursor is the selected row's index in rows, 0 when it isn't
// there.
func (m model) prScreenCursor(rows []linkItem) int {
	return max(slices.IndexFunc(rows, func(l linkItem) bool { return l.url == m.prScr.sel }), 0)
}

// moveScreen moves the selection n rows, clamped.
func (m *model) moveScreen(n int) {
	rows := m.prScreenRows()
	if len(rows) == 0 {
		m.prScr.sel = ""
		return
	}
	i := min(max(m.prScreenCursor(rows)+n, 0), len(rows)-1)
	if rows[i].url != m.prScr.sel {
		m.prScr.sel = rows[i].url
		m.prScr.pageScroll, m.prScr.fileCur, m.prScr.fileTop, m.prScr.diffScroll = 0, 0, 0, 0
	}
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
	if sc == nil || sc.sel != msg.url || (sc.focus != focusFiles && sc.focus != focusDiff) {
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
	if sc := m.prScr; sc != nil && sc.sel == msg.url {
		sc.fileCur = min(sc.fileCur, max(len(st.files)-1, 0))
	}
}

// prScreenFollow reads the open PR's page again when the shared state says
// it changed since it was read: never a poll, only a change someone else
// already saw.
func (m *model) prScreenFollow() tea.Cmd {
	sc := m.prScr
	if sc == nil || sc.sel == "" || sc.focus == focusList {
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
	if m.prAsk != nil || (m.prMergesWait != nil && k == "esc") { // a question has the keys until answered
		m, cmd, _ := m.prPopKey(k)
		return m, cmd
	}
	m.prActNote, m.prActBad = "", false // shown until the next key
	if letter, ok := strings.CutPrefix(k, "^x "); ok {
		if strings.Contains("mdcos", letter) && len(letter) == 1 {
			m.popChord = true
			m, cmd, _ := m.prPopKey(letter)
			return m, cmd
		}
		return m, nil // an unknown chord does nothing
	}
	if strings.HasPrefix(k, "^t ") {
		return m, nil
	}
	if sc.filtering {
		switch k {
		case "enter", "esc":
			sc.filtering = false
			return m, nil
		case "up", "down", "ctrl+p", "ctrl+n":
			m.moveScreen(map[string]int{"up": -1, "ctrl+p": -1, "down": 1, "ctrl+n": 1}[k])
			return m, nil
		}
		before := sc.filter.Value()
		var cmd tea.Cmd
		sc.filter, cmd = editKey(sc.filter, msg)
		if sc.filter.Value() != before {
			sc.top = 0
			m.moveScreen(0) // onto a row still shown
		}
		return m, cmd
	}
	switch k {
	case "ctrl+g":
		m.closePRScreen()
		return m, nil
	case "?":
		m.helpOpen, m.helpScroll = true, 0
		return m, nil
	case "ctrl+o":
		if sc.sel != "" {
			stats.Record("tui.link_open", stats.Key)
			return m, openLinkCmd(sc.sel)
		}
		return m, nil
	}
	switch sc.focus {
	case focusList:
		return m.prListKey(k)
	case focusPage:
		return m.prPageKey(k)
	case focusFiles:
		return m.prFilesKey(k)
	}
	return m.prDiffKey(k)
}

// prListKey is a key with the list focused.
func (m model) prListKey(k string) (tea.Model, tea.Cmd) {
	sc := m.prScr
	switch k {
	case "esc":
		if sc.filter.Value() != "" {
			sc.filter.SetValue("")
			m.moveScreen(0)
			return m, nil
		}
		m.closePRScreen()
	case "up", "k", "ctrl+p":
		m.moveScreen(-1)
	case "down", "j", "ctrl+n":
		m.moveScreen(1)
	case "pgup":
		m.moveScreen(-m.prBodyRows())
	case "pgdown":
		m.moveScreen(m.prBodyRows())
	case "home", "g":
		m.moveScreen(-1 << 20)
	case "end", "G":
		m.moveScreen(1 << 20)
	case "/":
		sc.filtering = true
	case "r":
		stats.Record("tui.pr_screen_refresh", stats.Key)
		return m, m.boardCmd()
	case "enter", "right", "l":
		if sc.sel == "" {
			return m, nil
		}
		stats.Record("tui.pr_page", stats.Key)
		sc.focus, sc.pageScroll = focusPage, 0
		return m, m.pageCmd(sc.sel, false)
	case "f":
		return m.openFiles()
	}
	return m, nil
}

// openFiles shows the selected PR's files, reading them (and its page, for
// its review threads) when they aren't held.
func (m model) openFiles() (tea.Model, tea.Cmd) {
	sc := m.prScr
	if sc.sel == "" {
		return m, nil
	}
	stats.Record("tui.pr_files", stats.Key)
	sc.focus = focusFiles
	return m, tea.Batch(m.pageCmd(sc.sel, false), m.filesCmd(sc.sel, false))
}

// prPageKey is a key with the page focused.
func (m model) prPageKey(k string) (tea.Model, tea.Cmd) {
	sc := m.prScr
	switch k {
	case "esc", "left", "h":
		sc.focus = focusList
	case "up", "k":
		m.scrollPage(-1)
	case "down", "j":
		m.scrollPage(1)
	case "pgup":
		m.scrollPage(-m.prBodyRows())
	case "pgdown", " ":
		m.scrollPage(m.prBodyRows())
	case "home", "g":
		sc.pageScroll = 0
	case "end", "G":
		m.scrollPage(1 << 20)
	case "ctrl+p", "ctrl+n": // the next PR's page, as the list would open it
		m.moveScreen(map[string]int{"ctrl+p": -1, "ctrl+n": 1}[k])
		return m, m.pageCmd(sc.sel, false)
	case "t":
		sc.showResolved = !sc.showResolved
	case "r":
		stats.Record("tui.pr_screen_refresh", stats.Key)
		return m, m.pageCmd(sc.sel, true)
	case "f":
		return m.openFiles()
	}
	return m, nil
}

// prFilesKey is a key with the files list focused.
func (m model) prFilesKey(k string) (tea.Model, tea.Cmd) {
	sc := m.prScr
	n := len(m.screenFiles())
	switch k {
	case "esc", "left", "h":
		sc.focus = focusPage
	case "up", "k", "ctrl+p":
		sc.fileCur = max(sc.fileCur-1, 0)
	case "down", "j", "ctrl+n":
		sc.fileCur = min(sc.fileCur+1, max(n-1, 0))
	case "pgup":
		sc.fileCur = max(sc.fileCur-m.prBodyRows(), 0)
	case "pgdown":
		sc.fileCur = min(sc.fileCur+m.prBodyRows(), max(n-1, 0))
	case "home", "g":
		sc.fileCur = 0
	case "end", "G":
		sc.fileCur = max(n-1, 0)
	case "r":
		stats.Record("tui.pr_screen_refresh", stats.Key)
		return m, tea.Batch(m.pageCmd(sc.sel, true), m.filesCmd(sc.sel, true))
	case "enter", "right", "l":
		if n > 0 {
			stats.Record("tui.pr_diff", stats.Key)
			sc.focus, sc.diffScroll = focusDiff, 0
		}
	}
	return m, nil
}

// prDiffKey is a key with a file's diff focused.
func (m model) prDiffKey(k string) (tea.Model, tea.Cmd) {
	sc := m.prScr
	n := len(m.screenFiles())
	switch k {
	case "esc", "left", "h":
		sc.focus = focusFiles
	case "up", "k":
		m.scrollDiff(-1)
	case "down", "j":
		m.scrollDiff(1)
	case "pgup":
		m.scrollDiff(-m.prBodyRows())
	case "pgdown", " ":
		m.scrollDiff(m.prBodyRows())
	case "home", "g":
		sc.diffScroll = 0
	case "end", "G":
		m.scrollDiff(1 << 20)
	case "n":
		if sc.fileCur < n-1 {
			sc.fileCur++
			sc.diffScroll = 0
		}
	case "p":
		if sc.fileCur > 0 {
			sc.fileCur--
			sc.diffScroll = 0
		}
	case "]", "[":
		_, hunks := m.diffLines(m.prPaneWidth())
		if k == "]" {
			for _, h := range hunks {
				if h > sc.diffScroll {
					sc.diffScroll = h
					break
				}
			}
		} else {
			for i := len(hunks) - 1; i >= 0; i-- {
				if hunks[i] < sc.diffScroll {
					sc.diffScroll = hunks[i]
					break
				}
			}
		}
	case "r":
		stats.Record("tui.pr_screen_refresh", stats.Key)
		return m, tea.Batch(m.pageCmd(sc.sel, true), m.filesCmd(sc.sel, true))
	}
	return m, nil
}

// scrollPage scrolls the page n rows, clamped.
func (m *model) scrollPage(n int) {
	lines := m.pageLines(m.prPaneWidth())
	m.prScr.pageScroll = min(max(m.prScr.pageScroll+n, 0), max(len(lines)-m.prBodyRows(), 0))
}

// scrollDiff scrolls the diff n rows, clamped.
func (m *model) scrollDiff(n int) {
	lines, _ := m.diffLines(m.prPaneWidth())
	m.prScr.diffScroll = min(max(m.prScr.diffScroll+n, 0), max(len(lines)-1, 0)) // past the end, so the last hunk can sit at the top
}

// screenFiles is the selected PR's files as held, nil before they're read.
func (m model) screenFiles() []github.PRFile {
	if m.prScr == nil {
		return nil
	}
	if st := m.prFiles[m.prScr.sel]; st != nil {
		return st.files
	}
	return nil
}

// The screen's layout: the title row, a rule, the panes, then the PR
// action line(s) and the hint row.

// prListWidth is the list pane's width: a third of the screen, 30 to 60.
func (m model) prListWidth() int { return min(max(m.width/3, 30), 60) }

// prPaneWidth is the right pane's width, its scrollbar's column included.
func (m model) prPaneWidth() int { return max(m.width-m.prListWidth()-1, 20) }

// prFootLines is the lines under the panes: the PR action line(s) and the
// hint row.
func (m model) prFootLines() []string {
	lines := m.prActLines(max(m.width-2, 10))
	return append(lines, m.prScreenHints())
}

// prBodyRows is how many rows the panes have; the right pane's first row
// is its own heading.
func (m model) prBodyRows() int {
	return max(m.height-2-len(m.prFootLines())-1, 3)
}

// prScreenView draws the PR screen.
func (m model) prScreenView() string {
	lw, pw := m.prListWidth(), m.prPaneWidth()
	foot := m.prFootLines()
	rows := max(m.height-2-len(foot), 4)
	title := "\033[1mccs · your open PRs\033[0m \033[90m" + strconv.Itoa(len(m.board)) + " · " + ansi.Strip(m.boardStatus(m.width, time.Now())) + "\033[0m"
	if b := ghBackoff(time.Now()); len(b) > 0 {
		title += " \033[33m· GitHub refusing: " + strings.Join(b, ", ") + "\033[0m"
	}
	var out []string
	out = append(out, ansi.Truncate(title, m.width, "…")+"\033[0m")
	out = append(out, "\033[90m"+strings.Repeat("─", lw)+"┬"+strings.Repeat("─", max(m.width-lw-1, 0))+"\033[0m")
	left := m.prListPane(lw, rows)
	right := m.prRightPane(pw, rows)
	for i := 0; i < rows; i++ {
		l, r := "", ""
		if i < len(left) {
			l = left[i]
		}
		if i < len(right) {
			r = right[i]
		}
		l = ansi.Truncate(l, lw, "")
		l += "\033[0m" + strings.Repeat(" ", max(lw-ansi.StringWidth(l), 0))
		out = append(out, l+"\033[90m│\033[0m"+ansi.Truncate(r, pw, "")+"\033[0m")
	}
	for _, f := range foot {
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
	case sc.focus == focusList:
		pairs = []string{"↑↓", "move", keyEnter, "open", "f", "files", "/", "filter", "r", "refresh", keyEsc, "back"}
	case sc.focus == focusPage:
		pairs = []string{"↑↓", "scroll", "^P/^N", "prev/next PR", "f", "files", "t", map[bool]string{true: "fold resolved", false: "show resolved"}[sc.showResolved], "r", "refresh", keyEsc, "list"}
	case sc.focus == focusFiles:
		pairs = []string{"↑↓", "move", keyEnter, "diff", "r", "refresh", keyEsc, "page"}
	default:
		pairs = []string{"↑↓", "scroll", "n/p", "file", "]/[", "hunk", "r", "refresh", keyEsc, "files"}
	}
	pairs = append(pairs, "^G", "close", "?", "help")
	return "\033[90m" + hints(pairs...) + "\033[0m"
}

// prListPane is the left pane's lines: the filter box when it's in use,
// then the rows under their headings, the selected one marked.
func (m model) prListPane(width, rows int) []string {
	sc := m.prScr
	var out []string
	if sc.filtering || sc.filter.Value() != "" {
		in := sc.filter
		in.Width = max(width-4, 4)
		if !sc.filtering {
			in.Blur()
		}
		out = append(out, " "+in.View(), "")
	}
	items := m.prScreenRows()
	if len(items) == 0 {
		switch {
		case len(m.board) == 0 && m.boardBusy:
			out = append(out, " \033[90masking for your PRs…\033[0m")
		case len(m.board) == 0:
			out = append(out, " \033[90mno open PRs\033[0m")
		default:
			out = append(out, " \033[90mnothing matches\033[0m")
		}
		return out
	}
	cur := m.prScreenCursor(items)
	now := time.Now()
	type row struct {
		text string
		item int
	}
	var disp []row
	for i, it := range items {
		if i == 0 || items[i-1].section != it.section {
			if i > 0 {
				disp = append(disp, row{"", -1})
			}
			disp = append(disp, row{" \033[90m─ " + it.section + " ─\033[0m", -1})
		}
		r, _ := m.boardRow(it.url)
		first, second := m.boardLines(r, now)
		if i == cur {
			mark := "\033[1m› "
			if sc.focus == focusList {
				mark = "\033[1;7m› "
			}
			first = mark + ansi.Strip(first) + "\033[0m"
		} else {
			first = "  " + first
		}
		disp = append(disp, row{" " + first, i}, row{"    " + second, i})
	}
	avail := max(rows-len(out), 1)
	at := slices.IndexFunc(disp, func(r row) bool { return r.item == cur })
	top := min(max(sc.top, 0), max(len(disp)-avail, 0))
	if at < top {
		top = max(at-1, 0) // its heading with it
	}
	if at >= top+avail {
		top = at - avail + 1
	}
	sc.top = top
	thumb, size, bar := scrollThumb(len(disp), top, avail)
	for i := top; i < min(top+avail, len(disp)); i++ {
		line := ansi.Truncate(disp[i].text, width-1, "…")
		if bar {
			line = withBar(line, width, barCell(i-top, thumb, size))
		}
		out = append(out, line)
	}
	return out
}

// prRightPane is the right pane's lines: a heading saying what it shows,
// then the page, the files or a diff, scrolled.
func (m model) prRightPane(width, rows int) []string {
	sc := m.prScr
	if sc.sel == "" {
		return []string{" \033[90mno PR selected\033[0m"}
	}
	body := rows - 1
	var head string
	var lines []string
	var scroll int
	switch sc.focus {
	case focusFiles:
		head, lines = m.filesHeading(), m.fileLines(width)
		scroll = max(sc.fileCur-body+1, 0)
		sc.fileTop = scroll
	case focusDiff:
		head = m.diffHeading()
		lines, _ = m.diffLines(width)
		scroll = sc.diffScroll
	default:
		head, lines = m.pageHeading(), m.pageLines(width)
		scroll = sc.pageScroll
	}
	if sc.focus == focusDiff {
		scroll = min(max(scroll, 0), max(len(lines)-1, 0))
	} else {
		scroll = min(max(scroll, 0), max(len(lines)-body, 0))
	}
	out := []string{" " + ansi.Truncate(head, width-2, "…") + "\033[0m"}
	thumb, size, bar := scrollThumb(len(lines), scroll, body)
	for i := scroll; i < min(scroll+body, len(lines)); i++ {
		line := lines[i]
		if bar {
			line = withBar(line, width, barCell(i-scroll, thumb, size))
		}
		out = append(out, line)
	}
	return out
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
	case sc.focus == focusList:
		s += " \033[90m· enter reads its description and conversation\033[0m"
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
	for _, n := range m.prNotes(it, p) {
		if n.label == "title" {
			continue
		}
		out = append(out, n.lines(" ", width-2, open)...)
	}
	on, off := linkOn, linkOff
	out = append(out, " "+detailDim+"link"+detailOff(open)+" "+on+hyperlink(sc.sel, ansi.Truncate(sc.sel, max(width-8, 8), "…"))+off+"\033[0m")
	if page.URL != sc.sel {
		out = append(out, "")
		switch {
		case busy:
			out = append(out, " \033[90mreading its description and conversation…\033[0m")
		case sc.focus == focusList:
			out = append(out, " \033[90menter reads its description and conversation\033[0m")
		}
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
	s := fmt.Sprintf("conversation · %d comments · %d reviews · %d threads", len(p.Comments)+p.MoreComments, len(p.Reviews)+p.MoreReviews, len(p.Threads)+p.MoreThreads)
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
		s := fmt.Sprintf("▸ resolved thread on %s · %d comments · t shows", place, len(t.Comments)+t.More)
		if inDiff {
			s = fmt.Sprintf("▸ resolved thread · %d comments · t shows", len(t.Comments)+t.More)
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

// filesHeading is the files list's heading: how many and their totals.
func (m model) filesHeading() string {
	sc := m.prScr
	st := m.prFiles[sc.sel]
	s := "\033[1m" + prAddress(sc.sel) + " · files changed\033[0m"
	switch {
	case st == nil || (st.busy && st.at.IsZero()):
		return s + " \033[90m· reading from GitHub…\033[0m"
	case st.err != "":
		s += " \033[31m· " + st.err + "\033[0m"
	}
	add, del := 0, 0
	for _, f := range st.files {
		add += f.Additions
		del += f.Deletions
	}
	if !st.at.IsZero() {
		s += fmt.Sprintf(" \033[90m%d ·\033[0m \033[32m+%d\033[0m \033[31m−%d\033[0m \033[90m· as of %s\033[0m", len(st.files), add, del, agoText(st.at, time.Now()))
	}
	if st.busy {
		s += " \033[90m· reading…\033[0m"
	}
	return s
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

// fileLines is the files list drawn width wide, the selected one marked.
func (m model) fileLines(width int) []string {
	sc := m.prScr
	files := m.screenFiles()
	if len(files) == 0 {
		if st := m.prFiles[sc.sel]; st != nil && !st.at.IsZero() {
			return []string{" \033[90mno files changed\033[0m"}
		}
		return nil
	}
	var out []string
	for i, f := range files {
		letter, colour := prFileStatus(f.Status)
		counts := fmt.Sprintf("\033[32m+%d\033[0m \033[31m−%d\033[0m", f.Additions, f.Deletions)
		name := f.Path
		if f.Previous != "" && f.Previous != f.Path {
			name = f.Previous + " → " + f.Path
		}
		room := width - 6 - ansi.StringWidth(ansi.Strip(counts)) - 1
		name = ansi.Truncate(name, max(room, 8), "…")
		mark := "  "
		if i == sc.fileCur {
			mark, name = "\033[1m› ", "\033[1m"+name+"\033[22m"
		}
		pad := strings.Repeat(" ", max(room-ansi.StringWidth(ansi.Strip(name)), 1))
		out = append(out, mark+colour+letter+"\033[39m "+name+pad+counts+"\033[0m")
	}
	return out
}

// diffHeading is the diff's heading: the file, its counts, which file of
// how many and which hunk the view is in.
func (m model) diffHeading() string {
	sc := m.prScr
	files := m.screenFiles()
	if sc.fileCur >= len(files) {
		return "\033[90mno file\033[0m"
	}
	f := files[sc.fileCur]
	_, hunks := m.diffLines(m.prPaneWidth())
	h := 0
	for i, at := range hunks {
		if at <= sc.diffScroll {
			h = i + 1
		}
	}
	s := fmt.Sprintf("\033[1m%s\033[0m \033[32m+%d\033[0m \033[31m−%d\033[0m \033[90m· file %d/%d", f.Path, f.Additions, f.Deletions, sc.fileCur+1, len(files))
	if len(hunks) > 0 {
		s += fmt.Sprintf(" · hunk %d/%d", max(h, 1), len(hunks))
	}
	return s + "\033[0m"
}

// diffLines is the selected file's diff drawn width wide (its last column
// the scrollbar's) and the lines its hunks start on: each line with its old
// and new line numbers, removed lines red, added green, hunk headers cyan,
// and the PR's review threads under the line each is on (one outdated or
// off the diff at the top). A file with no patch, or one over diffMaxLines,
// is a summary.
func (m model) diffLines(width int) ([]string, []int) {
	sc := m.prScr
	files := m.screenFiles()
	if sc == nil || sc.fileCur >= len(files) {
		return nil, nil
	}
	f := files[sc.fileCur]
	var threads []github.PRThread
	if st := m.prPages[sc.sel]; st != nil {
		for _, t := range st.page.Threads {
			if t.Path == f.Path {
				threads = append(threads, t)
			}
		}
	}
	w := width - 1
	if f.Patch == "" {
		why := "binary, or too large for GitHub to show"
		if f.Additions+f.Deletions == 0 {
			why = "no lines changed (a rename, or its mode)"
		}
		return []string{" \033[90m" + why + fmt.Sprintf(": +%d −%d · ^X O opens it on GitHub", f.Additions, f.Deletions) + "\033[0m"}, nil
	}
	raw := strings.Split(strings.TrimRight(f.Patch, "\n"), "\n")
	if len(raw) > diffMaxLines {
		return []string{" \033[90m" + fmt.Sprintf("%d diff lines (+%d −%d): too large to draw here · ^X O opens it on GitHub", len(raw), f.Additions, f.Deletions) + "\033[0m"}, nil
	}
	placed := map[int]bool{}
	var out []string
	var hunks []int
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
	for _, l := range raw {
		l = expandTabs(l)
		switch {
		case strings.HasPrefix(l, "@@"):
			oldN, newN = hunkStart(l)
			hunks = append(hunks, len(out))
			out = append(out, "\033[36m"+ansi.Truncate(l, w, "…")+"\033[0m")
		case strings.HasPrefix(l, "+"):
			out = append(out, "\033[90m"+num(0)+" "+num(newN)+"\033[0m \033[32m"+ansi.Truncate(l, max(w-12, 4), "…")+"\033[0m")
			under("RIGHT", newN)
			newN++
		case strings.HasPrefix(l, "-"):
			out = append(out, "\033[90m"+num(oldN)+" "+num(0)+"\033[0m \033[31m"+ansi.Truncate(l, max(w-12, 4), "…")+"\033[0m")
			under("LEFT", oldN)
			oldN++
		case strings.HasPrefix(l, `\`):
			out = append(out, "\033[90m"+strings.Repeat(" ", 12)+ansi.Truncate(l, max(w-12, 4), "…")+"\033[0m")
		default:
			out = append(out, "\033[90m"+num(oldN)+" "+num(newN)+"\033[0m "+ansi.Truncate(l, max(w-12, 4), "…"))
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
	return out, hunks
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
// wheel moves the list or scrolls the right pane under the pointer, and a
// click on a list row selects it as ↑↓ would.
func (m model) prScreenMouse(msg tea.MouseMsg) model {
	if msg.Action != tea.MouseActionPress {
		return m
	}
	sc := m.prScr
	lw := m.prListWidth()
	up := msg.Button == tea.MouseButtonWheelUp
	switch msg.Button {
	case tea.MouseButtonWheelUp, tea.MouseButtonWheelDown:
		n := map[bool]int{true: -3, false: 3}[up]
		switch {
		case msg.X < lw:
			m.moveScreen(n / 3)
		case sc.focus == focusDiff:
			m.scrollDiff(n)
		case sc.focus == focusFiles:
			sc.fileCur = min(max(sc.fileCur+n/3, 0), max(len(m.screenFiles())-1, 0))
		default:
			m.scrollPage(n)
		}
	case tea.MouseButtonLeft:
		if msg.X >= lw || msg.Y < 2 {
			return m
		}
		row := msg.Y - 2 // under the title and the rule
		if sc.filtering || sc.filter.Value() != "" {
			row -= 2
		}
		items := m.prScreenRows()
		r := sc.top
		d := 0 // display rows walked, as prListPane lays them out: two a PR
		for i, it := range items {
			if i == 0 || items[i-1].section != it.section {
				if i > 0 {
					d++
				}
				d++
			}
			if row == d-r || row == d+1-r {
				sc.sel, sc.focus = it.url, focusList
				sc.pageScroll, sc.fileCur, sc.diffScroll = 0, 0, 0
				return m
			}
			d += 2
		}
	}
	return m
}

// prScreenShortcuts is the ? popup's keys on the PR screen, for where the
// focus is.
func (m model) prScreenShortcuts() [][2]string {
	sc := m.prScr
	out := [][2]string{{"", "the PR screen"}}
	add := func(k, what string) { out = append(out, [2]string{k, what}) }
	switch {
	case sc.filtering:
		add("type", "filter the PRs by status, repo#N, owner or title")
		add(keyEnter+" "+keyEsc, "leave the filter box, keeping what's typed")
	case sc.focus == focusList:
		add("↑↓ j k", "move through your PRs; the right pane shows the selected one")
		add(keyEnter+" →", "open its page: details, description and conversation")
		add("f", "the files it changes, with additions and deletions")
		add("/", "filter the PRs (esc clears the filter, then closes the screen)")
		add("r", "ask for your PRs again")
		add(keyEsc, "back to the session list")
	case sc.focus == focusPage:
		add("↑↓ pgup/dn", "scroll the page (g top, G bottom)")
		add("^P ^N", "the previous / next PR's page")
		add("t", "show or fold resolved review threads")
		add("f", "the files it changes")
		add("r", "read its description and conversation from GitHub again")
		add(keyEsc+" ←", "back to the list")
	case sc.focus == focusFiles:
		add("↑↓ j k", "move through the files")
		add(keyEnter+" →", "the file's diff")
		add("r", "read the files from GitHub again")
		add(keyEsc+" ←", "back to the page")
	default:
		add("↑↓ pgup/dn", "scroll the diff (g top, G bottom)")
		add("n p", "the next / previous file")
		add("] [", "the next / previous hunk")
		add("r", "read the files from GitHub again")
		add(keyEsc+" ←", "back to the files")
	}
	out = append(out, [2]string{"", "the selected PR"})
	add("^X M", "merge it (auto-merge while it waits; asks before an admin merge)")
	add("^X D", "turn it to a draft, or mark it ready")
	add("^X C", "close it, or reopen it (asks first)")
	add("^X O ^O", "open it in the browser")
	add("^X S", "go to the session that owns it")
	add("^G", "close the PR screen")
	add("^C", "quit")
	return out
}
