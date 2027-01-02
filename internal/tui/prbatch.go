package tui

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
)

// Marking ready PRs in ^O's PRs tab, on the PR screen (^G) and on the
// needs-you screen (^Y), and merging the marked ones with one answer. Marks
// (m.prMarks, by address) last while the popup or the screen is open;
// nothing is ever marked but by a key.
// ^X M with marks opens a popup of its own (prBatch): it asks GitHub about
// each (github.PlanMerges), lists what would merge, in order, and what is
// left out, asks y/n, shows the run (github.StartMerges) and then its
// results until dismissed. The merging itself is internal/github's
// (mergebatch.go).

// prPlanMerges is github.PlanMerges; stubbed in tests.
var prPlanMerges = github.PlanMerges

// activeMerges is the run under way, for ccs's exit (finishMerges).
var activeMerges atomic.Pointer[github.MergeRun]

type batchPhase int

const (
	batchPlanning batchPhase = iota // GitHub is being asked about the marked PRs
	batchAsking                     // y merges them
	batchRunning
	batchDone // the results, until dismissed
)

// prBatch is the marked PRs' merge popup.
type prBatch struct {
	phase batchPhase
	urls  []string
	plan  github.MergePlan
	run   *github.MergeRun
	prs   []github.MergeProgress // the run, as last read
	shown time.Time              // when the phase came on screen: a key pressed before then doesn't answer it
	top   int                    // the first line in view
}

type (
	prPlanMsg struct {
		b    *prBatch
		plan github.MergePlan
	}
	prBatchMsg struct{ b *prBatch }
)

// markGlyph is a marked PR's sign, in the column after the cursor's: a
// shape no PR status uses, so it reads without colour.
const markGlyph = "*"

// markCell is the column after the cursor's for u's row.
func (m model) markCell(u string) string {
	if m.prMarks[u] {
		return markGlyph
	}
	return " "
}

// markedText is " (3 marked)", "" with none, saying how many of them the
// filter hides.
func (m model) markedText() string {
	if len(m.prMarks) == 0 {
		return ""
	}
	hidden := ""
	if n := len(m.hiddenMarks()); n > 0 {
		hidden = fmt.Sprintf(", %d hidden", n)
	}
	return fmt.Sprintf(" (%d marked%s)", len(m.prMarks), hidden)
}

// hiddenMarks is the marked PRs a filter hides, which are never merged: what
// ^X M merges is what the user can see marked.
func (m model) hiddenMarks() []string {
	filter := ""
	switch {
	case len(m.prMarks) == 0:
	case m.onScreen():
		filter = m.prScr.filter.Value()
	case m.linksOpen && m.linksTab == tabPRs:
		filter = m.linksInput.Value()
	}
	if strings.TrimSpace(filter) == "" {
		return nil
	}
	shown := map[string]bool{}
	for _, it := range m.markRows() {
		shown[it.url] = true
	}
	var out []string
	for u := range m.prMarks {
		if !shown[u] {
			out = append(out, u)
		}
	}
	slices.Sort(out)
	return out
}

// canMark: PRs can be marked where the user is.
func (m model) canMark() bool {
	if m.linksOpen {
		return m.linksTab == tabPRs
	}
	return m.prScr != nil
}

// markRows is the rows the mark-all key looks at: those shown. None where
// PRs can't be marked.
func (m model) markRows() []linkItem {
	switch {
	case !m.canMark():
		return nil
	case m.onScreen():
		return m.prScreenRows()
	}
	return m.linksShown()
}

// dropMarks forgets the marks as ^O or the PR screen closes, unless the
// needs-you screen is still open under it: they are its marks too.
func (m *model) dropMarks() {
	if m.needs == nil {
		m.prMarks = nil
	}
}

// markPR marks or unmarks the highlighted PR, or says why it can't be.
func (m *model) markPR() {
	u := m.prRow()
	if u == "" {
		return
	}
	if m.prMarks[u] {
		delete(m.prMarks, u)
		return
	}
	name, p := github.PRName(u), m.prs[u]
	if p.State == "" || p.State == "GONE" {
		m.prActNote = name + " can't be marked: it hasn't been looked up yet"
		return
	}
	if ready, why := github.MergeReady(p); !ready {
		m.prActNote = name + " can't be marked: " + why
		return
	}
	stats.Record("tui.pr_mark", stats.Key)
	m.setMark(u)
	if len(p.BlockedBy) > 0 {
		m.prActNote = name + " must merge after " + prNames(p.BlockedBy) + " (ccs depends): it's left out unless that merges with it"
	}
}

