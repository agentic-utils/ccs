package tui

import (
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// How a PR reads in a list: ^O's PRs tab, the PR screen (^G) and the
// preview's PR lines share the short title, the short status and one row for a
// PR held under two addresses, as ccs prs in a terminal does (github/prtext.go). The full title and status
// are in the details (prNotes) and are what the filters search.

// prShort is prWhyFor in a few words, for a row: the details have the rest.
// "(old)" marks a last known status not confirmed since (AsOf).
func (m model) prShort(u string, p github.PRInfo) string {
	if r, ok := m.prActing[u]; ok {
		return prActDoing[r.act]
	}
	if o, ok := m.prDone[u]; ok && o.bad {
		return "action failed"
	}
	switch {
	case p.State != "" && !p.AsOf.IsZero() && !p.Final():
		return p.ShortStatus() + " (old)"
	case p.State != "":
	case m.fetchPRs == nil:
		return "needs gh"
	case m.prLimit.After(time.Now()):
		return "limited until " + m.prLimit.Local().Format("15:04")
	}
	return p.ShortStatus()
}

// prLook is p's mark and its colour, grey while it isn't looked up yet.
func prLook(p github.PRInfo) (glyph, colour string) {
	glyph, colour = prMark(prGroup(p))
	if p.State == "" {
		colour = "90"
	}
	return glyph, colour
}

// prColumns is how wide each part of a PRs tab row is, so they line up, or
// that the popup is too narrow for one line a PR (stacked).
type prColumns struct {
	width, name, title, status int
	stacked                    bool // the title on a line of its own, repo#N and the status under it
}

const (
	prTitleMin  = 24 // narrower than this beside the other columns, rows are stacked
	prStatusFit = 20 // what a status is taken to need when deciding that
	prStatusMax = 24
)

// prNameWidth is the widest repo#N among items.
func prNameWidth(items []linkItem) int {
	w := 0
	for _, it := range items {
		if !it.disclosure {
			w = max(w, ansi.StringWidth(github.PRName(it.url)))
		}
	}
	return w
}

// prColumnsFor is the columns for the rows shown in width. Whether they are
// stacked depends only on the width and on every name in the tab, never on a
// status, a title or the filter, so no row changes height while the popup
// is open.
func (m model) prColumnsFor(shown []linkItem, width int) prColumns {
	c := prColumns{width: width}
	name := 0
	if t := m.linkTabs[tabPRs]; t != nil {
		name = t.nameW
	}
	if name == 0 {
		name = prNameWidth(shown)
	}
	c.name = min(name, max(width/3, 16))
	room := width - 2 - c.name - 4 // the mark, and two columns before the title and the status
	if room-prStatusFit < prTitleMin {
		c.stacked = true
		return c
	}
	for _, it := range shown {
		if it.disclosure {
			continue
		}
		p := m.prs[it.url]
		c.title = max(c.title, ansi.StringWidth(github.ShortTitle(p)))
		c.status = max(c.status, ansi.StringWidth(m.prShort(it.url, p)))
	}
	c.status = min(c.status, prStatusMax)
	c.title = min(c.title, room-c.status)
	return c
}

// prRowLines is the PR row it in columns c, without the cursor's two
// columns: its mark, repo#N, title and status, or stacked, its title over
// its repo#N and status.
func (m model) prRowLines(it linkItem, c prColumns) []string {
	p := m.prs[it.url]
	glyph, colour := prLook(p)
	mark := "\033[" + colour + "m" + glyph + "\033[39m "
	name, title := github.PRName(it.url), github.ShortTitle(p)
	status := m.prShort(it.url, p)
	if c.stacked {
		return github.StackedPR(mark, name, title, "\033["+colour+"m"+status, c.width)
	}
	return []string{mark + "\033[90m" + github.PadTo(github.ShortName(name, c.name), c.name) + "\033[39m  " +
		github.PadTo(ansi.Truncate(title, c.title, "…"), c.title) + "  \033[" + colour + "m" + ansi.Truncate(status, c.status, "…") + "\033[39m"}
}

// prRowDrawn is prRowLines after the cursor's two columns: "›" and filled
// (cursorFill) while it is highlighted, then "*" when it's marked (markCell).
func (m model) prRowDrawn(it linkItem, c prColumns, cur bool) []string {
	lines := m.prRowLines(it, c)
	for i, l := range lines {
		switch {
		case cur && i == 0:
			lines[i] = cursorFill("›"+m.markCell(it.url)+l, c.width+2, true)
		case cur:
			lines[i] = cursorFill("  "+l, c.width+2, true)
		case i == 0:
			lines[i] = " " + m.markCell(it.url) + l
		default:
			lines[i] = "  " + l
		}
	}
	return lines
}

// prSearchText is what the PRs tab's filter matches for it: the row as
// drawn and everything it leaves out, but the address.
func (m model) prSearchText(it linkItem) string {
	p := m.prs[it.url]
	return strings.Join([]string{transcript.CleanText(it.from), m.prLinkText(it.url), github.ShortTitle(p), m.prShort(it.url, p)}, " ")
}

// repeatsPR: urls[i] is a PR that an address before it names too (github.SamePR).
func (m model) repeatsPR(urls []string, i int) bool {
	for _, u := range urls[:i] {
		if github.SameNumber(u, urls[i]) && github.SamePR(u, urls[i], m.prCreated) {
			return true
		}
	}
	return false
}

// prCreated is when the PR at u was opened, as ccs holds it.
func (m model) prCreated(u string) string { return m.prs[u].CreatedAt }
