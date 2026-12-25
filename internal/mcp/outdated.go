package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Auto-restart onto the installed Claude Code (^T K in the list, off by
// default): a session running an older one is restarted once it has sat
// idle for OutdatedIdle with nothing running in it, one at a time,
// OutdatedGap apart. It is resumed with no message, so it takes no turn,
// and triage, the session events and the reaper go on counting its idleness
// from before the restart (carriedIdle).
//
// The list does this and not ccs watch, whose launchd agent has no terminal
// to open a tab in. Anything ccs can't be sure of holds a restart. One that
// fails after the stop ends them all until the setting is turned on again
// or a newer Claude Code is installed, so a broken install can't go through
// every session, nor one that comes back on its old version loop.

const (
	OutdatedIdle = time.Hour
	OutdatedGap  = 2 * time.Minute
	// outdatedGrace is how long after its process started, or ccs watch
	// first saw it, a session is left alone.
	outdatedGrace = 30 * time.Minute
	// outdatedLater is how long a session that turned out not to be
	// restartable at the last moment is left before it's looked at again.
	outdatedLater = 10 * time.Minute
	// carriedWithin is how soon after a restart was recorded the resumed
	// process must have started for the record to be about it.
	carriedWithin = 5 * time.Minute
	carriedKeep   = 90 * 24 * time.Hour
)

// Stubbed in tests.
var (
	outdatedInstalled = func() (string, error) { return sessions.InstalledClaude() }
	outdatedFile      = sessions.ReadSessionFile
	outdatedPrompt    = sessions.PromptBlock
	outdatedAsks      = sessions.ResumeWouldAsk
	outdatedRestart   = sessions.RestartSession
	outdatedParse     = func(path string) (*transcript.Conversation, error) {
		return transcript.ParseConversationFile(path, time.Time{}, 0)
	}
	outdatedWait = 10 * time.Second // for the resumed session to register
	outdatedPoll = 250 * time.Millisecond
)

// OutdatedGuard is what the list knows that no file says: whether the
// setting is on, and the sessions in use there (selected, or with unsent
// text). The restart reads it again just before the stop.
type OutdatedGuard struct {
	mu    sync.Mutex
	on    bool
	inUse map[string]string // session id to why
	later map[string]time.Time
	held  map[string]string // the reason last logged for each
	run   sync.Mutex        // one look at a time
	busy  string            // the session being restarted
}

// Set says what's in use now.
func (g *OutdatedGuard) Set(on bool, inUse map[string]string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.on, g.inUse = on, inUse
}

func (g *OutdatedGuard) block(id string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.on {
		return "automatic restarts are off"
	}
	return g.inUse[id]
}

// Busy is the session being restarted now, "" none.
func (g *OutdatedGuard) Busy() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.busy
}

func (g *OutdatedGuard) setBusy(name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.busy = name
}

// Finish starts no more restarts and waits for one under way, so ccs never
// exits between a session's stop and its resume.
func (g *OutdatedGuard) Finish() {
	g.Set(false, nil)
	g.run.Lock()
	g.run.Unlock()
}

// noteHeld logs why id is held, once per reason.
func (g *OutdatedGuard) noteHeld(id, name, why string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.held == nil {
		g.held = map[string]string{}
	}
	if g.held[id] != why {
		g.held[id] = why
		state.LogActivity("auto-restart: %s waits: %s", name, why)
	}
}

// carriedRestart is one automatic restart: what the session's idleness and
// process start were before it.
type carriedRestart struct {
	At        time.Time `json:"at"`
	IdleSince time.Time `json:"idle_since"`
	Start     time.Time `json:"start,omitzero"`
}

// outdatedFailure is the failure that ended the automatic restarts, with
// the Claude Code version it was restarting onto.
type outdatedFailure struct {
	Name    string `json:"name"`
	Text    string `json:"text"`
	Version string `json:"version"`
}

// outdatedState is outdated.json beside the settings, changed only by the
// ccs holding outdated.lock.
type outdatedState struct {
	Last     time.Time                 `json:"last,omitzero"`
	Failed   *outdatedFailure          `json:"failed,omitempty"`
	Pending  *outdatedPending          `json:"pending,omitempty"`
	Restarts map[string]carriedRestart `json:"restarts,omitempty"`
}

