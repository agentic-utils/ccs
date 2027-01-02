package mcp

import (
	"strings"
	"sync"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// StuckKind is why a running session can't go on until someone acts.
type StuckKind int

const (
	NotStuck        StuckKind = iota
	StuckError                // its last turn ended on an API error, and nothing will start the next
	StuckLogin                // the same, the error being a login that lapsed
	StuckUnanswered           // mid-turn, with no answer from Claude (sessions.Unanswered)
	StuckHung                 // mid-turn, with nothing written for HungAfter: one long command, or hung
)

// StuckTurn is a session's stuck turn: the zero one when it isn't stuck.
type StuckTurn struct {
	Kind StuckKind
	For  time.Duration // awake time since it last did anything
}

// StuckOf reads triage's rules for a turn that has stopped (classify: login
// lapsed, no answer, hung, ended on an API error) for the list, so the list,
// Tab and the orchestrators' notices agree. st is its status, start its
// process's start. running counts its background tasks and subagents, asked
// only once it looks stuck, so this is cheap for every other session.
func StuckOf(c transcript.Conversation, st sessions.SessionStat, start, now time.Time, running func() (tasks, subagents int)) StuckTurn {
	if c.UsagePaused(now) {
		return StuckTurn{}
	}
	st = sessions.StatNow(st, &c)
	last, _ := time.Parse(time.RFC3339Nano, c.LastTimestamp)
	switch st.Status {
	case "waiting":
		return StuckTurn{}
	case "busy":
		unanswered, quiet := sessions.Unanswered(c, st, now), time.Duration(0)
		if !last.IsZero() { // nothing said yet: nothing to judge by, as in quietTurn
			quiet = quietFor(maxTime(last, lastStir(c, st)), now)
		}
		if unanswered == 0 && quiet == 0 || waitMarked(c.SessionID, now) {
			return StuckTurn{}
		}
		if _, subagents := running(); subagents > 0 {
			return StuckTurn{}
		}
		if unanswered > 0 {
			return StuckTurn{StuckUnanswered, unanswered}
		}
		return StuckTurn{StuckHung, quiet}
	}
	if c.LastError == "" {
		return StuckTurn{}
	}
	at, _ := time.Parse(time.RFC3339Nano, c.LastErrorTs)
	if c.LoginLapsed {
		return StuckTurn{StuckLogin, state.Awake(at, now)}
	}
	if endedOnError(c, last) == "" || waitMarked(c.SessionID, now) || len(transcript.PendingSchedules(c, start, now)) > 0 {
		return StuckTurn{}
	}
	if tasks, subagents := running(); tasks+subagents > 0 {
		return StuckTurn{}
	}
	return StuckTurn{StuckError, state.Awake(at, now)}
}

// lastStir is when c's turn last did anything: its last user or assistant
// line, tool calls and results included, or a turn begun since, its prompt
// not written yet.
func lastStir(c transcript.Conversation, st sessions.SessionStat) time.Time {
	if st.Status == "busy" {
		return maxTime(c.LastTurnLine(), st.Since)
	}
	return c.LastTurnLine()
}

// quietFor is how long, awake, a busy turn has written nothing since last, 0
// while that is under HungAfter.
func quietFor(last, now time.Time) time.Duration {
	if d := state.Awake(last, now); d >= HungAfter {
		return d
	}
	return 0
}

// waitsRead is waits.json as last read, for waitMarked: the list asks on every
// change it draws.
var waitsRead struct {
	sync.Mutex
	path string
	at   time.Time
	ids  map[string]time.Time
}

// waitsReadFor is how long waitMarked goes on what it read.
const waitsReadFor = 5 * time.Second

// waitMarked: session id has a wait_until mark still ahead of now.
func waitMarked(id string, now time.Time) bool {
	w := &waitsRead
	w.Lock()
	defer w.Unlock()
	if path := waitsPath(); path != w.path || time.Since(w.at) > waitsReadFor {
		w.path, w.at, w.ids = path, time.Now(), map[string]time.Time{}
		for id, m := range readWaits() {
			w.ids[id] = m.Until
		}
	}
	return w.ids[id].After(now)
}

// stuckLive: c, running as l, is stuck (StuckOf), for search_sessions.
func stuckLive(c transcript.Conversation, l sessions.LiveSession, now time.Time) bool {
	start, _ := time.Parse(time.ANSIC, strings.Join(strings.Fields(l.Start), " "))
	return StuckOf(c, l.Stat, start, now, func() (tasks, subagents int) {
		for _, s := range transcript.SubagentsOf(c) {
			if transcript.SubagentRunning(s, start, now) {
				subagents++
			}
		}
		return len(transcript.RunningTasks(c, start, now)), subagents + transcript.CodexSubagentsRunning(c, now)
	}).Kind != NotStuck
}
