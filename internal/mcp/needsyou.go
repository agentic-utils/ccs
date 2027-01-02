package mcp

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// What needs the user now: one rule, one order and one set of words for the
// list's Tab and ^Y (internal/tui/needs.go) and ccs serve's page
// (serve_needs.go), so they can't disagree. Each caller gives what it knows
// of a session (NeedSession) or a PR; neither reads anything here.

// The groups, most pressing first; NeedNone is nothing to do.
const (
	NeedNone     = iota
	NeedQuestion // a question or permission prompt, held by ccs or in its tab
	NeedAsked    // idle, its last message asks something
	NeedLogin    // stopped by a login that lapsed: only the user can fix it
	NeedHalted   // stopped by anything else, or far too long on one thing
	NeedMerge    // a PR ready to merge
	NeedNoOwner  // a PR that needs work, with no running session on it
	NeedGroups
)

// Need is one thing waiting on the user: a session's (ID) or a PR's (URL).
type Need struct {
	ID, URL string
	Group   int
	Since   time.Time
	Name    string
	Text    string // what is wanted, on one line
}

func (n Need) Key() string { return cmp.Or(n.URL, n.ID) }

// NeedSession is a running session, or one starting in its tab, as its
// caller knows it.
type NeedSession struct {
	Conv     transcript.Conversation
	Live     bool
	Stat     sessions.SessionStat // as sessions.StatNow has it
	Start    time.Time            // its process's
	Held     HeldPrompt           // the prompt ccs holds for it, when IsHeld
	IsHeld   bool
	Starting time.Time // since when its tab has been starting, no session registered yet; else zero
	Answered time.Time // the wait (Stat.Since) just answered through ccs, its status yet to say so
}

// LaunchRowPrefix starts the id of a launch still starting, which has no
// session yet; no real session's id can.
const LaunchRowPrefix = "launch:"

// StartingNeedsYou is how long a tab may be starting before it counts as
// waiting on the user, StartingText what is then said of it.
const (
	StartingNeedsYou = time.Minute
	StartingText     = "waiting on folder trust? answer its tab"
)

func (s *NeedSession) waits() bool {
	return s.Live && (s.IsHeld || s.Stat.Status == "waiting" && !s.Conv.Headless())
}

func (s *NeedSession) stuckStarting(now time.Time) bool {
	return !s.Starting.IsZero() && state.AwakeFor(s.Starting, now, StartingNeedsYou)
}

// Stuck is its turn that stopped or hangs (StuckOf), the zero one while it
// waits on a prompt. running is StuckOf's.
func (s *NeedSession) Stuck(now time.Time, running func() (tasks, subagents int)) StuckTurn {
	if !s.Live || s.Conv.Kind == transcript.KindSubagent || s.Conv.Headless() || s.waits() {
		return StuckTurn{}
	}
	return StuckOf(s.Conv, s.Stat, s.Start, now, running)
}

// Group is what s needs of the user, NeedNone for nothing.
func (s *NeedSession) Group(now time.Time, running func() (tasks, subagents int)) int {
	if s.waits() || s.stuckStarting(now) {
		return NeedQuestion
	}
	if !s.Live || s.Conv.UsagePaused(now) {
		return NeedNone
	}
	switch s.Stuck(now, running).Kind { // an error since it asked something is what matters now
	case NotStuck:
	case StuckLogin:
		return NeedLogin
	default:
		return NeedHalted
	}
	if s.Stat.Status == "idle" && s.Conv.AskedLast() && !s.Conv.Headless() {
		return NeedAsked
	}
	return NeedNone
}

