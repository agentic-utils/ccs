package mcp

import (
	"encoding/json"
	"fmt"
	"os"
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

const (
	// todoNudgeEvery is the least time between two nudges to one session.
	todoNudgeEvery = time.Hour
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
type todoNudgeRec struct {
	Name   string    `json:"name,omitempty"`
	At     time.Time `json:"at,omitzero"`
	Failed time.Time `json:"failed,omitzero"`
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
func todoNudgeText(r TriageRow, open []sessions.Item) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You've been idle %s with %s nothing blocks:\n", cmpOr(r.Idle, "a while"), plural(len(open), "open todo"))
	for i, t := range open {
		if i == todoNudgeItems {
			fmt.Fprintf(&b, "  +%d more (list_items)\n", len(open)-i)
			break
		}
		fmt.Fprintf(&b, "  #%d %s\n", t.ID, cut(t.Text, 160))
	}
	b.WriteString("Work on one now. If one can't move until something else happens, mark it blocked with list_edit blocked_by (\"#3\", \"session#3\", a PR address, or a few words such as \"reviewer approval\"), so it stops counting; tick or drop any that are done or no longer wanted. If you're waiting on purpose until a known time, use wait_until.")
	return b.String()
}

// nudgeTodos nudges each stalled row with open unblocked todos that wasn't
// nudged within todoNudgeEvery, records it, and returns the events.
func nudgeTodos(rows []TriageRow, now time.Time) []any {
	recs := map[string]todoNudgeRec{}
	if data, err := os.ReadFile(todoNudgesPath()); err == nil {
		json.Unmarshal(data, &recs)
	}
	changed := false
	for id, r := range recs {
		if now.Sub(r.At) > todoNudgeKeep && now.Sub(r.Failed) > todoNudgeKeep {
			delete(recs, id)
			changed = true
		}
	}
	var lists sessions.ListsFile
	loaded := false
	var events []any
	at := now.UTC().Format(time.RFC3339)
	for _, r := range rows {
		if r.Bucket != BucketStalled || r.TodosOpen <= r.TodosBlocked {
			continue
		}
		rec := recs[r.Session]
		if now.Sub(rec.At) < todoNudgeEvery || now.Sub(rec.Failed) < todoNudgeRetry {
			continue
		}
		if !loaded {
			lists, loaded = sessions.LoadLists(), true
		}
		open := lists.UnblockedOpen(r.Name, r.Session, sessions.DefaultList, now)
		if len(open) == 0 {
			continue
		}
		e := SessionEvent{At: at, Event: "session_nudged", Session: r.Name, SessionID: r.Session, Kind: r.Kind, Cwd: r.Cwd, Parent: r.Parent, Reason: plural(len(open), "open unblocked todo"), Idle: r.Idle, IdleSeconds: r.IdleSeconds}
		rec.Name = r.Name
		if err := sendTodoNudge(r, todoNudgeText(r, open)); err != nil {
			e.Event, e.Error = "session_nudge_failed", err.Error()
			rec.Failed = now
			state.LogActivity("todo nudge %s: %v", r.Name, err)
		} else {
			rec.At, rec.Failed = now, time.Time{}
			state.LogActivity("todo nudge %s: idle %s with %s", r.Name, r.Idle, e.Reason)
		}
		recs[r.Session] = rec
		changed = true
		events = append(events, e)
	}
	if changed {
		if err := github.WriteJSON(todoNudgesPath(), recs); err != nil {
			state.LogActivity("todo nudges: %v", err)
		}
	}
	return events
}
