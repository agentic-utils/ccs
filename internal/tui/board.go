package tui

import (
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// The all-PRs popup (^G, one press): every open PR of yours, whatever
// session it came from, grouped ready, needs you, waiting, draft, each row
// its status, repo#N, owner, age and title. It is the ^O popup (hub.go)
// with one tab, tabAllPRs, so it filters, moves and takes the PR actions
// (^X M/D/A/C) as ^O's PRs tab does. Enter selects the session that owns
// the PR (its claim, else the session that opened it) and closes the
// popup; with no owner in the list it opens the PR in the browser. ^O
// always opens the highlighted PR; ^G or Esc closes.
//
// The rows are ccs prs's (github.BoardPRs, off the UI goroutine, each time
// it opens): a running ccs watch's state, else the shared fetch every ccs
// process uses (at most one GitHub pass per 10 minutes between them), so
// opening it never adds lookups of its own. Each row's record goes into
// m.prs (applyBoard) unless a newer answer is there, so drawing and the PR
// actions read one place. Session PRs keep their own 1-minute rounds
// (prCmd).

// tabAllPRs is the all-PRs popup's one tab.
const tabAllPRs = "all"

// isPRTab: tab t lists PRs, so it takes the PR actions (practions.go).
func isPRTab(t string) bool { return t == tabPRs || t == tabAllPRs }

// boardFetch is github.BoardPRs; stubbed in tests.
var boardFetch = github.BoardPRs

// boardMsg is ccs prs's answer for the popup.
type boardMsg struct {
	b   github.Board
	err error
}

// boardSections is the popup's headings, in order.
var boardSections = []string{"ready", "needs you", "waiting", "draft"}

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

// openBoard opens the all-PRs popup on what it last had and asks for it
// afresh. The tab ^O opens on next is kept.
func (m *model) openBoard() tea.Cmd {
	if m.linksOpen {
		m.closePopup()
	}
	last := m.popLast
	m.linkTabs = map[string]*linkTab{tabAllPRs: {items: m.boardItems()}}
	m.listPop, m.listsWhy = nil, ""
	m.linksOpen, m.boardOpen, m.linksTab = true, true, ""
	m.switchTab(tabAllPRs)
	m.popLast = last
	return m.boardCmd()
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
// here). An open popup's rows follow, the cursor kept on its PR.
func (m *model) applyBoard(msg boardMsg) {
	m.boardBusy = false
	if msg.err != nil {
		m.boardErr = transcript.Truncate(strings.TrimSpace(msg.err.Error()), 120)
		return
	}
	m.boardErr = ""
	m.board, m.boardAt, m.boardWatching = msg.b.PRs, msg.b.Updated, msg.b.Watching
	if m.prs == nil {
		m.prs = map[string]github.PRInfo{}
	}
	for _, r := range m.board {
		p := r.Info
		if p.State == "" || m.staleAfterAct(r.PR, p) {
			continue
		}
		if have, ok := m.prs[r.PR]; ok && p.Older(have) {
			continue
		}
		m.prs[r.PR] = p
	}
	m.prsGen++
	if !m.boardOpen || m.linkTabs[tabAllPRs] == nil {
		return
	}
	at := m.prRow()
	items := m.boardItems()
	m.linkTabs[tabAllPRs].items, m.links = items, items
	if i := slices.IndexFunc(m.linksShown(), func(l linkItem) bool { return l.url == at }); i >= 0 {
		m.linksCursor = i
	} else {
		m.linksCursor = min(m.linksCursor, max(len(m.linksShown())-1, 0))
	}
	m.linksTop = m.linksView().start
}

// boardItems is the popup's rows: ccs prs's, under boardSections' headings,
// in its order within each.
func (m model) boardItems() []linkItem {
	var out []linkItem
	for _, sec := range boardSections {
		for _, r := range m.board {
			if boardSection(r) == sec {
				out = append(out, linkItem{url: r.PR, section: sec})
			}
		}
	}
	return out
}

// boardRow is ccs prs's row for u.
func (m model) boardRow(u string) (github.PRRow, bool) {
	i := slices.IndexFunc(m.board, func(r github.PRRow) bool { return r.PR == u })
	if i < 0 {
		return github.PRRow{}, false
	}
	return m.board[i], true
}

// boardOwner is who owns r as its row says it: the sessions claiming it,
// else the one that opened it, else "unowned".
func boardOwner(r github.PRRow) string {
	switch {
	case len(r.Owners) > 0:
		return strings.Join(r.Owners, ", ")
	case r.OpenedBy != nil && r.OpenedBy.Name != "":
		return "opened by " + r.OpenedBy.Name
	}
	return "unowned"
}

// boardText is how r reads in the popup: its status from m.prs as it is
// now, then repo#N, owner, age and title.
func (m model) boardText(r github.PRRow, now time.Time) string {
	p := m.prs[r.PR]
	why := m.prWhy(p)
	glyph, colour := prMark(prGroup(p))
	if p.State == "" {
		colour = "90"
	}
	meta := transcript.CleanText(boardOwner(r))
	if age := transcript.FormatAgo(r.CreatedAt, now); age != "" {
		meta += " · " + age
	}
	return "\033[" + colour + "m" + glyph + "\033[39m " + github.PRName(r.PR) + " \033[" + colour + "m" + why + "\033[39m · \033[90m" + meta + "\033[39m · " + transcript.CleanText(p.Title)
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

// boardPick is Enter (or a click) on the PR u: its owning session selected
// and the popup closed, or, with no owner in the list, u to open in the
// browser, the popup kept open.
func (m model) boardPick(u string, via stats.Via) (model, string) {
	if id := m.boardSession(u); id != "" {
		stats.Record("tui.all_prs_owner", via)
		m.closePopup()
		m.selectSession(id)
		return m, ""
	}
	stats.Record("tui.link_open", via)
	return m, u
}

// boardKey takes the all-PRs popup's own keys before ^O's: ^G closes it, ^O
// opens the highlighted PR, Enter goes to its owner. handled is false for
// the rest, which ^O's popup handles alike.
func (m model) boardKey(k string) (model, tea.Cmd, bool) {
	if !m.boardOpen || m.prAsk != nil || m.popChord {
		return m, nil, false
	}
	switch k {
	case "ctrl+g":
		m.closePopup()
		return m, nil, true
	case "ctrl+o":
		if u := m.prRow(); u != "" {
			stats.Record("tui.link_open", stats.Key)
			return m, openLinkCmd(u), true
		}
		return m, nil, true
	case "enter":
		u := m.prRow()
		if u == "" {
			return m, nil, true
		}
		m, open := m.boardPick(u, stats.Key)
		if open != "" {
			return m, openLinkCmd(open), true
		}
		return m, nil, true
	}
	return m, nil, false
}

// boardStatus is the popup's line over its hint row: where the rows came
// from and as of when, or why there are none.
func (m model) boardStatus(width int, now time.Time) string {
	var s string
	switch {
	case m.boardErr != "" && len(m.board) == 0:
		return "\033[31m" + ansi.Truncate(m.boardErr, width, "…") + "\033[0m"
	case m.boardBusy && m.boardAt.IsZero():
		s = "asking for your PRs…"
	case m.boardWatching:
		s = "from ccs watch · as of " + agoText(m.boardAt, now)
	default:
		s = "as of " + agoText(m.boardAt, now) + " · no ccs watch running: ccs watch keeps this current"
	}
	if m.boardErr != "" {
		s += " · last try failed: " + m.boardErr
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
