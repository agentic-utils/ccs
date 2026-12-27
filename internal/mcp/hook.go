package mcp

// `ccs hook permission` is a Claude Code PermissionRequest hook: Claude Code
// runs it for each permission prompt and AskUserQuestion menu before it
// shows them, and a decision it prints (allow, with an AskUserQuestion's
// answers in updatedInput, or deny) settles the prompt without it ever
// appearing. It hands the prompt to a running `ccs serve --allow-write` over
// a local socket and prints whatever the page answers; with no ccs serve
// listening, or when ccs serve lets it go, it prints nothing and Claude Code
// shows the prompt in the terminal as usual. A holder that goes away (a
// restart, a crash) hands it back, and the hook dials the next one. The
// answer goes back on the hook's own connection, so it can only ever
// settle the prompt that asked.

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
)

// hookSockPath is where ccs serve listens for hooks: beside the settings,
// in ccs's own folder.
var hookSockPath = func() string { return filepath.Join(filepath.Dir(state.SettingsPath), "serve-hook.sock") }

// hookTimeout is the timeout `ccs hook install` gives every one of its hooks
// in Claude Code's settings (seconds), about 23 days, so the settings never
// change for a new limit: each hook's real limit is its own deadline in this
// binary, with hookWatchdog behind it. The permission hold has no limit of
// its own, so for it this is the only one. Claude Code documents no maximum, but
// it times hooks with a JavaScript timer, which can't wait more than
// 2^31-1 ms (about 24.8 days; longer fires at once), so stay below that.
// Once it passes, Claude Code stops the hook and the question is only in its
// tab: no hook runs for it again, so nothing can hold it afresh.
const hookTimeout = 2_000_000

// HookTimeout is hookTimeout as a duration: how long a question can be held
// at most, Claude Code's limit on the hook.
const HookTimeout = time.Duration(hookTimeout) * time.Second

// hookRequest is the part of Claude Code's hook input ccs uses.
type hookRequest struct {
	SessionID string          `json:"session_id"`
	Cwd       string          `json:"cwd"`
	Event     string          `json:"hook_event_name"`
	ToolName  string          `json:"tool_name"`
	ToolInput json.RawMessage `json:"tool_input"`
	// PermissionSuggestions are the permission updates Claude Code offers
	// for this prompt ("don't ask again"), kept as sent: a chosen one goes
	// back to it unchanged, as updatedPermissions.
	PermissionSuggestions []json.RawMessage `json:"permission_suggestions,omitempty"`
	// Agent is "agy" for agy's ask_question (agyhook.go) and "codex" for
	// Codex's question tools (codexhook.go), held as an AskUserQuestion; ""
	// for Claude Code's prompts.
	Agent string `json:"agent,omitempty"`
}

// hookHello is the hook's first line: its prompt, and a nonce ccs serve
// must echo on every line it sends back.
type hookHello struct {
	Nonce   string      `json:"nonce"`
	Request hookRequest `json:"request"`
	// WaitAt is the session's statusUpdatedAt for this prompt's own wait,
	// as the hook read it from its session file (epoch ms); 0 unknown.
	WaitAt int64 `json:"waitAt,omitempty"`
}

// hookReply is a line from ccs serve: first an acknowledgement (Held),
// then its answer. Behavior is "allow", "deny" or "" (let the prompt show
// in its tab); Answers are an AskUserQuestion's chosen labels by question.
// It never carries tool input: the hook builds what it hands Claude Code
// from its own input, so ccs serve (or anything posing as it) can't change
// a command.
type hookReply struct {
	Nonce    string            `json:"nonce"`
	Held     bool              `json:"held,omitempty"`
	Behavior string            `json:"behavior,omitempty"`
	Answers  map[string]string `json:"answers,omitempty"`
	Message  string            `json:"message,omitempty"`
	Other    []string          `json:"other,omitempty"` // questions answered with free text ("Other…") instead of an option
	Notes    map[string]string `json:"notes,omitempty"` // a note on a question's answer, by question text (Claude Code's annotations)
	// Permission, with allow on a permission prompt: the 1-based index of
	// the permission_suggestions entry to save ("don't ask again"). The
	// hook takes the entry from its own input.
	Permission int `json:"permission,omitempty"`
	// Retry, with no decision: the holder is going away (a quit, a restart,
	// a yield to ccs serve), not settling the prompt; the hook dials again.
	Retry bool `json:"retry,omitempty"`
}

