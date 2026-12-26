package tui

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
	"github.com/charmbracelet/x/ansi"
)

// Orchestrator trees: a session that started others through launch_session
// or ccs launch (or adopted them, ccs adopt / adopt_session) is an
// orchestrator. Its family is drawn as a tree, the sessions it launched
// indented under it, sub-orchestrators' under theirs. The one ccs
// orchestrator set up (m.orchID) comes first, with every session that has no
// parent drawn under it as well (nestFamilies, drawUnder); without one, trees
// sit in the ordinary list.
// ^X C shows or hides the closed sessions behind one "N closed" line, the
// one the selection sits under (foldOwner), each fold on its own and kept
// in the settings; a search shows every match, closed or not.

// reloadParents rereads launch-parents.json when it changed (and
// cloud-sessions.json, whose sessions nest by their own records), from each
// live tick, so a launch or adoption from any session shows up.
func (m *model) reloadParents() {
	info, err := os.Stat(sessions.ParentsPath())
	mod := time.Time{}
	if err == nil {
		mod = info.ModTime()
	}
	cmod := time.Time{}
	if info, err := os.Stat(sessions.CloudPath()); err == nil {
		cmod = info.ModTime()
	}
	if mod.Equal(m.launchMod) && cmod.Equal(m.cloudMod) && m.launchLoaded {
		return
	}
	if !cmod.Equal(m.cloudMod) || !m.launchLoaded {
		m.cloud, m.cloudDirty = sessions.LoadCloud().Shown(), true
	}
	m.launchMod, m.cloudMod, m.launchLoaded = mod, cmod, true
	// Cloud sessions nest by records of their own, never written to
	// launch-parents.json.
	m.launchRecs = sessions.CloudParents(sessions.LoadParents(), m.cloud, cloudRowID)
	m.resetListTabs()
	m.launchResN = -1
	m.recountTree()
}

// launchParents is each listed session's recorded parent, by session id,
// worked out again when the records, rows or live identities change.
func (m *model) launchParents() map[string]string {
	if !m.launchLoaded {
		m.reloadParents()
	}
	if len(m.launchRecs.Parents) == 0 {
		if m.launchKids != nil {
			m.launchGen++
		}
		m.launchKids = nil
		return nil
	}
	if m.launchResN != len(m.items) || m.launchListGen != m.listGen || m.launchEditGen != m.gen || !maps.Equal(m.launchLive, m.live) {
		m.launchListGen, m.launchEditGen, m.launchLive = m.listGen, m.gen, maps.Clone(m.live)
		convs := make([]transcript.Conversation, len(m.items))
		for i := range m.items {
			convs[i] = m.items[i].conv
		}
		m.launchRes, m.launchResN = sessions.ResolveLiveParents(convs, m.launchRecs, m.live), len(m.items)
		m.launchKids = map[string][]string{}
		m.launchGen++
		for child, parent := range m.launchRes {
			m.launchKids[parent] = append(m.launchKids[parent], child)
		}
		for _, k := range m.launchKids {
			slices.Sort(k) // never the map's order
		}
	}
	return m.launchRes
}

// descendantIDs is every session below id as the list resolved the launch
// records (m.launchKids, set by launchParents): its children, theirs...,
// breadth first, each once, never id itself.
func (m model) descendantIDs(id string) []string {
	seen := map[string]bool{id: true}
	var out []string
	level := []string{id}
	for len(level) > 0 {
		var next []string
		for _, p := range level {
			for _, k := range m.launchKids[p] {
				if !seen[k] {
					seen[k] = true
					next = append(next, k)
				}
			}
		}
		out = append(out, next...)
		level = next
	}
	return out
}

// Each parent's closed sessions wait behind its own "▸ N closed" line until
// ^X C opens that one fold (m.openClosed, by the parent's session id, saved
// in the settings as OpenClosed). Every fold starts closed: the old global
// view (tree_view) is no longer read, and the next save drops it.

