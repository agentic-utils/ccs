package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// A PR row's details in ^O's PRs tab (and the PR screen's notes, prscreen.go): Enter expands the highlighted
// row in place (m.prOpen, its address) and Enter again collapses it. The
// details are what ccs already holds, never a GitHub call: the PR's record
// in m.prs (the watcher's when it has one, so reviewers, how it was opened
// and merged), ^G's row from ccs prs (owners, who opened it), else the
// claims file read once off the UI goroutine (prOwnersCmd, prOwners). They
// are drawn as a list's item is (expandItem): the label dim, the value in a
// colour of its own while the PR is open, all grey once it has merged or
// closed. In both popups ^X O opens the highlighted PR in the browser and
// ^X S selects the session that owns it.

// prOwnersOf is github.OwnersOfTarget: claims.json and a look at which of
// its sessions still run, never GitHub; stubbed in tests.
var prOwnersOf = github.OwnersOfTarget

// prOwnersMsg is the live sessions claiming a PR, for its details.
type prOwnersMsg struct {
	url string
	row github.ClaimRow
	err error
}

// togglePR is Enter on the highlighted PR row: its details shown, or
// hidden when they were. With no owners known for it yet (not in ^G's rows,
// not read this time the popup is open), the claims are to be read:
// prOwnersAsk, which ownersCmd turns into the read.
func (m model) togglePR(via stats.Via) model {
	u := m.prRow()
	if u == "" {
		return m
	}
	m.linksSub = 0
	if m.prOpen == u {
		m.prOpen = ""
		m.linksTop = m.linksView().start
		return m
	}
	stats.Record("tui.pr_details", via)
	m.prOpen = u
	m.linksTop = m.linksView().start
	_, inBoard := m.boardRow(u)
	_, read := m.prOwners[u]
	if !inBoard && !read {
		m.prOwnersAsk = u
	}
	return m
}

// ownersCmd reads the claims togglePR asked for, off the UI goroutine;
// nil when it asked for none.
func (m *model) ownersCmd() tea.Cmd {
	u := m.prOwnersAsk
	if u == "" {
		return nil
	}
	m.prOwnersAsk = ""
	return func() tea.Msg {
		row, err := prOwnersOf(u)
		return prOwnersMsg{url: u, row: row, err: err}
	}
}

// applyPROwners keeps the owners read for a PR's details while the popup
// is open; a failed read says so in its details.
func (m *model) applyPROwners(msg prOwnersMsg) {
	if m.prOwners == nil {
		m.prOwners = map[string]prOwnerInfo{}
	}
	m.prOwners[msg.url] = prOwnerInfo{row: msg.row, err: msg.err}
}

// prOwnerInfo is the claims read for a PR's details.
type prOwnerInfo struct {
	row github.ClaimRow
	err error
}

// prDetailRow is the highlighted row when its details are shown.
func (m model) prDetailRow(it linkItem) bool {
	return m.prOpen != "" && it.item == nil && it.url == m.prOpen && isPRTab(m.linksTab)
}

// expandPR is the PR row it drawn with its details in width columns: the
// row as drawn in columns c, then a line for each thing ccs knows of it, indented under
// it. linkLine is the line its address is on.
func (m model) expandPR(it linkItem, c prColumns, width int) (lines []string, linkLine int) {
	width = max(width, 12)
	textW := width - 2
	lines = m.prRowDrawn(it, c, true)
	p := m.prs[it.url]
	open := !p.Final() && p.State != "GONE"
	pad := "    "
	noteW := textW - 2
	for _, n := range m.prNotes(it, p) {
		lines = append(lines, n.lines(pad, noteW, open)...)
	}
	linkLine = len(lines)
	on, off := linkOn, linkOff
	if !open {
		on, off = "", ""
	}
	lines = append(lines, pad+detailDim+"link"+detailOff(open)+" "+on+hyperlink(it.url, ansi.Truncate(it.url, max(noteW-5, 8), "…"))+off+"\033[0m")
	return lines, linkLine
}

