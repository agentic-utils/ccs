package mcp

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// `ccs sessions --triage` and session_triage: each running session in
// exactly one bucket, so an orchestrator can tell the one stuck on nothing
// from the one waiting on CI, the user, or nobody at all.

// The buckets, in the order they're tested: a session lands in the first
// that fits.
const (
	BucketWaitingOnUser     = "waiting_on_user"     // a menu, a prompt, a question, a command to run, a PR to merge
	BucketWorking           = "working"             // mid-turn
	BucketWaitingOnExternal = "waiting_on_external" // CI, a reviewer, a merge order, its tasks, subagents or wake-ups
	BucketDone              = "done"                // nothing open, and its last message says it's finished
	BucketStalled           = "stalled"             // idle past the threshold with nothing pending, or its last turn ended on an API error
	BucketIdle              = "idle"                // idle, not long enough to call stalled
)

// bucketOrder is how triage lists them: what needs someone first.
var bucketOrder = map[string]int{BucketWaitingOnUser: 0, BucketStalled: 1, BucketDone: 2, BucketIdle: 3, BucketWaitingOnExternal: 4, BucketWorking: 5}

// DefaultStallAfter is how long an idle session with nothing pending waits
// before it's stalled.
const DefaultStallAfter = 15 * time.Minute

// TriagePR is one of a session's open PRs and where it stands, as list_prs says it.
type TriagePR struct {
	PR        string   `json:"pr"`
	Group     string   `json:"group"` // ready, needs_you, waiting
	Status    string   `json:"status"`
	BlockedBy []string `json:"blocked_by,omitempty"`
}

// TriageRow is one running session as triage sees it.
type TriageRow struct {
	Name            string `json:"name"`
	copies          bool   // multiple running processes share this session
	refusedMatch    bool   // last answer matches the watcher report the parent queue refused
	listsUnreadable bool   // an incomplete task count must never authorise a close
	oneShot         bool   // a one-shot run, Parent the session that started it: it ends by itself, so it is never closed, nor counted in its parent's tree
	Session         string `json:"session"`
	Kind            string `json:"kind"`
	Parent          string `json:"parent,omitempty"` // the session that launched or adopted it, by name
	URL             string `json:"url,omitempty"`    // a cloud session's claude.ai address
	Cwd             string `json:"cwd,omitempty"`
	PID             int    `json:"pid,omitempty"`
	Bucket          string `json:"bucket"`
	Reason          string `json:"reason"` // one line: why this bucket
	Status          string `json:"status,omitempty"`
	// Idle is how long it has been in its status (idle, waiting) or, without
	// one, since its last message; IdleSince when that began (RFC3339).
	Idle        string     `json:"idle,omitempty"`
	IdleSeconds int64      `json:"idle_seconds"`
	IdleSince   string     `json:"idle_since,omitempty"`
	OpenPRs     []TriagePR `json:"open_prs,omitempty"`
	Tasks       int        `json:"tasks,omitempty"`
	Subagents   int        `json:"subagents,omitempty"`
	// NextWake is its soonest ScheduleWakeup or CronCreate fire time
	// (RFC3339) and NextWakeFor what it's for; Schedules counts every
	// pending one, recurring crons with no known time included.
	NextWake    string `json:"next_wake,omitempty"`
	NextWakeFor string `json:"next_wake_for,omitempty"`
	Schedules   int    `json:"schedules,omitempty"`
	// WaitUntil is when the mark it set with wait_until (ccs wait-until)
	// ends (RFC3339), and WaitWhy what it said it waits for.
	WaitUntil string `json:"wait_until,omitempty"`
	WaitWhy   string `json:"wait_why,omitempty"`
	// APIError is the API error its last turn ended on, with nothing after
	// it (a stream the Mac's sleep cut short, an overload): the turn broke
	// off, so it is stalled, never done, and never reaped.
	APIError string `json:"api_error,omitempty"`
	// LoginLapsed: a login that no longer works ended its last turn (or
	// leaves this one unanswered), so it waits on the user's /login.
	LoginLapsed bool `json:"login_lapsed,omitempty"`
	// Slack is what it is subscribed to through the slack-inbox plugin, as
	// SessionRow.Slack: ids and counts, absent when nothing.
	Slack      *sessions.SlackSubs `json:"slack,omitempty"`
	waitReason string
	lastLine   time.Time // its transcript's last message, for a turn gone quiet
	// lastTurnLine is its last user or assistant line, tool calls and
	// results included, for the same.
	lastTurnLine time.Time
	unanswered   time.Duration // how long its turn has waited for Claude's reply (sessions.Unanswered)
	resumeHold   string        // why a just-restarted or just-resumed session isn't reaped yet (resumeHold), "" when nothing holds it
	LastSaid     string        `json:"last_said,omitempty"`  // the last thing it or the user said, cut
	TodosOpen    int           `json:"todos_open,omitempty"` // open items on its todos list (list_items)
	// TodosBlocked is how many of those wait on something (blocked_by):
	// a session whose open todos are all blocked is waiting_on_external.
	TodosBlocked int `json:"todos_blocked,omitempty"`
	// Reapable, on an idle, stalled or done session only: whether ccs watch
	// would close it once idle for its --reap-after (10 minutes by
	// default), and if not, ReapBlockedBy says why ("idle with 2 open
	// todos", "it owns 1 open PR", "it has no parent", ...).
	Reapable       *bool  `json:"reapable,omitempty"`
	ReapBlockedBy  string `json:"reap_blocked_by,omitempty"`
	DirectHandover string `json:"direct_handover,omitempty"` // advisory and visible only to its own Codex parent in MCP
}

// ownedPRs is each claimant's open PRs (github.OpenPRsByOwner: saved state,
// read only, so triage never prunes a claim), keyed by github.OwnerKey; nil
// when no watcher state says. Stubbed in tests.
var ownedPRs = func(time.Time) map[string][]github.PRRow {
	m, _ := github.OpenPRsByOwner()
	return m
}

