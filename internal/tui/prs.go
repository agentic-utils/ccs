package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// prsOf is a session's PRs, its subagents' included (github.PRsOf); tests
// count it.
var prsOf = github.PRsOf

// A session's PRs are the ones Claude Code itself links to it: a "pr-link"
// record each time a gh command in the session touches a PR (create, view,
// checks, merge...), the same record behind Claude Code's own PR badge.
// Claude Code writes none for a PR named only through shell variables (a
// loop over repos) or for its subagents, so the PRs gh pr create and merge
// print count too, in the session and its subagents (prsOf).

// GitHub's colours: green ready, amber waiting, grey draft, red to fix or
// closed, purple merged.
const prPurple = github.Purple

// The marks and their colours are github's, which ccs prs draws with too.
const prDraft = github.PRDraft

func prMark(group int) (glyph, colour string) { return github.PRMark(group) }

// sessionPRs is conv's PRs in github.OrderRank's order (ready, needs you,
// review required, the rest waiting, drafts, then merged and closed),
// otherwise in the order the session first touched them; one it holds under
// two addresses once (repeatsPR).
func (m model) sessionPRs(conv transcript.Conversation) []string {
	var urls []string
	all := prsOf(conv)
	for i, u := range all {
		if !m.repeatsPR(all, i) {
			urls = append(urls, u)
		}
	}
	m.sortPRs(urls)
	return urls
}

// sortPRs orders urls by github.OrderRank, stably.
func (m model) sortPRs(urls []string) {
	slices.SortStableFunc(urls, func(a, b string) int {
		return m.prs[a].Rank() - m.prs[b].Rank()
	})
}

// prGroup is p's group for its mark and count: GitHub's, or prDraft for an
// open draft.
func prGroup(p github.PRInfo) int { return github.PRGroup(p) }

// prCounts is how many of conv's PRs are in each group (prReady…prClosed,
// then prDraft); one GitHub can't find isn't counted.
func (m model) prCounts(conv transcript.Conversation) (n [prDraft + 1]int) {
	urls := prsOf(conv)
	for i, u := range urls {
		if s := m.prs[u].State; s == "" || s == "GONE" { // not looked up yet, or not found
			continue
		}
		if m.repeatsPR(urls, i) {
			continue
		}
		n[prGroup(m.prs[u])]++
	}
	return
}

// prCell is a session's PR counts: "✓1 ✗1 ◷1 ◇1 +3" (ready, needing you,
// waiting, draft, merged; closed ones are in the preview's PR lines and ^O),
// "" when there are none. Every count has its glyph (the ? help lists them,
// legendLines). Plain or coloured.
func (m model) prCell(conv transcript.Conversation, coloured bool) string {
	return prCountText(m.prCounts(conv), coloured)
}

// prCountText is counts by group as the PRS column writes them: "✓1 ✗1 ◷1
// ◇1 +3", coloured or plain, "" when all are zero.
func prCountText(n [prDraft + 1]int, coloured bool) string {
	var parts []string
	add := func(n int, glyph, colour string) {
		if n == 0 {
			return
		}
		s := fmt.Sprintf("%s%d", glyph, n)
		if coloured {
			s = "\033[" + colour + "m" + s + "\033[0m"
		}
		parts = append(parts, s)
	}
	for _, g := range []int{github.PRReady, github.PRFix, github.PRWaiting, prDraft, github.PRMerged} {
		glyph, colour := prMark(g)
		add(n[g], glyph, colour)
	}
	return strings.Join(parts, " ")
}

