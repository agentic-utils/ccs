package sessions

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// A restart stops a Claude Code session and resumes the same conversation,
// under the same name and in the same folder, in a new tab through the
// launcher, so every flag in CCS_CLAUDE_ARGS is passed again. It picks up a
// new ccs, Claude Code or plugin version, or flags the session lacked.
//
// An idle session is stopped at once: idle is already a safe point. One
// mid-turn is refused unless forced. A session restarting itself (the
// caller descends from its process) can't wait for its own stop, which would
// kill the waiting: a detached helper waits for its turn to end, then stops
// and resumes it.

// RestartNote heads the resumed session's first prompt.
const RestartNote = "[Automatic notice from ccs restart, run by the user or by the session that coordinates theirs. Not typed by the user.]\n\n"

// restartText is the resumed session's first prompt, after RestartNote.
const restartText = "This session was just restarted: stopped, then resumed in a new tab with the same conversation. " +
	"Background tasks, Monitors and subagents the old process ran are gone. Start again the ones you still need, then carry on with what you were doing. " +
	"If nothing was in progress, say so in one line and wait."

// RestartRetry is how long a restart waits before trying a failed resume
// once more.
var RestartRetry = 3 * time.Second

// RestartOpts says what to restart and how.
type RestartOpts struct {
	Name      string
	ID        string               // refuse unless the session called Name is still this one (ccs serve's page chose it by id)
	Force     bool                 // restart it mid-turn, stopping it where it is
	Timeout   time.Duration        // restarting itself: how long to wait for its turn to end; GracefulTimeout if zero
	OnStopped func(summary string) // counts only, before OnTab
	OnTab     func(tty string)     // called once the new tab is open
	Account   string               // resume it on this account (a cswap slot, alias or email) instead of the default login
	// Check makes it an automatic restart: Check runs last before the stop
	// and its error leaves the session running, a close under way refuses it,
	// and the session is resumed with no message, so it takes no turn.
	Check func() error
}

// restartTarget is the session a restart stops and resumes.
type restartTarget struct {
	pid     int
	id, cwd string
	tty     string
	tab     Tab         // set by RestartAfterTurn, whose session may exit by itself
	stat    SessionStat // by StatNow: a busy left in the file after the turn ended reads idle
	remote  bool        // Remote Control was on: the resumed session turns it on again, named
	account string      // the account asked for (resumeOn): a cswap slot, "" for the default login
	codex   bool        // a Codex TUI: its thread is resumed with codex resume
	agy     bool        // an agy TUI: its conversation is resumed with agy --conversation
}

// findRestartTarget is the one running Claude Code session called name, with
// what resuming it needs.
func findRestartTarget(name, id string) (restartTarget, error) {
	if !state.SessionName.MatchString(name) {
		return restartTarget{}, fmt.Errorf("name %q: use letters, digits, '.', '_' and '-' (at most 64)", name)
	}
	pids, err := Named(name)
	if err != nil {
		return restartTarget{}, err
	}
	switch len(pids) {
	case 0:
		if tty := startingOn(name); tty != "" {
			return restartTarget{}, errStarting(name, tty)
		}
		return restartTarget{}, fmt.Errorf("no running session named %s: ccs launch --name %s --resume <id> starts it again", name, name)
	case 1:
	default:
		return restartTarget{}, fmt.Errorf("%d running sessions are named %s (pids %v): restart one by hand", len(pids), name, pids)
	}
	pid := pids[0]
	f, err := ReadSessionFile(pid)
	if err != nil || f.SessionID == "" {
		if t, ok, err := codexRestartTarget(name, id, pid); ok {
			return t, err
		}
		if t, ok, err := agyRestartTarget(name, id, pid); ok {
			return t, err
		}
		return restartTarget{}, fmt.Errorf("%s (pid %d) isn't a Claude Code, Codex or agy session ccs can see (%s): ccs restart resumes those only, since it has to know whether it is busy or idle; close it and launch it again resuming its id", name, pid, notClaude(pid))
	}
	if f.Name != name {
		return restartTarget{}, fmt.Errorf("pid %d is now another session (%s)", pid, f.Name)
	}
	if id != "" && f.SessionID != id {
		return restartTarget{}, fmt.Errorf("%s (pid %d) isn't session %s any more: nothing was stopped", name, pid, id)
	}
	tty := proc.TTYOf(pid)
	if tty == "" {
		return restartTarget{}, fmt.Errorf("%s (pid %d) has no terminal: an app or claude --bg started it, restart it there", name, pid)
	}
	cwd := f.Cwd
	if cwd == "" {
		if path := transcriptOf(f.SessionID); path != "" {
			if c, err := transcript.ParseConversationFile(path, time.Time{}, 0); err == nil && c != nil {
				cwd = c.Cwd
			}
		}
	}
	if cwd == "" || cwd == "unknown" {
		return restartTarget{}, fmt.Errorf("%s (pid %d): neither its session file nor its transcript says which folder it runs in", name, pid)
	}
	if !Resumable(f.SessionID, false) {
		return restartTarget{}, fmt.Errorf("%s (pid %d) has no transcript to resume yet, so a restart would lose it", name, pid)
	}
	return restartTarget{pid: pid, id: f.SessionID, cwd: cwd, tty: tty, stat: FileStat(f), remote: f.BridgeSessionID != ""}, nil
}

