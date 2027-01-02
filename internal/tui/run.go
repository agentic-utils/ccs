package tui

// Commands from the message box. Only a key pressed in this TUI starts one:
// Enter in the box goes through commandLine, and nothing else calls it. ccs
// serve, the web page, MCP and messages from other sessions never reach it,
// so text that merely starts with ! or / from anywhere else stays text.
//
//   - "!cmd" is typed into the session's own terminal (tmux or iTerm), so
//     its CLI runs cmd in its own shell mode (Claude Code's bash mode,
//     Codex's and agy's ! mode) and the output lands in the session, busy
//     or idle: the session's state never refuses or delays it. Only a menu
//     or prompt holds it back, since the keys would answer it: it's queued
//     and typed once that clears (drainBangs). When ccs can't type it there
//     at all (app-hosted, in the background, a subagent, no terminal), cmd
//     runs here in ccs at once (startRun): the session's folder, the user's shell with
//     -lc and cmd as one argument, detached, no stdin, a deadline
//     (runTimeout), its output in a box above the message box, and ^S to
//     send it on (runsend.go). The note says which happened.
//   - "/cmd" is a slash command, typed into the session's own terminal
//     (tmux or iTerm) so Claude Code runs it, only while the session is idle.
//   - "!!x" and "//x" send "!x" and "/x" as an ordinary message.

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// runTimeout is how long a ! command may run; runOutputCap how much of its
// output is kept.
var runTimeout = 2 * time.Minute

const runOutputCap = 64 << 10

// runShell runs a ! command; stubbed in tests.
var runShell = proc.RunShell

// activeRun is the ! command running now, if any, outside the model so
// ccs's exit (quit, or the restart into an update) can stop it: a command
// must never outlive the ccs that ran it, or its deadline.
var activeRun struct {
	sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// runActive: a ! command is running. Automatic updates wait for it.
func runActive() bool {
	activeRun.Lock()
	defer activeRun.Unlock()
	return activeRun.done != nil
}

// stopActiveRun kills the running ! command's process group, if any, and
// waits for it to end, at most wait.
func stopActiveRun(wait time.Duration) {
	activeRun.Lock()
	cancel, done := activeRun.cancel, activeRun.done
	activeRun.Unlock()
	if done == nil {
		return
	}
	cancel()
	select {
	case <-done:
	case <-time.After(wait):
	}
}

// shellRun is a ! command: running, or finished and still shown.
type shellRun struct {
	id, dir, line string
	gen           int
	start         time.Time
	running       bool
	cancel        context.CancelFunc
	res           proc.ShellResult
	err           error
	top           int // the first output line in view
	// The session the command ran for, as it was then: its pid and process
	// start time. Its result is only ever sent to that same process
	// (sendRunResult), never to whatever is selected now.
	pid      int
	procFrom string
	choice   uint64 // each new ^S invalidates the previous browser choice
	asking   bool   // ^S's "send to …" choice is open: it owns the keys
}

// runSendCap is how much of a command's output ^S then o sends.
const runSendCap = 16 << 10

// liveStart says whether pid is still session id's process, and its start
// time; stubbed in tests.
var liveStart = sessions.LiveStart

type runDoneMsg struct {
	gen int
	res proc.ShellResult
	err error
}

type runTickMsg struct{ gen int }

// commandLine handles a box line that is a command (see the top of this
// file) and says whether it did. A "!!" or "//" line is sent as a message
// less its first character; the draft itself is never changed, so a refused
// or failed send gives back the escaped line, never one that would run.
func (m *model) commandLine() (tea.Cmd, bool) {
	text := strings.TrimSpace(m.chatInput.Value())
	conv := m.filtered[m.cursor].conv
	if !strings.HasPrefix(text, "!") && !strings.HasPrefix(text, "/") {
		return nil, false
	}
	if strings.HasPrefix(text, "!!") || strings.HasPrefix(text, "//") {
		stats.Record("tui.send", stats.Key)
		return m.sendLine(conv, text, text[1:]), true
	}
	// Commands receive literal text. Never put attachment paths into shell input.
	if box := m.pasted[conv.SessionID]; box != nil && withImages(text, box.images) != text {
		m.errorMsg = "Commands can't include images. Remove the image or send a message instead."
		return nil, true
	}
	if text[0] == '!' {
		stats.Record("tui.run_command", stats.Key)
		return m.typeBang(conv, text), true
	}
	stats.Record("tui.slash_command", stats.Key)
	return m.typeSlash(conv, text), true
}

// hasControl: a character a terminal would act on rather than show.
func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == utf8.RuneError })
}

