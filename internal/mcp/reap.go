package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// ccs watch's reaper: each session tick, a Claude Code or Codex session under a
// parent that has sat idle (or done) for ReapAfter with nothing open is
// closed as close_session closes it: a turn to hand over, two minutes at
// most, then stopped, its claims and children moved to its parent. One idle
// with open todos is never closed: triage marks it instead (reapable false,
// "idle with N open todos").

// DefaultReapAfter is ccs watch's --reap-after.
const DefaultReapAfter = 10 * time.Minute

// reapContext is what the reap rule needs besides a session's row: who has
// running children, who has ever had children, the orchestrator, the
// pinned sessions, each session's teammate processes and its Slack thread
// claims.
type reapContext struct {
	inputs         *sessions.CodexInputScan
	claims         func() codexClaimView
	inbox          func() (msgStore, error)
	parentIDs      map[string]string
	copies         map[string]bool // session names with multiple running processes
	parents        sessions.ParentsFile
	delays         reapDelays
	delayErr       error
	runningKids    map[string]int  // parent name to its running children
	busyCodex      map[string]bool // Codex names, true unless confirmed idle and available this scan
	hadKids        map[string]bool // parent names and ids with a launch-parents record, closed children included
	teammates      map[string]int  // session id to its running teammate processes
	orchID         string
	orchName       string
	pinned         map[string]bool
	pinsUnreadable bool
	threads        func(id string) []string
	seen           func(id string) (first time.Time, known bool) // when ccs watch first saw it running (watchFirstSeen)
	now            time.Time
	branched       map[string]bool // session ids whose parent was only inherited from the session they were branched from
}

// newReapContext reads the context for rows.
func newReapContext(rows []TriageRow) reapContext {
	var delays reapDelays
	err := state.ReadRecord(reapDelayPath(), &delays)
	return reapContextWithDelays(rows, delays, err)
}

func reapContextWithDelays(rows []TriageRow, delays reapDelays, delayErr error) reapContext {
	c := reapContext{
		delays: delays, delayErr: delayErr,
		inputs:      new(sessions.CodexInputScan),
		claims:      sync.OnceValue(readCodexClaims),
		inbox:       sync.OnceValues(readInbox),
		runningKids: map[string]int{}, busyCodex: map[string]bool{}, parentIDs: map[string]string{}, copies: map[string]bool{},
		pinned: pinnedSessions(), threads: threadClaims, seen: watchFirstSeen(), now: time.Now(),
	}
	c.pinsUnreadable = c.pinned == nil
	names := map[string]string{}
	for _, r := range rows {
		if r.Kind == transcript.KindCodex && r.Name != "" {
			// An asynchronous question can outlive a turn or appear while
			// tools are still running. Neither waiting nor unknown proves idle.
			c.busyCodex[r.Name] = c.busyCodex[r.Name] || r.Status != "idle"
		}
		if r.Parent != "" {
			c.runningKids[r.Parent]++
		}
		if r.Name != "" {
			if r.copies {
				c.copies[r.Name] = true
			}
			if r.Session != "" {
				names[r.Session] = r.Name
			}
			if _, seen := c.parentIDs[r.Name]; seen {
				c.parentIDs[r.Name] = "" // a name shared by two sessions identifies neither
			} else {
				c.parentIDs[r.Name] = r.Session
			}
		}
	}
	c.parents = sessions.LoadParents()
	c.hadKids = hadKidsFrom(c.parents, names)
	c.branched = branchedIDs(c.parents)
	c.teammates = teammateProcs()
	c.orchID, c.orchName = reportTopID()
	return c
}

// hadKids is every parent name and id with a launch-parents record, by the
// name each has now (running: the running sessions' names by id).
func hadKids(running map[string]string) map[string]bool {
	return hadKidsFrom(sessions.LoadParents(), running)
}

func hadKidsFrom(f sessions.ParentsFile, running map[string]string) map[string]bool {
	out := map[string]bool{}
	parentNow := f.ParentNow(running)
	for _, p := range f.Parents {
		if name, _ := parentNow(p); name != "" {
			out[name] = true
		}
		if p.ParentID != "" {
			out[p.ParentID] = true
		}
	}
	return out
}