// prNotes is the detail lines of the PR at it, p its record: what it is,
// how it stands and why, how it will merge, where from, whose it is, how it
// merged and when it was opened and last changed. A field ccs doesn't know
// is left out.
func (m model) prNotes(it linkItem, p github.PRInfo) []detailNote {
	var notes []detailNote
	add := func(label, value, colour string) {
		if value != "" {
			notes = append(notes, detailNote{label, value, colour})
		}
	}
	w := p.Watched
	add("title", transcript.CleanText(p.Title), "")
	add("pr", prAddress(it.url), "")
	_, colour := prMark(prGroup(p))
	if p.State == "" {
		colour = "90"
	}
	why := m.prWhyFor(it.url, p)
	if r, ok := m.boardRow(it.url); ok && r.Outside && p.State == "" {
		why = r.Status // only a search's word on it
	}
	add("status", why, "\033["+colour+"m")
	failing := p.Failing
	if len(failing) == 0 && w != nil {
		failing = w.Failing
	}
	// The status names them unless there are too many.
	named := !slices.ContainsFunc(failing, func(f string) bool { return !strings.Contains(why, transcript.CleanText(f)) })
	if len(failing) > 0 && !named && p.State == "OPEN" {
		add("failing", transcript.CleanText(strings.Join(failing, ", ")), "\033[31m")
	}
	if w != nil && len(w.Optional) > 0 && p.State == "OPEN" {
		add("optional failing", transcript.CleanText(strings.Join(w.Optional, ", ")), "")
	}
	if p.State == "OPEN" && (p.Unresolved > 0 || p.Unanswered > 0) {
		add("threads", fmt.Sprintf("%d unresolved, %d unanswered", p.Unresolved, p.Unanswered), "")
	}
	if p.State == "OPEN" {
		add("review", prReviewText(p), "")
	}
	if open := openBlocked(p); len(open) > 0 && p.State == "OPEN" {
		add("blocked by", prNames(open), "\033["+blockedColour+"m")
	}
	if len(p.ClosedAfter) > 0 && p.State == "OPEN" {
		add("waits on closed", prNames(p.ClosedAfter), "\033[31m")
	}
	if p.State == "OPEN" {
		am := "off"
		if p.AutoMerge || w != nil && w.AutoMerge {
			am = "on"
			if p.AutoMergeMethod != "" {
				am += " (" + p.AutoMergeMethod + ")"
			}
		}
		add("auto-merge", am, "")
	}
	if p.HeadRef != "" || p.BaseRef != "" {
		add("branch", transcript.CleanText(cmpOr(p.HeadRef, "?")+" → "+cmpOr(p.BaseRef, "?")), "")
	}
	r, inBoard := m.boardRow(it.url)
	openedBy, origin := (*github.PRActor)(nil), ""
	if inBoard {
		openedBy, origin = r.OpenedBy, r.Origin
	} else if w != nil {
		openedBy, origin = w.OpenedBy, w.Origin
	}
	add("opened by", openedText(openedBy, origin), "")
	if !p.Final() {
		if !inBoard {
			r = github.PRRow{OpenedBy: openedBy, Origin: origin}
		}
		add("owned by", m.ownerText(it.url, r, inBoard), "")
	}
	if p.State == "MERGED" && w != nil {
		add("merged", mergedText(w), "")
	}
	add("created", rfcWhen(p.CreatedAt), "")
	add("updated", rfcWhen(p.UpdatedAt), "")
	return notes
}

// prAddress is owner/repo#N from a PR's address.
func prAddress(u string) string {
	if p := transcript.PRURL.FindStringSubmatch(u); p != nil {
		return p[1] + "/" + p[2] + "#" + p[3]
	}
	return u
}

// prNames is PR addresses as repo#N, joined.
func prNames(us []string) string {
	names := make([]string, len(us))
	for i, u := range us {
		names[i] = github.PRName(u)
	}
	return strings.Join(names, ", ")
}

