package github

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The PRs a gh pr merge run in a loop names. `for n in 1 2 3; do gh pr merge
// $n --repo o/r; done` names #1, #2 and #3 of o/r, as `echo 1 2 3 | xargs -n1
// gh pr merge --repo o/r` and `while read n; do gh pr merge $n -R o/r; done
// <<< "1 2 3"` do. Only a literal list is read: one built by a command
// (`$(gh pr list …)`), a file or a variable names nothing ccs can tell.

// shellVarWord is a word that only expands a variable: $n or ${n}.
var shellVarWord = regexp.MustCompile(`^\$(?:([A-Za-z_][A-Za-z0-9_]*)|\{([A-Za-z_][A-Za-z0-9_]*)\})$`)

// shellVar is the variable w expands, "" when it isn't one alone.
func shellVar(w string) string {
	if m := shellVarWord.FindStringSubmatch(w); m != nil {
		return m[1] + m[2]
	}
	return ""
}

// loopItems is the list cmd's loop binds v to before at: a `for v in …` list,
// or what feeds a `while read v`. found says a loop binds v; literal that every
// item was read (none built by a command, a variable or a glob).
func loopItems(cmd string, at int, v string, words map[int]bool) (items []string, found, literal bool) {
	q := regexp.QuoteMeta(v)
	forLoop := regexp.MustCompile(`\bfor\s+` + q + `\s+in\s+([^;\n]*)`)
	whileRead := regexp.MustCompile(`\bwhile\s+(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*read\s+(?:-[A-Za-z]+\s+)*` + q + `\s*(?:;|\n)`)
	best, kind := -1, ""
	var list string
	for _, m := range forLoop.FindAllStringSubmatchIndex(cmd, -1) {
		if m[0] < at && words[m[0]] && m[0] > best {
			best, kind, list = m[0], "for", cmd[m[2]:m[3]]
		}
	}
	for _, m := range whileRead.FindAllStringIndex(cmd, -1) {
		if m[0] < at && words[m[0]] && m[0] > best {
			best, kind = m[0], "while"
		}
	}
	switch kind {
	case "for":
		items, literal = literalWords(list)
		return items, true, literal
	case "while":
		if seg, ok := pipedInto(cmd, best); ok {
			items, literal = producerItems(seg)
			return items, true, literal
		}
		items, literal, ok := fedAfterDone(cmd, at)
		return items, true, ok && literal
	}
	return nil, false, false
}

// segmentStart is where the simple command holding i starts: just past the
// last separator before it.
func segmentStart(cmd string, i int) int {
	return strings.LastIndexAny(cmd[:i], "|;&\n(") + 1
}

// pipedInto is the command piped into the one starting at i (`echo 1 2 |
// while …`), false when none is.
func pipedInto(cmd string, i int) (string, bool) {
	before := strings.TrimRight(cmd[:i], " \t")
	if !strings.HasSuffix(before, "|") || strings.HasSuffix(before, "||") {
		return "", false
	}
	before = before[:len(before)-1]
	return strings.TrimSpace(before[segmentStart(before, len(before)):]), true
}