func ownerKey(kind, id string) string { return github.OwnerKey(kind, id) }

// prsNow is where PRs stand on GitHub now (github.PRsNow: one small query
// for them all). Stubbed in tests.
var prsNow = github.PRsNow

// readyRecheckWait is the most recheckReady waits for GitHub; the Stop hook
// has stopHookDeadline in all.
var readyRecheckWait = 2 * time.Second

// recheckReady asks GitHub about every PR the saved state calls ready: one
// that has merged or closed since is dropped from prs, and one in a merge
// queue or set to auto-merge waits on GitHub, not on the user's go. ccs
// watch passes every few minutes, and a session that merges or queues its
// own PRs ends its turn before the next pass. Only ready PRs are asked about
// (they alone make a session waiting_on_user), each once, in one query. One
// GitHub doesn't answer for within readyRecheckWait stands as byTurn says,
// what the turn's own commands did to it ("" for nothing; nil outside the
// Stop hook), else keeps the state's word. GitHub's answer comes first, so a
// PR the queue has dropped again needs someone.
func recheckReady(prs map[string][]github.PRRow, byTurn func(pr string) string) {
	var ask []string
	for _, rows := range prs {
		for _, p := range rows {
			if p.Group == "ready" && !slices.Contains(ask, p.PR) {
				ask = append(ask, p.PR)
			}
		}
	}
	if len(ask) == 0 {
		return
	}
	f := prsNow // read here, never in the goroutine, so a test's stub can be put back
	ch := make(chan map[string]string, 1)
	go func() { ch <- f(ask) }()
	var now map[string]string
	select {
	case now = <-ch:
	case <-time.After(readyRecheckWait):
		state.LogActivity("triage: GitHub didn't say within %s how the ready PRs stand; using ccs watch's state", readyRecheckWait)
	}
	stands := map[string]string{}
	for _, u := range ask {
		s := now[u]
		if s == "" && byTurn != nil {
			s = byTurn(u)
		}
		if s != "" && s != "open" {
			stands[u] = s
			state.LogActivity("triage: %s is %s, ready in ccs watch's state; it needs nobody's go", u, s)
		}
	}
	for k, rows := range prs {
		rows = slices.DeleteFunc(rows, func(p github.PRRow) bool { return stands[p.PR] == "merged" || stands[p.PR] == "closed" })
		for i, p := range rows {
			if s := stands[p.PR]; s != "" && p.Group == "ready" {
				rows[i].Group, rows[i].Status = "waiting", s
			}
		}
		prs[k] = rows
	}
}

// waitsExternal: its message says what it waits on is not the user: CI,
// a review, the PR watch or another event source that will tell it.
var waitsExternal = regexp.MustCompile(`(?i)\b((the |ccs |a |an )?(pr[- ]events?|pr watch|watch(er)?|ci|checks?|build|monitor|github|subscription|events?|notification|wake-?up|cron) (will|'ll|should) (tell|ping|notify|wake|alert|let) me|i('ll| will) (be told|be notified|be woken|get (a|an|the) (event|notice|notification|ping))|waiting (on|for) (ci|checks|the checks|the build|the watch|pr-events|the pr watch|a review|the review|reviews?|the reviewers?|reviewers?|the merge|the deploy|the release|github|the event|an event|events))\b`)

// saysFinished: its message says the work is over, not that some step of
// it is ("the backtest has finished", "the prerequisite has been merged").
// saysNotFinished undoes it ("not done yet", "isn't finished"), and so does
// saysMore, work it names as still to come ("next I'll update the app",
// "the deploy still needs to be done").
var (
	saysFinished    = regexp.MustCompile(`(?i)\b(all done|i'm done|we're done|that's (all|everything)|(work|task|job|this|everything) is (all )?(done|finished|complete)|i've finished|wrapped up|all set|nothing (else|more|further) (to do|for me to do|is needed|needed|outstanding|pending)|nothing (left|outstanding)( to do)?|no further (action|work|changes)|merged and released)\b|\bdone[.!]?\s*$`)
	saysNotFinished = regexp.MustCompile(`(?i)\b(not|isn't|aren't|wasn't|haven't|hasn't|yet to be|not yet)\s+(\w+\s+)?(done|finished|complete|merged)\b`)
	// pendingDone: "done" ends the message only as a step still to come
	// ("it'll confirm when that's done.").
	pendingDone = regexp.MustCompile(`(?i)\b(when|once|until|after|before|if|whether)\b[^.!?\n]*\bdone[.!]?\s*$`)
	saysMore    = regexp.MustCompile(`(?i)\b(next,? i('ll| will)|next up|next step|then i('ll| will)|i('ll| will) (now|next|then|start|continue|move on|update|open|push|run|wait)|still (needs?|has|have) to|still needs?|needs? to be (done|finished|run|merged|deployed)|remaining work)\b`)
)

// sentenceEnd ends a sentence: a stop after a word and then a space (not the dots of v1.2.0, nor the `! of a command), or a line break.
var sentenceEnd = regexp.MustCompile(`[\p{L}\p{N})"'*_][.!?]+(\s|$)|\n`)

// matched is the sentence of s where re first matches, flattened and cut,
// for a reason; "" when it doesn't match.
func matched(re *regexp.Regexp, s string, n int) string {
	return matchedAt(s, re.FindStringIndex(s), n)
}

// matchedAt is the sentence of s around loc, flattened and cut; "" for nil.
func matchedAt(s string, loc []int, n int) string {
	if loc == nil {
		return ""
	}
	start := 0
	if ends := sentenceEnd.FindAllStringIndex(s[:loc[0]], -1); len(ends) > 0 {
		start = ends[len(ends)-1][1]
	}
	end := len(s)
	if i := sentenceEnd.FindStringIndex(s[loc[1]:]); i != nil {
		end = loc[1] + i[1]
	}
	return cut(transcript.CleanText(strings.Join(strings.Fields(s[start:end]), " ")), n)
}