// prLines is the preview header's PRs, width wide: one line, a link, for each
// open PR (at most limit), then one line counting the open ones left out and,
// with counts, the merged and closed (and a failed lookup), and the
// children's PRs counted (childPRLine). Without counts (the hidden-details
// header, whose summary already counts them) that line shows only when open
// PRs were left out, and the children's line not at all.
func (m model) prLines(conv transcript.Conversation, width, limit int, counts bool) []string {
	urls := m.sessionPRs(conv)
	kids := ""
	if counts {
		kids = m.childPRLine(conv)
	}
	if len(urls) == 0 && kids == "" {
		return nil
	}
	var lines []string
	merged, closed, gone := 0, 0, 0
	for _, u := range urls {
		switch g, _ := m.prs[u].Status(); {
		case g == github.PRMerged:
			merged++
		case m.prs[u].State == "GONE":
			gone++
		case g == github.PRClosed:
			closed++
		case len(lines) < limit:
			lines = append(lines, m.prLine(u))
		}
	}
	var rest []string
	if more := len(urls) - merged - closed - gone - len(lines); more > 0 {
		rest = append(rest, fmt.Sprintf("+%d more open", more))
	}
	if !counts {
		merged, closed, gone = 0, 0, 0
	}
	if merged > 0 {
		rest = append(rest, fmt.Sprintf("\033[%sm%d merged\033[90m", prPurple, merged))
	}
	if closed > 0 {
		rest = append(rest, fmt.Sprintf("\033[31m%d closed\033[90m", closed))
	}
	if gone > 0 {
		rest = append(rest, fmt.Sprintf("%d not found", gone))
	}
	if len(rest) > 0 {
		lines = append(lines, "\033[90m"+strings.Join(rest, " · ")+" · ^O all\033[0m")
	}
	if kids != "" {
		lines = append(lines, kids)
	}
	if counts && m.prErr != "" && slices.ContainsFunc(urls, func(u string) bool { return m.prs[u].State == "" }) {
		lines = append(lines, "\033[90mcouldn't ask GitHub: "+m.prErr+"\033[0m")
	}
	for i, l := range lines {
		lead := "         "
		if i == 0 {
			lead = "\033[1;33mPRs:\033[0m     "
		}
		lines[i] = ansi.Truncate(lead+l, max(width, 20), "…") + "\033[0m"
	}
	return lines
}

// prWhy is p's status as words. One not looked up yet says why when it
// can't be: no gh, or GitHub rate-limiting the lookups (never "checking…"
// then, which would stay up for as long as the backoff). One looked up
// before keeps its last known status, with when it was known if that's
// from an earlier run or a stale watcher (AsOf), until a fresh answer lands.
func (m model) prWhy(p github.PRInfo) string {
	_, why := p.Status()
	switch {
	case p.State != "" && !p.AsOf.IsZero() && !p.Final():
		why += " · as of " + asOfText(p.AsOf, time.Now())
	case p.State != "":
	case m.fetchPRs == nil:
		why = "needs gh to look it up"
	case m.prLimit.After(time.Now()):
		why = "GitHub rate-limited until " + m.prLimit.Local().Format("15:04")
	}
	return why
}

// prLine is one PR: "✓ ccs#113 title · ready to merge", the number a link and
// the status short (prShort), as ^O's rows have it.
func (m model) prLine(u string) string {
	p := m.prs[u]
	why := m.prShort(u, p)
	glyph, colour := prLook(p)
	note := p.OptionalNote()
	if note != "" {
		note = "\033[90m · " + note + "\033[0m"
	}
	return "\033[" + colour + "m" + glyph + "\033[0m " + hyperlink(u, github.PRName(u)) + " " + github.ShortTitle(p) + " \033[" + colour + "m· " + why + "\033[0m" + note
}

// prLinks is conv's PRs for the ^O popup, in the order the header lists them.
// Their text is filled in as the popup draws (prRowLines), so a lookup that
// lands while it's open shows. The order is as things stood when the popup
// opened: a status that changes meanwhile changes its row where it is, never
// moving one from under the cursor.
//
// The open ones come first, conv's own then its children's, each child's
// under a heading naming it (linkItem.group): the children with a PR that is
// ready or needs something first, those with only drafts last, the most
// recently active first among equals; then, under a "done" heading, conv's own merged, closed and
// not-found PRs. The children's done PRs aren't listed: a tree's history
// runs to hundreds, and each child's own ^O lists its own.
func (m model) prLinks(conv transcript.Conversation) []linkItem {
	var open, done []linkItem
	for _, u := range m.sessionPRs(conv) {
		if prDone(m.prs[u]) {
			done = append(done, linkItem{url: u, section: prDoneSection})
		} else {
			open = append(open, linkItem{url: u})
		}
	}
	var kids []childPRGroup
	for _, g := range m.childPRs(conv) {
		g.urls = slices.DeleteFunc(slices.Clone(g.urls), func(u string) bool { return prDone(m.prs[u]) })
		if len(g.urls) > 0 {
			kids = append(kids, g)
		}
	}
	slices.SortStableFunc(kids, func(a, b childPRGroup) int { return m.childRank(a) - m.childRank(b) })
	for _, g := range kids {
		for _, u := range g.urls {
			open = append(open, linkItem{url: u, from: g.name, group: g.name, groupN: len(g.urls)})
		}
	}
	return append(open, done...)
}

