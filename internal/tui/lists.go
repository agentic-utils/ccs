package tui

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Lists (sessions/lists.go): each session's named lists, todos first, kept
// by ccs in lists.json. The preview's summary line shows its open todos
// (☐ N, after ⧗ and ◆; a running session's list row shows its own, keptOpenCell,
// since they keep it from closing), its details a Todos block (the open todos, then the
// other lists' counts), and ^O a tab for each list (hub.go) to read. A list
// is how a session tracks its own work, so ccs only shows them: sessions
// change them through ccs mcp's list tools.

// todoColour is the open todos' count and block colour, apart from the
// tasks' blue and the subagents' pink.
const todoColour = "38;5;180"

// todoGlyph marks open todos, as the ^O list tabs do (sessions.OpenBox: see
// there why a space always follows it, todoCell's count included).
const todoGlyph = sessions.OpenBox

// reloadLists rereads lists.json when it changed, from each live tick, so a
// list tool call from any session shows up.
func (m *model) reloadLists() {
	info, err := os.Stat(sessions.ListsPath())
	mod := time.Time{}
	if err == nil {
		mod = info.ModTime()
	} else if info, err := os.Stat(sessions.LegacyTodosPath()); err == nil {
		mod = info.ModTime() // read in its place until lists.json exists
	}
	if mod.Equal(m.listsMod) && m.listsLoaded {
		return
	}
	m.listsMod, m.listsLoaded = mod, true
	m.lists = sessions.LoadLists()
	m.recountTree()
}

// listOwner is the name and id conv's lists are kept under; the name is ""
// for a session with no name of its own, which can't have any.
func listOwner(conv transcript.Conversation) sessions.ListOwner {
	o := sessions.ListOwner{ID: conv.SessionID}
	if conv.IsCustomTitle && state.SessionName.MatchString(conv.Title) {
		o.Name = conv.Title
	}
	return o
}

// sessionLists is conv's lists, nil if it has none.
func (m model) sessionLists(conv transcript.Conversation) *sessions.SessionLists {
	if conv.Kind == transcript.KindSubagent {
		return nil
	}
	o := listOwner(conv)
	_, s := m.lists.Find(o.Name, o.ID)
	return s
}

// todoOpenCount is how many of conv's todos are open.
func (m model) todoOpenCount(conv transcript.Conversation) int {
	return m.sessionLists(conv).List(sessions.DefaultList).OpenCount()
}

// todoLines is the preview header's Todos block, width wide: the session's
// own open todos (at most MaxTaskLines), then one line counting the rest,
// the other lists' open items and the todos open below it (treeTodoCount),
// and naming ^O, which lists the children's items.
func (m model) todoLines(conv transcript.Conversation, width int) []string {
	s := m.sessionLists(conv)
	below := m.treeTodoCount(conv)
	if (s == nil || len(s.Lists) == 0) && below == 0 {
		return nil
	}
	todos := s.List(sessions.DefaultList)
	open := todos.OpenCount()
	var lines []string
	shown := 0
	for _, t := range todos.Sorted() {
		if !t.Open() || shown == transcript.MaxTaskLines {
			break
		}
		shown++
		lines = append(lines, fmt.Sprintf("\033[%sm%s\033[0m %s", todoColour, todoGlyph, t.Text)+itemExtras(t))
	}
	var rest []string
	if more := open - shown; more > 0 {
		rest = append(rest, fmt.Sprintf("+%d more open", more))
	}
	if _, blocked := todos.OpenSplit(time.Now()); blocked > 0 {
		rest = append(rest, fmt.Sprintf("%d blocked", blocked))
	}
	if done := len(todos.Sorted()) - open; done > 0 {
		rest = append(rest, fmt.Sprintf("%d done", done))
	}
	for _, k := range s.Names() {
		if k != sessions.DefaultList {
			rest = append(rest, fmt.Sprintf("%s %d", k, s.List(k).OpenCount()))
		}
	}
	if below > 0 {
		rest = append(rest, fmt.Sprintf("%d open on children", below))
	}
	rest = append(rest, "^O all")
	lines = append(lines, "\033[90m"+strings.Join(rest, " · ")+"\033[0m")
	for i, l := range lines {
		lead := "         "
		if i == 0 {
			lead = "\033[1;33mTodos:\033[0m   "
		}
		lines[i] = ansi.Truncate(lead+l, max(width, 20), "…") + "\033[0m"
	}
	return lines
}