func (m *model) setMark(u string) {
	if m.prMarks == nil {
		m.prMarks = map[string]bool{}
	}
	m.prMarks[u] = true
}

// markAllReady marks every ready PR shown, or, with none left to mark,
// unmarks every PR, those a filter hides too. What it did is always on
// screen: the key line's count, else a note.
func (m *model) markAllReady() {
	var ready []string
	for _, it := range m.markRows() {
		if g, _ := m.prs[it.url].Status(); !it.disclosure && g == github.PRReady {
			ready = append(ready, it.url)
		}
	}
	hidden := ""
	if n := len(m.hiddenMarks()); n > 0 {
		hidden = fmt.Sprintf(", %d of them hidden by the filter", n)
	}
	ready = slices.DeleteFunc(ready, func(u string) bool { return m.prMarks[u] })
	switch {
	case len(ready) == 0 && len(m.prMarks) == 0:
		m.prActNote = "none of the PRs shown is ready to merge"
		return
	case len(ready) == 0:
		m.prActNote = countOf(len(m.prMarks), "PR", "PRs") + " unmarked" + hidden
		m.prMarks = nil
		return
	}
	stats.Record("tui.pr_mark_all", stats.Key)
	for _, u := range ready {
		m.setMark(u)
	}
	if hidden != "" { // else the key line says it: ^X M merge 3 marked
		m.prActNote = fmt.Sprintf("%s marked, %d in all%s: ^X M merges those shown, after asking", countOf(len(ready), "PR", "PRs"), len(m.prMarks), hidden)
	}
}

// markHints is the marking keys, for the line over the PR action keys: ""
// while nothing shown can be marked and nothing is.
func (m model) markHints() string {
	n := len(m.prMarks) - len(m.hiddenMarks()) // what ^X M would merge
	can := len(m.prMarks) > 0
	unmarked := false // a ready one isn't marked, as markAllReady counts them
	for _, it := range m.markRows() {
		if ready, _ := github.MergeReady(m.prs[it.url]); !ready || it.disclosure {
			continue
		}
		can = true
		if g, _ := m.prs[it.url].Status(); g == github.PRReady && !m.prMarks[it.url] {
			unmarked = true
		}
	}
	if !can {
		return ""
	}
	mark, all, merge := "space", "^X A", "^X M"
	switch {
	case m.popChord, m.onScreen() && m.chordX:
		all, merge = "A", "M"
	}
	switch {
	case m.onScreen() && m.prScr.pane: // there space reads a page on
		mark = "m"
	case m.onScreen() && m.prScr.filtering && !m.chordX, !m.onScreen() && m.linksInput.Value() != "" && !m.popChord: // space is the filter's
		mark = "^X space"
	}
	what := "mark"
	if m.prMarks[m.prRow()] {
		what = "unmark"
	}
	every := "mark all ready"
	if !unmarked {
		every = "unmark all"
	}
	pairs := []string{mark, what, all, every}
	if m.onScreen() && m.needsSession() { // ^X A is the session's there, and it can't be marked
		if m.prScr.filtering && m.chordX {
			pairs = []string{all, every}
		} else if n == 0 {
			return "" // the rows are worth more to its conversation
		} else {
			pairs = []string{"M", every}
		}
	}
	if n > 0 {
		pairs = append([]string{merge, "merge " + strconv.Itoa(n) + " marked"}, pairs...)
	}
	return "\033[90m" + hints(pairs...) + "\033[0m"
}

