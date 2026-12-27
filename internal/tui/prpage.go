package tui

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// The PR pane's conversation side (^G, and a PR on ^Y): two sections, one
// over the other. The top one is what the PR is (its title, its facts in two
// columns where they fit, its description) and stays in view; the one below
// is its activity, newest first, which is what the keys scroll.
//
//   - A description longer than its section is cut there, its heading saying
//     how much shows. The wheel over it scrolls it in place, and d opens it:
//     it takes most of the pane and the scrolling keys, until d or Esc.
//   - Where the facts and a few lines of description don't both fit, only the
//     title and the status stay, the other facts following the description.
//   - Nothing being read moves by itself. The line between the sections stays
//     where it was first put for a PR (prSplit), and activity drawn again
//     keeps the entry that was at the top there (keepPlace), the heading
//     saying how many newer ones are above. Only a page asked for shows from
//     its newest (prScreen.follow).

// prPageCache is the page drawn for one key, so a frame redrawn for anything
// else renders no markdown.
type prPageCache struct {
	key     string
	url     string // the PR, "" until its page has been read
	title   []string
	status  []string // the status alone, for a pane with no room for every fact
	facts   []string // every fact, the status among them
	desc    []string
	rest    []string // the facts but the status, to follow the description
	act     []string
	targets map[int]activityTarget
	starts  []int // the activity line each entry starts on
	ids     []string
	// the resolved thread whose own line is on each activity line that has one
	resolved map[int]string
}

// prSplit is how the pane was divided: the rows over the activity's heading,
// and whether every fact is pinned, for one PR at one size.
type prSplit struct {
	key string
	top int
	all bool
}

// pageTop puts the conversation back at its start: the description closed at
// its top, the newest activity first, the pane divided afresh.
func (sc *prScreen) pageTop() {
	sc.descOpen, sc.follow = false, true
	for _, p := range sc.places() {
		p.actCur = 0
		p.pageScroll, p.descScroll, p.newerThan, p.anchor, p.split = 0, 0, "", 0, prSplit{}
		if p.cache != nil {
			p.cache.key, p.cache.url = "", ""
		}
	}
}

// pageParts is the selected PR's page drawn width wide (its last column the
// scrollbar's), kept in prScreen.cache until anything it's drawn from
// changes.
func (m model) pageParts(width int) *prPageCache {
	sc := m.prScr
	var page github.PRPage
	busy := false
	if st := m.prPages[sc.sel]; st != nil {
		page, busy = st.page, st.busy
	}
	key := fmt.Sprint(sc.sel, width, page.Fetched.UnixNano(), page.URL, sc.showResolved, sc.flipped(), m.prsGen, len(m.board), busy, m.boardAt.UnixNano())
	if sc.cache != nil && sc.cache.key == key {
		return sc.cache
	}
	c := m.buildPage(width-1, page, busy)
	c.key = key
	if old := sc.cache; old != nil && old.url != "" && old.url == c.url {
		before := sc.pageScroll
		sc.keepPlace(old, c)
		sc.actCur = c.activityCursor(old, sc.actCur, sc.pageScroll-before)
	}
	sc.anchor = 0
	sc.cache = c
	return c
}

// The visible top and the selected activity can move independently:
// expanding a thread above the cursor moves only the latter. Stay on
// the selected entry even when its body folds down to one line.
func (c *prPageCache) activityCursor(old *prPageCache, at, shift int) int {
	id := old.targets[at].id
	if id == "" {
		return at + shift
	}
	if j := slices.Index(c.ids, id); j >= 0 {
		if i := stopIndex(old.starts, at); i >= 0 {
			line := c.starts[j] + at - old.starts[i]
			if c.targets[line].id == id {
				return line
			}
		}
		return c.starts[j] // the selected line folded away
	}
	// The item disappeared. Leave the cursor on a separator so that a
	// subsequent resolve cannot silently act on the thread that replaced it.
	line := min(max(at+shift, 0), len(c.act)-1)
	for line+1 < len(c.act) && c.targets[line].id != "" {
		line++
	}
	return max(line, 0)
}