// branchedIDs is each session with a sessions.SourceBranch record.
func branchedIDs(f sessions.ParentsFile) map[string]bool {
	out := map[string]bool{}
	for _, p := range f.Parents {
		if p.Source == sessions.SourceBranch {
			out[p.ChildID] = true
		}
	}
	return out
}

// isOrchestrator says whether r coordinates others: it launched or adopted
// a session (a launch-parents record names it as parent, even one whose
// children have all closed), or, before it has, its name says it is one.
// A sub-orchestrator sits idle between its children's events, so idleness
// says nothing about whether it is done.
func (c reapContext) isOrchestrator(r TriageRow) bool {
	return c.hadKids[r.Name] || c.hadKids[r.Session] || r.Name == "orchestrator" || strings.HasSuffix(r.Name, "-orchestrator")
}

// orchestrates is isOrchestrator or r being the orchestrator ccs set up.
func (c reapContext) orchestrates(r TriageRow) bool {
	return c.isOrchestrator(r) || r.Session == c.orchID || c.orchName != "" && r.Name == c.orchName
}

// teammateProcs counts, by lead session id, the running teammate processes:
// Claude Code starts a teammate in a tmux pane as its own claude process
// with --parent-session-id <lead>, and writes no subagent meta.json for it,
// so only the process list shows it. A failed listing counts none.
var teammateProcs = func() map[string]int {
	out := map[string]int{}
	tree, err := proc.PsTree()
	if err != nil {
		return out
	}
	for _, line := range strings.Split(tree, "\n") {
		if id := parentSessionArg(line); id != "" {
			out[id]++
		}
	}
	return out
}

// parentSessionArg is the --parent-session-id value in a process's command
// line, "" when it has none.
func parentSessionArg(cmd string) string {
	f := strings.Fields(cmd)
	for i, a := range f {
		if a == "--parent-session-id" && i+1 < len(f) {
			return f[i+1]
		}
		if v, ok := strings.CutPrefix(a, "--parent-session-id="); ok {
			return v
		}
	}
	return ""
}

// watchFirstSeen is when ccs watch first saw each session running, from
// the record its session events keep (sessionEventRec.First): known false
// for a session it has no record of, or whose end it has told since (a
// resume is a new sighting). A record from before First was kept says
// known with a zero time. Stubbed in tests.
var watchFirstSeen = func() func(id string) (time.Time, bool) {
	recs := map[string]sessionEventRec{}
	if data, err := os.ReadFile(sessionEventsPath()); err == nil {
		json.Unmarshal(data, &recs)
	}
	return func(id string) (time.Time, bool) {
		rec, ok := recs[id]
		if !ok || rec.Ended {
			return time.Time{}, false
		}
		return rec.First, true
	}
}

// firstSightHold says why r mustn't be reaped yet as a session ccs watch
// has only just started tracking: not seen by it before this tick, or
// first seen under ReapResumeGrace ago. Its idleness until then was never
// watched (the watcher wasn't running, or the Mac slept through it), so
// one sighting says nothing about whether it is done: the same grace as a
// resume. "" when nothing holds it.
func firstSightHold(r TriageRow, c reapContext) string {
	if c.seen == nil {
		return ""
	}
	first, known := c.seen(r.Session)
	switch {
	case !known:
		return "ccs watch has only just seen it"
	case !first.IsZero() && !state.AwakeFor(first, c.now, ReapResumeGrace):
		return fmt.Sprintf("ccs watch first saw it %s ago, under %s", shortAgo(state.Awake(first, c.now)), shortAgo(ReapResumeGrace))
	}
	return ""
}

// threadClaims is github.ThreadsOf, stubbed in tests.
var threadClaims = github.ThreadsOf

