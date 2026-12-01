package tui

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Lists (sessions/lists.go): each session's named lists, todos first, kept
// by ccs in lists.json. The preview's summary line shows its open todos
// (⎕N, after ⧗ and ◆), its details a Todos block (the open todos, then the
// other lists' counts), and ^X T a popup to add, tick, edit and drop items on any of
// them. The person at the keyboard may change any session's lists;
// sessions change them through ccs mcp's list tools.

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

// todoLines is the preview header's Todos block, width wide: the open todos
// (at most MaxTaskLines), then one line counting the rest, the other lists'
// open items, and naming ^X T; then, for a session with others below it,
// their open todos grouped by session (childrenBlock).
func (m model) todoLines(conv transcript.Conversation, width int) []string {
	s := m.sessionLists(conv)
	below := m.childrenBlock(m.treeLists(conv, sessions.DefaultList), transcript.MaxTaskLines)
	if (s == nil || len(s.Lists) == 0) && len(below) == 0 {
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
	rest = append(rest, "^X T all")
	lines = append(lines, "\033[90m"+strings.Join(rest, " · ")+"\033[0m")
	lines = append(lines, below...)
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

// What the popup's box is for.
const (
	boxAdding  = -1 // a new item on the list shown
	boxNaming  = -2 // a new list's name
	boxClosed  = 0  // no box; an item's id: editing that item
	newListMsg = "a new list: a short lower-case name, such as ideas or risks"
)

// listPopup is ^X T's popup: one session's lists, one at a time, with a box
// for adding or editing an item or naming a new list.
type listPopup struct {
	owner   sessions.ListOwner // owner.List is the list shown
	cursor  int                // over its Sorted items
	box     textinput.Model
	editing int // boxClosed, boxAdding, boxNaming, or an item's id
	drop    int // an item's id waiting for y to drop it
	err     string
}

// openLists opens ^X T's popup on conv's todos.
func (m *model) openLists(conv transcript.Conversation) {
	o := listOwner(conv)
	if o.Name == "" {
		m.note("lists are kept by session name: name it first (^X E, or /rename in its tab)")
		return
	}
	stats.Record("tui.lists", stats.Key)
	m.reloadLists()
	box := textinput.New()
	box.Prompt = "› "
	box.CharLimit = 2600 // the text, a link and an assignee; the store refuses more
	o.List = sessions.DefaultList
	m.listPop = &listPopup{owner: o, box: box}
	if _, s := m.lists.Find(o.Name, o.ID); len(s.Names()) == 0 {
		m.listStartBox(boxAdding, "")
	}
}

// listNames is the lists the popup steps through: the session's, todos
// first, and the one shown even while it has nothing on it yet.
func (m model) listNames() []string {
	_, s := m.lists.Find(m.listPop.owner.Name, m.listPop.owner.ID)
	names := s.Names()
	if k := m.listPop.owner.List; !slices.Contains(names, k) {
		names = append(names, k)
		if k == sessions.DefaultList {
			names = append([]string{k}, names[:len(names)-1]...)
		}
	}
	return names
}

// listItems is the shown list's items: open first.
func (m model) listItems() []sessions.Item {
	_, s := m.lists.Find(m.listPop.owner.Name, m.listPop.owner.ID)
	return s.List(m.listPop.owner.List).Sorted()
}

func (m *model) listStartBox(editing int, text string) {
	m.listPop.editing, m.listPop.err = editing, ""
	m.listPop.box.SetValue(text)
	m.listPop.box.CursorEnd()
	m.listPop.box.Focus()
}

// itemBoxText is an item as the box shows it for editing: its text, then
// its link and @assignee, which parseItemBox reads back.
func itemBoxText(t sessions.Item) string {
	s := t.Text
	if t.Link != "" {
		s += " " + t.Link
	}
	if t.Assignee != "" {
		s += " @" + t.Assignee
	}
	return s
}

// parseItemBox splits what was typed into the item's text, a link (a last
// word that is an http(s) address) and an assignee (a last word @name), in
// either order at the end.
func parseItemBox(s string) (text, link, assignee string) {
	words := strings.Fields(s)
	for range 2 {
		if len(words) < 2 {
			break
		}
		w := words[len(words)-1]
		switch {
		case link == "" && (strings.HasPrefix(w, "https://") || strings.HasPrefix(w, "http://")):
			link = w
		case assignee == "" && len(w) > 1 && strings.HasPrefix(w, "@") && state.SessionName.MatchString(w[1:]):
			assignee = w[1:]
		default:
			return strings.Join(words, " "), link, assignee
		}
		words = words[:len(words)-1]
	}
	return strings.Join(words, " "), link, assignee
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

// listKey handles a key while ^X T's popup is open.
func (m model) listKey(k string, msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	p := m.listPop
	user := sessions.ListActor{User: true}
	now := time.Now()
	done := func(err error) {
		if err != nil {
			p.err = err.Error()
			return
		}
		p.err = ""
		m.listsLoaded = false
		m.reloadLists()
	}
	if k == "ctrl+c" {
		m.quitting = true
		return m, tea.Quit
	}
	if p.editing != boxClosed {
		switch k {
		case "esc":
			p.editing, p.err = boxClosed, ""
			p.box.Blur()
		case "enter":
			if p.editing == boxNaming {
				name := strings.ToLower(strings.TrimSpace(p.box.Value()))
				if !sessions.ListName.MatchString(name) {
					p.err = "name a list in lower-case letters, digits and '-' (at most 32), such as ideas"
					return m, nil
				}
				stats.Record("tui.list_new", stats.Key)
				p.owner.List, p.cursor = name, 0
				m.listStartBox(boxAdding, "") // made by its first item
				return m, nil
			}
			text, link, assignee := parseItemBox(p.box.Value())
			var err error
			if p.editing == boxAdding {
				stats.Record("tui.list_add", stats.Key)
				_, err = sessions.AddItem(user, p.owner, text, link, assignee, now)
			} else {
				stats.Record("tui.list_edit", stats.Key)
				_, err = sessions.EditItem(user, p.owner, p.editing, sessions.ItemChange{Text: &text, Link: &link, Assignee: &assignee})
			}
			done(err)
			if err == nil {
				adding := p.editing == boxAdding
				p.editing = boxClosed
				p.box.Blur()
				if adding {
					m.listStartBox(boxAdding, "") // another, until esc
				}
			}
		default:
			var cmd tea.Cmd
			p.box, cmd = editKey(p.box, msg)
			return m, cmd
		}
		return m, nil
	}
	items := m.listItems()
	p.cursor = max(min(p.cursor, len(items)-1), 0)
	if p.drop != 0 {
		if k == "y" {
			stats.Record("tui.list_drop", stats.Key)
			_, err := sessions.DropItem(user, p.owner, p.drop)
			done(err)
		}
		p.drop = 0
		return m, nil
	}
	sel := func() (sessions.Item, bool) {
		if len(items) == 0 {
			return sessions.Item{}, false
		}
		return items[p.cursor], true
	}
	switch k {
	case "esc", "^x t":
		m.listPop = nil
	case "up", "ctrl+p", "k":
		p.cursor = max(p.cursor-1, 0)
	case "down", "ctrl+n", "j":
		p.cursor = min(p.cursor+1, max(len(items)-1, 0))
	case "left", "right":
		names := m.listNames()
		i := slices.Index(names, p.owner.List)
		step := 1
		if k == "left" {
			step = len(names) - 1
		}
		p.owner.List, p.cursor, p.err = names[(i+step)%len(names)], 0, ""
	case " ", "enter":
		if t, ok := sel(); ok {
			stats.Record("tui.list_done", stats.Key)
			_, err := sessions.TickItem(user, p.owner, t.ID, !t.Open(), now)
			done(err)
		}
	case "a":
		m.listStartBox(boxAdding, "")
	case "n":
		m.listStartBox(boxNaming, "")
	case "e":
		if t, ok := sel(); ok {
			m.listStartBox(t.ID, itemBoxText(t))
		}
	case "d":
		if t, ok := sel(); ok {
			p.drop = t.ID
		}
	}
	return m, nil
}

// listPopupView draws ^X T's popup.
func (m model) listPopupView() string {
	p := m.listPop
	width := max(min(m.width-12, 100), 30)
	items := m.listItems()
	open := 0
	for _, t := range items {
		if t.Open() {
			open++
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\033[1m%s's lists\033[0m\n", p.owner.Name)
	_, s := m.lists.Find(p.owner.Name, p.owner.ID)
	var tabs []string
	for _, k := range m.listNames() {
		tab := fmt.Sprintf("%s %d", k, s.List(k).OpenCount())
		if k == p.owner.List {
			tab = "\033[1;4m" + tab + "\033[0m"
		} else {
			tab = "\033[90m" + tab + "\033[0m"
		}
		tabs = append(tabs, tab)
	}
	b.WriteString(ansi.Truncate(strings.Join(tabs, "  "), width, "…") + "\033[0m\n")
	fmt.Fprintf(&b, "\033[90m%d open · %d done\033[0m\n\n", open, len(items)-open)
	room := max(m.height-18, 3)
	if len(m.popupChildren(room)) > 0 {
		room = max(room/2, 3) // the rest for the children's items
	}
	top := max(min(p.cursor-room/2, len(items)-room), 0)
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
		row := fmt.Sprintf("%s #%d %s%s", box, t.ID, text, itemExtras(t))
		if i == p.cursor && p.editing == boxClosed {
			row = "\033[1m› \033[0m" + row
		} else {
			row = "  " + row
		}
		b.WriteString(ansi.Truncate(row, width, "…") + "\033[0m\n")
	}
	if len(items) > room {
		fmt.Fprintf(&b, "\033[90m  %d of %d\033[0m\n", p.cursor+1, len(items))
	}
	if below := m.popupChildren(room); len(below) > 0 {
		b.WriteString("\n")
		for _, l := range below {
			b.WriteString(ansi.Truncate(l, width, "…") + "\033[0m\n")
		}
	}
	b.WriteString("\n")
	switch {
	case p.editing != boxClosed:
		what := fmt.Sprintf("new item on %s: text, then a link or @session if any", p.owner.List)
		switch {
		case p.editing == boxNaming:
			what = newListMsg
		case p.editing > 0:
			what = fmt.Sprintf("edit #%d: text, then a link or @session if any", p.editing)
		}
		in := p.box
		in.Width = width - 4
		fmt.Fprintf(&b, "\033[90m%s\033[0m\n%s\n", what, in.View())
	case p.drop != 0:
		fmt.Fprintf(&b, "\033[1;31mdrop #%d for good? y/n\033[0m\n", p.drop)
	}
	if p.err != "" {
		b.WriteString("\033[31m" + ansi.Truncate(transcript.CleanText(p.err), width, "…") + "\033[0m\n")
	}
	b.WriteString("\n\033[90m")
	if p.editing != boxClosed {
		b.WriteString(hints(keyEnter, "save", keyEsc, "back"))
	} else {
		pairs := []string{"↑↓", "move"}
		if len(m.listNames()) > 1 {
			pairs = append(pairs, "←/→", "list")
		}
		if len(items) > 0 {
			pairs = append(pairs, "space", "tick", "e", "edit", "d", "drop")
		}
		pairs = append(pairs, "a", "add", "n", "new list", keyEsc, "close")
		b.WriteString(hints(pairs...))
	}
	b.WriteString("\033[0m")
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("180")).
		Padding(1, 3).
		Render(b.String())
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

// treeLists is the open items on list kind of every session below conv,
// grouped by session.
func (m model) treeLists(conv transcript.Conversation, kind string) []sessions.TreeList {
	o := listOwner(conv)
	if o.Name == "" || conv.Kind == transcript.KindSubagent {
		return nil
	}
	return m.lists.TreeOpen(m.launchRecs, o.Name, o.ID, kind)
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

// popupChildren is ^X T's "from children" section: the open items on the
// shown list of every session below the popup's, at most about half of
// room, to read; each is changed in that session's own ^X T.
func (m model) popupChildren(room int) []string {
	p := m.listPop
	groups := m.lists.TreeOpen(m.launchRecs, p.owner.Name, p.owner.ID, p.owner.List)
	return m.childrenBlock(groups, max(room/2, 3))
}