// fedAfterDone is what the `done` after at feeds its loop: a here-string or a
// here-document. ok is false when it's anything else (a file, nothing).
func fedAfterDone(cmd string, at int) (items []string, literal, ok bool) {
	m := regexp.MustCompile(`\bdone\s*(<<<|<<-?)[ \t]*`).FindStringSubmatchIndex(cmd[at:])
	if m == nil {
		return nil, false, false
	}
	rest := cmd[at+m[1]:]
	if cmd[at+m[2]:at+m[3]] == "<<<" {
		end := strings.IndexAny(rest, ";&|\n)")
		if end < 0 {
			end = len(rest)
		}
		items, literal = literalWords(rest[:end])
		return items, literal, true
	}
	line, body, _ := strings.Cut(rest, "\n")
	delim := strings.Trim(strings.Fields(line + " x")[0], `'"\`)
	var lines []string
	for l := range strings.SplitSeq(body, "\n") {
		if strings.TrimLeft(l, "\t") == delim {
			break
		}
		lines = append(lines, l)
	}
	items, literal = literalWords(strings.Join(lines, " "))
	// An unquoted delimiter expands $ and $( ) in the body, which
	// literalWords already refuses.
	return items, literal, true
}

// xargsArgs: the gh pr merge at at is run by xargs, whose options are all
// that stand between them. The command piped into xargs is returned too, or
// "" when nothing is piped in.
func xargsArgs(cmd string, at int, words map[int]bool) (producer string, ok bool) {
	s := segmentStart(cmd, at)
	for s < at && (cmd[s] == ' ' || cmd[s] == '\t') {
		s++
	}
	if !words[s] {
		return "", false
	}
	opts := strings.Fields(cmd[s:at])
	if len(opts) == 0 || opts[0] != "xargs" {
		return "", false
	}
	valued := []string{"-I", "-n", "-P", "-L", "-d", "-E", "-s", "-a"}
	for i := 1; i < len(opts); i++ {
		switch {
		case slices.Contains(valued, opts[i]):
			i++
		case strings.HasPrefix(opts[i], "-") || opts[i] == "{}":
		default:
			return "", false // xargs runs something else, which may only print the words
		}
	}
	producer, _ = pipedInto(cmd, s)
	return producer, true
}

// producerItems is what an echo or printf of literal words prints, one item a
// word; literal is false for any other command.
func producerItems(seg string) ([]string, bool) {
	fields := strings.Fields(seg)
	if len(fields) == 0 {
		return nil, false
	}
	switch fields[0] {
	case "echo":
		rest := strings.TrimSpace(strings.TrimPrefix(seg, "echo"))
		for strings.HasPrefix(rest, "-") {
			flag, after, _ := strings.Cut(rest, " ")
			if strings.Trim(flag, "-neE") != "" {
				break
			}
			rest = strings.TrimSpace(after)
		}
		return literalWords(rest)
	case "printf":
		rest := strings.TrimSpace(strings.TrimPrefix(seg, "printf"))
		// Past the format, one word (it may hold spaces inside quotes).
		if rest != "" && (rest[0] == '\'' || rest[0] == '"') {
			if end := strings.IndexByte(rest[1:], rest[0]); end >= 0 {
				rest = rest[end+2:]
			}
		} else {
			_, rest, _ = strings.Cut(rest, " ")
		}
		return literalWords(rest)
	}
	return nil, false
}

// literalWords splits a list as the shell would hand it out, quotes dropped,
// `\n` as a break (echo -e, printf), and numeric brace lists and ranges
// ({1,2}, {1..3}) expanded. literal is false when a word expands at run time
// ($var, $(…), `…`, a glob), which is left out.
func literalWords(s string) (items []string, literal bool) {
	if strings.Contains(s, "$(") || strings.Contains(s, "`") {
		return nil, false // a command's output, whose words can't be told from it (seq 1 9)
	}
	literal = true
	s = strings.NewReplacer(`\n`, " ", `\t`, " ", `"`, "", `'`, "").Replace(s)
	for _, w := range strings.Fields(s) {
		if exp, ok := braceItems(w); ok {
			items = append(items, exp...)
			continue
		}
		if strings.ContainsAny(w, "$`()*?[]{}<>") {
			literal = false
			continue
		}
		items = append(items, w)
	}
	return items, literal
}

var (
	braceRange = regexp.MustCompile(`^#?\{(\d+)\.\.(\d+)\}$`)
	braceList  = regexp.MustCompile(`^\{(\d+(?:,\d+)+)\}$`)
)

// maxLoopItems caps a range, so a typo can't make millions.
const maxLoopItems = 500

// braceItems expands a numeric {a..b} or {a,b,c}.
func braceItems(w string) ([]string, bool) {
	if m := braceList.FindStringSubmatch(w); m != nil {
		return strings.Split(m[1], ","), true
	}
	m := braceRange.FindStringSubmatch(w)
	if m == nil {
		return nil, false
	}
	a, _ := strconv.Atoi(m[1])
	b, _ := strconv.Atoi(m[2])
	if b < a {
		a, b = b, a
	}
	if b-a >= maxLoopItems {
		return nil, false
	}
	var out []string
	for n := a; n <= b; n++ {
		out = append(out, strconv.Itoa(n))
	}
	return out, true
}

// textNames: text (a command, the script it ran, its output) names p: its
// address, or its repo and its number standing alone.
func textNames(text string, p *WatchedPR) bool {
	if text == "" {
		return false
	}
	if p.URL != "" && hasToken(text, p.URL, false) {
		return true
	}
	repo, n := p.Repo, p.Number
	if repo == "" || n == 0 {
		if m := prURLParts.FindStringSubmatch(p.URL); m != nil {
			repo = m[1]
			n, _ = strconv.Atoi(m[2])
		}
	}
	if repo == "" || n <= 0 {
		return false
	}
	return hasToken(strings.ToLower(text), strings.ToLower(repo), true) && hasToken(text, strconv.Itoa(n), true)
}

var prURLParts = regexp.MustCompile(`^https://github\.com/([^/]+/[^/]+)/pull/(\d+)$`)

// hasToken: tok is in text with nothing that would make it part of a longer
// name or number on either side (o/r in foo/r, 12 in 123, v1.12 or 12.5).
// before says the start is checked too; an address is always its own start,
// and only a digit after it makes it another PR's.
func hasToken(text, tok string, before bool) bool {
	for i := 0; ; {
		j := strings.Index(text[i:], tok)
		if j < 0 {
			return false
		}
		j += i
		end := j + len(tok)
		startOK := !before || j == 0 || !wordByte(text[j-1]) && text[j-1] != '.' && text[j-1] != '-'
		endOK := end == len(text)
		switch {
		case endOK:
		case !before:
			endOK = !isDigit(text[end])
		default:
			// A dot or dash ends it unless a name or number goes on after it.
			endOK = !wordByte(text[end]) && !(strings.IndexByte(".-", text[end]) >= 0 && end+1 < len(text) && wordByte(text[end+1]))
		}
		if startOK && endOK {
			return true
		}
		i = j + 1
	}
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// wordByte is part of a name or number.
func wordByte(c byte) bool {
	return c == '_' || isDigit(c) || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}