// maxDenyRunes caps a deny's message: who denied it and a note.
const maxDenyRunes = maxOtherRunes + 200

// maxOtherRunes caps a free-text ("Other…") answer.
const maxOtherRunes = 2000

// OtherText cleans a free-text answer or a note: control characters out, trimmed,
// capped at maxOtherRunes; "" when nothing is left. Both ends use it: what
// sends the answer, and the hook, which trusts nothing it's sent.
func OtherText(s string) string {
	s = strings.TrimSpace(strings.Map(func(c rune) rune {
		if c < 0x20 || c == 0x7f || (c >= 0x80 && c < 0xa0) {
			return -1
		}
		return c
	}, s))
	if r := []rune(s); len(r) > maxOtherRunes {
		s = strings.TrimSpace(string(r[:maxOtherRunes]))
	}
	return s
}

// hookAckWait is how long the hook waits for ccs serve to acknowledge its
// prompt before letting it show in its tab.
var hookAckWait = 2 * time.Second

// RunHook is `ccs hook`.
func RunHook(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, hookUsage)
		return 2
	}
	defer armWatchdog(args[0])()
	switch args[0] {
	case "permission":
		permissionHook(stdin, stdout)
		return 0 // never fail the prompt: no output means Claude Code asks as usual
	case "agy-question":
		agyQuestionHook(stdin, stdout)
		return 0 // never fail the call: agy shows the question unless ccs answered it
	case "agy-inbox":
		agyInboxHook(stdin, stdout)
		return 0 // never fail the call or the turn's end: {} means agy carries on as usual
	case "codex-question":
		codexQuestionHook(stdin, stdout)
		return 0 // never fail the call: Codex shows the question unless ccs answered it
	case "stop":
		stopHook(stdin, time.Now())
		return 0 // never fail the turn's end, and print nothing: output could keep it going
	case "stop-failure":
		stopHook(stdin, time.Now()) // StopFailure, Stop's twin for a turn ended by an API error
		return 0                    // Claude Code ignores its output and exit code; print nothing all the same
	case "session-start":
		sessionStartHook(stdin, time.Now())
		return 0 // never fail a session's start, and print nothing: it would become its context
	case "pre-tool":
		preToolHook(stdin, stdout)
		return 0 // never fail or block a tool call: at most a note for the session
	case "config-change":
		configChangeHook(stdin, time.Now())
		return 0 // print nothing and never fail: either could block the settings change
	case "child-notices":
		return runChildNotices(args[1:], stdout, stderr)
	case "status":
		return runHookStatus(stdout, stderr)
	case "install", "uninstall":
		if slices.Contains(args[1:], "--agy") {
			return runAgyHookInstall(args[0] == "install", slices.Contains(args[1:], "--print"), stdout, stderr)
		}
		if slices.Contains(args[1:], "--codex") {
			return runCodexHookInstall(args[0] == "install", slices.Contains(args[1:], "--print"), stdout, stderr)
		}
		path := claudeSettingsPath()
		if slices.Contains(args[1:], "--print") {
			for _, h := range ourHooks {
				b, _ := json.MarshalIndent(hookEntryFor(h, hookCommandFor(h.Sub)), "", "  ")
				fmt.Fprintf(stdout, "add this under hooks.%s in %s:\n%s\n", h.Event, sessions.TildePath(path), b)
			}
			return 0
		}
		changedAt := time.Now()
		install := args[0] == "install"
		edit, err := editHookSettingsReport(path, install)
		if err != nil {
			fmt.Fprintln(stderr, "ccs hook:", err)
			return 1
		}
		colour := colourOut(stdout)
		fmt.Fprint(stdout, formatHookEdit(edit, install, colour))
		if install && len(edit.Changed) > 0 {
			reloadReport(edit, changedAt, stdout, colour)
		}
		return 0
	}
	fmt.Fprintf(stderr, "ccs hook: unknown command %q (try ccs hook --help)\n", args[0])
	return 2
}

const hookUsage = "usage: ccs hook permission | ccs hook agy-question | ccs hook agy-inbox | ccs hook codex-question | ccs hook stop | ccs hook stop-failure | ccs hook session-start | ccs hook pre-tool | ccs hook config-change | ccs hook child-notices on|off [--orchestrator <name>] | ccs hook install [--agy|--codex] [--print] | ccs hook uninstall [--agy|--codex] | ccs hook status"