// itemExtras is an item's assignee, link and, while open, what blocks it,
// grey, after its text.
func itemExtras(t sessions.Item) string {
	var parts []string
	if t.Assignee != "" {
		parts = append(parts, "@"+t.Assignee)
	}
	if t.Link != "" {
		parts = append(parts, hyperlink(t.Link, shortLink(t.Link)))
	}
	if b := t.BlockedText(time.Now()); b != "" {
		parts = append(parts, b)
	}
	if len(parts) == 0 {
		return ""
	}
	return " \033[90m· " + strings.Join(parts, " · ") + "\033[0m"
}

// shortLink is an address without its scheme, cut to fit a row.
func shortLink(u string) string {
	u = strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	return ansi.Truncate(u, 48, "…")
}

// listPopup is the ^O popup's lists (hub.go): one session's, one tab a
// list, to read. Lists are how a session keeps its own work, so nothing
// here changes them: the session does, through ccs mcp's list tools. A list
// tab is drawn as the link tabs are (filter box, cursor, n/N beside the
// tabs), from listTabRows.
type listPopup struct {
	owner sessions.ListOwner // owner.List is the list shown
}

// newListPopup is o's lists for the ^O popup, on its todos.
func newListPopup(o sessions.ListOwner) *listPopup {
	o.List = sessions.DefaultList
	return &listPopup{owner: o}
}

// listNames is the lists the popup steps through: the session's, todos
// first, and todos even while it has nothing on it, so the popup always
// has a tab.
func (m model) listNames() []string {
	_, s := m.lists.Find(m.listPop.owner.Name, m.listPop.owner.ID)
	names := s.Names()
	if !slices.Contains(names, sessions.DefaultList) {
		names = append([]string{sessions.DefaultList}, names...)
	}
	return names
}

// flushListNotices tells sessions of list changes gone quiet: the live
// tick's backstop for the helper a change starts (sessions.NoteListChanged).
// Stubbed in tests.
var flushListNotices = func() { mcp.FlushListNotices(time.Now()) }

// listNoticeCmd runs flushListNotices off the UI goroutine.
func listNoticeCmd() tea.Msg {
	flushListNotices()
	return nil
}

// listChangeHint is the list tabs' last line: the lists are the session's
// own, so they change by asking it.
const listChangeHint = "message the session to change its lists"

// childrenSection is the heading over a list tab's items from the sessions
// below: how many open items on how many sessions, counted from the same
// groups the rows are drawn from, running and closed alike.
func childrenSection(groups []sessions.TreeList) string {
	total, names := 0, map[string]bool{}
	for _, g := range groups {
		total += len(g.Items)
		names[g.Name] = true
	}
	return fmt.Sprintf("from children · %d open on %s", total, plural(len(names), "session"))
}

// listTabRows is list name's rows for the popup's tab: the session's own items,
// open first, then the open items on that list of every session below it
// (sessions.TreeOpen: running or closed, since an item left open on a closed
// session is still open), each led by its session's name, under a
// childrenSection heading. An item's link is its row's address; the lists
// are read only, so Enter does nothing with it.
func (m model) listTabRows(name string) []linkItem {
	p := m.listPop
	if p == nil {
		return nil
	}
	_, s := m.lists.Find(p.owner.Name, p.owner.ID)
	var out []linkItem
	for _, t := range s.List(name).Sorted() {
		box, text := t.Box(), t.Text
		if !t.Open() {
			text = "\033[90m" + text + "\033[0m"
		}
		out = append(out, linkItem{url: t.Link, text: fmt.Sprintf("%s #%d %s", box, t.ID, text) + itemExtras(t)})
	}
	groups := m.lists.TreeOpen(m.launchRecs, p.owner.Name, p.owner.ID, name)
	if len(groups) == 0 {
		return out
	}
	sec := childrenSection(groups)
	running := m.runningNames()
	for _, g := range groups {
		who := g.Name
		if !running[g.Name] {
			who += " (closed)"
		}
		for _, t := range g.Items {
			text := fmt.Sprintf("\033[90m%s ·\033[39m %s #%d %s", who, sessions.OpenBox, t.ID, t.Text) + itemExtras(t)
			out = append(out, linkItem{url: t.Link, text: text, from: g.Name, section: sec})
		}
	}
	return out
}

