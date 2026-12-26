package mcp

import (
	"regexp"
	"strings"
)

// Whether a session's last message hands the user something to do now. The
// words alone don't say: "waiting on you" is also in "nothing is waiting on
// you", in a quoted label and in the description of a feature. Each match is
// read in its clause before it counts. A match that can be read either way
// counts: a missed need costs more than a needless look.

// asksToRun: its message asks the user to run a command themselves. "You
// can run this in your terminal" is an offer, not one.
var asksToRun = regexp.MustCompile("(?i)\\b(please run|(can|could|would) you (please )?run|need you to run|you('ll| will)? need to run|you need to run|run (this|it|that) yourself)\\b|`! ")

// waitsOnYou: its message hands the next step to the user ("send me the
// link once it's open"). An offer isn't one: "let me know if you'd like…",
// "send me a message if anything breaks".
var waitsOnYou = regexp.MustCompile(`(?i)\b(send me (the|a|your) (link|url|address|id|name|token|key|output|logs?|screenshot|details|answer|number)|tell me (when|once)|ping me (when|once)|once you('ve| have)|when you('ve| have)|wait(ing|s) (on|for) (you|your)|over to you|ready for your (go|approval|decision|review)|needs? your (go|approval|decision|input|answer|ok|okay|yes|call|say|sign-off|login|review|merge)|needs? you to|(once|when|until) you give (me )?(it |the |your )?(go|word|ok|say)|(is|are|still) yours to (do|run|merge|send|answer|decide)|still needs? you)\b|\bneeds you:|\b(shall I|should I|do you want me to|would you like me to) [^.?!\n]*\?`)

// notForYou: its message says outright the user has nothing to do, which
// outweighs any "tell me when" in it.
var notForYou = regexp.MustCompile(`(?i)\b(nothing (for you|you need|needed from you|for you to do)( to do)?|no action (is )?(needed|required) (from|by) you|you (don't|do not) need to do anything|no need for you to do anything)\b`)

var (
	// notAddressed is what before a "tell me when" makes it a statement about
	// something else ("the watch will tell me when"), not a request to the user.
	notAddressed = regexp.MustCompile(`(?i)\b(will|'ll|would|should|can|could|to|which|that)\s+$`)
	// clauseEnd ends a clause, so a "not" or "nothing" before it doesn't
	// reach the match: "nothing has changed: it needs your go", "it isn't
	// merged and needs your go".
	clauseEnd = regexp.MustCompile(`(?i)[.,:;!?()|\n]|\s[-–—]\s|\b(and|but|so|because|until|since|as|except|if|when|while|which|that|who)\b`)
	// negated: the clause so far says nobody or nothing waits.
	negated = regexp.MustCompile(`(?i)\b(nothing|none|nobody|neither|no longer|without)\b|\bno (\w+ ){0,3}\w+ (is|are|needs?|waits?)\b|\b(not|never|\w+n't|isn’t|aren’t|doesn’t|don’t) (\w+ )?$`)
	// exceptFor after a "nothing needs your go" names what does.
	exceptFor = regexp.MustCompile(`(?i)^[^.!?\n]*\b(except|apart from|other than|besides|beyond|but)\b`)
	// wasWaiting: over by the time it was written, unless the clause says
	// it's only the last that is known.
	wasWaiting = regexp.MustCompile(`(?i)\b(was|were|had been) (\w+ )?$`)
	lastKnown  = regexp.MustCompile(`(?i)\b(last|when I)\b`)
	// dealtWith, straight after the match, says the need has been met.
	dealtWith = regexp.MustCompile(`(?i)^[^.!?\n]{0,60}, (which|and|but) you('ve| have)? ?(since |already |now |just )?(gave|given|did|done|have|answered|approved|merged|said)\b`)
	// describes: the words name a kind of thing a program shows or does, not
	// something waiting now ("jumps to sessions waiting on you", "a list of
	// everything waiting on you", "when a session needs your approval").
	describes = regexp.MustCompile(`(?i)\b(to|for|of|with|shows?|lists?|marks?|finds?|counts?|any|each|every|never) (everything|anything|whatever|sessions?|questions?|prompts?|PRs|todos|items|things)( that| which)?( is| are|'s|'re)? $|\b(lists|marks|shows|counts|calls|flags) (\w+ ){1,3}as $`)
	// supposes: a case that may come up, not one that has ("when a session
	// needs your approval", "I'll say when it's ready for your go").
	supposes = regexp.MustCompile(`(?i)(\b(when|whenever|if|whether|until|while|never|from|on) (a|an|any|one)( \w+){0,2}( that| which)?( is| are|'s|'re)?|\b(when|whenever|if|whether|until) (it|they|that|one)( is| are|'s|'re)?) $`)
	// presents: the sentence hands over such a list ("Here's everything
	// waiting on you:"), so it isn't a description.
	presents = regexp.MustCompile(`(?i)\b(here('s| is| are)|there('s| is| are)|below|these|this is|still|left|now|couple|few|several|same)\b`)
	// needsNobody follows a "Needs you:" heading with nothing under it.
	needsNobody = regexp.MustCompile(`(?i)^[\s*_]*(nothing|none|no one|nobody|no\b|-\s*$|–|—)`)
	// behaves follows a "Needs you:" that names a part of a program, in a
	// summary of what changed: a rule about it ("never", "no longer"), not
	// something to do. aboutYou in that sentence makes it a need after all.
	behaves  = regexp.MustCompile(`(?i)^[^.?!\n]*\b(never|no longer|always)\b`)
	aboutYou = regexp.MustCompile(`(?i)^[^.?!\n]*(\b(you|your|please)\b|\?)`)
	// passedOn: the "tell me when" is what the session told someone else.
	passedOn = regexp.MustCompile(`(?i)\b(I've |I have |I )(asked|told|messaged|briefed|instructed)\b`)
	needs    = regexp.MustCompile(`(?i)^needs? `) // "each PR needs your go" says so of each
	toMe     = regexp.MustCompile(`(?i)^(send|tell|ping) me\b`)
	untilYou = regexp.MustCompile(`(?i)^(once|when|until) `)
	listItem = regexp.MustCompile(`^\s*([-*]|\d+[.)])\s`)
)

