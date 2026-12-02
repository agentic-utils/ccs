package tui

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Lists (sessions/lists.go): each session's named lists, todos first, kept
// by ccs in lists.json. The preview's summary line shows its open todos
// (⎕N, after ⧗ and ◆), its details a Todos block (the open todos, then the
// other lists' counts), and ^O a tab for each list (hub.go) to read. A list
// is how a session tracks its own work, so ccs only shows them: sessions
// change them through ccs mcp's list tools.

// todoColour is the open todos' count and block colour, apart from the
// tasks' blue and the subagents' pink.
const todoColour = "38;5;180"

// todoGlyph marks open todos: APL's quad, a box that is one cell and not
// East Asian ambiguous. Most coding fonts lack the box shapes, so macOS
// draws them from a fallback font: ▢ (U+25A2) came from Hiragino Sans, 1.6
// cells wide, and overlapped its count in iTerm. ⎕ falls back to Menlo at
// exactly one cell.
const todoGlyph = "⎕"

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

// itemExtras is an item's assignee and link, grey, after its text.
func itemExtras(t sessions.Item) string {
	var parts []string
	if t.Assignee != "" {
		parts = append(parts, "@"+t.Assignee)
	}
	if t.Link != "" {
		parts = append(parts, hyperlink(t.Link, shortLink(t.Link)))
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
// here changes them: the session does, through ccs mcp's list tools.
type listPopup struct {
	owner sessions.ListOwner // owner.List is the list shown
	top   int                // the first of its Sorted items in view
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

// listItems is the shown list's items: open first.
func (m model) listItems() []sessions.Item {
	_, s := m.lists.Find(m.listPop.owner.Name, m.listPop.owner.ID)
	return s.List(m.listPop.owner.List).Sorted()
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

// listKey handles a key while the ^O popup shows one of the lists; popKey
// has taken ^O, ^C, Tab and ←/→ first. The keys only scroll.
func (m model) listKey(k string) (tea.Model, tea.Cmd) {
	switch k {
	case "esc":
		m.closePopup()
	case "up", "ctrl+p", "k":
		m = m.listScroll(-1)
	case "down", "ctrl+n", "j":
		m = m.listScroll(1)
	case "pgup":
		m = m.listScroll(-m.listRoom())
	case "pgdown":
		m = m.listScroll(m.listRoom())
	}
	return m, nil
}

// listRoom is how many of the shown list's items fit in its tab.
func (m model) listRoom() int {
	room := max(m.height-18, 3)
	if len(m.popupChildren(room)) > 0 {
		room = max(room/2, 3) // the rest for the children's items
	}
	return room
}

// listScroll moves the shown list's view n rows, staying within it.
func (m model) listScroll(n int) model {
	if p := m.listPop; p != nil {
		p.top = min(max(p.top+n, 0), max(len(m.listItems())-m.listRoom(), 0))
	}
	return m
}

// listChangeHint is the list tabs' last line: the lists are the session's
// own, so they change by asking it.
const listChangeHint = "message the session to change its lists"

// listTabBody is a list's tab of the ^O popup, under its tab row, width
// wide; with no lists to show (a subagent, a session with no name), why.
func (m model) listTabBody(width int) string {
	p := m.listPop
	if p == nil {
		return "\033[90m" + ansi.Truncate(m.listsWhy, width, "…") + "\033[0m\n\n" + m.popHints()
	}
	items := m.listItems()
	open := 0
	for _, t := range items {
		if t.Open() {
			open++
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\033[90m%d open · %d done\033[0m\n\n", open, len(items)-open)
	room := m.listRoom()
	top := max(min(p.top, len(items)-room), 0)
	if len(items) == 0 {
		b.WriteString("\033[90mnothing on it yet\033[0m\n")
	}
	for i := top; i < min(top+room, len(items)); i++ {
		t := items[i]
		box := "[ ]"
		text := t.Text
		if !t.Open() {
			box, text = "[x]", "\033[90m"+text+"\033[0m"
		}
		row := fmt.Sprintf("  %s #%d %s%s", box, t.ID, text, itemExtras(t))
		b.WriteString(ansi.Truncate(row, width, "…") + "\033[0m\n")
	}
	if len(items) > room {
		fmt.Fprintf(&b, "\033[90m  %d-%d of %d\033[0m\n", top+1, min(top+room, len(items)), len(items))
	}
	if below := m.popupChildren(room); len(below) > 0 {
		b.WriteString("\n")
		for _, l := range below {
			b.WriteString(ansi.Truncate(l, width, "…") + "\033[0m\n")
		}
	}
	b.WriteString("\n\033[90m" + ansi.Truncate(listChangeHint, width, "…") + "\033[0m\n\n")
	var pairs []string
	if len(items) > room {
		pairs = append(pairs, "↑↓", "scroll")
	}
	b.WriteString(m.popHints(pairs...))
	return b.String()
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

// todoCell is the summary line's todo count: ⎕N its own open todos,
// then +M those open below it, "" when neither has any.
func (m model) todoCell(conv transcript.Conversation, coloured bool) string {
	own, below := m.todoOpenCount(conv), m.treeTodoCount(conv)
	if own == 0 && below == 0 {
		return ""
	}
	s := todoGlyph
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

// childrenBlock is the "from children" lines for groups: a heading counting
// them, then each session (running or closed, and where it sits) with its
// open items, at most limit item lines, then a line saying what's left.
func (m model) childrenBlock(groups []sessions.TreeList, limit int) []string {
	if len(groups) == 0 {
		return nil
	}
	total, names := 0, map[string]bool{}
	for _, g := range groups {
		total += len(g.Items)
		names[g.Name] = true
	}
	running := m.runningNames()
	lines := []string{fmt.Sprintf("\033[90mfrom children · %d open on %s\033[0m", total, plural(len(names), "session"))}
	shown, cut, cutNames := 0, 0, map[string]bool{}
	for _, g := range groups {
		if shown >= limit {
			cut += len(g.Items)
			cutNames[g.Name] = true
			continue
		}
		state := "closed"
		if running[g.Name] {
			state = "running"
		}
		where := ""
		if g.Depth > 1 {
			where = ", under " + g.Parent
		}
		lines = append(lines, fmt.Sprintf("  %s \033[90m· %s%s\033[0m", g.Name, state, where))
		for i, t := range g.Items {
			if shown >= limit {
				cut += len(g.Items) - i
				cutNames[g.Name] = true
				break
			}
			shown++
			lines = append(lines, fmt.Sprintf("    \033[%sm%s\033[0m #%d %s", todoColour, todoGlyph, t.ID, t.Text)+itemExtras(t))
		}
	}
	if cut > 0 {
		lines = append(lines, fmt.Sprintf("\033[90m  +%d more on %s\033[0m", cut, plural(len(cutNames), "session")))
	}
	return lines
}

// popupChildren is a list tab's "from children" section: the open items on the
// shown list of every session below the popup's, at most about half of
// room.
func (m model) popupChildren(room int) []string {
	p := m.listPop
	groups := m.lists.TreeOpen(m.launchRecs, p.owner.Name, p.owner.ID, p.owner.List)
	return m.childrenBlock(groups, max(room/2, 3))
}