func (m *model) boxNote(id, note string) {
	if m.sendNote == nil {
		m.sendNote = make(map[string]string)
	}
	m.sendNote[id] = note
}

// grey is a note: information, not an error.
func grey(s string) string { return "\033[90m" + s + "\033[0m" }

// startRun runs line in conv's folder.
func (m *model) startRun(conv transcript.Conversation, line string) tea.Cmd {
	id := conv.SessionID
	switch {
	case line == "":
		m.boxNote(id, grey("! needs a command after it, as in !git status"))
		return nil
	case m.run != nil && m.run.running:
		m.boxNote(id, grey("a command is still running: "+keyEsc+" stops it"))
		return nil
	}
	dir := conv.Cwd
	if st, err := os.Stat(dir); dir == "" || err != nil || !st.IsDir() {
		m.boxNote(id, grey("! needs the session's folder, and "+cmpOr(dir, "it has none")+" isn't there"))
		return nil
	}
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/zsh"
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.runGen++
	gen := m.runGen
	pid := m.livePIDs[id]
	procFrom, _ := liveStart(pid, id)
	m.run = &shellRun{id: id, dir: dir, line: line, gen: gen, start: time.Now(), running: true, cancel: cancel, pid: pid, procFrom: procFrom}
	delete(m.sendNote, id)
	timeout := runTimeout
	done := make(chan struct{})
	activeRun.Lock()
	activeRun.cancel, activeRun.done = cancel, done
	activeRun.Unlock()
	return tea.Batch(func() tea.Msg {
		defer func() {
			activeRun.Lock()
			if activeRun.done == done {
				activeRun.cancel, activeRun.done = nil, nil
			}
			activeRun.Unlock()
			close(done)
		}()
		res, err := runShell(ctx, dir, shell, line, timeout, runOutputCap)
		return runDoneMsg{gen: gen, res: res, err: err}
	}, runTick(gen))
}

// runTook is how long a command ran: tenths of a second under ten seconds.
func runTook(d time.Duration) string {
	if d < 10*time.Second {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return formatTook(d)
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// runTick redraws "running… Ns" once a second, only while it runs; stubbed
// in tests, so no timer outlives one.
var runTick = func(gen int) tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return runTickMsg{gen} })
}

// applyRun takes a run's result or tick.
func (m *model) applyRun(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case runTickMsg:
		if m.run != nil && m.run.gen == msg.gen && m.run.running {
			return runTick(msg.gen)
		}
	case runDoneMsg:
		r := m.run
		if r == nil || r.gen != msg.gen {
			return nil
		}
		r.running, r.res, r.err = false, msg.res, msg.err
		r.cancel()
		outcome := fmt.Sprintf("exit %d", msg.res.Code)
		if msg.err != nil {
			outcome = msg.err.Error()
		}
		state.LogActivity("run: $ %s in %s: %s after %s", r.line, r.dir, outcome, msg.res.Took.Round(time.Millisecond))
	}
	return nil
}

// stopRun cancels a running command, or closes a finished one's box. It
// says whether there was one for the selected session.
func (m *model) stopRun() bool {
	r := m.run
	if r == nil || len(m.filtered) == 0 || r.id != m.filtered[m.cursor].conv.SessionID {
		return false
	}
	if r.running {
		r.cancel()
		return true
	}
	m.run = nil
	return true
}

// runShown: the selected session's command box is drawn.
func (m model) runShown() bool {
	return m.run != nil && len(m.filtered) > 0 && m.run.id == m.filtered[m.cursor].conv.SessionID && !m.boxHidden()
}

// runLimit is the most rows the command box takes, borders included: with
// the status line and message box under it, no more than two thirds of the
// pane, as a held question's box.
func (m model) runLimit() int { return min(max(m.heldLimit()-4, 5), max(m.paneRoom()-4, 0)) }