// runChildNotices is `ccs hook child-notices on|off`: whether an
// orchestrator (the calling session, unless --orchestrator names one) is
// told each time a session under it finishes a turn.
func runChildNotices(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || (args[0] != "on" && args[0] != "off") {
		fmt.Fprintln(stderr, hookUsage)
		return 2
	}
	name := ""
	if len(args) == 3 && args[1] == "--orchestrator" {
		name = args[2]
	} else if len(args) != 1 {
		fmt.Fprintln(stderr, hookUsage)
		return 2
	}
	if name == "" {
		c, ok := sessions.CallingSession()
		if !ok || c.Name == "" {
			fmt.Fprintln(stderr, "ccs hook child-notices: not run from a named session; pass --orchestrator <name>")
			return 1
		}
		name = c.Name
	}
	if err := SetChildNotices(name, args[0] == "on", time.Now()); err != nil {
		fmt.Fprintln(stderr, "ccs hook child-notices:", err)
		return 1
	}
	fmt.Fprintf(stdout, "child-turn notices %s for %s\n", args[0], name)
	return 0
}

// permissionHook hands the prompt on stdin to ccs serve and prints the
// decision it makes of the answer. With no holder while one has just
// handed off (handoffPending), it dials until the next one listens.
// Anything else unexpected (no ccs serve, a
// socket or folder that isn't this user's own, no acknowledgement in
// hookAckWait, a reply for another prompt, an answer that doesn't fit the
// question) prints nothing, so Claude Code asks in the tab as usual. Once
// held, a hand-back or a dropped connection makes it dial again until its
// own wait is over or its session has ended. hookMaxWait, just under Claude
// Code's own limit, only makes it end before Claude Code would stop it.
func permissionHook(stdin io.Reader, stdout io.Writer) {
	raw, err := io.ReadAll(io.LimitReader(stdin, 4<<20))
	if err != nil {
		return
	}
	var req hookRequest
	if json.Unmarshal(raw, &req) != nil || req.Event != "PermissionRequest" || req.SessionID == "" || req.ToolName == "" {
		return
	}
	deadline := hookNow().Add(hookMaxWait)
	own := &ownWait{session: req.SessionID, start: hookNow(), parent: hookParent()}
	// Each step is recorded as the session's last hook call (hookcalls.go),
	// so the TUI can tell a prompt the hook never saw from one it couldn't
	// get to ccs, and say which.
	note := func(outcome string) {
		noteHookCall(req.SessionID, HookCall{At: own.start.UnixMilli(), Tool: req.ToolName, WaitAt: own.at(), Outcome: outcome})
	}
	note(CallStarted)
	pruneHookCalls(own.start)
	own.observe()
	stopWatch := own.watch()
	defer stopWatch()
	reply, held, miss := awaitPromptHolder(own, deadline, func() (*hookReply, bool, string) {
		return hookOnce(req, own.at(), deadline)
	})
	if !held {
		note(miss)
		return // no holder: the terminal asks
	}
	note(CallHeld)
	// Held once: a holder going away (Retry, or the connection dropping
	// with no reply, a crash) hands the prompt to the next one, so dial
	// again until this prompt's own wait is over or the deadline passes.
	for reply == nil {
		if hookNow().After(deadline) {
			note(CallTimedOut)
			return
		}
		hookSleep(hookRedial)
		if own.over() {
			note(CallOver)
			return // answered in its tab, or the session went on
		}
		reply, _, _ = hookOnce(req, own.at(), deadline)
	}
	decision := hookDecision(req, *reply)
	if decision == nil {
		note(CallLetGo)
		return
	}
	note(CallDecided)
	out, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "PermissionRequest", "decision": decision}})
	fmt.Fprintln(stdout, string(out))
}

// hookMaxWait is how long a hook goes on, redials included: a minute short
// of Claude Code's own limit on it, so it ends by itself first. hookNow and
// hookSleep are the clock; stubbed in tests.
var (
	hookMaxWait = HookTimeout - time.Minute
	hookNow     = time.Now
	hookSleep   = time.Sleep
)

// hookRedial is how long a hook waits between dials once its holder has gone.
var hookRedial = time.Second