// lastFrom is the last thing said in conv if the session said it, else "".
func lastFrom(conv transcript.Conversation) string {
	n := transcript.LastSaid(conv.Messages)
	if n < 0 || conv.Messages[n].Role != "assistant" {
		return ""
	}
	return conv.Messages[n].Text
}

// lastLine is s's last non-blank line, flattened and cut, for a reason.
func lastLine(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	l := strings.Join(strings.Fields(lines[len(lines)-1]), " ")
	return cut(transcript.CleanText(l), n)
}

func cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// shortAgo is a duration as "40m", "2h", "3d".
func shortAgo(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// triageOf is conv's row; l its live session, prs its open PRs (nil when no
// watcher state says).
func triageOf(conv transcript.Conversation, l sessions.LiveSession, prs []github.PRRow, wait *waitMark, now time.Time, stallAfter time.Duration) TriageRow {
	return triageSaid(conv, l, prs, wait, now, stallAfter, lastFrom(conv))
}

func triageSaid(conv transcript.Conversation, l sessions.LiveSession, prs []github.PRRow, wait *waitMark, now time.Time, stallAfter time.Duration, said string) TriageRow {
	r := sessionRow(conv, l, true, now)
	t := TriageRow{Name: r.Name, Session: r.Session, Kind: r.Kind, Cwd: r.Cwd, PID: r.PID, Status: r.Status, Tasks: r.Tasks, Subagents: r.Subagents, copies: len(l.Copies) > 0}
	if n := transcript.LastSaid(conv.Messages); n >= 0 {
		t.LastSaid = cut(strings.Join(strings.Fields(transcript.CleanText(transcript.StripArtifactNotice(conv.Messages[n].Text))), " "), 300)
	}
	since := sessions.StatNow(l.Stat, &conv).Since // an idle one's turn end, when the file still says busy
	if since.IsZero() || (r.Status != "idle" && r.Status != "waiting") {
		if last, err := time.Parse(time.RFC3339Nano, conv.LastTimestamp); err == nil && (since.IsZero() || r.Status == "") {
			since = last
		}
	}
	start := processStart(l)
	holdStart := start
	if c, ok := carriedIdle(conv, start); ok && r.Status == "idle" {
		// ccs restarted it onto a newer Claude Code and it has done nothing
		// since: no new activity, finish or resume, the same idleness.
		since, holdStart = c.IdleSince, c.Start
	}
	if !since.IsZero() {
		d := state.Awake(since, now)
		t.IdleSince, t.IdleSeconds, t.Idle = since.UTC().Format(time.RFC3339), int64(d.Seconds()), shortAgo(d)
	}
	for _, p := range prs {
		t.OpenPRs = append(t.OpenPRs, TriagePR{p.PR, p.Group, p.Status, p.BlockedBy})
	}
	t.resumeHold = resumeHold(conv, holdStart, now)
	scheds := transcript.PendingSchedules(conv, start, now)
	t.Schedules = len(scheds)
	if len(scheds) > 0 {
		if !scheds[0].Next.IsZero() {
			t.NextWake = scheds[0].Next.UTC().Format(time.RFC3339)
		}
		t.NextWakeFor = cut(scheds[0].Desc, 120)
	}
	if wait != nil {
		t.WaitUntil, t.WaitWhy, t.waitReason = wait.Until.UTC().Format(time.RFC3339), wait.Why, waitText(*wait, now)
	}
	t.lastLine, _ = time.Parse(time.RFC3339Nano, conv.LastTimestamp)
	t.lastTurnLine = lastStir(conv, sessions.StatNow(l.Stat, &conv))
	t.APIError = endedOnError(conv, t.lastLine)
	t.LoginLapsed = conv.LoginLapsed && conv.LastError != "" && r.Status != "busy"
	if t.Subagents == 0 && r.Status == "busy" {
		t.unanswered = sessions.Unanswered(conv, sessions.StatNow(l.Stat, &conv), now)
	}
	t.Bucket, t.Reason = classify(r, t, said, scheds, now, stallAfter)
	if r.Status != "waiting" && conv.UsagePaused(now) {
		t.Bucket, t.Reason = BucketWaitingOnExternal, transcript.UsagePauseText(conv.UsageReset, now)
	}
	if t.Bucket == BucketWaitingOnUser && conv.Headless() {
		// Nobody talks to a one-shot run: its answer goes to what started it.
		t.Bucket, t.Reason = BucketIdle, "a one-shot run, which nobody answers: "+t.Reason
	}
	return t
}

// endedOnError is the API error conv's last turn ended on, "" when it has
// none or anything was said after it (a later reply clears LastError
// itself; a message the user sent since starts a turn of its own).
func endedOnError(conv transcript.Conversation, last time.Time) string {
	if conv.LastError == "" {
		return ""
	}
	at, err := time.Parse(time.RFC3339Nano, conv.LastErrorTs)
	if err != nil || at.Before(last) {
		return ""
	}
	return cut(strings.Join(strings.Fields(transcript.CleanText(conv.LastError)), " "), 120)
}

// HungAfter is how long a busy session's transcript may stay silent before
// triage stops calling it working: no tool call of Claude Code's runs that
// long in the foreground (Bash stops at 10 minutes), and an API call answers
// within minutes. A running subagent writes its own transcript, so a turn
// waiting on one isn't judged by this. Process CPU says nothing here: a turn
// waiting on the API, or on a command that sleeps, sits at 0% too. Awake time
// (state.Awake), like every idle time here.
const HungAfter = time.Hour

// quietTurn is how long t's busy turn has written nothing to its
// transcript, 0 while it's under HungAfter or a subagent runs for it.
func quietTurn(t TriageRow, now time.Time) time.Duration {
	if t.lastLine.IsZero() || t.Subagents > 0 {
		return 0
	}
	return quietFor(maxTime(t.lastLine, t.lastTurnLine), now) // tool calls and results too: one at work may say nothing for hours
}

// classify picks t's bucket and says why in one line. Its rules for a turn
// that can't go on by itself are StuckOf's too: change them together.
func classify(r SessionRow, t TriageRow, said string, scheds []transcript.Schedule, now time.Time, stallAfter time.Duration) (string, string) {
	name := func(p TriagePR) string { return github.PRName(p.PR) }
	switch r.Status {
	case "waiting":
		q := strings.SplitN(r.Question, "\n", 2)[0]
		switch {
		case r.WaitingFor == "permission prompt" && q != "":
			return BucketWaitingOnUser, "permission prompt: " + cut(q, 160)
		case q != "":
			return BucketWaitingOnUser, "asks you: " + cut(q, 160)
		}
		return BucketWaitingOnUser, "waiting on you: " + cmpOr(r.WaitingFor, "a menu or prompt")
	case "busy":
		// A deliberately quiet turn is still busy for close and
		// delivery. Only triage treats it as waiting until expiry.
		if t.WaitUntil != "" {
			return BucketWaitingOnExternal, t.waitReason
		}
		if t.unanswered > 0 {
			return BucketStalled, "no answer from Claude for " + shortAgo(t.unanswered) + " and no tool running: it probably can't reach Claude, or its login has lapsed (Claude Code writes nothing while it retries); its turn ends with the error if it gives up"
		}
		if q := quietTurn(t, now); q > 0 {
			return BucketStalled, "mid-turn for " + cmpOr(t.Idle, shortAgo(q)) + " with nothing written for " + shortAgo(q) + ": hung, or stuck in a foreground command"
		}
		return BucketWorking, "mid-turn for " + cmpOr(t.Idle, "a moment")
	}
	if t.LoginLapsed {
		return BucketWaitingOnUser, "its login has lapsed (" + cmpOr(t.APIError, "authentication_failed") + "): run /login in any session on its account, then message this one, as its turn is over"
	}
	if t.APIError != "" && t.Tasks == 0 && t.Subagents == 0 && len(scheds) == 0 && t.WaitUntil == "" {
		// Nothing will start its next turn: a turn cut short is no finish,
		// and whatever it said before the error isn't where it stands.
		return BucketStalled, "its last turn ended on an API error (" + t.APIError + ") " + cmpOr(t.Idle, "just now") + " ago: stuck, not finished; message it to carry on"
	}
	if q := transcript.ClosingQuestion(said); q != "" {
		return BucketWaitingOnUser, "its last message asks: " + lastLine(q, 160)
	}
	if m := matchedAt(said, askedToRun(said), 160); m != "" {
		return BucketWaitingOnUser, "asks you to run a command: " + m
	}
	saysExt := matched(notForYou, said, 160)
	if saysExt == "" {
		if m := matchedAt(said, addressed(said), 160); m != "" {
			return BucketWaitingOnUser, "waits on you: " + m
		}
		saysExt = matched(waitsExternal, said, 160)
	} else {
		// "All done. Nothing for you to do." contains no external wait.
		// Require the entire remainder to be an explicit finish. Extra
		// details may name work ("CI is running") or a dependency.
		rest := strings.Trim(notForYou.ReplaceAllString(said, ""), " \t\r\n.!*")
		if rest != "" && saysFinished.FindString(rest) == rest {
			saysExt = ""
		}
	}
	var ready, waiting, fix []string
	for _, p := range t.OpenPRs {
		switch p.Group {
		case "ready":
			ready = append(ready, name(p))
		case "waiting":
			waiting = append(waiting, name(p)+" "+p.Status)
		default:
			fix = append(fix, name(p)+" "+p.Status)
		}
	}
	if len(ready) > 0 {
		return BucketWaitingOnUser, strings.Join(ready, ", ") + " ready to merge: needs your go"
	}
	var ext []string
	if r.Status == "shell" && t.Tasks == 0 {
		// Claude Code's idle with a shell still running in the background:
		// the turn is over, and that shell is what it waits on.
		ext = append(ext, "a shell running in the background")
	}
	if t.WaitUntil != "" {
		ext = append(ext, t.waitReason)
	}
	if t.Tasks > 0 {
		ext = append(ext, plural(t.Tasks, "background task"))
	}
	if t.Subagents > 0 {
		ext = append(ext, plural(t.Subagents, "subagent"))
	}
	if len(scheds) > 0 {
		s := scheds[0]
		w := "wakes " + s.Kind
		if s.Overdue {
			w = s.Kind + " due " + shortAgo(max(now.Sub(s.Next), 0)) + " ago, not fired yet"
		} else if !s.Next.IsZero() {
			w = "wakes in " + shortAgo(s.Next.Sub(now))
		} else if s.Kind == "cron" {
			w = "recurring cron"
		}
		if s.Desc != "" {
			w += " (" + cut(s.Desc, 60) + ")"
		}
		ext = append(ext, w)
	}
	ext = append(ext, waiting...)
	if saysExt != "" {
		ext = append(ext, "says: "+saysExt)
	}
	if len(ext) > 0 {
		return BucketWaitingOnExternal, strings.Join(ext, "; ")
	}
	if m := matched(saysFinished, said, 160); len(t.OpenPRs) == 0 && m != "" && !saysNotFinished.MatchString(said) && !saysMore.MatchString(said) && !pendingDone.MatchString(said) {
		return BucketDone, "says it's finished: " + m
	}
	why := "nothing pending"
	if len(fix) > 0 {
		why = strings.Join(fix, "; ")
	}
	if idle := time.Duration(t.IdleSeconds) * time.Second; t.IdleSince != "" && idle >= stallAfter {
		return BucketStalled, "idle " + t.Idle + ", " + why
	}
	return BucketIdle, "idle " + cmpOr(t.Idle, "just now") + ", " + why
}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// TriageRows is every running session's row, those needing someone first
// (bucketOrder), then the longest idle.
func TriageRows(convs []transcript.Conversation, live map[string]sessions.LiveSession, now time.Time, stallAfter time.Duration) []TriageRow {
	return callerTriage(convs, live, now, stallAfter, nil)
}

func callerTriage(convs []transcript.Conversation, live map[string]sessions.LiveSession, now time.Time, stallAfter time.Duration, caller func() string) []TriageRow {
	return withCloudTriage(withStarting(triageFor(convs, live, now, stallAfter, true, caller), convs, now), now)
}

// SavedTriageRows is TriageRows from ccs watch's saved state alone: it never
// asks GitHub whether a PR the state calls ready has merged since
// (recheckReady), so ccs serve's pages, which a phone reloads every few
// seconds, spend no GitHub quota and never wait on it.
func SavedTriageRows(convs []transcript.Conversation, live map[string]sessions.LiveSession, now time.Time, stallAfter time.Duration) []TriageRow {
	return withStarting(triageRows(convs, live, now, stallAfter, false), convs, now)
}

// startingTabs is sessions.StartingTabs, stubbed in tests.
var startingTabs = sessions.StartingTabs

// withStarting adds a row for each launched tab that still runs its
// launcher with no session registered from it, which no scan of the running
// sessions finds: past sessions.StartingGrace it is stuck at a question in
// its tab (startingTab.asks), so it waits on the user; before that it is
// still starting up. A resume still starting (a tab with a session id) is
// one too, named from convs (startingNamed). A name or session that already
// has a row is left alone.
func withStarting(rows []TriageRow, convs []transcript.Conversation, now time.Time) []TriageRow {
	tabs := startingNamed(convs)
	if len(tabs) == 0 {
		return rows
	}
	named, ids := map[string]bool{}, map[string]bool{}
	for _, r := range rows {
		named[r.Name], ids[r.Session] = true, true
	}
	parents := sessions.LoadParents()
	var add []TriageRow
	for _, t := range tabs {
		if named[t.Name] || t.SessionID != "" && ids[t.SessionID] {
			continue
		}
		d := state.Awake(t.Since, now)
		r := TriageRow{Name: t.Name, Session: t.SessionID, Cwd: t.Cwd, Kind: t.Kind, Parent: startingParent(parents, t.Name, t.SessionID), Idle: shortAgo(d), IdleSeconds: int64(d.Seconds()), IdleSince: t.Since.UTC().Format(time.RFC3339), Status: "starting"}
		if t.Stuck(now) {
			r.Bucket, r.Reason = BucketWaitingOnUser, "stuck before registering: answer it in its tab ("+t.TTY+"), most likely "+t.asks.String()
		} else {
			r.Bucket, r.Reason = BucketWorking, "starting in its tab ("+t.TTY+"), no session registered yet"
		}
		add = append(add, r)
	}
	if len(add) == 0 {
		return rows
	}
	// What needs someone first, as triageRows orders the rest.
	out := append(rows, add...)
	sort.SliceStable(out, func(i, j int) bool { return bucketOrder[out[i].Bucket] < bucketOrder[out[j].Bucket] })
	return out
}

// triageRows is TriageRows; recheck asks GitHub about the PRs the saved
// state calls ready (recheckReady), which ccs watch's own tick, straight
// after the pass that saved it, has no need to.
func triageRows(convs []transcript.Conversation, live map[string]sessions.LiveSession, now time.Time, stallAfter time.Duration, recheck bool) []TriageRow {
	return triageFor(convs, live, now, stallAfter, recheck, nil)
}

func triageFor(convs []transcript.Conversation, live map[string]sessions.LiveSession, now time.Time, stallAfter time.Duration, recheck bool, caller func() string) []TriageRow {
	state.NoteSleep(time.Now())
	prs := ownedPRs(now)
	if recheck {
		recheckReady(prs, nil)
	}
	names := sessions.LiveNames(live)
	parents := sessions.ParentNamesLoaded(convs, names)
	oneShots := sessions.ExecParentNames(parents, convs, names)
	lists, listErr := sessions.LoadListsChecked()
	var delays reapDelays
	delayErr := state.ReadRecord(reapDelayPath(), &delays)
	waits := activeWaits(now)
	byID := map[string]transcript.Conversation{}
	for _, c := range convs {
		byID[c.SessionID] = c
	}
	rows := []TriageRow{}
	for id, l := range live {
		c, ok := byID[id]
		if !ok {
			if scriptRun(id, l) {
				continue
			}
			c = transcript.Conversation{SessionID: id, Title: l.Stat.Name}
			if l.Codex {
				// A large rollout can be absent from the parsed conversations.
				// Keep the name used to resolve its children even then.
				if names[id] != "" {
					l.Stat.Name = names[id]
					c.Title = names[id]
				}
				c.Kind = transcript.KindCodex
			} else if l.Agy {
				c.Kind = transcript.KindAgy
			}
		}
		kind := "claude"
		if c.Kind == transcript.KindCodex || l.Codex {
			kind = transcript.KindCodex
		} else if c.Kind == transcript.KindAgy || l.Agy {
			kind = transcript.KindAgy
		}
		var wait *waitMark
		if m, ok := waits[id]; ok {
			wait = &m
		}
		said := lastFrom(c)
		// As in childReady, remove only a verified watcher marker, just
		// for classification. The complete answer remains in LastSaid.
		matched := false
		if a := delays[id]; delayErr == nil && kind == transcript.KindCodex && a.PID == l.PID {
			if prefix := a.verifiedMarker(said); prefix != "" {
				said = strings.TrimPrefix(said, prefix+" ")
				matched = true
			}
		}
		r := triageSaid(c, l, prs[ownerKey(kind, id)], wait, now, stallAfter, said)
		r.refusedMatch = matched
		r.Parent, r.oneShot = parents[id], oneShots[id]
		r.listsUnreadable = listErr != nil
		if kind == "claude" {
			if s := sessions.SlackSubsOf(id); !s.Empty() {
				r.Slack = s
			}
		}
		var firstBlocked *sessions.List
		r.TodosOpen, r.TodosBlocked, firstBlocked = todoCounts(lists, r.Name, id, names, now)
		allBlocked(&r, firstBlocked, now)
		rows = append(rows, r)
	}
	loginRows(rows, convs, live)
	rc := reapContextWithDelays(rows, delays, delayErr)
	rc.now = now
	standingOrchestrators(rows, rc)
	markReapableWith(rows, rc, DefaultReapAfter)
	if caller != nil {
		markDirectHandovers(rows, rc, live, caller)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if a, b := bucketOrder[rows[i].Bucket], bucketOrder[rows[j].Bucket]; a != b {
			return a < b
		}
		if rows[i].IdleSeconds != rows[j].IdleSeconds {
			return rows[i].IdleSeconds > rows[j].IdleSeconds
		}
		return rows[i].Session < rows[j].Session
	})
	return rows
}