// Need is s's row, false when it needs nothing or was just answered.
// lapses is the logins that stopped running sessions (sessions.LoginLapses),
// asked only for one of those.
func (s *NeedSession) Need(now time.Time, running func() (tasks, subagents int), lapses func() []sessions.LoginLapse) (Need, bool) {
	n := Need{ID: s.Conv.SessionID, Name: SessionLabel(s.Conv, s.Stat.Name), Since: s.Stat.Since, Group: s.Group(now, running)}
	text := ""
	switch n.Group {
	case NeedNone:
		return Need{}, false
	case NeedQuestion:
		if !s.Answered.IsZero() && s.Answered.Equal(s.Stat.Since) {
			return Need{}, false
		}
		switch {
		case s.Live && s.IsHeld:
			text = heldText(s.Held)
			if n := transcript.LastSaid(s.Conv.Messages); n >= 0 && len(s.Held.Questions) == 1 && s.Conv.Messages[n].Role == "assistant" && leans(text) {
				text = withContext(s.Conv.Messages[n].Text, text)
			}
			// Since the session began to wait: another ccs taking the
			// prompt over holds it anew, which isn't a new question.
			if s.Stat.Status != "waiting" || n.Since.IsZero() || s.Held.At.Before(n.Since) {
				n.Since = s.Held.At
			}
		case s.stuckStarting(now):
			n.Since, text = s.Starting, github.Capitalised(StartingText)
		default:
			text = cmp.Or(FirstLine(s.Conv.PendingAsk()), s.Stat.WaitingFor, "a menu or prompt in its tab")
		}
	case NeedAsked:
		text = lastQuestion(s.Conv.Messages[transcript.LastSaid(s.Conv.Messages)].Text)
	default:
		t := s.Stuck(now, running)
		n.Since, text = now.Add(-t.For).Truncate(time.Minute), stuckText(s.Conv, t, lapses)
	}
	n.Text = OneLine(text, 500)
	return n, true
}

// NeedPR is pr's row, when it waits on the user: ready to merge and not
// about to merge by itself, or in need of work with no running session on
// it. p is the PR's record; live says whether a session runs.
func NeedPR(pr github.PRRow, p github.PRInfo, live github.Running) (Need, bool) {
	if p.State != "OPEN" || p.Draft {
		return Need{}, false
	}
	n := Need{URL: pr.PR, Name: github.PRName(pr.PR)}
	n.Since, _ = time.Parse(time.RFC3339, cmp.Or(p.UpdatedAt, p.CreatedAt, pr.CreatedAt))
	switch g, _ := p.Status(); {
	case g == github.PRReady: // never one GitHub will merge by itself
		n.Group, n.Text = NeedMerge, "Ready to merge: "+github.ShortTitle(p)
	case g == github.PRFix && !pr.SessionOn(live):
		n.Group, n.Text = NeedNoOwner, github.Capitalised(p.ShortStatus())+", no session on it: "+github.ShortTitle(p)
	default:
		return Need{}, false
	}
	if note := p.OptionalNote(); note != "" {
		n.Text += " (" + note + ")"
	}
	return n, true
}

// CompareNeeds is the order: by group, the longest waiting first in each.
func CompareNeeds(a, b Need) int {
	return cmp.Or(cmp.Compare(a.Group, b.Group), a.Since.Compare(b.Since), strings.Compare(a.Key(), b.Key()))
}

// SessionLabel is how a session is named in a line: its Claude Code name,
// else its title, else its topic.
func SessionLabel(c transcript.Conversation, name string) string {
	switch {
	case name != "":
		return name
	case c.Title != "":
		return transcript.Truncate(c.Title, 30)
	}
	return transcript.Truncate(transcript.ShortTopic(c), 30)
}

func heldText(h HeldPrompt) string {
	switch n := len(h.Questions); {
	case n == 1:
		return h.Questions[0].Question
	case n > 1:
		return fmt.Sprintf("%s (and %d more)", h.Questions[0].Question, n-1)
	}
	return h.Tool + ": " + h.Summary
}

// lastQuestion is the sentence text ends by asking, without its markdown,
// with the one before it when it leans on that (leans). A very short one
// ("OK?") keeps the rest of its line.
func lastQuestion(text string) string {
	line := cmp.Or(transcript.ClosingQuestion(text), LastLine(text))
	before, q := splitLast(line)
	if !leans(q) {
		return q
	}
	if strings.TrimSpace(before) == "" {
		before = text[:max(strings.LastIndex(text, line), 0)]
	}
	return withContext(before, q)
}