// awaitPromptHolder waits through the gap between listeners. The next
// listener clears the marker once its socket is ready. If a lookup that
// missed the socket straddled that change, check once more immediately.
func awaitPromptHolder(own *ownWait, deadline time.Time, dial func() (*hookReply, bool, string)) (*hookReply, bool, string) {
	pending := handoffPending()
	for {
		reply, held, miss := dial()
		if held || !hookNow().Before(deadline) {
			return reply, held, miss
		}
		next := handoffPending()
		if !next && (!pending || miss != CallNoHolder) {
			return reply, held, miss
		}
		if next {
			hookSleep(hookRedial)
		}
		if own.known() && own.over() {
			return nil, false, CallOver
		}
		if !hookNow().Before(deadline) {
			return nil, false, miss
		}
		pending = next
	}
}

// hookOnce hands req to the holder once, with every check made afresh: the
// socket and its folder this user's own, the listener this user (peerUID),
// a new nonce, and an acknowledgement. held is false when it never got as
// far as the acknowledgement. The reply is nil when there is no final one:
// not held, a Retry, or the connection closing before a reply.
func hookOnce(req hookRequest, waitAt int64, deadline time.Time) (reply *hookReply, held bool, miss string) {
	path := hookSockPath()
	if err := trustedSocket(path); err != nil {
		if os.IsNotExist(err) {
			return nil, false, CallNoHolder
		}
		return nil, false, CallUntrusted
	}
	conn, err := net.DialTimeout("unix", path, 500*time.Millisecond)
	if err != nil {
		return nil, false, CallNoHolder // no ccs serve or TUI answering prompts
	}
	defer conn.Close()
	// The kernel says who is listening, whatever the socket file looked
	// like a moment ago: anything but this user isn't ccs.
	if uid, err := hookPeerUID(conn); err != nil || uid != uint32(os.Getuid()) {
		return nil, false, CallUntrusted
	}
	nonce := newPromptID() + newPromptID()
	line, _ := json.Marshal(hookHello{Nonce: nonce, Request: req, WaitAt: waitAt})
	conn.SetDeadline(time.Now().Add(hookAckWait))
	if _, err := conn.Write(append(line, '\n')); err != nil {
		return nil, false, CallNoAck
	}
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	var ack hookReply
	if !sc.Scan() || json.Unmarshal(sc.Bytes(), &ack) != nil || !ack.Held || ack.Nonce != nonce {
		return nil, false, CallNoAck
	}
	conn.SetDeadline(deadline.Add(time.Minute))
	if !sc.Scan() {
		return nil, true, "" // the holder went with no reply (a crash): dial again
	}
	var r hookReply
	if json.Unmarshal(sc.Bytes(), &r) != nil || r.Nonce != nonce {
		return &hookReply{}, true, "" // not this prompt's: no decision, the tab asks
	}
	if r.Retry {
		return nil, true, ""
	}
	return &r, true, ""
}

// hookPeerUID is peerUID; stubbed in tests.
var hookPeerUID = peerUID

// hookParent is the hook's parent process, its claude: a different one later
// (launchd, once claude has gone) means the session ended. Stubbed in tests.
var hookParent = os.Getppid

// hookSessionFile is the hook's own session file: its parent is claude.
// Stubbed in tests.
var hookSessionFile = func() (sessions.SessionFile, error) { return sessions.ReadSessionFile(os.Getppid()) }

// ownWaitWindow is how soon after the hook starts its session must show a
// wait for that wait to count as the hook's own (the status is written
// within about a second of the hook starting).
const ownWaitWindow = 5 * time.Second

// ownWait is the hook's own wait: the statusUpdatedAt its session shows
// waiting on this prompt, read from the session file at the start and
// once a second for ownWaitWindow after it.
type ownWait struct {
	session string
	start   time.Time
	parent  int // the hook's claude process at its start
	mu      sync.Mutex
	stamp   int64
}

func (w *ownWait) at() int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.stamp
}

// observe adopts the session's wait as this prompt's, if it's shown in time.
func (w *ownWait) observe() {
	if w.at() != 0 || hookNow().Sub(w.start) > ownWaitWindow {
		return
	}
	f, err := hookSessionFile()
	if err != nil || f.SessionID != w.session || f.Status != "waiting" || f.StatusUpdatedAt < w.start.Add(-waitSlack).UnixMilli() {
		return
	}
	w.mu.Lock()
	if w.stamp == 0 {
		w.stamp = f.StatusUpdatedAt
	}
	w.mu.Unlock()
}

// watch observes once a second until the wait is known or the window ends.
func (w *ownWait) watch() func() {
	stop := make(chan struct{})
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for w.at() == 0 && hookNow().Sub(w.start) <= ownWaitWindow {
			select {
			case <-stop:
				return
			case <-t.C:
				w.observe()
			}
		}
	}()
	return func() { close(stop) }
}

