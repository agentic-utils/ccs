package mcp

import (
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// What a child's message needs of the user, one need at a time, so its
// parent is told of each once and not again at the end of every turn that
// repeats it. Two needs are the same when the later one names nothing the
// earlier didn't: telling a need twice costs a turn, never telling one costs
// the user's answer, so any new word that carries meaning makes it new.

// toldKeep is how long a need or PR step stays told: one still open after a
// week is told again.
const toldKeep = 7 * 24 * time.Hour

// need is one thing a message asks of the user.
type need struct {
	Why string // as triage's reason says it
	Key string // the text that identifies it
	PR  string // the PR it is about when it's only "ready to merge", else ""
	Ask bool   // a question: one new word makes it another
}

// toldRec is what a child's parent has been told: child-notices.json's Told,
// by child session id.
type toldRec struct {
	ParentID string     `json:"parent_id"` // another parent hasn't been told
	Needs    []toldItem `json:"needs,omitempty"`
	Acts     []toldItem `json:"acts,omitempty"` // PR steps: "opened r#12", "set auto-merge on r#12"
}

type toldItem struct {
	Text string    `json:"text"`
	PR   string    `json:"pr,omitempty"`
	At   time.Time `json:"at"`
}

// needsOf is every need in a turn that ended with said, in classify's order;
// ready are the PRs only the user's go holds.
func needsOf(said string, ready []string) []need {
	var out []need
	add := func(n need) {
		if n.Key != "" && !slices.ContainsFunc(out, func(o need) bool { return o.Key == n.Key }) {
			out = append(out, n)
		}
	}
	if q := transcript.ClosingQuestion(said); q != "" {
		add(need{Why: "its last message asks: " + lastLine(q, 160), Key: keyIn(said, lastSentence(q)), Ask: true})
	}
	for _, loc := range askedToRunAll(said) {
		key := keyIn(said, matchedAt(said, loc, 1000))
		if cmd := bangCommand.FindString(said[loc[0]:]); cmd != "" {
			key = cmd // the command is the need, whatever it is wanted for
		}
		add(need{Why: "asks you to run a command: " + matchedAt(said, loc, 160), Key: key})
	}
	if !notForYou.MatchString(said) {
		for _, loc := range addressedAll(said) {
			lead, ask := matchedAt(said, loc, 160), strings.HasSuffix(said[loc[0]:loc[1]], "?")
			items := listedUnder(said, loc[1])
			if len(items) == 0 {
				add(need{Why: "waits on you: " + lead, Key: keyIn(said, matchedAt(said, loc, 1000)), Ask: ask})
			}
			for _, it := range items {
				add(need{Why: "waits on you: " + cut(transcript.CleanText(it), 160), Key: itemKey(said, it)})
			}
		}
	}
	for _, pr := range ready {
		add(need{Why: github.PRName(pr) + " ready to merge: needs your go", Key: pr, PR: pr})
	}
	return out
}

// listedUnder is what a line such as "Still waiting on you:" introduces when
// the match ending at end is in one: its list's items, else the line under
// it; nil when the line isn't one.
func listedUnder(s string, end int) []string {
	rest := s[end:]
	line, under, _ := strings.Cut(rest, "\n")
	if l := strings.Trim(line, "*_ "); l != ":" && !(l == "" && strings.HasSuffix(strings.TrimRight(s[:end], "*_ "), ":")) {
		return nil
	}
	var items []string
	for _, l := range strings.Split(under, "\n") {
		t := strings.TrimSpace(l)
		switch {
		case t == "":
		case listItem.MatchString(l):
			items = append(items, strings.TrimSpace(listItem.ReplaceAllString(l, "")))
		case len(items) == 0:
			return []string{t}
		case strings.HasPrefix(l, " "): // the item goes on
			items[len(items)-1] += " " + t
		default:
			return items
		}
	}
	return items
}

// keyIn is the text that identifies the need text states: itself, or when it
// says too little to tell it from another ("Shall I go ahead?"), its line,
// else the whole message.
func keyIn(said, text string) string {
	flat := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	text = flat(text)
	if !thin(text) {
		return text
	}
	for _, l := range strings.Split(said, "\n") {
		if l = flat(l); strings.Contains(l, text) && !thin(l) {
			return l
		}
	}
	return flat(said)
}

// bangCommand is a command to run in the session's prompt: "`! make login`".
var bangCommand = regexp.MustCompile("^`! [^`\n]+`")

// itemKey is a list item's: a list's items are short, and tell themselves
// apart in fewer words than a sentence does.
func itemKey(said, item string) string {
	if len(needWords(item)) > 0 {
		return strings.Join(strings.Fields(item), " ")
	}
	return keyIn(said, item)
}

func lastSentence(line string) string {
	body := strings.TrimRight(line, "?)*_` ")
	if ends := sentenceEnd.FindAllStringIndex(body, -1); len(ends) > 0 {
		return line[ends[len(ends)-1][1]:]
	}
	return line
}

func thin(s string) bool { return len(needWords(s)) < 3 }

var (
	prAddress = regexp.MustCompile(`https?://github\.com/[^/\s]+/([^/\s]+)/pull/(\d+)`)
	linkTo    = regexp.MustCompile(`\]\([^)\s]*\)`)
	anyURL    = regexp.MustCompile(`https?://\S+`)
	clockTime = regexp.MustCompile(`\b\d{1,2}:\d{2}(:\d{2})?( ?(UTC|GMT|BST|am|pm))?\b`)
	needWord  = regexp.MustCompile(`#?[\p{L}\p{N}][\p{L}\p{N}_'’]*`)
)

// fillWords say that something is needed, not what: a need reworded with
// others of them is the same need.
var fillWords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`a an the this that these those it its it's they them their there here
		i i'll i'm i've i'd me my you you've you'll you're your yours we our and or but so then than as at by for from in into of on to
		with is are was be been being am do does did done have has had will would should could can may might shall
		want like if when once until while still now just also only already yet again soon both either
		need needs needed wait waits waiting go ahead ready okay ok yes please say tell let know give given call decision
		approval answer input move next step open remains remain left nothing else changed same before above earlier last
		new update question asks ask asking separately explained below today any more either while though one thing things item items what which who how`) {
		m[w] = true
	}
	return m
}()

