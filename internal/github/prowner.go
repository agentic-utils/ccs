package github

import (
	"cmp"
	"strings"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Who has a PR, said the same way by ccs prs, ^G, ^O and ^T Y: the running
// session that claims it, else the running one that opened it ("unclaimed"),
// else nobody ("unowned").

// Running says whether a session runs now, by its id, or by its name: a /clear
// gives the session a new id under the same name.
type Running func(id, name string) bool

// SessionOn: a running session has r, claimed or only opened. With nil, it takes the list's own word (OpenerRunning),
// as a cloud session's PR always does, whose parent is what counts.
func (r PRRow) SessionOn(live Running) bool {
	return len(r.Owners) > 0 || r.openerRuns(live)
}

func (r PRRow) openerRuns(live Running) bool {
	if r.OpenedBy == nil {
		return false
	}
	if live == nil || r.Origin == OriginCloud {
		return r.OpenerRunning
	}
	return live(r.OpenedBy.Session, r.OpenedBy.Name)
}

func (r PRRow) opener() string { return cmp.Or(r.OpenedBy.Name, r.OpenedBy.Session) }

// Owner is who has r in a few words, for a row.
func (r PRRow) Owner(live Running) string {
	s := "unowned"
	switch {
	case len(r.Owners) > 0:
		s = strings.Join(r.Owners, ", ")
	case r.openerRuns(live):
		s = r.opener() + ", unclaimed"
	case r.OpenedBy != nil:
		s += ", from " + r.opener()
	}
	return transcript.CleanText(s)
}

// OwnerWhy is who has r in full, for its details.
func (r PRRow) OwnerWhy(live Running) string {
	s := "nobody: no running session claims it"
	switch {
	case len(r.Owners) > 0:
		s = strings.Join(r.Owners, ", ")
	case r.openerRuns(live) && r.Origin == OriginCloud:
		s = "nobody yet: the session that started " + r.opener() + " in the cloud is running, but hasn't claimed it"
	case r.openerRuns(live):
		s = "nobody yet: " + r.opener() + " opened it and is running, but hasn't claimed it"
	case r.OpenedBy != nil && r.Origin != OriginCloud:
		s = "nobody: " + r.opener() + " opened it and isn't running"
	}
	return transcript.CleanText(s)
}

// runningNow is the Claude Code sessions running now, each id's name: only
// they are recorded as openers. Stubbed in tests.
var runningNow = sessions.ClaudeRunningNames

// markOpeners sets OpenerRunning on the rows nobody claims.
func markOpeners(rows []PRRow) {
	var live Running
	for i := range rows {
		r := &rows[i]
		if len(r.Owners) > 0 || r.OpenedBy == nil {
			continue
		}
		if live == nil {
			live = RunningIn(runningNow())
		}
		id, name := r.OpenedBy.Session, r.OpenedBy.Name
		if r.Origin == OriginCloud { // it runs nowhere here: its parent has its PRs
			c, _ := sessions.CloudByID(id)
			id, name = c.ParentID, c.Parent
		}
		r.OpenerRunning = live(id, name)
	}
}

// RunningIn is Running over the running sessions' names by id.
func RunningIn(names map[string]string) Running {
	return func(id, name string) bool {
		if _, ok := names[id]; ok {
			return true
		}
		for _, n := range names {
			if name != "" && n == name {
				return true
			}
		}
		return false
	}
}