// pinnedSessions is the session ids pinned in ccs's list (^X P), from the
// marks file the TUI keeps. A nil map means the pins could not be read.
var pinnedSessions = func() map[string]bool {
	var m *struct {
		Pinned []string `json:"pinned"`
	}
	out := map[string]bool{}
	data, err := os.ReadFile(state.MarksPath)
	if os.IsNotExist(err) {
		return out
	}
	if err != nil || json.Unmarshal(data, &m) != nil || m == nil {
		return nil
	}
	for _, id := range m.Pinned {
		out[id] = true
	}
	return out
}

const busyCodexParent = "its Codex parent is not yet available for a handover"

// A busy Codex parent reads its queue after the turn. Wait for another
// scan instead of spending the receipt deadline and then backing off for
// an hour. Only check this before starting. Receiving the handover itself
// can make the parent busy when reapCodex runs its final checks.
func reapStartBlock(r TriageRow, c reapContext, after time.Duration) string {
	if why := reapBlock(r, c, after); why != "" {
		return why
	}
	if c.copies[r.Parent] {
		return "its parent has multiple running copies"
	}
	if c.busyCodex[r.Parent] {
		return busyCodexParent
	}
	// Triage can still show a recorded parent by name while it is
	// offline. A same-named replacement cannot receive its handover.
	if r.Kind == transcript.KindCodex {
		p, ok := c.parents.RecordFor(r.Name, r.Session)
		if !ok || p.ParentID == "" || p.ParentID == r.Session || p.ChildID != "" && p.ChildID != r.Session {
			return "cannot verify the recorded parent for the Codex handover"
		}
		if c.parentIDs[r.Parent] != p.ParentID {
			return "its recorded parent is unavailable or ambiguous"
		}
	}
	if why := c.handoverDelay(r); why != "" {
		return why
	}
	// Codex can still look idle between queue acceptance and the next
	// turn. Give the user's work priority before sending a handover.
	if _, codex := c.busyCodex[r.Parent]; codex {
		id := c.parentIDs[r.Parent]
		if id == "" {
			return "cannot identify a unique Codex parent for the handover"
		}
		if err := c.inputs.Check(id); err != nil {
			return "waiting for its Codex parent: " + err.Error()
		}
	}
	return childDeliveryBlock(r, c)
}

func childDeliveryBlock(r TriageRow, c reapContext) string {
	if r.Kind == transcript.KindCodex && r.Session != "" {
		if err := c.inputs.Check(r.Session); err != nil {
			return err.Error()
		}
		if c.claims != nil {
			if why := c.claims().block(r.Session); why != "" {
				return why
			}
		}
	}
	// Reuse the pass's inbox snapshot, including for a previously busy turn.
	// The close itself still checks a fresh copy before sending or stopping.
	if c.inbox != nil && r.Session != "" {
		if err := checkDeliveries(r.Session, c.inbox); err != nil {
			return err.Error()
		}
	}
	return ""
}