// openBlocked is what p waits on (ccs depends) that is still open.
func openBlocked(p github.PRInfo) []string {
	var out []string
	for _, b := range p.BlockedBy {
		if !slices.Contains(p.ClosedAfter, b) {
			out = append(out, b)
		}
	}
	return out
}

// prReviewText is how p's review stands, with who reviewed when the
// watcher knows: "approved by a, b", "changes requested by c", "approval on
// an older commit by d", "required"; "" when its base asks for none.
func prReviewText(p github.PRInfo) string {
	by := func(s string, who []string) string {
		if len(who) == 0 {
			return s
		}
		return s + " by " + transcript.CleanText(strings.Join(who, ", "))
	}
	if w := p.Watched; w != nil {
		switch {
		case w.Review == "approved":
			return by("approved", w.ReviewBy)
		case w.Review == "changes_requested":
			return by("changes requested", w.ReviewBy)
		case len(w.StaleBy) > 0:
			return by("approval on an older commit", w.StaleBy)
		case w.Review == "required":
			return "required"
		}
		return ""
	}
	switch {
	case p.Review == "CHANGES_REQUESTED":
		return "changes requested"
	case p.StaleApproval:
		return "approval on an older commit"
	case p.Review == "APPROVED":
		return "approved"
	case p.Review == "REVIEW_REQUIRED":
		return "required"
	}
	return ""
}

// openedText is who opened a PR, as ccs watch knows it: the session whose
// gh pr create opened it, or that none here did; "" when it doesn't know.
func openedText(by *github.PRActor, origin string) string {
	switch {
	case by != nil && by.Name != "":
		return transcript.CleanText(by.Name) + " (a session here)"
	case by != nil:
		return "a session here with no name"
	case origin == github.OriginNotLocal:
		return "not a session here (the browser, a routine, the API or Codex)"
	}
	return ""
}

// ownerText is who owns the PR at u: ^G's row's owners, else the claims
// read for its details; "checking…" until they're read.
func (m model) ownerText(u string, r github.PRRow, inBoard bool) string {
	if !inBoard {
		o, ok := m.prOwners[u]
		switch {
		case !ok:
			return "checking…"
		case o.err != nil:
			return "couldn't read the claims: " + transcript.Truncate(o.err.Error(), 80)
		}
		r.Owners = o.row.Owners
	}
	return r.OwnerWhy(m.sessionRuns)
}

// mergedText is how w merged, as ccs watch saw it; "" when it wasn't
// watching then.
func mergedText(w *github.WatchedPR) string {
	who := "a session here"
	if w.MergedBy != nil && w.MergedBy.Name != "" {
		who = transcript.CleanText(w.MergedBy.Name)
	}
	switch w.Merge {
	case github.MergeLocal:
		return "by " + who + " (gh pr merge)"
	case github.MergeAuto:
		return "by auto-merge, turned on by " + who
	case github.MergeNotLocal:
		return "not from here (the browser, a routine or the API)"
	}
	return ""
}

// rfcWhen is a time GitHub gave (RFC 3339) as the preview's header says
// one: "Mon 2 Jan 15:04", local; "" for none or one it can't read.
func rfcWhen(s string) string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return ""
	}
	return humanWhen(t.Local().Format("2006-01-02 15:04"), "Mon 2 Jan 15:04")
}

// prOwnerSession is the listed session that owns the PR at u: ^G's row's
// (its claim, else its opener), else a claim read for its details, else the
// session the watcher says opened it, else on ^O's tab the child whose row
// it is, by name, else the session ^O is open on. "" for none listed.
func (m model) prOwnerSession(u string) string {
	if id := m.boardSession(u); id != "" {
		return id
	}
	listed := func(id string) bool {
		return id != "" && slices.ContainsFunc(m.items, func(it listItem) bool { return it.conv.SessionID == id })
	}
	if o, ok := m.prOwners[u]; ok {
		for _, d := range o.row.Detail {
			if listed(d.Session) {
				return d.Session
			}
		}
	}
	if w := m.prs[u].Watched; w != nil && w.OpenedBy != nil && listed(w.OpenedBy.Session) {
		return w.OpenedBy.Session
	}
	if m.onScreen() {
		return ""
	}
	if i := slices.IndexFunc(m.links, func(l linkItem) bool { return l.url == u }); i >= 0 && m.links[i].from != "" {
		name := m.links[i].from
		best := ""
		bestAt := ""
		for _, it := range m.items {
			if childPRName(it.conv) == name && it.conv.LastTimestamp > bestAt {
				best, bestAt = it.conv.SessionID, it.conv.LastTimestamp
			}
		}
		return best
	}
	if m.cursor < len(m.filtered) {
		return m.filtered[m.cursor].conv.SessionID
	}
	return ""
}