// startBatch opens the merge popup for the marked PRs and asks GitHub about
// them.
func (m *model) startBatch() tea.Cmd {
	if len(m.prActing)+len(m.prMergeWaits) > 0 {
		m.prActNote = "a PR action is still running: wait for it to finish"
		return nil
	}
	hidden := m.hiddenMarks()
	if len(hidden) == len(m.prMarks) {
		m.prActNote = "nothing merged: the filter hides " + countOf(len(hidden), "marked PR", "marked PRs") + " (" + prNames(hidden) + "). Clear the filter to merge or unmark " + map[bool]string{true: "it", false: "them"}[len(hidden) == 1]
		return nil
	}
	urls := make([]string, 0, len(m.prMarks))
	add := func(items []linkItem) { // in the order listed
		for _, it := range items {
			if m.prMarks[it.url] && !slices.Contains(urls, it.url) && !slices.Contains(hidden, it.url) {
				urls = append(urls, it.url)
			}
		}
	}
	switch {
	case m.onScreen():
		add(prItems(m.allScreenRows()))
	default:
		add(m.links)
	}
	var rest []string // marked, and gone from the list since: the plan says why
	for u := range m.prMarks {
		if !slices.Contains(urls, u) && !slices.Contains(hidden, u) {
			rest = append(rest, u)
		}
	}
	slices.Sort(rest)
	urls = append(urls, rest...)
	b := &prBatch{urls: urls, shown: time.Now()}
	m.prBatch = b
	return func() tea.Msg {
		plan := prPlanMerges(urls)
		for _, u := range hidden {
			plan.Left = append(plan.Left, github.MergeLeft{URL: u, Why: "marked, but the filter hides it"})
		}
		return prPlanMsg{b, plan}
	}
}

// applyPRPlan shows the question once GitHub has answered, unless the popup
// was closed meanwhile.
func (m *model) applyPRPlan(msg prPlanMsg) {
	if m.prBatch != msg.b {
		return
	}
	b := msg.b
	b.plan, b.phase, b.shown, b.top = msg.plan, batchAsking, time.Now(), 0
}

// batchWait waits for the run's next news.
func batchWait(b *prBatch) tea.Cmd {
	return func() tea.Msg {
		select {
		case <-b.run.Changed():
		case <-b.run.Done():
		}
		return prBatchMsg{b}
	}
}

// applyPRBatch takes in how the run stands.
func (m *model) applyPRBatch(msg prBatchMsg) tea.Cmd {
	b := msg.b
	if m.prBatch != b || b.phase != batchRunning {
		return nil
	}
	ended := false
	select {
	case <-b.run.Done():
		ended = true
	default:
	}
	m.readBatch(b)
	if !ended {
		return batchWait(b)
	}
	activeMerges.CompareAndSwap(b.run, nil)
	b.phase, b.shown, b.top = batchDone, time.Now(), 0
	return nil
}

// readBatch reads how the run stands and keeps GitHub's answer for each PR
// that has ended since the last read, or before the first.
func (m *model) readBatch(b *prBatch) {
	was := b.prs
	b.prs = b.run.Progress()
	for i, p := range b.prs {
		if p.State.Ended() && p.InfoOK && (was == nil || !was[i].State.Ended()) {
			m.takeActInfo(p.URL, p.Info)
		}
	}
}

// batchKey takes every key while the merge popup is open.
func (m model) batchKey(k string) (tea.Model, tea.Cmd) {
	b := m.prBatch
	if k == "ctrl+c" { // finishMerges waits for what is merging now
		m.quitting = true
		return m, tea.Quit
	}
	switch k {
	case "up", "ctrl+p", "k":
		m.scrollBatch(-1)
		return m, nil
	case "down", "ctrl+n", "j":
		m.scrollBatch(1)
		return m, nil
	case "pgup":
		m.scrollBatch(-m.batchView().room)
		return m, nil
	case "pgdown", " ":
		m.scrollBatch(m.batchView().room)
		return m, nil
	}
	early := time.Since(b.shown) < updateKeyGrace
	switch b.phase {
	case batchPlanning:
		if k == "esc" || k == "n" {
			m.prBatch = nil
		}
	case batchAsking:
		switch {
		case k == "esc" || k == "n" || k == "N":
			m.prBatch = nil // the marks stay, to change them
		case (k == "y" || k == "Y") && !early && len(b.plan.PRs) > 0:
			if !m.batchView().atEnd() {
				m.scrollBatch(m.batchView().room)
				return m, nil
			}
			stats.Record("tui.pr_merge_marked", stats.Key)
			for _, u := range b.urls { // one the filter hid stays marked
				delete(m.prMarks, u)
			}
			b.run = github.StartMerges(b.plan, prActMax)
			activeMerges.Store(b.run)
			m.readBatch(b)
			b.phase, b.shown, b.top = batchRunning, time.Now(), 0
			return m, batchWait(b)
		}
	case batchRunning:
		if k == "esc" {
			b.run.Stop()
		}
	case batchDone:
		if (k == "esc" || k == "enter") && !early { // not the esc meant to stop it
			m.prBatch = nil
		}
	}
	return m, nil
}

// scrollBatch moves the popup's view n lines, within its text.
func (m *model) scrollBatch(n int) {
	v := m.batchView()
	m.prBatch.top = max(min(v.top+n, len(v.lines)-v.room), 0)
}