// runOutput is the command's output as lines wrapped to width.
func (r *shellRun) runOutput(width int) []string {
	text := expandTabs(strings.TrimRight(cleanOutput(r.res.Out), "\n"))
	if text == "" {
		return nil
	}
	return strings.Split(ansi.Wrap(text, max(width, 10), ""), "\n")
}

// cleanOutput makes a command's output safe to draw, by the same rules as
// transcript text (transcript.CleanText): escape sequences go whole, 7-bit
// or C1, invalid UTF-8 becomes U+FFFD, and every C0 control but newline and
// tab, DEL and every C1 control are dropped. Carriage returns go too, so
// progress bars don't redraw over the box. (The output's size cap is
// RunShell's, before this.)
func cleanOutput(b []byte) string { return transcript.CleanText(string(b)) }

// runLines is the command box for the selected session: the command, the
// output in view and how it ended.
func (m model) runLines() []string {
	if !m.runShown() {
		return nil
	}
	r, inner := m.run, m.heldInner()
	head := "\033[1m$ " + ansi.Truncate(r.line, max(inner-2, 1), "…") + "\033[0m"
	var foot string
	switch {
	case r.running:
		foot = grey(fmt.Sprintf("running… %ds · %s stops it", int(time.Since(r.start).Seconds()), keyEsc))
	case errors.Is(r.err, proc.ErrTimedOut):
		foot = "\033[31mtimed out after " + formatTook(runTimeout) + "\033[0m" + grey(" · "+keyEsc+" closes")
	case errors.Is(r.err, context.Canceled):
		foot = "\033[31mstopped\033[0m" + grey(" · "+keyEsc+" closes")
	case r.err != nil:
		foot = "\033[31m" + ansi.Truncate(r.err.Error(), max(inner-14, 10), "…") + "\033[0m" + grey(" · "+keyEsc+" closes")
	case r.res.Code != 0:
		foot = fmt.Sprintf("\033[31mexit %d\033[0m", r.res.Code) + grey(" · "+runTook(r.res.Took)+" · "+keyEsc+" closes")
	default:
		foot = grey("exit 0 · " + runTook(r.res.Took) + " · " + keyEsc + " closes")
	}
	if !r.running {
		name := m.runTargetName()
		if r.asking {
			foot = "\033[1msend to " + name + ":\033[0m  " + hints("o", "with output", "e", "exit code only", keyEsc, "cancel")
		} else {
			foot += grey(" · ^S send to " + name)
		}
	}
	out := r.runOutput(inner)
	if r.res.Cut {
		out = append(out, grey(fmt.Sprintf("… cut at %dKB", runOutputCap>>10)))
	}
	room := max(m.runLimit()-4, 1) // borders, the command and its ending
	top := min(r.top, max(len(out)-room, 0))
	view := out[top:min(top+room, len(out))]
	if len(out) > room {
		foot += grey(fmt.Sprintf(" · %d-%d of %d · pgup/pgdn", top+1, top+len(view), len(out)))
	}
	inner2 := append([]string{head}, view...)
	return heldBox(append(inner2, foot), m.paneWidth(), false)
}

// scrollRun moves the command box's output by delta lines.
func (m *model) scrollRun(delta int) {
	if !m.runShown() {
		return
	}
	n := len(m.run.runOutput(m.heldInner()))
	room := max(m.runLimit()-4, 1)
	m.run.top = max(min(m.run.top+delta, n-room), 0)
}

// heldFor: this ccs holds a prompt for session id now; stubbed in tests.
var heldFor = func(id string) bool {
	if h := ownHold(); h != nil {
		for _, p := range h.List() {
			if p.Session == id {
				return true
			}
		}
	}
	return false
}

