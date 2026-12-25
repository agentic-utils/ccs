package decisions

import (
	"cmp"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// What a decision was about, for a list that shows it over the answer. No
// model: the sentence of the question that asks, and when that says only
// "it" or "this", what the question said before it.

// About is what d was about, in at most limit characters: its subject, else
// for an answer what was asked, else its title.
func (d Decision) About(limit int) string {
	if d.Subject != "" {
		return shorten(line(d.Subject, TitleMax), limit) // an older ccs keeps it as it came
	}
	if d.By == ByAgent || strings.TrimSpace(d.Question) == "" {
		return shorten(d.Title, limit)
	}
	ps := pieces(d.Question)
	at := asking(ps)
	ask := ps[at]
	header := d.header()
	n := telling(ask)
	before := setting(ps, at)
	if need := standsAlone(ask); n > need || n == need && before == "" {
		if n < 6 && header != "" && !mentions(ask, header) && utf8.RuneCountInString(header+ask)+2 <= limit {
			return header + ": " + lowerFirst(ask)
		}
		return shorten(ask, limit)
	}
	if before == "" {
		before = setting(pieces(d.Background()), -1)
	}
	switch {
	case before == "" && header != "" && !mentions(ask, header):
		return shorten(header+": "+lowerFirst(ask), limit)
	case before == "":
		return shorten(ask, limit)
	}
	if !strings.ContainsAny(before[len(before)-1:], ".!?…") {
		before += "."
	}
	if whole := before + " " + ask; utf8.RuneCountInString(whole) <= limit {
		return whole
	}
	const least = 45 // characters of what came before, or it says too little
	if room := limit - utf8.RuneCountInString(ask) - 1; n > 0 && room >= least {
		return shorten(before, room) + " " + ask
	}
	if n >= 3 { // no room for both: what it asks says more
		return shorten(ask, limit)
	}
	return shorten(before, limit)
}

// Background is what the session said before it asked, for a question that
// says nothing without it, else "": it's often about something else. An
// agent's own is why it had to choose.
func (d Decision) Background() string {
	if d.By == ByAgent || d.Context == "" {
		return d.Context
	}
	ps := pieces(d.Question)
	at := asking(ps)
	if telling(ps[at]) >= standsAlone(ps[at]) || setting(ps, at) != "" {
		return ""
	}
	return d.Context
}

// Paragraphs is the question in full, to be read: its own paragraphs, a long
// one split between sentences, and what it asks on its own.
func (d Decision) Paragraphs() []string {
	const long = 280
	var out []string
	for _, l := range strings.Split(d.Question, "\n") {
		l = strings.TrimSpace(markdown.Replace(l))
		if utf8.RuneCountInString(l) <= long {
			out = append(out, l) // a blank one too: the gap there was
			continue
		}
		para := ""
		add := func() {
			if para != "" {
				out = append(out, para, "")
			}
			para = ""
		}
		for _, s := range sentences(l) {
			if asks := strings.HasSuffix(s, "?"); para != "" && (asks || utf8.RuneCountInString(para+s) > long) {
				add()
			}
			para = strings.TrimSpace(para + " " + s)
		}
		add()
	}
	var tidy []string
	for _, l := range out {
		if l != "" || len(tidy) > 0 && tidy[len(tidy)-1] != "" {
			tidy = append(tidy, l)
		}
	}
	if n := len(tidy); n > 0 && tidy[n-1] == "" {
		tidy = tidy[:n-1]
	}
	return tidy
}

// Answer is what was decided, in one line: the options taken, then the
// user's own words, in full. An agent's own with a subject says it in its
// title.
func (d Decision) Answer() string {
	if d.Subject != "" && d.By == ByAgent {
		return d.Title
	}
	c := d.Chosen()
	if len(c) == 0 {
		if d.Why == "" {
			return "none of the options"
		}
		c = []string{d.Why}
	}
	for i := range c {
		c[i] = optionLetter.ReplaceAllString(flat(c[i]), "")
	}
	if len(c) == 1 {
		return c[0]
	}
	return strings.Join(c[:len(c)-1], ", ") + " and " + c[len(c)-1]
}

// header is the question's own short name ("Retries"), which only the title
// keeps ("Retries: 3"), "" when the title was made another way.
func (d Decision) header() string {
	h, rest, ok := strings.Cut(d.Title, ": ")
	if !ok || utf8.RuneCountInString(h) > 24 {
		return ""
	}
	answer := answerText(d)
	if !strings.HasPrefix(answer, strings.TrimRight(rest, "…")) || strings.EqualFold(h, answer) {
		return ""
	}
	return h
}

var (
	ghAddress = regexp.MustCompile(`https?://github\.com/[\w.-]+/([\w.-]+)/(?:pull|issues)/(\d+)(?:[/#?][^\s)]*)?`)
	mdLink    = regexp.MustCompile(`\[([^\[\]]+)\]\(https?://[^\s()]+\)`)
	address   = regexp.MustCompile(`https?://(?:www\.)?([^\s/)]+)[^\s)]*`)
	aside     = regexp.MustCompile(`\s*\([^()]*\)`)
	bullet    = regexp.MustCompile(`^(?:[-*•>#]+|\d+[.)])\s+`)
)

// flat is s on one line, without markdown, a PR's address as repo#12 and any
// other as its site.
func flat(s string) string {
	s = strings.Join(strings.Fields(markdown.Replace(s)), " ")
	s = mdLink.ReplaceAllString(s, "$1")
	return address.ReplaceAllString(ghAddress.ReplaceAllString(s, "$1#$2"), "$1")
}

// draft is a long quotation: a message shown to be approved, whose sentences
// aren't the question's.
var draft = regexp.MustCompile(`"[^"\n]{90,}"|“[^”\n]{90,}”`)

// mark is where a question ends inside a line.
var mark = regexp.MustCompile(`\? +`)

// pieces is question's sentences, a line break ending one too and any draft
// it quotes left out. Never empty.
func pieces(question string) []string {
	question = draft.ReplaceAllString(question, "…")
	var out []string
	for _, l := range strings.Split(question, "\n") {
		if l = bullet.ReplaceAllString(flat(l), ""); l != "" {
			for _, s := range sentences(l) {
				out = append(out, strings.Split(mark.ReplaceAllString(s, "?\n"), "\n")...)
			}
		}
	}
	if len(out) == 0 {
		return []string{flat(question)}
	}
	return out
}

// asking is which of ps asks: the first question that says what it's about,
// else the last one, else the last sentence.
func asking(ps []string) int {
	last := -1
	for i, p := range ps {
		if strings.HasSuffix(strings.TrimRight(p, `"')*`), "?") {
			if last = i; telling(p) >= standsAlone(p) {
				return i
			}
		}
	}
	if last < 0 {
		return len(ps) - 1
	}
	return last
}

// people are words for someone or some things named before: nothing else in
// the sentence says who.
var people = regexp.MustCompile(`(?i)\b(?:they|them|their|these|those|her|him|he|she|his)\b`)

// dangling is a sentence that starts from the one before it.
var dangling = regexp.MustCompile(`(?i)^(?:it|its|they|them|this|that|these|those|both|each|he|she|also|but|and|so)\b`)

var pointer = regexp.MustCompile(`(?i)\b(?:it|its|this|that|there|ones?|both|either|the (?:first|second|rest|other|others|two|three|four))\b`)

// standsAlone is how many telling words s needs to be understood by itself:
// more when it points at something said before.
func standsAlone(s string) int {
	switch {
	case people.MatchString(s):
		return 6
	case pointer.MatchString(s):
		return 4
	}
	return 3
}

// common are words that don't say what a question is about.
var common = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`a an the and or but so if then than as at by for from in into of off on onto out over to up with without about
		i me my we us our you your he him his she her it its they them their this that these those there here one ones both either all any some each
		is are was were be been being am do does did done has have had can could shall should will would may might must
		what which who whom whose when where why how whether not no yes ok okay now still also too just only again already instead first next later before after
		want like prefer happen go going get got take make made let use handle handled deal proceed continue fix fixed merge merged close closed keep kept
		approve send post reply open add change work rather happy good right best way option options approach thing things pr prs mr happens lands land put
		nothing everything something yet today once second rest other others two three four don't it's i'd i'll you'd what's that's leave start done tell say said think look`) {
		m[w] = true
	}
	return m
}()