// keepPlace moves the activity's scroll from old's lines to c's, so that the
// entry on row anchor stays on it whatever came in, went or changed height
// above it.
func (sc *prScreen) keepPlace(old, c *prPageCache) {
	at := sc.pageScroll + sc.anchor
	i := stopIndex(old.starts, at)
	if i < 0 {
		return
	}
	if j := slices.Index(c.ids, old.ids[i]); j >= 0 {
		end := len(c.act)
		if j+1 < len(c.starts) {
			end = c.starts[j+1]
		}
		sc.pageScroll = max(min(c.starts[j]+at-old.starts[i], end-1)-sc.anchor, 0)
	}
	if sc.newerThan == "" && slices.Index(c.ids, old.ids[0]) > 0 {
		sc.newerThan = old.ids[0]
	}
}

// buildPage draws the page width wide.
func (m model) buildPage(width int, page github.PRPage, busy bool) *prPageCache {
	sc := m.prScr
	c := &prPageCache{}
	p := m.prs[sc.sel]
	open := !p.Final() && p.State != "GONE"
	title := p.Title
	if r, ok := m.boardRow(sc.sel); ok && title == "" {
		title = r.Title
	}
	if title := transcript.CleanText(title); title != "" {
		pieces := wrapPlain(title, width-2)
		spaced := softBreaks(title, pieces)
		for i, l := range pieces {
			l = gutter(" ", "\033[1m"+l+"\033[0m")
			if i > 0 {
				l = softMark(spaced[i]) + l
			}
			c.title = append(c.title, l)
		}
	}
	jobs := p.FailedJobs()
	var cells, rest []factCell
	for _, n := range m.pageNotes(linkItem{url: sc.sel}, p, page, busy) {
		if n.label == "title" || n.label == "pr" { // over this, in the pane's heading
			continue
		}
		n := n
		cell := factCell{ansi.StringWidth(n.label + " " + n.value), func(w int) []string { return n.lines("", w, open) }}
		cells = append(cells, cell)
		if n.label == "status" {
			c.status = append(c.status, factLines([]factCell{cell}, width-2)...)
			for i, job := range jobs {
				j := job
				label := "failing "
				if j.Optional {
					label = "optional failing "
				}
				item := factCell{ansi.StringWidth(label + j.Name), func(w int) []string {
					name := ansi.Truncate(j.Name, max(1, w-len(label)), "…")
					if j.URL != "" {
						name = linkOn + hyperlink(j.URL, name) + linkOff
					}
					return []string{detailDim + label + "\033[39m" + name + "\033[0m"}
				}}
				cells = append(cells, item)
				if i == 0 && len(c.status) < prTitleRows {
					c.status = append(c.status, factLines([]factCell{item}, width-2)...)
				} else {
					rest = append(rest, item)
				}
			}
		} else {
			rest = append(rest, cell)
		}
	}
	link := factCell{len("link ") + ansi.StringWidth(sc.sel), func(w int) []string {
		return []string{detailDim + "link" + detailOff(open) + " " + linkOn + hyperlink(sc.sel, ansi.Truncate(sc.sel, max(w-5, 8), "…")) + linkOff + "\033[0m"}
	}}
	c.facts = factLines(append(cells, link), width-2)
	c.rest = factLines(append(rest, link), width-2)
	if page.URL != sc.sel {
		return c
	}
	c.url = page.URL
	page.Body = prBodyText(page.Body)
	if strings.TrimSpace(page.Body) == "" {
		c.desc = []string{gutter(" ", "\033[90mno description\033[0m")}
	} else {
		for _, l := range bodyLines(page.Body, "", width-2) {
			c.desc = append(c.desc, underGutter(" ", l))
		}
	}
	m.drawActivity(c, page, width)
	return c
}