// typeSlash types a slash command into conv's terminal and presses Enter, so
// Claude Code runs it. Only into an idle session ccs can type into: a busy
// one, or one on a menu (its own or one ccs holds), would take the keys
// as an answer or a message.
func (m *model) typeSlash(conv transcript.Conversation, text string) tea.Cmd {
	id, name, pid := conv.SessionID, m.sessionName(conv), m.livePIDs[conv.SessionID]
	if why := m.slashRefusal(conv, text); why != "" {
		m.boxNote(id, grey(why))
		if m.slashRefused == nil {
			m.slashRefused = make(map[string]slashRefused)
		}
		m.slashRefused[id] = slashRefused{conv, text, m.sendNote[id]}
		return nil
	}
	m.leaveSocketStatus(id)
	m.sending = true
	m.chatInput.SetValue("")
	delete(m.sendNote, id)
	unverified := m.unverified[id]
	return func() tea.Msg {
		note, err := typeSlashNow(pid, id, name, text, unverified, nil)
		if errors.Is(err, sessions.ErrUnsent) {
			return sendDoneMsg{id: id, note: note, err: err, text: text}
		}
		return sendDoneMsg{id: id, note: note, err: err}
	}
}

// slashRefused is a "/cmd" left in its box, and the note saying why.
type slashRefused struct {
	conv       transcript.Conversation
	text, note string
}

// dropSlashRefusals takes back each such note, after every Update, once it
// no longer holds: its line was edited or cleared, or could be typed now.
func (m *model) dropSlashRefusals() {
	for id, r := range m.slashRefused {
		edited := m.selectedSession() == id && strings.TrimSpace(m.chatInput.Value()) != r.text
		if m.sendNote[id] == r.note {
			if !edited && m.slashRefusal(r.conv, r.text) != "" {
				continue
			}
			delete(m.sendNote, id)
		}
		delete(m.slashRefused, id)
	}
}

// slashRefusal says why text can't be typed into conv's terminal now, or ""
// when it can: the checks made on the key, before anything is looked up.
// typeSlashNow checks again immediately before typing.
func (m model) slashRefusal(conv transcript.Conversation, text string) string {
	id, name, pid := conv.SessionID, m.sessionName(conv), m.livePIDs[conv.SessionID]
	word, _, _ := strings.Cut(text, " ")
	_, bg := m.bg[id]
	switch st := m.chatStatus[id].Status; {
	case hasControl(text):
		return word + " not typed: it has control characters"
	case conv.Kind == transcript.KindCodex:
		return word + " not typed: " + name + " is a Codex session; slash commands go to Claude Code sessions only"
	case conv.Kind == transcript.KindAgy:
		return word + " not typed: " + name + " is an agy session; slash commands go to Claude Code sessions only"
	case conv.Kind == transcript.KindSubagent:
		return word + " not typed: " + name + " is a subagent; slash commands go to its session"
	case bg:
		return word + " not typed: " + name + " runs in the background, with no terminal ccs can type into"
	case m.hostedApp(id) != "":
		return word + " not typed: " + name + " runs in " + m.hostedApp(id) + ", which ccs can't type into"
	case m.heldPrompt[id].ID != "":
		return word + " needs " + name + " idle; ccs holds a question for it, answer that first"
	case st == "busy":
		return word + " needs " + name + " idle; it's busy"
	case st == "waiting":
		return word + " needs " + name + " idle; it's waiting on a menu"
	case m.unverified[id] || pid == 0:
		return word + " not typed: " + name + "'s process couldn't be checked against its session file"
	case m.sending:
		return word + " not typed: still sending the last message"
	}
	return ""
}

// fileStatus is f's status by the one busy-or-idle rule (sessions.StatNow),
// never the file's raw word.
func fileStatus(f sessions.SessionFile) string { return sessions.FileStat(f).Status }

// typeSlashNow finds pid's terminal and types text with Enter, after
// checking everything again immediately before the keys: the same session
// in the same process, idle, with no prompt ccs holds, and whatever recheck
// says about its session file as read then (a reason not to type, or "").
// A refusal's error wraps sessions.ErrUnsent: nothing was typed.
func typeSlashNow(pid int, id, name, text string, unverified bool, recheck func(sessions.SessionFile) string) (string, error) {
	word, _, _ := strings.Cut(text, " ")
	return typeNow(pid, name, word, text, func() string {
		f, same, checked := sessions.StillTheSession(pid, id)
		switch {
		case !same || (!checked && unverified):
			return name + "'s session has changed"
		case fileStatus(f) != "idle":
			return word + " needs " + name + " idle; it's " + cmpOr(fileStatus(f), "not idle")
		case heldFor(id):
			return word + " needs " + name + " idle; ccs holds a question for it"
		}
		if recheck != nil {
			return recheck(f)
		}
		return ""
	})
}