// telling is how many words of s say what it's about. A bare PR or ticket
// number doesn't.
func telling(s string) int {
	n := 0
	for _, w := range strings.Fields(refs.ReplaceAllString(s, " ")) {
		w = strings.ToLower(strings.TrimFunc(w, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }))
		if strings.IndexFunc(w, unicode.IsLetter) >= 0 && !common[w] {
			n++
		}
	}
	return n
}

// reply is how an answer to the user starts, before it says anything.
var reply = regexp.MustCompile(`(?i)^(?:you're right|you are right|good (?:news|catch|point|question)|done|checked|agreed|noted|yes|no|ok|okay|update|correction|understood)\s*[:,.!-]\s*`)

// setting is the first sentence before ps[at] that says what it's about, or
// failing that one after it (any of ps for -1), "" for none. One with more to it comes first.
func setting(ps []string, at int) string {
	short := ""
	if at >= 0 {
		ps = append(ps[:at:at], ps[at+1:]...)
	}
	for _, p := range ps {
		said := reply.ReplaceAllString(strings.TrimLeft(p, "( "), "")
		if telling(said) < 3 {
			continue
		}
		if said != p {
			said = upperFirst(said)
		}
		if telling(said) > 3 && !dangling.MatchString(said) {
			return said
		}
		short = cmp.Or(short, said)
	}
	return short
}

// mentions: s already has every telling word of header.
func mentions(s, header string) bool {
	s = strings.ToLower(s)
	for _, w := range strings.Fields(strings.ToLower(header)) {
		if !common[w] && !strings.Contains(s, strings.TrimSuffix(w, "s")) {
			return false
		}
	}
	return true
}

// clause is where a sentence can stop and still say something.
var clause = regexp.MustCompile(`[,;:] | [-–—] | (?:and|but|because|which|while|so|since|although|whereas|unless|until) `)

// loose are words nothing should stop on.
var loose = regexp.MustCompile(`(?i)(?:[ ,]+(?:a|an|the|to|of|in|on|at|by|for|from|with|and|or|is|are|was|were|be|its|his|her|their|your|my|our|that|than|as))+$`)

// shorten is s in at most limit characters: without its asides if that's
// enough, else cut after a clause, else after a word.
func shorten(s string, limit int) string {
	s = flat(s)
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	if t := strings.TrimSpace(aside.ReplaceAllString(s, "")); telling(t) >= 2 {
		if s = t; utf8.RuneCountInString(s) <= limit {
			return s
		}
	}
	head := string([]rune(s)[:max(limit-1, 1)])
	end := -1
	for _, m := range clause.FindAllStringIndex(head, -1) {
		if m[0] >= len(head)*3/5 {
			end = m[0]
		}
	}
	if end < 0 {
		return loose.ReplaceAllString(strings.TrimSuffix(Cut(s, limit), "…"), "") + "…"
	}
	return strings.TrimRight(head[:end], " ,;:.-–—") + "…"
}