// factCell is one fact: its width on one line, and its lines in w columns.
type factCell struct {
	width int
	lines func(w int) []string
}

// factColMin is the narrowest a column of facts gets: under it they go one
// under another.
const factColMin = 34

// factLines is facts in w columns: two to a row where both fit whole, in
// order, one too long for a column on rows of its own.
func factLines(cells []factCell, w int) []string {
	col := (w - 3) / 2
	fits := func(c factCell) bool { return col >= factColMin && c.width <= col }
	var out []string
	done := make([]bool, len(cells))
	for i, c := range cells {
		if done[i] {
			continue
		}
		if !fits(c) {
			for j, l := range c.lines(w) {
				l = gutter(" ", l)
				if j > 0 { // the same fact, wrapped
					l = softMark(true) + l
				}
				out = append(out, l)
			}
			continue
		}
		row := gutter(" ", c.lines(col)[0])
		for j := i + 1; j < len(cells); j++ {
			if !done[j] && fits(cells[j]) {
				done[j] = true
				row += strings.Repeat(" ", max(col+3-c.width, 1)) + cells[j].lines(col)[0]
				break
			}
		}
		out = append(out, row)
	}
	return out
}

// prPageView is the page laid out in the pane's rows.
type prPageView struct {
	head     []string // the title, the pinned facts and the description's heading
	desc     []string // the description, and what follows it
	descAt   int
	descRows int
	gap      int // blank rows under it
	actHead  string
	act      []string
	cursor   int // one-based, zero when unfocused
	actAt    int
	actRows  int
}

// top is the rows over the activity's heading.
func (v prPageView) top() int { return len(v.head) + v.descRows + v.gap }

// inTop says whether row is in the top section, not the activity's.
func (v prPageView) inTop(row int) bool { return v.actHead == "" || row < v.top() }

// at is the line shown on row, as drawn, "" for a blank one.
func (v prPageView) at(row int) string {
	pick := func(lines []string, i int) string {
		if i >= 0 && i < len(lines) {
			return cleanLine(lines[i])
		}
		return ""
	}
	switch top := v.top(); {
	case row < len(v.head):
		return pick(v.head, row)
	case row < len(v.head)+v.descRows:
		return pick(v.desc, v.descAt+row-len(v.head))
	case row < top || row > top+v.actRows:
		return ""
	case row == top:
		return v.actHead
	default:
		i := v.actAt + row - top - 1
		line := pick(v.act, i)
		if i+1 == v.cursor {
			return "\033[1;33m▌\033[0m" + ansi.TruncateLeft(line, 1, "")
		}
		return line
	}
}

// parts is the page's sections, top to bottom (prPart).
func (v prPageView) parts() []prPart {
	out := []prPart{fixedPart(v.head...), {name: partDesc, lines: v.desc, at: v.descAt, rows: v.descRows, cur: -1}}
	if v.gap > 0 {
		out = append(out, fixedPart(make([]string, v.gap)...))
	}
	if v.actHead != "" {
		out = append(out, fixedPart(v.actHead), prPart{name: partAct, lines: v.act, at: v.actAt, rows: v.actRows, cur: v.cursor - 1})
	}
	return out
}

// prTitleRows is the most rows the pinned title takes.
const prTitleRows = 2

