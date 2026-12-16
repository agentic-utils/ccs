package mcp

// Hook settings and running sessions.
//
// Claude Code doesn't snapshot hooks at startup: a running session's file
// watcher reloads its settings within seconds of an edit (a new event, a new
// command and a new timeout alike, through a symlinked settings.json whose
// target is replaced by a rename too), so `ccs hook install` needs no
// restart. What a reload can't change is a hook already running: it keeps
// the timeout it started with.
//
// To say so per session rather than trust it, ccs registers a ConfigChange
// hook (`ccs hook config-change`). Claude Code runs it in every running
// session when its settings change, an idle one included, and it records
// the session id and the time in reloadDir. `ccs hook install` then waits
// up to reloadWait for each running session to record the change it just
// made (reloadReport). The edit that adds the ConfigChange hook itself is
// never reported, so that one install can't confirm anything.
//
// Every hook's timeout in the settings is hookTimeout, the most Claude Code
// can wait, and the real limits live here in the binary (each hook's own
// deadline, and hookWatchdog behind them), so a future ccs changes them
// without touching the settings.

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
)

// reloadDir holds one file per session that reloaded its settings, named by
// its session id; its modification time is when. Beside the settings.
var reloadDir = func() string { return filepath.Join(filepath.Dir(state.SettingsPath), "hook-reloads") }

// reloadKeep is how long a session's record is kept.
const reloadKeep = 7 * 24 * time.Hour

// reloadWait is how long `ccs hook install` waits for running sessions to
// say they reloaded the settings; reloadPoll how often it looks.
var (
	reloadWait = 8 * time.Second
	reloadPoll = 250 * time.Millisecond
)

// sessionIDRe is what a session id may be before it names a file.
var sessionIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

type configChangeRequest struct {
	Event     string `json:"hook_event_name"`
	SessionID string `json:"session_id"`
	Source    string `json:"source"`
}

// configChangeHook is `ccs hook config-change`: it records that this
// session reloaded its settings. It prints nothing and never fails, since a
// ConfigChange hook's output or exit code could block the change.
func configChangeHook(stdin io.Reader, now time.Time) {
	raw, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
	if err != nil {
		return
	}
	var req configChangeRequest
	if json.Unmarshal(raw, &req) != nil || req.Event != "ConfigChange" || !sessionIDRe.MatchString(req.SessionID) {
		return
	}
	dir := reloadDir()
	if os.MkdirAll(dir, 0o700) != nil {
		return
	}
	p := filepath.Join(dir, req.SessionID)
	if os.WriteFile(p, []byte(req.Source+"\n"), 0o600) == nil {
		os.Chtimes(p, now, now)
	}
}

// reloadedSince is the session ids that recorded a reload at or after t.
func reloadedSince(t time.Time) map[string]bool {
	out := map[string]bool{}
	ents, _ := os.ReadDir(reloadDir())
	for _, e := range ents {
		if fi, err := e.Info(); err == nil && !fi.ModTime().Before(t) {
			out[e.Name()] = true
		}
	}
	return out
}

// pruneReloads drops records older than reloadKeep.
func pruneReloads(now time.Time) {
	ents, _ := os.ReadDir(reloadDir())
	for _, e := range ents {
		if fi, err := e.Info(); err == nil && now.Sub(fi.ModTime()) > reloadKeep {
			os.Remove(filepath.Join(reloadDir(), e.Name()))
		}
	}
}

// hookEdit is what editHookSettings changed, for reloadReport.
type hookEdit struct {
	Path    string       // the settings file, as given
	Hooks   []hookChange // every one of ourHooks and what happened to it
	Backup  bool         // the old file was kept beside it (backupSuffix)
	Changed []string     // events whose ccs hook was added, updated or removed
	// ConfirmsReload: the settings already ran ccs's ConfigChange hook
	// before this edit, so running sessions can say they reloaded it.
	ConfirmsReload bool
	// OldPermission is the permission hook's timeout before the edit, 0
	// when it wasn't there.
	OldPermission time.Duration
}