// known: the wait is this prompt's, or the window to see it has passed, so
// over can be trusted (just after the hook starts its session may not
// show waiting yet).
func (w *ownWait) known() bool {
	return w.at() != 0 || hookNow().Sub(w.start) > ownWaitWindow
}

// over says the session's no longer waiting on this prompt: its claude has
// gone (the hook's parent changed), another session in the file, a status
// other than waiting, or a different wait. An unreadable file says nothing,
// so the hook keeps trying.
func (w *ownWait) over() bool {
	if w.parent != 0 && hookParent() != w.parent {
		return true // the session ended: nothing is left to answer
	}
	f, err := hookSessionFile()
	if err != nil {
		return false
	}
	at := w.at()
	return f.SessionID != w.session || f.Status != "waiting" || (at != 0 && f.StatusUpdatedAt != at)
}

// hookDecision is what the hook prints for ccs serve's reply, built from the
// hook's own input: deny; allow with no input change for a permission
// prompt; allow for an AskUserQuestion only with an answer to each of its
// questions, each answer one of that question's options (several, joined
// by ", ", for a multi-select), put into the hook's own copy of the input.
// Anything else is nil: the prompt shows in its tab.
func hookDecision(req hookRequest, r hookReply) map[string]any {
	switch r.Behavior {
	case "deny":
		msg := strings.Map(func(c rune) rune {
			if c < 0x20 || c == 0x7f {
				return ' '
			}
			return c
		}, r.Message)
		if r := []rune(msg); len(r) > maxDenyRunes {
			msg = string(r[:maxDenyRunes])
		}
		return map[string]any{"behavior": "deny", "message": msg}
	case "allow":
		if req.ToolName != "AskUserQuestion" {
			if len(r.Answers) > 0 {
				return nil
			}
			if r.Permission == 0 {
				return map[string]any{"behavior": "allow"}
			}
			raw, _, ok := suggestionFor(req, r.Permission)
			if !ok { // not one ccs offers: the tab asks
				return nil
			}
			return map[string]any{"behavior": "allow", "updatedPermissions": []json.RawMessage{raw}}
		}
		if r.Permission != 0 {
			return nil
		}
		var input map[string]any
		var in askInput
		if json.Unmarshal(req.ToolInput, &input) != nil || json.Unmarshal(req.ToolInput, &in) != nil || len(in.Questions) == 0 || len(r.Answers) != len(in.Questions) {
			return nil
		}
		answers := map[string]any{}
		for _, q := range in.Questions {
			got, ok := r.Answers[q.Question]
			if !ok || got == "" {
				return nil
			}
			if slices.Contains(r.Other, q.Question) {
				// Free text ("Other…"), only for a question flagged as such,
				// cleaned here whatever the sender did.
				if got = OtherText(got); got == "" {
					return nil
				}
				answers[q.Question] = got
				continue
			}
			labels := map[string]bool{}
			for _, o := range q.Options {
				labels[o.Label] = true
			}
			picks := []string{got}
			if q.MultiSelect && !labels[got] {
				picks = strings.Split(got, ", ")
			}
			for _, p := range picks {
				if !labels[p] {
					return nil
				}
			}
			answers[q.Question] = got
		}
		input["answers"] = answers
		// Notes become Claude Code's annotations ({question: {notes}}, as
		// its AskUserQuestion schema has them), only for its own questions,
		// cleaned here whatever the sender did.
		annotations := map[string]any{}
		for _, q := range in.Questions {
			if note := OtherText(r.Notes[q.Question]); note != "" {
				annotations[q.Question] = map[string]any{"notes": note}
			}
		}
		if len(annotations) > 0 {
			input["annotations"] = annotations
		}
		return map[string]any{"behavior": "allow", "updatedInput": input}
	}
	return nil
}

// claudeSettingsPath is Claude Code's user settings file.
var claudeSettingsPath = func() string {
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".claude")
	}
	return filepath.Join(dir, "settings.json")
}

// ourHook is one hook `ccs hook install` manages: the Claude Code event,
// the `ccs hook` subcommand it runs, its timeout and whether it takes a
// matcher (tool events do; Stop doesn't).
type ourHook struct {
	Event, Sub string
	Timeout    int
	Matcher    string // the tool names it runs for, for tool events; "" for others
}

