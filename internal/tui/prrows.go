package tui

import (
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// How a PR reads in a list: ^O's PRs tab, the PR screen (^G) and the
// preview's PR lines share the short title, the first two the short status
// and one row for a PR held under two addresses. The full title and status
// are in the details (prNotes) and are what the filters search.

// titlePrefix is what a title starts with that a person doesn't read: a
// conventional commit's type, its scope, and the tickets before it
// ("ABC-123/feat: ", "fix(scope): "). Nothing looser: "ABC-123: " alone could
// be "RFC-12: " or "UTF-8: ", where it is the subject, and "feat!: " says
// something breaks.
var titlePrefix = regexp.MustCompile(`^(?:[A-Z][A-Z0-9]*-[0-9]+/)*(?:feat|fix|docs|chore|refactor|test|perf|build|ci|style|revert)(?:\([^()]*\))?: +`)

// draftTag is the tag some titles carry while a draft; the mark and the
// status say that already.
var draftTag = regexp.MustCompile(`^(?i:\[draft\]) *`)

// shortTitle is p's title as its row shows it: cleaned, without titlePrefix
// and, on a draft, draftTag, what is left starting with a capital. A title
// with neither, or nothing else, is shown as it is.
func shortTitle(p github.PRInfo) string {
	full := strings.TrimSpace(transcript.CleanText(p.Title))
	s := full
	untag := func() {
		if p.Draft {
			s = draftTag.ReplaceAllString(s, "")
		}
	}
	untag()
	s = titlePrefix.ReplaceAllString(s, "")
	untag()
	if s == "" || s == full {
		return full
	}
	return capitalised(s)
}

// capitalised is s with a capital first letter, unless its first word is a
// name in its own spelling (iTerm, go.mod, read_file()).
func capitalised(s string) string {
	word, _, _ := strings.Cut(s, " ")
	for _, r := range strings.TrimRight(word, ",:;") {
		if !unicode.IsLower(r) && r != '-' && r != '\'' {
			return s
		}
	}
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[n:]
}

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
		c.title = max(c.title, ansi.StringWidth(shortTitle(p)))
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
	name, title := github.PRName(it.url), shortTitle(p)
	status := m.prShort(it.url, p)
	if c.stacked {
		return stackedPR(mark, name, title, "\033["+colour+"m"+status, c.width)
	}
	return []string{mark + "\033[90m" + padTo(shortName(name, c.name), c.name) + "\033[39m  " +
		padTo(ansi.Truncate(title, c.title, "…"), c.title) + "  \033[" + colour + "m" + ansi.Truncate(status, c.status, "…") + "\033[39m"}
}

// prRowDrawn is prRowLines after the cursor's two columns: "› " and bold while
// it is highlighted.
func (m model) prRowDrawn(it linkItem, c prColumns, cur bool) []string {
	lines := m.prRowLines(it, c)
	for i, l := range lines {
		switch {
		case cur && i == 0:
			lines[i] = "\033[1m› " + l + "\033[0m"
		case cur:
			lines[i] = "\033[1m  " + l + "\033[0m"
		default:
			lines[i] = "  " + l
		}
	}
	return lines
}

// stackedPR is a PR in two lines of width columns, as a narrow PRs tab and
// the PR screen's list draw it: its mark and title (its name while the title
// isn't known), then repo#N and rest, which starts with its own colour.
func stackedPR(mark, name, title, rest string, width int) []string {
	if title == "" {
		title = name
	}
	return []string{
		ansi.Truncate(mark+title, width, "…"),
		ansi.Truncate("  \033[90m"+shortName(name, max(width/2, 12))+" · "+rest, width, "…") + "\033[39m",
	}
}

// shortName is a repo#N cut to width in the repo's name, never its number.
func shortName(name string, width int) string {
	if ansi.StringWidth(name) <= width {
		return name
	}
	i := strings.LastIndexByte(name, '#')
	if i < 0 {
		return ansi.Truncate(name, width, "…")
	}
	return ansi.Truncate(name[:i], max(width-len(name[i:]), 1), "…") + name[i:]
}

// padTo is s with spaces after it to width columns.
func padTo(s string, width int) string {
	return s + strings.Repeat(" ", max(width-ansi.StringWidth(s), 0))
}

// prSearchText is what the PRs tab's filter matches for it: the row as
// drawn and everything it leaves out, but the address.
func (m model) prSearchText(it linkItem) string {
	p := m.prs[it.url]
	return strings.Join([]string{transcript.CleanText(it.from), m.prLinkText(it.url), shortTitle(p), m.prShort(it.url, p)}, " ")
}

// repeatsPR: urls[i] is a PR that an address before it names too (samePR).
func (m model) repeatsPR(urls []string, i int) bool {
	for _, u := range urls[:i] {
		if sameNumber(u, urls[i]) && samePR(u, urls[i], m.prCreated) {
			return true
		}
	}
	return false
}

// prCreated is when the PR at u was opened, as ccs holds it.
func (m model) prCreated(u string) string { return m.prs[u].CreatedAt }

// sameNumber: the addresses end in the same PR number. Asked for every pair
// of a session's PRs, so it only looks at their ends.
func sameNumber(a, b string) bool {
	for i, j := len(a)-1, len(b)-1; i >= 0 && j >= 0 && a[i] == b[j]; i, j = i-1, j-1 {
		if a[i] == '/' {
			return true
		}
	}
	return false
}

// bareRepo is a repo's name without dots, dashes and underscores (samePR).
var bareRepo = strings.NewReplacer(".", "", "-", "", "_", "")

// samePR: a and b are two addresses of one PR. GitHub ignores case in a
// repo's name, so those that differ only by case are. A renamed repo's old
// address keeps working too, and both end up in transcripts: names alike but
// for their case, dots, dashes and underscores (Some.Repo, some-repo) are one
// repo when the PRs with that number were also opened in the same second,
// which ccs knows without asking GitHub. Any other pair is left as two.
func samePR(a, b string, created func(string) string) bool {
	if a == b {
		return true
	}
	pa, pb := transcript.PRURL.FindStringSubmatch(a), transcript.PRURL.FindStringSubmatch(b)
	if pa == nil || pb == nil || pa[3] != pb[3] || !strings.EqualFold(pa[1], pb[1]) {
		return false
	}
	if strings.EqualFold(pa[2], pb[2]) {
		return true
	}
	if !strings.EqualFold(bareRepo.Replace(pa[2]), bareRepo.Replace(pb[2])) {
		return false
	}
	at := created(a)
	return at != "" && at == created(b)
}
