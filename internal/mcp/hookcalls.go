package mcp

// The permission hook's last call for each session, so the TUI can say why
// a waiting session's prompt isn't held: Claude Code never ran the hook for
// it (no call since the wait began), or the hook ran and why it didn't get
// the prompt to ccs. One small file per session in hook-calls/ beside the
// settings, written by the hook itself; nothing else is in it.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// HookCall is one `ccs hook permission` call: when it started, the tool it
// asked about, the wait it found (its session's statusUpdatedAt, epoch ms;
// 0 unknown) and how far it got.
type HookCall struct {
	At      int64  `json:"at"`
	Tool    string `json:"tool"`
	WaitAt  int64  `json:"waitAt,omitempty"`
	Outcome string `json:"outcome"`
}

// A HookCall's Outcome.
const (
	CallStarted   = "started"   // running, not yet held (or stopped before it said more)
	CallNoHolder  = "no_holder" // nothing in ccs listened on its socket
	CallUntrusted = "untrusted" // the socket, its folder or its listener wasn't this user's own
	CallNoAck     = "no_ack"    // ccs didn't acknowledge it in time
	CallHeld      = "held"      // ccs holds it
	CallLetGo     = "let_go"    // ccs let it go to its tab with no decision
	CallDecided   = "decided"   // the hook printed ccs's decision
	CallOver      = "over"      // its wait ended (answered in its tab, or the session went on)
	CallTimedOut  = "timed_out" // hookMaxWait passed
)

// hookCallsDir is where the records live; a var for tests.
var hookCallsDir = func() string { return filepath.Join(filepath.Dir(state.SettingsPath), "hook-calls") }

// hookCallKeep is how long a session's record is kept unwritten.
const hookCallKeep = 3 * 24 * time.Hour

// safeSessionID: a session id is a file name here, so only plain ids.
var safeSessionID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)

// noteHookCall records session's call, replacing the last; best effort,
// since the hook must never fail. A var so tests can see the calls.
var noteHookCall = func(session string, c HookCall) {
	if !safeSessionID.MatchString(session) {
		return
	}
	dir := hookCallsDir()
	if os.MkdirAll(dir, 0o700) != nil {
		return
	}
	b, err := json.Marshal(c)
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, "."+session+"-*")
	if err != nil {
		return
	}
	_, werr := tmp.Write(b)
	if cerr := tmp.Close(); werr != nil || cerr != nil || os.Rename(tmp.Name(), filepath.Join(dir, session+".json")) != nil {
		os.Remove(tmp.Name())
	}
}

// pruneHookCalls drops records unwritten for hookCallKeep, and temp files
// a killed hook left behind.
func pruneHookCalls(now time.Time) {
	dir := hookCallsDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > hookCallKeep {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// LastHookCall is session's last recorded call; false when there is none.
func LastHookCall(session string) (HookCall, bool) {
	if !safeSessionID.MatchString(session) {
		return HookCall{}, false
	}
	b, err := os.ReadFile(filepath.Join(hookCallsDir(), session+".json"))
	if err != nil {
		return HookCall{}, false
	}
	var c HookCall
	if json.Unmarshal(b, &c) != nil || c.At == 0 {
		return HookCall{}, false
	}
	return c, true
}

// ForWait says whether c is the hook's call for the wait that began at
// since: the wait it recorded, else a call started within callWaitWindow
// of it (the session shows waiting about a second after its hook starts).
func (c HookCall) ForWait(since time.Time) bool {
	if since.IsZero() {
		return false
	}
	if c.WaitAt != 0 {
		return c.WaitAt == since.UnixMilli()
	}
	d := since.Sub(time.UnixMilli(c.At))
	return d > -callWaitWindow && d < callWaitWindow
}

// callWaitWindow is how far apart a hook's start and its wait can be.
const callWaitWindow = ownWaitWindow + waitSlack