// reapBlock says why r mustn't be reaped after `after` of idleness, "" when
// it may. The first rule that holds it is the one named.
func reapBlock(r TriageRow, c reapContext, after time.Duration) string {
	switch {
	case r.Kind == transcript.KindCodex && (r.Status != "idle" || r.PID <= 0 || r.Session == "" || r.Name == "" || r.TodosBlocked > 0):
		return "Codex needs a known idle process with no blocked todos"
	case r.Kind != "claude" && r.Kind != transcript.KindCodex:
		return r.Kind + " sessions are never closed automatically"
	case r.copies:
		return "this session has multiple running copies"
	case r.oneShot:
		return "it is a one-shot run, which ends by itself"
	case r.Parent == "":
		return "it has no parent (a session you started yourself is never closed automatically)"
	case r.Session == c.orchID || c.orchName != "" && r.Name == c.orchName:
		return "it is the orchestrator"
	case c.isOrchestrator(r):
		return "it is an orchestrator (it has launched or adopted sessions)"
	case c.branched[r.Session]:
		// Its todos, claims and pin are still the original's, so nothing
		// here can say whether it has work open.
		return "it was branched from another session, which may still hold its todos and claims"
	case r.listsUnreadable || c.pinsUnreadable:
		return "unreadable lists or marks"
	case c.pinned[r.Session]:
		return "it is pinned"
	case r.Status == "busy":
		return "it is mid-turn" // a turn gone quiet is stalled, but only a person may stop it
	case r.Status == "shell":
		return "it has a shell running in the background"
	case r.APIError != "":
		return "its last turn ended on an API error (" + r.APIError + "): it is stuck, not finished"
	case r.Bucket != BucketIdle && r.Bucket != BucketStalled && r.Bucket != BucketDone:
		return "it is " + strings.ReplaceAll(r.Bucket, "_", " ")
	case r.resumeHold != "":
		return r.resumeHold
	case firstSightHold(r, c) != "":
		return firstSightHold(r, c)
	case r.TodosOpen > 0:
		return fmt.Sprintf("idle with %s", plural(r.TodosOpen, "open todo"))
	case len(r.OpenPRs) > 0:
		return fmt.Sprintf("it owns %s", plural(len(r.OpenPRs), "open PR"))
	case r.Tasks > 0 || r.Subagents > 0 || r.Schedules > 0:
		return "it has background tasks, subagents or wake-ups pending"
	case c.teammates[r.Session] > 0:
		return fmt.Sprintf("it has %s", plural(c.teammates[r.Session], "running teammate"))
	case c.runningKids[r.Name] > 0:
		return fmt.Sprintf("it has %s", plural(c.runningKids[r.Name], "running child"))
	case notIdleLongEnough(r, after):
		return "idle " + cmpOr(r.Idle, "just now") + ", under " + shortAgo(after)
	}
	if t := c.threads(r.Session); len(t) > 0 {
		return fmt.Sprintf("it owns %s (%s)", plural(len(t), "Slack thread"), strings.Join(t, ", "))
	}
	return ""
}

// notIdleLongEnough says r hasn't sat idle for after yet: the one block
// that lifts by itself, so triage's reason doesn't repeat it.
func notIdleLongEnough(r TriageRow, after time.Duration) bool {
	return r.IdleSince == "" || time.Duration(r.IdleSeconds)*time.Second < after
}

// markReapable sets each idle, stalled or done row's Reapable and, when it
// isn't, why (ReapBlockedBy). The reason says it too, so an orchestrator
// reading only the reasons sees what holds a session nobody will close (a
// Slack thread it owns, no parent, open todos), never just "nothing
// pending"; only the idle time still running out isn't repeated there.
func markReapable(rows []TriageRow, after time.Duration) {
	markReapableWith(rows, newReapContext(rows), after)
}

func markReapableWith(rows []TriageRow, c reapContext, after time.Duration) {
	for i := range rows {
		r := &rows[i]
		if r.Bucket != BucketIdle && r.Bucket != BucketStalled && r.Bucket != BucketDone {
			continue
		}
		why := reapStartBlock(*r, c, after)
		ok := why == ""
		r.Reapable = &ok
		r.ReapBlockedBy = why
		switch {
		case r.TodosOpen > 0:
			r.Reason += fmt.Sprintf("; idle with %s, so it won't be closed automatically", plural(r.TodosOpen, "open todo"))
		case !ok && !notIdleLongEnough(*r, after) && r.APIError == "": // the API error already leads its reason
			r.Reason += "; won't be closed automatically: " + why
		}
	}
}

// reapClose is the close the reaper runs: sessions.Close with its reason.
// Stubbed in tests.
var reapClose = func(name, id, why string) (string, error) {
	return sessions.Close(name, sessions.CloseOpts{ID: id, Why: why})
}

func (a reapAttempt) finishWatch(id string, result error, now time.Time) error {
	backoff := result != nil && !errors.Is(result, errDeferredBeforeNotice)
	var refused *refusedReport
	if errors.As(result, &refused) {
		a.RefusedReport = refused.fingerprint
	}
	return a.finish(id, backoff, now)
}

// reapRetry is how long a session whose reap failed is left alone.
const reapRetry = time.Hour

