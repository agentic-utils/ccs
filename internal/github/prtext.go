package github

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// How a PR reads in a list, shared by the session list (^O, ^G and the
// preview) and ccs prs in a terminal: its mark, short title and name, and
// whether two addresses are one PR. PRInfo.ShortStatus is the rest.

// Purple is a merged PR's colour, as GitHub's; Amber is waiting's.
const (
	Purple = "38;5;141"
	Amber  = "38;5;214"
)

// PRDraft is the draft PRs' slot in prCounts, after GitHub's groups: a draft
// is in PRWaiting, but nothing is happening to it, so it's counted
// apart from the PRs waiting on checks or a review.
const PRDraft = PRClosed + 1

// PRMark is a group's glyph and colour (PRDraft's too).
func PRMark(group int) (string, string) {
	switch group {
	case PRReady:
		return "✓", "32"
	case PRFix:
		return "✗", "31"
	case PRWaiting:
		return "◷", Amber
	case PRDraft:
		return "◇", "90"
	case PRMerged:
		return "+", Purple // never a circle: it would read as a session's state
	case PRClosed:
		return "●", "31"
	}
	return " ", "90"
}

// PRGroup is p's group, a draft apart (PRDraft).
func PRGroup(p PRInfo) int {
	g, _ := p.Status()
	if g == PRWaiting && p.Draft && p.State != "" {
		return PRDraft
	}
	return g
}

// titlePrefix is what a title starts with that a person doesn't read: a
// conventional commit's type, its scope, and the tickets before it
// ("ABC-123/feat: ", "fix(scope): "). Nothing looser: "ABC-123: " alone could
// be "RFC-12: " or "UTF-8: ", where it is the subject, and "feat!: " says
// something breaks.
var titlePrefix = regexp.MustCompile(`^(?:[A-Z][A-Z0-9]*-[0-9]+/)*(?:feat|fix|docs|chore|refactor|test|perf|build|ci|style|revert)(?:\([^()]*\))?: +`)

// draftTag is the tag some titles carry while a draft; the mark and the
// status say that already.
var draftTag = regexp.MustCompile(`^(?i:\[draft\]) *`)

// ShortTitle is p's title as its row shows it: cleaned, without titlePrefix
// and, on a draft, draftTag, what is left starting with a capital. A title
// with neither, or nothing else, is shown as it is.
func ShortTitle(p PRInfo) string {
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
	return Capitalised(s)
}

// Capitalised is s with a capital first letter, unless its first word is a
// name in its own spelling (iTerm, go.mod, read_file()).
func Capitalised(s string) string {
	word, _, _ := strings.Cut(s, " ")
	for _, r := range strings.TrimRight(word, ",:;") {
		if !unicode.IsLower(r) && r != '-' && r != '\'' {
			return s
		}
	}
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[n:]
}

// StackedPR is a PR in two lines of width columns, as a narrow PRs tab and
// the PR screen's list draw it: its mark and title (its name while the title
// isn't known), then repo#N and rest, which starts with its own colour.
func StackedPR(mark, name, title, rest string, width int) []string {
	if title == "" {
		title = name
	}
	if rest != "" {
		rest = " · " + rest
	}
	return []string{
		ansi.Truncate(mark+title, width, "…"),
		ansi.Truncate("  \033[90m"+ShortName(name, max(width/2, 12))+rest, width, "…") + "\033[39m",
	}
}

// ShortName is a repo#N cut to width in the repo's name, never its number.
func ShortName(name string, width int) string {
	if ansi.StringWidth(name) <= width {
		return name
	}
	i := strings.LastIndexByte(name, '#')
	if i < 0 {
		return ansi.Truncate(name, width, "…")
	}
	return ansi.Truncate(name[:i], max(width-len(name[i:]), 1), "…") + name[i:]
}

// PadTo is s with spaces after it to width columns.
func PadTo(s string, width int) string {
	return s + strings.Repeat(" ", max(width-ansi.StringWidth(s), 0))
}

// SameNumber: the addresses end in the same PR number. Asked for every pair
// of a session's PRs, so it only looks at their ends.
func SameNumber(a, b string) bool {
	for i, j := len(a)-1, len(b)-1; i >= 0 && j >= 0 && a[i] == b[j]; i, j = i-1, j-1 {
		if a[i] == '/' {
			return true
		}
	}
	return false
}

// bareRepo is a repo's name without dots, dashes and underscores (SamePR).
var bareRepo = strings.NewReplacer(".", "", "-", "", "_", "")

// SamePR: a and b are two addresses of one PR. GitHub ignores case in a
// repo's name, so those that differ only by case are. A renamed repo's old
// address keeps working too, and both end up in transcripts: names alike but
// for their case, dots, dashes and underscores (Some.Repo, some-repo) are one
// repo when the PRs with that number were also opened in the same second,
// which ccs knows without asking GitHub. Any other pair is left as two.
func SamePR(a, b string, created func(string) string) bool {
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

// RepeatedPRs is the rows, by index, of PRs listed under another address too
// (SamePR): of each such pair, the one without an owner, else the later.
// created says when a PR a row has no time for was opened.
func RepeatedPRs(rows []PRRow, created func(string) string) map[int]bool {
	var out map[int]bool
	at := func(u string) string {
		for _, r := range rows {
			if r.PR == u && r.CreatedAt != "" {
				return r.CreatedAt
			}
		}
		return created(u)
	}
	for j := range rows {
		for i := range j {
			if out[i] || !SameNumber(rows[i].PR, rows[j].PR) || !SamePR(rows[i].PR, rows[j].PR, at) {
				continue
			}
			if out == nil {
				out = map[int]bool{}
			}
			if len(rows[i].Owners) == 0 && len(rows[j].Owners) > 0 {
				out[i] = true
				continue
			}
			out[j] = true
			break
		}
	}
	return out
}