// splitLast splits line, less its markdown, before its last sentence.
func splitLast(line string) (before, last string) {
	l := strings.NewReplacer("**", "", "`", "").Replace(line)
	l = strings.TrimLeft(l, "#>-* ")
	from := 0
	for i := 0; i+2 < len(l); i++ {
		if strings.IndexByte(".!?", l[i]) >= 0 && l[i+1] == ' ' && len(l)-i-2 >= 12 {
			from = i + 2
		}
	}
	return l[:from], l[from:]
}

var leaning = regexp.MustCompile(`(?i)\b(it|this|that|these|those|them|both|either|go ahead|go on|carry on|proceed|continue|start|okay|ok|ready|happy|agree)\b`)

// leans: the question q means nothing without what was said before it ("OK
// to do that?"). A longer one says enough itself.
func leans(q string) bool {
	return strings.HasSuffix(strings.TrimRight(q, ")*_` "), "?") && len([]rune(q)) <= 60 && leaning.MatchString(q)
}

// withContext is q after the last sentence of said, the prose before it:
// not code, a table or a bare link.
func withContext(said, q string) string {
	prose, code := "", false
	for _, l := range strings.Split(said, "\n") {
		l = strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(l, "```"):
			code = !code
		case code, l == "", strings.HasPrefix(l, "|"), strings.HasPrefix(l, "http"), strings.Trim(l, "-*_=") == "":
		default:
			prose = l
		}
	}
	if prose == "" {
		return q
	}
	_, last := splitLast(prose)
	return OneLine(last, 200) + " " + q
}

// StuckOn is what a hung turn is on: a command, another tool call, or nothing.
func StuckOn(c transcript.Conversation) string {
	switch c.RunningTool() {
	case "":
		return ""
	case "Bash", "PowerShell":
		return "one command"
	}
	return "one tool call"
}

// stuckText says what stopped c and what to do.
func stuckText(c transcript.Conversation, t StuckTurn, lapses func() []sessions.LoginLapse) string {
	switch t.Kind {
	case StuckLogin:
		for _, l := range lapses() {
			if slices.Contains(l.IDs, c.SessionID) {
				return loginTodo(l)
			}
		}
		return loginTodo(sessions.LoginLapse{})
	case StuckUnanswered:
		return github.Capitalised(UnansweredText(t.For))
	case StuckHung:
		took := AwayFor(t.For.Truncate(time.Minute))
		on := StuckOn(c)
		if on == "" {
			return "Has written nothing for " + took + ", part way through its turn"
		}
		return github.Capitalised(on) + " has run for " + took + ": " + FirstLine(transcript.ToolSummary(c.Pending.Input))
	}
	return github.Capitalised(ErrorWords(c.LastError)) + ": send it a message to carry on"
}

// LoginWorks is what to do once a stopped session's login works again.
const LoginWorks = "Its login works again: send it a message to carry on"

// loginTodo is what to do about a session l stopped: one /login
// brings back every session on that account, and each then needs a message.
func loginTodo(l sessions.LoginLapse) string {
	switch n := len(l.IDs); {
	case l.Works:
		return LoginWorks
	case n > 1:
		return fmt.Sprintf("Login lapsed: run /login in one of the %d it stopped, then send each a message to carry on", n)
	}
	return "Login lapsed: run /login in its tab, then send it a message to carry on"
}

// UnansweredText is a turn that has waited d for Claude.
func UnansweredText(d time.Duration) string {
	return "no answer from Claude for " + transcript.FormatDuration(d.Truncate(time.Minute)) + ": it may not be reachable, or the login lapsed"
}

// OneLine is s cleaned, on one line, and cut to max runes.
func OneLine(s string, max int) string {
	s = strings.Join(strings.Fields(transcript.CleanText(s)), " ")
	if r := []rune(s); len(r) > max {
		s = strings.TrimSpace(string(r[:max-1])) + "…"
	}
	return s
}

// FirstLine is s's first line that isn't blank.
func FirstLine(s string) string {
	for l := range strings.SplitSeq(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return ""
}

// LastLine is s's last line that isn't blank: where an asked question is.
func LastLine(s string) string {
	ls := strings.Split(s, "\n")
	for i := len(ls) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(ls[i]); l != "" {
			return l
		}
	}
	return ""
}
