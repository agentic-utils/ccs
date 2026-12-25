package mcp

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"syscall"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
)

// The daily scorecard: once a day, on ccs watch's first session tick at or
// after --scorecard-at (09:00 local by default), each running orchestrator
// that orchestrator_report scores (orgTree: the one in orchestrator.json and
// every session with others under it in launch-parents.json) is sent its
// own scorecard, as ccs orchestrator-report prints it, with the day's trend
// arrows, the day's file saved as RunReport saves it. A reminder an
// orchestrator schedules for itself stops for good the first time it misses
// re-arming; this one can't. The notice goes over the session's socket in
// ccs watch's automatic-notice envelope, with no reply address and never
// typed. Codex and agy orchestrators can't take it and are skipped, as is
// one not running. What was sent is kept in scorecards.json beside the
// settings, under a flock, so a restart or a second watcher never sends it
// twice in a day; a failed send is tried again after scorecardRetry. The
// report reads transcripts, so it is built only for the orchestrators due
// one, never on a tick with none due.

const (
	scorecardSender = "ccs watch"
	ScorecardNote   = "[Automatic notice from ccs watch: your daily orchestrator scorecard. Not typed by the user and not from another Claude session: there is no one to reply to.]\n\n"
	// scorecardPeriod is the period each daily scorecard covers.
	scorecardPeriod = 24 * time.Hour
	// scorecardRetry is how soon a send that failed is tried again: each try
	// builds the report, which reads transcripts.
	scorecardRetry = 15 * time.Minute
	// scorecardKeep: a record of an orchestrator not sent one for this long is dropped.
	scorecardKeep = 30 * 24 * time.Hour
)

// scorecardsPath keeps which day each orchestrator was last sent its scorecard.
var scorecardsPath = func() string {
	return filepath.Join(filepath.Dir(state.SettingsPath), "scorecards.json")
}

func scorecardsLockPath() string { return scorecardsPath() + ".lock" }

// scorecardRec is one orchestrator's last daily scorecard: the local day it
// was sent (Day, "2006-01-02"), when, to which session, and when a send last
// failed.
type scorecardRec struct {
	Day       string    `json:"day,omitempty"`
	At        time.Time `json:"at,omitzero"`
	SessionID string    `json:"session_id,omitempty"`
	Failed    time.Time `json:"failed,omitzero"`
}

// ScorecardEvent is a scorecard_sent or scorecard_failed line in pr-events.jsonl.
type ScorecardEvent struct {
	At        string `json:"at"`
	Event     string `json:"event"`   // scorecard_sent, scorecard_failed
	Session   string `json:"session"` // the orchestrator's name
	SessionID string `json:"session_id"`
	Day       string `json:"day"`
	Error     string `json:"error,omitempty"`
}

// sendScorecard delivers the notice to the Claude Code session id running
// as pid; stubbed in tests.
var sendScorecard = func(pid int, id, text string) error {
	f, err := sessions.ReadSessionFile(pid)
	if err != nil {
		return fmt.Errorf("session file: %w", err)
	}
	if f.SessionID != id {
		return fmt.Errorf("pid %d is now another session", pid)
	}
	if f.Socket == "" {
		return errors.New("it has no message socket")
	}
	_, err = sessions.SendEnvelope(f.Socket, sessions.PeerToken(pid, f.Socket), scorecardSender, ScorecardNote, text, false)
	return err
}

// scorecardText is the notice: one line saying what it is and what to do
// with it, then the scorecard.
func scorecardText(sc Scorecard) string {
	return "Your daily scorecard (the last 24 hours, as orchestrator_report gives it). Name your worst line and the one change you'll make today.\n\n```\n" + formatScorecard(sc) + "```\n"
}

// scorecardDue says whether the day's scorecard time has come: now is at or
// after at past local midnight. day is the local day.
func scorecardDue(now time.Time, at time.Duration) (day string, due bool) {
	l := now.Local()
	midnight := time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, l.Location())
	return l.Format("2006-01-02"), !l.Before(midnight.Add(at))
}

// liveOrchestrator is the running Claude Code session for an orchestrator:
// the one with its recorded id, else the only one with its name (a /clear
// keeps the name and changes the id), unless that only took over the name
// of one renamed since (sessions.StillIs). ok is false when none runs, or when
// it is Codex or agy, which can't take a socket notice.
func liveOrchestrator(node *sessions.OrgNode, live map[string]sessions.LiveSession) (id string, ls sessions.LiveSession, ok bool) {
	if l, found := live[node.ID]; node.ID != "" && found {
		id, ls = node.ID, l
	} else {
		names := sessions.LiveNames(live)
		n := 0
		for sid, l := range live {
			if l.Stat.Name == node.Name && sessions.StillIs(names, sessions.ListActor{Name: node.Name, ID: sid}, sessions.ListActor{Name: node.Name, ID: node.ID}) {
				id, ls = sid, l
				n++
			}
		}
		if n != 1 {
			return "", ls, false
		}
	}
	if ls.Codex || ls.Agy || ls.PID <= 0 {
		return "", ls, false
	}
	return id, ls, true
}

