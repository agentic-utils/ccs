package github

import (
	"cmp"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
)

// oncePerPR is r with a PR held under a renamed repo's old and new addresses
// (SamePR) listed once: at the address ccs read last (readLater), with the
// owners of both. ccs prs lists it so everywhere but in --statusline.
func (r PRsReport) oncePerPR() PRsReport {
	created := map[string]string{}
	for _, p := range r.PRs {
		created[p.PR] = p.CreatedAt
	}
	at := func(u string) string { return created[u] }
	var out []PRRow
	for _, p := range r.PRs {
		i := slices.IndexFunc(out, func(q PRRow) bool { return SameNumber(q.PR, p.PR) && SamePR(q.PR, p.PR, at) })
		if i < 0 {
			out = append(out, p)
			continue
		}
		keep, drop := out[i], p
		if readLater(p.Info.Watched, out[i].Info.Watched) {
			keep, drop = p, out[i]
		}
		out[i] = keep.withOwnersOf(drop)
	}
	slices.SortStableFunc(out, byRank) // the one kept may stand elsewhere than the one it replaced
	r.PRs = out
	return r
}

func (r PRRow) withOwnersOf(o PRRow) PRRow {
	r.Owners, r.OwnersDetail = slices.Clone(r.Owners), slices.Clone(r.OwnersDetail)
	for _, d := range o.OwnersDetail {
		if !slices.ContainsFunc(r.OwnersDetail, func(h PROwner) bool { return h.Kind == d.Kind && h.Session == d.Session }) {
			r.Owners, r.OwnersDetail = append(r.Owners, d.Name), append(r.OwnersDetail, d)
		}
	}
	r.Unowned = len(r.Owners) == 0
	if r.OpenedBy == nil { // known only at the address it was opened under
		r.OpenedBy, r.Origin = o.OpenedBy, cmp.Or(o.Origin, r.Origin)
	}
	return r
}

// readLater: a is the record of a PR under its repo's current name, and b
// under an old one. GitHub's search only gives the current address, so ccs
// watch stops reading the old one's record: it is the one behind.
func readLater(a, b *WatchedPR) bool {
	if a == nil || b == nil {
		return a != nil
	}
	return cmp.Or(strings.Compare(a.UpdatedAt, b.UpdatedAt), a.FullAt.Compare(b.FullAt), a.readAt().Compare(b.readAt())) > 0
}

const (
	tableTitleMin  = 24 // narrower than this beside the other columns, a PR takes two lines
	tableStatusMax = 24
	tableOwnerMin  = 16
	tableOwnerMax  = 32
)

// Table is ccs prs in a terminal width columns wide, as ^O's PRs tab draws
// them: mark, repo#N (a link), short title, short status and owner in
// columns, or on a narrow one the title over the rest. Text has the full
// titles, statuses and addresses.
func (r PRsReport) Table(width int) string {
	if len(r.PRs) == 0 {
		return "no open PRs\n"
	}
	var nameW, titleW, statusW, ownerW int
	for _, p := range r.PRs {
		nameW = max(nameW, ansi.StringWidth(PRName(p.PR)))
		titleW = max(titleW, ansi.StringWidth(ShortTitle(p.Info)))
		statusW = max(statusW, ansi.StringWidth(p.Info.ShortStatus()))
		ownerW = max(ownerW, ansi.StringWidth(p.ownerCell()))
	}
	nameW = min(nameW, max(width/3, 16))
	statusW = min(statusW, tableStatusMax)
	ownerW = min(ownerW, max(tableOwnerMin, min(width/5, tableOwnerMax)))
	room := width - 2 - nameW - statusW - ownerW - 6 // the mark, and two columns between
	stacked := room < min(titleW, tableTitleMin)
	titleW = min(titleW, room)
	var b strings.Builder
	for _, p := range r.PRs {
		glyph, colour := PRMark(PRGroup(p.Info))
		mark, tint := "\033["+colour+"m"+glyph+"\033[39m ", "\033["+colour+"m"
		title, status, owner := ShortTitle(p.Info), p.Info.ShortStatus(), p.ownerCell()
		if p.Unowned {
			owner = "\033[33m" + owner
		}
		optional := "" // under its row, whole: which checks matters
		if note := p.Info.OptionalNote(); note != "" {
			for _, l := range strings.Split(ansi.Wrap(note, max(width-4, 10), ""), "\n") {
				optional += "    \033[90m" + l + "\033[39m\n"
			}
		}
		if stacked {
			for i, l := range StackedPR(mark, PRName(p.PR), title, tint+status+"\033[90m · "+owner, width) {
				if name := ShortName(PRName(p.PR), max(width/2, 12)); i == 1 {
					l = strings.Replace(l, name, link(p.PR, name), 1)
				}
				b.WriteString(l + "\n")
			}
			b.WriteString(optional)
			continue
		}
		name := ShortName(PRName(p.PR), nameW)
		b.WriteString(mark + PadTo("\033[90m"+link(p.PR, name), nameW) + "\033[39m  " +
			PadTo(ansi.Truncate(title, titleW, "…"), titleW) + "  " +
			tint + PadTo(ansi.Truncate(status, statusW, "…"), statusW) + "\033[90m  " +
			ansi.Truncate(owner, ownerW, "…") + "\033[39m\n" + optional)
	}
	if r.Stale {
		b.WriteString(r.staleNote())
	}
	return b.String()
}

func (r PRRow) ownerCell() string { return r.Owner(nil) }

func (r PRsReport) staleNote() string {
	return fmt.Sprintf("(as of %s: ccs watch isn't keeping it fresh)\n", r.Updated.Local().Format("15:04"))
}

// link is text as a terminal link to url.
func link(url, text string) string { return "\033]8;;" + url + "\033\\" + text + "\033]8;;\033\\" }

// colours is every colour and weight, which NO_COLOR leaves out.
var colours = regexp.MustCompile("\033\\[[0-9;]*m")

// terminalWidth is w's width when it is a terminal that can draw the table,
// else 0. Stubbed in tests.
var terminalWidth = func(w io.Writer) int {
	f, ok := w.(*os.File)
	if !ok || !term.IsTerminal(f.Fd()) || os.Getenv("TERM") == "dumb" {
		return 0
	}
	width, _, err := term.GetSize(f.Fd())
	if err != nil {
		return 0
	}
	return width
}

// textFor is what ccs prs prints on w: Table in a terminal, and Text, whole
// and the same at any width, anywhere else.
func (r PRsReport) textFor(w io.Writer) string {
	width := terminalWidth(w)
	if width <= 0 {
		return r.Text()
	}
	t := r.Table(width)
	if os.Getenv("NO_COLOR") != "" {
		t = colours.ReplaceAllString(t, "")
	}
	return t
}

// OutputWidth returns the terminal columns available for a text report, or zero for full output.
func OutputWidth(w io.Writer) int { return terminalWidth(w) }