// childRank is where a child's open PRs go in ^O: 0 with one to act on
// (ready, or needing something), 2 with only drafts, else 1.
func (m model) childRank(g childPRGroup) int {
	rank := 2
	for _, u := range g.urls {
		switch prGroup(m.prs[u]) {
		case github.PRReady, github.PRFix:
			return 0
		case prDraft:
		default:
			rank = 1
		}
	}
	return rank
}

// childPRName is what a child's PRs are grouped under and headed by: its
// name in full, on one line (an unnamed session's is its first message).
func childPRName(c transcript.Conversation) string {
	return transcript.Truncate(transcript.GetTopic(c), linksMaxWidth)
}

// prDoneSection is the heading over the ^O PRs tab's merged and closed rows.
const prDoneSection = "done"

// prDone: p is merged, closed or not found. One not looked up yet may be
// open, so it isn't.
func prDone(p github.PRInfo) bool {
	g, _ := p.Status()
	return p.State == "GONE" || g == github.PRMerged || g == github.PRClosed
}

// prOpenCount is the PRs tab's count: its open rows that GitHub has
// answered for, as the summary line's PR counts take only those (prCounts).
func (m model) prOpenCount(items []linkItem) int {
	n := 0
	for _, l := range items {
		if p := m.prs[l.url]; p.State != "" && !prDone(p) {
			n++
		}
	}
	return n
}

// childPRGroup is one child's PRs in its parent's preview and ^O: every
// session with that name (a /clear makes a new one) below the parent.
type childPRGroup struct {
	name string
	urls []string
}

// childPRs is the PRs of the sessions below conv in the launch records
// (descendantIDs: its children, theirs...), grouped by the child's name,
// the most recently active first, each group's PRs in sessionPRs' order.
// Each PR is listed once, under the newest child that touched it, and none
// conv lists itself. Kept in m.kidPRs (childPRsFor), so a frame or an
// Update never walks the tree.
func (m model) childPRs(conv transcript.Conversation) []childPRGroup {
	if m.kidPRs == nil {
		return m.sortChildPRs(m.buildChildPRs(conv), prsOf(conv))
	}
	return m.childPRsFor(conv).sorted
}

// childPRCache memoises childPRs, childPRURLs and childPRLine for one
// session (the selected one: its preview header, ^O and the PR lookups ask).
// Working them out walks every session below it and asks each for its PRs,
// which reads their subagents' transcripts once github's own cache has
// gone stale, and the header asks on every frame and every Update; so the
// walk is done again only when the rows (listGen, gen), the launch records
// (launchGen) or what github.PRsOf adds to any session (github.PRsGen)
// have changed, and the sorting and counting only when m.prs has (prsGen).
type childPRCache struct {
	tree   childTreeKey
	walked bool
	groups []childPRGroup // as the walk found them, before sorting by status
	prsGen int            // m.prsGen sorted is for
	sorted []childPRGroup
	urls   []string // sorted's PRs in order (childPRURLs)
	line   string   // childPRLine
	ready  bool     // sorted, urls and line are for groups and prsGen
	walks  int      // how often the tree was walked, for tests
}

// childTreeKey is what a walk of the tree below a session depends on.
type childTreeKey struct {
	id                 string
	list, gen, launchG int
	prs                uint64
}

// childPRsFor is m.kidPRs brought up to date for conv.
func (m model) childPRsFor(conv transcript.Conversation) *childPRCache {
	c := m.kidPRs
	k := childTreeKey{conv.SessionID, m.listGen, m.gen, m.launchGen, github.PRsGen()}
	if !c.walked || c.tree != k {
		c.groups = m.buildChildPRs(conv)
		c.tree, c.walked, c.ready = k, true, false
		c.walks++ // a walk that read a session's subagents afresh moves PRsGen, so the next ask walks once more
	}
	if !c.ready || c.prsGen != m.prsGen {
		c.sorted = m.sortChildPRs(c.groups, prsOf(conv))
		c.urls = nil
		for _, g := range c.sorted {
			c.urls = append(c.urls, g.urls...)
		}
		c.line = m.childPRLineOf(c.urls)
		c.prsGen, c.ready = m.prsGen, true
	}
	return c
}