// ourHooks: the permission prompt hand-off to ccs serve, the child-turn
// notice to a session's orchestrator (Stop, and StopFailure, which Claude
// Code runs instead of Stop when a turn ends on an API error), and
// recording a new session's parent when it starts, warning a session about
// to act on a PR or Slack thread another session owns, and noting that a
// session reloaded its settings (reload.go).
var ourHooks = []ourHook{
	{Event: "PermissionRequest", Sub: "permission", Timeout: hookTimeout, Matcher: "*"},
	{Event: "Stop", Sub: "stop", Timeout: hookTimeout},
	{Event: "StopFailure", Sub: "stop-failure", Timeout: hookTimeout},
	{Event: "SessionStart", Sub: "session-start", Timeout: hookTimeout},
	{Event: "PreToolUse", Sub: "pre-tool", Timeout: hookTimeout, Matcher: preToolMatcher},
	{Event: "ConfigChange", Sub: "config-change", Timeout: hookTimeout},
}

// hookCommand is the command the settings run for the permission hook.
func hookCommand() string { return hookCommandFor("permission") }

// hookCommandFor is the command the settings run: this ccs by its full path
// (Claude Code runs hooks without the user's shell functions).
func hookCommandFor(sub string) string {
	bin, err := exec.LookPath("ccs")
	if err != nil {
		if bin, err = os.Executable(); err != nil {
			bin = "ccs"
		}
	}
	return shellWord(bin) + " hook " + sub
}