// showingClosed: the closed sessions under the parent with this session id
// are listed in its tree.
func (m model) showingClosed(id string) bool { return m.openClosed[id] }

// foldOwner is the parent whose "N closed" line ^X C opens or closes from
// the row at i: the session itself when it has closed sessions under it,
// else the nearest ancestor that has, which is the fold the row sits in.
// ok is false when no fold is above it.
func (m model) foldOwner(i int) (id, name string, ok bool) {
	for i >= 0 && i < len(m.filtered) {
		it := m.filtered[i]
		if it.closedKids > 0 {
			return it.conv.SessionID, foldName(it.conv), true
		}
		if it.depth == 0 {
			break
		}
		i = m.parentRow(i)
	}
	if i >= 0 && i < len(m.filtered) && m.hasTopFold() {
		// No parent's fold above it: the list's own, from any row of the rest
		// section, or from anywhere once every one of its rows is behind it.
		if m.filtered[i].familyState == restSec || !slices.ContainsFunc(m.filtered, func(it listItem) bool { return it.familyState == restSec }) {
			return topFoldID, "", true
		}
	}
	return "", "", false
}

// hasTopFold: the list has its own "N closed" line (foldTop).
func (m model) hasTopFold() bool {
	return m.topFoldEnd != nil || slices.ContainsFunc(m.filtered, func(it listItem) bool { return it.lineBefore != nil })
}

// foldWhere says where a fold's closed sessions are, for notes and help:
// under their parent, or, for the list's own fold (no name), at its end.
func foldWhere(name string) string {
	if name == "" {
		return " at the end of the list"
	}
	return " under " + name
}

// parentRow is the row of the session the row at i is nested under: the
// nearest row above it that is shallower. -1 for a top-level row. A nested
// row's parent is always listed (nestFamilies nests only under a shown
// session, and a fold or a closed line hides a parent's whole tree with it),
// so the parent's own row is the one found, never a further ancestor.
func (m model) parentRow(i int) int {
	if i < 0 || i >= len(m.filtered) || m.filtered[i].depth == 0 {
		return -1
	}
	d := m.filtered[i].depth
	j := i - 1
	for j >= 0 && m.filtered[j].depth >= d {
		j--
	}
	return j
}

// foldName is how a fold's owner is named in notes and help.
func foldName(c transcript.Conversation) string {
	return transcript.Truncate(transcript.GetTopic(c), 28)
}

// toggleClosed is ^X C: the fold the selection sits in, opened or closed.
func (m *model) toggleClosed() {
	if len(m.filtered) == 0 {
		if m.topFoldEnd != nil { // every session is behind the list's own fold
			m.toggleFold(topFoldID, "")
		}
		return
	}
	id, name, ok := m.foldOwner(min(m.cursor, len(m.filtered)-1))
	if !ok {
		m.note("no closed sessions under this one")
		return
	}
	m.toggleFold(id, name)
}

// toggleFold opens or closes the closed sessions under the session id,
// keeping the selection: on the same session, or on the fold's owner when
// closing it hid the one selected.
func (m *model) toggleFold(id, name string) {
	if m.openClosed == nil {
		m.openClosed = map[string]bool{}
	}
	if m.openClosed[id] {
		delete(m.openClosed, id)
		delete(m.foldShown, id) // opened again, it starts at its first page
		m.note("closed sessions" + foldWhere(name) + " hidden; ^X C shows them")
	} else {
		m.openClosed[id] = true
		m.note("closed sessions" + foldWhere(name) + " shown; ^X C hides them")
	}
	saveSettings(m.settings())
	sel := ""
	if len(m.filtered) > 0 {
		sel = m.filtered[min(m.cursor, len(m.filtered)-1)].conv.SessionID
	}
	m.sortList()
	if sel == "" || slices.ContainsFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == sel }) {
		return
	}
	if i := slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == id }); i >= 0 {
		m.cursor = i
		m.previewScroll = 0
		m.selectionMoved()
	}
}