// outdatedPending is a session stopped and not yet seen back: left behind
// only by a ccs that died in between.
type outdatedPending struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Cwd     string `json:"cwd"`
	Version string `json:"version"`
}

func outdatedPath() string {
	return filepath.Join(filepath.Dir(state.SettingsPath), "outdated.json")
}

func loadOutdated() outdatedState {
	var st outdatedState
	if data, err := os.ReadFile(outdatedPath()); err == nil {
		json.Unmarshal(data, &st)
	}
	if st.Restarts == nil {
		st.Restarts = map[string]carriedRestart{}
	}
	return st
}

func (st outdatedState) save() error {
	for id, r := range st.Restarts {
		if time.Since(r.At) > carriedKeep {
			delete(st.Restarts, id)
		}
	}
	return github.WriteJSON(outdatedPath(), st)
}

// lockOutdated is the machine-wide turn, nil while another ccs has it.
func lockOutdated() *os.File {
	if os.MkdirAll(filepath.Dir(outdatedPath()), 0o700) != nil {
		return nil
	}
	f, err := os.OpenFile(filepath.Join(filepath.Dir(outdatedPath()), "outdated.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil
	}
	return f
}

// ResetOutdated forgets the failure that ended the automatic restarts: the
// setting was turned on again. While another ccs has the turn it does
// nothing, and says so.
func ResetOutdated() error {
	lock := lockOutdated()
	if lock == nil {
		return errors.New("another ccs is restarting a session")
	}
	defer lock.Close()
	st := loadOutdated()
	if st.Failed == nil {
		return nil
	}
	st.Failed = nil
	return st.save()
}

// carriedIdle is the record of the automatic restart that began the process
// of conv's session started at start, while the session has done nothing
// since: its idleness is still the one from before it.
func carriedIdle(conv transcript.Conversation, start time.Time) (carriedRestart, bool) {
	if start.IsZero() {
		return carriedRestart{}, false
	}
	r, ok := loadOutdated().Restarts[conv.SessionID]
	if !ok || start.Before(r.At.Add(-2*time.Second)) || start.After(r.At.Add(carriedWithin)) {
		return carriedRestart{}, false
	}
	if last, err := time.Parse(time.RFC3339Nano, conv.LastTimestamp); err == nil && !last.Before(start) {
		return carriedRestart{}, false
	}
	return r, true
}

func processStart(l sessions.LiveSession) time.Time {
	start, _ := time.Parse(time.ANSIC, strings.Join(strings.Fields(l.Start), " "))
	return start
}

// OutdatedResult is what one look did.
type OutdatedResult struct {
	Name, From, To string // the session restarted, and its versions
	Failed         string // a failure to report now
	Stopped        string // the session whose failure keeps the restarts off
}

// RestartOutdated restarts the longest idle session that runs an older
// Claude Code than the installed one and may be restarted now, if any.
// convs are the running sessions' conversations as the list has them; the
// chosen one's is read again just before the stop.
func RestartOutdated(g *OutdatedGuard, convs map[string]transcript.Conversation) OutdatedResult {
	g.run.Lock()
	defer g.run.Unlock()
	if g.block("") != "" {
		return OutdatedResult{}
	}
	lock := lockOutdated()
	if lock == nil {
		return OutdatedResult{}
	}
	defer lock.Close()
	st, live, now := loadOutdated(), liveSessions(), time.Now()
	if p := st.Pending; p != nil {
		st.Pending = nil
		if _, back := live[p.ID]; !back {
			return failOutdated(st, p.Name, p.Version, fmt.Sprintf("ccs ended while it was restarting %s, which isn't running. Bring it back with: ccs launch --name %s --resume %s --cwd %s", p.Name, p.Name, p.ID, proc.ShellQuote(p.Cwd)))
		}
		if err := st.save(); err != nil {
			state.LogActivity("auto-restart: %v", err)
			return OutdatedResult{}
		}
	}
	want, err := outdatedInstalled()
	if err != nil {
		g.noteHeld("", "every session", "the installed Claude Code's version isn't known: "+err.Error())
		return OutdatedResult{}
	}
	if st.Failed != nil {
		if !sessions.OlderVersion(st.Failed.Version, want) {
			return OutdatedResult{Stopped: st.Failed.Name}
		}
		st.Failed = nil
		if err := st.save(); err != nil {
			state.LogActivity("auto-restart: %v", err)
			return OutdatedResult{}
		}
	}
	if now.Sub(st.Last) < OutdatedGap {
		return OutdatedResult{}
	}
	around := newOutdatedContext(live)
	var free []TriageRow
	for id, l := range live {
		conv, ok := convs[id]
		if l.Codex || l.Agy || !ok || l.PID <= 0 {
			continue
		}
		f, err := outdatedFile(l.PID)
		if err != nil || f.SessionID != id || !sessions.OlderVersion(f.Version, want) {
			continue
		}
		r, why := outdatedBlock(conv, l, f, g, around, now)
		if why == "" && now.Before(g.laterAt(id)) {
			continue
		}
		if why == "" {
			why = outdatedPrompt(proc.TTYOf(l.PID))
		}
		if why != "" {
			g.noteHeld(id, cmpOr(r.Name, id), why)
			continue
		}
		free = append(free, r)
	}
	if len(free) == 0 {
		return OutdatedResult{}
	}
	r := slices.MaxFunc(free, func(a, b TriageRow) int { return int(a.IdleSeconds - b.IdleSeconds) })
	return restartOutdated(g, st, r, live[r.Session], convs[r.Session], want)
}

func (g *OutdatedGuard) laterAt(id string) time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.later[id]
}