// reloadNow, reloadSleep and reloadSessions are stubbed in tests.
var (
	reloadNow      = time.Now
	reloadSleep    = time.Sleep
	reloadSessions = func() map[string]sessions.LiveSession { return hookSessions() }
)

// reloadNote is the last line of an install that needs no restart.
const reloadNote = "no restart needed: running sessions reload it within seconds"

// reloadReport says, after an install changed the settings at changedAt,
// whether any running session needs a restart: none does when each has
// reloaded them, which it waits up to reloadWait to hear. Questions already
// held keep the timeout their hook started with.
func reloadReport(edit hookEdit, changedAt time.Time, out io.Writer, colour bool) {
	defer pruneReloads(changedAt)
	if held, err := HeldPrompts(); err == nil && len(held) > 0 && edit.OldPermission > 0 && edit.OldPermission < HookTimeout && slices.Contains(edit.Changed, "PermissionRequest") {
		fmt.Fprintf(out, "%s still go back to their tab after the old %s\n", plural(len(held), "held question"), shortDuration(edit.OldPermission))
	}
	live := reloadSessions()
	if !edit.ConfirmsReload || len(live) == 0 {
		// The edit that adds the ConfigChange hook can't confirm anything.
		fmt.Fprintln(out, reloadNote)
		return
	}
	deadline := changedAt.Add(reloadWait)
	var missing []string
	for {
		done := reloadedSince(changedAt)
		missing = missing[:0]
		for id, s := range live {
			if !done[id] {
				missing = append(missing, sessionLabel(id, s))
			}
		}
		if len(missing) == 0 || !reloadNow().Before(deadline) {
			break
		}
		reloadSleep(reloadPoll)
	}
	if len(missing) == 0 {
		fmt.Fprintf(out, "no restart needed: %s reloaded it\n", allSessions(len(live)))
		return
	}
	slices.Sort(missing)
	fmt.Fprintf(out, "%d of %s reloaded it; no reply within %s from:\n", len(live)-len(missing), plural(len(live), "running session"), shortDuration(reloadWait))
	for _, m := range missing {
		fmt.Fprintf(out, "  %s %s\n", paint(colour, ansiRed, "✗"), m)
	}
	fmt.Fprintln(out, "restart those if they don't pick up the change")
}

// shortDuration is d without zero units: 31m, 1h30m, 45s.
func shortDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// allSessions is "the running session" or "all n running sessions".
func allSessions(n int) string {
	if n == 1 {
		return "the running session"
	}
	return fmt.Sprintf("all %d running sessions", n)
}

// sessionLabel is a session's name, else its id's first 8 characters.
func sessionLabel(id string, s sessions.LiveSession) string {
	if s.Stat.Name != "" {
		return s.Stat.Name
	}
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// hookWatchdog is the most each `ccs hook <sub>` process may live, behind
// the hook's own deadline: Claude Code's timeout for every hook is
// hookTimeout, about 23 days, so a hook that hung would otherwise hold its
// session that long. Past it the process exits 0 with nothing printed, which
// Claude Code reads as no decision.
var hookWatchdog = map[string]time.Duration{
	"permission":    HookTimeout - 30*time.Second, // hookMaxWait ends it a minute short of Claude Code's limit
	"stop":          30 * time.Second,             // stopHookDeadline
	"stop-failure":  30 * time.Second,             // stopHookDeadline
	"agy-inbox":     8 * time.Second,              // below agyInboxTimeout
	"session-start": 30 * time.Second,             // sessionStartDeadline
	"pre-tool":      30 * time.Second,             // preToolDeadline
	"config-change": 10 * time.Second,
}

// hookExit is os.Exit; stubbed in tests.
var hookExit = os.Exit

// armWatchdog starts sub's watchdog; the returned func stops it.
func armWatchdog(sub string) func() {
	d, ok := hookWatchdog[sub]
	if !ok {
		return func() {}
	}
	t := time.AfterFunc(d, func() {
		state.LogActivity("ccs hook %s: still running after %s, exiting with no decision", sub, d)
		hookExit(0)
	})
	return func() { t.Stop() }
}