// openFolds is m.openClosed as the settings keep it, sorted.
func (m model) openFolds() []string {
	ids := make([]string, 0, len(m.openClosed))
	for id := range m.openClosed {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// foldColour draws the closed lines: ccs's accent (the focused box's border
// and the selection), so a fold's controls stand out from the grey rows.
const foldColour = "38;5;62"

// foldPage is how many closed sessions an open fold lists at first, and how
// many more each time its footer scrolls into view (revealFolds).
const foldPage = 20

// foldShownCount is how many of a fold's n closed sessions are listed.
func (m model) foldShownCount(id string, n int) int {
	return min(max(m.foldShown[id], foldPage), n)
}

// revealFolds lists another foldPage of each open fold whose last row
// listed is on screen with sessions still behind it, until none is: an open
// fold fills the list as it scrolls, never all at once. The selection stays
// put.
func (m *model) revealFolds() {
	for range 100 { // each pass lists at least foldPage more, so this ends
		_, h, _ := m.listLayout()
		rows := m.listRows()
		v := m.listView(rows, h)
		start, end := v.start, min(len(rows), v.start+v.body)
		lastRow := map[string]int{} // each open fold's last row
		for r, row := range rows {
			for f := row.in; f != nil; f = f.in {
				lastRow[f.id] = r
			}
		}
		grow := map[string]int{}
		for r := start; r < end; r++ {
			for f := rows[r].in; f != nil; f = f.in {
				if f.open && f.shown < f.n && lastRow[f.id] < end {
					grow[f.id] = f.shown + foldPage
				}
			}
		}
		if len(grow) == 0 {
			return
		}
		if m.foldShown == nil {
			m.foldShown = map[string]int{}
		}
		for id, n := range grow {
			m.foldShown[id] = n
		}
		m.sortList()
		m.noteListTop()
	}
}

// stickyFold is the open fold the list's view starts inside, its "▾ N
// closed" heading above start: the innermost when folds nest. ok is false
// when the view starts in none.
func stickyFold(rows []listRow, start int) (l closedLine, ok bool) {
	if start < 0 || start >= len(rows) {
		return closedLine{}, false
	}
	for f := rows[start].in; f != nil; f = f.in {
		if f.open {
			return *f, true
		}
	}
	return closedLine{}, false
}

// listViewport is the list's view of h rows, as listView lays it out from
// the top: the selection pinned above the rows (sel rows, its rule
// included, when it is above them), an open fold's heading (fold), body rows
// of the list from start, and the selection pinned below them (when it is
// below). Everything that draws the list or reads a click goes through it.
type listViewport struct {
	start, body int
	fold        *closedLine
	sel         int  // rows the pinned selection takes, its rule included: 0 while its own row is in view
	selBelow    bool // pinned at the bottom: its row is below the view
}

// viewSlot is what one screen row of the list's view shows.
type viewSlot int

const (
	slotRow  viewSlot = iota // a row of the list, rows[i]
	slotFold                 // the pinned fold heading
	slotSel                  // the pinned selection, part i
	slotRule                 // the rule between the pinned selection and the rows
)

// at is what screen row y (0 at the view's top) shows: i is the row of rows
// for a slotRow, the part for a slotSel; bar is the row's place in the
// scrollbar's run beside the body, -1 beside anything pinned.
func (v listViewport) at(y int) (slot viewSlot, i, bar int) {
	if v.sel > 0 && !v.selBelow {
		if y < v.sel-1 {
			return slotSel, y, -1
		}
		if y == v.sel-1 {
			return slotRule, 0, -1
		}
		y -= v.sel
	}
	if v.fold != nil {
		if y == 0 {
			return slotFold, 0, -1
		}
		y--
	}
	if y < v.body || v.sel == 0 || !v.selBelow {
		return slotRow, v.start + y, y
	}
	y -= v.body
	if y == 0 {
		return slotRule, 0, -1
	}
	return slotSel, y - 1, -1
}

// listView is the list's view of h rows: the first row of rows in view, and,
// when that falls inside an open fold whose heading has scrolled off, the
// heading pinned on the view's top row, leaving body rows for the list.
//
// The pin covers the view's top row, so the list below it starts one row
// later and its bottom row stays where it was, unless the selection starts
// on that top row, which then stays and the bottom row gives way. m.listTop
// keeps listStart's own start, so pinning never moves the list on its own.
//
// While the wheel has scrolled the selection's own row out of view, the
// selection is pinned at the edge it went off, a rule between it and the
// rows: at the top when it is above them, at the bottom when below. It takes
// its rows from the bottom of the body, so start, and every row drawn, stays
// where it was; once its own row is in view again the pin goes.
func (m model) listView(rows []listRow, h int) listViewport {
	v := m.foldView(rows, h)
	k := m.rowsPerItem() + 1 // the selection's rows and the rule
	first, last := -1, -1
	for r, row := range rows {
		if row.item == m.cursor && row.item >= 0 {
			if first < 0 {
				first = r
			}
			last = r
		}
	}
	if first < 0 || v.body <= k || first >= v.start && last < v.start+v.body {
		return v
	}
	v.sel, v.selBelow, v.body = k, first >= v.start, v.body-k
	return v
}

// foldView is listView without the selection's pin.
func (m model) foldView(rows []listRow, h int) listViewport {
	start := m.listStart(rows, h)
	if _, ok := stickyFold(rows, start); !ok || h < 2 {
		return listViewport{start: start, body: h}
	}
	s := start + 1
	if start < len(rows) && rows[start].item == m.cursor {
		s = start
	}
	for s < len(rows) && rows[s].part > 0 { // never under half a session
		s++
	}
	if l, ok := stickyFold(rows, s); ok {
		return listViewport{start: s, body: h - 1, fold: &l}
	}
	return listViewport{start: start, body: h}
}

// pinnedItem is the selected session as its pinned row draws it: without
// its tree's connectors, which mean nothing away from its place.
func (m model) pinnedItem() listItem {
	it := m.filtered[m.cursor]
	it.depth, it.foldDepth, it.kids, it.guides, it.lastKid = 0, 0, 0, "", false
	return it
}

// selRule is the dim rule, w wide, between the pinned selection and the rows.
func selRule(w int) string {
	return "\033[90m" + strings.Repeat("┄", max(w, 0)) + "\033[0m"
}

// closedLineText draws a closed line in foldColour, lined up with the rows'
// connectors: the tree's guides, then └ (it ends its parent's branch) and
// ▸ N closed (hidden behind it) or ▾ N closed (nested below it), or, ending
// the list's own open fold, ▴ hide N closed; and, on the one fold ^X C
// would change now (foldOwner of the selection), that key, so a tree
// doesn't repeat it on every line (? help lists it). An open fold listing
// only some so far says so.
func (m model) closedLineText(l closedLine) string {
	label, hint := fmt.Sprintf("▸ %d closed", l.n), ""
	if id, _, ok := m.foldOwner(m.cursor); ok && id == l.id {
		hint = "^X C"
	}
	switch {
	case l.footer:
		label = fmt.Sprintf("▴ hide %d closed", l.n)
	case l.open:
		label = fmt.Sprintf("▾ %d closed", l.n)
	}
	if l.open && (l.footer || !l.top) && l.shown < l.n {
		if hint != "" {
			hint += " · "
		}
		hint += fmt.Sprintf("%d listed so far", l.shown) // short enough for the default list
	}
	if l.top { // the list's own: no tree, so its ▸ sits where the rows' glyphs do
		return m.foldLine("", label, hint)
	}
	return m.foldLine(l.guides+"└ ", label, hint)
}

// stickyText is an open fold's heading pinned at the top of the list while
// its own line is scrolled off: at its level, saying how to hide it.
func (m model) stickyText(l closedLine) string {
	label := fmt.Sprintf("▾ %d closed", l.n)
	if l.top {
		return m.foldLine("", label, "^X C hide")
	}
	return m.foldLine(l.guides+"└ ", label, "^X C hide")
}

// foldLine indents a closed line to the rows' connectors and draws it in
// three parts: the tree's connectors in the grey every row's connectors
// have, the label (▸ N closed) in foldColour, and " · " and the key hint
// dim, as key hints are elsewhere (nothing after the label with no hint).
func (m model) foldLine(conn, label, hint string) string {
	out := " "
	if conn != "" {
		out += "\033[90m" + conn + "\033[0m"
	}
	out += "\033[" + foldColour + "m" + label + "\033[0m"
	if hint == "" {
		return out
	}
	return out + "\033[90m · " + hint + "\033[0m"
}

// treeLines is what an orchestrator's tree draws before a row, on its title
// line and on its grey line: the │ its ancestors' later siblings carry
// down, then its own ├ or └ (│ or space below it, on the grey line). A
// child's connector sits under its parent's agent glyph, so its glyph sits
// under the parent's state cell and its name two cells in from the
// parent's. "" for the tree's top and for any row outside a tree.
func treeLines(it listItem) (title, grey string) {
	if !it.tree || it.depth == 0 {
		return "", ""
	}
	if it.lastKid {
		return it.guides + "└ ", it.guides + "  "
	}
	return it.guides + "├ ", it.guides + "│ "
}

// rowConn is what goes between a row's margin and its agent's glyph, on its
// title line and on its grey line: in an orchestrator's tree its connector
// (treeLines), elsewhere a spawned session's └ (nestPrefix, with spaces of
// its width below it). A folded row's foldDepth indents it
// further outside a tree.
func rowConn(it listItem) (title, grey string) {
	if it.tree {
		return treeLines(it)
	}
	n := nestPrefix(it.depth + it.foldDepth)
	return n, strings.Repeat(" ", ansi.StringWidth(n))
}

// titleColour is the colour a row's title says its state in, in place of a
// status dot: magenta waiting on a menu or prompt, light magenta its last
// message asks something, red stuck (stuck.go), amber busy, cyan done since you last looked;
// plain when idle, so the list isn't all one colour; dim when it isn't
// running.
func (m model) titleColour(it listItem) string {
	conv := it.conv
	if conv.Kind == transcript.KindSubagent {
		return m.subagentTitleColour(conv)
	}
	if !m.live[conv.SessionID] { // a launch still starting too: dim, its mark and grey row say why
		return "90"
	}
	switch sig := m.waitSignal(conv); {
	case sig == waitPrompt:
		return waitColour
	case m.isStuck(conv):
		return stuckColour
	case sig == waitAsked:
		return askedColour
	}
	if m.chatStatus[conv.SessionID].Status == "busy" {
		return amber
	}
	if m.unseen(conv) && conv.SessionID != m.viewing { // being read now: no longer unread
		return doneColour
	}
	return ""
}

// The state symbols in the cell after the agent's glyph, right before the
// title (stateCell), each one cell in every terminal and in tmux, drawn in
// its state's colour (titleColour) so a state never rests on colour alone.
// Every row has one, so there's never a blank cell between the glyph and
// the name, and each shape differs from the others so NO_COLOR still tells
// them apart. Static glyphs only: an idle frame must stay identical
// (refreshNote), so busy is a half circle, never a spinner.
const (
	waitGlyph   = "»" // a menu or prompt waits on you
	askedGlyph  = "?" // idle, its last message asks something
	stuckGlyph  = "!" // stopped by an error, or far too long on one command
	busyGlyph   = "◐" // working
	doneGlyph   = "●" // done since you last looked
	idleGlyph   = "○" // running and idle
	closedGlyph = "·" // not running (a subagent: finished)
)

// The colours of the two quiet states: palGreen and palGrey. The title of
// an idle session stays plain and a closed one's dim (titleColour); only
// the symbol takes the green.
const (
	idleColour   = "32"
	closedColour = "90"
)

// stateMark is a row's state symbol and its colour, the same state
// titleColour paints the title in, with a green ○ for running and idle and
// a grey · for not running. A subagent has ◐ while it works, ○ while it's
// alive and quiet, and · once finished (no waiting or unread state).
func (m model) stateMark(it listItem) (glyph, colour string) {
	conv := it.conv
	if conv.Kind == transcript.KindSubagent {
		switch m.subagentTitleColour(conv) {
		case amber:
			return busyGlyph, amber
		case closedColour:
			return closedGlyph, closedColour
		}
		return idleGlyph, idleColour
	}
	if isCloudRow(conv) { // its state isn't known here: idle while it may still run
		if cloudActive(conv) {
			return idleGlyph, idleColour
		}
		return closedGlyph, closedColour
	}
	if _, resuming := m.starting[conv.SessionID]; isLaunchRow(conv) || resuming { // still starting: waiting on its tab once it's been a while
		if m.launchStuck(conv) {
			return waitGlyph, waitColour
		}
		return busyGlyph, amber
	}
	if !m.live[conv.SessionID] {
		return closedGlyph, closedColour
	}
	switch m.titleColour(it) {
	case waitColour:
		return waitGlyph, waitColour
	case askedColour:
		return askedGlyph, askedColour
	case stuckColour:
		return stuckGlyph, stuckColour
	case amber:
		return busyGlyph, amber
	case doneColour:
		return doneGlyph, doneColour
	}
	return idleGlyph, idleColour
}

// paintTitle colours a title, leaving it as it is for "".
func paintTitle(title, colour string) string {
	if colour == "" {
		return title
	}
	return "\033[" + colour + "m" + title + "\033[0m"
}

// topFoldID is the list's own fold: the closed top-level sessions of the
// rest section (no parent, not pinned) and their trees, when no orchestrator
// is listed (with one, they're in its fold and the rest section is empty),
// behind one "▸ N closed" line at the end of it. Kept in m.openClosed with
// the parents' folds, so it starts closed and ^X C or a click opens it.
const topFoldID = "~top"

// foldsTop turns the list's own fold on; tests whose made-up sessions are
// old and not running turn it off (TestMain), and tree_test.go back on.
var foldsTop = true

// running: c counts as running for the closed folds: open in claude or
// codex, a busy codex subagent or a running subagent row, or it stopped
// within closedCooldown and you haven't read it or are on it (still shown a
// while: stillCooling).
// Like the other helpers sortList calls per session (familyPin,
// subagentAliveRow, waitSignal), it takes a pointer: model is about 29KB,
// and a value receiver copies all of it on every call, which made a sort
// of 760 sessions five times slower (BenchmarkSortList).
func (m *model) running(c transcript.Conversation) bool {
	return m.live[c.SessionID] || codexSubagentBusy(c) || m.subagentAliveRow(c) || isLaunchRow(c) || cloudActive(c) || m.stillCooling(c)
}

// runningNow: c is running right now, for a search's order: open in claude
// or codex, a busy codex subagent or a running subagent row. Unlike running,
// one that just stopped (justClosed) doesn't count.
func (m *model) runningNow(c transcript.Conversation) bool {
	return m.live[c.SessionID] || codexSubagentBusy(c) || m.subagentAliveRow(c)
}

// foldTop moves the rest section's closed families (a top-level session
// and its tree, none of it running) after its open ones, behind the list's
// own fold, as nestFamilies does for a parent's closed sessions: closed, a
// "▸ N closed" line ends the section and they go to m.foldedAway; open, a
// "▾ N closed" heading leads them and a footer ends them, foldPage families
// at a time. Pinned sessions and the orchestrator's tree are left alone, and
// a search folds nothing.
func (m *model) foldTop() {
	m.topFoldEnd = nil
	for i := range m.filtered {
		m.filtered[i].lineBefore = nil
	}
	if m.searching() || !foldsTop {
		return
	}
	start := slices.IndexFunc(m.filtered, func(it listItem) bool { return it.familyState == restSec })
	if start < 0 {
		return
	}
	end := start
	for end < len(m.filtered) && m.filtered[end].familyState == restSec {
		end++
	}
	var open, shut [][2]int // families, as [from, to) in m.filtered
	for i := start; i < end; {
		j := i + 1
		for j < end && m.filtered[j].depth > 0 {
			j++
		}
		closed := !slices.ContainsFunc(m.filtered[i:j], func(it listItem) bool { return m.running(it.conv) })
		if closed {
			shut = append(shut, [2]int{i, j})
		} else {
			open = append(open, [2]int{i, j})
		}
		i = j
	}
	if len(shut) == 0 {
		return
	}
	showing := m.showingClosed(topFoldID)
	shown := 0
	if showing {
		shown = m.foldShownCount(topFoldID, len(shut))
	}
	line := &closedLine{n: len(shut), open: showing, id: topFoldID, top: true, shown: shown}
	// The section becomes its open families, then the closed ones shown, in
	// place (permute, as sortItems does): the folded ones go to the end of
	// it and are cut off, so m.filtered keeps its array and restoreFolded's
	// next append copies nothing.
	order := make([]int, 0, end-start) // m.filtered[start:end]'s new order, as offsets into it
	for _, f := range open {
		for i := f[0]; i < f[1]; i++ {
			order = append(order, i-start)
		}
	}
	opened := len(order)
	for _, f := range shut[:shown] {
		for i := f[0]; i < f[1]; i++ {
			// Its own tree's folds sit inside this one.
			it := &m.filtered[i]
			it.fold = foldWithin(it.fold, line)
			for l := range it.linesAfter {
				it.linesAfter[l].in = foldWithin(it.linesAfter[l].in, line)
			}
			order = append(order, i-start)
		}
	}
	kept := start + len(order)
	for _, f := range shut[shown:] {
		for i := f[0]; i < f[1]; i++ {
			id := m.filtered[i].conv.SessionID
			m.foldedAway = append(m.foldedAway, id)
			m.foldOf[id] = topFoldID
			order = append(order, i-start)
		}
	}
	permute(m.filtered[start:end], order)
	m.filtered = append(m.filtered[:kept], m.filtered[end:]...) // a memmove within the array
	switch at := start + opened; {
	case showing:
		m.filtered[at].lineBefore = line
		last := kept - 1
		footer := *line
		footer.footer, footer.in = true, line // the footer is the fold's last row
		m.filtered[last].linesAfter = append(m.filtered[last].linesAfter, footer)
	case at < len(m.filtered):
		m.filtered[at].lineBefore = line
	default:
		m.topFoldEnd = line
	}
}

// foldWithin puts the fold f, or the outermost one f is in, inside outer, and
// returns the innermost: f, or outer when f is nil.
func foldWithin(f, outer *closedLine) *closedLine {
	if f == nil {
		return outer
	}
	o := f
	for o.in != nil && o != outer {
		o = o.in
	}
	if o != outer {
		o.in = outer
	}
	return f
}

// openFoldsOf opens the folds hiding session id, outermost first, each far
// enough to list it, until find sees it (or it's in none): Tab or a link to
// a closed session shows it rather than saying it isn't listed.
func (m *model) openFoldsOf(id string, find func() int) {
	changed := false
	for range 8 { // a fold per level: trees are at most a few deep
		f, ok := m.foldOf[id]
		if find() >= 0 || !ok {
			break
		}
		if m.openClosed == nil {
			m.openClosed = map[string]bool{}
		}
		if m.foldShown == nil {
			m.foldShown = map[string]int{}
		}
		m.openClosed[f] = true
		m.foldShown[f] = max(m.foldShown[f], len(m.items)) // every page, so it's listed wherever it falls
		changed = true
		m.sortList()
	}
	if changed {
		saveSettings(m.settings())
	}
}