// allBlocked moves an idle or stalled session whose open todos are all
// blocked (blocked_by) to waiting_on_external: it waits on those, and has
// nothing it could do now. The reason names the first blocked item.
func allBlocked(r *TriageRow, todos *sessions.List, now time.Time) {
	if r.TodosOpen == 0 || r.TodosBlocked < r.TodosOpen || r.Bucket != BucketIdle && r.Bucket != BucketStalled {
		return
	}
	why := "all " + plural(r.TodosOpen, "open todo") + " blocked"
	if r.TodosOpen == 1 {
		why = "its open todo is blocked"
	}
	for _, t := range todos.Sorted() {
		if t.Blocked(now) {
			why += fmt.Sprintf(" (#%d %s)", t.ID, t.BlockedText(now))
			break
		}
	}
	r.Bucket, r.Reason = BucketWaitingOnExternal, why
}

// loginRows sets the rows one lapsed login touches by what every running
// session on its account shows: once it works again (a reply or a /login
// anywhere on it), a session it stopped needs only a message, so it is
// stalled; until then, one still waiting on an answer is waiting on the
// login too.
func loginRows(rows []TriageRow, convs []transcript.Conversation, live map[string]sessions.LiveSession) {
	var running []transcript.Conversation
	owner := map[string]transcript.Owner{}
	for _, c := range convs {
		if _, ok := live[c.SessionID]; ok && c.Kind == "" {
			running = append(running, c)
		}
	}
	lapses := sessions.LoginLapses(running)
	if len(lapses) == 0 {
		return
	}
	for _, c := range running {
		owner[c.SessionID] = sessions.ClaudeOwner(c)
	}
	for i := range rows {
		r := &rows[i]
		for _, l := range lapses {
			switch o, ok := owner[r.Session]; {
			case !ok || o != l.Owner:
			case l.Works && r.LoginLapsed && r.Bucket == BucketWaitingOnUser:
				r.Bucket, r.Reason = BucketStalled, "its turn ended when its login lapsed, which works again now: message it to carry on"
			case !l.Works && r.unanswered > 0:
				r.Bucket, r.LoginLapsed = BucketWaitingOnUser, true
				r.Reason = "no answer from Claude for " + shortAgo(r.unanswered) + ", and its account's login has lapsed: run /login in any session on it"
			}
		}
	}
}