// buildChildPRs walks the tree below conv for childPRs, its groups' PRs in
// the order each child lists them.
func (m model) buildChildPRs(conv transcript.Conversation) []childPRGroup {
	if conv.Kind == transcript.KindSubagent {
		return nil
	}
	ids := m.descendantIDs(conv.SessionID)
	if len(ids) == 0 {
		return nil
	}
	below := make(map[string]bool, len(ids))
	for _, id := range ids {
		below[id] = true
	}
	var kids []transcript.Conversation
	for _, it := range m.items {
		if below[it.conv.SessionID] {
			kids = append(kids, it.conv)
		}
	}
	slices.SortStableFunc(kids, func(a, b transcript.Conversation) int {
		return strings.Compare(b.LastTimestamp, a.LastTimestamp)
	})
	seen := map[string]bool{}
	for _, u := range prsOf(conv) {
		seen[u] = true
	}
	var out []childPRGroup
	at := map[string]int{}
	for _, c := range kids {
		name := childPRName(c)
		for _, u := range prsOf(c) {
			if seen[u] {
				continue
			}
			seen[u] = true
			i, ok := at[name]
			if !ok {
				i = len(out)
				at[name] = i
				out = append(out, childPRGroup{name: name})
			}
			out[i].urls = append(out[i].urls, u)
		}
	}
	return out
}

// sortChildPRs is groups with each one's PRs in sessionPRs' order (by
// status), copied so the walk's answer stays as it was, without those that
// own or a group before it holds under another address (repeatsPR). That
// takes knowing when each was opened, so it is done here, not in the walk.
func (m model) sortChildPRs(groups []childPRGroup, own []string) []childPRGroup {
	var out []childPRGroup
	all := slices.Clone(own)
	for _, g := range groups {
		var urls []string
		for _, u := range g.urls {
			all = append(all, u)
			if !m.repeatsPR(all, len(all)-1) {
				urls = append(urls, u)
			}
		}
		if len(urls) > 0 {
			m.sortPRs(urls)
			out = append(out, childPRGroup{name: g.name, urls: urls})
		}
	}
	return out
}

// childPRURLs is every PR childPRs lists for conv, in its order.
func (m model) childPRURLs(conv transcript.Conversation) []string {
	if m.kidPRs != nil {
		return m.childPRsFor(conv).urls
	}
	var out []string
	for _, g := range m.childPRs(conv) {
		out = append(out, g.urls...)
	}
	return out
}

// childPRLine is the preview's dim line counting conv's children's PRs by
// group, as the PRS column does: "children: ✓2 ✗1 ◷3 · ^O open", with the
// ones not looked up yet counted apart. "" when no child has any.
func (m model) childPRLine(conv transcript.Conversation) string {
	if m.kidPRs != nil {
		return m.childPRsFor(conv).line
	}
	return m.childPRLineOf(m.childPRURLs(conv))
}

// childPRLineOf is childPRLine for the children's PRs urls.
func (m model) childPRLineOf(urls []string) string {
	if len(urls) == 0 {
		return ""
	}
	var n [prDraft + 1]int
	unknown := 0
	for _, u := range urls {
		switch s := m.prs[u].State; s {
		case "":
			unknown++
		case "GONE": // not found: left out, as prCounts does
		default:
			n[prGroup(m.prs[u])]++
		}
	}
	parts := []string{"children:"}
	if c := prCountText(n, true); c != "" {
		parts = append(parts, strings.ReplaceAll(c, "\033[0m", "\033[90m"))
	}
	if unknown > 0 {
		s := fmt.Sprintf("%d not looked up yet", unknown)
		if m.prLimit.After(time.Now()) {
			s += ": GitHub rate-limited until " + m.prLimit.Local().Format("15:04")
		}
		parts = append(parts, s)
	}
	if len(parts) == 1 { // only ones GitHub can't find
		return ""
	}
	hint := ""
	if unknown+n[github.PRReady]+n[github.PRFix]+n[github.PRWaiting]+n[prDraft] > 0 {
		hint = " · ^O open" // ^O lists the children's open PRs, never their merged or closed (prLinks)
	}
	return "\033[90m" + strings.Join(parts, " ") + hint + "\033[0m"
}

