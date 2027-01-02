package tui

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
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

// A change of owner, lists or blocker status can move the cursor. Read
// its identity from the old snapshot only when the popup actually changes.
func (m *model) refreshTaskLists() {
	before := *m
	m.noteRunningNames()
	m.reloadParents()
	m.loadTaskLists()
	if before.listPop != m.listPop {
		m.followTodo(before.readingTodo())
	}
}

// reloadLists rereads lists.json when it changed, from each live tick, so a
// list tool call from any session shows up.
func (m *model) reloadLists() {
	before := *m
	m.loadTaskLists()
	if before.listPop != m.listPop {
		m.followTodo(before.readingTodo())
	}
}

func (m *model) loadTaskLists() {
	info, err := os.Stat(sessions.ListsPath())
	if errors.Is(err, os.ErrNotExist) {
		info, err = os.Stat(sessions.LegacyTodosPath())
	}
	var mod time.Time
	if err == nil {
		mod = info.ModTime()
	}
	p := m.listPop
	expired := p != nil && !p.expires.IsZero() && !frameNow().Before(p.expires)
	if (err == nil || errors.Is(err, os.ErrNotExist)) && mod.Equal(m.listsMod) && m.listsLoaded && !m.listsStale {
		if expired {
			m.resetListTabs()
		}
		return
	}
	lists, err := sessions.LoadListsChecked()
	if err != nil {
		// Decoding can return partial rows, even with valid-looking links.
		// Keep the complete snapshot and let time-based blockers expire.
		if !m.listsStale || expired {
			m.listsStale = true
			m.resetListTabs()
		}
		return
	}
	m.lists, m.listsMod, m.listsLoaded, m.listsStale = lists, mod, true, false
	m.resetListTabs()
	m.recountTree()
}