// standingOrchestrators moves orchestrators out of done and stalled: one
// sits idle between its sessions' events, and its last message saying
// there's nothing more for now is no finish. With sessions running under it,
// it's waiting on them; without, it's idle, never stalled.
func standingOrchestrators(rows []TriageRow, c reapContext) {
	for i := range rows {
		r := &rows[i]
		// One whose turn an API error cut short isn't between events: it's stuck.
		if r.Bucket != BucketDone && r.Bucket != BucketStalled || r.Status == "busy" || r.APIError != "" || !c.orchestrates(*r) {
			continue
		}
		if n := c.runningKids[r.Name]; n > 0 {
			r.Bucket, r.Reason = BucketWaitingOnExternal, "an orchestrator with "+plural(n, "running session")+" under it"
			continue
		}
		r.Bucket, r.Reason = BucketIdle, "an orchestrator, idle "+cmpOr(r.Idle, "just now")+" between events, nothing running under it"
	}
}

// triageText is triage without --json: a count per bucket, then each
// session with its reason.
func triageText(rows []TriageRow) string {
	if len(rows) == 0 {
		return "No sessions running.\n"
	}
	n := map[string]int{}
	for _, r := range rows {
		n[r.Bucket]++
	}
	var counts []string
	for _, b := range []string{BucketWaitingOnUser, BucketStalled, BucketDone, BucketIdle, BucketWaitingOnExternal, BucketWorking} {
		if n[b] > 0 {
			counts = append(counts, fmt.Sprintf("%s %d", b, n[b]))
		}
	}
	var b strings.Builder
	b.WriteString(strings.Join(counts, " · ") + "\n")
	for _, r := range rows {
		fmt.Fprintf(&b, "\n%s · %s\n  %s\n  %s · session %s · %s\n", r.Name, r.Bucket, r.Reason, r.Kind, r.Session, r.Cwd)
		if r.Parent != "" {
			fmt.Fprintf(&b, "  under %s\n", r.Parent)
		}
		if r.TodosOpen > 0 && r.TodosBlocked > 0 {
			fmt.Fprintf(&b, "  todos: %d open (%d blocked)\n", r.TodosOpen, r.TodosBlocked)
		} else if r.TodosOpen > 0 {
			fmt.Fprintf(&b, "  todos: %d open\n", r.TodosOpen)
		}
		if r.Reapable != nil && *r.Reapable {
			b.WriteString("  ccs watch closes it once idle 10m (nothing open)\n")
		}
		for _, p := range r.OpenPRs {
			fmt.Fprintf(&b, "  PR %s: %s\n", github.PRName(p.PR), p.Status)
		}
		if r.NextWake != "" {
			fmt.Fprintf(&b, "  next wake-up %s (%s)\n", r.NextWake, r.NextWakeFor)
		}
		if r.WaitUntil != "" {
			fmt.Fprintf(&b, "  marked waiting until %s\n", r.WaitUntil)
		}
		for _, l := range r.Slack.Lines() {
			b.WriteString("  " + l + "\n")
		}
	}
	return b.String()
}