// batchLayout is the popup as laid out: its heading, its text, of which
// room lines from top are in view, and its foot.
type batchLayout struct {
	width             int
	head, lines, foot []string
	top, room         int
}

func (v batchLayout) atEnd() bool { return v.top+v.room >= len(v.lines) }

func (m model) batchView() batchLayout {
	b := m.prBatch
	v := batchLayout{width: max(min(m.width-8, 100), 16)}
	title, lines, keys := m.batchText(b, v.width)
	v.head, v.lines = wrapIndent("", "\033[1m", title, v.width), lines
	// Two lines for the border, one each side of the text, one of position,
	// and one of the screen kept above and below.
	lay := func(keys []string) {
		v.foot = wrapHints(v.width, keys...)
		v.room = max(m.height-7-len(v.head)-len(v.foot), 1)
		v.top = max(min(b.top, len(v.lines)-v.room), 0)
	}
	lay(keys)
	if len(v.lines) > v.room {
		if b.phase == batchAsking && len(b.plan.PRs) > 0 {
			keys[1] = "show the rest"
			lay(append(slices.Clone(keys), "↑↓ pgup/dn", "scroll"))
			if v.atEnd() {
				keys[1] = "merge them"
			}
		}
		lay(append(keys, "↑↓ pgup/dn", "scroll"))
	}
	return v
}

// batchText is the popup's title, text and keys in its phase.
func (m model) batchText(b *prBatch, width int) (title string, lines, keys []string) {
	entry := func(lead, style, text string) { lines = append(lines, wrapIndent(lead, style, text, width)...) }
	prs := func(n int) string {
		if n == 1 {
			return "1 PR"
		}
		return strconv.Itoa(n) + " PRs"
	}
	left := func() {
		if len(b.plan.Left) == 0 {
			return
		}
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		entry("", "\033[1m", "Left out:")
		for _, l := range b.plan.Left {
			entry("- ", "", github.PRName(l.URL)+": "+l.Why)
		}
	}
	switch b.phase {
	case batchPlanning:
		return "Merge " + prs(len(b.urls)) + "?", []string{"\033[90m" + ansi.Truncate("asking GitHub about them…", width, "…") + "\033[0m"}, []string{keyEsc, "cancel"}
	case batchAsking:
		if len(b.plan.PRs) == 0 {
			left()
			return "None of the marked PRs can be merged now", lines, []string{keyEsc, "close"}
		}
		for i, p := range b.plan.PRs {
			text := github.PRName(p.URL) + " into " + p.Base
			if len(p.After) > 0 {
				text += ", after " + prNames(p.After)
			}
			lead := fmt.Sprintf("%*d. ", len(strconv.Itoa(len(b.plan.PRs))), i+1)
			entry(lead, "\033[1m", text)
			entry(strings.Repeat(" ", len(lead)), "", github.ShortTitle(github.PRInfo{Title: p.Title}))
			if len(p.Optional) > 0 {
				entry(strings.Repeat(" ", len(lead)), "\033[33m", "optional checks failing: "+strings.Join(p.Optional, ", "))
			}
		}
		left()
		return "Merge " + prs(len(b.plan.PRs)) + ", each with a merge commit?", lines, []string{"y", "merge them", "n/" + keyEsc, "cancel"}
	case batchRunning:
		ended := 0
		for _, p := range b.prs {
			if p.State.Ended() {
				ended++
			}
			entry(batchLine(p))
		}
		title = fmt.Sprintf("Merging %s: %d done", prs(len(b.prs)), ended)
		if b.run.Stopping() {
			return title + ", stopping after what is merging now", lines, []string{"^C", "quit"}
		}
		return title, lines, []string{keyEsc, "stop the rest"}
	}
	counts := map[github.MergeState]int{}
	for _, p := range b.prs {
		counts[p.State]++
	}
	title = prs(counts[github.MergeMerged]) + " merged"
	if n := counts[github.MergeInQueue]; n > 0 {
		title += fmt.Sprintf(", %d queued to merge", n)
	}
	if n := counts[github.MergePending]; n > 0 {
		title += fmt.Sprintf(", %d still merging", n)
	}
	if n := counts[github.MergeFailed]; n > 0 {
		title += fmt.Sprintf(", %d failed", n)
	}
	if n := counts[github.MergeSkipped] + len(b.plan.Left); n > 0 {
		title += fmt.Sprintf(", %d skipped", n)
	}
	for _, s := range []github.MergeState{github.MergeFailed, github.MergeSkipped, github.MergePending} {
		for _, p := range b.prs {
			if p.State == s {
				entry(batchLine(p))
			}
		}
	}
	for _, l := range b.plan.Left {
		entry("- ", "", github.PRName(l.URL)+" left out: "+l.Why)
	}
	for _, s := range []github.MergeState{github.MergeInQueue, github.MergeMerged} {
		for _, p := range b.prs {
			if p.State == s {
				entry(batchLine(p))
			}
		}
	}
	return title, lines, []string{keyEnter + "/" + keyEsc, "close"}
}

