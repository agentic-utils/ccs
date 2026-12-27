package mcp

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Todo nudges: after each pass, ccs watch tells a stalled session (idle past
// --stall-after with nothing pending) that still has open todos nothing
// blocks to get on with one, mark it blocked, or tick or drop it. Sessions
// whose open todos are all blocked aren't stalled (allBlocked) and aren't
// told. An orchestrator is never stalled, so never told. The notice goes
// over the session's own socket (a Codex session's codex queue) in ccs
// watch's automatic-notice envelope, with no reply address, never typed; an
// agy session, which only takes typing, gets it in its read_messages inbox
// (github.AgyInbox). At most one a session every todoNudgeEvery.
//
// A session whose last turn ended in an API error (TriageRow.APIError) is
// stalled at once, and a nudge to it during an outage only starts a turn
// that fails the same way. So while its turns keep ending in an API error,
// each nudge doubles the wait before the next (todoNudgeWait: 1h, 2h, 4h,
// at most todoNudgeErrMax), and the first skipped pass of each wait is
// logged. A turn that ends without one (not busy, no APIError) resets it.
// A probe for the API being down everywhere was left out: the backoff
// already bounds the cost to a handful of nudges a day, and a probe built
// from other sessions' errors would also hold back a session whose error
// was its own (one account's rate limit).

const (
	// todoNudgeEvery is the least time between two nudges to one session.
	todoNudgeEvery = time.Hour
	// todoNudgeErrMax caps the doubled wait for a session whose turns keep
	// ending in an API error.
	todoNudgeErrMax = 8 * time.Hour
	// todoNudgeRetry is how soon a nudge that couldn't be sent is tried again.
	todoNudgeRetry = 15 * time.Minute
	// todoNudgeKeep: a record older than this is dropped.
	todoNudgeKeep = 24 * time.Hour
	// todoNudgeItems is how many items a nudge names.
	todoNudgeItems = 5
)

// todoNudgesPath keeps when each session was last nudged, beside the
// settings.
var todoNudgesPath = func() string {
	return filepath.Join(filepath.Dir(state.SettingsPath), "todo-nudges.json")
}

// todoNudgeRec is one session's last nudge (At) or failed attempt (Failed).
// ErrNudges counts the nudges sent in a row while its last turn ended in an
// API error, and SkipLogged is the At whose wait has had its skip logged.
type todoNudgeRec struct {
	Name       string    `json:"name,omitempty"`
	At         time.Time `json:"at,omitzero"`
	Failed     time.Time `json:"failed,omitzero"`
	ErrNudges  int       `json:"err_nudges,omitempty"`
	SkipLogged time.Time `json:"skip_logged,omitzero"`
}

// todoNudgeWait is the least time after rec.At before r is nudged again:
// todoNudgeEvery, doubled for each nudge sent while its turns ended in an
// API error, up to todoNudgeErrMax.
func todoNudgeWait(r TriageRow, rec todoNudgeRec) time.Duration {
	if r.APIError == "" {
		return todoNudgeEvery
	}
	wait := todoNudgeEvery
	for i := 0; i < rec.ErrNudges && wait < todoNudgeErrMax; i++ {
		wait *= 2
	}
	return min(wait, todoNudgeErrMax)
}

// sendTodoNudge delivers a nudge to r's session; stubbed in tests.
var sendTodoNudge = func(r TriageRow, text string) error {
	c := github.PRClaim{Session: r.Session, PID: r.PID}
	switch r.Kind {
	case transcript.KindCodex:
		c = github.PRClaim{Session: r.Session, Kind: transcript.KindCodex, Thread: r.Session}
	case transcript.KindAgy:
		c = github.PRClaim{Session: r.Session, Kind: transcript.KindAgy, Name: r.Name}
	}
	return github.SendNudge(c, text)
}

// todoNudgeText is what r is told about its open, unblocked todos.
func todoNudgeText(r TriageRow, open []sessions.OpenItem) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You've been idle %s with %s nothing blocks:\n", cmpOr(r.Idle, "a while"), plural(len(open), "open todo"))
	older := false
	for i, t := range open {
		if i == todoNudgeItems {
			fmt.Fprintf(&b, "  +%d more (list_items)\n", len(open)-i)
			break
		}
		fmt.Fprintf(&b, "  %s#%d %s\n", t.KeptAs, t.ID, cut(t.Text, 160))
		older = older || t.KeptAs != ""
	}
	if older {
		b.WriteString("Check list_items for older names before editing. Never use a prefixed number on the current list or edit under a name another session has taken.\n")
	}
	b.WriteString("Work on one now. Mark it in progress with list_edit in_progress=true when you resume. If one can't move until something else happens, mark it blocked with list_edit blocked_by (\"#3\", \"session#3\", a PR address, or a few plain words on who or what you wait for, such as \"Sam's approval of the registry change\"), so it stops counting; tick or drop any that are done or no longer wanted. If you're waiting on purpose until a known time, use wait_until. Keep each item's text a plain sentence the user can read, with your working detail in its notes (list_edit).")
	return b.String()
}