// triageJSON is the JSON both the CLI and the MCP tool give.
func triageJSON(rows []TriageRow, stallAfter time.Duration) string {
	data, _ := json.MarshalIndent(map[string]any{"stall_after_seconds": int64(stallAfter.Seconds()), "sessions": rows}, "", " ")
	return string(data)
}

// watchConvs is the live sessions' transcripts as ccs watch last read them,
// so each pass parses only what was appended since (ParseAppended).
var watchConvs = map[string]*transcript.Conversation{}

// liveConversations reads just the running sessions' transcripts, for ccs
// watch, which keeps no list of every session: the first time in full, then
// only their new lines. Sessions that stopped are forgotten.
func liveConversations(live map[string]sessions.LiveSession) []transcript.Conversation {
	var out []transcript.Conversation
	for id := range watchConvs {
		if _, ok := live[id]; !ok {
			delete(watchConvs, id)
		}
	}
	for id, l := range live {
		path := transcript.TranscriptPath(id)
		if l.Codex {
			path = transcript.CodexRollout(id)
		}
		if path == "" {
			continue
		}
		var c *transcript.Conversation
		if prev := watchConvs[id]; prev != nil && prev.FilePath == path {
			c, _ = transcript.ParseAppended(prev)
		} else if l.Codex {
			c, _ = transcript.ParseCodexFile(path, time.Time{}, 0)
		} else {
			c, _ = transcript.ParseConversationFile(path, time.Time{}, 0)
		}
		if c == nil {
			c = watchConvs[id] // unreadable this pass: what was read before
		}
		if c != nil {
			watchConvs[id] = c
			out = append(out, *c)
		}
	}
	return out
}