// typeNow finds pid's terminal, then asks check (a reason not to type, or
// "") immediately before typing text with Enter. A refusal's error wraps
// sessions.ErrUnsent: nothing was typed. word names what was typed.
func typeNow(pid int, name, word, text string, check func() string) (string, error) {
	unsent := func(note string) (string, error) {
		return grey(word + " not typed: " + note), fmt.Errorf("%w: %s", sessions.ErrUnsent, note)
	}
	// Find the terminal first (ps, tmux list-panes: it can take seconds),
	// then check everything again immediately before the keys. That
	// narrows the race to the moment between this check and the keys
	// landing; only an atomic operation on the session's side could
	// rule it out, and no CLI has one.
	t := sessions.FindTerminal(pid)
	if t.Kind == "" {
		return unsent(name + " isn't in iTerm or tmux")
	}
	if why := check(); why != "" {
		return unsent(why)
	}
	where := t.Kind
	// Clear its input box first, so the command never joins text left
	// there (sessions.ClearInput), then check again: the wait before the
	// text gives the session time to change.
	if err := sessions.ClearInput(t); errors.Is(err, sessions.ErrNoTerminal) {
		return unsent(name + " isn't in iTerm or tmux")
	} else if err != nil {
		return unsent("couldn't clear " + name + "'s input box first (" + err.Error() + ")")
	}
	time.Sleep(sessions.ClearDelay)
	if why := check(); why != "" {
		return unsent(why)
	}
	err := sessions.SendKeys(t, text, true)
	switch {
	case errors.Is(err, sessions.ErrNoTerminal):
		return unsent(name + " isn't in iTerm or tmux")
	case errors.Is(err, proc.ErrTimedOut):
		return "⚠ Typing " + word + " into " + name + "'s " + where + " timed out; it may have been typed", err
	case err != nil:
		return "✗ Couldn't type " + word + " into " + name + "'s " + where + ": " + err.Error(), err
	}
	return "✓ Typed " + word + " into " + name + "'s " + where + " (as you)", nil
}

// bangFallbackMsg: a "!cmd" couldn't be typed into its session after all
// (it changed, or has no terminal ccs can reach), so nothing was typed and
// cmd runs in ccs instead.
type bangFallbackMsg struct {
	id, text, why string
}

// bangRequeueMsg: a "!cmd" found its session on a menu immediately before
// typing, so nothing was typed and it waits in the queue again.
type bangRequeueMsg struct {
	id, text string
	pid      int // process checked before typing, even if a live scan has since replaced it
}

// queuedBang is a "!cmd" waiting for its session's menu to clear: typed
// keys would pick or confirm an option there. pid is the session's process
// when it was queued, so it's never typed into whatever runs there later.
type queuedBang struct {
	text          string
	pid           int
	waitForStatus bool // a late menu check overruled the cached session status
}

// typeBang types "!cmd" into conv's terminal with Enter, so its CLI runs cmd
// in its own shell mode and the output lands in the session: Claude Code's
// bash mode, Codex's and agy's ! mode, each entered by the leading ! and left
// again once the command has run. It never waits for the session to be idle:
// a busy session takes it as it takes anything typed. Only a menu or prompt
// (its own, or one ccs holds) holds it back, since the keys would answer it:
// it's queued and typed once the menu clears (drainBangs). When there's no
// terminal ccs can type into, cmd runs here in ccs at once (runHere), with
// a grey note saying why. Nothing here ever refuses a command.
func (m *model) typeBang(conv transcript.Conversation, text string) tea.Cmd {
	id := conv.SessionID
	line := strings.TrimSpace(text[1:])
	if line == "" {
		m.boxNote(id, grey("! needs a command after it, as in !git status"))
		return nil
	}
	if why := m.bangInCCS(conv, text); why != "" {
		// Only this submission owns the input. A later fallback from the
		// terminal may arrive after another draft or session is selected.
		cmd := m.runHere(conv, line, why)
		if cmd != nil {
			m.chatInput.SetValue("")
		}
		return cmd
	}
	text = "!" + line // what's typed: the command as trimmed, one leading !
	m.chatInput.SetValue("")
	delete(m.sendNote, id)
	if m.bangHeldBack(conv) || m.sending || len(m.bangQueue[id]) > 0 {
		m.queueBang(conv, text)
		return nil
	}
	return m.dispatchBang(conv, text)
}

