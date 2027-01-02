// Package sessions is the Claude Code and Codex sessions running on this
// machine: which are live and their status (~/.claude/sessions, Codex's
// processes and rollouts), messages to them over their sockets with
// delivery receipts, their terminal tabs (tmux, iTerm, T3 Code, background
// agents), ccs launch and close, and ccs:// links.
package sessions

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// LiveInterval is how often ccs re-reads which sessions are live and picks
// up new lines in live (and just-exited) sessions. Cheap: ~10 small files
// plus one stat per live transcript, and only appended lines are parsed.
const LiveInterval = 2 * time.Second

// OpenedGrace is how long a session ccs opened in a tab counts as live before
// claude has written its session file.
const OpenedGrace = 15 * time.Second

// LiveReads marks transcripts with a live-tick read in flight.
var LiveReads sync.Map

// GetSessionsDir returns where Claude Code records running sessions, one
// <pid>.json per process. Declared as a variable so tests can override it.
var GetSessionsDir = func() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude", "sessions")
}

// ReadLiveSessions returns the SessionIDs of conversations currently open in a
// running claude process. A session file whose pid is gone is a stale leftover.
// ponytail: a recycled pid can make a stale file look live until claude cleans it up.
func ReadLiveSessions() map[string]bool {
	live := make(map[string]bool)
	for id := range LiveSessionPIDs() {
		live[id] = true
	}
	return live
}

// ClaudeRunning is the Claude Code sessions whose session file's pid is
// alive: what the list's first load parses whatever their age. Cheap, with
// no start-time check and no Codex or agy lookups (ScanSessions' lsof takes
// most of a second): a recycled pid only means one more transcript parsed
// early.
func ClaudeRunning() map[string]bool {
	live := make(map[string]bool)
	for id := range ClaudeRunningNames() {
		live[id] = true
	}
	return live
}

// ClaudeRunningNames is ClaudeRunning with each session's name, "" for one
// without.
func ClaudeRunningNames() map[string]string {
	live := make(map[string]string)
	files := SessionFiles()
	for _, f := range files {
		var s struct {
			SessionID string `json:"sessionId"`
			Pid       int    `json:"pid"`
			Name      string `json:"name"`
		}
		data, err := os.ReadFile(f)
		if err == nil && json.Unmarshal(data, &s) == nil && s.SessionID != "" && s.Pid > 0 && proc.PIDAlive(s.Pid) {
			live[s.SessionID] = s.Name
		}
	}
	return live
}

// LiveSessionPIDs maps each live SessionID to the pid of its claude process.
func LiveSessionPIDs() map[string]int {
	out := make(map[string]int)
	for id, s := range ScanSessions(nil) {
		out[id] = s.PID
	}
	return out
}

// LiveSession is a live session's pid and what its file says, read once.
type LiveSession struct {
	PID        int
	Stat       SessionStat
	Start      string // the file's procStart, so a kept session's pid can be checked later
	Unverified bool   // the pid's start time couldn't be checked against the file's: maybe a recycled pid
	misses     int    // ticks in a row it was kept without a readable file
	Codex      bool   // a Codex session (codexLiveSessions), never kept from an earlier scan
	Agy        bool   // an agy session (AgyLiveSessions), never kept from an earlier scan
	Print      bool   // an agy -p run: one-shot, busy for as long as it runs, with nobody to ask
	Kind       string // its session file's kind: "interactive", "background", or "" (none written)
	Entrypoint string // its session file's: "cli" for one you type in, "sdk-cli" for claude -p; "" when none written
	// Copies is every other live process with this session open, oldest
	// first: extras that two resumes of one conversation left running
	// (pickCopy says which one PID is). ccs flags them and closes none.
	Copies []int
}

// KeepTicks is how long a session without a readable file is kept when its
// process's start time was never known, so a recycled pid can't be ruled out.
const KeepTicks = 3

// ScanSessions reads ~/.claude/sessions once: each live SessionID's pid and
// status. A session in prev (the last scan) whose file is missing or can't be
// read this time isn't one that ended: it's kept, with no status so nothing
// changes, while its pid is still the process that wrote it (same start time,
// or for keepTicks when that was never known), and not once its pid's file
// names another session (/clear).
func ScanSessions(prev map[string]LiveSession) map[string]LiveSession {
	type candidate struct {
		id, start, kind, entry, file string
		stat                         SessionStat
	}
	byPid := make(map[int][]candidate)
	accounts := map[string]processOwner{} // each live session: the account its process runs on
	files := SessionFiles()
	defer func() { noteLiveOwners(accounts) }()
	for _, f := range files {
		var s struct {
			SessionFile
			Pid       int    `json:"pid"`
			ProcStart string `json:"procStart"` // UTC, e.g. "Wed Sep 23 16:52:33 2026"
		}
		data, err := os.ReadFile(f)
		if err != nil || json.Unmarshal(data, &s) != nil || s.SessionID == "" || s.Pid <= 0 {
			continue
		}
		if proc.PIDAlive(s.Pid) {
			byPid[s.Pid] = append(byPid[s.Pid], candidate{s.SessionID, s.ProcStart, s.Kind, s.Entrypoint, f, s.Stat()})
		}
	}
	// claude --cloud writes a session file of its own for the seconds it
	// takes to start a cloud session: not a session anyone works in.
	candidates := make(map[int]bool, len(byPid))
	for pid := range byPid {
		candidates[pid] = true
	}
	for pid := range cloudLaunchPIDs(candidates) {
		delete(byPid, pid)
	}
	// Check each process before mapping sessions: a stale file whose pid was
	// recycled must not overwrite the live file for the same session.
	pids := make(map[string]int, len(byPid)+len(prev))
	for pid := range byPid {
		pids[strconv.Itoa(pid)] = pid
	}
	for _, p := range prev {
		pids[strconv.Itoa(p.PID)] = p.PID
	}
	actual := proc.ProcessStartTimes(pids)
	live := make(map[string]LiveSession)
	copies := map[string][]liveCopy{} // every process with each session open: more than one when it was resumed twice
	for pid, cs := range byPid {
		for _, c := range cs {
			if match, checked := sameStart(c.start, actual[pid]); match {
				ls := LiveSession{PID: pid, Stat: c.stat, Start: c.start, Unverified: !checked, Kind: c.kind, Entrypoint: c.entry}
				copies[c.id] = append(copies[c.id], liveCopy{ls, startedAt(c.start, actual[pid]), c.file})
			}
		}
	}
	// A process from the last scan whose file couldn't be read this time
	// still has its session open: kept as one of its copies, so a briefly
	// unreadable file can't hand the session to another copy for a tick.
	for id, p := range prev {
		if p.Codex || p.Agy || len(byPid[p.PID]) > 0 || !proc.PIDAlive(p.PID) {
			continue
		}
		if match, checked := sameStart(p.Start, actual[p.PID]); match && (checked || p.misses < KeepTicks) {
			ls := LiveSession{PID: p.PID, Start: p.Start, Unverified: p.Unverified, misses: p.misses + 1, Kind: p.Kind, Entrypoint: p.Entrypoint}
			copies[id] = append(copies[id], liveCopy{ls: ls, started: startedAt(p.Start, actual[p.PID])})
		}
	}
	for id, cs := range copies {
		c := pickCopy(cs)
		live[id] = c.ls
		if c.file == "" { // kept from the last scan: nothing read this time
			continue
		}
		run := processRun(c.ls.PID, c.ls.Start)
		if o := ownerAt(c.file); o.Known() {
			accounts[id] = processOwner{owner: o, procStart: run}
		}
	}
	for id, c := range LiveCodexSessions() { // no session file: worked out afresh each time
		if _, ok := live[id]; !ok {
			live[id] = c
		}
	}
	for id, a := range LiveAgySessions() { // no session file: worked out afresh each time
		if _, ok := live[id]; !ok {
			live[id] = a
		}
	}
	return live
}

// LiveAmong is ScanSessions for the given pids only: each one's session
// file, checked as ScanSessions checks it, and nothing else read. No Codex
// or agy lookups and no process listing, so a caller that knows which pids
// it cares about (ccs prs, checking claims) lists no processes at all.
func LiveAmong(pids []int) map[string]LiveSession {
	type candidate struct {
		pid       int
		id, start string
		stat      SessionStat
	}
	var found []candidate
	check := make(map[string]int, len(pids))
	for _, pid := range pids {
		if pid <= 0 || check[strconv.Itoa(pid)] != 0 {
			continue
		}
		var s struct {
			SessionFile
			Pid       int    `json:"pid"`
			ProcStart string `json:"procStart"`
		}
		data, err := os.ReadFile(sessionFilePath(pid))
		if err != nil || json.Unmarshal(data, &s) != nil || s.SessionID == "" || s.Pid != pid || !proc.PIDAlive(pid) {
			continue
		}
		check[strconv.Itoa(pid)] = pid
		found = append(found, candidate{pid, s.SessionID, s.ProcStart, s.Stat()})
	}
	actual := proc.ProcessStartTimes(check)
	copies := map[string][]liveCopy{}
	for _, c := range found {
		if match, checked := sameStart(c.start, actual[c.pid]); match {
			ls := LiveSession{PID: c.pid, Stat: c.stat, Start: c.start, Unverified: !checked}
			copies[c.id] = append(copies[c.id], liveCopy{ls: ls, started: startedAt(c.start, actual[c.pid])})
		}
	}
	live := make(map[string]LiveSession, len(copies))
	for id, cs := range copies {
		live[id] = pickCopy(cs).ls
	}
	return live
}

// liveCopy is one process with a session open, while ScanSessions decides
// which of a session's processes it reports.
type liveCopy struct {
	ls      LiveSession
	started time.Time // zero when neither ps nor the session file says
	file    string    // its session file
}

// pickCopy is the copy of a session ccs uses when several processes have it
// open (one conversation resumed twice, say), with the others in its Copies:
// the oldest process, then the lowest pid. Every scan picks the same one for
// as long as it runs, so the status, the message box, focus and ccs
// sessions all follow one process and don't flit between copies. Oldest
// rather than the one whose file changed last: copies taking turns would
// move that every few seconds, and the oldest is the tab first opened, so
// the extras are the ones opened since.
func pickCopy(cs []liveCopy) liveCopy {
	slices.SortFunc(cs, func(a, b liveCopy) int {
		switch {
		case a.started.IsZero() != b.started.IsZero(): // a known start first
			if a.started.IsZero() {
				return 1
			}
			return -1
		case !a.started.Equal(b.started):
			return a.started.Compare(b.started)
		}
		return cmp.Compare(a.ls.PID, b.ls.PID)
	})
	c := cs[0]
	c.ls.Copies = nil
	for _, o := range cs[1:] {
		c.ls.Copies = append(c.ls.Copies, o.ls.PID)
	}
	return c
}

// startedAt is when a process started: ps's answer, else its session
// file's procStart (UTC), else zero.
func startedAt(procStart string, actual time.Time) time.Time {
	if !actual.IsZero() {
		return actual
	}
	t, err := time.Parse(time.ANSIC, strings.Join(strings.Fields(procStart), " "))
	if err != nil {
		return time.Time{}
	}
	return t
}

// sameStart compares the session file's procStart (UTC) with the process's
// actual start. Unknown on either side counts as a match, so a format change
// or ps failure never hides a live session; checked says whether it was known.
// StillTheSession reads pid's session file afresh and checks that it is
// still session id, in the same process it started in (its procStart against
// the pid's start time). same is false when the file is gone, names another
// session or the pid was recycled; checked is false when the start time
// couldn't be compared (no procStart, or ps couldn't say).
func StillTheSession(pid int, id string) (f SessionFile, same, checked bool) {
	data, err := os.ReadFile(sessionFilePath(pid))
	var s struct {
		SessionFile
		ProcStart string `json:"procStart"`
	}
	if err != nil || json.Unmarshal(data, &s) != nil || s.SessionID != id || !proc.PIDAlive(pid) {
		return s.SessionFile, false, false
	}
	match, checked := sameStart(s.ProcStart, proc.ProcessStartTimes(map[string]int{strconv.Itoa(pid): pid})[pid])
	return s.SessionFile, match, checked
}

// LiveStart is session id's process start time as its session file records
// it (procStart), when pid is still that session's live process and the
// start time checks out against the process's own; ok is false otherwise.
// Two calls agreeing on pid and start mean the same process, not a restart.
func LiveStart(pid int, id string) (start string, ok bool) {
	if pid <= 0 {
		return "", false
	}
	data, err := os.ReadFile(sessionFilePath(pid))
	var s struct {
		SessionID string `json:"sessionId"`
		ProcStart string `json:"procStart"`
	}
	if err != nil || json.Unmarshal(data, &s) != nil || s.SessionID != id || s.ProcStart == "" || !proc.PIDAlive(pid) {
		return "", false
	}
	match, checked := sameStart(s.ProcStart, proc.ProcessStartTimes(map[string]int{strconv.Itoa(pid): pid})[pid])
	if !match || !checked {
		return "", false
	}
	return s.ProcStart, true
}

func sameStart(recorded string, actual time.Time) (match, checked bool) {
	want, err := time.Parse(time.ANSIC, strings.Join(strings.Fields(recorded), " "))
	if err != nil || actual.IsZero() {
		return true, false
	}
	d := actual.Sub(want)
	return d > -2*time.Second && d < 2*time.Second, true
}

var errResumeProgram = errors.New("cannot run resume command")

// OpenResumeTab tries to resume conv in a new tmux window or iTerm tab. Returns
// false, nil only when the caller can resume in place. Never retry an error.
func OpenResumeTab(conv transcript.Conversation, claudeFlags []string) (bool, error) {
	cwd := conv.Cwd
	if cwd == "" || cwd == "unknown" {
		cwd = "."
	}
	var args []string
	switch conv.Kind {
	case transcript.KindCodex: // claude's flags don't apply; a fork asks for one
		codexPath, err := exec.LookPath("codex")
		if err != nil {
			return false, fmt.Errorf("%w: %w", errResumeProgram, err)
		}
		args = transcript.CodexResumeArgs(codexPath, conv, slices.Contains(claudeFlags, "--fork-session"))
	case transcript.KindAgy:
		agyPath, err := exec.LookPath("agy")
		if err != nil {
			return false, fmt.Errorf("%w: %w", errResumeProgram, err)
		}
		args = append(transcript.AgyResumeArgs(agyPath, conv), AgyTrust(cwd, conv.SessionID)...)
	default:
		claudePath, err := exec.LookPath("claude")
		if err != nil {
			return false, fmt.Errorf("%w: %w", errResumeProgram, err)
		}
		args = ResumeArgs(claudePath, conv.SessionID, append(slices.Clone(claudeFlags), ResumeRemoteControlArgs(conv, claudeFlags)...))
	}
	// tmux first: inside tmux the iTerm tab would land outside the session.
	if handled, err := ResumeInTmuxWindow(cwd, transcript.GetTopic(conv), args); handled {
		return true, err
	}
	return ResumeInITermTab(cwd, args)
}

// ResumeRemoteControlArgs are the Remote Control flags for resuming conv
// with ^T V on: its user-set name, so the phone shows that and not a
// hostname. Nothing for a fork (a new conversation under the old name) or a
// session with no name of its own.
func ResumeRemoteControlArgs(conv transcript.Conversation, claudeFlags []string) []string {
	if !conv.IsCustomTitle || slices.Contains(claudeFlags, "--fork-session") {
		return nil
	}
	return state.RemoteControlArgs(conv.Title, false)
}

// ResumeInTmuxWindow opens args in a new background tmux window named after
// the session (name: its title, else its topic; TmuxWindowName). handled is
// false outside tmux, and when no tmux answers (a stale $TMUX). An error
// means the window may have opened, or that a running tmux refused it, so
// the caller must neither launch another copy nor put it in ccs's place.
func ResumeInTmuxWindow(cwd, name string, args []string) (handled bool, err error) {
	if os.Getenv("TMUX") == "" {
		return false, nil
	}
	// -d leaves the current window (ccs) focused. tmux expands formats in -c,
	// including #(command), so a '#' in the path must be escaped.
	tmuxArgs := []string{"new-window", "-d", "-P", "-F", "#{window_id}", "-c", strings.ReplaceAll(cwd, "#", "##")}
	tmuxArgs = append(append(tmuxArgs, windowNameArgs(name)...), args...)
	out, err := TmuxRun(tmuxArgs...)
	if err == nil {
		keepWindowName(strings.TrimSpace(out), name)
	} else if !errors.Is(err, proc.ErrTimedOut) {
		state.LogActivity("tmux opened no window for %s: %v", name, err)
		if _, gone := TmuxRun("display-message", "-p", "#{pid}"); gone == nil {
			return true, fmt.Errorf("%w: %v", errTmuxRefused, err)
		}
	}
	return tabResult(nil, err)
}

// errTmuxRefused is a new window a running tmux wouldn't open.
var errTmuxRefused = errors.New("tmux opened no window")