// pageView lays the selected PR's page out in rows rows, width wide.
//
// The activity keeps two fifths of them, and the description a third, more
// when the activity leaves some over. Opened, the description leaves the
// activity its heading and three rows.
func (m model) pageView(width, rows int) prPageView {
	sc := m.prScr
	c := m.pageParts(width)
	title := c.title
	if len(title) > prTitleRows {
		title = slices.Clone(title[:prTitleRows])
		title[prTitleRows-1] = ansi.Truncate(title[prTitleRows-1], width-4, "") + "…"
	}
	if c.url == "" { // nothing read yet
		sc.descCut = false
		head := append(slices.Clone(c.title), c.facts...)
		head = append(head, "", " \033[90mreading its description and activity…\033[0m")
		return prPageView{head: head[:min(len(head), rows)]}
	}
	roomy := rows >= 24
	v := prPageView{act: c.act}
	if roomy {
		v.gap = 1
	}
	parts := func(all bool) (pinned, desc []string) {
		if all {
			return c.facts, c.desc
		}
		desc = append(slices.Clone(c.desc), "", gutter(" ", "\033[90mdetails\033[0m"))
		if len(c.title) > len(title) { // cut above
			desc = append(desc, c.title...)
		}
		return c.status[:min(len(c.status), prTitleRows)], append(desc, c.rest...)
	}
	avail := rows - max(rows*2/5, 4) // for the top section
	key := fmt.Sprint(sc.sel, width, m.height, sc.descOpen)
	split := sc.split
	if split.key != key {
		few := min(len(c.desc), map[bool]int{true: 5, false: 3}[roomy])
		split = prSplit{key: key, all: len(c.title) <= len(title) && len(title)+len(c.facts)+1+few+v.gap <= avail}
		pinned, desc := parts(split.all)
		over := len(title) + len(pinned) + 1 + v.gap
		most := min(max(rows/3, 3), avail-over)
		most = max(most, rows-over-1-len(c.act)) // rows the activity doesn't need
		if sc.descOpen {
			most = max(rows-over-4, most)
		}
		split.top = over + min(len(desc), max(most, 1))
		sc.split = split
	}
	pinned, desc := parts(split.all)
	v.desc = desc
	top := min(split.top, max(rows-3, 1)) // a comment being written takes its rows from the activity, down to two
	if over := top - 2; len(title)+len(pinned) > over {
		v.gap = 0
		pinned = pinned[:max(min(over-len(title), len(pinned)), 0)]
	}
	v.head = append(append(slices.Clone(title), pinned...), "")
	v.descRows = max(top-len(v.head)-v.gap, 0)
	sc.descCut = len(desc) > v.descRows
	sc.descScroll = min(max(sc.descScroll, 0), max(len(desc)-v.descRows, 0))
	v.descAt = sc.descScroll
	v.head[len(v.head)-1] = m.descHeading(v, width-1)
	v.actRows = max(rows-top-1, 0)
	sc.pageScroll = min(max(sc.pageScroll, 0), max(len(c.act)-v.actRows, 0))
	sc.actCur = max(0, min(sc.actCur, len(c.act)-1))
	if sc.pane && !sc.descOpen && v.actRows > 0 {
		// A reply box or a resize can temporarily leave only two lines.
		// Scroll to the selection instead of changing its review target.
		sc.pageScroll = min(sc.actCur, max(sc.pageScroll, sc.actCur-v.actRows+1))
		v.cursor = sc.actCur + 1
	}
	v.actAt = sc.pageScroll
	v.actHead = m.activityHeading(c, width-1)
	return v
}

// sectionRule is a section's heading, width wide: its name, what's said of
// it, then a line to the edge.
func sectionRule(name, said string, width int) string {
	s := " \033[90m──\033[0m \033[1m" + name + "\033[0m\033[90m" + said
	s = ansi.Truncate(s, width-1, "…")
	return s + " " + strings.Repeat("─", max(width-1-ansi.StringWidth(s), 0)) + "\033[0m"
}

// descHeading is the description's: who wrote it, or while some of it is out
// of view, which lines show and the key that opens or closes it.
func (m model) descHeading(v prPageView, width int) string {
	sc := m.prScr
	said := ""
	cut := len(v.desc) > v.descRows
	switch { // the key first: a narrow pane cuts the end
	case sc.descOpen:
		said = " · \033[0m\033[1md\033[0m\033[90m closes it"
	case cut:
		said = " · \033[0m\033[1md\033[0m\033[90m opens it"
	case m.prPages[sc.sel].page.Author != "":
		said = " · by " + m.prPages[sc.sel].page.Author
	}
	if cut {
		said += fmt.Sprintf(" · lines %d-%d of %d", v.descAt+1, v.descAt+v.descRows, len(v.desc))
	}
	return sectionRule("description", said, width)
}