// codexRestartTarget is findRestartTarget for a Codex TUI, ok false when
// pid isn't one: its thread from LiveCodexSessions, busy or idle from its
// rollout (CodexStat, as the list has it), its folder from the rollout.
func codexRestartTarget(name, id string, pid int) (restartTarget, bool, error) {
	CodexLiveCache.Lock()
	CodexLiveCache.Out = nil // a fresh look: the thread decides what is resumed
	CodexLiveCache.Unlock()
	thread, s := "", LiveSession{}
	for th, ls := range LiveCodexSessions() {
		if ls.PID == pid {
			thread, s = th, ls
		}
	}
	if thread == "" {
		return restartTarget{}, false, nil
	}
	if s.Unverified {
		return restartTarget{}, true, fmt.Errorf("%s (pid %d): its start time couldn't be checked, so it may be another process now: nothing was stopped", name, pid)
	}
	if id != "" && thread != id {
		return restartTarget{}, true, fmt.Errorf("%s (pid %d) isn't session %s any more: nothing was stopped", name, pid, id)
	}
	path := transcript.CodexRollout(thread)
	m, ok := transcript.ReadCodexMeta(path)
	if !ok || m.Cwd == "" {
		return restartTarget{}, true, fmt.Errorf("%s (pid %d) has no transcript that says which folder it runs in, so a restart would lose it", name, pid)
	}
	if m.Spawned() {
		return restartTarget{}, true, fmt.Errorf("%s (pid %d) is on thread %s, which Codex started inside another: nothing was stopped", name, pid, thread)
	}
	tty := proc.TTYOf(pid)
	if tty == "" {
		return restartTarget{}, true, fmt.Errorf("%s (pid %d) has no terminal: an app started it, restart it there", name, pid)
	}
	return restartTarget{pid: pid, id: thread, cwd: m.Cwd, tty: tty, stat: s.Stat, codex: true}, true, nil
}

// agyRestartTarget is findRestartTarget for an agy TUI, ok false when pid
// isn't one: its conversation from LiveAgySessions, busy or idle as AgyStat
// has it (the list's), its folder from its transcript.
func agyRestartTarget(name, id string, pid int) (restartTarget, bool, error) {
	AgyLiveCache.Lock()
	AgyLiveCache.Out = nil // a fresh look: the conversation decides what is resumed
	AgyLiveCache.Unlock()
	conv, s := "", LiveSession{}
	for c, ls := range LiveAgySessions() {
		if ls.PID == pid {
			conv, s = c, ls
		}
	}
	if conv == "" {
		return restartTarget{}, false, nil
	}
	if s.Unverified {
		return restartTarget{}, true, fmt.Errorf("%s (pid %d): its start time couldn't be checked, so it may be another process now: nothing was stopped", name, pid)
	}
	if id != "" && conv != id {
		return restartTarget{}, true, fmt.Errorf("%s (pid %d) isn't session %s any more: nothing was stopped", name, pid, id)
	}
	cwd := agyCwd(conv)
	if cwd == "" || cwd == "unknown" {
		return restartTarget{}, true, fmt.Errorf("%s (pid %d) has no transcript that says which folder it runs in, so a restart would lose it", name, pid)
	}
	tty := proc.TTYOf(pid)
	if tty == "" {
		return restartTarget{}, true, fmt.Errorf("%s (pid %d) has no terminal: an app started it, restart it there", name, pid)
	}
	return restartTarget{pid: pid, id: conv, cwd: cwd, tty: tty, stat: s.Stat, agy: true}, true, nil
}

