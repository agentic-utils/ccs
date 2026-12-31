package tui

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/decisions"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// tabDecisions is the ^O popup's decisions tab, after the lists: the
// session's own and those of the sessions below it, under a heading each,
// drawn as the decisions screen draws them (decrows.go). Left out when
// there are none.
const tabDecisions = "decisions"

// readOnlyTab: tab t's rows are read, not opened: a list's or the decisions.
// They differ in height, and a click only takes the cursor.
func readOnlyTab(t string) bool { return isListTab(t) || t == tabDecisions }

// fillDecisionTab brings the popup's decisions up to date with the record,
// showing the tab if the popup was waiting for it (decWant).
func (m *model) fillDecisionTab() {
	if !m.linksOpen || m.linkTabs == nil || m.tabs == nil {
		return
	}
	lt := m.linkTabs[tabDecisions]
	if lt == nil {
		lt = &linkTab{}
		m.linkTabs[tabDecisions] = lt
	}
	at := ""
	if m.linksTab == tabDecisions {
		if shown := m.linksShown(); m.linksCursor < len(shown) {
			at = shown[m.linksCursor].dec.ID
		}
	}
	// The parent screen can be on another session, especially when a
	// PR on Needs you opened the tabs for its owner.
	lt.items = nil
	if i, ok := m.itemAt(m.tabs.id); ok {
		lt.items = m.decisionItems(m.items[i].conv)
	}
	switch {
	case m.linksTab == tabDecisions:
		m.links = lt.items
		for i, l := range m.linksShown() {
			if l.dec.ID == at {
				m.linksCursor = i
				return
			}
		}
		m.linksCursor, m.linksTop, m.linksSub = 0, 0, 0
		m.popChord = false
	case m.decWant && len(lt.items) > 0:
		m.decWant = false
		m.switchTab(tabDecisions)
	}
}

// decisionItems is conv's decisions and its workers', grouped by session with
// the one that decided last first, conv's own named too when there are
// others. A session is known by its id, and by
// its name too, which it keeps through a /clear.
func (m model) decisionItems(conv transcript.Conversation) []linkItem {
	if m.decRec == nil || conv.Kind == transcript.KindSubagent {
		return nil
	}
	name := listOwner(conv).Name
	below := map[string]string{}
	for _, id := range m.descendantIDs(conv.SessionID) {
		if i, ok := m.itemAt(id); ok {
			below[id] = m.sessionName(m.items[i].conv)
		}
	}
	self := m.sessionName(conv)
	var order []string
	groups := map[string][]linkItem{}
	for i := range m.decRec.all {
		e := &m.decRec.all[i]
		it := linkItem{url: e.Link, text: e.Title, dec: e}
		worker, isBelow := below[e.SessionID]
		switch {
		case e.SessionID == conv.SessionID || !isBelow && name != "" && e.Session == name:
			it.group = self
		case isBelow:
			it.from, it.group = worker, worker
		default:
			continue
		}
		if groups[it.group] == nil {
			order = append(order, it.group)
		}
		groups[it.group] = append(groups[it.group], it)
	}
	if len(order) == 1 && order[0] == self { // nobody else's to tell them from
		for i := range groups[self] {
			groups[self][i].group = ""
		}
	}
	var out []linkItem
	for _, g := range order {
		out = append(out, groups[g]...)
	}
	return out
}

// decisionsShown is items matching the filter by the screen's own search,
// each group counting the ones shown, and how many go-aheads are left out.
func decisionsShown(items []linkItem, filter string) (out []linkItem, goAheads int) {
	q := decisions.ParseQuery(filter)
	n := map[string]int{}
	for _, it := range items {
		found, hidden := decisions.Search([]decisions.Entry{*it.dec}, q, time.Now())
		goAheads += hidden
		if len(found) > 0 {
			out = append(out, it)
			n[it.group]++
		}
	}
	for i := range out {
		out[i].groupN = n[out[i].group]
	}
	return out, goAheads
}

// tabFound is decisionsShown's answer for one list and filter, kept because
// a scroll step and the frame it draws ask for it many times over.
type tabFound struct {
	items    []linkItem
	filter   string
	minute   int64 // age: moves with the clock
	shown    []linkItem
	goAheads int
}

func (f *tabFound) of(items []linkItem, filter string, minute int64) bool {
	return len(items) > 0 && len(items) == len(f.items) && &items[0] == &f.items[0] && filter == f.filter && minute == f.minute
}

// tabShown is decisionsShown, searched again only when the list, the filter
// or the minute changes. It keeps two: the tab's own count and what's typed.
func (m model) tabShown(items []linkItem, filter string) ([]linkItem, int) {
	if m.decRec == nil || m.decRec.drawn == nil {
		return decisionsShown(items, filter)
	}
	c, minute := m.decRec.drawn, time.Now().Unix()/60
	for i := range c.found {
		if f := &c.found[i]; f.of(items, filter, minute) {
			return slices.Clip(f.shown), f.goAheads
		}
	}
	shown, n := decisionsShown(items, filter)
	c.found[1] = c.found[0]
	c.found[0] = tabFound{items, filter, minute, shown, n}
	return slices.Clip(shown), n
}

// decisionTabLabel is the tab's name and how many it lists.
func (m model) decisionTabLabel() string {
	shown, _ := m.tabShown(m.linkTabs[tabDecisions].items, "")
	return fmt.Sprintf("%s %d", tabDecisions, len(shown))
}

// decisionTabFoot is the tab's last two rows: what it leaves out, its keys.
func (m model) decisionTabFoot(l linksLayout) string {
	note := ""
	if _, n := m.tabShown(m.links, m.linksInput.Value()); n > 0 {
		note = goAheadNote(n)
	}
	note = cmp.Or(m.backNote, note)
	if m.popChord {
		return "\n\033[90m" + ansi.Truncate(note, l.width, "…") + "\033[0m\n\033[90m" + hints("B", "message session", "O", "its link", keyEsc, "never mind") + "\033[0m"
	}
	pairs := []string{"↑↓", "move"}
	if l.cur < len(l.shown) {
		if l.shown[l.cur].from != "" {
			pairs = append(pairs, keyEnter, "its session")
		}
		pairs = append(pairs, "^X B", "message session")
		if l.shown[l.cur].url != "" {
			pairs = append(pairs, "^X O", "its link")
		}
	}
	return "\n\033[90m" + ansi.Truncate(note, l.width, "…") + "\033[0m\n" + m.popHints(pairs...)
}

// decisionTabLink is the highlighted decision's link, "" for none or on
// another tab.
func (m model) decisionTabLink() string {
	if m.linksTab != tabDecisions {
		return ""
	}
	if shown := m.linksShown(); m.linksCursor < len(shown) {
		return shown[m.linksCursor].url
	}
	return ""
}

// tabBack is ^X B on the tab: the highlighted decision sent back.
func (m *model) tabBack() {
	if shown := m.linksShown(); m.linksOpen && m.linksTab == tabDecisions && m.linksCursor < len(shown) {
		m.backNote = m.startBack(shown[m.linksCursor].dec.Decision)
	}
}

// openTabDecision is Enter on the tab: the worker's session that made it.
func (m *model) openTabDecision() {
	shown := m.linksShown()
	if m.linksCursor >= len(shown) || shown[m.linksCursor].from == "" {
		return // its own session is the one the popup is open on
	}
	d := shown[m.linksCursor].dec.Decision
	if why := m.goToDecision(d); why == "" {
		stats.Record("tui.decision_session", stats.Key)
	}
}
