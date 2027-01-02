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
// each, in popTabs' order: its PRs (its own and its children's open ones,
// each child's under a heading naming it, then its own merged and closed
// folded away: prLinks), its lists (todos always, with blocked, done
// and cancelled beside it when present, then ideas and custom lists),
// the decisions made in it and
// its children (dectab.go), the links drawn in the
// preview that no other tab lists, and its artifacts. A tab with nothing in
// it is left out, but todos. Every tab is drawn and moved alike (linkTabBody,
// linksView): a filter box, a cursor, its place n/N beside the tabs; Enter
// opens a link, on a PR shows or hides its details (prdetails.go; ^X O
// opens it), and on a list, which is read only, the highlighted item's
// link if it has one. A list's open items are all drawn in full
// (expandItem). Finished items on other lists start folded away.
// Tab and Shift+Tab switch tabs. Arrows also switch from a list or an
// empty link filter. On PRs arrows move between the list and its pane.
// It opens on the tab last used (popLast), PRs the first time, else the
// first tab with something in it, else todos.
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
	bookmark     todoBookmark
	finishedOpen bool
	items        []linkItem
	filter       string
	cursor, top  int
	sub          int
	navigating   bool
}

func isListTab(t string) bool { return strings.HasPrefix(t, tabListPrefix) }

// openPopup opens ^O on the selected session.
func (m *model) openPopup() {
	conv := m.filtered[m.cursor].conv
	prs := m.prLinks(conv)
	m.beginTabs(conv, prs)
	arts := artifactLinks(conv)
	var links []linkItem
	for _, l := range m.visibleLinks() {
		same := func(p linkItem) bool { return p.url == l.url }
		if !slices.ContainsFunc(prs, same) && !slices.ContainsFunc(arts, same) {
			links = append(links, l)
		}
	}
	m.linkTabs = map[string]*linkTab{tabPRs: {items: prs}, tabLinks: {items: links}, tabArtifacts: {items: arts},
		tabDecisions: {items: m.decisionItems(conv)}}
	m.listPop, m.listsWhy = nil, ""
	switch o := listOwner(conv); {
	case conv.Kind == transcript.KindSubagent:
		m.listsWhy = "a subagent has no lists of its own: they're its session's"
	case isLaunchRow(conv):
		m.listsWhy = "still starting: its lists show once its session registers"
	case isCloudRow(conv):
		m.listsWhy = "a cloud session keeps no ccs lists"
	case o.Name == "":
		m.listsWhy = "lists are kept by session name: name it first (^X E, or /rename in its tab)"
	default:
		m.reloadLists()
		m.listPop = newListPopup(o)
		m.tabs.wantDocs = m.popLast == tabDocuments
	}
	m.linksOpen, m.linksTab = true, ""
	tabs := m.popTabs()
	want := m.popLast
	if want == "" {
		want = tabPRs
	}
	m.decWant = want == tabDecisions && m.decRec == nil // its rows are still being read
	if !slices.Contains(tabs, want) {
		want = tabs[0] // todos, unless something has more to show
		if i := slices.IndexFunc(tabs, m.tabHolds); i >= 0 {
			want = tabs[i]
		}
	}
	m.linksNavigating = false
	m.switchTab(want)
}

// tabHolds: tab t has something in it: a link tab any row, a list an item.
func (m model) tabHolds(t string) bool {
	if isListTab(t) {
		return len(m.listTabRows(strings.TrimPrefix(t, tabListPrefix))) > 0
	}
	if lt := m.linkTabs[t]; lt != nil {
		return len(lt.items) > 0
	}
	return false
}

// closePopup closes ^O. The tab it was on is kept for the next time. A PR
// action still running carries on; its outcome is in the activity log.
func (m *model) closePopup() {
	m.dropMarks()
	if t := m.tabs; t != nil {
		m.prTab, m.prDescBack = t.tab, t.back
		m.prScr, m.needs = t.parent, t.needs
		m.prMarks = t.marks
		m.prOldest = t.oldest
		m.tabs = nil
	}
	m.linksOpen, m.listPop, m.linkTabs = false, nil, nil
	m.popChord, m.prAsk, m.prActNote, m.prActBad = false, nil, "", false
	m.prOwners = nil
	m.followBoard(false) // the parent board may have changed under the tabs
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
		if n == todosKey {
			for _, name := range m.todoTabNames() {
				out = append(out, tabListPrefix+name)
			}
		} else {
			out = append(out, tabListPrefix+n)
		}
	}
	for _, k := range []string{tabDocuments, tabDecisions, tabLinks, tabArtifacts} {
		if t := m.linkTabs[k]; t != nil && len(t.items) > 0 {
			out = append(out, k)
		}
	}
	return out
}