// renameScorecards moves each record to the name its session runs under now,
// so one sent a scorecard and then renamed isn't sent another that day.
// Where two meet, the running session's own stands, then the later.
func renameScorecards(recs map[string]scorecardRec, names map[string]string) (out map[string]scorecardRec, changed bool) {
	out = map[string]scorecardRec{}
	for _, name := range slices.Sorted(maps.Keys(recs)) {
		r := recs[name]
		now := names[r.SessionID]
		to := cmp.Or(now, name)
		changed = changed || to != name
		if was, ok := out[to]; ok {
			wasLive := names[was.SessionID] != ""
			if wasLive && now == "" || wasLive == (now != "") && !r.At.After(was.At) {
				continue
			}
		}
		out[to] = r
	}
	return out, changed
}

// dailyScorecards sends each running orchestrator not yet sent one today its
// scorecard, once now is past at, and returns the events. live is called
// only when some orchestrator is due, since it scans the sessions.
func dailyScorecards(now time.Time, at time.Duration, live func() map[string]sessions.LiveSession) ([]any, error) {
	day, isDue := scorecardDue(now, at)
	if !isDue {
		return nil, nil
	}
	if err := os.MkdirAll(filepath.Dir(scorecardsPath()), 0o700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(scorecardsLockPath(), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, nil // another watcher is sending them now
	}
	recs := map[string]scorecardRec{}
	if err := state.ReadRecord(scorecardsPath(), &recs); state.Unreadable(err) {
		return nil, err // not knowing who has today's, send none twice
	}
	if recs == nil {
		recs = map[string]scorecardRec{}
	}
	changed := false
	for name, r := range recs {
		if now.Sub(r.At) > scorecardKeep && now.Sub(r.Failed) > scorecardKeep {
			delete(recs, name)
			changed = true
		}
	}
	// due is the orchestrators sent none today nor failed just now, by name
	// or by session id (one renamed since).
	due := func(names map[string]string) (nodes map[string]*sessions.OrgNode, pending []string) {
		held := func(r scorecardRec) bool { return r.Day == day || now.Sub(r.Failed) < scorecardRetry }
		nodes, _, _ = orgTree(names)
		for name, node := range nodes {
			if !node.Orchestrator || held(recs[name]) {
				continue // a worker with sessions under it gets no scorecard (orgTree)
			}
			sent := false
			for _, r := range recs {
				sent = sent || node.ID != "" && r.SessionID == node.ID && held(r)
			}
			if !sent {
				pending = append(pending, name)
			}
		}
		return nodes, pending
	}
	_, pending := due(nil)
	type target struct {
		id  string
		pid int
	}
	targets := map[string]target{}
	var names []string
	if len(pending) > 0 {
		// Again by the names they have now, which only a scan can say.
		l := live()
		current := sessions.LiveNames(l)
		renamed := false
		recs, renamed = renameScorecards(recs, current)
		changed = changed || renamed
		var nodes map[string]*sessions.OrgNode
		nodes, pending = due(current)
		for _, name := range pending {
			if id, ls, ok := liveOrchestrator(nodes[name], l); ok {
				targets[name] = target{id, ls.PID}
				names = append(names, name)
			}
		}
	}
	if len(names) == 0 {
		if changed {
			return nil, state.SaveRecord(scorecardsPath(), recs)
		}
		return nil, nil
	}
	sort.Strings(names)
	cards, err := BuildReport(ReportOpts{From: now.Add(-scorecardPeriod), To: now, Names: names, Now: now})
	if err != nil {
		return nil, err
	}
	cards = withPrevious(cards, true)
	stamp := now.UTC().Format(time.RFC3339)
	var events []any
	for _, sc := range cards {
		if !slices.Contains(names, sc.Orchestrator) {
			continue
		}
		t := targets[sc.Orchestrator]
		r := recs[sc.Orchestrator]
		e := ScorecardEvent{At: stamp, Event: "scorecard_sent", Session: sc.Orchestrator, SessionID: t.id, Day: day}
		if err := sendScorecard(t.pid, t.id, scorecardText(sc)); err != nil {
			e.Event, e.Error = "scorecard_failed", err.Error()
			r.Failed, r.SessionID = now, t.id
			state.LogActivity("daily scorecard %s: %v", sc.Orchestrator, err)
		} else {
			r = scorecardRec{Day: day, At: now, SessionID: t.id}
			state.LogActivity("daily scorecard %s: sent", sc.Orchestrator)
		}
		recs[sc.Orchestrator] = r
		events = append(events, e)
	}
	if err := state.SaveRecord(scorecardsPath(), recs); err != nil {
		return events, err
	}
	return events, nil
}