// SessionEvent is a live session's change in pr-events.jsonl:
// session_started (first seen running), session_stalled, session_done,
// session_active (it left a stall or a finish: From says which and Seconds
// how long it sat there) and session_ended (gone from two scans in a row; At
// is when it was last seen, Seconds how long it ran as far as ccs saw, From
// its last stall or finish if it ended in one).
type SessionEvent struct {
	At          string `json:"at"`
	Event       string `json:"event"`
	Session     string `json:"session"` // its name
	SessionID   string `json:"session_id"`
	Kind        string `json:"kind"`
	Cwd         string `json:"cwd,omitempty"`
	Reason      string `json:"reason,omitempty"`
	Idle        string `json:"idle,omitempty"`
	IdleSeconds int64  `json:"idle_seconds,omitempty"`
	From        string `json:"from,omitempty"`
	Seconds     int64  `json:"seconds,omitempty"`
	// session_reaped: its parent and the close's outcome (its first line);
	// session_reap_failed: its parent and why the close failed.
	Parent  string `json:"parent,omitempty"`
	Outcome string `json:"outcome,omitempty"`
	Error   string `json:"error,omitempty"`
}

// sessionEventsPath keeps which stall and which finish each live session was
// last reported for, beside the settings.
var sessionEventsPath = func() string {
	return filepath.Join(filepath.Dir(state.SettingsPath), "session-events.json")
}

// sessionEventRec is what was last emitted for one session: the IdleSince of
// the stall, the IdleSince of the finish, when the session was last seen
// running, and since when it has sat stalled or done (State, StateAt; empty
// once it moved on). First is when it was first seen running; Missed counts
// the scans in a row it was missing from, and Ended that its end was told.
type sessionEventRec struct {
	Stalled string    `json:"stalled,omitempty"`
	Done    string    `json:"done,omitempty"`
	Seen    time.Time `json:"seen"`
	Name    string    `json:"name,omitempty"`
	Kind    string    `json:"kind,omitempty"`
	Cwd     string    `json:"cwd,omitempty"`
	First   time.Time `json:"first,omitzero"`
	State   string    `json:"state,omitempty"`
	StateAt time.Time `json:"state_at,omitzero"`
	Since   string    `json:"since,omitempty"` // the IdleSince of that stall or finish
	Missed  int       `json:"missed,omitempty"`
	Ended   bool      `json:"ended,omitempty"`
}

// sessionEventKeep is how long a session missing from the scans is
// remembered: a scan that missed it once (an unreadable session file, a
// failed process listing) mustn't make its stall news again.
const sessionEventKeep = 24 * time.Hour

// endAfterMisses is how many scans in a row a session must be missing from
// before session_ended: one missed scan is a flaky read, not an exit.
const endAfterMisses = 2