var (
	reapMu      sync.Mutex
	reapBusy    = map[string]bool{}      // session ids being closed now
	reapParents = map[string]bool{}      // Codex parent ids with a handover in progress
	reapFailed  = map[string]time.Time{} // session ids whose close failed, when
	reapWG      sync.WaitGroup
)

// reapIdle starts a close, in the background, of each row the rule allows
// (never one already being closed, nor one whose close failed within
// reapRetry), each writing an activity log line once it ends and an event:
// session_reaped only once the session really was closed, else
// session_reap_failed with the close's error. It returns the sessions it started on.
func reapIdle(rows []TriageRow, after time.Duration, now time.Time) []string {
	return reapScan{}.start(rows, after, now)
}

// A regular pass collects the child and parent ids it had to defer.
// An extra scan sees the whole tree but only considers those exact pairs.
type reapScan struct {
	waiting  map[string]string
	only     map[string]string
	stopping func() bool
}

// Observe direct and peer inputs even while work, a pin or an open PR
// prevents a close. By the next pass the input can have rotated away.
// A failed observation never grants permission to close. The eligibility
// and final delivery checks still have to pass.
func (c reapContext) observeCodexReceipts(rows []TriageRow) {
	var inbox msgStore
	var pending map[string]bool
	for _, r := range rows {
		if r.Kind != transcript.KindCodex || r.Session == "" {
			continue
		}
		_ = c.inputs.Check(r.Session)
		if pending == nil {
			if s, err := c.inbox(); err == nil {
				inbox = s
			}
			pending = inbox.pendingCodexRecipients()
		}
		if pending[r.Session] {
			// Use the complete thread so an earlier confirmed input is
			// reserved even when another queue entry has the same text.
			_, _ = inbox.confirmCodexInbox(r.Session)
			delete(pending, r.Session)
		}
	}
}

func (scan reapScan) start(rows []TriageRow, after time.Duration, now time.Time) []string {
	c := newReapContext(rows)
	c.now = now
	c.observeCodexReceipts(rows)
	closeFn := reapClose // read here, never in the goroutines, so a test's stub can be put back
	var started []string
	for _, r := range rows {
		if scan.stopping != nil && scan.stopping() {
			break
		}
		parentID := c.parentIDs[r.Parent]
		if scan.only != nil && (parentID == "" || scan.only[r.Session] != parentID) {
			continue
		}
		if block := reapStartBlock(r, c, after); block != "" {
			if block == busyCodexParent && scan.waiting != nil && parentID != "" && r.Session != "" && c.handoverDelay(r) == "" {
				scan.waiting[r.Session] = parentID
			}
			continue
		}
		if scan.stopping != nil && scan.stopping() {
			break
		}
		// Only one child can rely on this observation of an idle Codex
		// parent. Its handover may start the parent's next turn, leaving
		// a sibling queued until after the receipt deadline.
		_, codexParent := c.busyCodex[r.Parent]
		reapMu.Lock()
		if reapBusy[r.Session] || (codexParent && reapParents[parentID]) || now.Sub(reapFailed[r.Session]) < reapRetry {
			reapMu.Unlock()
			continue
		}
		reapBusy[r.Session] = true
		if codexParent {
			reapParents[parentID] = true // across overlapping scans and renames
			c.busyCodex[r.Parent] = true // rest of this scan, even if the close finishes
		}
		reapMu.Unlock()
		persist := c.codexHandover(r)
		release := func(failed bool) {
			reapMu.Lock()
			delete(reapBusy, r.Session)
			if codexParent {
				delete(reapParents, parentID)
			}
			if failed && !persist {
				reapFailed[r.Session] = time.Now()
			}
			reapMu.Unlock()
		}
		attempt := c.attempt(r)
		if persist {
			if ok, err := attempt.reserve(r.Session); !ok {
				release(false)
				if err != nil {
					state.LogActivity("reap %s: could not save handover attempt: %v", r.Name, err)
				}
				continue
			}
		}
		// Reserving can wait on the file lock. A stop during that wait
		// must neither send a notice nor start a retry delay.
		if scan.stopping != nil && scan.stopping() {
			if persist {
				if err := attempt.finish(r.Session, false, now); err != nil {
					state.LogActivity("reap %s: could not release handover attempt: %v", r.Name, err)
				}
			}
			release(false)
			break
		}
		started = append(started, r.Name)
		why := fmt.Sprintf("ccs watch is closing this session because it has sat idle for %s with nothing open (no open todos, PRs, Slack threads, tasks or wake-ups).", r.Idle)
		state.LogActivity("reap %s: idle %s under %s with nothing open; closing it", r.Name, r.Idle, r.Parent)
		reapWG.Add(1)
		go func(r TriageRow) {
			defer reapWG.Done()
			var text string
			var err error
			if r.Kind == transcript.KindCodex {
				text, err = reapCodex(r, after, why)
			} else {
				text, err = closeFn(r.Name, r.Session, why)
			}
			if persist {
				if saveErr := attempt.finishWatch(r.Session, err, time.Now()); saveErr != nil {
					state.LogActivity("reap %s: could not update handover attempt: %v", r.Name, saveErr)
				}
			}
			ev := SessionEvent{At: time.Now().UTC().Format(time.RFC3339), Event: "session_reaped", Session: r.Name, SessionID: r.Session, Kind: r.Kind, Cwd: r.Cwd, Parent: r.Parent, Reason: r.Reason, Idle: r.Idle, IdleSeconds: r.IdleSeconds}
			release(err != nil)
			if err != nil {
				// Not closed: say so under its own name, so nothing reading
				// the events takes a session that is still running for gone.
				ev.Event = "session_reap_failed"
				ev.Error = err.Error()
				state.LogActivity("reap %s: %v", r.Name, err)
			} else {
				first, _, _ := strings.Cut(text, "\n")
				ev.Outcome = first
				state.LogActivity("reap %s: %s", r.Name, strings.ReplaceAll(text, "\n", "; "))
			}
			if werr := github.WriteEventLines([]any{ev}); werr != nil {
				state.LogActivity("reap %s: couldn't write its event: %v", r.Name, werr)
			}
		}(r)
	}
	return started
}

