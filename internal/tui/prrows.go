package tui

import (
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// How a PR reads in a list: ^O's PRs tab, the PR screen (^G) and the
// preview's PR lines share the short title, the short status and one row for a
// PR held under two addresses, as ccs prs in a terminal does (github/prtext.go). The full title and status
// are in the details (prNotes) and are what the filters search.

func oldPRStatus(p github.PRInfo) bool {
	return p.State != "" && !p.AsOf.IsZero() && !p.Final()
}

// prShort is prWhyFor in a few words, for a row: the details have the rest.
// "(old)" marks a last known status not confirmed since (AsOf).
func (m model) prShort(u string, p github.PRInfo) string {
	if r, ok := m.prActing[u]; ok {
		return prActDoing[r.act]
	}
	if m.prMergeWaits[u] != nil {
		return prMergeChecking
	}
	if o, ok := m.prDone[u]; ok && o.bad {
		return "action failed"
	}
	switch {
	case oldPRStatus(p):
		if p.Watched != nil && p.Watched.DetailsFailed {
			return p.ShortStatus() + " · as of " + asOfText(p.AsOf, time.Now())
		}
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