// listTabCount is list name's tab count: the session's own open items and
// those open below it, as listTabRows lists them.
func (m model) listTabCount(name string) int {
	p := m.listPop
	if p == nil {
		return 0
	}
	_, s := m.lists.Find(p.owner.Name, p.owner.ID)
	n := s.List(name).OpenCount()
	for _, g := range m.lists.TreeOpen(m.launchRecs, p.owner.Name, p.owner.ID, name) {
		n += len(g.Items)
	}
	return n
}

// recountTree works out treeTodos again, from the lists and the launch
// records as last read: for each session with others below it, how many
// todos they have open. The summary line reads it every frame, so it's
// kept, not walked per frame.
func (m *model) recountTree() {
	counts := map[string]int{}
	for _, r := range m.launchRecs.Parents {
		p := r.Parent
		if p == "" {
			continue
		}
		if _, done := counts[p]; done {
			continue
		}
		n := 0
		for _, g := range m.lists.TreeOpen(m.launchRecs, p, m.launchRecs.Parents[p].ChildID, sessions.DefaultList) {
			n += len(g.Items)
		}
		counts[p] = n
	}
	m.treeTodos = counts
}

// treeTodoCount is how many todos are open below conv (its children,
// theirs...).
func (m model) treeTodoCount(conv transcript.Conversation) int {
	if conv.Kind == transcript.KindSubagent {
		return 0
	}
	if o := listOwner(conv); o.Name != "" {
		return m.treeTodos[o.Name]
	}
	return 0
}

// todoCell is the summary line's todo count: ☐ N its own open todos,
// then +M those open below it, "" when neither has any. The space keeps the
// box's ink, which ends past its cell, off the count.
func (m model) todoCell(conv transcript.Conversation, coloured bool) string {
	own, below := m.todoOpenCount(conv), m.treeTodoCount(conv)
	if own == 0 && below == 0 {
		return ""
	}
	s := todoGlyph + " "
	if own > 0 {
		s += fmt.Sprint(own)
	}
	if below > 0 {
		s += fmt.Sprintf("+%d", below)
	}
	if coloured {
		return "\033[" + todoColour + "m" + s + "\033[0m"
	}
	return s
}

// keptOpenCell is the list's mark for a running session that its own open
// todos keep running: "☐ N", beside the PR counts on the same row. Any close
// of it (^X K, close_session, the idle reaper) is refused while its own
// todos are open, until the user says what to do with them
// (sessions.OpenTodosError); todos open on its children don't hold it, so
// they aren't counted here (the preview's +M is for those). "" for a session
// not running, or with none open. Plain for the selected row, else coloured.
func (m model) keptOpenCell(conv transcript.Conversation, coloured bool) string {
	if !m.live[conv.SessionID] {
		return ""
	}
	n := m.todoOpenCount(conv)
	if n == 0 {
		return ""
	}
	s := todoGlyph + " " + fmt.Sprint(n)
	if coloured {
		return "\033[" + todoColour + "m" + s + "\033[0m"
	}
	return s
}

// statusCell is the list row's right-hand cell: keptOpenCell, then the PR
// counts, a space between, unpadded; "" when neither has anything. Merged
// PRs are counted only with merged (the table's column): nothing to act on,
// so the sidebar's grey row leaves them to the preview and ^O.
func (m model) statusCell(conv transcript.Conversation, coloured, merged bool) string {
	todo := m.keptOpenCell(conv, coloured)
	n := m.prCounts(conv)
	if !merged {
		n[github.PRMerged] = 0
	}
	prs := prCountText(n, coloured)
	if todo == "" || prs == "" {
		return todo + prs
	}
	return todo + " " + prs
}

// runningNames is the names of the sessions the last live tick saw running.
func (m model) runningNames() map[string]bool {
	out := map[string]bool{}
	for _, s := range m.lastScan {
		if s.Stat.Name != "" {
			out[s.Stat.Name] = true
		}
	}
	return out
}