// sessionEvents is the events rows call for, given what was emitted before
// (prev, updated in place; a session unseen for sessionEventKeep dropped):
// one per stall and one per finish, a stall or finish being one stretch of
// idleness (IdleSince), so a session flapping between buckets in it isn't
// reported twice; session_active when it leaves one (new activity, or a
// bucket that is neither idle, stalled nor done); session_started for a
// session not in prev, except on the first scan ever (empty prev), which
// only records; session_ended once it is missing from endAfterMisses scans.
func sessionEvents(rows []TriageRow, prev map[string]sessionEventRec, now time.Time) []any {
	seeding := len(prev) == 0
	at := now.UTC().Format(time.RFC3339)
	var events []any
	seen := map[string]bool{}
	for _, r := range rows {
		seen[r.Session] = true
		rec, known := prev[r.Session]
		if (!known || rec.Ended) && !seeding {
			events = append(events, SessionEvent{At: at, Event: "session_started", Session: r.Name, SessionID: r.Session, Kind: r.Kind, Cwd: r.Cwd})
		}
		if !known || rec.Ended {
			rec.First, rec.Ended, rec.State, rec.StateAt, rec.Since = now, false, "", time.Time{}, ""
		}
		rec.Seen, rec.Missed, rec.Name, rec.Kind, rec.Cwd = now, 0, r.Name, r.Kind, r.Cwd
		if rec.State != "" {
			moved := r.IdleSince != rec.Since || (r.Bucket != BucketIdle && r.Bucket != BucketStalled && r.Bucket != BucketDone)
			if moved {
				events = append(events, SessionEvent{At: at, Event: "session_active", Session: r.Name, SessionID: r.Session, Kind: r.Kind, Cwd: r.Cwd, Reason: r.Reason, From: rec.State, Seconds: int64(state.Awake(rec.StateAt, now).Seconds())})
				rec.State, rec.StateAt, rec.Since = "", time.Time{}, ""
			}
		}
		ev := ""
		switch {
		case r.Bucket == BucketStalled && rec.Stalled != r.IdleSince:
			ev, rec.Stalled = "session_stalled", r.IdleSince
		case r.Bucket == BucketDone && rec.Done != r.IdleSince:
			ev, rec.Done = "session_done", r.IdleSince
		}
		if ev != "" {
			rec.State, rec.StateAt, rec.Since = strings.TrimPrefix(ev, "session_"), now, r.IdleSince
			events = append(events, SessionEvent{At: at, Event: ev, Session: r.Name, SessionID: r.Session, Kind: r.Kind, Cwd: r.Cwd, Reason: r.Reason, Idle: r.Idle, IdleSeconds: r.IdleSeconds})
		}
		prev[r.Session] = rec
	}
	ids := make([]string, 0, len(prev))
	for id := range prev {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		rec := prev[id]
		if seen[id] {
			continue
		}
		if now.Sub(rec.Seen) > sessionEventKeep {
			delete(prev, id)
			continue
		}
		if rec.Ended {
			continue
		}
		rec.Missed++
		if rec.Missed >= endAfterMisses && rec.Name == "" {
			rec.Ended = true // recorded before ccs kept names: its start was never told either
		} else if rec.Missed >= endAfterMisses {
			rec.Ended = true
			e := SessionEvent{At: rec.Seen.UTC().Format(time.RFC3339), Event: "session_ended", Session: rec.Name, SessionID: id, Kind: rec.Kind, Cwd: rec.Cwd, From: rec.State}
			if !rec.First.IsZero() {
				e.Seconds = int64(rec.Seen.Sub(rec.First).Seconds())
			}
			events = append(events, e)
		}
		prev[id] = rec
	}
	return events
}

// WatchSessions is github.SessionTick: triage the running sessions, write
// session_stalled and session_done for those that entered either, and with
// a ReapAfter, start closing the sessions the reap rule allows (reapIdle).
func WatchSessions(o github.SessionTickOpts) error {
	now, stallAfter := o.Now, o.StallAfter
	var live map[string]sessions.LiveSession
	scanned := false
	scan := func() map[string]sessions.LiveSession {
		if !scanned {
			live, scanned = liveSessions(), true
		}
		return live
	}
	if !o.NoEvents {
		// The orchestrator is never under a parent: drop any record that puts
		// it there before triage reads the parents, so it can't be reaped.
		sessions.DropOrchestratorParents()
		convs := liveConversations(scan())
		// Cloud sessions the running ones launched with claude --cloud
		// themselves, so this pass's PRs credit them.
		recordClouds(convs)
		if _, err := sessions.RecordBranchParents(convs); err != nil {
			state.LogActivity("branch parents: couldn't record: %v", err)
		}
		rows := triageRows(convs, live, now, stallAfter, false) // the state is a moment old
		// Never start closing a session on the way out.
		if o.ReapAfter > 0 && !o.Stopping() {
			if o.ArmReap == nil {
				reapIdle(rows, o.ReapAfter, now)
			} else {
				watchReap(rows, convs, o)
			}
		}
		prev := map[string]sessionEventRec{}
		if err := state.ReadRecord(sessionEventsPath(), &prev); state.Unreadable(err) {
			return err
		}
		if prev == nil {
			prev = map[string]sessionEventRec{}
		}
		if o.TreeWidth {
			if err := writeTreeWidth(rows, now); err != nil {
				state.LogActivity("tree width: %v", err)
			}
		}
		events := sessionEvents(rows, prev, now)
		if o.NudgeTodos {
			events = append(events, nudgeTodos(rows, now)...)
		}
		if err := github.WriteEventLines(events); err != nil {
			return err
		}
		for _, raw := range events {
			if e, ok := raw.(SessionEvent); ok && e.Event == "session_ended" && e.Kind == "codex" {
				lastSeen, _ := time.Parse(time.RFC3339, e.At)
				sessions.DropEndedEvents(e.SessionID, lastSeen)
			}
		}
		if err := state.SaveRecord(sessionEventsPath(), prev); err != nil {
			return err
		}
	}
	if o.Scorecard {
		sent, err := dailyScorecards(now, o.ScorecardAt, scan)
		if err != nil {
			state.LogActivity("daily scorecard: %v", err)
		}
		return github.WriteEventLines(sent)
	}
	return nil
}