// queueBang keeps text for conv until its menu clears, and says so.
func (m *model) queueBang(conv transcript.Conversation, text string) {
	id := conv.SessionID
	if m.bangQueue == nil {
		m.bangQueue = make(map[string][]queuedBang)
	}
	m.bangQueue[id] = append(m.bangQueue[id], queuedBang{text: text, pid: m.livePIDs[id]})
	word, _, _ := strings.Cut(text, " ")
	why := "the last one is still being typed"
	if m.bangHeldBack(conv) {
		why = m.sessionName(conv) + " is on a menu"
	}
	m.boxNote(id, grey("⏸ "+word+" queued: "+why+"; it's typed as soon as that clears"))
	state.LogActivity("run: %s for %s queued: %s", word, m.sessionName(conv), why)
}

// dispatchBang types text into conv's terminal off the UI goroutine.
func (m *model) dispatchBang(conv transcript.Conversation, text string) tea.Cmd {
	id, name, pid := conv.SessionID, m.sessionName(conv), m.livePIDs[conv.SessionID]
	m.leaveSocketStatus(id)
	m.sending = true
	unverified, kind, path := m.unverified[id], conv.Kind, conv.FilePath
	return func() (msg tea.Msg) {
		defer func() {
			if r := recover(); r != nil {
				transcript.RecoverWorkerValue(r)
				msg = sendDoneMsg{id: id, note: "✗ Internal error, logged to " + transcript.WorkerPanicLog(), err: errors.New("panic"), text: text}
			}
		}()
		word, _, _ := strings.Cut(text, " ")
		onMenu := false
		check := func() string {
			why, menu := bangStillTypable(kind, pid, id, name, path, unverified)
			onMenu = menu
			return why
		}
		note, err := typeNow(pid, name, word, text, check)
		switch {
		case errors.Is(err, sessions.ErrUnsent) && onMenu:
			return bangRequeueMsg{id: id, text: text, pid: pid}
		case errors.Is(err, sessions.ErrUnsent):
			return bangFallbackMsg{id: id, text: text, why: strings.TrimPrefix(err.Error(), sessions.ErrUnsent.Error()+": ")}
		}
		return sendDoneMsg{id: id, note: note, err: err}
	}
}

// bangStillTypable is the check immediately before "!cmd" is typed: still
// session id in pid, and not on a menu or a prompt ccs holds. Busy or idle
// doesn't matter. It says why not, or "", and whether the reason is a menu
// (wait and type it later) rather than a changed session (run it in ccs).
// Stubbed in tests.
var bangStillTypable = func(kind string, pid int, id, name, path string, unverified bool) (string, bool) {
	status := ""
	if kind == transcript.KindCodex || kind == transcript.KindAgy {
		// No session file: a fresh look at its process.
		if err := sessions.SameSession(name, pid, id); err != nil {
			return name + "'s session has changed", false
		}
		st := sessions.CodexStat(path)
		if kind == transcript.KindAgy {
			st = sessions.AgyStat(id, transcript.AgyTranscript(id))
		}
		status = st.Status
	} else {
		f, same, checked := sessions.StillTheSession(pid, id)
		if !same || (!checked && unverified) {
			return name + "'s session has changed", false
		}
		status = f.Status
	}
	switch {
	case status == "waiting":
		return name + " is on a menu", true
	case heldFor(id):
		return "ccs holds a question for " + name, true
	}
	return "", false
}