// agyCwd is the folder agy conversation id runs in, from its transcript
// (agy's own records, or a ccs launch's cwd file); stubbed in tests.
var agyCwd = func(id string) string {
	path := transcript.AgyTranscript(id)
	if path == "" {
		return ""
	}
	if c, err := transcript.ParseAgyFile(path, time.Time{}, 0); err == nil && c != nil {
		return c.Cwd
	}
	return ""
}

// agent is the target's agent as the user knows it.
func (t restartTarget) agent() string {
	switch {
	case t.codex:
		return "Codex"
	case t.agy:
		return "agy"
	}
	return "Claude Code"
}

// midTurn: the session is working, or waiting on a menu or prompt mid-turn.
func midTurn(status string) bool { return status == "busy" || status == "waiting" }

// IsCaller: pid is this process or one of its ancestors, as when a session
// runs ccs restart (or calls restart_session) on itself. Stubbed in tests.
var IsCaller = func(pid int) bool {
	parent := map[int]int{}
	if out, err := proc.PsTree(); err == nil {
		for _, line := range strings.Split(out, "\n") {
			f := strings.Fields(line)
			if len(f) < 2 {
				continue
			}
			p, err1 := strconv.Atoi(f[0])
			pp, err2 := strconv.Atoi(f[1])
			if err1 == nil && err2 == nil {
				parent[p] = pp
			}
		}
	}
	p := os.Getpid()
	for range 40 {
		if p == pid {
			return true
		}
		if p <= 1 {
			return false
		}
		next, ok := parent[p]
		if !ok && p == os.Getpid() {
			next, ok = os.Getppid(), true
		}
		if !ok {
			return false
		}
		p = next
	}
	return false
}

// errRestarting: another restart of the name holds its lock.
var errRestarting = errors.New("a restart of it is already under way")

// lockRestart holds name's restart lock, so two restarts of one session
// never race to stop and resume it.
func lockRestart(name string) (func(), error) {
	dir := filepath.Join(state.LaunchDir(), name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "restart.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errRestarting
	}
	return func() { f.Close() }, nil
}

// RestartSession restarts the running session called name: at once when it
// is idle (or forced), refused mid-turn, and after its turn when it is the
// caller's own session.
func RestartSession(o RestartOpts) (string, error) {
	if o.Timeout <= 0 {
		o.Timeout = GracefulTimeout
	}
	t, err := findRestartTarget(o.Name, o.ID)
	if err != nil {
		return "", err
	}
	if t.account, err = resumeOn(o.Account, t); err != nil {
		return "", fmt.Errorf("%s: %w: nothing was stopped", o.Name, err)
	}
	if IsCaller(t.pid) {
		if o.Check != nil {
			return "", fmt.Errorf("ccs runs inside %s", o.Name)
		}
		if t.codex || t.agy {
			// The helper waits for the turn to end by the session file,
			// which Codex and agy don't write.
			return "", fmt.Errorf("%s is this %s session itself, which can't restart itself yet: ask the session above it, or the user, to run ccs restart %s", o.Name, t.agent(), o.Name)
		}
		return restartSelf(o, t)
	}
	if midTurn(t.stat.Status) && !o.Force {
		since := ""
		if !t.stat.Since.IsZero() {
			since = " for " + time.Since(t.stat.Since).Round(time.Second).String()
		}
		what := "working"
		if t.stat.Status == "waiting" {
			what = "waiting on a menu or prompt"
		}
		return "", fmt.Errorf("%s is mid-turn (%s%s), and a restart would stop it where it is: wait for it to go idle, or pass --force (force on the tool) to restart it anyway", o.Name, what, since)
	}
	if err := heldElsewhere(o.Name, t); err != nil {
		return "", err
	}
	unlock, err := lockRestart(o.Name)
	if err != nil {
		return "", fmt.Errorf("%s: %v", o.Name, err)
	}
	defer unlock()
	if o.Check != nil {
		free, err := lockAgainstCloses(o.Name)
		if err != nil {
			return "", err
		}
		defer free()
	}
	return stopAndResume(o, t, false)
}

