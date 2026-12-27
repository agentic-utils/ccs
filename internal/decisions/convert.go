package decisions

import (
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// Turning an answered question into a decision, with no model: its title
// from the question's own header, words and answer.

// recommended is how whoever asked marks the option they'd take.
var recommended = regexp.MustCompile(`(?i)\s*[(\[](?:strongly )?recommended[)\]]|\s+[-–—]\s+recommended$`)

func dropRecommended(label string) (string, bool) {
	out := strings.TrimSpace(recommended.ReplaceAllString(label, ""))
	if out == "" {
		return label, false
	}
	return out, out != strings.TrimSpace(label)
}

// fromAsk is the decisions in one answered question call: one a question.
func fromAsk(conv *transcript.Conversation, a transcript.Ask, around transcript.AskAround) []Decision {
	at, err := time.Parse(time.RFC3339, a.AnswerTs)
	if err != nil {
		return nil
	}
	agent := transcript.KindName(*conv)
	key := a.ID
	if agent == "agy" { // its ids are steps, counted from 0 in each conversation
		key = conv.SessionID + "/" + a.ID
	}
	// Two questions can have identical wording but different targets.
	// Use a source-provided position and only fall back to unique text.
	positions := map[string]int{}
	for i, q := range a.Questions {
		if _, ok := positions[q.Question]; ok {
			positions[q.Question] = -1
		} else {
			positions[q.Question] = i
		}
	}
	answers := map[int]transcript.AskAnswer{}
	for _, x := range transcript.AnswersOf(a) {
		i := x.Number - 1
		if x.Number == 0 {
			var ok bool
			i, ok = positions[x.Question]
			if !ok {
				continue
			}
		}
		if i >= 0 && i < len(a.Questions) && x.Question == a.Questions[i].Question {
			answers[i] = x
		}
	}
	var out []Decision
	for i, q := range a.Questions {
		x, ok := answers[i]
		if !ok || strings.TrimSpace(x.Answer) == "" && strings.TrimSpace(x.Notes) == "" {
			continue // skipped
		}
		d := Decision{
			ID: NewID(agent, key, strconv.Itoa(i)), By: ByUser, Via: ViaTab, At: at.UTC(),
			Question: q.Question, Context: lead(around.Before), Why: strings.TrimSpace(x.Notes),
			Session: transcript.ShortTopic(*conv), SessionID: conv.SessionID,
			Agent: agent, Model: around.Model, Cwd: conv.Cwd,
		}
		if a.InCCS || a.HookAllowed {
			d.Via = ViaCCS
		}
		if x.Answer == "(notes only)" { // Claude Code's own words for a note with no choice
			x.Answer = ""
		}
		d.Options, d.Other = choose(q, x.Answer)
		if len(d.Chosen()) == 1 && askedBack.MatchString(d.Other) {
			continue // asked something back: not decided yet
		}
		d.Title = title(q.Header, q.Question, d)
		out = append(out, d)
	}
	return out
}

// askedBack is a typed reply that asks something instead of answering.
// "Can we just use Redis?" is an answer, so only plain questions count.
var askedBack = regexp.MustCompile(`(?is)^(?:(?:but|and|so|ok|okay|hmm+|hang on|wait|sorry),? )*(?:why|what|whats|what's|who|whose|where|when|which|how|is|are|am|was|were|do|does|did|has|have|had|isn't|aren't|doesn't|didn't|don't (?:we|you|they)|haven't|hasn't)\b[^\n]*\?\s*$`)

// choose marks the options answer names. What's left of it is the user's
// own words. Several choices are joined by ", ", which a label may hold too,
// so labels are looked for in the answer, the longest first.
func choose(q transcript.AskQuestion, answer string) ([]Option, string) {
	opts := make([]Option, len(q.Options))
	rest := strings.TrimSpace(answer)
	whole := -1
	for i, o := range q.Options {
		label, rec := dropRecommended(o.Label)
		opts[i] = Option{Label: label, Description: o.Description, Recommended: rec}
		if rest == strings.TrimSpace(o.Label) || rest == label {
			whole = i
		}
	}
	if whole >= 0 {
		opts[whole].Chosen = true
		return opts, ""
	}
	if !q.MultiSelect {
		return opts, rest
	}
	for {
		best, at := -1, 0
		for i, o := range q.Options {
			l := strings.TrimSpace(o.Label)
			if opts[i].Chosen || l == "" || best >= 0 && len(l) <= len(q.Options[best].Label) {
				continue
			}
			if k := segment(rest, l); k >= 0 {
				best, at = i, k
			}
		}
		if best < 0 {
			break
		}
		opts[best].Chosen = true
		l := strings.TrimSpace(q.Options[best].Label)
		before, after := strings.TrimSuffix(rest[:at], ", "), strings.TrimPrefix(rest[at+len(l):], ", ")
		switch {
		case before == "":
			rest = after
		case after == "":
			rest = before
		default:
			rest = before + ", " + after
		}
	}
	return opts, strings.TrimSpace(rest)
}

// segment is where label stands in answer as one of its ", "-joined parts,
// or -1.
func segment(answer, label string) int {
	for from := 0; from <= len(answer); {
		i := strings.Index(answer[from:], label)
		if i < 0 {
			return -1
		}
		i += from
		end := i + len(label)
		if (i == 0 || strings.HasSuffix(answer[:i], ", ")) && (end == len(answer) || strings.HasPrefix(answer[end:], ", ")) {
			return i
		}
		from = i + 1
	}
	return -1
}

// markdown drops the marks prose carries.
var markdown = strings.NewReplacer("**", "", "__", "", "`", "")

// notProse is a paragraph that isn't a sentence: a heading, list, table,
// quote or code.
var notProse = regexp.MustCompile(`^(?:#|[-*•] |\||>|` + "```" + `|\d+[.)] )`)

// lead is the end of what the session said before it asked: its last two
// sentences at most, "" unless the last paragraph is plain prose that says
// something by itself.
func lead(said string) string {
	paras := strings.Split(strings.TrimSpace(said), "\n\n")
	p := strings.TrimSpace(paras[len(paras)-1])
	if p == "" || notProse.MatchString(p) || strings.HasSuffix(p, ":") || strings.Contains(p, "\n- ") || strings.Contains(p, "\n|") {
		return ""
	}
	p = strings.Join(strings.Fields(markdown.Replace(p)), " ")
	s := sentences(p)
	if len(s) > 2 {
		s = s[len(s)-2:]
	}
	out := strings.Join(s, " ")
	if n := utf8.RuneCountInString(out); n < 25 || n > 500 {
		return ""
	}
	return out
}

// sentences splits s after . ! or ? before a space and a capital.
func sentences(s string) []string {
	var out []string
	from := 0
	for i := 0; i+2 < len(s); i++ {
		if strings.IndexByte(".!?", s[i]) < 0 || s[i+1] != ' ' {
			continue
		}
		r, _ := utf8.DecodeRuneInString(s[i+2:])
		if i-from < 4 || !(unicode.IsUpper(r) || unicode.IsDigit(r) || strings.ContainsRune("\"'(#", r)) || strings.HasSuffix(s[:i+1], "e.g.") || strings.HasSuffix(s[:i+1], "i.e.") {
			continue
		}
		out = append(out, s[from:i+1])
		from = i + 2
	}
	return append(out, s[from:])
}

// bare is an answer that says nothing without its question: yes, no, a
// number, "go ahead", "both", "the first one".
var bare = regexp.MustCompile(`(?i)^(?:(?:yes|yep|yeah|no|nope|ok|okay|sure|y|n|true|false|both|neither|all|none|either|any|skip|later|now|not now|not yet|wait|hold|stop|done|agreed?|correct|same|default|other|recommended|as (?:is|proposed|recommended|planned)|your (?:call|pick|choice)|you (?:choose|decide|pick)|go(?: ahead| for it)?|proceed|continue|approved?|confirm(?:ed)?|accept|looks good|lgtm|(?:the )?(?:first|second|third|last)(?: one)?|(?:option|plan|variant|approach) ?\w)(?:[ ,.;:(]|$).{0,24}|\W*\d+[\w%.]*(?: \w+)?)$`)

// pointing is a short answer that does something to what only the question
// names: "Fix it", "Merge now", "Keep both", "Post as drafted".
var pointing = regexp.MustCompile(`(?i)^(?:(?:just |please |don't |do not )?\w+(?: \w+)?(?: (?:it|them|this|that|these|those|both|all|everything|now|today|later|here|(?:all |the )?(?:one|two|three|four|five|six|both|rest|second|first|others?)|as (?:is|shown|drafted|planned|proposed|written|described|before|it is)|#?\d+))+(?:\b.{0,16})?|dismiss|merge|post|send|fix|close|keep|drop|delete|remove|leave|alongside)$`)

// vague is a header that doesn't name what was decided.
var vague = regexp.MustCompile(`(?i)^(?:next(?: steps?)?|approach|scope|decisions?|proceed|confirm(?:ation)?|question|choice|option|plan|action|go ahead|go|ok\??|ready|direction|path|how|what|which|when|where|why|who|fix|change|strategy|method|priority|preference|design|input|answer|review|verdict|status|follow[- ]?ups?|merges?|post|reply|q?\d+)\??$`)

// optionLetter is how some labels are numbered: "A: ", "2. ".
var optionLetter = regexp.MustCompile(`^(?:[A-Ha-h1-9][:.)]|\([A-Ha-h1-9]\))\s+`)

// title names the choice so that it makes sense alone: the header and the
// answer, or, when those don't, what the question asked or was about.
func title(header, question string, d Decision) string {
	header = strings.TrimSpace(strings.TrimRight(strings.TrimSpace(markdown.Replace(header)), "?:"))
	if vague.MatchString(header) {
		header = ""
	}
	answer := answerText(d)
	words := len(strings.Fields(answer))
	switch {
	case bare.MatchString(answer):
		if q := asked(question); q != "" {
			return pair(q, lowerFirst(answer))
		}
		if q := about(question); q != "" {
			return pair(upperFirst(answer), q)
		}
	case words <= 5 && pointing.MatchString(answer):
		if q := about(question); q != "" {
			return pair(upperFirst(answer), q)
		}
		if q := asked(question); q != "" {
			return pair(q, lowerFirst(answer))
		}
	case d.Other != "": // a reply typed to a question needs its subject
		if header == "" && words < 6 {
			if q := asked(question); q != "" {
				return pair(q, answer)
			}
		}
	case words >= 6:
		return Cut(upperFirst(answer), TitleMax)
	case header == "" && words < 4:
		if q := asked(question); q != "" {
			return pair(q, answer)
		}
		if q := about(question); q != "" {
			return pair(upperFirst(answer), q)
		}
	}
	if header == "" {
		return Cut(upperFirst(answer), TitleMax)
	}
	return Cut(upperFirst(header)+": "+answer, TitleMax)
}

// pair is "a: b" within TitleMax, the longer of the two giving way.
func pair(a, b string) string {
	const short = 50
	room := TitleMax - 2
	la, lb := utf8.RuneCountInString(a), utf8.RuneCountInString(b)
	if la+lb > room {
		if la > lb {
			b = Cut(b, max(short, room-la))
			a = Cut(a, room-utf8.RuneCountInString(b))
		} else {
			a = Cut(a, max(short, room-lb))
			b = Cut(b, room-utf8.RuneCountInString(a))
		}
	}
	return a + ": " + b
}

// answerText is the answer in one line: labels joined as a person would,
// or the first sentence of the user's own words.
func answerText(d Decision) string {
	c := d.Chosen()
	if len(c) == 0 { // only a note
		if d.Why == "" {
			return "none of the options"
		}
		c = []string{firstSentence(d.Why)}
	}
	if d.Other != "" {
		c[len(c)-1] = firstSentence(d.Other)
	}
	for i := range c {
		c[i] = optionLetter.ReplaceAllString(markdown.Replace(c[i]), "")
	}
	if len(c) == 1 {
		return c[0]
	}
	return strings.Join(c[:len(c)-1], ", ") + " and " + c[len(c)-1]
}

func firstSentence(s string) string {
	return strings.TrimRight(sentences(strings.Join(strings.Fields(s), " "))[0], ".")
}

// opener is how a question asks leave to do something; what follows it says
// what.
var opener = regexp.MustCompile(`(?i)^(?:(?:so|and|also|then|now|bharat),? )*(?:(?:shall|should|may|can|could) (?:i|we)(?: now| also)?|(?:do you|would you)(?: still)? (?:want|like) (?:me |us )?to|(?:are you |is it )?ok(?:ay)?(?: for me| if i)?(?: to)?|happy for me to|want me to) `)

// unclear is a question that names its subject only by a pronoun, or none.
var unclear = regexp.MustCompile(`(?i)\b(?:it|this|that|them|these|those|the (?:first|second|rest|fix|other)|which of (?:its|the))\b`)

// generic is a question that would fit anything: "What should I do",
// "How should I handle this", "What should I tell him".
var generic = regexp.MustCompile(`(?i)^(?:what|how|which|when|where)\b(?: \w+)? (?:should|shall|do|would|can|could) (?:i|we|you)(?: want(?: me)?| like(?: me)?)?(?: to)?(?: \w+){0,2}$|\b(?:him|her)$`)

// asked is the sentence question asks with, for a title: without its mark,
// and without "Shall I". "" when it doesn't say what it's about.
func asked(question string) string {
	s := sentences(strings.Join(strings.Fields(markdown.Replace(question)), " "))
	pick := s[len(s)-1]
	for i := len(s) - 1; i >= 0; i-- {
		if strings.HasSuffix(s[i], "?") {
			pick = s[i]
			break
		}
	}
	pick = strings.TrimRight(opener.ReplaceAllString(strings.TrimSpace(pick), ""), "?.:! ")
	if len(s) > 1 && (unclear.MatchString(pick) || generic.MatchString(pick) || len(strings.Fields(pick)) < 3) {
		return ""
	}
	return upperFirst(pick)
}

// about is the first sentence of a question that explains before it asks,
// "" for one that only asks.
func about(question string) string {
	s := sentences(strings.Join(strings.Fields(markdown.Replace(question)), " "))
	for _, x := range s[:len(s)-1] {
		if len(strings.Fields(x)) >= 4 {
			return strings.TrimRight(x, "?.:! ")
		}
	}
	return ""
}

func upperFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	// A name such as ccs or gRPC keeps its case.
	word, _, _ := strings.Cut(s, " ")
	if !unicode.IsLower(r) || strings.ContainsAny(word, "._-/0123456789") || strings.IndexFunc(word[n:], unicode.IsUpper) >= 0 {
		return s
	}
	return string(unicode.ToUpper(r)) + s[n:]
}

func lowerFirst(s string) string {
	word, _, _ := strings.Cut(s, " ")
	if strings.IndexFunc(word[min(1, len(word)):], unicode.IsUpper) >= 0 || word == "I" {
		return s
	}
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToLower(r)) + s[n:]
}