// switchTab shows tab t, keeping the link tab it leaves as it was.
func (m *model) switchTab(t string) {
	if m.linksTab != "" && m.tabs != nil {
		m.tabs.wantDocs = false
	}
	if cur := m.linkTabs[m.linksTab]; cur != nil {
		cur.filter, cur.cursor, cur.top = m.linksInput.Value(), m.linksCursor, m.linksTop
		cur.sub, cur.navigating = m.linksSub, m.linksNavigating
		cur.bookmark = m.readingTodo()
	}
	m.linksTab, m.popLast, m.linksSub = t, t, 0
	if m.tabs != nil {
		m.prScr = nil
		if t == tabPRs {
			if m.tabs.screen == nil {
				m.tabs.screen = newPRScreen()
			}
			m.prScr = m.tabs.screen
		}
	}
	if isListTab(t) && m.linkTabs != nil && m.linkTabs[t] == nil {
		m.linkTabs[t] = &linkTab{} // its rows are read afresh (tabItems); this keeps its filter and cursor
	}
	if lt := m.linkTabs[t]; lt != nil {
		m.links = lt.items
		m.linksInput.SetValue(lt.filter)
		m.linksInput.CursorEnd()
		m.linksCursor, m.linksTop = lt.cursor, lt.top
		m.linksSub, m.linksNavigating = lt.sub, lt.navigating
	}
	if p := m.listPop; p != nil && isListTab(t) {
		stats.Record("tui.lists", stats.Key)
		p.owner.List = listNameFor(strings.TrimPrefix(t, tabListPrefix))
		if lt := m.linkTabs[t]; lt != nil {
			m.followTodo(lt.bookmark)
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
	if m.tabs != nil {
		m.tabs.wantDocs = false
	}
	m.decWant = false // on another tab by choice now
	switch k {
	case "ctrl+c":
		m.quitting = true
		return m, tea.Quit
	}
	switch k {
	case "ctrl+o":
		m.closePopup()
		return m, nil
	case "ctrl+g": // from ^O's popup straight to the PR screen
		stats.Record("tui.all_prs", stats.Key)
		u := m.prRow() // the highlighted PR, "" off the PRs tab
		m.closePopup()
		open := m.openPRScreen()
		return m, tea.Batch(open, m.seekPR(u))
	case needsChord: // or to the needs-you screen, back to it when ^O was opened over it
		m.closePopup()
		if m.needs == nil {
			return m, m.toggleNeeds()
		}
		return m, nil
	}
	m, cmd, done := m.prPopKey(k)
	if done {
		return m, cmd
	}
	list := isListTab(m.linksTab)
	if k == "/" && m.linksInput.Value() == "" {
		return m, nil
	}
	switch {
	case k == "tab":
		m.stepTab(1)
		return m, m.startPRTab()
	case k == "shift+tab":
		m.stepTab(-1)
		return m, m.startPRTab()
	case (k == "left" || k == "right") && (list || m.linksInput.Value() == ""):
		if k == "left" {
			m.stepTab(-1)
		} else {
			m.stepTab(1)
		}
		return m, m.startPRTab()
	}
	if list && m.listPop == nil { // only why it has no lists
		if k == "esc" {
			m.closePopup()
		}
		return m, nil
	}
	switch k {
	case "esc":
		if m.linksInput.Value() == "" {
			m.closePopup()
			break
		}
		m.clearLinksFilter()
	case "up", "ctrl+p", "down", "ctrl+n":
		down := k == "down" || k == "ctrl+n"
		switch {
		case len(m.linksShown()) == 0:
			m.linksNavigating = false
		case !m.linksNavigating:
			if down {
				m.linksCursor, m.linksTop, m.linksSub = 0, 0, 0
				m.linksNavigating = true
			}
		case down:
			m.moveLinks(1)
		case m.linksCursor == 0 && m.linksSub == 0:
			m.linksNavigating = false
		default:
			m.moveLinks(-1)
		}
	case "pgup":
		m.pageLinks(-1)
	case "pgdown":
		m.pageLinks(1)
	case "enter":
		if rows := m.linksShown(); len(rows) > 0 && m.toggleFinished(rows, min(max(m.linksCursor, 0), len(rows)-1)) {
			return m, nil
		}
		if list { // a list is read only: Enter opens the highlighted item's link, if it has one
			if shown := m.linksShown(); len(shown) > 0 {
				if u := shown[min(max(m.linksCursor, 0), len(shown)-1)].url; u != "" {
					stats.Record("tui.link_open", stats.Key)
					return m, openLinkCmd(u)
				}
			}
			break
		}
		if m.linksTab == tabDocuments {
			cmd := m.openDocumentRow(m.linksCursor, stats.Key)
			return m, cmd
		}
		if m.linksTab == tabDecisions {
			m.openTabDecision()
			return m, nil
		}
		if shown := m.linksShown(); len(shown) > 0 { // stays open for the next
			stats.Record("tui.link_open", stats.Key)
			if u := m.openLinkAt(min(m.linksCursor, len(shown)-1)); u != "" {
				return m, openLinkCmd(u)
			}
		}
	default:
		m.linksNavigating = false
		before := m.linksInput.Value()
		var cmd tea.Cmd
		m.linksInput, cmd = editKey(m.linksInput, msg)
		if m.linksInput.Value() != before {
			m.linksCursor, m.linksTop, m.linksSub = 0, 0, 0
		}
		return m, cmd
	}
	return m, nil
}

// clearLinksFilter empties the tab's filter, the cursor staying on its row
// while that is still listed.
func (m *model) clearLinksFilter() {
	was, shown := linkItem{}, m.linksShown()
	if m.linksCursor < len(shown) {
		was = shown[max(m.linksCursor, 0)]
	}
	m.linksInput.SetValue("")
	at := slices.IndexFunc(m.linksShown(), func(l linkItem) bool {
		if l.item != nil && was.item != nil {
			// Rebuilding the unfiltered list creates fresh detail pointers.
			return l.item.source == was.item.source && l.item.item.ID == was.item.item.ID && l.item.item.Created.Equal(was.item.item.Created)
		}
		return l.docID == was.docID && l.url == was.url && l.text == was.text && l.from == was.from && l.item == was.item && l.dec == was.dec
	})
	if at < 0 {
		m.linksNavigating = false
	}
	m.linksCursor, m.linksSub = max(at, 0), 0
	m.linksTop = m.linksView().start
}

// tabLabel is how tab t reads in the tab row: its name and how many it
// holds. PRs and custom lists count open items. Each todo tab
// counts the items in its particular state.
func (m model) tabLabel(t string) string {
	switch {
	case t == tabPRs:
		return fmt.Sprintf("PRs %d", m.prOpenCount(m.linkTabs[t].items)) + m.markedText()
	case isListTab(t):
		name := strings.TrimPrefix(t, tabListPrefix)
		label := strings.TrimPrefix(name, todosKey+":")
		switch name {
		case progressKey:
			label = "in progress"
		case "done", "blocked", "cancelled", "in-progress":
			label = "list " + name
		}
		return fmt.Sprintf("%s %d", label, m.listTabCount(name))
	case t == tabDecisions:
		return m.decisionTabLabel()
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
	if at := rowPlace(l.shown, l.cur); at != "" {
		pos = "  \033[90m" + at + "\033[0m"
		width = max(width-ansi.StringWidth(pos), 10)
	}
	line, _ := m.tabHeader(width)
	return line + "\033[0m" + pos
}

// tabHeader keeps the active tab visible. The window and its clickable
// edges are identical for terminal users and the browser at this width.
func (m model) tabHeader(width int) (string, []webTab) {
	warning := ""
	if m.sessionScreen() {
		if note := m.boardWarning(frameNow()); note != "" {
			warning = " · " + note
			if width-ansi.StringWidth(warning) < ansi.StringWidth(m.tabLabel(tabPRs))+2 {
				warning = " ⚠"
			}
			width -= ansi.StringWidth(warning)
		}
	}
	tabs := m.popTabs()
	active := max(0, slices.Index(tabs, m.linksTab))
	labels := make([]string, len(tabs))
	var stops []int
	x := 0
	for i, t := range tabs {
		labels[i] = m.tabLabel(t)
		x += ansi.StringWidth(labels[i])
		stops = append(stops, x)
		x += len(tabSep)
	}
	// Reserve tab labels and warnings before adding the prefix. Both clients
	// use the resulting offset for their clickable spans.
	prefix := ""
	if m.tabs != nil {
		prefix = titlePrefix(width - max(0, x-len(tabSep)))
	}
	offset := ansi.StringWidth(prefix)
	width -= offset
	start, limit := 0, width
	if active < len(tabs)-1 {
		limit -= 2 // room for the next chevron and a space
	}
	for start < active && stops[active] > limit {
		start++
		if stops[active]-stops[start-1] <= limit {
			break
		}
	}
	var b strings.Builder
	var spans []webTab
	x = 0
	draw := func(id, label string) {
		n := ansi.StringWidth(label)
		spans = append(spans, webTab{From: m.linksTab, To: id, Start: offset + x, End: offset + x + n})
		if id == m.linksTab {
			b.WriteString("\033[1;4m")
		} else {
			b.WriteString("\033[90m")
		}
		b.WriteString(label + "\033[0m")
		x += n
	}
	if start > 0 {
		draw(tabs[start-1], "‹")
		b.WriteByte(' ')
		x++
	}
	for i := start; i < len(tabs); i++ {
		room := width - x
		if i < len(tabs)-1 {
			room -= 2
		}
		if i > start {
			if len(tabSep)+ansi.StringWidth(labels[i]) > room {
				b.WriteByte(' ')
				x++
				draw(tabs[i], "›")
				break
			}
			b.WriteString(tabSep)
			x += len(tabSep)
			room -= len(tabSep)
		}
		draw(tabs[i], ansi.Truncate(labels[i], max(room, 1), "…"))
	}
	return prefix + b.String() + warning, spans
}

// rowPlace is where row cur is among rows. The finished rows are counted
// apart, as the tab's own count leaves them out: 3/12, then 1/4 finished; the
// "N finished" line itself is neither.
func rowPlace(rows []linkItem, cur int) string {
	if cur < 0 || cur >= len(rows) {
		return ""
	}
	fold := slices.IndexFunc(rows, func(r linkItem) bool { return r.disclosure })
	switch {
	case fold < 0:
		return fmt.Sprintf("%d/%d", cur+1, len(rows))
	case cur < fold:
		return fmt.Sprintf("%d/%d", cur+1, fold)
	case cur == fold:
		return ""
	}
	return fmt.Sprintf("%d/%d finished", cur-fold, len(rows)-fold-1)
}

// tabAt is the tab drawn at column col of the tab row, "" for none.
func (m model) tabAt(col int) string {
	width := m.width
	if m.tabs == nil {
		l := m.linksView()
		width = l.width
		if at := rowPlace(l.shown, l.cur); at != "" {
			width = max(width-2-ansi.StringWidth(at), 10)
		}
	}
	_, tabs := m.tabHeader(width)
	for _, t := range tabs {
		if col >= t.Start && col < t.End {
			return t.To
		}
	}
	return ""
}

// linksPopup is the ^O popup: the tab row, then the tab shown.
func (m model) linksPopup() string {
	l := m.linksView()
	body := "\n" + m.linkTabBody(l)
	if isListTab(m.linksTab) && m.listPop == nil {
		body = "\n\n\033[90m" + ansi.Truncate(m.listsWhy, l.width, "…") + "\033[0m\n\n" + m.popHints()
	}
	if m.tabs != nil {
		if at := rowPlace(l.shown, l.cur); at != "" {
			body += "\n" + at
		}
		return ansi.Truncate(m.tabsTitle(), m.width, "…") + "\033[0m\n" + lipgloss.NewStyle().Width(m.width).Height(max(1, m.height-1)).Render(strings.TrimPrefix(body, "\n"))
	}
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(palAccent).
		Padding(0, linksPadLeft-1).
		Width(l.width + 2*(linksPadLeft-1)).
		Render(m.tabRow(l.width, l) + body)
	return borderBar(box, linksPadTop+linksListRow, len(l.disp), l.start, l.end-l.start)
}

// popHints is the hint row's keys for switching tabs and closing, after
// the tab's own.
func (m model) popHints(pairs ...string) string {
	if len(m.popTabs()) > 1 {
		k := "←→/" + keyTab
		if !isListTab(m.linksTab) && m.linksInput.Value() != "" { // the arrows move in the filter
			k = keyTab
		}
		pairs = append(pairs, k, "tabs")
	}
	if m.linksInput.Value() != "" {
		return "\033[90m" + hints(append(pairs, keyEsc, "clear filter", "^O", "close")...) + "\033[0m"
	}
	return "\033[90m" + hints(append(pairs, "^O/"+keyEsc, "close")...) + "\033[0m"
}