// heldElsewhere refuses a restart, before anything is stopped, when a live
// process other than the session being restarted also holds its
// conversation: the resume would leave two on one transcript. The restart's
// own stop-then-resume needs no --force: the process it stops is skipped.
func heldElsewhere(name string, t restartTarget) error {
	if h, held := ResumeHolder(t.id, "", t.pid); held {
		return fmt.Errorf("%s: nothing was stopped: %s", name, h.errText(t.id, false))
	}
	return nil
}

// restartSelf hands the restart to a detached helper, which outlives this
// process, and returns at once: the session's turn has to end first, and
// stopping it would stop whatever waited for that.
func restartSelf(o RestartOpts, t restartTarget) (string, error) {
	unlock, err := lockRestart(o.Name)
	if err != nil {
		return "", fmt.Errorf("%s: %v", o.Name, err)
	}
	unlock()             // the helper takes it
	account := t.account // resolved to its slot already, so the helper never works it out again
	if err := SpawnRestartHelper(o.Name, t.pid, t.id, o.Timeout, account); err != nil {
		return "", fmt.Errorf("couldn't start the restart of %s, so nothing was stopped: %v", o.Name, err)
	}
	on := ""
	if account != "" {
		on = " on account " + account
	}
	state.LogActivity("restart %s: restarting itself (pid %d)%s, once its turn ends", o.Name, t.pid, on)
	return fmt.Sprintf("%s restarts%s once this turn ends (in %s at the latest): ccs stops it, then resumes this conversation in a new tab, whose first message says it was restarted. End the turn now; anything still running then is cut off.", o.Name, on, o.Timeout), nil
}