// batchLine is one PR of a run: its lead, style and text for wrapIndent.
// The words say how it went; the colour only repeats them.
func batchLine(p github.MergeProgress) (lead, style, text string) {
	name := github.PRName(p.URL)
	switch p.State {
	case github.MergeChecking:
		return "› ", "", name + ": asking GitHub again…"
	case github.MergeMerging:
		return "› ", "\033[1m", name + ": merging…"
	case github.MergeMerged, github.MergeInQueue:
		lead, style, text = "✓ ", "\033[32m", name+" merged"
		if p.State == github.MergeInQueue {
			lead, style, text = "◷ ", "\033[33m", name+" queued to merge: GitHub merges it once the queue's checks pass"
		}
		if len(p.Told) > 0 {
			text += "; told " + strings.Join(p.Told, ", ")
		}
		if len(p.TellErr) > 0 {
			text += "; couldn't tell " + strings.Join(p.TellErr, "; ")
		}
		return lead, style, text
	case github.MergePending:
		return "◷ ", "\033[33m", name + ": " + p.Why
	case github.MergeSkipped:
		return "- ", "\033[33m", name + " skipped: " + p.Why
	case github.MergeFailed:
		return "✗ ", "\033[31m", name + " failed: " + p.Why
	}
	return "  ", "\033[90m", name + ": waiting its turn"
}

// batchPopup draws the merge popup.
func (m model) batchPopup() string {
	v := m.batchView()
	end := min(v.top+v.room, len(v.lines))
	body := append(slices.Clone(v.head), "")
	body = append(body, v.lines[v.top:end]...)
	if len(v.lines) > v.room {
		body = append(body, "\033[90m"+ansi.Truncate(fmt.Sprintf("lines %d-%d of %d", v.top+1, end, len(v.lines)), v.width, "…")+"\033[0m")
	} else {
		body = append(body, "")
	}
	body = append(body, v.foot...)
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(palAccent).
		Padding(0, 1).
		Width(v.width + 2).
		Render(strings.Join(body, "\n"))
	return borderBar(box, 1+len(v.head)+1, len(v.lines), v.top, end-v.top)
}

// wrapHints is hints over as many lines of width as it needs, no pair split.
func wrapHints(width int, pairs ...string) []string {
	var rows []string
	for i := 0; i+1 < len(pairs); i += 2 {
		h := hints(pairs[i], pairs[i+1])
		if n := len(rows) - 1; n >= 0 && ansi.StringWidth(rows[n])+2+ansi.StringWidth(h) <= width {
			rows[n] += "  " + h
			continue
		}
		rows = append(rows, h)
	}
	for i, r := range rows {
		rows[i] = "\033[90m" + ansi.Truncate(r, width, "…") + "\033[0m"
	}
	return rows
}

// batchBlocker is why a restart into an update must wait for the merge
// popup, "" when it's closed.
func (m model) batchBlocker() string {
	switch {
	case m.prBatch == nil:
		return ""
	case m.prBatch.phase == batchRunning:
		return "PRs are being merged"
	}
	return "a merge of marked PRs is open"
}

// finishMerges, as ccs exits for whatever reason: PRs whose merge hasn't
// started are left alone, and the ones gh is merging now are waited for, so
// each outcome is known, logged and said here.
func finishMerges() {
	run := activeMerges.Swap(nil)
	if run == nil {
		return
	}
	select {
	case <-run.Done():
	default:
		run.Stop()
		fmt.Fprintln(os.Stderr, "Finishing the PR merge under way...")
		state.LogActivity("merging PRs: ccs is exiting: finishing what is merging, leaving the rest")
		<-run.Done()
	}
	for _, p := range run.Progress() {
		_, _, text := batchLine(p)
		fmt.Fprintln(os.Stderr, text)
	}
}