func shellWord(s string) string {
	if !strings.ContainsAny(s, " '\"$`\\") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func hookEntry(command string) map[string]any { return hookEntryFor(ourHooks[0], command) }

func hookEntryFor(h ourHook, command string) map[string]any {
	e := map[string]any{"hooks": []any{map[string]any{"type": "command", "command": command, "timeout": h.Timeout}}}
	if h.Matcher != "" {
		e["matcher"] = h.Matcher
	}
	return e
}

// isOurCommand: a hook command that is ccs's own `<path>/ccs hook permission`.
func isOurCommand(c string) bool { return isOurCommandFor(c, "permission") }

// isOurCommandFor: a hook command that is ccs's own `<path>/ccs hook <sub>`.
// Install and uninstall both go by it: exactly what install writes
// (hookCommandFor, whatever this binary is called), or any ccs's.
func isOurCommandFor(c, sub string) bool {
	if c == hookCommandFor(sub) {
		return true
	}
	bin, ok := strings.CutSuffix(c, " hook "+sub)
	bin = strings.Trim(bin, "'")
	return ok && (bin == "ccs" || strings.HasSuffix(bin, "/ccs"))
}

// isOurHook: a PermissionRequest group with ccs's hook in it.
func isOurHook(entry any) bool { return isOurHookFor(entry, "permission") }

func isOurHookFor(entry any, sub string) bool {
	m, _ := entry.(map[string]any)
	hs, _ := m["hooks"].([]any)
	for _, h := range hs {
		if hm, ok := h.(map[string]any); ok {
			if c, _ := hm["command"].(string); isOurCommandFor(c, sub) {
				return true
			}
		}
	}
	return false
}

// isCurrentHookFor: an entry holding ccs's hook for h with h's timeout, as
// this ccs installs it. One with another timeout (an older ccs's, such as the
// permission hook's 31 minutes) is out of date: `ccs hook install` replaces it.
func isCurrentHookFor(entry any, h ourHook) bool {
	m, _ := entry.(map[string]any)
	hs, _ := m["hooks"].([]any)
	for _, x := range hs {
		if hm, ok := x.(map[string]any); ok {
			c, _ := hm["command"].(string)
			t, _ := hm["timeout"].(float64)
			if isOurCommandFor(c, h.Sub) && int(t) == h.Timeout {
				return true
			}
		}
	}
	return false
}

// ourTimeout is the timeout of ccs's hook for sub among entries, 0 when
// it isn't there or has none.
func ourTimeout(entries []any, sub string) time.Duration {
	for _, e := range entries {
		m, _ := e.(map[string]any)
		hs, _ := m["hooks"].([]any)
		for _, x := range hs {
			if hm, ok := x.(map[string]any); ok {
				c, _ := hm["command"].(string)
				if t, _ := hm["timeout"].(float64); isOurCommandFor(c, sub) && t > 0 {
					return time.Duration(t) * time.Second
				}
			}
		}
	}
	return 0
}

// withoutOurs drops ccs's permission hook from each group.
func withoutOurs(entries []any) []any { return withoutOursFor(entries, "permission") }

// withoutOursFor drops ccs's hook from each group, keeping every other hook,
// and a group only when nothing is left in it.
func withoutOursFor(entries []any, sub string) []any {
	var out []any
	for _, e := range entries {
		m, ok := e.(map[string]any)
		hs, _ := m["hooks"].([]any)
		if !ok || !isOurHookFor(e, sub) {
			out = append(out, e)
			continue
		}
		var kept []any
		for _, h := range hs {
			if hm, ok := h.(map[string]any); ok {
				if c, _ := hm["command"].(string); isOurCommandFor(c, sub) {
					continue
				}
			}
			kept = append(kept, h)
		}
		if len(kept) > 0 {
			m["hooks"] = kept
			out = append(out, m)
		}
	}
	return out
}

// editHookSettings adds (or removes) ccs's hooks (ourHooks) in Claude
// Code's settings, keeping everything else as it was and a copy of the old
// file beside it, and says what it did as `ccs hook install` prints it,
// without colour.
func editHookSettings(path string, install bool) (string, error) {
	edit, err := editHookSettingsReport(path, install)
	if err != nil {
		return "", err
	}
	return formatHookEdit(edit, install, false), nil
}

// editHookSettingsReport is editHookSettings, saying what it changed.
func editHookSettingsReport(path string, install bool) (hookEdit, error) {
	edit := hookEdit{Path: path}
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return edit, err
	}
	settings := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &settings); err != nil {
			return edit, fmt.Errorf("%s isn't valid JSON, so it was left alone: %v", path, err)
		}
	}
	hooks, _ := settings["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}
	if cc, _ := hooks["ConfigChange"].([]any); slices.ContainsFunc(cc, func(e any) bool { return isOurHookFor(e, "config-change") }) {
		edit.ConfirmsReload = true
	}
	if pr, _ := hooks["PermissionRequest"].([]any); pr != nil {
		edit.OldPermission = ourTimeout(pr, "permission")
	}
	var changed []string
	for _, h := range ourHooks {
		entries, _ := hooks[h.Event].([]any)
		ours := slices.ContainsFunc(entries, func(e any) bool { return isOurHookFor(e, h.Sub) })
		had := ours
		if install { // an older ccs's hook with another timeout is replaced
			had = slices.ContainsFunc(entries, func(e any) bool { return isCurrentHookFor(e, h) })
		}
		if had == install {
			c := hookUpToDate
			if !install {
				c = hookNotThere
			}
			edit.Hooks = append(edit.Hooks, hookChange{Event: h.Event, Change: c})
			continue
		}
		changed = append(changed, h.Event)
		c := hookRemoved
		if install && ours {
			c = hookUpdated
		} else if install {
			c = hookAdded
		}
		edit.Hooks = append(edit.Hooks, hookChange{Event: h.Event, Change: c})
		kept := withoutOursFor(entries, h.Sub)
		if install {
			kept = append(kept, hookEntryFor(h, hookCommandFor(h.Sub)))
		}
		if len(kept) == 0 {
			delete(hooks, h.Event)
		} else {
			hooks[h.Event] = kept
		}
	}
	edit.Changed = changed
	if len(changed) == 0 {
		if !install {
			if _, err := os.Stat(path + backupSuffix); err == nil {
				os.WriteFile(path+removedSuffix, nil, 0o600)
			}
		}
		return edit, nil
	}
	if len(hooks) == 0 {
		delete(settings, "hooks")
	} else {
		settings["hooks"] = hooks
	}
	out, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return edit, err
	}
	if len(raw) > 0 {
		if err := os.WriteFile(path+backupSuffix, raw, 0o600); err != nil {
			return edit, err
		}
		edit.Backup = true
	}
	if err := writeThrough(path, append(out, '\n')); err != nil {
		return edit, err
	}
	if install {
		os.Remove(path + removedSuffix)
	} else {
		os.WriteFile(path+removedSuffix, nil, 0o600)
	}
	return edit, nil
}

// The files `ccs hook install` and `uninstall` leave beside Claude Code's
// settings (beside the path as given, a symlink included, never in the
// folder the link points into): backupSuffix the settings as they were
// before the last edit, removedSuffix a mark that the last edit was an
// uninstall, so HooksOutOfDate can tell hooks removed on purpose from hooks
// lost when something replaced the file.
const (
	backupSuffix  = ".before-ccs-hook"
	removedSuffix = ".ccs-hooks-removed"
)