// SpawnRestartHelper starts `ccs restart --after-turn` for name in its own
// session (setsid), detached from the terminal and the caller, so it lives
// on when the session it restarts, and the tab it ran in, go away. account
// (a cswap slot, "" for the default login) is passed on as --account.
// Stubbed in tests.
var SpawnRestartHelper = func(name string, pid int, id string, timeout time.Duration, account string) error {
	bin, err := os.Executable()
	if err != nil {
		return err
	}
	args := []string{"restart", "--after-turn", fmt.Sprintf("%d:%s", pid, id), "--timeout", timeout.String()}
	if account != "" {
		args = append(args, "--account", account)
	}
	cmd := exec.Command(bin, append(args, name)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Dir = "/"
	return proc.StartReaped(cmd) // never Release: that reaps nothing, and a long-running caller collects zombies
}

// RestartAfterTurn is the helper's part of a session restarting itself:
// wait until the session pid, conversation id, has finished the turn that
// asked (it goes idle, or exits), or timeout passes, then stop and resume it,
// on account when given (ccs restart --account), else the default login.
func RestartAfterTurn(name string, pid int, id string, timeout time.Duration, account string) (string, error) {
	if timeout <= 0 {
		timeout = GracefulTimeout
	}
	unlock, err := lockRestart(name)
	if err != nil {
		return "", fmt.Errorf("%s: %v", name, err)
	}
	defer unlock()
	t, err := findRestartTarget(name, "")
	if err != nil {
		return "", err
	}
	if t.pid != pid || t.id != id {
		return "", fmt.Errorf("%s is now pid %d, session %s, not the one that asked to restart: nothing was stopped", name, t.pid, t.id)
	}
	if t.account, err = resumeOn(account, t); err != nil {
		return "", fmt.Errorf("%s: %w: nothing was stopped", name, err)
	}
	if err := heldElsewhere(name, t); err != nil {
		return "", err
	}
	t.tab = FindTab(t.tty)
	started := time.Now()
	deadline := started.Add(timeout)
	sawBusy, how := false, ""
	exited := false
	for how == "" {
		Sleep(GracefulPoll)
		cur, err := ReadSessionFile(pid)
		switch {
		case !proc.PIDAlive(pid):
			how, exited = "it exited before its turn ended", true
		case err == nil && cur.SessionID != id:
			return "", fmt.Errorf("%s's conversation changed (a /clear?) before its turn ended: nothing was stopped", name)
		case err == nil:
			st := FileStat(cur)
			sawBusy = sawBusy || midTurn(st.Status)
			if st.Status == "idle" && (sawBusy || st.Since.After(started)) {
				how = "its turn ended"
			}
		}
		if how == "" && time.Now().After(deadline) {
			how = fmt.Sprintf("its turn hadn't ended within %s, so it was stopped where it was", timeout)
		}
	}
	state.LogActivity("restart %s: %s", name, how)
	o := RestartOpts{Name: name}
	msg, err := stopAndResume(o, t, exited)
	if err != nil {
		state.LogActivity("restart %s: %v", name, err)
		return "", err
	}
	state.LogActivity("restart %s: %s", name, msg)
	return msg + " (" + how + ")", nil
}

// launch is LaunchSession, stubbed in tests.
var launch = LaunchSession

// stopAndResume stops t (unless it already exited, then only its tab is
// closed) and resumes its conversation in a new tab. A failed resume is
// tried once more; if that fails too, the error says how to bring it back.
//
// Its PR and Slack thread claims go to the new process: a claim ends with
// the process that made it, and this is still the same session.
func stopAndResume(o RestartOpts, t restartTarget, exited bool) (string, error) {
	// A delayed session_ended scan may still refer to the old process.
	if transcript.CodexThreadID.MatchString(t.id) {
		if err := EditEvents(t.id, false, func(b *EventBook) error { b.Restarted = time.Now().Unix(); return nil }, nil); err != nil {
			state.LogActivity("restart event marker: %v", err)
		}
	}
	if HoldClaims != nil {
		if err := HoldClaims(t.id, t.pid); err != nil {
			state.LogActivity("restart %s: couldn't keep its claims for the resumed session: %v", o.Name, err)
		}
	}
	var work restartWork
	var snapshot func(time.Time)
	if o.Check == nil && !t.agy {
		snapshot = func(start time.Time) { work = t.runningWork(start.Truncate(time.Second)) }
	}
	if exited {
		CloseTab(t.tab)
	} else if _, err := closeChecked(o.Name, t.pid, t.id, o.Check, true, snapshot); err != nil && proc.PIDAlive(t.pid) {
		if DropHeldClaims != nil {
			DropHeldClaims(t.id)
		}
		return "", fmt.Errorf("couldn't stop %s, so it wasn't restarted: %v", o.Name, err)
	} else if err != nil {
		state.LogActivity("restart %s: stopped, but %v", o.Name, err) // its tab, most likely: the resume goes on
	}
	summary := work.summary()
	if summary != "" && o.OnStopped != nil {
		o.OnStopped(summary)
	}
	lo := LaunchOpts{Name: o.Name, Resume: t.id, Cwd: t.cwd, Brief: RestartNote + restartText + work.brief(), NoPreamble: true, OnTab: o.OnTab, RemoteControl: t.remote, Account: t.account, Codex: t.codex, Agy: t.agy}
	if o.Check != nil {
		lo.Brief = ""
	}
	resume := func() (Launched, error) {
		if t.codex {
			// ResumeHolder scans live sessions before checking command lines.
			// Refresh both layers after close, including on retry. Never skip
			// the old PID here: it may already belong to another process.
			proc.Fresh()
			if _, err := proc.PsAll(); err != nil {
				return Launched{}, fmt.Errorf("cannot check for running Codex processes: %w", err)
			}
			CodexLiveCache.Lock()
			CodexLiveCache.Out = nil
			CodexLiveCache.Unlock()
		}
		return launch(lo)
	}
	l, err := resume()
	if err != nil && l.TTY == "" {
		// Nothing opened: a shell or iTerm hiccup. Once more.
		state.LogActivity("restart %s: resume failed (%v), trying again in %s", o.Name, err, RestartRetry)
		Sleep(RestartRetry)
		l, err = resume()
	}
	if err != nil {
		agent := ""
		if t.codex || t.agy {
			agent = " --" + strings.ToLower(t.agent())
		}
		return "", fmt.Errorf("stopped %s, but couldn't resume it: %v. Bring it back with: ccs launch%s --name %s --resume %s --cwd %s%s", o.Name, err, agent, o.Name, t.id, proc.ShellQuote(t.cwd), accountFlag(t.account))
	}
	if CarryClaims != nil { // one still starting gets them from ccs watch, once it registers
		if err := CarryClaims(); err != nil {
			state.LogActivity("restart %s: couldn't give it its claims back: %v", o.Name, err)
		}
	}
	return fmt.Sprintf("restarted %s%s (was pid %d): %s", o.Name, summary, t.pid, l.Text(o.Name)), nil
}

// RunRestart is `ccs restart`.
func RunRestart(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("restart", flag.ContinueOnError)
	fs.SetOutput(stderr)
	force := fs.Bool("force", false, "restart it even mid-turn, stopping it where it is")
	timeout := fs.Duration("timeout", GracefulTimeout, "a session restarting itself: how long to wait for its turn to end before stopping it anyway")
	afterTurn := fs.String("after-turn", "", "used by ccs itself: <pid>:<session id> of a session restarting itself")
	account := fs.String("account", "", "resume it on this claude.ai account (a cswap slot number, alias, or an email only one slot has) instead of the login claude itself uses")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: ccs restart [--force] [--account <slot>] [--timeout 2m] <name>\n\nStop the named Claude Code session and resume the same conversation in a new tab, with the same name, folder and CCS_CLAUDE_ARGS. Refused while it is mid-turn, unless --force. Run by the session itself, it restarts once its turn ends.")
		fs.PrintDefaults()
	}
	name := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		name, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return state.ParseExit(err)
	}
	if name == "" && fs.NArg() == 1 {
		name = fs.Arg(0)
	} else if fs.NArg() > 0 {
		name = ""
	}
	if name == "" {
		fs.Usage()
		return 2
	}
	var msg string
	var err error
	if *afterTurn != "" {
		pidText, id, ok := strings.Cut(*afterTurn, ":")
		pid, perr := strconv.Atoi(pidText)
		if !ok || perr != nil || id == "" {
			fs.Usage()
			return 2
		}
		msg, err = RestartAfterTurn(name, pid, id, *timeout, *account)
	} else {
		msg, err = RestartSession(RestartOpts{Name: name, Force: *force, Timeout: *timeout, Account: *account})
	}
	if err != nil {
		fmt.Fprintln(stderr, "ccs restart:", err)
		return 1
	}
	fmt.Fprintln(stdout, msg)
	return 0
}

// resumeOn is the account to resume t on: the one asked for (an email only
// if a single cswap slot has it), else "", the login plain claude uses,
// whatever account it runs on now. Worked out before anything is stopped, so
// a restart given an account ccs can't use stops nothing.
func resumeOn(asked string, t restartTarget) (string, error) {
	if asked == "" {
		return "", nil
	}
	if t.codex || t.agy {
		return "", errors.New("--account is for Claude Code sessions (cswap): a Codex or agy session runs on its own login")
	}
	return resolveAccountName(asked)
}

// accountFlag is --account for a session on another account, for a command
// that brings it back.
func accountFlag(account string) string {
	if account == "" {
		return ""
	}
	return " --account " + proc.ShellQuote(account)
}