// prOwnerKey is ^X S on a PR row: the session that owns it selected and the
// popup closed, or a note when none of the listed sessions does.
func (m model) prOwnerKey() model {
	u := m.prRow()
	if u == "" {
		return m
	}
	id := m.prOwnerSession(u)
	if id == "" {
		m.prActNote, m.prActBad = github.PRName(u)+": no session in the list owns it", false
		return m
	}
	stats.Record("tui.all_prs_owner", stats.Key)
	m.closePopup()
	m.closeNeeds(true)
	m.closePRScreen()
	m.selectSession(id)
	return m
}

// pageNotes combines the status snapshot with the selected conversation.
// A cached page from another revision cannot verify the current head.
func (m model) pageNotes(it linkItem, p github.PRInfo, page github.PRPage, busy bool) []detailNote {
	if page.URL != it.url {
		page = github.PRPage{}
	}
	author := cmpOr(page.Author, "unknown")
	if page.AuthorName != "" && page.AuthorName != author {
		author += " (" + page.AuthorName + ")"
	}
	extra := []detailNote{{"author", transcript.CleanText(author), ""}}
	uncertain := busy || page.Head == "" || page.Incomplete || !page.OpinionsRead || p.UpdatedAt != "" && page.UpdatedAt != p.UpdatedAt
	if st := m.prPages[it.url]; st != nil && st.err != "" {
		uncertain = true
	}
	expected := p.Review == "APPROVED" || p.StaleApproval
	if w := p.Watched; w != nil {
		expected = expected || w.Review == "approved" || len(w.StaleBy) > 0
		uncertain = uncertain || w.Head != "" && w.Head != page.Head
	}
	missing := false
	stale := p.StaleApproval
	for _, a := range page.Approvals {
		ref := "commit unknown"
		if a.Commit != "" {
			ref = a.Commit[:min(7, len(a.Commit))]
		}
		switch {
		case uncertain || a.Commit == "":
			ref += " · unverified"
			missing = true
		case a.Commit == page.Head:
			ref += " · current head"
		default:
			stale = true
			if a.Behind > 0 {
				ref += fmt.Sprintf(" · %d behind", a.Behind)
			} else {
				ref += " · different commit, distance unknown"
			}
		}
		extra = append(extra, detailNote{"approved by", transcript.CleanText(a.Login + " · " + ref), ""})
	}
	if page.Incomplete {
		extra = append(extra, detailNote{"approvals", "incomplete", ""})
	}
	warning := ""
	if stale {
		warning = "stale approval"
	}
	if missing || page.Incomplete || expected && len(page.Approvals) == 0 {
		warning = "approval unverified"
	}
	var out []detailNote
	for _, n := range m.prNotes(it, p) {
		if n.label == "status" {
			if warning != "" && !p.Final() {
				detail := strings.ReplaceAll(n.value, "ready to merge", "")
				n.value = warning
				if detail = strings.Trim(detail, " ·"); detail != "" {
					n.value += " · " + detail
				}
				n.colour = "\033[33m"
			}
			out = append(out, n)
			out = append(out, extra...)
			continue
		}
		if n.label == "review" && (page.OpinionsRead || len(page.Approvals) > 0) && (strings.HasPrefix(n.value, "approved") || strings.HasPrefix(n.value, "approval on")) {
			continue
		}
		out = append(out, n)
	}
	return out
}