// TabError is what to tell the user of a tab that didn't open for err.
func TabError(err error) string {
	if errors.Is(err, errTmuxRefused) || errors.Is(err, errResumeProgram) {
		return fmt.Sprintf("Not opened: %v", err)
	}
	return fmt.Sprintf("Opening a new tab timed out, it may still have opened - check before retrying (%v)", err)
}

// windowNameMax is the most a window name ccs gives keeps of a session's
// name, so a tmux status bar fits several.
const windowNameMax = 24

// TmuxWindowName is name as a tmux window name: cleaned of escapes and
// control characters (transcript.CleanText), its whitespace one space, cut
// to windowNameMax, and '#' doubled, since tmux expands formats in -n
// (#(command) would run). "" when nothing is left.
func TmuxWindowName(name string) string {
	name = strings.Join(strings.Fields(transcript.CleanText(name)), " ")
	if name == "" {
		return ""
	}
	return strings.ReplaceAll(transcript.Truncate(name, windowNameMax), "#", "##")
}

// windowNameArgs is new-window's -n for a session called name, nothing
// when it has no usable name.
func windowNameArgs(name string) []string {
	if n := TmuxWindowName(name); n != "" {
		return []string{"-n", n}
	}
	return nil
}

// keepWindowName stops tmux renaming the window id ccs just opened and named
// (tmux's automatic-rename would otherwise show the program's title, such
// as Claude Code's version, and allow-rename what the program asks for).
// Only that window's options change, never the global ones nor another
// window's. Best effort: the window is open either way.
func keepWindowName(id, name string) {
	if id == "" || !strings.HasPrefix(id, "@") || TmuxWindowName(name) == "" {
		return
	}
	_, _ = TmuxRun("set-option", "-w", "-t", id, "automatic-rename", "off", ";", "set-option", "-w", "-t", id, "allow-rename", "off")
}

// InITerm: running in iTerm, directly or in tmux inside it. tmux sets
// TERM_PROGRAM to tmux, but iTerm's LC_TERMINAL and ITERM_SESSION_ID get
// through, so a session in an ordinary iTerm tab can still be found.
func InITerm() bool {
	return os.Getenv("TERM_PROGRAM") == "iTerm.app" || os.Getenv("LC_TERMINAL") == "iTerm2" || os.Getenv("ITERM_SESSION_ID") != ""
}

// FocusSession brings the terminal running pid to the front: its tmux pane
// when ccs is in tmux, else its iTerm tab. Matched by the process's tty.
func FocusSession(pid int, activate bool) bool {
	out, err := proc.RunBounded(2*time.Second, nil, "ps", "-o", "tty=", "-p", strconv.Itoa(pid))
	tty := strings.TrimSpace(string(out))
	if err != nil || tty == "" || tty == "??" {
		return false
	}
	return FocusTTY("/dev/"+tty, activate)
}

// tmuxTargetFormat lists panes as TmuxPaneForTTY reads them, each target one
// switch-client takes.
const tmuxTargetFormat = "#{pane_tty} #{session_name}:#{window_index}.#{pane_index}"

// FocusTTY selects the tmux pane or iTerm tab on tty. Stubbed in tests.
var FocusTTY = realFocusTTY

func realFocusTTY(tty string, activate bool) bool {
	inTmux := os.Getenv("TMUX") != ""
	if !inTmux && !InITerm() {
		return false
	}
	panes, err := TmuxRun("list-panes", "-a", "-F", tmuxTargetFormat)
	if target := TmuxPaneForTTY(panes, tty); err == nil && target != "" {
		if !inTmux { // ccs in an iTerm tab, the session in tmux
			return focusTmuxTarget(target, activate) == nil
		}
		_, err := TmuxRun("switch-client", "-t", target, ";", "select-window", "-t", target, ";", "select-pane", "-t", target)
		return err == nil
	}
	if !InITerm() || !mayBeITerm(tty) {
		return false
	}
	out, err := iTermSelect(tty, activate)
	return err == nil && strings.TrimSpace(string(out)) == "found"
}

// iTermSelect selects the iTerm session on tty, printing "found" when there is
// one. activate brings iTerm in front of other apps; auto-focus doesn't.
func iTermSelect(tty string, activate bool) ([]byte, error) {
	front := ""
	if activate {
		front = "activate"
	}
	script := fmt.Sprintf(`tell application "iTerm2"
	repeat with w in windows
		repeat with t in tabs of w
			repeat with s in sessions of t
				if tty of s is %q then
					select w
					tell t to select
					tell s to select
					%s
					return "found"
				end if
			end repeat
		end repeat
	end repeat
end tell`, tty, front)
	return proc.RunBounded(5*time.Second, nil, "osascript", "-e", script)
}

// TmuxPaneForTTY picks the pane target whose tty matches from
// `tmux list-panes -a -F '#{pane_tty} <target>'` output.
func TmuxPaneForTTY(panes, tty string) string {
	for _, line := range strings.Split(panes, "\n") {
		if t, target, ok := strings.Cut(line, " "); ok && t == tty {
			return target
		}
	}
	return ""
}

// ResumeInITermTab opens the resume command in a new iTerm tab. Returns false
// if we're not in iTerm or osascript failed, so the caller can exec in place.
// ponytail: osascript, not the iTerm python API - no deps, no daemon.
func ResumeInITermTab(cwd string, args []string) (handled bool, err error) {
	if !InITerm() || !proc.ShellSafe(cwd) || slices.IndexFunc(args, func(a string) bool { return !proc.ShellSafe(a) }) >= 0 {
		return false, nil // exec in place instead: no shell involved
	}
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = proc.ShellQuote(a)
	}
	cmd := "cd " + proc.ShellQuote(cwd) + " && exec " + strings.Join(quoted, " ")
	// Focus stays on the ccs tab: creating a tab selects it, so select the old
	// one back. No "activate", so iTerm doesn't jump to the front either.
	script := fmt.Sprintf(`tell application "iTerm2"
	tell current window
		set oldTab to current tab
		create tab with default profile
		tell current session to write text %q
		select oldTab
	end tell
end tell`, cmd)
	return tabResult(proc.RunBounded(5*time.Second, nil, "osascript", "-e", script))
}

// tabResult maps a tab-open attempt to (handled, err): success is handled; a
// timeout is handled with an error (it may have opened, so launching again
// could run two claudes on one transcript); any other failure (Automation
// denied, stale $TMUX) is unhandled, so the caller resumes in place.
func tabResult(_ []byte, err error) (bool, error) {
	if err == nil || errors.Is(err, proc.ErrTimedOut) {
		return true, err
	}
	return false, nil
}

// OpenRecordPath is where ccs notes which sessions are open and on which boot,
// so after a restart it can offer to reopen them (Claude Code's own session
// files don't survive it).
var OpenRecordPath = func() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "ccs", "open-sessions.json")
}()

// BootID names the current boot: Linux's boot_id, else macOS's boot time.
// A boot doesn't change while ccs runs, so the first answer is kept for the
// process (RecordOpen asks on every live tick, and sysctl is a process start
// each time); an empty one, a failed read, is asked again next time.
var BootID = func() string {
	bootID.Lock()
	defer bootID.Unlock()
	if bootID.id == "" {
		bootID.id = readBootID()
	}
	return bootID.id
}

var bootID struct {
	sync.Mutex
	id string
}

func readBootID() string {
	if b, err := os.ReadFile("/proc/sys/kernel/random/boot_id"); err == nil {
		return strings.TrimSpace(string(b))
	}
	out, _ := proc.RunBounded(2*time.Second, nil, "sysctl", "-n", "kern.boottime")
	return strings.TrimSpace(string(out))
}

// MaxReopenRows is how many sessions the reopen popup names before "+N more".
const MaxReopenRows = 15

// HostOf is the app a claude process runs in when it has no terminal (an app
// such as T3 Code started it with pipes), "" when it has one. ccs can't switch
// to such a session, only message it. Asked once per process (pid and its
// start time, so a recycled pid is asked again).
var HostOf = func(pid int, start string) string {
	key := fmt.Sprint(pid, " ", start)
	if h, ok := hosts.Load(key); ok {
		return h.(string)
	}
	h := findHost(pid)
	hosts.Store(key, h)
	return h
}

// hosts caches hostOf.
var hosts sync.Map

// findHost asks ps for pid's terminal and, without one, walks up its parents
// to the first macOS app bundle, else names its parent command.
func findHost(pid int) string {
	out, err := proc.RunBounded(2*time.Second, nil, "ps", "-o", "tty=,ppid=", "-p", strconv.Itoa(pid))
	f := strings.Fields(string(out))
	if err != nil || len(f) != 2 || f[0] != "??" {
		return "" // a terminal, or unknown: treated as one
	}
	parent, first := f[1], ""
	for range 6 {
		out, err := proc.RunBounded(2*time.Second, nil, "ps", "-o", "ppid=,comm=", "-p", parent)
		pp, comm, ok := strings.Cut(strings.TrimSpace(string(out)), " ")
		if err != nil || !ok {
			break
		}
		comm = strings.TrimSpace(comm)
		if i := strings.Index(comm, ".app/"); i >= 0 {
			return AppName(filepath.Base(comm[:i]))
		}
		if first == "" {
			first = filepath.Base(comm)
		}
		if parent = strings.TrimSpace(pp); parent == "0" || parent == "1" {
			break
		}
	}
	if first == "" {
		return "another app"
	}
	return first
}

// T3App is the name hostOf gives T3 Code, whose threads ccs opens by link.
const T3App = "T3 Code"

// T3Link is the T3 Code link to the thread claude process pid runs in. T3
// Code puts the thread's id and its CLI in the process's environment; the
// CLI's link for the thread names its environment.
var T3Link = func(pid int) (string, error) {
	out, err := proc.RunBounded(2*time.Second, nil, "ps", "-E", "-ww", "-o", "command=", "-p", strconv.Itoa(pid))
	if err != nil {
		return "", err
	}
	var thread, cli string
	for _, f := range strings.Fields(string(out)) { // the environment follows the command, so the last wins
		if v, ok := strings.CutPrefix(f, "T3CODE_THREAD_ID="); ok {
			thread = v
		} else if v, ok := strings.CutPrefix(f, "T3CODE_CLI_PATH="); ok {
			cli = v
		}
	}
	if !T3ID(thread) || !filepath.IsAbs(cli) {
		return "", errors.New("no T3 Code thread in its environment")
	}
	out, err = proc.RunBounded(5*time.Second, nil, cli, "thread", "show", "--json", thread)
	if err != nil {
		return "", err
	}
	var shown struct {
		Thread struct{ Link string } `json:"thread"`
	}
	if err := json.Unmarshal(out, &shown); err != nil {
		return "", err
	}
	u, err := url.Parse(shown.Thread.Link) // http://host:port/<environment>/<thread>
	if err != nil {
		return "", err
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if env := parts[0]; len(parts) == 2 && T3ID(env) {
		return "t3code://threads/" + env + "/" + thread, nil
	}
	return "", fmt.Errorf("unexpected T3 Code link %q", shown.Thread.Link)
}

// T3ID: a T3 Code id (a uuid, or mcp:… for threads an agent started), safe
// to put in a link.
func T3ID(s string) bool {
	return s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789:-") == ""
}

// OpenApp hands an app's own link to the system. A variable so tests never
// open anything.
var OpenApp = func(link string) error {
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	_, err := proc.RunBounded(5*time.Second, nil, opener, link)
	return err
}

// BgSession is a background session (claude --bg) as claude agents lists it:
// the short id attach, logs and stop take, and its state (working, blocked,
// done, failed, stopped).
type BgSession struct{ ID, State string }

// AgentsInterval is how often the live tick asks claude agents: each ask
// starts a Node claude, which starts a couple of dozen programs more. It is
// asked sooner (AgentsSoon after the last ask) when ccs regains focus or a
// live session appears that it doesn't know as a background one yet.
const (
	AgentsInterval = 60 * time.Second
	AgentsSoon     = 10 * time.Second
)

// MayHaveBackground: a live Claude session may be a background one, so
// claude agents (a Node start and a couple of dozen programs more) has
// something to say: one whose session file says kind "background", or
// writes no kind at all (an older Claude Code). With none, ccs knows there
// are no background sessions without asking.
func MayHaveBackground(live map[string]LiveSession) bool {
	for _, s := range live {
		if !s.Codex && !s.Agy && s.Kind != "interactive" {
			return true
		}
	}
	return false
}

// ListAgents is the background sessions by SessionID, from claude agents
// --json. A variable so tests never run the real one.
var ListAgents = realListAgents

func realListAgents() (map[string]BgSession, error) {
	out, err := proc.RunBounded(5*time.Second, nil, "claude", "agents", "--json")
	if err != nil {
		return nil, err
	}
	var all []struct {
		Kind      string `json:"kind"`
		ID        string `json:"id"`
		State     string `json:"state"`
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(out, &all); err != nil {
		return nil, err
	}
	bg := map[string]BgSession{}
	for _, a := range all {
		if a.Kind == "background" && a.ID != "" && a.SessionID != "" {
			bg[a.SessionID] = BgSession{a.ID, transcript.CleanText(a.State)} // drawn as "bg <state>"
		}
	}
	return bg, nil
}

// AppName is an app's name without a parenthesised edition: "T3 Code (Beta)"
// reads "T3 Code", short enough for the list's grey row.
func AppName(s string) string {
	s = transcript.CleanText(s) // a process path, drawn on the grey row
	if i := strings.Index(s, " ("); i > 0 {
		return s[:i]
	}
	return s
}

// ccs://session/<name> switches to that session's tab. macOS delivers a URL as
// an Apple event, not an argument, and a cgo-free Go binary can't receive one,
// so a small AppleScript app in ~/Applications takes it and runs `ccs link open`.
const (
	linkPrefix   = "ccs://session/"
	linkBundleID = "io.github.agentic-utils.ccs-links"
	// linkAppVersion changes when linkApplet or the app's plist does; a change
	// rebuilds the app, and macOS then asks again for permission to control iTerm.
	linkAppVersion = "1"
	LinkVersionKey = "CCSLinkVersion"
	LinkTargetKey  = "CCSLinkTarget"
)

var (
	LinkAppPath = func() string {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, "Applications", "CCS Links.app")
	}
	Lsregister = "/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister"

	// Stubbed in tests.
	namedSessions = Named
	FocusLinkTTY  = RealFocusLinkTTY
	ITermRunning  = realITermRunning
	URLHandlerApp = realURLHandlerApp
)

// parseSessionLink is the session a link names. The link comes from anywhere,
// so it's matched whole against one exact shape, nothing decoded: no query,
// fragment, user, extra path or percent-escapes. Errors don't repeat it.
func parseSessionLink(raw string) (string, error) {
	name, ok := strings.CutPrefix(raw, linkPrefix)
	if !ok || !state.SessionName.MatchString(name) {
		return "", errors.New("that isn't a valid ccs link, so nothing was opened")
	}
	return name, nil
}

// openLink switches to the running session a link names. It only ever focuses:
// a session that isn't running is reported, never started or resumed.
func openLink(raw string) (string, error) {
	name, err := parseSessionLink(raw)
	if err != nil {
		return "", err
	}
	pids, err := namedSessions(name)
	if err != nil {
		return "", err
	}
	switch len(pids) {
	case 0:
		return "", fmt.Errorf("no session named %s is running, so nothing was opened", name)
	case 1:
	default:
		return "", fmt.Errorf("%d running sessions are named %s, so there's no telling which you meant", len(pids), name)
	}
	tty := proc.TTYOf(pids[0])
	if tty == "" {
		return "", fmt.Errorf("%s has no terminal tab to switch to: an app or claude --bg started it", name)
	}
	if err := FocusLinkTTY(tty); err != nil {
		return "", fmt.Errorf("couldn't switch to %s: %v", name, err)
	}
	return "switched to " + name, nil
}

// RealFocusLinkTTY selects the tmux window or iTerm tab on tty and brings it to
// the front. The handler app starts ccs with neither $TMUX nor $TERM_PROGRAM,
// so unlike focusTTY this asks tmux and iTerm directly. It never starts iTerm.
func RealFocusLinkTTY(tty string) error {
	panes, err := TmuxRun("list-panes", "-a", "-F", tmuxTargetFormat)
	if target := TmuxPaneForTTY(panes, tty); err == nil && target != "" {
		return focusTmuxTarget(target, true)
	}
	if !ITermRunning() || !mayBeITerm(tty) {
		return errors.New("it isn't in a tmux window or an iTerm tab")
	}
	out, err := iTermSelect(tty, true)
	if err != nil {
		return iTermError(err)
	}
	if strings.TrimSpace(string(out)) != "found" {
		return errors.New("it isn't in a tmux window or an iTerm tab")
	}
	return nil
}

// focusTmuxTarget points tmux's most recently active client at target, then
// raises that client's iTerm tab if it has one. A client in another terminal
// switches but its window stays where it is. activate is iTermSelect's.
func focusTmuxTarget(target string, activate bool) error {
	out, err := TmuxRun("list-clients", "-F", "#{client_activity} #{client_tty}")
	client := latestTmuxClient(out)
	if err != nil || client == "" {
		return errors.New("its tmux session isn't attached to a terminal")
	}
	if _, err := TmuxRun("switch-client", "-c", client, "-t", target, ";", "select-window", "-t", target, ";", "select-pane", "-t", target); err != nil {
		return fmt.Errorf("tmux wouldn't switch: %v", err)
	}
	if ITermRunning() && mayBeITerm(client) {
		iTermSelect(client, activate)
	}
	return nil
}

// latestTmuxClient picks the tty from `#{client_activity} #{client_tty}` lines.
func latestTmuxClient(lines string) string {
	best, bestAt := "", int64(-1)
	for _, line := range strings.Split(lines, "\n") {
		at, tty, ok := strings.Cut(strings.TrimSpace(line), " ")
		if n, err := strconv.ParseInt(at, 10, 64); ok && err == nil && n > bestAt {
			best, bestAt = tty, n
		}
	}
	return best
}

// iTermError says what to do about a failed osascript call. -1743 is macOS
// refusing the app permission to control iTerm.
func iTermError(err error) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) && strings.Contains(string(exit.Stderr), "-1743") {
		return errors.New("macOS hasn't allowed it to control iTerm: turn on CCS Links under iTerm in System Settings, Privacy & Security, Automation")
	}
	return fmt.Errorf("iTerm wouldn't switch: %v", err)
}