// needWords is what a need names: its words but the fill ones, plurals and
// tenses folded, with PRs as repo and number however they were written.
func needWords(s string) []string {
	s = prAddress.ReplaceAllString(s, " $1 #$2 ")
	s = linkTo.ReplaceAllString(s, "] ")
	s = anyURL.ReplaceAllStringFunc(s, func(u string) string { return strings.Trim(u, ".,)>") })
	s = clockTime.ReplaceAllString(s, " ")
	var out []string
	for _, w := range needWord.FindAllString(strings.ToLower(s), -1) {
		w = strings.ReplaceAll(w, "’", "'")
		if fillWords[w] || len(w) == 1 && (w[0] < '0' || w[0] > '9') {
			continue
		}
		if w = stem(w); !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}

// stem folds "merges", "merged" and "merging" into one.
func stem(w string) string {
	if strings.HasPrefix(w, "#") || strings.ContainsAny(w, "0123456789") {
		return w
	}
	w = strings.TrimSuffix(w, "'s")
	for _, end := range []string{"ing", "ed", "es", "s", "e"} {
		if t := strings.TrimSuffix(w, end); t != w && len(t) >= 4 {
			return t
		}
	}
	return w
}

// sameNeed: n says nothing told didn't. A need that names much less than
// told is another one, or told in passing: "delete the backups?" after
// "delete the backups of the old index?".
func sameNeed(n need, told toldItem) bool {
	switch {
	case n.PR != "" && told.PR != "":
		return n.PR == told.PR
	case n.PR != "":
		return onlyMerges(told.Text, n.PR)
	case told.PR != "":
		return !n.Ask && onlyMerges(n.Key, told.PR)
	case n.Key == told.Text:
		return true
	}
	now, then := needWords(n.Key), needWords(told.Text)
	var novel []string
	number := false // both name the same PR, ticket or number
	for _, w := range now {
		if !slices.Contains(then, w) {
			novel = append(novel, w)
		} else {
			number = number || strings.ContainsAny(w, "0123456789")
		}
	}
	if len(now) < 3 && (n.Ask || !number) || 3*len(now) < 2*len(then) {
		return false
	}
	if n.Ask || !number || strings.ContainsAny(strings.Join(novel, ""), "0123456789") {
		return len(novel) == 0
	}
	return 4*len(novel) <= len(now) // the same PR's need, reworded
}

// onlyMerges: text asks for nothing but the go to merge pr, which is what
// "ready to merge" says.
func onlyMerges(text, pr string) bool {
	of := append(needWords(pr), "merg")
	words := needWords(text)
	return slices.ContainsFunc(words, func(w string) bool { return strings.HasPrefix(w, "#") }) &&
		!slices.ContainsFunc(words, func(w string) bool { return !slices.Contains(of, w) })
}

// newNeeds is the needs t's parent hasn't been told of.
func (t toldRec) newNeeds(needs []need) []need {
	var out []need
	for _, n := range needs {
		if !slices.ContainsFunc(t.Needs, func(o toldItem) bool { return sameNeed(n, o) }) {
			out = append(out, n)
		}
	}
	return out
}

// newActs is the PR steps t's parent hasn't been told of. One that couldn't
// be named ("opened a PR") may be any PR, so it is always news.
func (t toldRec) newActs(acts []string) []string {
	var out []string
	for _, a := range acts {
		if strings.HasSuffix(a, " a PR") || !slices.ContainsFunc(t.Acts, func(o toldItem) bool { return o.Text == a }) {
			out = append(out, a)
		}
	}
	return out
}

// told adds what a delivered notice said.
func (t *toldRec) told(needs []need, acts []string, now time.Time) {
	for _, n := range needs {
		t.Needs = append(t.Needs, toldItem{Text: n.Key, PR: n.PR, At: now})
	}
	for _, a := range acts {
		t.Acts = append(t.Acts, toldItem{Text: a, At: now})
	}
}

// fresh is t without what is older than toldKeep.
func (t toldRec) fresh(now time.Time) toldRec {
	old := func(i toldItem) bool { return now.Sub(i.At) > toldKeep }
	t.Needs = slices.DeleteFunc(slices.Clone(t.Needs), old)
	t.Acts = slices.DeleteFunc(slices.Clone(t.Acts), old)
	return t
}

// settled drops what has been dealt with: every need of the message once the
// user has spoken to the child, and a PR's once it is open and no longer
// ready, so it is news when it is ready again.
func (t toldRec) settled(userSpoke bool, prs []TriagePR) toldRec {
	t.Needs = slices.DeleteFunc(slices.Clone(t.Needs), func(i toldItem) bool {
		if i.PR == "" {
			return userSpoke
		}
		return slices.ContainsFunc(prs, func(p TriagePR) bool { return p.PR == i.PR && p.Group != "ready" })
	})
	return t
}

// needsLabel says what is needed, every new need named (a notice marks them
// all told), PRs that are only ready to merge together.
func needsLabel(needs []need) string {
	var why, ready []string
	for _, n := range needs {
		if n.PR != "" {
			ready = append(ready, github.PRName(n.PR))
		} else {
			why = append(why, n.Why)
		}
	}
	if len(ready) > 0 {
		why = append(why, strings.Join(ready, ", ")+" ready to merge: needs your go")
	}
	return toldBuckets[BucketWaitingOnUser] + " (" + strings.Join(why, "; ") + ")"
}

// readyPRs is the PRs of row that only wait for the user's go.
func readyPRs(row TriageRow) []string {
	var out []string
	for _, p := range row.OpenPRs {
		if p.Group == "ready" {
			out = append(out, p.PR)
		}
	}
	return out
}