// activityHeading is the activity's: how many newer entries came in above
// the view, and how many of each it holds.
func (m model) activityHeading(c *prPageCache, width int) string {
	sc := m.prScr
	if sc.pageScroll == 0 {
		sc.newerThan = ""
	}
	said := activitySummary(m.prPages[sc.sel].page)
	if n := slices.Index(c.ids, sc.newerThan); n > 0 {
		newer := fmt.Sprintf(" · \033[0m\033[1;33m%d newer above\033[0m\033[90m", n)
		if sc.pane && !sc.descOpen {
			newer += " (g)"
		}
		said = newer + said
	}
	return sectionRule("activity", said, width)
}

// activitySummary is the order and how many of each there are.
func activitySummary(p github.PRPage) string {
	resolved := 0
	for _, t := range p.Threads {
		if t.Resolved {
			resolved++
		}
	}
	s := fmt.Sprintf(" · newest first · %s · %s · %s", plural(len(p.Comments)+p.MoreComments, "comment"), plural(len(p.Reviews)+p.MoreReviews, "review"), plural(len(p.Threads)+p.MoreThreads, "thread"))
	if resolved > 0 {
		s += fmt.Sprintf(" (%d resolved)", resolved)
	}
	return s
}

// toggleDescription is d: the description opened, or closed again; from the
// diff, back to the conversation first.
func (m *model) toggleDescription() tea.Cmd {
	sc := m.prScr
	sc.follow = false
	var cmd tea.Cmd
	if m.prDiffView {
		cmd = m.flipPRView()
		if sc.descOpen {
			return cmd
		}
	}
	switch {
	case sc.descOpen:
		sc.descOpen = false
	case m.pageParts(m.prPaneWidth()).url == "":
		m.prActNote, m.prActBad = "its description is still being read", false
	case m.pageView(m.prPaneWidth(), m.prBodyRows()).top() == 0 || !sc.descCut:
		if cmd == nil {
			m.prActNote, m.prActBad = "the whole description is on screen", false
		}
	default:
		stats.Record("tui.pr_description", stats.Key)
		sc.descOpen = true
	}
	return cmd
}

// paneRows is the rows of what the right pane's keys scroll: the diff, the
// activity, or the description while it's open.
func (m model) paneRows() int {
	if m.prDiffView {
		return m.prBodyRows()
	}
	v := m.pageView(m.prPaneWidth(), m.prBodyRows())
	if m.prScr.descOpen {
		return max(v.descRows, 2)
	}
	return max(v.actRows, 2)
}

// scrollPage scrolls the conversation n rows: its activity, or the
// description while it's open.
func (m *model) scrollPage(n int) { m.scrollSection(n, m.prScr.descOpen) }

// scrollSection scrolls the description, or the activity, n rows, clamped.
func (m *model) scrollSection(n int, desc bool) {
	sc := m.prScr
	v := m.pageView(m.prPaneWidth(), m.prBodyRows())
	sc.follow = false
	if desc {
		sc.descScroll = min(max(sc.descScroll+n, 0), max(len(v.desc)-v.descRows, 0))
	} else {
		// An explicit scroll moves the selection only as far as needed
		// to keep it on the page being read.
		sc.pageScroll = min(max(sc.pageScroll+n, 0), max(len(v.act)-v.actRows, 0))
		if v.actRows > 0 {
			sc.actCur = max(sc.pageScroll, min(sc.actCur, sc.pageScroll+v.actRows-1))
		}
	}
}