// realITermRunning looks in the process list, since naming iTerm in AppleScript
// would start it, and opening a link must not start anything.
func realITermRunning() bool {
	out, err := proc.RunBounded(3*time.Second, nil, "ps", "-axo", "comm=")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasSuffix(strings.TrimSpace(line), "/MacOS/iTerm2") {
			return true
		}
	}
	return false
}

// realURLHandlerApp is the app macOS would open a ccs link with, "" for none.
func realURLHandlerApp() string {
	script := `ObjC.import("AppKit");
var app = $.NSWorkspace.sharedWorkspace.URLForApplicationToOpenURL($.NSURL.URLWithString("` + linkPrefix + `x"));
app.isNil() ? "" : app.path.js`
	out, err := proc.RunBounded(5*time.Second, nil, "osascript", "-l", "JavaScript", "-e", script)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// linkTarget is the ccs the app runs. A Homebrew keg's folder changes with every
// upgrade but its bin symlink doesn't, so the app keeps working across upgrades.
func linkTarget(exe string) string {
	if prefix, _, ok := strings.Cut(exe, "/Cellar/"); ok {
		bin := filepath.Join(prefix, "bin", "ccs")
		if _, err := os.Stat(bin); err == nil {
			return bin
		}
	}
	return exe
}

// appleScriptString is s as an AppleScript string literal.
func appleScriptString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// linkApplet is the handler app's source. The URL only ever reaches the shell
// through `quoted form of`, and ccs validates it before using it.
func linkApplet(target string) string {
	return fmt.Sprintf(`on open location theURL
	try
		do shell script (quoted form of %s) & " link open " & quoted form of theURL
	on error errorText
		activate
		display alert "ccs link" message errorText as warning giving up after 15
	end try
end open location

on run
	activate
	display alert "CCS Links" message "This app opens ccs://session/<name> links by switching to that session's tab. There's nothing to do here." giving up after 15
end run
`, appleScriptString(target))
}

// LinkPlistValue reads one key of the app's Info.plist, "" when it can't.
func LinkPlistValue(app, key string) string {
	out, err := proc.RunBounded(5*time.Second, nil, "plutil", "-extract", key, "raw", "-o", "-", filepath.Join(app, "Contents", "Info.plist"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// linkAppCurrent reports whether the app at path is this version's, running target.
func linkAppCurrent(app, target string) bool {
	return LinkPlistValue(app, LinkVersionKey) == linkAppVersion && LinkPlistValue(app, LinkTargetKey) == target
}

// InstallLinkApp builds the handler app and registers it. An app already right
// is only registered again: rebuilding would make macOS ask for permission again.
func InstallLinkApp(target string) error {
	if !proc.ShellSafe(target) {
		return fmt.Errorf("can't use ccs at %q: the path has characters the handler can't quote", target)
	}
	app := LinkAppPath()
	if _, err := os.Stat(app); err == nil {
		if LinkPlistValue(app, "CFBundleIdentifier") != linkBundleID {
			return fmt.Errorf("%s exists and isn't ccs's: move it first", app)
		}
		if linkAppCurrent(app, target) {
			return registerLinkApp(app)
		}
	}
	if err := buildLinkApp(app, target); err != nil {
		return err
	}
	return registerLinkApp(app)
}

// buildLinkApp compiles the app in a temp folder, then moves it into place.
func buildLinkApp(app, target string) error {
	cache, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(cache, "ccs-link-*") // beside home, so the renames stay on one volume
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	source := filepath.Join(tmp, "handler.applescript")
	if err := os.WriteFile(source, []byte(linkApplet(target)), 0o600); err != nil {
		return err
	}
	built := filepath.Join(tmp, filepath.Base(app))
	run := func(name string, args ...string) error {
		if _, err := proc.RunBounded(30*time.Second, nil, name, args...); err != nil {
			return fmt.Errorf("%s: %v", name, err)
		}
		return nil
	}
	if err := run("osacompile", "-o", built, source); err != nil {
		return err
	}
	plist := filepath.Join(built, "Contents", "Info.plist")
	for _, edit := range [][]string{
		{"CFBundleIdentifier", "-string", linkBundleID},
		{"CFBundleURLTypes", "-json", `[{"CFBundleURLName":"ccs session link","CFBundleURLSchemes":["ccs"]}]`},
		{"LSUIElement", "-bool", "true"}, // no Dock icon for a click
		{"NSAppleEventsUsageDescription", "-string", "CCS Links switches to a session's iTerm tab when you open a ccs:// link."},
		{LinkVersionKey, "-string", linkAppVersion},
		{LinkTargetKey, "-string", target},
	} {
		if err := run("plutil", append([]string{"-replace"}, append(edit, plist)...)...); err != nil {
			return err
		}
	}
	// The plist edits broke the signature osacompile gave it.
	if err := run("codesign", "--force", "--sign", "-", built); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(app), 0o755); err != nil {
		return err
	}
	if _, err := os.Stat(app); err == nil {
		if err := os.Rename(app, filepath.Join(tmp, "old.app")); err != nil {
			return err
		}
	}
	return os.Rename(built, app)
}

func registerLinkApp(app string) error {
	if _, err := proc.RunBounded(30*time.Second, nil, Lsregister, "-f", app); err != nil {
		return fmt.Errorf("couldn't register %s with macOS: %v", app, err)
	}
	return nil
}

// RefreshLinkApp rebuilds an installed handler after an update changed it, or
// when the ccs it points at has gone. It never installs one that isn't there.
func RefreshLinkApp() {
	if runtime.GOOS != "darwin" || state.Version == "dev" {
		return
	}
	app := LinkAppPath()
	if _, err := os.Stat(app); err != nil || LinkPlistValue(app, "CFBundleIdentifier") != linkBundleID {
		return
	}
	target := LinkPlistValue(app, LinkTargetKey)
	if _, err := os.Stat(target); err == nil && LinkPlistValue(app, LinkVersionKey) == linkAppVersion {
		return
	}
	exe, err := os.Executable()
	if err == nil {
		err = InstallLinkApp(linkTarget(exe))
	}
	state.LogActivity("link handler refreshed: %v", state.ErrOrOK(err))
}

// RunLink is `ccs link`: open is what the handler app runs, the others manage it.
func RunLink(args []string, stdout, stderr io.Writer) int {
	usage := "usage: ccs link install | uninstall | status | open ccs://session/<name>"
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if state.UsageExit(args[0]) == 0 {
		fmt.Fprintln(stderr, usage)
		return 0
	}
	if args[0] == "open" {
		if len(args) != 2 {
			fmt.Fprintln(stderr, usage)
			return 2
		}
		// The handler app's PATH is only the system's, without Homebrew's tmux.
		os.Setenv("PATH", os.Getenv("PATH")+":/opt/homebrew/bin:/usr/local/bin")
		msg, err := openLink(args[1])
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprintln(stdout, msg)
		return 0
	}
	if len(args) != 1 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if runtime.GOOS != "darwin" {
		fmt.Fprintln(stderr, "ccs links are macOS only")
		return 1
	}
	switch args[0] {
	case "install":
		return LinkInstall(stdout, stderr)
	case "uninstall":
		return LinkUninstall(stdout, stderr)
	case "status":
		return LinkStatus(stdout)
	}
	fmt.Fprintln(stderr, usage)
	return 2
}

func LinkInstall(stdout, stderr io.Writer) int {
	exe, err := os.Executable()
	if err == nil {
		err = InstallLinkApp(linkTarget(exe))
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	app := LinkAppPath()
	handler := ""
	for range 10 { // macOS can take a moment to notice the new app
		if handler = URLHandlerApp(); handler == app {
			fmt.Fprintf(stdout, "ccs:// links now open with %s\n", app)
			return 0
		}
		Sleep(300 * time.Millisecond)
	}
	fmt.Fprintf(stderr, "installed %s, but macOS opens ccs:// links with %q\n", app, handler)
	return 1
}

func LinkUninstall(stdout, stderr io.Writer) int {
	app := LinkAppPath()
	if _, err := os.Stat(app); err != nil {
		fmt.Fprintln(stdout, "no handler installed")
		return 0
	}
	if LinkPlistValue(app, "CFBundleIdentifier") != linkBundleID {
		fmt.Fprintf(stderr, "%s isn't ccs's, so it was left alone\n", app)
		return 1
	}
	if _, err := proc.RunBounded(30*time.Second, nil, Lsregister, "-u", app); err != nil {
		fmt.Fprintf(stderr, "couldn't unregister %s: %v\n", app, err)
		return 1
	}
	if err := os.RemoveAll(app); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "removed %s\n", app)
	return 0
}

// LinkStatus says whether a link would work; 0 only when ours handles them.
func LinkStatus(stdout io.Writer) int {
	app := LinkAppPath()
	handler := URLHandlerApp()
	if handler == "" {
		fmt.Fprintln(stdout, "nothing handles ccs:// links: run ccs link install")
		return 1
	}
	fmt.Fprintf(stdout, "ccs:// links open with %s\n", handler)
	if handler != app {
		fmt.Fprintln(stdout, "that isn't ccs's handler: run ccs link install")
		return 1
	}
	fmt.Fprintf(stdout, "which runs %s\n", LinkPlistValue(app, LinkTargetKey))
	return 0
}

// LaunchOpts says what to start: a brief (the first prompt), or a session to
// resume, under a name, in a folder.
type LaunchOpts struct {
	codexMarker              string
	codexSince               time.Time
	Name, Brief, Resume, Cwd string
	Codex, Agy               bool
	Cloud                    bool             // a cloud session on claude.ai (LaunchCloud), not a local one
	SessionID                string           // claude's id for a new session, known before it starts
	Focus                    bool             // bring its tab to the front: it needs an answer there
	Wait                     time.Duration    // how long it may take to start; launchWait if zero
	DiscoverTmux             bool             // MCP may lack terminal environment variables
	InPlace                  bool             // no tab: replace this process with it
	NoPreamble               bool             // the brief as given, without PreamblePath's text before it
	NoHandback               bool             // a cloud launch that doesn't hand back to its parent (LaunchCloud's handbackText)
	OnTab                    func(tty string) // called once the tab is open, before the wait for the session
	RecordParent             bool             // note the calling session as its parent (launch_session, ccs launch; never a restart)
	// OnWarning is called, before the tab opens, with what is to be
	// said of the size of its parent's tree (capWarning), if anything:
	// for a caller that answers before LaunchSession returns.
	OnWarning func(string)
	// Force resumes Resume even while a live process already holds it
	// (ResumeHolder): two processes then write one transcript.
	Force bool
	// Account starts a Claude Code session on that claude.ai account,
	// through `cswap run <account> --` (a slot number or alias; an email only
	// one slot has becomes its number). With none, a resume included, it is
	// on the login plain claude uses.
	Account string
	cswap   string // cswap's path, set by LaunchSession when Account is
	// RemoteControl starts a Claude Code session with Remote Control on
	// under its name (state.RemoteControlArgs), whatever ^T V says: a
	// restart of a session that had it on.
	RemoteControl bool
	// agyTrust is state.AgyTrustArgs for an agy launch's folder, set by
	// LaunchSession once the folder is checked: the --settings that answers
	// agy's folder-trust question when the folder is under agy_trusted_roots.
	agyTrust []string
}

// PreamblePath is the text every new session's brief starts with, when the
// file exists: the rules each brief would otherwise repeat.
func PreamblePath() string {
	return filepath.Join(filepath.Dir(state.SettingsPath), "launch-preamble.md")
}

// CloudPreamblePath is the text a cloud session's brief (LaunchCloud)
// starts with in PreamblePath's place, when the file exists: a session on
// claude.ai has no local tabs, worktrees or ccs, so the local rules are
// wrong for it. Without it a cloud launch takes PreamblePath as before.
func CloudPreamblePath() string {
	return filepath.Join(filepath.Dir(state.SettingsPath), "cloud-preamble.md")
}

// preambleFor is the preamble file o's brief starts with: CloudPreamblePath
// for a cloud launch when that file exists, else PreamblePath.
func preambleFor(o LaunchOpts) string {
	if o.Cloud {
		if _, err := os.Stat(CloudPreamblePath()); err == nil {
			return CloudPreamblePath()
		}
	}
	return PreamblePath()
}

// withPreamble is a new session's brief after PreamblePath's text. A resumed
// session's prompt, an empty brief and NoPreamble are left as they are.
// briefText is the brief file's text: withPreamble, with a newline first
// when it starts with '-'. The brief is a positional argument after
// claude's (or codex's) options, so text starting with a dash would be read
// as an option (a brief of --dangerously-skip-permissions turning that on);
// a newline first keeps it a prompt, whoever sent it.
func briefText(o LaunchOpts) string {
	b := withPreamble(o)
	if strings.HasPrefix(b, "-") {
		return "\n" + b
	}
	return b
}

func withPreamble(o LaunchOpts) string {
	if o.NoPreamble || o.Resume != "" || o.Brief == "" {
		return o.Brief
	}
	pre, err := os.ReadFile(preambleFor(o))
	if p := strings.TrimSpace(string(pre)); err == nil && p != "" {
		return p + "\n\n" + o.Brief
	}
	return o.Brief
}

// startingFile records the tab a launch typed its launcher into, for as long
// as nothing says the session is up: a second launch of the name is refused
// while that tab still runs it.
const startingFile = "starting"

// startingOn is the tty a launch of name is still starting on, "" if none: the
// tab recorded by the launch runs this name's own launcher (or the claude,
// codex or agy it execs for this launch: LauncherRunning reads each process's
// command line, never only that the tty is busy), and no session has
// registered from that tab yet. A session that did register is Named's to
// find; a tab since reused by another session, or left with nothing on it,
// isn't this name's: its marker is stale, so it is removed and logged.
func startingOn(name string) string {
	return startingOnWith(name, registeredTTYs)
}

// registeredTTYs is the ttys of every running session that has registered
// (Claude Code's session files; Codex and agy have none to wait for).
func registeredTTYs() map[string]bool {
	ttys := map[string]bool{}
	for _, s := range ScanSessions(nil) {
		if !s.Codex && !s.Agy {
			if tty := proc.TTYOf(s.PID); tty != "" {
				ttys[tty] = true
			}
		}
	}
	return ttys
}

// StartingTab is a tab a launch of Name typed its launcher into that still
// runs it, with no session registered from it yet: claude is most likely
// stopped at a question in that tab (folder trust, say) before it writes its
// session file. Since is when the launch typed it. A resume still starting
// (ResumesStarting, through WithResumes) is one too, with SessionID the
// session it resumes and Since its process's start; a launch that resumes
// (ccs restart) carries its SessionID as well.
type StartingTab struct {
	Name      string
	SessionID string // the session a resume resumes, "" for a new launch
	PID       int    // with SessionID: the resume's process (ResumeStart.PID)
	Kind      string // the agent its launcher starts: claude, codex or agy
	TTY       string
	Cwd       string // the folder its launcher starts in, "" if it doesn't say
	Since     time.Time
}

// launchCwd is the folder the launcher in dir starts in, from the first
// line launchScript writes ("cd '<folder>' || exit 1"), "" when there's
// none.
func launchCwd(dir string) string {
	b, _ := os.ReadFile(filepath.Join(dir, "launch.sh"))
	for _, line := range strings.Split(string(b), "\n") {
		rest, ok := strings.CutPrefix(line, "cd ")
		if !ok {
			continue
		}
		quoted := strings.TrimSuffix(rest, " || exit 1")
		if len(quoted) < 2 || quoted[0] != '\'' || quoted[len(quoted)-1] != '\'' {
			return ""
		}
		return strings.ReplaceAll(quoted[1:len(quoted)-1], `'\''`, "'")
	}
	return ""
}

// launchKind is the agent the launcher in dir starts, from the program its
// last exec line runs: codex, agy, else claude (claude itself or cswap run).
func launchKind(dir string) string {
	b, _ := os.ReadFile(filepath.Join(dir, "launch.sh"))
	kind := "claude"
	for _, line := range strings.Split(string(b), "\n") {
		rest, ok := strings.CutPrefix(line, "exec ")
		if !ok {
			continue
		}
		prog, _, _ := strings.Cut(rest, " ")
		switch filepath.Base(strings.Trim(prog, "'")) {
		case "codex":
			kind = transcript.KindCodex
		case "agy":
			kind = transcript.KindAgy
		default:
			kind = "claude"
		}
	}
	return kind
}

// StartingGrace is how long a launch is given to register before a tab
// still starting counts as stuck: LaunchSession waits LaunchWait for it.
var StartingGrace = 30 * time.Second

// Stuck: it has been starting past StartingGrace.
func (s StartingTab) Stuck(now time.Time) bool { return state.AwakeFor(s.Since, now, StartingGrace) }

// StartingTabs is every launch still starting (startingOn), by name, and
// every resume still starting in a tab (ResumesStarting: Enter in the list,
// a parent it resumed, ^X R or ccs restart), by session id (WithResumes).
// One scan of the running sessions serves every name.
func StartingTabs() []StartingTab {
	return WithResumes(startingTabs(registeredTTYs), ResumesStarting())
}

// StartingTabsIn is StartingTabs against a scan the caller already has
// (ScanSessions), so the list's live tick doesn't scan twice, with each
// session's tty from one process listing (proc.PsAll) rather than a ps a
// session.
func StartingTabsIn(scanned map[string]LiveSession) []StartingTab {
	return startingTabs(func() map[string]bool {
		pids := map[string]bool{}
		for _, s := range scanned {
			if !s.Codex && !s.Agy {
				pids[strconv.Itoa(s.PID)] = true
			}
		}
		ttys := map[string]bool{}
		out, _ := proc.PsAll()
		for _, line := range strings.Split(out, "\n") {
			f := strings.Fields(line)
			if len(f) >= 2 && pids[f[0]] && f[1] != "??" {
				ttys["/dev/"+f[1]] = true
			}
		}
		return ttys
	})
}

// startingTabs is StartingTabs; scan gives the registered sessions' ttys,
// asked only once a marker is found.
func startingTabs(scan func() map[string]bool) []StartingTab {
	entries, err := os.ReadDir(state.LaunchDir())
	if err != nil {
		return nil
	}
	var ttys map[string]bool
	registered := func() map[string]bool {
		if ttys == nil {
			ttys = scan()
		}
		return ttys
	}
	var out []StartingTab
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || !state.SessionName.MatchString(name) {
			continue
		}
		marker := filepath.Join(state.LaunchDir(), name, startingFile)
		info, err := os.Stat(marker)
		if err != nil {
			continue
		}
		if tty := startingOnWith(name, registered); tty != "" {
			dir := filepath.Join(state.LaunchDir(), name)
			out = append(out, StartingTab{Name: name, Kind: launchKind(dir), TTY: tty, Cwd: launchCwd(dir), Since: info.ModTime()})
		}
	}
	return out
}

// StuckText says that name's launch hasn't registered a session yet, for
// anything that looked for it running and found only its tab.
func StuckText(name, tty string) string {
	return fmt.Sprintf("%s hasn't registered a session yet: its tab (%s) is still starting, most likely stopped at a question such as folder trust or, for a resume, whether to continue a session that belongs to another account. Answer it in its tab", name, tty)
}

// errStarting is the error for acting on name, which isn't running but
// whose launch is still starting on tty.
func errStarting(name, tty string) error {
	return errors.New(StuckText(name, tty) + ", then try again")
}

func startingOnWith(name string, registered func() map[string]bool) string {
	dir := filepath.Join(state.LaunchDir(), name)
	marker := filepath.Join(dir, startingFile)
	b, err := os.ReadFile(marker)
	tty := strings.TrimSpace(string(b))
	if err != nil {
		return ""
	}
	stale := func(why string) string {
		os.Remove(marker)
		state.LogActivity("launch %s: dropped a stale starting marker (%s): %s", name, tty, why)
		return ""
	}
	if tty == "" {
		return stale("it names no tab")
	}
	if !LauncherRunning(tty, filepath.Join(dir, "launch.sh")) {
		return stale("nothing on that tab runs this name's launcher or the agent it started")
	}
	if registered()[tty] {
		return stale("a session has registered from that tab")
	}
	return tty
}

// LaunchWait is how long launch waits for the session to show up, and
// CloseWait how long close waits for its process to exit after SIGTERM
// before SIGKILL.
var (
	LaunchWait = 20 * time.Second
	CloseWait  = 30 * time.Second
)

// LookBin finds claude or codex (ccs isn't a shell, so no alias or function
// stands in the way). Stubbed in tests.
var LookBin = exec.LookPath

// launchScript is the launcher a new tab runs: a login zsh, so PATH and
// CCS_CLAUDE_ARGS are the user's; the secrets file the user's claude()
// wrapper sources; then claude with the brief first, since --channels (in
// CCS_CLAUDE_ARGS) takes every word after it as a channel.
func launchScript(o LaunchOpts, bin, dir string) string {
	var b strings.Builder
	b.WriteString("#!/bin/zsh -l\n")
	b.WriteString("cd " + proc.ShellQuote(o.Cwd) + " || exit 1\n")
	brief := `"$(cat ` + proc.ShellQuote(filepath.Join(dir, "brief.md")) + `)"`
	if o.Codex {
		args := []string{proc.ShellQuote(bin)}
		if o.Resume != "" {
			args = append(args, "resume", proc.ShellQuote(o.Resume))
		}
		// Its launch folder first among the writable ones: Named finds it by
		// that. A resume can't take --add-dir, so it gets them as
		// writable_roots (CodexResumeSandboxArgs).
		flags := transcript.CodexSandboxArgs(dir)
		if o.codexMarker != "" {
			flags = append(flags, "--add-dir", o.codexMarker)
		}
		if o.Resume != "" {
			flags = transcript.CodexResumeSandboxArgs(dir)
		}
		for i, a := range flags {
			if (i > 0 && flags[i-1] == "--add-dir") || strings.HasPrefix(a, transcript.CodexWritableRootsKey+"=") || strings.ContainsRune(a, '"') { // the folders and quoted values; the flags themselves are plain words
				a = proc.ShellQuote(a)
			}
			args = append(args, a)
		}
		if o.Brief != "" {
			args = append(args, brief)
		}
		b.WriteString("exec " + strings.Join(args, " ") + "\n")
		return b.String()
	}
	if o.Agy {
		args := []string{proc.ShellQuote(bin)}
		if o.Resume != "" {
			args = append(args, "--conversation", proc.ShellQuote(o.Resume))
		}
		// Its launch folder first among the added dirs: Named and
		// AgyLaunchName find it by that.
		args = append(args, "--add-dir", proc.ShellQuote(dir), "--add-dir", proc.ShellQuote(filepath.Dir(state.SettingsPath)))
		for _, a := range o.agyTrust {
			args = append(args, proc.ShellQuote(a))
		}
		if o.Brief != "" {
			args = append(args, "--prompt-interactive", brief)
		}
		args = append(args, "${=CCS_AGY_ARGS}")
		b.WriteString("exec " + strings.Join(args, " ") + "\n")
		return b.String()
	}
	b.WriteString("[ -f ~/.claude.secret ] && source ~/.claude.secret\n")
	args := []string{proc.ShellQuote(bin)}
	if o.Account != "" && o.cswap != "" {
		// cswap execs claude (found on PATH) with the account's profile as
		// CLAUDE_CONFIG_DIR; everything after -- is claude's.
		args = []string{proc.ShellQuote(o.cswap), "run", proc.ShellQuote(o.Account), "--"}
	}
	if o.Resume != "" {
		args = append(args, "--resume", proc.ShellQuote(o.Resume))
	}
	if o.SessionID != "" {
		args = append(args, "--session-id", proc.ShellQuote(o.SessionID))
	}
	if o.Brief != "" {
		args = append(args, brief)
	}
	args = append(args, "--name", proc.ShellQuote(o.Name))
	for _, a := range state.RemoteControlArgs(o.Name, o.RemoteControl) {
		args = append(args, proc.ShellQuote(a))
	}
	args = append(args, "${=CCS_CLAUDE_ARGS}")
	b.WriteString("exec " + strings.Join(args, " ") + "\n")
	return b.String()
}

// Launched is a session launch started: its process and terminal, and a
// Codex session's thread.
type Launched struct {
	PID    int
	TTY    string
	thread string
	agy    bool
	// Starting: the wait ran out with its tab still running the launcher and
	// no session registered, as when claude asks whether to trust the folder.
	// Not a failure: the session shows up once that's answered.
	Starting bool
	Script   string // the launcher, with Starting
	// Untrusted is the Claude Code config that doesn't mark the launch's
	// folder (or any folder above it) as trusted, "" when it does or can't
	// be read (ClaudeTrusts): its tab then waits on the folder-trust
	// question.
	Untrusted string
	// Asks is what a resume's tab most likely asks (ResumeAsks).
	Asks StartQuestion
	// Warning is that it took its parent's tree over the depth limit, or its
	// parent past the suggested span; "" when neither (capWarning).
	Warning string
}

// Text says what a launch of name came to, for the command, the MCP tool and
// the list, with its warning on a line of its own.
func (l Launched) Text(name string) string {
	if l.Warning != "" {
		return l.outcome(name) + "\n" + l.Warning
	}
	return l.outcome(name)
}

func (l Launched) outcome(name string) string {
	switch {
	case l.Starting:
		if l.Untrusted != "" {
			return fmt.Sprintf("%s is still starting on %s (launcher %s): its folder isn't trusted in Claude Code's config (%s), so its tab waits on the folder-trust question until you answer it there. Don't launch it again; it is running once ccs sessions lists it", name, l.TTY, l.Script, l.Untrusted)
		}
		return fmt.Sprintf("%s is still starting on %s (launcher %s): no session has registered yet, so %s may be waiting in that tab. Don't launch it again; it is running once ccs sessions lists it", name, l.TTY, l.Script, l.Asks)
	case l.thread != "" && l.agy:
		return fmt.Sprintf("launched %s: pid %d, %s, agy conversation %s", name, l.PID, l.TTY, l.thread)
	case l.thread != "":
		return fmt.Sprintf("launched %s: pid %d, %s, codex thread %s", name, l.PID, l.TTY, l.thread)
	}
	return fmt.Sprintf("launched %s: pid %d, %s", name, l.PID, l.TTY)
}

// ResumableKind reports whether id has a transcript to resume for kind.
func ResumableKind(id, kind string) bool {
	switch kind {
	case transcript.KindCodex:
		return transcript.CodexRollout(id) != ""
	case transcript.KindAgy:
		return transcript.AgyTranscript(id) != ""
	}
	if strings.ContainsAny(id, `/\*?[`) {
		return false
	}
	return transcript.TranscriptPath(id) != ""
}

// Resumable: id has a transcript to resume, a Claude Code session under
// the projects folder or, with codex, a Codex thread's rollout.
func Resumable(id string, codex bool) bool {
	if codex {
		return ResumableKind(id, transcript.KindCodex)
	}
	return ResumableKind(id, "")
}

// LaunchSession starts o in a new iTerm tab and waits until it's running.
func LaunchSession(o LaunchOpts) (Launched, error) {
	warning, tell := "", o.OnWarning
	o.OnWarning = func(w string) {
		warning = w
		if tell != nil {
			tell(w)
		}
	}
	l, err := launchSession(o)
	l.Warning = warning
	// The parent was recorded by name before the tab opened (launchSession);
	// now that the child's pid is known, fill in its session id.
	if err == nil && o.RecordParent && !o.InPlace && l.PID > 0 {
		if o.Codex {
			recordLaunchParentID(o.Name, l.PID, l.thread)
		} else {
			recordLaunchParent(o.Name, l.PID)
		}
	}
	return l, err
}

func launchSession(o LaunchOpts) (Launched, error) {
	if o.Cloud {
		return Launched{}, errors.New("a cloud session starts through LaunchCloud")
	}
	if o.Codex && o.Agy {
		return Launched{}, errors.New("pick one of --codex or --agy, not both")
	}
	if !state.SessionName.MatchString(o.Name) {
		return Launched{}, fmt.Errorf("name %q: use letters, digits, '.', '_' and '-' (at most 64)", o.Name)
	}
	if o.Brief == "" && o.Resume == "" {
		return Launched{}, errors.New("give a brief or a session to resume")
	}
	if o.Resume != "" && !proc.ShellSafe(o.Resume) {
		return Launched{}, fmt.Errorf("bad session id %q", o.Resume)
	}
	resumeKind := ""
	if o.Codex {
		resumeKind = transcript.KindCodex
	} else if o.Agy {
		resumeKind = transcript.KindAgy
	}
	if o.Resume != "" && !ResumableKind(o.Resume, resumeKind) {
		kind := "Claude Code session"
		if o.Codex {
			kind = "Codex thread"
		} else if o.Agy {
			kind = "agy conversation"
		}
		return Launched{}, fmt.Errorf("no %s %q to resume", kind, o.Resume)
	}
	if o.Resume != "" {
		if h, held := ResumeHolder(o.Resume, resumeKind); held {
			if !o.Force {
				return Launched{}, fmt.Errorf("%s", h.errText(o.Resume, true))
			}
			state.LogActivity("launch %s: resuming %s with --force although pid %d holds it (%s)", o.Name, o.Resume, h.PID, h.How)
		}
	}
	if o.Account != "" && !o.Codex && !o.Agy {
		acct, err := resolveAccountName(o.Account) // an email several slots share is refused
		if err != nil {
			return Launched{}, err
		}
		o.Account = acct
	}
	if err := checkAccount(o); err != nil {
		return Launched{}, err
	}
	if o.Account != "" {
		o.cswap, _ = LookCswap()
		state.LogActivity("launch %s: on account %s, through cswap run", o.Name, o.Account)
	}
	if o.Cwd == "" {
		o.Cwd, _ = os.Getwd()
	}
	if abs, err := filepath.Abs(o.Cwd); err == nil {
		o.Cwd = abs
	}
	if info, err := os.Stat(o.Cwd); err != nil || !info.IsDir() {
		return Launched{}, fmt.Errorf("no folder %s", o.Cwd)
	}
	if !proc.ShellSafe(o.Cwd) {
		return Launched{}, fmt.Errorf("folder %q can't go into a shell command", o.Cwd)
	}
	openTab, tabErr := launchOpener(o)
	if tabErr != nil {
		return Launched{}, tabErr
	}
	if err := CheckLaunchShell(); err != nil {
		return Launched{}, err
	}
	if pids, err := Named(o.Name); err != nil {
		return Launched{}, err
	} else if len(pids) > 0 {
		return Launched{}, fmt.Errorf("a session named %s is already running (pid %d)", o.Name, pids[0])
	}
	if tty := startingOn(o.Name); tty != "" && !o.InPlace {
		return Launched{}, fmt.Errorf("a session named %s is still starting on %s: answer what its tab asks (a folder-trust question, perhaps), or close that tab first", o.Name, tty)
	}
	if o.Agy {
		if args, root := state.AgyTrustArgs(o.Cwd); args != nil {
			o.agyTrust = args
			state.LogActivity("launch %s: trusting %s for agy, under agy_trusted_roots entry %s", o.Name, o.Cwd, root)
		}
	}
	binName := "claude"
	if o.Codex {
		binName = "codex"
	} else if o.Agy {
		binName = "agy"
	}
	bin, err := LookBin(binName)
	if err != nil {
		return Launched{}, fmt.Errorf("%s isn't installed: %v", binName, err)
	}
	dir := filepath.Join(state.LaunchDir(), o.Name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Launched{}, err
	}
	if err := os.WriteFile(filepath.Join(dir, "brief.md"), []byte(briefText(o)), 0o600); err != nil {
		return Launched{}, err
	}
	// agy records only its --add-dir folders as a conversation's workspaces,
	// never the folder it runs in: transcript.AgyPrimaryCwd reads it here.
	if err := os.WriteFile(filepath.Join(dir, transcript.LaunchCwdFile), []byte(o.Cwd), 0o600); err != nil {
		return Launched{}, err
	}
	if o.Codex && o.Resume == "" {
		// A separate root survives workspace root normalisation. Keep it for resumes.
		o.codexSince = time.Now().Truncate(time.Second)
		o.codexMarker, err = os.MkdirTemp(state.LaunchDir(), ".codex-")
		if err != nil {
			return Launched{}, err
		}
	}
	script := filepath.Join(dir, "launch.sh")
	if err := os.WriteFile(script, []byte(launchScript(o, bin, dir)), 0o700); err != nil {
		return Launched{}, err
	}
	if o.InPlace {
		return Launched{}, ExecScript(script)
	}
	// Every refusal is behind us: record the parent now, by name, before the
	// tab opens. A session that starts slower than the wait below (or a
	// caller that gives up first, such as an MCP client's timeout) still
	// nests under its parent once it comes up. If it never comes up, the
	// record names a session that doesn't exist, which is harmless.
	var rec ParentRec
	recorded := false
	if o.RecordParent {
		before, beforeErr := readParents()
		rec, recorded = recordLaunchParent(o.Name, 0)
		if recorded {
			if w := launchCapWarning(o, rec, before, beforeErr); w != "" {
				o.OnWarning(w)
			}
		}
	}
	tty, err := openTab(script)
	if err != nil {
		if recorded && !errors.Is(err, proc.ErrTimedOut) {
			DropParent(o.Name, rec) // no tab opened: nothing will start
		}
		return Launched{}, fmt.Errorf("couldn't open a tab: %v", err)
	}
	if o.Focus {
		FocusTTY(tty, true)
	}
	if o.OnTab != nil {
		o.OnTab(tty)
	}
	starting := filepath.Join(dir, startingFile)
	os.WriteFile(starting, []byte(tty+"\n"), 0o600)
	wait := LaunchWait
	if o.Wait > 0 {
		wait = o.Wait
	}
	deadline := time.Now().Add(wait)
	retypeAt := time.Now().Add(LaunchRetype)
	if !CanOpenTabs() {
		retypeAt = time.Time{}
	}
	for {
		if !retypeAt.IsZero() && time.Now().After(retypeAt) {
			retypeAt = time.Time{}
			// The shell can draw (a "Last login" line) before it reads input,
			// and what was typed then is lost: type it again, once, if
			// nothing on the tab runs the launcher yet.
			if !LauncherRunning(tty, script) {
				state.LogActivity("launch %s: nothing ran the launcher on %s, typing it again", o.Name, tty)
				if err := RetypeLauncher(tty, script); errors.Is(err, ErrTabGone) {
					// Nothing to wait for: what the tab ran has already exited.
					os.Remove(starting)
					state.LogActivity("launch %s: its tab on %s closed by itself: the launcher exited at once", o.Name, tty)
					return Launched{}, launchExitedErr(o, tty, script)
				} else if err != nil {
					state.LogActivity("launch %s: couldn't type it again: %v", o.Name, err)
				}
			}
		}
		pids, _ := Named(o.Name)
		thread := ""
		if o.Agy && o.Resume != "" {
			thread = o.Resume // the thread or conversation it resumes, never a newer one in its roots
		} else if o.Codex {
			if len(pids) == 1 {
				thread = launchedCodex(o, tty, pids[0])
			}
		} else if o.Agy {
			thread = AgyConvFor(o.Name)
		}
		if len(pids) > 0 && (!o.Codex || thread != "") {
			os.Remove(starting)
			return Launched{PID: pids[0], TTY: tty, thread: thread, agy: o.Agy}, nil
		}
		if time.Now().After(deadline) {
			if len(pids) > 0 {
				os.Remove(starting)
				return Launched{PID: pids[0], TTY: tty}, fmt.Errorf("%s started (pid %d) but ccs couldn't verify its Codex thread within %s, so it can't be messaged: see the tab on %s", o.Name, pids[0], wait, tty)
			}
			if LauncherRunning(tty, script) {
				// Up, but not registered: the marker stays, so the name isn't
				// launched twice.
				state.LogActivity("launch %s: still starting on %s after %s", o.Name, tty, wait)
				l := Launched{TTY: tty, Starting: true, Script: script}
				if !o.Codex && !o.Agy && o.Account == "" { // a cswap account keeps its own config
					if cfg := DefaultClaudeJSON(); ClaudeTrusts(cfg, o.Cwd) == TrustNo {
						l.Untrusted = cfg
					}
				}
				if !o.Codex && !o.Agy && o.Resume != "" {
					l.Asks = ResumeAsks(ResumesStarting()[o.Resume].PID, transcript.Conversation{SessionID: o.Resume}, o.Cwd)
				}
				return l, nil
			}
			os.Remove(starting)
			return Launched{TTY: tty}, fmt.Errorf("%s didn't start within %s: nothing in the tab on %s runs its launcher (%s)", o.Name, wait, tty, script)
		}
		Sleep(250 * time.Millisecond)
	}
}

// launchExitedErr is a launch whose tab closed by itself before a session
// registered: the launcher, or what it execs, exited at once. Through cswap
// run, cswap refusing the account (one it doesn't have, or an email two
// slots share) is the likely cause, and its error went with the tab.
func launchExitedErr(o LaunchOpts, tty, script string) error {
	if o.Account != "" {
		return fmt.Errorf("%s didn't start: its tab on %s closed by itself, so `cswap run %s` (or the claude it starts) exited at once; run `cswap run %s -- --version` in a terminal to see why", o.Name, tty, o.Account, proc.ShellQuote(o.Account))
	}
	return fmt.Errorf("%s didn't start: its tab on %s closed by itself, so the launcher exited at once; run %s in a terminal to see why", o.Name, tty, proc.ShellQuote(script))
}

// LaunchRetype is how long after typing the launcher ccs checks that
// something on the tab runs it.
var LaunchRetype = 4 * time.Second

// LauncherRunning: a process on tty runs the launcher, or the claude, codex
// or agy it execs for this launch (through cswap run, for a launch with an
// account). Any other claude on the tty, or a shell, is not it.
var LauncherRunning = func(tty, script string) bool {
	proc.Fresh() // it was typed moments ago: a listing from before can't say
	out, err := proc.PsAll()
	if err != nil {
		return true // can't tell: never type into what may be running
	}
	short := strings.TrimPrefix(tty, "/dev/")
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || f[1] != short {
			continue
		}
		if runsLaunch(f[2:], script) {
			return true
		}
	}
	return false
}

// runsLaunch: a process with command line args runs the launcher script, or
// the agent it execs: claude (or cswap run) with --name set to the launch
// folder's name, or codex or agy with the launch folder as an --add-dir
// (a codex resume: among its writable_roots).
// The launcher's folder is the name's own (state.LaunchDir()/<name>), so
// both are this launch's and no other session's.
func runsLaunch(args []string, script string) bool {
	cmd := strings.Join(args, " ")
	if strings.Contains(cmd, script) {
		return true
	}
	dir := filepath.Dir(script)
	name := filepath.Base(dir)
	bin := filepath.Base(args[0])
	agent := strings.Contains(bin, "claude") || strings.Contains(bin, "cswap") || strings.Contains(bin, "codex") || strings.Contains(bin, "agy") || strings.Contains(bin, "node") || strings.Contains(bin, "bun")
	if !agent {
		return false
	}
	for i := 1; i+1 < len(args); i++ {
		switch {
		case args[i] == "--name" && args[i+1] == name:
			return true
		case args[i] == "--add-dir" && args[i+1] == dir:
			return true
		}
	}
	for _, a := range args[1:] {
		if a == "--name="+name || a == "--add-dir="+dir {
			return true
		}
	}
	return slices.Contains(transcript.CodexWritableIn(args[1:]), dir)
}

// launchMarked: a ps line (arguments unquoted, joined by spaces) names dir
// as a folder it made writable: --add-dir dir, or dir quoted in a codex
// resume's writable_roots (transcript.CodexResumeSandboxArgs).
func launchMarked(cmd, dir string) bool {
	return strings.Contains(cmd+" ", "--add-dir "+dir+" ") ||
		(strings.Contains(cmd, transcript.CodexWritableRootsKey+"=") && strings.Contains(cmd, strconvQuote(dir)))
}

// strconvQuote is dir as CodexWritableRoots writes it.
func strconvQuote(dir string) string {
	b, _ := json.Marshal(dir)
	return string(b)
}

// RetypeLauncher types ctrl-U and the launcher into the iTerm session on tty.
// ErrTabGone when the tab has closed. A tmux window runs the launcher itself,
// so there's nothing to type there.
var RetypeLauncher = retypeLauncher

func retypeLauncher(tty, script string) error {
	if ttyGone(tty) {
		return fmt.Errorf("%w: nothing is on %s any more", ErrTabGone, tty)
	}
	if !mayBeITerm(tty) {
		return fmt.Errorf("%s isn't an iTerm tab, so nothing was typed", tty)
	}
	as := fmt.Sprintf(`tell application "iTerm2"
	repeat with w in windows
		repeat with t in tabs of w
			repeat with s in sessions of t
				if tty of s is %q then
					tell s to write text ((character id 21) & %q)
					return "typed"
				end if
			end repeat
		end repeat
	end repeat
end tell`, tty, proc.ShellQuote(script))
	out, err := proc.RunBounded(5*time.Second, nil, "osascript", "-e", as)
	if err == nil && strings.TrimSpace(string(out)) != "typed" {
		err = fmt.Errorf("%w: no iTerm session on %s", ErrTabGone, tty)
	}
	return err
}

// ErrTabGone: the launch's tab has closed. iTerm closes a tab whose process
// exits, and the launcher execs claude (or cswap run), so a launch that ends
// at once takes its tab with it.
var ErrTabGone = errors.New("its tab closed")

// Sleep is time.Sleep, stubbed in tests.
var Sleep = time.Sleep

// launchShell runs every launcher: launchScript needs zsh's word splitting.
const launchShell = "/bin/zsh"

// CheckLaunchShell says what's wrong before anything is changed or opened, since
// a launcher that can't run only shows up as a session that never starts.
// Stubbed in tests.
var CheckLaunchShell = func() error {
	if _, err := os.Stat(launchShell); err != nil {
		return fmt.Errorf("sessions are started with zsh, and there's none at %s", launchShell)
	}
	return nil
}

// tmuxWindowArgs opens a background window on the launcher, named after the
// session (launchName), printing its tty and window id. Several words, so
// tmux runs them directly: one word would go through a shell, which splits a
// path with a space in it.
func tmuxWindowArgs(script string) []string {
	args := []string{"new-window", "-d", "-P", "-F", "#{pane_tty} #{window_id}"}
	args = append(args, windowNameArgs(launchName(script))...)
	return append(args, launchShell, "-l", script)
}

// launchName is the session name a launcher is for: LaunchSession writes it
// as launch.sh in a folder named after the session.
func launchName(script string) string {
	if filepath.Base(script) != "launch.sh" {
		return ""
	}
	return filepath.Base(filepath.Dir(script))
}

// iTermNameLine is the AppleScript that names the new iTerm session s after
// the session it launches, as tmuxWindowArgs names a tmux window, so a tab
// still waiting on a question shows whose it is; "" with no usable name.
// Claude Code may set its own title later; best effort.
func iTermNameLine(name string) string {
	if !state.SessionName.MatchString(name) {
		return ""
	}
	return fmt.Sprintf("set name of s to %q", name)
}

// CanOpenTabs: launch has somewhere to open a tab.
func CanOpenTabs() bool { return os.Getenv("TMUX") != "" || InITerm() }

// ExecScript replaces this process with a launcher, on the default login
// (a launcher with an account runs cswap, which sets its own). Stubbed in
// tests.
var ExecScript = func(script string) error {
	env, _ := DefaultLoginEnv()
	return syscall.Exec(script, []string{script}, env)
}

// OpenLaunchTab opens a background tmux window running the launcher or, outside
// tmux (an iTerm tab there would land outside the session), an iTerm tab (at
// the end of the strip if iTerm's "new tabs at the end" is on), waits for its
// shell to draw something, then types ctrl-U (any stray input gone) and the
// launcher. The tab that had focus keeps it. Returns the new tab's tty.
var OpenLaunchTab = openLaunchTab

// Keep the selected session local to this launch. MCP calls can overlap.
// list-sessions never starts a server. A session ID avoids name matching
// and a trailing colon leaves the window index up to tmux.
func launchOpener(o LaunchOpts) (func(string) (string, error), error) {
	if o.InPlace || CanOpenTabs() {
		return OpenLaunchTab, nil
	}
	if !o.DiscoverTmux {
		return nil, errors.New("not in iTerm or tmux: launch opens a tab there")
	}
	out, err := TmuxRun("list-sessions", "-F", "#{session_id}")
	if err != nil {
		return nil, fmt.Errorf("not in iTerm or tmux: cannot list tmux sessions: %w", err)
	}
	id := strings.TrimSuffix(out, "\n")
	digits, ok := strings.CutPrefix(id, "$")
	if _, err := strconv.ParseUint(digits, 10, 32); !ok || err != nil {
		return nil, errors.New("not in iTerm or tmux: expected exactly one tmux session")
	}
	return func(script string) (string, error) { return openTmuxLaunch(script, id+":") }, nil
}

func openTmuxLaunch(script, target string) (string, error) {
	args := tmuxWindowArgs(script)
	if target != "" {
		args = append([]string{"new-window", "-t", target}, args[1:]...)
	}
	out, err := TmuxRun(args...)
	tty, id, _ := strings.Cut(strings.TrimSpace(out), " ")
	if err == nil && tty == "" {
		err = errors.New("tmux returned no tty")
	}
	if err == nil {
		keepWindowName(id, launchName(script))
	}
	return tty, err
}

func openLaunchTab(script string) (string, error) {
	if os.Getenv("TMUX") != "" {
		return openTmuxLaunch(script, "")
	}
	as := fmt.Sprintf(`tell application "iTerm2"
	if (count of windows) = 0 then
		create window with default profile
		set s to current session of current window
	else
		tell current window
			set oldTab to current tab
			set newTab to (create tab with default profile)
			set s to current session of newTab
			select oldTab
		end tell
	end if
	repeat 50 times
		if length of (contents of s as text) > 0 then exit repeat
		delay 0.1
	end repeat
	delay 0.3
	%s
	tell s to write text ((character id 21) & %q)
	return tty of s
end tell`, iTermNameLine(launchName(script)), proc.ShellQuote(script))
	out, err := proc.RunBounded(15*time.Second, nil, "osascript", "-e", as)
	tty := strings.TrimSpace(string(out))
	if err == nil && tty == "" {
		err = errors.New("iTerm returned no tty")
	}
	return tty, err
}

// Named is the pids of running sessions called name: claude sessions
// whose session file says so (its pid checked against the file's start
// time), codex and agy TUIs whose thread goes by name (CodexName, AgyName), and codex or agy
// sessions ccs launched (their launch folder on their command line).
func Named(name string) ([]int, error) {
	var pids []int
	for _, s := range ScanSessions(nil) {
		if s.Stat.Name == name {
			pids = append(pids, s.PID)
		}
	}
	// Codex TUIs on a thread that goes by name, by launch folder or Codex's
	// title: one resumed by hand has no launch folder on its command line.
	for id, s := range LiveCodexSessions() {
		if !s.Unverified && !containsInt(pids, s.PID) && CodexName(id) == name {
			pids = append(pids, s.PID)
		}
	}
	for id, s := range LiveAgySessions() { // as Codex: one resumed by hand
		if !s.Unverified && !containsInt(pids, s.PID) && AgyName(id) == name {
			pids = append(pids, s.PID)
		}
	}
	out, err := proc.PsAll()
	if err != nil {
		return pids, nil // claude's sessions are still known
	}
	dir := filepath.Join(state.LaunchDir(), name)
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		cmd := strings.Join(f[2:], " ")
		if (!strings.Contains(cmd, "codex") && !strings.Contains(cmd, "agy")) || !launchMarked(cmd, dir) {
			continue
		}
		if pid, err := strconv.Atoi(f[0]); err == nil && !containsInt(pids, pid) {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

func containsInt(s []int, v int) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// CloseByName closes the one running session called name.
func CloseByName(name string) (string, error) { return CloseByNameID(name, "") }

// SameSession refuses unless pid is still session id (when id is set): a
// caller that chose a session by id, such as ccs serve's page, must never
// stop another that has taken its name since.
func SameSession(name string, pid int, id string) error {
	if id == "" {
		return nil
	}
	got, err := IdentityOf(pid)
	if err != nil || got != id {
		return fmt.Errorf("%s (pid %d) isn't session %s any more: nothing was stopped", name, pid, id)
	}
	return nil
}

// IdentityOf is the session pid runs now: its session file's id (read a
// few times, since a file caught mid-rewrite reads short), else for a Codex
// session the thread a fresh look (never the cached one) ties to pid.
func IdentityOf(pid int) (string, error) {
	var err error
	for try := 0; try < 3; try++ {
		var f SessionFile
		if f, err = ReadSessionFile(pid); err == nil && f.SessionID != "" {
			return f.SessionID, nil
		}
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		Sleep(50 * time.Millisecond)
	}
	if errors.Is(err, fs.ErrNotExist) {
		CodexLiveCache.Lock()
		CodexLiveCache.Out = nil
		CodexLiveCache.Unlock()
		for id, ls := range LiveCodexSessions() {
			if ls.PID == pid {
				return id, nil
			}
		}
		AgyLiveCache.Lock()
		AgyLiveCache.Out = nil
		AgyLiveCache.Unlock()
		for id, ls := range LiveAgySessions() {
			if ls.PID == pid {
				return id, nil
			}
		}
		return "", fmt.Errorf("pid %d runs no session ccs can name", pid)
	}
	return "", fmt.Errorf("couldn't read pid %d's session file: %v", pid, err)
}

// CloseByNameID is CloseByName, refused unless the session is still id
// (SameSession).
func CloseByNameID(name, id string) (string, error) {
	return CloseProcess{}.closeNamed(name, id)
}

func (p CloseProcess) closeNamed(name, id string) (string, error) {
	pids, err := Named(name)
	if err != nil {
		return "", err
	}
	switch len(pids) {
	case 0:
		return "", notRunning(name)
	case 1:
	default:
		return "", fmt.Errorf("%d running sessions are named %s (pids %v): close one by hand", len(pids), name, pids)
	}
	if id == "" { // ccs close by name: the session it is now, checked again just before the stop
		got, err := IdentityOf(pids[0])
		if err != nil {
			return "", fmt.Errorf("%s (pid %d): %v: nothing was stopped", name, pids[0], err)
		}
		id = got
	}
	return CloseChecked(name, pids[0], id, func() error { return p.check(pids[0]) })
}

// CloseSession stops pid (SIGTERM, as quitting does), confirms it exited,
// then closes its tab, looked up before the signal (FindTab): the tmux pane,
// or the iTerm session on its tty, one osascript call per tab (closing
// several in one loop shifts the indexes).
// Stopping first means iTerm never asks whether to close a running job.
// id is the session the caller means to stop (a Codex session's thread):
// it's checked against what pid runs immediately before the signal, and
// anything else (another session, or one that can't be read) stops nothing.
// A process still there CloseWait after SIGTERM is checked again (killCheck)
// and sent SIGKILL, then given KillWait to go. Once it's signalled, the
// session is marked closed (markClosed), so the open-sessions record never
// offers it for reopening after a restart, even if it couldn't be stopped.
// Each step goes to the activity log.
func CloseSession(name string, pid int, id string) (string, error) {
	return CloseChecked(name, pid, id, nil)
}

// CloseChecked lets an automatic close veto the signal after identity verification.
func CloseChecked(name string, pid int, id string, check func() error) (string, error) {
	return closeChecked(name, pid, id, check, false, nil)
}
func closeChecked(name string, pid int, id string, check func() error, restarting bool, snapshot func(time.Time)) (string, error) {
	tty := proc.TTYOf(pid)
	if tty == "" {
		return "", fmt.Errorf("%s (pid %d) has no terminal: an app or claude --bg started it, close it there", name, pid)
	}
	if id == "" {
		return "", fmt.Errorf("%s (pid %d): which session it should be isn't known, so nothing was stopped", name, pid)
	}
	tab := FindTab(tty)   // now: once the session has gone, its pane may have too
	start := startOf(pid) // the process checked: a pid recycled later is never it
	// Read potentially large transcripts before the final identity check.
	if snapshot != nil {
		snapshot(start)
	}
	if err := SameSession(name, pid, id); err != nil {
		return "", err
	}
	if check != nil {
		if err := check(); err != nil {
			return "", err
		}
	}
	err := proc.SignalPID(pid, syscall.SIGTERM)
	markClosed(name, id, pid) // whatever comes of it, it isn't to be reopened
	if err != nil && !errors.Is(err, syscall.ESRCH) {
		state.LogActivity("close %s: SIGTERM to pid %d failed: %v", name, pid, err)
		return "", fmt.Errorf("couldn't stop %s (pid %d): %v", name, pid, err)
	}
	state.LogActivity("close %s: sent SIGTERM to pid %d, waiting up to %s", name, pid, CloseWait)
	if !waitGone(pid, start, CloseWait) {
		state.LogActivity("close %s: pid %d still running %s after SIGTERM", name, pid, CloseWait)
		if err := killCheck(pid, id, start); err != nil {
			state.LogActivity("close %s: no SIGKILL: %v", name, err)
			return "", fmt.Errorf("%s (pid %d) still running %s after SIGTERM, and %v, so it wasn't killed; its tab on %s is left open", name, pid, CloseWait, err, tty)
		}
		if err := proc.SignalPID(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			state.LogActivity("close %s: SIGKILL to pid %d failed: %v", name, pid, err)
			return "", fmt.Errorf("%s (pid %d) still running %s after SIGTERM, and SIGKILL failed: %v; its tab on %s is left open", name, pid, CloseWait, err, tty)
		}
		state.LogActivity("close %s: sent SIGKILL to pid %d", name, pid)
		if !waitGone(pid, start, KillWait) {
			state.LogActivity("close %s: pid %d still running %s after SIGKILL", name, pid, KillWait)
			return "", fmt.Errorf("%s (pid %d) still running %s after SIGKILL; its tab on %s is left open", name, pid, KillWait, tty)
		}
		state.LogActivity("close %s: pid %d gone after SIGKILL", name, pid)
	} else {
		state.LogActivity("close %s: pid %d exited", name, pid)
	}
	if !restarting {
		DropEvents(id)
	}
	if closed := CloseTab(tab); closed != TabClosed {
		if closed == TabGone || TTYEmptied(tty) {
			state.LogActivity("close %s: its tab on %s closed itself", name, tty)
			return fmt.Sprintf("closed %s (pid %d, %s; its tab closed itself)", name, pid, tty), nil
		}
		// The stop was verified above. A shell may still own the tab,
		// or the tty listing may have failed. Report that separately so
		// the caller can still complete an authorised handover.
		state.LogActivity("close %s: could not confirm tab closure on %s", name, tty)
		return fmt.Sprintf("stopped %s (pid %d). Warning: could not confirm tab closure on %s", name, pid, tty), nil
	}
	state.LogActivity("close %s: closed its tab on %s", name, tty)
	return fmt.Sprintf("closed %s (pid %d, %s)", name, pid, tty), nil
}

// KillWait is how long close waits for a process to go after SIGKILL.
var KillWait = 5 * time.Second

// startOf is pid's start time, zero when it can't be read.
func startOf(pid int) time.Time {
	return proc.ProcessStartTimes(map[string]int{strconv.Itoa(pid): pid})[pid]
}

// gone reports that the process close signalled has exited: pid isn't
// running, or runs a process started at another time (pid recycled).
func gone(pid int, start time.Time) bool {
	if !proc.PIDAlive(pid) {
		return true
	}
	if start.IsZero() {
		return false
	}
	now := startOf(pid)
	return !now.IsZero() && !now.Equal(start)
}

// waitGone waits up to d for gone.
func waitGone(pid int, start time.Time, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for !gone(pid, start) {
		if time.Now().After(deadline) {
			return false
		}
		Sleep(100 * time.Millisecond)
	}
	return true
}

// killCheck allows SIGKILL only to the process SIGTERM went to: pid must
// still run session id (IdentityOf), or, when that can't be read (claude
// removes its session file as it shuts down), still be the very process
// that was checked and signalled, by its start time. Another session, a
// changed start time, or neither readable refuses.
func killCheck(pid int, id string, start time.Time) error {
	now := startOf(pid)
	same := !start.IsZero() && now.Equal(start)
	if !start.IsZero() && !now.IsZero() && !same {
		return fmt.Errorf("pid %d is another process now", pid)
	}
	got, err := IdentityOf(pid)
	switch {
	case err == nil && got == id:
		return nil
	case err == nil:
		return fmt.Errorf("pid %d runs another session now (%s)", pid, got)
	case same:
		return nil // its session file went in the shutdown: the same process still
	default:
		return fmt.Errorf("which session pid %d runs can't be told: %v", pid, err)
	}
}

// TabGoneWait is how long TTYEmptied waits for the last process on a tty
// (the login that ran the session's shell) to follow the session out.
var TabGoneWait = 2 * time.Second

// TTYEmptied reports that nothing runs on tty any more, so the tab CloseTab
// couldn't find went with the session: claude exec'd in place of the tab's
// shell (a resume opened in a tab), and the terminal closes a tab whose
// process ended. A shell still there means a tab really was missed; a ps
// that fails says nothing, so both are false.
func TTYEmptied(tty string) bool {
	short := strings.TrimPrefix(tty, "/dev/")
	deadline := time.Now().Add(TabGoneWait)
	for {
		proc.Fresh() // waiting for the login to go: each look is a new listing
		out, err := proc.PsAll()
		if err != nil {
			return false
		}
		inUse := false
		for _, line := range strings.Split(out, "\n") {
			if f := strings.Fields(line); len(f) >= 2 && f[1] == short {
				inUse = true
				break
			}
		}
		if !inUse {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		Sleep(100 * time.Millisecond)
	}
}

// RunLaunch is `ccs launch`.
func RunLaunch(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("launch", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var o LaunchOpts
	var briefFile string
	fs.StringVar(&o.Name, "name", "", "the session's name (required)")
	fs.StringVar(&briefFile, "brief", "", "a file whose text is the session's first prompt")
	fs.StringVar(&o.Resume, "resume", "", "a session id to resume instead (or as well)")
	fs.StringVar(&o.Cwd, "cwd", "", "the folder to start in (default: this one)")
	fs.BoolVar(&o.Codex, "codex", false, "start codex instead of claude")
	fs.BoolVar(&o.Agy, "agy", false, "start agy instead of claude")
	fs.BoolVar(&o.Cloud, "cloud", false, "start a Claude Code cloud session (claude --cloud) on claude.ai instead, for the GitHub repo checked out in --cwd; nothing runs locally once it starts")
	fs.BoolVar(&o.NoPreamble, "no-preamble", false, "don't start the brief with the text of "+TildePath(PreamblePath())+" (with --cloud, "+TildePath(CloudPreamblePath())+" when it exists)")
	fs.BoolVar(&o.NoHandback, "no-handback", false, "with --cloud: launch without the hand-back to this session (needed when this session has Remote Control off or there is none)")
	fs.BoolVar(&o.Force, "force", false, "resume --resume's conversation even while a live process already has it open")
	fs.StringVar(&o.Account, "account", "", "the claude.ai account to start it on, through cswap run: a slot number or alias, or an email only one cswap slot has (default, a resume included: the login claude itself uses)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: ccs launch --name <name> (--brief <file> | --resume <id> [--force]) [--codex | --agy | --cloud] [--account <cswap account>] [--cwd <dir>] [--no-preamble] [--no-handback]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return state.ParseExit(err)
	}
	if o.Name == "" || (briefFile == "" && o.Resume == "") || fs.NArg() > 0 {
		fs.Usage()
		return 2
	}
	if briefFile != "" {
		data, err := os.ReadFile(briefFile)
		if err != nil {
			fmt.Fprintln(stderr, "ccs launch:", err)
			return 1
		}
		o.Brief = strings.TrimRight(string(data), "\n")
	}
	o.RecordParent = true
	if o.NoHandback && !o.Cloud {
		fmt.Fprintln(stderr, "ccs launch: --no-handback is for --cloud")
		return 2
	}
	if o.Cloud {
		s, err := LaunchCloud(o)
		if err != nil {
			fmt.Fprintln(stderr, "ccs launch:", err)
			return 1
		}
		fmt.Fprintln(stdout, CloudText(s))
		return 0
	}
	l, err := LaunchSession(o)
	if err != nil {
		fmt.Fprintln(stderr, "ccs launch:", err)
		return 1
	}
	fmt.Fprintln(stdout, l.Text(o.Name))
	return 0
}

// LaunchPrompt is ^X N's one-line box.
func LaunchPrompt(prompt, value string) textinput.Model {
	in := textinput.New()
	in.Prompt = prompt
	in.Width = 60
	in.SetValue(value)
	in.Focus()
	in.Cursor.SetMode(cursor.CursorStatic)
	return in
}

// TildePath is p with the home folder as ~.
func TildePath(p string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(p, home) {
		return "~" + strings.TrimPrefix(p, home)
	}
	return p
}

// SessionStat is what a live session's file says about it right now.
type SessionStat struct {
	Status     string    // "busy", "idle", "waiting" (on the user) or "shell"
	WaitingFor string    // with "waiting": "permission prompt", "input needed"
	Since      time.Time // statusUpdatedAt; zero when the file has none
	Name       string
	Cwd        string // the folder the process runs in, from its session file
	Remote     bool   // Remote Control is on: the file has a bridgeSessionId
	// Pending is a busy Codex or agy session's open tool call (its name),
	// and PendingAt when it began: neither CLI records an approval wait, so
	// GuessApproval works one out from these. Unset for Claude Code, whose
	// session file says waiting itself.
	Pending            string
	PendingAt          time.Time
	ambiguousCodexCall bool          // open without explicit escalation, queue only
	handBack           time.Duration // a Codex script's: how long it runs before Codex answers the call anyway (codexHandBack)
}

// SessionFile is the part of ~/.claude/sessions/<pid>.json ccs uses.
type SessionFile struct {
	SessionID       string `json:"sessionId"`
	Name            string `json:"name"`
	Status          string `json:"status"`
	StatusUpdatedAt int64  `json:"statusUpdatedAt"` // epoch ms
	WaitingFor      string `json:"waitingFor"`
	Socket          string `json:"messagingSocketPath"`
	Cwd             string `json:"cwd"`
	// BridgeSessionID is set while Remote Control is on: claude.ai's id for
	// the session.
	BridgeSessionID string `json:"bridgeSessionId"`
	// Kind is "interactive" or "background" (claude --bg); older Claude
	// Code writes none.
	Kind string `json:"kind"`
	// Entrypoint is how it was started: "cli", "sdk-cli" (claude -p).
	Entrypoint string `json:"entrypoint"`
	// Version is the Claude Code the process runs, such as 2.1.357.
	Version string `json:"version"`
}

// cleaned is f with the text another program wrote cleaned as it enters
// ccs (transcript/ingest.go). The socket path is kept raw: it is dialled,
// not drawn.
func (f SessionFile) cleaned() SessionFile {
	f.Name, f.Status, f.WaitingFor, f.Cwd = transcript.CleanText(f.Name), transcript.CleanText(f.Status), transcript.CleanText(f.WaitingFor), transcript.CleanText(f.Cwd)
	f.Version = transcript.CleanText(f.Version)
	return f
}

func (f SessionFile) Stat() SessionStat {
	f = f.cleaned()
	st := SessionStat{Status: f.Status, WaitingFor: f.WaitingFor, Name: f.Name, Cwd: f.Cwd, Remote: f.BridgeSessionID != ""}
	if f.StatusUpdatedAt > 0 {
		st.Since = time.UnixMilli(f.StatusUpdatedAt)
	}
	return st
}

func ReadSessionFile(pid int) (SessionFile, error) {
	var f SessionFile
	data, err := os.ReadFile(sessionFilePath(pid))
	if err != nil {
		return f, err
	}
	err = json.Unmarshal(data, &f)
	return f.cleaned(), err
}

// ErrNotConnected means the socket couldn't be reached at all, so nothing
// was sent and the terminal fallback is safe.
var ErrNotConnected = errors.New("not connected")

// ErrUnsent means nothing reached the session, so the text goes back to its box.
var ErrUnsent = errors.New("not sent")

// SendEnvelope is sendViaSocket with its own sender name and leading note;
// replyTo gives a return address for receipts (only a process that serves
// them should ask for them).
func SendEnvelope(path, token, sender, note, text string, replyTo bool) (string, error) {
	return sendEnvelope(path, token, sender, note, text, replyTo, "", NewMessageID())
}

// SendWithReceipt uses the ID the caller reserved for the outgoing draft.
// Register before writing, since an acknowledgement can beat CloseWrite.
func SendWithReceipt(path, token, sender, note, text, sessionID, msgID string) error {
	if msgID == "" {
		_, err := SendEnvelope(path, token, sender, note, text, false)
		return err
	}
	_, err := sendEnvelope(path, token, sender, note, text, true, sessionID, msgID)
	return err
}

func sendEnvelope(path, token, sender, note, text string, replyTo bool, sessionID, msgID string) (string, error) {
	conn, err := net.DialTimeout("unix", path, 2*time.Second)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrNotConnected, err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	var out bytes.Buffer
	if token != "" {
		line, _ := json.Marshal(map[string]string{"type": "auth", "token": token})
		out.Write(append(line, '\n'))
	}
	body := strings.ReplaceAll(text, "</cross-session-message>", "</ cross-session-message>")
	msg := map[string]any{
		"type":    "user",
		"message": map[string]string{"role": "user", "content": "<cross-session-message from-name=\"" + sender + "\">\n" + note + body + "\n</cross-session-message>"},
		"msg_id":  msgID,
		"msgV":    1,
	}
	// A return address lets the session send receipts (held, refused…); it
	// only replies to one in its own socket folder.
	if replyTo {
		if inbox := receiptInbox(filepath.Dir(path)); inbox != "" {
			msg["from"] = "uds:" + inbox
			if sessionID != "" {
				SentMsgs.Store(msgID, sessionID)
			}
		}
	}
	line, _ := json.Marshal(msg)
	out.Write(append(line, '\n'))
	if _, err := conn.Write(out.Bytes()); err != nil {
		return msgID, err
	}
	time.Sleep(150 * time.Millisecond) // as Claude Code's own sender does before ending
	if uc, ok := conn.(*net.UnixConn); ok {
		return msgID, uc.CloseWrite()
	}
	return msgID, nil
}

// Delivery receipts. A Claude Code session sends one back, as a
// {"type":"control","action":"peer_message_status"} line, only when a
// message doesn't go straight in: held for approval (bypass-permissions
// sessions), then delivered, denied or expired; refused; or dropped. It
// connects to the "from" address, which must be a .sock in the recipient's
// own socket folder, and checks the listener is the process that sent.
var (
	inboxMu    sync.Mutex
	inboxes    = map[string]net.Listener{}  // socket folder -> ccs's listener there
	SentMsgs   sync.Map                     // msg_id -> SessionID
	ReceiptsCh = make(chan ReceiptMsg, 128) // one grouped drop can settle all tracked sends
)

type ReceiptMsg struct {
	MsgID              string // the exact outgoing message, even for identical drafts
	ID, Status, Reason string // id is the SessionID the message went to
}

// receiptInbox returns ccs's listening socket in dir, starting it on first
// use; "" if it can't (the send then just goes without a return address).
func receiptInbox(dir string) string {
	inboxMu.Lock()
	defer inboxMu.Unlock()
	if l, ok := inboxes[dir]; ok {
		return l.Addr().String()
	}
	path := filepath.Join(dir, fmt.Sprintf("ccs-%d-inbox.sock", os.Getpid()))
	if len(path) > 100 { // unix socket paths are limited to ~104 bytes
		return ""
	}
	reapInboxes(dir)
	os.Remove(path) // our own pid's leftover, if any
	l, err := net.Listen("unix", path)
	if err != nil {
		return ""
	}
	os.Chmod(path, 0o600)
	inboxes[dir] = l
	go serveReceipts(l)
	return path
}

// reapInboxes removes inbox sockets left by ccs processes that have exited.
func reapInboxes(dir string) {
	matches, _ := filepath.Glob(filepath.Join(dir, "ccs-*-inbox.sock"))
	for _, m := range matches {
		var pid int
		if _, err := fmt.Sscanf(filepath.Base(m), "ccs-%d-inbox.sock", &pid); err != nil || pid == os.Getpid() {
			continue
		}
		if syscall.Kill(pid, 0) == syscall.ESRCH {
			os.Remove(m)
		}
	}
}

func serveReceipts(l net.Listener) {
	for {
		conn, err := l.Accept()
		if err != nil {
			return // closed
		}
		go func() {
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(10 * time.Second))
			sc := bufio.NewScanner(conn)
			sc.Buffer(make([]byte, 64<<10), 1<<20)
			for sc.Scan() {
				for _, r := range parseReceipts(sc.Bytes()) {
					select {
					case ReceiptsCh <- r:
					default: // nobody's reading fast enough; the heuristic still covers it
					}
				}
			}
		}()
	}
}

// ParseReceipt reads one line sent to ccs's inbox; anything but a receipt
// for a message ccs sent (an auth line, a reply, an idle notice) is ignored.
func ParseReceipt(line []byte) (ReceiptMsg, bool) {
	receipts := parseReceipts(line)
	if len(receipts) == 0 {
		return ReceiptMsg{}, false
	}
	return receipts[0], true
}

// One dropped notice can name a whole batch. Only a dropped notice
// describes more than its own message.
func parseReceipts(line []byte) []ReceiptMsg {
	var r struct {
		Type, Action, Status, Reason string
		StatusDetail                 string   `json:"status_detail"`
		OrigMsgID                    string   `json:"orig_msg_id"`
		DropReason                   string   `json:"drop_reason"`
		DroppedMsgIDs                []string `json:"dropped_msg_ids"`
	}
	if json.Unmarshal(line, &r) != nil || r.Type != "control" || r.Action != "peer_message_status" {
		return nil
	}
	if r.Status == "expired" && r.StatusDetail == "refused" {
		r.Status = "refused"
	}
	if r.Status == "dropped" && r.DropReason != "" {
		r.Reason = r.DropReason
	}
	switch r.Status {
	case "denied", "expired", "refused", "held", "delivered":
		r.DroppedMsgIDs = nil
	case "dropped":
	default:
		return nil
	}
	var receipts []ReceiptMsg
	seen := map[string]bool{}
	for _, id := range append([]string{r.OrigMsgID}, r.DroppedMsgIDs...) {
		if seen[id] || id == "" {
			continue
		}
		seen[id] = true
		if sid, ok := SentMsgs.Load(id); ok {
			receipts = append(receipts, ReceiptMsg{ID: sid.(string), MsgID: id, Status: r.Status, Reason: transcript.CleanText(r.Reason)})
		}
	}
	return receipts
}

// CloseInboxes stops ccs's receipt sockets and removes their files.
func CloseInboxes() {
	inboxMu.Lock()
	defer inboxMu.Unlock()
	for dir, l := range inboxes {
		l.Close() // Go removes the socket file on Close
		delete(inboxes, dir)
	}
}

// PeerToken reads the recipient's peer token from
// ~/.claude/sessions/<pid>.<sha256(socket path)>.key, "" if there isn't one
// (macOS sessions don't require it by default).
func PeerToken(pid int, socket string) string {
	paths := []string{socket}
	if real, err := filepath.EvalSymlinks(socket); err == nil && real != socket {
		paths = append(paths, real)
	}
	for _, p := range paths {
		sum := sha256.Sum256([]byte(p))
		data, err := os.ReadFile(filepath.Join(filepath.Dir(sessionFilePath(pid)), fmt.Sprintf("%d.%s.key", pid, hex.EncodeToString(sum[:]))))
		if err != nil {
			continue
		}
		var k struct {
			PeerToken string `json:"peerToken"`
		}
		if json.Unmarshal(data, &k) == nil && k.PeerToken != "" {
			return k.PeerToken
		}
	}
	return ""
}

// NewMessageID identifies one outgoing envelope independently of its text.
func NewMessageID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// ExecParentsPath is the record of which session started each one-shot run
// (codex exec, agy -p, claude -p) seen running.
func ExecParentsPath() string {
	return filepath.Join(filepath.Dir(state.MarksPath), "oneshot-parents.json")
}

// codexExecParentsPath is where an older ccs kept them, codex exec's only and
// with no times: read, never written.
func codexExecParentsPath() string {
	return filepath.Join(filepath.Dir(state.MarksPath), "codex-exec-parents.json")
}

// execParent is a one-shot run's starter, and when the run was seen.
type execParent struct {
	Parent string    `json:"parent"`
	At     time.Time `json:"at"`
}

// execParentKeep is how long a run's starter is kept: past the list's default
// window, and short enough that a script looping claude -p can't grow the
// record for good.
const execParentKeep = 90 * 24 * time.Hour

// ExecParents maps a one-shot run's session to the session that started it.
// seen remembers each process already linked (by pid and start), so a long
// run isn't looked up again every tick; starter is who started one whose
// session isn't known yet, since the script between them may exit first.
var ExecParents = struct {
	sync.Mutex
	Loaded  bool
	m       map[string]execParent
	seen    map[string]bool
	starter map[string]string
}{}

func loadExecParents() {
	if ExecParents.Loaded {
		return
	}
	ExecParents.Loaded, ExecParents.m, ExecParents.seen, ExecParents.starter = true, readExecParents(), map[string]bool{}, map[string]string{}
}

// readExecParents is the record as it is on disk.
func readExecParents() map[string]execParent {
	m := map[string]execParent{}
	old := map[string]string{}
	state.ReadRecord(codexExecParentsPath(), &old)
	saved := map[string]execParent{}
	state.ReadRecord(ExecParentsPath(), &saved)
	for id, parent := range old {
		m[id] = execParent{Parent: parent}
	}
	for id, p := range saved {
		m[id] = p
	}
	return m
}

// ExecParentOf is the session that started one-shot run id, "" if it was
// never seen running under one.
func ExecParentOf(id string) string {
	ExecParents.Lock()
	defer ExecParents.Unlock()
	loadExecParents()
	return ExecParents.m[id].Parent
}

// ExecParentNames adds to names (each session's parent, by the child's id:
// ParentNames) the session that started each one-shot run in convs that has
// no launch record, and returns those runs. The list records them (NoteExecs)
// in another process, so the record is read afresh.
func ExecParentNames(names map[string]string, convs []transcript.Conversation, running map[string]string) map[string]bool {
	runs := map[string]bool{}
	starters := readExecParents()
	if len(starters) == 0 {
		return runs
	}
	titles := map[string]string{}
	for _, c := range convs {
		titles[c.SessionID] = c.Title
	}
	for _, c := range convs {
		if p := starters[c.SessionID].Parent; p != "" && names[c.SessionID] == "" {
			names[c.SessionID], runs[c.SessionID] = cmp.Or(running[p], titles[p], p), true
		}
	}
	return runs
}

// codexValueFlags take a value, so the word after one isn't the subcommand.
var codexValueFlags = map[string]bool{
	"-c": true, "--config": true, "--enable": true, "--disable": true, "-p": true, "--profile": true,
	"-m": true, "--model": true, "-s": true, "--sandbox": true, "-a": true, "--ask-for-approval": true,
	"-C": true, "--cd": true, "--add-dir": true, "-i": true, "--image": true, "--remote": true,
	"--remote-auth-token-env": true, "--local-provider": true,
}

// codexExecArgs: a command line that is `codex [options] exec ...`, and the
// folder it works in when -C/--cd says ("" otherwise).
func codexExecArgs(fields []string) (bool, string) {
	for i, f := range fields {
		if b := filepath.Base(f); b != "codex" && b != "codex.js" {
			continue
		}
		cd := ""
		for j := i + 1; j < len(fields); j++ {
			a := fields[j]
			if codexValueFlags[a] && j+1 < len(fields) {
				if a == "-C" || a == "--cd" {
					cd = fields[j+1]
				}
				j++
				continue
			}
			if strings.HasPrefix(a, "-") {
				continue
			}
			return a == "exec" || a == "e", cd
		}
		return false, ""
	}
	return false, ""
}

// A one-shot run (codex exec, agy -p, claude -p) records nothing about who
// started it, so its parent is caught while it runs: on each live tick, one
// whose process descends from a live session's, however many scripts sit
// between, belongs to that session. The link is kept on disk
// (ExecParentsPath), so the run stays nested after it exits and after ccs
// restarts. Runs ccs never saw alive keep the prompt match (findSpawnParent).

// oneShot is a running one-shot run; session gives its session id, "" while
// that isn't known yet.
type oneShot struct {
	pid     int
	start   time.Time
	session func() string
}

func (r oneShot) key() string {
	return strconv.Itoa(r.pid) + " " + r.start.UTC().Format(time.RFC3339)
}

// NoteExecs links the running one-shot runs to the live session whose process
// they descend from, the nearest one. sessions is the live tick's scan.
func NoteExecs(sessions map[string]LiveSession) {
	live := map[int]string{}
	var runs []oneShot
	claudes := map[string]int{}
	for id, s := range sessions {
		if s.Unverified && (s.Codex || s.Agy) { // which session that process has open is a guess
			continue
		}
		live[s.PID] = id
		if s.Entrypoint == "sdk-cli" {
			claudes[id] = s.PID
		}
	}
	if len(live) == 0 {
		return
	}
	if len(claudes) > 0 {
		starts := proc.ProcessStartTimes(claudes)
		for id, pid := range claudes {
			runs = append(runs, oneShot{pid, starts[pid], func() string { return id }})
		}
	}
	for _, p := range transcript.AgyPrintProcs() {
		runs = append(runs, oneShot{p.PID, p.Start, func() string { return p.Conv }})
	}
	codex := !noneRunning("codex")

	ExecParents.Lock()
	loadExecParents()
	runs = slices.DeleteFunc(runs, func(r oneShot) bool {
		// No start time: a recycled pid can't be ruled out.
		return r.start.IsZero() || ExecParents.seen[r.key()]
	})
	ExecParents.Unlock()
	if len(runs) == 0 && !codex {
		return // nothing new: no listing needed
	}
	out, err := proc.PsTree()
	if err != nil {
		return
	}
	parent := map[int]int{}
	folders := map[int]string{} // each codex exec's -C
	pids := map[string]int{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		ppid, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil {
			continue
		}
		parent[pid] = ppid
		if ok, cd := codexExecArgs(f[2:]); codex && ok {
			folders[pid], pids[f[0]] = cd, pid
		}
	}
	if len(pids) > 0 {
		starts := proc.ProcessStartTimes(pids)
		var rollouts []string
		for pid, cd := range folders {
			start := starts[pid]
			if start.IsZero() {
				continue
			}
			runs = append(runs, oneShot{pid, start, func() string {
				if rollouts == nil {
					rollouts = transcript.CodexRollouts()
				}
				return codexExecThread(pid, cd, start, rollouts)
			}})
		}
	}

	ExecParents.Lock()
	defer ExecParents.Unlock()
	added := map[string]execParent{}
	for _, r := range runs {
		key := r.key()
		if ExecParents.seen[key] {
			continue
		}
		starter := ExecParents.starter[key]
		for p, n := parent[r.pid], 0; starter == "" && p > 1 && n < 30; p, n = parent[p], n+1 {
			starter = live[p]
		}
		if starter == "" {
			ExecParents.seen[key] = true // not started by a session
			continue
		}
		id := r.session()
		if id == "" {
			ExecParents.starter[key] = starter // tried again next tick
			continue
		}
		ExecParents.seen[key] = true
		delete(ExecParents.starter, key)
		if id != starter && ExecParents.m[id].Parent != starter {
			added[id] = execParent{starter, time.Now()}
		}
	}
	if len(added) > 0 {
		saveExecParents(added)
	}
}

// codexExecThread is the thread of codex exec process pid, begun at start with
// -C cd ("" for none), "" when it has no rollout yet.
func codexExecThread(pid int, cd string, start time.Time, rollouts []string) string {
	cwd := cd
	if !filepath.IsAbs(cwd) {
		base := transcript.CodexProcCwd(pid)
		if base == "" {
			return ""
		}
		cwd = filepath.Join(base, cwd)
	}
	return execThread(rollouts, cwd, start)
}

// execThread is the exec run's thread: the newest exec rollout in cwd that
// began at or after the process did.
func execThread(rollouts []string, cwd string, start time.Time) string {
	best, bestAt := "", time.Time{}
	for _, p := range rollouts {
		info, err := os.Stat(p)
		if err != nil || info.ModTime().Before(start) {
			continue
		}
		m, ok := transcript.ReadCodexMeta(p)
		if !ok || m.Cwd != cwd || codexSourceName(m.Source) != "exec" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, m.Timestamp)
		if err != nil || at.Before(start.Add(-2*time.Second)) || at.Before(bestAt) {
			continue
		}
		best, bestAt = m.ID, at
	}
	return best
}

// codexSourceName is a session_meta source when it's a plain string ("exec",
// "cli"...), "" for a subagent's object.
func codexSourceName(raw json.RawMessage) string {
	var s string
	json.Unmarshal(raw, &s)
	return s
}

// saveExecParents adds runs to the record, keeping what another ccs added.
// Called with ExecParents held.
func saveExecParents(added map[string]execParent) {
	for id, p := range added {
		ExecParents.m[id] = p
	}
	saved := map[string]execParent{}
	err := state.UpdateRecord(ExecParentsPath(), &saved, func() bool {
		if saved == nil {
			saved = map[string]execParent{}
		}
		for id, p := range added {
			saved[id] = p
		}
		for id, p := range saved {
			if time.Since(p.At) > execParentKeep {
				delete(saved, id)
			}
		}
		return true
	})
	if err != nil {
		state.LogActivity("one-shot runs: couldn't record who started them: %v", err)
	}
}

// CodexIdle is how long a Codex thread nobody launched through ccs still
// counts as live after its transcript was last written: without a process
// to check, an idle session and a closed one look the same.
const CodexIdle = 12 * time.Hour

// CodexThreadName is the title Codex gave thread, "" when it has none.
func CodexThreadName(thread string) string {
	f, err := os.Open(filepath.Join(transcript.CodexHome(), "session_index.jsonl"))
	if err != nil {
		return ""
	}
	defer f.Close()
	name := ""
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var rec struct {
			ID   string `json:"id"`
			Name string `json:"thread_name"`
		}
		if json.Unmarshal(sc.Bytes(), &rec) == nil && rec.ID == thread && rec.Name != "" {
			name = rec.Name // later lines rename it
		}
	}
	return name
}

func launchedCodex(o LaunchOpts, tty string, pid int) string {
	args, err := proc.Argv(pid)
	if err != nil || len(args) < 2 || filepath.Base(args[0]) != "codex" || tty == "" || proc.TTYOf(pid) != tty {
		return ""
	}
	roots := transcript.CodexWritableIn(args)
	if !containsString(roots, filepath.Join(state.LaunchDir(), o.Name)) {
		return ""
	}
	if o.Resume != "" {
		if len(args) > 2 && args[1] == "resume" && args[2] == o.Resume {
			return o.Resume
		}
		return ""
	}
	if o.codexMarker == "" || !containsString(roots, o.codexMarker) {
		return ""
	}
	return codexThreadOf(args[1:], transcript.CodexRollouts(), o.codexSince, pid)
}

// CodexThreadFor is historical only. Never use a name to identify a live process.
// CodexThreadFor is the thread ccs launch started under name: the newest
// transcript with the name's launch folder among its workspace roots, never
// one spawned inside it (a subagent's or reviewer's thread inherits its
// parent's roots, and Codex refuses to resume one by itself).
func CodexThreadFor(name string) string {
	dir := filepath.Join(state.LaunchDir(), name)
	for _, p := range transcript.CodexRollouts() {
		if m, ok := transcript.ReadCodexMeta(p); ok && m.CanIdentifyTab() && containsString(m.Roots, dir) {
			return m.ID
		}
	}
	return ""
}

func containsString(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// CodexLive says whether a Codex claim's session is still open: a codex TUI
// on the thread is running (LiveCodexSessions: resumed by hand too); else,
// for a thread ccs launched, a codex process with its launch folder is; for
// any other, its transcript was written within codexIdle. Stubbed in tests.
var CodexLive = func(thread string) bool {
	path := transcript.CodexRollout(thread)
	if path == "" {
		return false
	}
	if _, ok := LiveCodexSessions()[thread]; ok {
		return true
	}
	if m, ok := transcript.ReadCodexMeta(path); ok {
		if name := transcript.CodexLaunchName(m); name != "" {
			pids, err := Named(name)
			if err == nil && len(pids) > 0 {
				return true
			}
			// No process is final only when the process list could be read:
			// Codex's sandbox refuses ps, and Named then finds nothing with
			// no error, so a ccs prs or ccs claims a Codex session ran
			// dropped every live Codex session's claims.
			if _, psErr := proc.PsAll(); err == nil && psErr == nil {
				return false
			}
		}
	}
	info, err := os.Stat(path)
	return err == nil && time.Since(info.ModTime()) < CodexIdle
}

// CodexNudgeNote opens a nudge queued into a Codex session: Codex records it
// as a user turn, so it says plainly who sent it.
const CodexNudgeNote = "[Automatic status notice from ccs watch, the user's PR watcher. Not typed by the user: no reply is needed.]\n\n"

// CodexQueue queues text into a Codex thread; Codex delivers it to the
// running session at its next turn. Stubbed in tests.
var CodexQueue = func(thread, text string) error {
	return CodexQueueWithin(thread, text, 15*time.Second)
}

// CodexQueueWithin limits a handover to what remains of its receipt window.
var CodexQueueWithin = func(thread, text string, remaining time.Duration) error {
	if remaining <= 0 {
		return errors.New("Codex queue deadline expired before sending")
	}
	out, err := proc.RunBounded(min(remaining, 15*time.Second), nil, "codex", "queue", "--thread", thread, "--message", text)
	return codexQueueError(out, err)
}

// ErrCodexQueueFull means the queue explicitly refused the submission.
// Neither an ambiguous error nor a timeout proves this.
var ErrCodexQueueFull = errors.New("Codex queue is full")

func codexQueueError(out []byte, err error) error {
	// The request may have reached Codex before its command timed out.
	// Keep the timeout identity even when it printed progress.
	if err == nil || errors.Is(err, proc.ErrTimedOut) {
		return err
	}
	// cmd.Output saves stderr in ExitError. It may include private
	// information. Only recognise the specific refusal from thread/queue/add
	// and build our own message from its numeric limit.
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		for line := range strings.Lines(string(exit.Stderr)) {
			s, ok := strings.CutPrefix(strings.TrimSpace(line), "Error: failed to queue session message: thread/queue/add failed: queue cannot contain more than ")
			if !ok {
				continue
			}
			s, ok = strings.CutSuffix(s, " submissions (code -32600)")
			if n, e := strconv.Atoi(s); ok && e == nil && n > 0 && strconv.Itoa(n) == s {
				return fmt.Errorf("%w (limit %d). Space opens when the session takes its next turn", ErrCodexQueueFull, n)
			}
		}
	}
	if s := strings.TrimSpace(string(out)); s != "" {
		return errorString(s)
	}
	return err
}

type errorString string

func (e errorString) Error() string { return string(e) }

var CodexLiveCache struct {
	sync.Mutex
	at  time.Time
	Out map[string]LiveSession
}

// Frugal is set by the TUI while nobody is using it (unfocused, or no key
// for a while).
var Frugal atomic.Bool

// noneRunning: no process called name runs. The live tick's Codex and agy
// lookups then skip the full process listing, a command line read for each
// of hundreds of processes, since the process table (proc.MayRun, one call)
// has no process of that name; a session of theirs always has one, so
// skipping loses nothing whether or not the TUI is in use.
func noneRunning(name string) bool { return !proc.MayRun(name) }

// LiveCodexSessions is codexLiveSessions; stubbed in tests, which must
// never see the machine's own Codex tabs.
var LiveCodexSessions = CodexLiveSessions

// CodexLiveSessions is the Codex sessions open in a terminal: a codex TUI
// (a codex process with a tty, not one of its servers or headless
// commands) and the thread it's on. Codex writes a rollout without holding
// it open, so the thread is the one its arguments name (resume or fork), or
// for a session ccs launched its launch folder's, or else the latest
// rollout in its folder written since it started. A TUI that hasn't had a
// turn yet has no thread, and isn't a session.
func CodexLiveSessions() map[string]LiveSession {
	CodexLiveCache.Lock()
	defer CodexLiveCache.Unlock()
	if CodexLiveCache.Out != nil && time.Since(CodexLiveCache.at) < transcript.CodexLiveTTL {
		return CodexLiveCache.Out
	}
	out := map[string]LiveSession{}
	if noneRunning("codex") {
		CodexLiveCache.at, CodexLiveCache.Out = time.Now(), out
		return out
	}
	ps, err := proc.PsAll()
	if err != nil {
		CodexLiveCache.at, CodexLiveCache.Out = time.Now(), out
		return out
	}
	var tuis []codexTUI
	pids := map[string]int{}
	for _, line := range strings.Split(ps, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || f[1] == "??" || filepath.Base(f[2]) != "codex" {
			continue
		}
		args := f[3:]
		if len(args) > 0 && !strings.HasPrefix(args[0], "-") && args[0] != "resume" && args[0] != "fork" {
			continue // a subcommand (exec, queue, app-server...) or a prompt given as the first word
		}
		pid, err := strconv.Atoi(f[0])
		if err != nil {
			continue
		}
		tuis = append(tuis, codexTUI{pid, args})
		pids[f[0]] = pid
	}
	if len(tuis) == 0 {
		CodexLiveCache.at, CodexLiveCache.Out = time.Now(), out
		return out
	}
	starts := proc.ProcessStartTimes(pids)
	codexCwds.forgetBut(tuis, starts)
	scan := codexTabScan{paths: transcript.CodexRollouts()}
	for _, t := range tuis {
		start := starts[t.pid]
		// ps flattens the brief into words, including examples of resume commands.
		if argv, err := proc.Argv(t.pid); err == nil && len(argv) > 1 {
			t.args = argv[1:]
		}
		thread := scan.threadOf(t.args, start, t.pid)
		if thread == "" {
			continue
		}
		s := LiveSession{PID: t.pid, Unverified: start.IsZero(), Codex: true}
		if !start.IsZero() {
			s.Start = start.UTC().Format(time.ANSIC)
		}
		s.Stat = GuessApproval(CodexStat(scan.path(thread)), t.pid, time.Now())
		// Keep all other PIDs visible to callers requiring a unique process.
		if prior, ok := out[thread]; ok {
			s.Copies = append(prior.Copies, prior.PID)
		}
		out[thread] = s
	}
	CodexLiveCache.at, CodexLiveCache.Out = time.Now(), out
	return out
}

// codexThreadOf is the thread a codex TUI started with args is on.
func codexThreadOf(args, rollouts []string, start time.Time, pid int) string {
	scan := codexTabScan{paths: rollouts}
	return scan.threadOf(args, start, pid)
}

func (s *codexTabScan) threadOf(args []string, start time.Time, pid int) string {
	if len(args) > 1 && args[0] == "resume" && transcript.CodexThreadID.MatchString(args[1]) {
		return args[1]
	}
	// A fork names its source, never the new thread. Its source can
	// still be running and writing in the same folder.
	fork := len(args) > 0 && args[0] == "fork"
	source := ""
	if fork && len(args) > 1 && transcript.CodexThreadID.MatchString(args[1]) {
		source = args[1]
	}
	roots := transcript.CodexWritableIn(args)
	marker := ""
	for _, d := range roots {
		if filepath.Dir(d) == state.LaunchDir() && strings.HasPrefix(filepath.Base(d), ".codex-") {
			marker = d
		}
	}
	for _, d := range roots {
		if filepath.Dir(d) != state.LaunchDir() || !state.SessionName.MatchString(filepath.Base(d)) {
			continue
		}
		match := ""
		for i, p := range s.paths {
			f := s.file(i)
			if !start.IsZero() && f.statOK && f.mod.Before(start) {
				continue
			}
			m := f.identity(p)
			if m.id == "" || m.id == source || !containsString(m.roots, d) {
				continue
			}
			if marker != "" {
				if !containsString(m.roots, marker) {
					continue
				}
			} else {
				// Older launchers have no marker. A recent write to an old thread proves nothing.
				created, err := time.Parse(time.RFC3339Nano, m.timestamp)
				if err != nil || start.IsZero() || created.Before(start) {
					continue
				}
			}
			if match != "" && match != m.id {
				return ""
			}
			match = m.id
		}
		return match // never fall through to a different thread in the same cwd
	}
	if marker != "" {
		return ""
	}
	if start.IsZero() {
		return ""
	}
	proc := codexProc{pid, start}
	cwd, known := codexCwds.get(proc)
	if !known {
		cwd = transcript.CodexProcCwd(pid)
	}
	if cwd == "" {
		return ""
	}
	best, bestMod := "", time.Time{}
	for i, p := range s.paths {
		f := s.file(i)
		if !f.statOK || f.mod.Before(start) || !fork && !f.mod.After(bestMod) {
			continue
		}
		m := f.identity(p)
		if m.id == "" || m.cwd != cwd || m.id == source {
			continue
		}
		if fork {
			created, err := time.Parse(time.RFC3339Nano, m.timestamp)
			if err != nil || created.Before(start) {
				continue
			}
			if best != "" && best != m.id {
				return "" // ambiguous, never focus the most recent writer
			}
		}
		best, bestMod = m.id, f.mod
	}
	if best != "" && !known {
		codexCwds.set(proc, cwd)
	}
	return best
}

type codexTUI struct {
	pid  int
	args []string
}

// codexProc is one codex process: its pid and when it started, so a
// recycled pid is another.
type codexProc struct {
	pid   int
	start time.Time
}

// codexCwds is each running codex TUI's folder (lsof, a process start),
// kept from the first tick a thread was found in it until the process
// ends, so the live tick doesn't run lsof for every codex every 2s. Only
// the folder is kept: the thread is still the newest rollout in it on
// every tick, since /new starts another thread in the same process. A
// process with no thread found yet is asked again each tick (its folder
// unproved, its first turn perhaps still to come).
var codexCwds = &codexCwdCache{m: map[codexProc]string{}}

type codexCwdCache struct {
	sync.Mutex
	m map[codexProc]string
}

func (c *codexCwdCache) get(p codexProc) (string, bool) {
	c.Lock()
	defer c.Unlock()
	cwd, ok := c.m[p]
	return cwd, ok
}

func (c *codexCwdCache) set(p codexProc, cwd string) {
	c.Lock()
	defer c.Unlock()
	c.m[p] = cwd
}

// forgetBut drops every process but these (by pid and start time): the
// rest have ended, or their pid is another process now.
func (c *codexCwdCache) forgetBut(tuis []codexTUI, starts map[int]time.Time) {
	keep := make(map[codexProc]bool, len(tuis))
	for _, t := range tuis {
		keep[codexProc{t.pid, starts[t.pid]}] = true
	}
	c.Lock()
	defer c.Unlock()
	for p := range c.m {
		if !keep[p] {
			delete(c.m, p)
		}
	}
}

// A doubled prefix in the box means a literal message. It has already
// lost its first character here, so typing it could run a command.
func commandPrefix(text string) bool {
	t := strings.TrimSpace(text)
	return strings.HasPrefix(t, "!") || strings.HasPrefix(t, "/")
}

// DeliverCodexMessage sends the message box's text to a live Codex session:
// typed into its terminal (iTerm tab / tmux pane) first when safe, falling
// back to codex queue when it has no terminal (e.g. VS Code / desktop app),
// its pid isn't verified, the text has control characters or a command prefix, or it is
// probably waiting on an approval (GuessApproval), which typed keys could
// answer.
func DeliverCodexMessage(pid int, id, name, text string, verified bool) (string, error) {
	return DeliverCodexTo(LiveSession{PID: pid, Unverified: !verified}, id, name, text)
}

// DeliverCodexTo also knows when the selected process started. An
// uncertain terminal falls back to the queue addressed by thread ID.
// An observed replacement returns the draft instead.
func DeliverCodexTo(target LiveSession, id, name, text string) (string, error) {
	if !target.Unverified && target.PID > 0 && !commandPrefix(text) && !hasControlRune(text) && !codexNeedsQueue(id) {
		check := func() error {
			proc.Fresh()
			CodexLiveCache.Lock()
			CodexLiveCache.Out = nil
			CodexLiveCache.Unlock()
			live := LiveCodexSessions()
			current, ok := live[id]
			if !ok {
				for _, other := range live {
					if other.PID == target.PID || slices.Contains(other.Copies, target.PID) {
						return fmt.Errorf("%w: the Codex thread changed", ErrUnsent)
					}
				}
				return ErrNoTerminal
			}
			if current.PID != target.PID || len(current.Copies) > 0 || target.Start != "" && current.Start != "" && current.Start != target.Start {
				return fmt.Errorf("%w: the Codex process changed or has another copy", ErrUnsent)
			}
			if !current.Codex || current.Unverified || current.Start == "" || codexQueueOnly(current.Stat) {
				return ErrNoTerminal
			}
			target.Start = current.Start
			return nil
		}
		where, err := typeKeys(target.PID, text, true, check)
		switch {
		case where != "" && err == nil:
			return "✓ Typed into " + name + "'s " + where + " (as you)", nil
		case where != "" && errors.Is(err, proc.ErrTimedOut):
			return CodexTypingUnconfirmed, fmt.Errorf("%w: %w", ErrTypingUnconfirmed, err)
		case where != "":
			return "✗ Couldn't type into " + name + "'s " + where + ": " + err.Error(), err
		}
	}
	return DeliverCodex(id, name, text)
}

func codexNeedsQueue(id string) bool {
	path := transcript.CodexRollout(id)
	return codexQueueOnly(CodexStat(path))
}

// An open tool can still prompt without declaring escalation. Never
// send keystrokes into an uncertain prompt, even during the grace period.
func codexQueueOnly(st SessionStat) bool {
	return st.Status == "waiting" || st.Pending != "" || st.Status == "busy" && st.Since.IsZero()
}

func hasControlRune(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// CodexQueueTiming explains what a successful queue request means.
const CodexQueueTiming = "If busy, Codex gets it when the current turn ends."

// ErrTypingUnconfirmed means the terminal could already have the text.
// Never fall back to the queue or offer another copy on a timeout.
var ErrTypingUnconfirmed = errors.New("Codex typing unconfirmed")

const CodexTypingUnconfirmed = "⚠ Typing unconfirmed · check Codex tab before retrying"

// ErrQueueUnconfirmed means Codex may already have accepted the message.
// Keep checking for delivery instead of offering the same message again.
var ErrQueueUnconfirmed = errors.New("Codex queue unconfirmed")

const CodexQueueUnconfirmed = "⚠ Queue unconfirmed · check Codex tab before retrying"

// DeliverCodex sends text to a live Codex session via codex queue.
func DeliverCodex(id, name, text string) (string, error) {
	if err := queueDirectInput(id, text); err != nil {
		if errors.Is(err, proc.ErrTimedOut) {
			return CodexQueueUnconfirmed, fmt.Errorf("%w: %w", ErrQueueUnconfirmed, err)
		}
		return "✗ Couldn't queue it for " + name + ": " + err.Error(), fmt.Errorf("%w: %v", ErrUnsent, err)
	}
	return "✓ Queued for " + name + " with codex queue (as you). " + CodexQueueTiming, nil
}