// outdatedContext is what a restart needs to know about the sessions
// around the one restarted.
type outdatedContext struct {
	teammates map[string]int
	starting  map[string]string // parent name to a session starting under it
	seen      func(id string) (time.Time, bool)
}

func newOutdatedContext(live map[string]sessions.LiveSession) outdatedContext {
	c := outdatedContext{teammates: teammateProcs(), starting: map[string]string{}, seen: watchFirstSeen()}
	parents := sessions.LoadParents().Current(sessions.LiveNames(live)).Parents
	for _, t := range startingTabs() {
		if p := parents[t.Name].Parent; p != "" {
			c.starting[p] = t.Name
		}
	}
	return c
}

// outdatedBlock says why the session mustn't be restarted now, "" when
// nothing but its prompt is left to look at. What outlives a restart (PRs,
// todos, claims, a pin, children, a wait_until mark) holds nothing.
func outdatedBlock(conv transcript.Conversation, l sessions.LiveSession, f sessions.SessionFile, g *OutdatedGuard, c outdatedContext, now time.Time) (TriageRow, string) {
	r := triageOf(conv, l, nil, nil, now, DefaultStallAfter) // no PRs: one ready to merge asks for a go, which can wait
	start := processStart(l)
	first, known := c.seen(r.Session)
	why := ""
	switch {
	case !state.SessionName.MatchString(f.Name):
		why = "it has no name ccs can restart it by"
	case l.Unverified || len(l.Copies) > 0 || start.IsZero():
		why = "which process runs it isn't certain"
	case l.Kind == "background" || proc.TTYOf(l.PID) == "":
		why = "it has no terminal"
	case l.Stat.Status != "idle" || r.Status != "idle":
		why = "it is " + cmpOr(r.Status, "in no known state")
	case r.APIError != "":
		why = "its last turn ended on an API error"
	case r.Bucket == BucketWaitingOnUser:
		why = r.Reason
	case conv.PendingAsk() != "" || conv.AskedLast():
		why = "it asked you something"
	case len(conv.QueuedNow()) > 0:
		why = "it has queued messages"
	case r.Tasks > 0 || r.Subagents > 0 || r.Schedules > 0:
		why = "it has background tasks, subagents or wake-ups"
	case c.teammates[r.Session] > 0:
		why = "it has running teammates"
	case c.starting[f.Name] != "":
		why = c.starting[f.Name] + " is starting under it"
	case now.Sub(start) < outdatedGrace:
		why = "it started under 30 minutes ago"
	case known && !first.IsZero() && now.Sub(first) < outdatedGrace:
		why = "ccs watch first saw it under 30 minutes ago"
	case notIdleLongEnough(r, OutdatedIdle):
		why = "it hasn't been idle for an hour"
	default:
		if why = g.block(r.Session); why == "" {
			why = outdatedAsks(conv, cmpOr(f.Cwd, conv.Cwd))
		}
	}
	return r, why
}