// actEntry is one thing said in a PR's activity, placed by time. id tells it
// from the rest from one read to the next.
type activityTarget struct{ thread, author, body, id string }
type actEntry struct {
	target   activityTarget
	at, id   string
	lines    []string
	resolved string // a resolved thread's key
}

// drawActivity gives c the PR's issue comments, reviews and review threads,
// newest first, each under its author and time. A thread is placed by its
// latest comment and reads oldest first; a resolved one is one folded line
// until t shows them. What wasn't read is older, so it's counted at the end.
func (m model) drawActivity(c *prPageCache, p github.PRPage, width int) {
	var es []actEntry
	body := func(text, pad string) []string {
		var out []string
		for _, l := range bodyLines(text, "", max(width-len(pad)-1, 10)) {
			out = append(out, underGutter(pad, l))
		}
		return out
	}
	head := func(glyph, colour, who, what, at string) string {
		s := gutter(" "+colour+glyph+"\033[0m ", "\033[1m"+who+"\033[0m")
		if what != "" {
			s += " " + colour + what + "\033[0m"
		}
		if w := rfcWhen(at); w != "" {
			s += " \033[90m· " + w + "\033[0m"
		}
		return s
	}
	for _, c := range p.Comments {
		c.Body = prBodyText(c.Body)
		es = append(es, actEntry{target: activityTarget{author: c.Author, body: c.Body}, at: c.At, id: "comment " + c.At + c.Author, lines: append([]string{head("●", "\033[37m", c.Author, "commented", c.At)}, body(c.Body, "   ")...)})
	}
	for _, r := range p.Reviews {
		r.Body = prBodyText(r.Body)
		if r.State == "COMMENTED" && strings.TrimSpace(r.Body) == "" {
			continue // the shell of a review whose comments are its threads
		}
		what, colour := reviewWords(r.State)
		lines := []string{head("◆", colour, r.Author, what, r.At)}
		if strings.TrimSpace(r.Body) != "" {
			lines = append(lines, body(r.Body, "   ")...)
		}
		es = append(es, actEntry{target: activityTarget{author: r.Author, body: r.Body}, at: r.At, id: "review " + r.At + r.Author, lines: lines})
	}
	for _, t := range p.Threads {
		e := actEntry{target: activityTarget{thread: t.Key()}, at: t.LatestAt(), id: "thread " + t.Key(), lines: m.threadLines(t, width)}
		if t.Resolved {
			e.resolved = t.Key()
		}
		es = append(es, e)
	}
	sort.SliceStable(es, func(i, j int) bool { return es[i].at > es[j].at })
	seen := map[string]int{}
	for _, e := range es {
		seen[e.id]++ // one review's comments all have its time
		c.ids = append(c.ids, fmt.Sprint(e.id, " ", seen[e.id]))
		c.starts = append(c.starts, len(c.act))
		if e.resolved != "" {
			if c.resolved == nil {
				c.resolved = map[int]string{}
			}
			c.resolved[len(c.act)] = e.resolved
		}
		if c.targets == nil {
			c.targets = map[int]activityTarget{}
		}
		e.target.id = c.ids[len(c.ids)-1]
		for i := range e.lines {
			c.targets[len(c.act)+i] = e.target
		}
		c.act = append(append(c.act, e.lines...), "")
	}
	for _, more := range []struct {
		n    int
		what string
	}{{p.MoreComments, "comment"}, {p.MoreReviews, "review"}, {p.MoreThreads, "thread"}} {
		if more.n > 0 {
			c.act = append(c.act, fmt.Sprintf(gutter(" ", "\033[90m%s on GitHub: ^X O opens it\033[0m"), strings.Replace(plural(more.n, more.what), " ", " older ", 1)))
		}
	}
	if len(es) == 0 {
		c.act = append(c.act, gutter(" ", "\033[90mnothing said yet\033[0m"))
	}
}
