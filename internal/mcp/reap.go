package mcp

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
)

// ccs watch's reaper: each session tick, a Claude Code session under a
// parent that has sat idle (or done) for ReapAfter with nothing open is
// closed as close_session closes it: a turn to hand over, two minutes at
// most, then stopped, its claims and children moved to its parent. One idle
// with open todos is never closed: triage marks it instead (reapable false,
// "idle with N open todos").

// DefaultReapAfter is ccs watch's --reap-after.
const DefaultReapAfter = 10 * time.Minute

// reapContext is what the reap rule needs besides a session's row: who has
// running children, the orchestrator, the pinned sessions, and each
// session's Slack thread claims.
type reapContext struct {
	runningKids map[string]int // parent name to its running children
	orchID      string
	orchName    string
	pinned      map[string]bool
	threads     func(id string) []string
}

// newReapContext reads the context for rows.
func newReapContext(rows []TriageRow) reapContext {
	c := reapContext{runningKids: map[string]int{}, pinned: pinnedSessions(), threads: threadClaims}
	for _, r := range rows {
		if r.Parent != "" {
			c.runningKids[r.Parent]++
		}
	}
	c.orchID, c.orchName = reportTopID()
	return c
}

// threadClaims is github.ThreadsOf, stubbed in tests.
var threadClaims = github.ThreadsOf

// pinnedSessions is the session ids pinned in ccs's list (^X P), from the
// marks file the TUI keeps. Stubbed in tests.
var pinnedSessions = func() map[string]bool {
	var m struct {
		Pinned []string `json:"pinned"`
	}
	out := map[string]bool{}
	if data, err := os.ReadFile(state.MarksPath); err == nil && json.Unmarshal(data, &m) == nil {
		for _, id := range m.Pinned {
			out[id] = true
		}
	}
	return out
}

// reapBlock says why r mustn't be reaped after `after` of idleness, "" when
// it may. The first rule that holds it is the one named.
func reapBlock(r TriageRow, c reapContext, after time.Duration) string {
	switch {
	case r.Kind != "claude":
		return r.Kind + " sessions are never closed automatically"
	case r.Parent == "":
		return "it has no parent (a session you started yourself is never closed automatically)"
	case r.Session == c.orchID || c.orchName != "" && r.Name == c.orchName:
		return "it is the orchestrator"
	case c.pinned[r.Session]:
		return "it is pinned"
	case r.Bucket != BucketIdle && r.Bucket != BucketStalled && r.Bucket != BucketDone:
		return "it is " + strings.ReplaceAll(r.Bucket, "_", " ")
	case r.TodosOpen > 0:
		return fmt.Sprintf("idle with %s", plural(r.TodosOpen, "open todo"))
	case len(r.OpenPRs) > 0:
		return fmt.Sprintf("it owns %s", plural(len(r.OpenPRs), "open PR"))
	case r.Tasks > 0 || r.Subagents > 0 || r.Schedules > 0:
		return "it has background tasks, subagents or wake-ups pending"
	case c.runningKids[r.Name] > 0:
		return fmt.Sprintf("it has %s", plural(c.runningKids[r.Name], "running child"))
	case r.IdleSince == "" || time.Duration(r.IdleSeconds)*time.Second < after:
		return "idle " + cmpOr(r.Idle, "just now") + ", under " + shortAgo(after)
	}
	if t := c.threads(r.Session); len(t) > 0 {
		return fmt.Sprintf("it owns %s", plural(len(t), "Slack thread"))
	}
	return ""
}

// markReapable sets each idle, stalled or done row's Reapable and, when it
// isn't, why (ReapBlockedBy); one idle with open todos also says so in its
// reason, so an orchestrator sees work left on a session nobody will close.
func markReapable(rows []TriageRow, after time.Duration) {
	c := newReapContext(rows)
	for i := range rows {
		r := &rows[i]
		if r.Bucket != BucketIdle && r.Bucket != BucketStalled && r.Bucket != BucketDone {
			continue
		}
		why := reapBlock(*r, c, after)
		ok := why == ""
		r.Reapable = &ok
		r.ReapBlockedBy = why
		if r.TodosOpen > 0 {
			r.Reason += fmt.Sprintf("; idle with %s, so it won't be closed automatically", plural(r.TodosOpen, "open todo"))
		}
	}
}

// reapClose is the close the reaper runs: sessions.Close with its reason.
// Stubbed in tests.
var reapClose = func(name, id, why string) (string, error) {
	return sessions.Close(name, sessions.CloseOpts{ID: id, Why: why})
}

// reapRetry is how long a session whose reap failed is left alone.
const reapRetry = time.Hour

var (
	reapMu     sync.Mutex
	reapBusy   = map[string]bool{}      // session ids being closed now
	reapFailed = map[string]time.Time{} // session ids whose close failed, when
	reapWG     sync.WaitGroup
)

// reapIdle starts a close, in the background, of each row the rule allows
// (never one already being closed, nor one whose close failed within
// reapRetry), each writing a session_reaped event and an activity log line
// once it ends. It returns the sessions it started on.
func reapIdle(rows []TriageRow, after time.Duration, now time.Time) []string {
	c := newReapContext(rows)
	closeFn := reapClose // read here, never in the goroutines, so a test's stub can be put back
	var started []string
	for _, r := range rows {
		if reapBlock(r, c, after) != "" {
			continue
		}
		reapMu.Lock()
		if reapBusy[r.Session] || now.Sub(reapFailed[r.Session]) < reapRetry {
			reapMu.Unlock()
			continue
		}
		reapBusy[r.Session] = true
		reapMu.Unlock()
		started = append(started, r.Name)
		why := fmt.Sprintf("ccs watch is closing this session because it has sat idle for %s with nothing open (no open todos, PRs, Slack threads, tasks or wake-ups).", r.Idle)
		state.LogActivity("reap %s: idle %s under %s with nothing open; closing it", r.Name, r.Idle, r.Parent)
		reapWG.Add(1)
		go func(r TriageRow) {
			defer reapWG.Done()
			text, err := closeFn(r.Name, r.Session, why)
			ev := SessionEvent{At: time.Now().UTC().Format(time.RFC3339), Event: "session_reaped", Session: r.Name, SessionID: r.Session, Kind: r.Kind, Cwd: r.Cwd, Parent: r.Parent, Reason: r.Reason, Idle: r.Idle, IdleSeconds: r.IdleSeconds}
			reapMu.Lock()
			delete(reapBusy, r.Session)
			if err != nil {
				reapFailed[r.Session] = time.Now()
			}
			reapMu.Unlock()
			if err != nil {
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