// writeThrough replaces the file at path with data atomically. When path is
// a symlink (settings kept in a dotfiles repo), the link stays and its
// target is replaced: the temp file goes beside the target, so the rename
// stays on one file system, and keeps the target's mode. A path that
// doesn't exist yet is created 0600, its folder too.
func writeThrough(path string, data []byte) error {
	target, mode := path, os.FileMode(0o600)
	if real, err := filepath.EvalSymlinks(path); err == nil {
		target = real
		if fi, err := os.Stat(real); err == nil {
			mode = fi.Mode().Perm()
		}
	} else if fi, lerr := os.Lstat(path); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
		// A dangling link: write where it points rather than replace it.
		dest, err := os.Readlink(path)
		if err != nil {
			return err
		}
		if !filepath.IsAbs(dest) {
			dest = filepath.Join(filepath.Dir(path), dest)
		}
		target = dest
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp-%s", target, newPromptID())
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// HookState is one of ccs's hooks (ourHooks) by its Claude Code event, and
// whether Claude Code's settings run it.
type HookState struct {
	Event     string
	Installed bool
	Stale     bool // installed, but by an older ccs with another timeout: `ccs hook install` updates it
	// Timeout is the timeout Claude Code's settings give it, 0 when not
	// installed or none is set: Claude Code stops the hook once it passes,
	// so a question can be held no longer than this.
	Timeout time.Duration
}

// HookStatus reads Claude Code's settings, the file `ccs hook install`
// edits, and says which of ccs's hooks it runs. It only ever reads.
func HookStatus() ([]HookState, error) { return hookStatusIn(claudeSettingsPath()) }

func hookStatusIn(path string) ([]HookState, error) {
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	settings := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &settings); err != nil {
			return nil, fmt.Errorf("%s isn't valid JSON: %v", path, err)
		}
	}
	hooks, _ := settings["hooks"].(map[string]any)
	out := make([]HookState, 0, len(ourHooks))
	for _, h := range ourHooks {
		entries, _ := hooks[h.Event].([]any)
		ours := slices.ContainsFunc(entries, func(e any) bool { return isOurHookFor(e, h.Sub) })
		current := slices.ContainsFunc(entries, func(e any) bool { return isCurrentHookFor(e, h) })
		out = append(out, HookState{Event: h.Event, Installed: ours, Stale: ours && !current, Timeout: ourTimeout(entries, h.Sub)})
	}
	return out, nil
}

// HooksOutOfDate is the events of ccs's hooks missing from the settings, or
// there with an older ccs's timeout (Stale), when they ought to be there: at least one is (installed by a ccs that had
// fewer), or none is but `ccs hook install` has edited this file before
// (its backup is beside it) and `ccs hook uninstall` wasn't the last edit,
// so the hooks were lost, as when the file is replaced by a copy without
// them. Never installed, or uninstalled, is a choice, not out of date, and
// an unreadable file says nothing.
func HooksOutOfDate() []string {
	path := claudeSettingsPath()
	st, err := hookStatusIn(path)
	if err != nil {
		return nil
	}
	var missing []string
	some := false
	for _, s := range st {
		if s.Installed {
			some = true
		}
		if !s.Installed || s.Stale {
			missing = append(missing, s.Event)
		}
	}
	if !some && !hooksLost(path) {
		return nil
	}
	return missing
}

// hooksLost says `ccs hook install` edited the settings at path before (its
// backup exists) and no uninstall came after it.
func hooksLost(path string) bool {
	if _, err := os.Stat(path + backupSuffix); err != nil {
		return false
	}
	_, err := os.Stat(path + removedSuffix)
	return errors.Is(err, os.ErrNotExist)
}

// runHookStatus is `ccs hook status`: each hook installed, missing or out
// of date, then agy's when any of ccs's are in its hooks.json, exit 1 when
// any is missing or out of date.
func runHookStatus(stdout, stderr io.Writer) int {
	st, err := HookStatus()
	if err != nil {
		fmt.Fprintln(stderr, "ccs hook:", err)
		return 1
	}
	colour := colourOut(stdout)
	text, bad := formatHookStatus(claudeSettingsPath(), st, colour)
	fmt.Fprint(stdout, text)
	agy, agyBad := formatAgyHookStatus(colour)
	fmt.Fprint(stdout, agy)
	bad += agyBad
	if bad > 0 {
		return 1
	}
	return 0
}

func newPromptID() string {
	var b [8]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