// Keep the saved task intact for the next snapshot. The text and notes
// are still useful while the destination can no longer be verified.
func (m model) displayListItem(t sessions.Item) sessions.Item {
	if m.listsStale {
		t.Link = ""
	}
	return t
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

// The preview only needs totals and text. Tabs also keep the storage
// keys so equal numbers from two names remain different tasks.
type ownerLists struct {
	sets    []sessions.OwnedLists
	summary *sessions.SessionLists
}

func (m model) listsFor(owner sessions.ListOwner) ownerLists {
	owner.List = ""
	if found, ok := m.listViews[owner]; ok {
		return found
	}
	view := ownerLists{sets: m.lists.OwnedBy(owner.Name, owner.ID, m.treeNames)}
	if len(view.sets) == 1 {
		view.summary = view.sets[0].SessionLists
	} else if len(view.sets) > 1 {
		combined := &sessions.SessionLists{OwnerID: owner.ID, Lists: map[string]*sessions.List{}}
		for _, set := range view.sets {
			for name, list := range set.Lists {
				if combined.Lists[name] == nil {
					combined.Lists[name] = &sessions.List{}
				}
				combined.Lists[name].Items = append(combined.Lists[name].Items, list.Items...)
			}
		}
		view.summary = combined
	}
	if m.listViews != nil {
		m.listViews[owner] = view
	}
	return view
}

// sessionLists is conv's lists, nil if it has none.
func (m model) sessionLists(conv transcript.Conversation) *sessions.SessionLists {
	if conv.Kind == transcript.KindSubagent {
		return nil
	}
	return m.listsFor(listOwner(conv)).summary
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
		if m.listsStale {
			return []string{"\033[33mLists unavailable\033[0m"}
		}
		return nil
	}
	todos := s.List(sessions.DefaultList)
	open := todos.OpenCount()
	var lines []string
	shown := 0
	now := frameNow()
	// Put current work first even if it was added after the preview limit.
	sorted := todos.Sorted()
	for _, active := range []bool{true, false} {
		for _, t := range sorted {
			if !t.Open() || shown == transcript.MaxTaskLines {
				break
			}
			if t.Working(now) != active {
				continue
			}
			shown++
			t = m.displayListItem(t)
			if m.tabs != nil {
				// The Links tab takes a static snapshot of preview links.
				// Leave tasks to the list tabs, which refresh their addresses.
				t.Link = ""
			}
			lines = append(lines, fmt.Sprintf("%s %s%s", itemBox(t, todoColour, now), itemStatusTag(t, now), t.Text)+itemExtras(t, now))
		}
	}
	var rest []string
	if m.listsStale {
		rest = append(rest, "Lists stale")
	}
	if more := open - shown; more > 0 {
		rest = append(rest, fmt.Sprintf("+%d more open", more))
	}
	if _, blocked := todos.OpenSplit(now); blocked > 0 {
		rest = append(rest, fmt.Sprintf("%d blocked", blocked))
	}
	done, cancelled := todos.ClosedCounts()
	if done > 0 {
		rest = append(rest, fmt.Sprintf("%d done", done))
	}
	if cancelled > 0 {
		rest = append(rest, fmt.Sprintf("%d cancelled", cancelled))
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
func itemExtras(t sessions.Item, now time.Time) string {
	var parts []string
	if t.Assignee != "" {
		parts = append(parts, "@"+t.Assignee)
	}
	if t.Link != "" {
		parts = append(parts, hyperlink(t.Link, shortLink(t.Link)))
	}
	if b := t.BlockedText(now); b != "" {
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

// blockedColour is a blocked open item's box and tag, a dim amber apart
// from the todos' own colour. The tag says "blocked" in words, so it reads
// with NO_COLOR too.
const blockedColour = "38;5;136"

// itemBox is t's box: blockedColour while it's open and blocked, else
// colour ("" for the terminal's own).
func itemBox(t sessions.Item, colour string, now time.Time) string {
	if t.Blocked(now) {
		colour = blockedColour
	}
	if colour == "" {
		return t.Box()
	}
	return "\033[" + colour + "m" + t.Box() + "\033[39m"
}

// itemStatusTag names the status even without colour.
func itemStatusTag(t sessions.Item, now time.Time) string {
	if t.Working(now) {
		return "\033[1min progress\033[22m · "
	}
	if !t.Blocked(now) {
		return ""
	}
	return "\033[" + blockedColour + "mblocked\033[39m · "
}

// listDetail is a list tab row's item as drawn in full (expandItem): what
// goes before its text, the text, and what a one-line row cuts off.
type listDetail struct {
	prState   string
	asOf      time.Time
	source    sessions.ListOwner
	lead      string // box and id: what blocks it has a line of its own (expandItem), so no itemStatusTag
	item      sessions.Item
	showNotes bool // every item on In progress and Blocked, even away from the cursor
}

func (p *listPopup) newListDetail(lead string, t sessions.Item, tab string, source sessions.ListOwner) *listDetail {
	return &listDetail{asOf: p.asOf, source: source, lead: lead, item: t, showNotes: tab == blockedKey || tab == progressKey}
}

func (d *listDetail) showProgress() bool {
	return d.item.Working(d.asOf) && d.source.List != todosKey
}

// expandItem is d drawn in full in width columns, as every open item is,
// and a closed one while highlighted (cur): its text wrapped with a hanging indent under the text (after the lead),
// then, at the same indent, each of its link, what blocks it, its
// assignee and when it was ticked or cancelled, by whom, and a cancel's
// reason, that it has: the label dim and, while the item is open, the value
// in a colour of its own (the link as the preview draws links, what blocks
// it in blockedColour, the rest the normal text colour), so it never reads
// as one of the done items below; a done item's lines stay all grey. Every line starts with the cursor's two columns: while highlighted,
// "› " on the first and a "│" down the rest, so the whole item reads as the
// highlighted one, without colour too, among others drawn in full; else
// blank. The text is filled (cursorFill) while highlighted. Its notes, the session's
// working detail, are drawn on In progress and Blocked or while highlighted, dim and last, so the
// lines above them stay where they were; otherwise a dim notesMark after its
// text says there are some. linkLine is the line its link is on, -1 for none.
func expandItem(d *listDetail, width int, cur bool) (lines []string, linkLine int) {
	t := d.item
	width = max(width, 12)
	textW := width - 2
	indent := ansi.StringWidth(d.lead)
	var body []string
	style := ""
	if !t.Open() {
		style = "\033[90m"
	}
	for i, l := range wrapPlain(t.Text, textW-indent) {
		lead := strings.Repeat(" ", indent)
		if i == 0 {
			lead = d.lead
		}
		body = append(body, lead+style+l+"\033[39m")
	}
	notesVisible := cur || d.showNotes
	if !notesVisible && t.Notes != "" {
		if last := len(body) - 1; ansi.StringWidth(body[last]+notesMark) <= textW {
			body[last] += "\033[90m" + notesMark + "\033[39m"
		} else {
			body = append(body, strings.Repeat(" ", indent)+"\033[90m"+strings.TrimPrefix(notesMark, " · ")+"\033[39m")
		}
	}
	for _, l := range body {
		lines = append(lines, l+"\033[0m")
	}
	pad := strings.Repeat(" ", indent)
	noteW := textW - indent
	open := t.Open()
	linkLine = -1
	if t.Link != "" {
		if d.prState != "" {
			lines = append(lines, pad+ansi.Truncate(d.prState, noteW, "…")+"\033[0m")
		}
		linkLine = len(lines)
		on, off := linkOn, linkOff
		if !open {
			on, off = "", ""
		}
		lines = append(lines, pad+detailDim+"link"+detailOff(open)+" "+on+hyperlink(t.Link, ansi.Truncate(t.Link, max(noteW-5, 8), "…"))+off+"\033[0m")
	}
	var notes []detailNote
	if d.showProgress() {
		notes = append(notes, detailNote{"status", "in progress", ""})
	}
	if b := t.BlockedText(d.asOf); b != "" {
		notes = append(notes, detailNote{"blocked by", strings.TrimPrefix(b, "blocked by "), "\033[" + blockedColour + "m"})
	}
	if t.Assignee != "" {
		notes = append(notes, detailNote{"assigned to", "@" + t.Assignee, ""})
	}
	if !open {
		verb := "ticked"
		if t.IsCancelled() {
			verb = "cancelled"
		}
		n := humanWhen(t.Done.Local().Format("2006-01-02 15:04"), "Mon 2 Jan 15:04")
		if t.DoneBy != "" {
			n += " by " + t.DoneBy
		}
		notes = append(notes, detailNote{verb, n, ""})
		if t.IsCancelled() && t.CancelReason != "" {
			notes = append(notes, detailNote{"reason:", t.CancelReason, ""})
		}
	}
	if notesVisible && t.Notes != "" {
		notes = append(notes, detailNote{"notes", t.Notes, detailDim})
	}
	for _, n := range notes {
		lines = append(lines, n.lines(pad, noteW, open)...)
	}
	for i := range lines {
		switch {
		case !cur:
			lines[i] = "  " + lines[i]
		case i == 0:
			lines[i] = cursorFill("› "+lines[i], width, true)
		case i < len(body):
			lines[i] = cursorFill("│ "+lines[i], width, true)
		default:
			lines[i] = "\033[1m│\033[0m " + lines[i]
		}
	}
	return lines, linkLine
}

// notesMark follows the text of an item whose notes aren't drawn.
const notesMark = " · notes"

// itemKey is everything expandItem draws an open item that isn't
// highlighted from, and its notes, which set how much taller it gets, so an item that
// reads differently (a session that stopped, a blocker that ran out) is
// drawn again.
type itemKey struct {
	prState, lead, text, link, assignee, blocked, notes string
	showNotes, showProgress                             bool
}

// itemLines is an open item drawn in full, not highlighted; more is how many
// more lines it takes highlighted, its notes showing.
type itemLines struct {
	lines []string
	link  int
	more  int
}

// openItemLines is expandItem for an open item that isn't highlighted, kept
// while the popup shows it at this width: a list tab draws all its open
// items in full, so a long list would otherwise be wrapped again on every
// frame and key.
func (p *listPopup) openItemLines(d *listDetail, width int) itemLines {
	if p.drawn == nil || p.drawnWidth != width {
		p.drawn, p.drawnWidth = map[itemKey]itemLines{}, width
	}
	t := d.item
	k := itemKey{d.prState, d.lead, t.Text, t.Link, t.Assignee, t.BlockedText(d.asOf), t.Notes, d.showNotes, d.showProgress()}
	e, ok := p.drawn[k]
	if !ok {
		e.lines, e.link = expandItem(d, width, false)
		if !d.showNotes && t.Notes != "" {
			cur, _ := expandItem(d, width, true)
			e.more = max(len(cur)-len(e.lines), 0)
		}
		p.drawn[k] = e
	}
	return e
}

// detailDim is an expanded item's field labels, and the whole of a done
// item's detail lines, the grey the done items are drawn in.
const detailDim = "\033[90m"

// linkOn and linkOff are a link's style in an open item's details, as the
// preview draws links: bright blue, underlined.
const linkOn, linkOff = "\033[94;4m", "\033[24;39m"

// detailOff ends a label: the grey stays on for a done item, so its whole
// line reads as done, and goes for an open one, whose value has its own
// colour.
func detailOff(open bool) string {
	if open {
		return "\033[39m"
	}
	return ""
}

// detailNote is one of an expanded item's detail lines: a dim label, then
// its value in colour (an SGR sequence, "" for the normal text colour)
// while the item is open, all grey once it's done.
type detailNote struct {
	label, value, colour string
}

// lines is n wrapped to width columns after pad, the label dim on the
// first line and the value's colour carried onto every line it wraps to.
func (n detailNote) lines(pad string, width int, open bool) []string {
	plain := n.label + " " + n.value
	var out []string
	for i, l := range wrapPlain(plain, width) {
		switch {
		case !open:
			l = detailDim + l
		case i == 0 && strings.HasPrefix(l, n.label):
			l = detailDim + n.label + "\033[39m" + n.colour + l[len(n.label):]
		default:
			l = n.colour + l
		}
		out = append(out, pad+l+"\033[0m")
	}
	return out
}

// wrapPlain wraps plain text to width columns at spaces, breaking a word
// longer than the width, with no trailing spaces.
func wrapPlain(s string, width int) []string {
	var out []string
	for _, l := range strings.Split(ansi.Wrap(s, max(width, 4), ""), "\n") {
		out = append(out, strings.TrimRight(l, " "))
	}
	return out
}

// listPopup is the ^O popup's lists (hub.go): one session's, one tab a
// list, to read. Lists are how a session keeps its own work, so nothing
// here changes them: the session does, through ccs mcp's list tools. A list
// tab is drawn as the link tabs are (filter box, cursor, n/N beside the
// tabs), from listTabRows.
type listPopup struct {
	// The screen and Enter must agree on which task a row represents
	// until a live tick advances the whole popup.
	asOf, expires time.Time
	tabs          map[sessions.ListOwner]*listTabData
	owner         sessions.ListOwner // owner.List is the list shown

	drawn      map[itemKey]itemLines // openItemLines, at drawnWidth
	drawnWidth int
}

// Each storage name has its own numbers, even after a rename.
type listEntry struct {
	sessions.Item
	source sessions.ListOwner
}

func (p *listPopup) noteExpiry(t sessions.Item) {
	if !t.Open() {
		return
	}
	for _, b := range t.BlockedBy {
		if when := b.ExpiresAt(); when.After(p.asOf) && (p.expires.IsZero() || when.Before(p.expires)) {
			p.expires = when
		}
	}
}

// Cache the ordered items and count together for this snapshot.
type listTabData struct {
	own    []listEntry
	groups []sessions.TreeList
	count  int
	status map[string]*listTabData
}

// Replace the popup on either snapshot change so older model copies
// cannot populate the new cache with stale items.
func (m *model) resetListTabs() {
	m.tasksGen++
	m.listViews = make(map[sessions.ListOwner]ownerLists)
	if p := m.listPop; p != nil {
		m.listPop = &listPopup{owner: p.owner, asOf: frameNow()}
	}
}

func (m model) listTabData(name string) *listTabData {
	p := m.listPop
	key := p.owner
	key.List = name
	if d := p.tabs[key]; d != nil {
		return d
	}
	view := m.listsFor(key)
	d := &listTabData{count: view.summary.List(name).OpenCount(), groups: m.lists.TreeOpen(m.launchRecs, key.Name, key.ID, name, m.treeNames)}
	for i, set := range view.sets {
		source := sessions.ListOwner{Name: set.Key, ID: set.OwnerID, List: name}
		for _, t := range set.List(name).Sorted() {
			p.noteExpiry(t)
			if i > 0 {
				t.Text += " (kept as " + set.Key + ")"
			}
			d.own = append(d.own, listEntry{t, source})
		}
	}
	if len(view.sets) > 1 {
		slices.SortStableFunc(d.own, func(a, b listEntry) int {
			if a.Open() == b.Open() {
				return 0
			}
			if a.Open() {
				return -1
			}
			return 1
		})
	}
	for _, g := range d.groups {
		d.count += len(g.Items)
		for _, t := range g.Items {
			p.noteExpiry(t)
		}
	}
	if p.tabs == nil {
		p.tabs = make(map[sessions.ListOwner]*listTabData)
	}
	p.tabs[key] = d
	return d
}

// newListPopup is o's lists for the ^O popup, on its todos.
func newListPopup(o sessions.ListOwner) *listPopup {
	o.List = sessions.DefaultList
	return &listPopup{owner: o, asOf: frameNow()}
}

// listNames is the lists the popup steps through: the session's, todos
// first, and todos even while it has nothing on it, so the popup always
// has a tab.
func (m model) listNames() []string {
	names := m.listsFor(m.listPop.owner).summary.Names()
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
// own, so they change by asking it. On a child's item it names the child
// (listHint), so whose item is highlighted shows with its heading scrolled off.
const listChangeHint = "message the session to change its lists"

// listHint is listChangeHint for the highlighted row it.
func listHint(it linkItem) string {
	if it.from == "" {
		return listChangeHint
	}
	// A tall task can hide the heading that distinguishes two #1s.
	// Keep its original owner visible and avoid suggesting a message
	// to a closed session.
	if it.group != "" && it.group != it.from && it.item != nil {
		return fmt.Sprintf("%s · #%d", it.group, it.item.item.ID)
	}
	return "message " + it.from + " to change its lists"
}

// childrenSection is the heading over a list tab's items from the sessions
// below: how many open items on how many sessions, counted from the same
// groups the rows are drawn from, running and closed alike.
func childrenSection(groups []sessions.TreeList, tab string) string {
	total, names := 0, map[string]bool{}
	for _, g := range groups {
		total += len(g.Items)
		names[g.Name] = true
	}
	status := "open"
	switch tab {
	case progressKey:
		status = "in progress"
	case blockedKey:
		status = "blocked"
	}
	return fmt.Sprintf("from children · %d %s on %s", total, status, plural(len(names), "session"))
}

// itemLead is what a list tab's item starts with: its box and id.
func (p *listPopup) itemLead(t sessions.Item) string {
	return fmt.Sprintf("%s #%d ", itemBox(t, "", p.asOf), t.ID)
}

// listTabRows returns the session's matching items, followed by
// matching open work below it grouped by session, even on closed
// sessions. Enter opens the item's link when it has one.
func (m model) listTabRows(name string) []linkItem {
	return m.popupListRows(name, false)
}

func (m model) popupListRows(name string, fold bool) []linkItem {
	p := m.listPop
	if p == nil {
		return nil
	}
	data := m.listViewData(name)
	if listNameFor(name) == sessions.DefaultList {
		fold = false
	}
	var out []linkItem
	add := func(entry listEntry) {
		t := m.displayListItem(entry.Item)
		lead := p.itemLead(t)
		text := t.Text
		if !t.Open() {
			text = "\033[90m" + text + "\033[0m"
		}
		out = append(out, linkItem{url: t.Link, text: lead + itemStatusTag(t, p.asOf) + text + itemExtras(t, p.asOf), item: p.newListDetail(lead, t, name, entry.source)})
	}
	// Sorted puts open items first, including blocked ones.
	own := data.own
	for len(own) > 0 && (!fold || own[0].Open()) {
		add(own[0])
		own = own[1:]
	}
	if fold && len(own) > 0 { // before the children's, whose heading they'd read as part of
		var expanded bool
		if out, expanded = m.finishedRow(out, len(own)); expanded {
			for _, t := range own {
				add(t)
			}
		}
	}
	groups := data.groups
	if len(groups) > 0 {
		sec := childrenSection(groups, name)
		for _, g := range groups {
			who := g.Name
			if !g.Running {
				who += " (closed)"
			}
			if g.KeptAs != "" {
				who += " (kept as " + g.KeptAs + ")"
			}
			for _, t := range g.Items {
				t = m.displayListItem(t)
				lead := p.itemLead(t)
				out = append(out, linkItem{url: t.Link, text: lead + itemStatusTag(t, p.asOf) + t.Text + itemExtras(t, p.asOf), from: g.Name,
					section: sec, group: who, groupN: len(g.Items), item: p.newListDetail(lead, t, name, sessions.ListOwner{Name: g.Key, ID: g.ID, List: g.List})})
			}
		}
	}
	var urls []string
	for _, row := range out {
		if strings.HasPrefix(row.url, "https://github.com/") && strings.Contains(row.url, "/pull/") {
			urls = append(urls, row.url)
		}
	}
	if len(urls) > 0 {
		cached := github.CachedPRs(urls, time.Now())
		for i := range out {
			row := &out[i]
			info := cached[row.url]
			if live := m.prs[row.url]; live.State != "" && (info.State == "" || live.Read.After(info.Read)) {
				info = live
			}
			if info.State == "" || row.item == nil {
				continue
			}
			glyph, colour := prLook(info)
			label := m.prWhy(info)
			if info.State == "OPEN" && label != "open" {
				label = "open · " + label
			}
			row.item.prState = "\033[" + colour + "m" + glyph + " " + label + "\033[0m"
			row.text += " " + row.item.prState
		}
	}
	return out
}

// listTabCount counts the tab's items before filtering.
func (m model) listTabCount(name string) int {
	p := m.listPop
	if p == nil {
		return 0
	}
	return m.listViewData(name).count
}

// recountTree works out treeTodos again, from the lists and the launch
// records as last read: for each session with others below it, how many
// todos they have open. The summary line reads it every frame, so it's
// kept, not walked per frame.
func (m *model) recountTree() {
	counts := map[string]int{}
	done := map[[2]string]bool{}
	for _, r := range m.launchRecs.Parents {
		if r.Parent == "" {
			continue
		}
		id := cmp.Or(r.ParentID, m.launchRecs.Parents[r.Parent].ChildID)
		p := cmp.Or(m.treeNames[id], r.Parent) // its name now
		if done[[2]string{p, id}] {
			continue
		}
		done[[2]string{p, id}] = true
		n := 0
		for _, g := range m.lists.TreeOpen(m.launchRecs, p, id, sessions.DefaultList, m.treeNames) {
			n += len(g.Items)
		}
		counts[p] = max(counts[p], n) // a /clear leaves two ids for one name
		if id != "" {
			counts[id] = max(counts[id], n)
		}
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
		if n, ok := m.treeTodos[o.ID]; ok {
			return n // by id: renamed since its children's records were written
		}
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

// statusCells is what the list row's right-hand cell counts, for greyRow to
// fit: keptOpenCell and the PR counts, unpadded, each "" with none. Merged
// PRs aren't counted: nothing to act on, so the grey row leaves them to the
// preview and ^O.
func (m model) statusCells(conv transcript.Conversation, coloured bool) (todos, prs string) {
	n := m.prCounts(conv)
	n[github.PRMerged] = 0
	return m.keptOpenCell(conv, coloured), prCountText(n, coloured)
}

// noteRunningNames keeps the running sessions' names by id as the last live
// tick saw them (Descendants needs them), working the trees out again only
// when one started, stopped or was renamed.
func (m *model) noteRunningNames() {
	names := make(map[string]string, len(m.lastScan))
	for id, s := range m.lastScan {
		name := s.Stat.Name
		if name == "" && (s.Codex || s.Agy) {
			if i, ok := m.itemAt(id); ok {
				name = listOwner(m.items[i].conv).Name
			}
		}
		// Even when a new rollout has no title yet, its live ID rules
		// out a restart under a different ID.
		names[id] = name
	}
	if maps.Equal(names, m.treeNames) {
		return
	}
	m.treeNames = names
	m.resetListTabs()
	m.recountTree()
}