// addressed is waitsOnYou's first match that hands a step to the user now;
// nil when none does.
func addressed(s string) []int { return firstLoc(addressedAll(s)) }

// askedToRun is asksToRun's first match outside quoted text; nil when none.
func askedToRun(s string) []int { return firstLoc(askedToRunAll(s)) }

func askedToRunAll(s string) [][]int {
	var out [][]int
	for _, loc := range asksToRun.FindAllStringIndex(s, -1) {
		if s[loc[0]] == '`' || !quoted(s, loc) {
			out = append(out, loc)
		}
	}
	return out
}

func firstLoc(locs [][]int) []int {
	if len(locs) == 0 {
		return nil
	}
	return locs[0]
}

// addressedAll is every match of waitsOnYou that hands a step to the user.
func addressedAll(s string) [][]int {
	var out [][]int
	for _, loc := range waitsOnYou.FindAllStringIndex(s, -1) {
		if handsOver(s, loc) {
			out = append(out, loc)
		}
	}
	return out
}

// handsOver reads the match at loc in its sentence.
func handsOver(s string, loc []int) bool {
	before, after := s[:loc[0]], s[loc[1]:]
	if notAddressed.MatchString(before[max(0, len(before)-12):]) || quoted(s, loc) {
		return false
	}
	match := s[loc[0]:loc[1]]
	if strings.EqualFold(match, "needs you:") {
		return !needsNobody.MatchString(after) && (!behaves.MatchString(after) || aboutYou.MatchString(after))
	}
	sentence := before
	if ends := sentenceEnd.FindAllStringIndex(before, -1); len(ends) > 0 {
		sentence = before[ends[len(ends)-1][1]:]
	}
	clause := sentence
	if ends := clauseEnd.FindAllStringIndex(sentence, -1); len(ends) > 0 {
		clause = sentence[ends[len(ends)-1][1]:]
	}
	switch {
	case negated.MatchString(clause) && !untilYou.MatchString(match): // "I won't merge until you give the go" is a need
		return exceptFor.MatchString(after)
	case wasWaiting.MatchString(clause) && !lastKnown.MatchString(sentence):
		return false
	case dealtWith.MatchString(after):
		return false
	case supposes.MatchString(sentence),
		describes.MatchString(sentence) && !needs.MatchString(match) && !presents.MatchString(sentence):
		return false
	case toMe.MatchString(match) && passedOn.MatchString(sentence+leadIn(before)):
		return false
	}
	return true
}

// leadIn is the line that introduces the list before's last line is an item
// of, "" when it isn't one.
func leadIn(before string) string {
	lines := strings.Split(before, "\n")
	if !listItem.MatchString(lines[len(lines)-1] + " ") {
		return ""
	}
	for i := len(lines) - 2; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" && !listItem.MatchString(lines[i]) {
			if strings.HasSuffix(l, ":") {
				return " " + l
			}
			return ""
		}
	}
	return ""
}

// quoted: the match at loc is someone's words or a label, not the session's
// own: inside quotation marks, a code span or fence, or a block quote.
func quoted(s string, loc []int) bool {
	start := strings.LastIndexByte(s[:loc[0]], '\n') + 1
	end := len(s)
	if i := strings.IndexByte(s[loc[1]:], '\n'); i >= 0 {
		end = loc[1] + i
	}
	before, after := s[start:loc[0]], s[loc[1]:end]
	if strings.HasPrefix(strings.TrimSpace(before), ">") {
		return true
	}
	for _, q := range []string{`"`, "`"} {
		if strings.Count(before, q)%2 == 1 && strings.Contains(after, q) {
			return true
		}
	}
	if strings.LastIndex(before, "“") > strings.LastIndex(before, "”") && strings.Contains(after, "”") {
		return true
	}
	fences := 0
	for _, l := range strings.Split(s[:start], "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fences++
		}
	}
	return fences%2 == 1
}
