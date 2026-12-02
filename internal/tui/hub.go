package tui

import (
	"fmt"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// The ^O popup: everything the selected session has to open or keep, a tab
// each, in popTabs' order: its PRs (then its children's, each row starting
// with the child's name), its lists (todos always, so one can be added, then
// ideas and any other it has), the links drawn in the preview that no other
// tab lists, and its artifacts. A tab with nothing in it is left out, but
// todos. Tab / Shift+Tab switch tabs, as do ←/→ on a list or while a link
// tab's filter is empty, and a click on a tab. Each link tab (PRs, links,
// artifacts) keeps its own filter and cursor while the popup is open; a list
// tab has listKey's keys. It opens on the tab last used (popLast), PRs the
// first time, else the first tab with something in it, else todos.
// m.linksOpen says it is open.

// The link tabs' names; a list's tab is tabListPrefix and its name.
const (
	tabPRs        = "prs"
	tabLinks      = "links"
	tabArtifacts  = "artifacts"
	tabListPrefix = "list:"
)

// linkTab is one link tab's rows, taken when the popup opens, and its
// filter, cursor and view while another tab is shown.
type linkTab struct {
	items       []linkItem
	filter      string
	cursor, top int
}

func isListTab(t string) bool { return strings.HasPrefix(t, tabListPrefix) }

// openPopup opens ^O on the selected session.
func (m *model) openPopup() {
	conv := m.filtered[m.cursor].conv
	prs := m.prLinks(conv)
	arts := artifactLinks(conv)
	var links []linkItem
	for _, l := range m.visibleLinks() {
		same := func(p linkItem) bool { return p.url == l.url }
		if !slices.ContainsFunc(prs, same) && !slices.ContainsFunc(arts, same) {
			links = append(links, l)
		}
	}
	m.linkTabs = map[string]*linkTab{tabPRs: {items: prs}, tabLinks: {items: links}, tabArtifacts: {items: arts}}
	m.listPop, m.listsWhy = nil, ""
	switch o := listOwner(conv); {
	case conv.Kind == transcript.KindSubagent:
		m.listsWhy = "a subagent has no lists of its own: they're its session's"
	case o.Name == "":
		m.listsWhy = "lists are kept by session name: name it first (^X E, or /rename in its tab)"
	default:
		m.reloadLists()
		m.listPop = newListPopup(o)
	}
	m.linksOpen, m.linksTab = true, ""
	tabs := m.popTabs()
	want := m.popLast
	if want == "" {
		want = tabPRs
	}
	if !slices.Contains(tabs, want) {
		want = tabs[0] // todos, unless something has more to show
		if i := slices.IndexFunc(tabs, m.tabHolds); i >= 0 {
			want = tabs[i]
		}
	}
	m.switchTab(want)
}

// tabHolds: tab t has something in it: a link tab any row, a list an item.
func (m model) tabHolds(t string) bool {
	if lt := m.linkTabs[t]; lt != nil {
		return len(lt.items) > 0
	}
	p := m.listPop
	if p == nil {
		return false
	}
	_, s := m.lists.Find(p.owner.Name, p.owner.ID)
	return len(s.List(strings.TrimPrefix(t, tabListPrefix)).Sorted()) > 0
}

// closePopup closes ^O. The tab it was on is kept for the next time.
func (m *model) closePopup() {
	m.linksOpen, m.listPop, m.linkTabs = false, nil, nil
}

// popTabs is the ^O popup's tabs, in order.
func (m model) popTabs() []string {
	var out []string
	if t := m.linkTabs[tabPRs]; t != nil && len(t.items) > 0 {
		out = append(out, tabPRs)
	}
	names := []string{sessions.DefaultList}
	if m.listPop != nil {
		names = m.listNames()
	}
	for _, n := range names {
		out = append(out, tabListPrefix+n)
	}
	for _, k := range []string{tabLinks, tabArtifacts} {
		if t := m.linkTabs[k]; t != nil && len(t.items) > 0 {
			out = append(out, k)
		}
	}
	return out
}

// switchTab shows tab t, keeping the link tab it leaves as it was.
func (m *model) switchTab(t string) {
	if cur := m.linkTabs[m.linksTab]; cur != nil {
		cur.filter, cur.cursor, cur.top = m.linksInput.Value(), m.linksCursor, m.linksTop
	}
	m.linksTab, m.popLast = t, t
	if lt := m.linkTabs[t]; lt != nil {
		m.links = lt.items
		m.linksInput.SetValue(lt.filter)
		m.linksInput.CursorEnd()
		m.linksCursor, m.linksTop = lt.cursor, lt.top
	}
	if p := m.listPop; p != nil && isListTab(t) {
		stats.Record("tui.lists", stats.Key)
		if name := strings.TrimPrefix(t, tabListPrefix); p.owner.List != name {
			p.owner.List, p.cursor, p.err = name, 0, ""
		}
	}
}

// stepTab moves n tabs along, wrapping.
func (m *model) stepTab(n int) {
	tabs := m.popTabs()
	if len(tabs) < 2 {
		return
	}
	i := max(slices.Index(tabs, m.linksTab), 0)
	stats.Record("tui.popup_tab", stats.Key)
	m.switchTab(tabs[((i+n)%len(tabs)+len(tabs))%len(tabs)])
}

// popKey handles a key while ^O's popup is open: it owns the keyboard.
func (m model) popKey(k string, msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k {
	case "ctrl+c":
		m.quitting = true
		return m, tea.Quit
	case "ctrl+o":
		m.closePopup()
		return m, nil
	}
	list := isListTab(m.linksTab)
	if !m.listBusy() {
		switch {
		case k == "tab":
			m.stepTab(1)
			return m, nil
		case k == "shift+tab":
			m.stepTab(-1)
			return m, nil
		case (k == "left" || k == "right") && (list || m.linksInput.Value() == ""):
			if k == "left" {
				m.stepTab(-1)
			} else {
				m.stepTab(1)
			}
			return m, nil
		}
	}
	if list {
		if m.listPop == nil {
			if k == "esc" {
				m.closePopup()
			}
			return m, nil
		}
		next, cmd := m.listKey(k, msg)
		n := next.(model)
		if n.linksOpen && n.listPop != nil { // n names a new list: its tab is shown
			n.linksTab = tabListPrefix + n.listPop.owner.List
			n.popLast = n.linksTab
		}
		return n, cmd
	}
	switch k {
	case "esc":
		m.closePopup()
	case "up", "ctrl+p":
		m.moveLinks(-1)
	case "down", "ctrl+n":
		m.moveLinks(1)
	case "enter":
		if shown := m.linksShown(); len(shown) > 0 { // stays open for the next
			stats.Record("tui.link_open", stats.Key)
			if u := m.openLinkAt(min(m.linksCursor, len(shown)-1)); u != "" {
				return m, openLinkCmd(u)
			}
		}
	default:
		before := m.linksInput.Value()
		var cmd tea.Cmd
		m.linksInput, cmd = editKey(m.linksInput, msg)
		if m.linksInput.Value() != before {
			m.linksCursor, m.linksTop = 0, 0
		}
		return m, cmd
	}
	return m, nil
}

// tabLabel is how tab t reads in the tab row: its name and how many it
// holds (a list's open items).
func (m model) tabLabel(t string) string {
	switch {
	case t == tabPRs:
		return fmt.Sprintf("PRs %d", len(m.linkTabs[t].items))
	case isListTab(t):
		name := strings.TrimPrefix(t, tabListPrefix)
		n := 0
		if p := m.listPop; p != nil {
			_, s := m.lists.Find(p.owner.Name, p.owner.ID)
			n = s.List(name).OpenCount()
		}
		return fmt.Sprintf("%s %d", name, n)
	default:
		n := 0
		if lt := m.linkTabs[t]; lt != nil {
			n = len(lt.items)
		}
		return fmt.Sprintf("%s %d", t, n)
	}
}

// tabSep is the space between two tabs in the tab row.
const tabSep = "  "

// tabRow is the popup's first row: its tabs, the one shown bold and
// underlined, the rest grey, then on a link tab where its cursor is (3/25).
func (m model) tabRow(width int, l linksLayout) string {
	pos := ""
	if !isListTab(m.linksTab) && len(l.shown) > 0 {
		pos = fmt.Sprintf("  \033[90m%d/%d\033[0m", l.cur+1, len(l.shown))
		width = max(width-ansi.StringWidth(pos), 10)
	}
	var parts []string
	for _, t := range m.popTabs() {
		label := m.tabLabel(t)
		if t == m.linksTab {
			parts = append(parts, "\033[1;4m"+label+"\033[0m")
		} else {
			parts = append(parts, "\033[90m"+label+"\033[0m")
		}
	}
	return ansi.Truncate(strings.Join(parts, tabSep), width, "…") + "\033[0m" + pos
}

// tabAt is the tab drawn at column col of the tab row, "" for none.
func (m model) tabAt(col int) string {
	x := 0
	for _, t := range m.popTabs() {
		w := ansi.StringWidth(m.tabLabel(t))
		if col >= x && col < x+w {
			return t
		}
		x += w + len(tabSep)
	}
	return ""
}

// linksPopup is the ^O popup: the tab row, then the tab shown.
func (m model) linksPopup() string {
	l := m.linksView()
	body := m.linkTabBody(l)
	if isListTab(m.linksTab) {
		body = m.listTabBody(l.width)
	}
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("39")).
		Padding(1, 3).
		Width(l.width + 6).
		Render(m.tabRow(l.width, l) + "\n\n" + body)
}

// popHints is the hint row's keys for switching tabs and closing, after
// the tab's own.
func (m model) popHints(pairs ...string) string {
	if len(m.popTabs()) > 1 {
		pairs = append(pairs, keyTab, "next tab")
	}
	return "\033[90m" + hints(append(pairs, "^O/"+keyEsc, "close")...) + "\033[0m"
}