// DrainReaps waits for the closes reapIdle started: github.SessionTickDrain.
func DrainReaps() { reapWG.Wait() }

// ReapResumeGrace is how long after a restart or resume a session is never
// reaped: a resumed worker sits idle until its parent or an event gives it
// work, and that idleness says nothing about whether it is done.
const ReapResumeGrace = 30 * time.Minute

// restartNoticeMark is the start of ccs restart's first prompt
// (sessions.RestartNote), found in a transcript's user message.
const restartNoticeMark = "Automatic notice from ccs restart"

// resumeHold says why conv, whose claude process started at start, mustn't
// be reaped yet as a session restarted or resumed (it has messages from
// before its process started): within ReapResumeGrace of the start, while
// its last message is ccs restart's notice, or while it has said nothing
// since the start. "" when nothing holds it, or the start isn't known.
func resumeHold(conv transcript.Conversation, start, now time.Time) string {
	if start.IsZero() {
		return ""
	}
	resumed, spoke := false, false
	for _, m := range conv.Messages {
		ts, err := time.Parse(time.RFC3339Nano, m.Ts)
		if err != nil {
			continue
		}
		if ts.Before(start) {
			resumed = true
		} else if m.Role == "assistant" {
			spoke = true
		}
	}
	if !resumed {
		return "" // a new session: its brief starts its first turn
	}
	ago := state.Awake(start, now)
	switch {
	case ago < ReapResumeGrace:
		return fmt.Sprintf("it was restarted or resumed %s ago, under %s", shortAgo(ago), shortAgo(ReapResumeGrace))
	case !spoke:
		return "it was restarted or resumed and hasn't taken a turn since"
	}
	if n := transcript.LastSaid(conv.Messages); n >= 0 && conv.Messages[n].Role == "user" && strings.Contains(conv.Messages[n].Text, restartNoticeMark) {
		return "its last message is ccs restart's notice: it hasn't taken a turn since"
	}
	return ""
}