// nudgeTodos nudges each stalled row with open unblocked todos that wasn't
// nudged within todoNudgeEvery, records it, and returns the events.
func nudgeTodos(rows []TriageRow, now time.Time) []any {
	recs := map[string]todoNudgeRec{}
	if err := state.ReadRecord(todoNudgesPath(), &recs); state.Unreadable(err) {
		state.LogActivity("todo nudges: %v", err)
		return nil // not knowing who was nudged, nudge no one twice
	}
	if recs == nil {
		recs = map[string]todoNudgeRec{}
	}
	changed := false
	for id, r := range recs {
		if now.Sub(r.At) > todoNudgeKeep && now.Sub(r.Failed) > todoNudgeKeep {
			delete(recs, id)
			changed = true
		}
	}
	var lists *sessions.ListLookup
	var events []any
	at := now.UTC().Format(time.RFC3339)
	for _, r := range rows {
		rec, had := recs[r.Session]
		if had && rec.ErrNudges > 0 && r.APIError == "" && r.Status != "busy" {
			// A turn ended without an API error: the API answers again.
			rec.ErrNudges, rec.SkipLogged = 0, time.Time{}
			recs[r.Session] = rec
			changed = true
		}
		if r.Bucket != BucketStalled || r.TodosOpen <= r.TodosBlocked {
			continue
		}
		if r.Status == "busy" {
			continue // hung or unanswered mid-turn: it couldn't take a message in
		}
		if !state.AwakeFor(rec.Failed, now, todoNudgeRetry) {
			continue
		}
		if wait := todoNudgeWait(r, rec); !state.AwakeFor(rec.At, now, wait) {
			if r.APIError != "" && rec.ErrNudges > 0 && !rec.SkipLogged.Equal(rec.At) {
				state.LogActivity("todo nudge %s: skipped until %s, or later by any time asleep: its last turn ended on an API error (%s) after %s in a row", r.Name, rec.At.Add(wait).Local().Format("15:04"), r.APIError, plural(rec.ErrNudges, "nudge"))
				rec.SkipLogged = rec.At
				recs[r.Session] = rec
				changed = true
			}
			continue
		}
		if lists == nil {
			lists = sessions.LoadLists().Lookup()
		}
		open := lists.UnblockedOpen(r.Name, r.Session, sessions.DefaultList, now)
		if len(open) == 0 {
			continue
		}
		e := SessionEvent{At: at, Event: "session_nudged", Session: r.Name, SessionID: r.Session, Kind: r.Kind, Cwd: r.Cwd, Parent: r.Parent, Reason: plural(len(open), "open unblocked todo"), Idle: r.Idle, IdleSeconds: r.IdleSeconds}
		rec.Name = r.Name
		err := sendTodoNudge(r, todoNudgeText(r, open))
		if err != nil && !uncertainQueue(r.Kind, err) {
			e.Event, e.Error = "session_nudge_failed", err.Error()
			rec.Failed = now
			state.LogActivity("todo nudge %s: %v", r.Name, err)
		} else {
			rec.At, rec.Failed = now, time.Time{}
			if r.APIError != "" {
				rec.ErrNudges++
			}
			// A timeout can follow acceptance. Keep the ordinary hourly
			// interval and API backoff instead of retrying as a refusal.
			if err != nil {
				e.Event, e.Error = "session_nudge_unconfirmed", err.Error()
				state.LogActivity("todo nudge %s: queue unconfirmed: %v", r.Name, err)
			} else {
				state.LogActivity("todo nudge %s: idle %s with %s", r.Name, r.Idle, e.Reason)
			}
		}
		recs[r.Session] = rec
		changed = true
		events = append(events, e)
	}
	if changed {
		if err := state.SaveRecord(todoNudgesPath(), recs); err != nil {
			state.LogActivity("todo nudges: %v", err)
		}
	}
	return events
}