// bangInCCS says why "!cmd" can't be typed into conv's terminal at all, so
// it runs in ccs at once, or "" when it can be typed (now, or once a menu
// clears). The session's state never counts here.
func (m model) bangInCCS(conv transcript.Conversation, text string) string {
	id, name, pid := conv.SessionID, m.sessionName(conv), m.livePIDs[conv.SessionID]
	_, bg := m.bg[id]
	switch {
	case hasControl(text):
		return "it has control characters"
	case conv.Kind == transcript.KindSubagent:
		return name + " is a subagent, with no prompt of its own"
	case bg:
		return name + " runs in the background, with no terminal ccs can type into"
	case m.hostedApp(id) != "":
		return name + " runs in " + m.hostedApp(id) + ", which ccs can't type into"
	case m.unverified[id] || pid == 0:
		return name + "'s process couldn't be checked against its session"
	}
	return ""
}

// bangHeldBack: conv is on a menu or prompt (its own, or one ccs holds), so
// a typed "!cmd" would answer it; it waits in the queue instead.
func (m model) bangHeldBack(conv transcript.Conversation) bool {
	id := conv.SessionID
	return m.heldPrompt[id].ID != "" || m.chatStatus[id].Status == "waiting"
}

// drainBangs types the next queued "!cmd" whose session's menu has cleared,
// one at a time (m.sending). A session that has exited, or whose process
// changed, since its command was queued gets it back in its box instead:
// it's never typed into something else.
func (m *model) drainBangs() tea.Cmd {
	if m.sending || len(m.bangQueue) == 0 {
		return nil
	}
	ids := slices.Sorted(maps.Keys(m.bangQueue))
	for _, id := range ids {
		q := m.bangQueue[id]
		i, ok := m.itemAt(id)
		if len(q) == 0 || !ok {
			delete(m.bangQueue, id)
			continue
		}
		conv := m.items[i].conv
		if !m.live[id] || m.livePIDs[id] != q[0].pid {
			delete(m.bangQueue, id)
			name := m.sessionName(conv)
			note := ""
			for _, b := range q {
				note = m.giveBack(id, b.text)
			}
			state.LogActivity("run: %d queued ! command(s) for %s not typed: its session ended or changed", len(q), name)
			m.boxNote(id, grey("! not typed: "+name+" ended or changed before its menu cleared")+" · "+note)
			continue
		}
		if q[0].waitForStatus || m.bangHeldBack(conv) {
			continue
		}
		if len(q) == 1 {
			delete(m.bangQueue, id)
		} else {
			m.bangQueue[id] = q[1:]
		}
		return m.dispatchBang(conv, q[0].text)
	}
	return nil
}

// applyBangRequeue puts a "!cmd" that found a menu immediately before typing
// back at the front of its session's queue.
func (m *model) applyBangRequeue(msg bangRequeueMsg) {
	m.sending = false
	if m.bangQueue == nil {
		m.bangQueue = make(map[string][]queuedBang)
	}
	m.bangQueue[msg.id] = append([]queuedBang{{text: msg.text, pid: msg.pid, waitForStatus: true}}, m.bangQueue[msg.id]...)
	word, _, _ := strings.Cut(msg.text, " ")
	m.boxNote(msg.id, grey("⏸ "+word+" queued: a menu came up; it's typed as soon as that clears"))
}

// runHere runs line in ccs for conv because it couldn't be typed into the
// session (why), and says so under the box.
func (m *model) runHere(conv transcript.Conversation, line, why string) tea.Cmd {
	cmd := m.startRun(conv, line)
	if cmd != nil {
		m.boxNote(conv.SessionID, grey("ran in ccs: "+why))
		state.LogActivity("run: $ %s typed nowhere, ran in ccs: %s", line, why)
	}
	return cmd
}

// applyBangFallback runs a "!cmd" that couldn't be typed in ccs instead, or,
// if that can't start either, gives the line back to the box.
func (m *model) applyBangFallback(msg bangFallbackMsg) tea.Cmd {
	m.sending = false
	for _, it := range m.items {
		if it.conv.SessionID == msg.id {
			if cmd := m.runHere(it.conv, strings.TrimSpace(msg.text[1:]), msg.why); cmd != nil {
				return cmd
			}
			break
		}
	}
	note := m.sendNote[msg.id] // startRun's reason, if it refused
	if note == "" {
		note = grey("! not typed: " + msg.why)
	}
	m.boxNote(msg.id, note+" · "+m.giveBack(msg.id, msg.text))
	return nil
}
