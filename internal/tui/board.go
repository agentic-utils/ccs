package tui

import (
	"os"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// The PR screen's rows (^G, prscreen.go): every open PR of yours, whatever
// session it came from, grouped ready, needs you, waiting, draft, each row
// its title over its repo#N, status, owner and age.
//
// The rows are ccs prs's (github.BoardPRs, off the UI goroutine, each time
// the screen opens): a running ccs watch's state, else the shared fetch every ccs
// process uses (at most one GitHub pass per 10 minutes between them), so
// opening it never adds lookups of its own. Each row's record goes into
// m.prs (applyBoard) unless a newer answer is there, so drawing and the PR
// actions read one place. Session PRs keep their own 1-minute rounds
// (prCmd).

// isPRTab: tab t lists PRs, so it takes the PR actions (practions.go).
func isPRTab(t string) bool { return t == tabPRs }

// boardFetch is github.BoardPRs; stubbed in tests.
var boardFetch = github.BoardPRs

// boardMsg is ccs prs's answer for the popup.
type boardMsg struct {
	b   github.Board
	err error
}

// boardSections is the popup's headings, in order.
var boardSections = []string{"ready", "needs you", "waiting", "draft"}

// sectionSays is the short status a heading of ^G's or ^Y's list says for
// every row under it.
var sectionSays = map[string]string{"ready": "ready to merge", "draft": "draft", needsHeads[needsMerge]: "ready to merge"}

// boardSection is the heading r goes under.
func boardSection(r github.PRRow) string {
	switch {
	case r.Status == "draft":
		return "draft"
	case r.Group == "needs_you":
		return "needs you"
	case r.Group == "ready":
		return "ready"
	}
	return "waiting"
}

// boardCmd asks for the PRs, one fetch at a time.
func (m *model) boardCmd() tea.Cmd {
	if m.boardBusy {
		return nil
	}
	m.boardBusy = true
	return func() tea.Msg {
		b, err := boardFetch(time.Now())
		return boardMsg{b, err}
	}
}

// applyBoard takes ccs prs's answer: its rows, and each PR's record into
// m.prs unless the one there is newer (or from straight after an action
// here). Keep the selection while it is visible, otherwise follow the
// first remaining row.
func (m *model) applyBoard(msg boardMsg) tea.Cmd {
	m.boardBusy = false
	if m.tabs != nil {
		m.tabs.boardFailed = msg.err != nil
	}
	if msg.err != nil {
		m.boardErr = transcript.Truncate(strings.Join(strings.Fields(transcript.CleanText(msg.err.Error())), " "), 120)
		if m.boardErr == "" {
			m.boardErr = "could not load PRs"
		}
		return nil
	}
	if !msg.b.Updated.Before(m.boardAt) {
		m.boardErr = ""
		m.installBoard(msg.b, nil)
	}
	if sc := m.prScr; sc != nil && sc.want != "" {
		u := sc.want
		sc.want = ""
		if m.prListed(u) {
			return m.selectPR(u)
		}
		m.prActNote = github.PRName(u) + " isn't in this list of your open PRs"
	}
	return m.followBoard(true)
}

// boardItems is the screen's rows: ccs prs's, under boardSections' headings,
// in its order within each, or the longest open first (s, m.prOldest).
func (m model) boardItems() []linkItem {
	var out []linkItem
	repeats := m.boardRepeats()
	for _, sec := range boardSections {
		from := len(out)
		opened := map[string]time.Time{}
		for i, r := range m.board {
			if boardSection(r) == sec && !repeats[i] {
				out = append(out, linkItem{url: r.PR, section: sec})
				opened[r.PR], _ = time.Parse(time.RFC3339, r.CreatedAt)
			}
		}
		if m.prOldest {
			slices.SortStableFunc(out[from:], func(a, b linkItem) int {
				return compareOpened(opened[a.url], opened[b.url])
			})
		}
	}
	return out
}

// compareOpened puts unknown opening dates last.
func compareOpened(x, y time.Time) int {
	if x.IsZero() != y.IsZero() {
		if x.IsZero() {
			return 1
		}
		return -1
	}
	return x.Compare(y)
}

// boardRepeats is the rows of PRs listed under another address too
// (github.RepeatedPRs). They stay in m.board, so either address still finds
// its row (boardRow).
func (m model) boardRepeats() map[int]bool {
	return github.RepeatedPRs(m.board, m.prCreated)
}

// boardRow is ccs prs's row for u.
func (m model) boardRow(u string) (github.PRRow, bool) {
	i := slices.IndexFunc(m.board, func(r github.PRRow) bool { return r.PR == u })
	if i < 0 {
		return github.PRRow{}, false
	}
	return m.board[i], true
}

// sessionRuns: that session is live, as the list has it (github.Running).
func (m model) sessionRuns(id, name string) bool {
	return m.live[id] || github.RunningIn(m.treeNames)(id, name)
}

func approvalLabel(p github.PRInfo) string {
	label := p.HumanApproval
	if p.Watched != nil {
		label = p.Watched.HumanApproval
	}
	if label == "approved" || label == "approved, older commit" {
		return label
	}
	return ""
}

// boardText is everything about r in one line, its status and title in
// full: what the screen's filter matches. Its rows are boardLines.
func (m model) boardText(r github.PRRow, now time.Time) string {
	p := m.prs[r.PR]
	why := m.prWhyFor(r.PR, p)
	glyph, colour := prMark(prGroup(p))
	if p.State == "" {
		colour = "90"
		if r.Outside { // only the search's word on it: say why there's no status
			why, p.Title = r.Status, cmpOr(p.Title, r.Title)
		}
	}
	meta := r.Owner(m.sessionRuns)
	if label := approvalLabel(p); label != "" {
		meta += " · " + label
	}
	if age := transcript.FormatAgo(r.CreatedAt, now); age != "" {
		meta += " · " + age
	}
	return "\033[" + colour + "m" + glyph + "\033[39m " + github.PRName(r.PR) + " \033[" + colour + "m" + why + "\033[39m · \033[90m" + meta + "\033[39m · " + transcript.CleanText(p.Title)
}

// boardLines returns the marked title for wrapping and a detail line with
// repo#N, short status and the session that owns or opened it, with how
// long it has been open at the right edge, never cut. What the heading it is
// under (section) says already is left out.
func (m model) boardLines(r github.PRRow, section string, now time.Time, width int) (string, string) {
	p := m.prs[r.PR]
	glyph, colour := prLook(p)
	why := m.prShort(r.PR, p)
	if p.State == "" && r.Outside { // only the search's word on it: say why there's no status
		why, p.Title = r.Status, cmpOr(p.Title, r.Title)
	}
	owner := r.Owner(m.sessionRuns)
	var parts []string
	if says := sectionSays[section]; why != says {
		parts = append(parts, "\033["+colour+"m"+why+"\033[90m")
	}
	if section != needsHeads[needsStuck] || owner != "unowned" {
		parts = append(parts, owner)
	}
	if note := p.OptionalNote(); note != "" { // last, as the pane beside names them all
		parts = append(parts, note)
	}
	rest := strings.Join(parts, " · ")
	mark, name, title := "\033["+colour+"m"+glyph+"\033[39m ", github.PRName(r.PR), github.ShortTitle(p)
	// Both labels belong on the wrapping title line so neither is cut
	// off by a long owner or status.
	first := cmpOr(title, name)
	if approval := approvalLabel(p); approval != "" {
		first = approval + " · " + first
	}
	if !m.sessionScreen() && m.asides[r.PR].Set != 0 {
		first = "put aside · " + first
	}
	first = mark + first
	age := strings.TrimSuffix(transcript.FormatAgo(r.CreatedAt, now), " ago")
	if age == "" {
		return first, github.StackedPR(mark, name, title, rest, width)[1] + "\033[0m"
	}
	room := width - ansi.StringWidth(age) - 1
	second := github.StackedPR(mark, name, title, rest, room)[1]
	return first, github.PadTo(second, room) + " \033[90m" + age + "\033[0m"
}

// boardSession is the listed session that owns u: a claiming session's,
// else the one whose gh pr create opened it; "" for none in the list.
func (m model) boardSession(u string) string {
	r, ok := m.boardRow(u)
	if !ok {
		return ""
	}
	var ids []string
	for _, o := range r.OwnersDetail {
		ids = append(ids, o.Session)
	}
	if r.OpenedBy != nil {
		ids = append(ids, r.OpenedBy.Session)
	}
	for _, id := range ids {
		if id != "" && slices.ContainsFunc(m.items, func(it listItem) bool { return it.conv.SessionID == id }) {
			return id
		}
	}
	return ""
}

func (m model) boardOutdated(now time.Time) bool {
	return m.boardStale || github.PRsOutOfDate(m.boardAt, now)
}

// A tab label needs only the warning. The lists can also show recovery details.
func (m model) boardWarning(now time.Time) string {
	if m.sessionScreen() {
		// Session PR rounds refresh these statuses independently of the board.
		if m.tabs.boardFailed && m.boardErr != "" {
			return "\033[33mPR refresh failed\033[0m"
		}
		for _, r := range m.tabs.rows {
			if oldPRStatus(m.prs[r.url]) {
				return "\033[33mPRs out of date\033[0m"
			}
		}
		return ""
	}
	if m.prScr == nil || m.boardErr == "" && !m.boardOutdated(now) {
		return ""
	}
	note := "PRs out of date"
	if m.boardErr != "" {
		note = "PR refresh failed"
		if len(m.board) == 0 && m.needs == nil {
			note = "PRs unavailable"
		}
	}
	sc := m.prScr
	if m.boardBusy {
		note += " · refreshing PRs…"
	} else if !sc.pane && !sc.filtering && sc.review == nil && m.prAsk == nil && sc.jobs == nil {
		note += " · r retry"
	}
	if !m.boardAt.IsZero() {
		note += " · " + agoText(m.boardAt, now)
	}
	if m.boardErr != "" {
		note += " · " + m.boardErr
	}
	return "\033[33m" + note + "\033[0m"
}

// boardStatus is where the rows came from and as of when.
func (m model) boardStatus(width int, now time.Time) string {
	var s string
	switch {
	case m.boardBusy:
		s = "refreshing PRs…"
	case m.boardWatching:
		s = "from ccs watch · as of " + agoText(m.boardAt, now)
	default:
		s = "as of " + agoText(m.boardAt, now) + " · no ccs watch running: ccs watch keeps this current"
	}
	return "\033[90m" + ansi.Truncate(s, width, "…") + "\033[0m"
}

// agoText is how long before now t was: "just now", "5m ago", "2h ago".
func agoText(t, now time.Time) string {
	if t.IsZero() {
		return "never"
	}
	if now.Sub(t) < time.Minute {
		return "just now"
	}
	return transcript.FormatAgo(t.UTC().Format(time.RFC3339), now)
}

// The watcher replaces its file atomically. Stat on the live tick, doing
// all disk and owner lookups in the command and sending only changes.
type savedBoardMsg struct {
	prev, file os.FileInfo
	b          github.Board
	ended      map[string]github.PRInfo
}

func (m model) savedBoardCmd() tea.Cmd {
	prev := m.watchFile
	return func() tea.Msg {
		fi, err := os.Stat(github.PRWatchStatePath())
		if err != nil || (prev != nil && os.SameFile(prev, fi) && prev.ModTime().Equal(fi.ModTime()) && prev.Size() == fi.Size()) {
			return nil
		}
		b, ended, ok := github.SavedBoard()
		if !ok {
			return nil
		}
		return savedBoardMsg{prev, fi, b, ended}
	}
}

// Leave any foreground fetch and its error alone. Selecting through
// selectPR or following the detail page here would schedule GitHub work.
func (m *model) applySavedBoard(msg savedBoardMsg) {
	if msg.prev != m.watchFile {
		return
	} // another command landed first
	m.watchFile = msg.file
	if msg.b.Updated.Before(m.boardAt) {
		return
	}
	seen := map[string]bool{}
	for _, r := range msg.b.PRs {
		seen[r.PR] = true
	}
	for _, r := range m.board {
		if r.Outside && !seen[r.PR] && !msg.ended[r.PR].Final() {
			msg.b.PRs = append(msg.b.PRs, r)
		}
	}
	m.installBoard(msg.b, msg.ended)
	m.followBoard(false)
}

// followBoard keeps the right pane and the action target on the row
// the list highlights. A watcher snapshot must never schedule a fetch.
func (m *model) followBoard(fetch bool) tea.Cmd {
	sc := m.prScr
	if sc == nil || m.needs != nil {
		return nil
	}
	rows := m.prScreenRows()
	if slices.ContainsFunc(rows, func(r linkItem) bool { return r.url == sc.sel }) {
		return nil
	}
	u := ""
	if len(rows) > 0 {
		u = rows[0].url
	}
	if u == sc.sel {
		return nil
	}
	if fetch {
		return m.selectPR(u)
	}
	m.setPRRow(u)
	return nil
}

func (m *model) installBoard(b github.Board, ended map[string]github.PRInfo) {
	m.board, m.boardAt, m.boardWatching = b.PRs, b.Updated, b.Watching
	m.boardStale = b.Stale
	if m.tabs != nil {
		m.tabs.boardFailed = false
	}
	if m.prs == nil {
		m.prs = map[string]github.PRInfo{}
	}
	put := func(u string, p github.PRInfo) {
		if p.State == "" || m.staleAfterAct(u, p) || p.Older(m.prs[u]) {
			return
		}
		m.prs[u] = p
	}
	for _, r := range m.board {
		put(r.PR, r.Info)
	}
	for u, p := range ended {
		put(u, p)
	}
	m.prsGen++
}

// A filter also matches an age or a live owner. Either can change
// without a GitHub refresh. Reconcile before the next input or frame,
// and never apply the old key to the replacement row.
func (m *model) refreshFilteredBoard(msg tea.Msg) bool {
	sc := m.prScr
	if sc == nil || m.needs != nil || sc.filter.Value() == "" {
		return false
	}
	if w, ok := msg.(webKeyMsg); ok && webGaveUp(w.ctx) {
		return false
	}
	old := sc.sel
	// A large board can get many ticks and browser snapshots. The
	// common case needs just the selected row, without sorting the list.
	if old != "" && !m.sessionScreen() {
		if _, ok := m.boardRow(old); ok && m.screenMatch(screenRow{url: old}, strings.Fields(strings.ToLower(sc.filter.Value())), time.Now()) {
			return false
		}
	}
	m.followBoard(false)
	if sc.sel == old {
		return false
	}
	m.viewGen++
	if m.popupOpen() || m.prompting() {
		return false
	}
	switch key := msg.(type) {
	case tea.KeyMsg:
		if !m.chording() && (key.Type == tea.KeyCtrlC || sc.filtering && types(key)) {
			return false
		}
		m.chordOff = !m.chording() && (key.Type == tea.KeyCtrlX || key.Type == tea.KeyCtrlT)
		m.chordX, m.chordT, m.popChord = false, false, false
	case tea.MouseMsg:
	default:
		// Browser keys and clicks already check the displayed focus.
		return false
	}
	if m.prActNote == "" {
		m.prActNote, m.prActBad = "Filtered selection changed · check the highlighted PR", true
	}
	return true
}