// prLinkText is everything about a PR in one line, its status and title in
// full: what the ^O popup's filter matches (prSearchText). Its row is
// prRowLines.
func (m model) prLinkText(u string) string {
	p := m.prs[u]
	why := m.prWhyFor(u, p)
	glyph, colour := prLook(p)
	return "\033[" + colour + "m" + glyph + "\033[39m " + github.PRName(u) + " \033[" + colour + "m" + why + "\033[39m · " + transcript.CleanText(p.Title)
}

// prScope is how far back a session's open PRs are kept up to date; older
// sessions are looked up when selected.
const prScope = 7 * 24 * time.Hour

// roundTrigger says why a round started: why (startup, ^R) when set, else
// "after a refusal" when the last lookup was rate-limited until a time now
// past (prLimit is cleared only by the next answer), else the schedule.
func roundTrigger(why string, limit, now time.Time) string {
	switch {
	case why != "":
		return why
	case !limit.IsZero() && !limit.After(now):
		return "after a refusal"
	}
	return "schedule"
}

// roundLogEvery: a scheduled round of one batch is logged at most this
// often; any other round, a bigger one, or a selection asking about
// roundLogSelected PRs or more, every time. About 4 lines an hour when all
// is quiet.
const (
	roundLogEvery    = 15 * time.Minute
	roundLogSelected = 10
)

// logRound writes a PR lookup round to the activity log: what started it,
// how many PRs and how many requests (each a GraphQL call of up to
// github.PRBatch PRs). So a burst of lookups can be traced to its cause.
func (m *model) logRound(trigger string, prs, batches int) {
	now := time.Now()
	if trigger == "schedule" && batches <= 1 && now.Sub(m.prLogged) < roundLogEvery {
		return
	}
	m.prLogged = now
	state.LogActivity("pr lookups: %s round: %d PRs in %d requests", trigger, prs, batches)
}

type prDoneMsg struct {
	infos map[string]github.PRInfo
	err   error
	round bool // from the minute's round, not the selected session's own request
}

// prParallel is how many of a round's requests run at once.
const prParallel = 4