// restartOutdated restarts r, checking everything again right before the stop.
func restartOutdated(g *OutdatedGuard, st outdatedState, r TriageRow, was sessions.LiveSession, conv transcript.Conversation, want string) OutdatedResult {
	old, _ := outdatedFile(was.PID)
	stopped := false
	check := func() error {
		proc.Fresh()
		now, live := time.Now(), liveSessions()
		l, ok := live[r.Session]
		if !ok || l.PID != was.PID || l.Start != was.Start {
			return errors.New("it runs in another process now")
		}
		f, err := outdatedFile(l.PID)
		if err != nil || f.SessionID != r.Session || f.Name != old.Name {
			return errors.New("its session file changed")
		}
		c, err := outdatedParse(conv.FilePath)
		if err != nil || c == nil || c.SessionID != r.Session {
			return errors.New("its transcript can't be read")
		}
		row, why := outdatedBlock(*c, l, f, g, newOutdatedContext(live), now)
		if why == "" {
			why = outdatedPrompt(proc.TTYOf(l.PID))
		}
		if why != "" {
			return errors.New(why)
		}
		since, err := time.Parse(time.RFC3339, row.IdleSince)
		if err != nil {
			return errors.New("how long it has been idle isn't known")
		}
		start := processStart(l)
		if carried, ok := carriedIdle(*c, start); ok {
			start = carried.Start
		}
		st.Restarts[r.Session] = carriedRestart{At: now.UTC(), IdleSince: since, Start: start}
		st.Pending = &outdatedPending{ID: r.Session, Name: f.Name, Cwd: cmpOr(f.Cwd, c.Cwd), Version: want}
		if err := st.save(); err != nil {
			return fmt.Errorf("couldn't record the restart: %w", err)
		}
		// The list last: a session selected, or typed to, while the rest was read.
		if why := g.block(r.Session); why != "" {
			return errors.New(why)
		}
		stopped = true
		return nil
	}
	g.setBusy(old.Name)
	defer g.setBusy("")
	_, err := outdatedRestart(sessions.RestartOpts{Name: old.Name, ID: r.Session, Check: check})
	st.Pending = nil
	if err != nil && !stopped {
		delete(st.Restarts, r.Session)
		if serr := st.save(); serr != nil {
			state.LogActivity("auto-restart: %v", serr)
		}
		g.mu.Lock()
		if g.later == nil {
			g.later = map[string]time.Time{}
		}
		g.later[r.Session] = time.Now().Add(outdatedLater)
		g.mu.Unlock()
		g.noteHeld(r.Session, old.Name, err.Error())
		return OutdatedResult{}
	}
	st.Last = time.Now().UTC()
	if err != nil {
		return failOutdated(st, old.Name, want, err.Error())
	}
	got, up := "", false
	for deadline := time.Now().Add(outdatedWait); ; time.Sleep(outdatedPoll) {
		if l, ok := liveSessions()[r.Session]; ok && l.PID != was.PID {
			up = true
			if f, err := outdatedFile(l.PID); err == nil && f.SessionID == r.Session {
				got = f.Version
			}
		}
		if got != "" || time.Now().After(deadline) {
			break
		}
	}
	switch {
	case !up:
		return failOutdated(st, old.Name, want, old.Name+"'s new tab is open but the session hasn't started: answer what its tab asks")
	case got == "" || sessions.OlderVersion(got, want):
		return failOutdated(st, old.Name, want, fmt.Sprintf("%s came back on Claude Code %s, not %s", old.Name, cmpOr(got, "(version unknown)"), want))
	}
	if err := st.save(); err != nil {
		state.LogActivity("auto-restart: %v", err)
	}
	state.LogActivity("auto-restart: restarted %s, idle %s: Claude Code %s to %s", old.Name, r.Idle, old.Version, got)
	return OutdatedResult{Name: old.Name, From: old.Version, To: got}
}

// failOutdated ends the automatic restarts, saying why.
func failOutdated(st outdatedState, name, version, text string) OutdatedResult {
	st.Failed = &outdatedFailure{Name: name, Text: text, Version: version}
	if err := st.save(); err != nil {
		state.LogActivity("auto-restart: %v", err)
	}
	state.LogActivity("auto-restart: stopped after %s: %s", name, text)
	return OutdatedResult{Failed: text, Stopped: name}
}
