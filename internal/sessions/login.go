package sessions

import (
	"cmp"
	"slices"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// UnansweredAfter is how long, awake, a turn waits for Claude's reply with no
// tool running before ccs says it probably can't reach Claude. Claude Code
// writes nothing while it retries a failing request, for an hour and more, so
// the silence is the only evidence; a healthy reply hardly ever takes this long.
const UnansweredAfter = 20 * time.Minute

// Unanswered is how long, awake, conv's turn has waited for Claude's reply,
// 0 while that is under UnansweredAfter, a tool of its runs (however long it
// takes), or it isn't mid-turn. A turn waiting on a subagent has a tool
// running or has ended; the caller leaves those with one running out.
func Unanswered(conv transcript.Conversation, st SessionStat, now time.Time) time.Duration {
	if conv.Kind != "" || st.Status != "busy" || conv.ToolRunning() {
		return 0
	}
	last := conv.LastTurnLine()
	if last.IsZero() {
		return 0
	}
	if st.Since.After(last) {
		last = st.Since // a turn begun since, its prompt not written yet
	}
	if !state.AwakeFor(last, now, UnansweredAfter) {
		return 0
	}
	return state.Awake(last, now)
}

// LoginLapse is one login that stopped working, with the sessions whose
// turns it ended. However many it ended, it is one thing to fix.
type LoginLapse struct {
	Owner transcript.Owner // whose login; the zero Owner when no session says
	IDs   []string         // the sessions it stopped, by id
	// Works: that login has worked since (a reply, or a /login), so all that
	// is left is a message to each session, whose turn is over.
	Works bool
}

// LoginLapses groups the running Claude sessions whose last turn a lapsed
// login ended by the account they run on, those not working yet first.
func LoginLapses(running []transcript.Conversation) []LoginLapse {
	by := map[transcript.Owner]*LoginLapse{}
	failed := map[transcript.Owner]time.Time{}
	for _, c := range running {
		if c.Kind != "" || !c.LoginLapsed {
			continue
		}
		o := ClaudeOwner(c)
		if by[o] == nil {
			by[o] = &LoginLapse{Owner: o}
		}
		by[o].IDs = append(by[o].IDs, c.SessionID)
		if at, err := time.Parse(time.RFC3339Nano, c.LastErrorTs); err == nil && at.After(failed[o]) {
			failed[o] = at
		}
	}
	if len(by) == 0 {
		return nil
	}
	for _, c := range running {
		if c.Kind != "" {
			continue
		}
		if l := by[ClaudeOwner(c)]; l != nil && c.LoginWorked().After(failed[l.Owner]) {
			l.Works = true
		}
	}
	var out []LoginLapse
	for _, l := range by {
		slices.Sort(l.IDs)
		out = append(out, *l)
	}
	slices.SortFunc(out, func(a, b LoginLapse) int {
		if a.Works != b.Works {
			if a.Works {
				return 1
			}
			return -1
		}
		return cmp.Or(len(b.IDs)-len(a.IDs), cmp.Compare(a.IDs[0], b.IDs[0]))
	})
	return out
}