// prCmd asks GitHub about PRs. Landing on a session refreshes its open PRs, in
// a request of their own that never waits behind a round, and any PR not looked
// up yet is asked about the same way; so does each new round while it stays
// selected. That request asks GitHub itself about any open PR the watcher
// hasn't read within github.LandingFresh (fetchPRsFresh), so a merge the
// watcher hasn't caught up with shows within a round. Once a
// minute (prNext, after the last round has finished) a round asks about every
// PR not yet merged or closed of the sessions that are live, active within
// prScope or selected, prBatch at a time, prParallel requests at once, each
// shown as it lands. Merged and closed PRs never change, so they're asked once.
func (m *model) prCmd() tea.Cmd {
	if m.fetchPRs == nil {
		return nil
	}
	var cmds []tea.Cmd
	fetch := func(f func([]string) (map[string]github.PRInfo, error), urls []string, round bool) tea.Cmd {
		return func() tea.Msg {
			infos, err := f(urls)
			return prDoneMsg{infos, err, round}
		}
	}
	newRound := false
	due := func(p github.PRInfo) bool {
		return !p.Final() || p.State == "CLOSED" && time.Since(p.KnownAt()) >= github.EndCheckEvery
	}
	if m.prRound == 0 && len(m.prQueue) == 0 && time.Now().After(m.prNext) {
		newRound = true
		m.prNext, m.prSelAsked = time.Now().Add(transcript.RefreshInterval), map[string]bool{} // failures are retried once a round
		cutoff := time.Now().Add(-prScope).UTC().Format(time.RFC3339)
		selected := ""
		if len(m.filtered) > 0 {
			selected = m.filtered[m.cursor].conv.SessionID
		}
		var urls []string
		seen := map[string]bool{}
		add := func(us []string) {
			for _, u := range us {
				if !seen[u] && due(m.prs[u]) {
					seen[u] = true
					urls = append(urls, u)
				}
			}
		}
		for _, it := range m.items {
			if !m.live[it.conv.SessionID] && it.conv.LastTimestamp < cutoff && it.conv.SessionID != selected {
				continue
			}
			add(prsOf(it.conv))
		}
		if len(m.filtered) > 0 { // the selected session's children's, which its preview counts
			add(m.childPRURLs(m.filtered[m.cursor].conv))
		}
		for i := 0; i < len(urls); i += github.PRBatch {
			m.prQueue = append(m.prQueue, urls[i:min(i+github.PRBatch, len(urls))])
		}
		m.logRound(roundTrigger(m.prTrigger, m.prLimit, time.Now()), len(urls), len(m.prQueue))
		m.prTrigger = ""
	}
	if !m.prSelBusy && len(m.filtered) > 0 && m.previewSettled() { // not for each session scrolled past
		conv := m.filtered[m.cursor].conv
		landed := m.prSelected != conv.SessionID // just selected: its open PRs are refreshed once
		m.prSelected = conv.SessionID
		var urls []string
		for _, u := range prsOf(conv) {
			p, have := m.prs[u]
			if (((landed || newRound) && due(p)) || (!have && !m.prSelAsked[u])) && len(urls) < github.PRBatch {
				urls = append(urls, u)
				m.prSelAsked[u] = true
			}
		}
		// Its children's PRs not looked up yet go in the same request (the
		// minute's round keeps them fresh), so its preview's count fills in.
		for _, u := range m.childPRURLs(conv) {
			if _, have := m.prs[u]; !have && !m.prSelAsked[u] && len(urls) < github.PRBatch {
				urls = append(urls, u)
				m.prSelAsked[u] = true
			}
		}
		if len(urls) > 0 {
			if len(urls) >= roundLogSelected {
				m.logRound("selection", len(urls), 1)
			}
			for i, batch := range m.prQueue {
				m.prQueue[i] = slices.DeleteFunc(batch, func(u string) bool { return slices.Contains(urls, u) })
			}
			m.prQueue = slices.DeleteFunc(m.prQueue, func(batch []string) bool { return len(batch) == 0 })
			m.prSelBusy = true
			f := m.fetchPRs
			if m.fetchPRsFresh != nil {
				f = m.fetchPRsFresh
			}
			cmds = append(cmds, fetch(f, urls, false))
		}
	}
	for m.prRound < prParallel && len(m.prQueue) > 0 {
		m.prRound++
		cmds = append(cmds, fetch(m.fetchPRs, m.prQueue[0], true))
		m.prQueue = m.prQueue[1:]
	}
	return tea.Batch(cmds...)
}

// applyPRs takes in what GitHub said.
func (m *model) applyPRs(msg prDoneMsg) {
	if msg.round {
		m.prRound--
	} else {
		m.prSelBusy = false
	}
	m.prErr = ""
	if !m.prLimit.After(time.Now()) {
		m.prLimit = time.Time{}
	}
	var rl *github.RateLimitedError
	switch {
	case errors.As(msg.err, &rl):
		// Not a failure to show as one: each PR not looked up yet says
		// until when (prWhy), and the minute's round asks again after it.
		if rl.Until.After(m.prLimit) {
			m.prLimit = rl.Until
		}
	case msg.err != nil:
		m.prErr = transcript.Truncate(strings.TrimSpace(msg.err.Error()), 80)
	}
	for u, p := range msg.infos {
		if m.staleAfterAct(u, p) {
			continue // a record from before an action here: what it saw straight after stands
		}
		if have, ok := m.prs[u]; ok && p.Older(have) {
			continue // the newer answer stands: a GitHub lookup over the watcher's older record, or the reverse
		}
		p.BlockedBy, p.ClosedAfter = github.BlockedNow(u)
		m.prs[u] = p
	}
	m.prsGen++
}

// asOfText is when a last known status was known: "15:04" today, else
// "Mon 15:04" within the week, else "2 Jan".
func asOfText(at, now time.Time) string {
	at, now = at.Local(), now.Local()
	switch {
	case at.YearDay() == now.YearDay() && at.Year() == now.Year():
		return at.Format("15:04")
	case now.Sub(at) < 6*24*time.Hour:
		return at.Format("Mon 15:04")
	}
	return at.Format("2 Jan")
}
