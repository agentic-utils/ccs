package sessions

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// A graceful close: the session is asked to wrap up before it is stopped,
// since a plain close stops it mid-whatever-it-was-doing.

// closeSender is the from-name the notice carries: not CcsSender, which says
// the user typed it.
const (
	closeSender = "ccs close"
	CloseNote   = "[Automatic notice from ccs close, run by the user or by the session that coordinates theirs. Not typed by the user and not a conversation: there is no one to reply to.]\n\n"
)

// GracefulTimeout is how long a graceful close waits for the session to go
// idle after the notice before stopping it anyway.
const GracefulTimeout = 2 * time.Minute

// GracefulPoll is how often a graceful close looks at the session.
var GracefulPoll = time.Second

// todosStep is the first, required step of every notice sent to a session
// about to close: settle its own ccs todos before anything else. to, when
// set, is who it hands items others should carry on to; held says open
// items keep it running (Close), so it is told.
func todosStep(to string, held bool) string {
	var b strings.Builder
	b.WriteString("Step 1, required, before anything else: go through your own ccs todos (list_items) and settle every open item. " +
		"Tick each item you have finished with list_done (finished work left open reads as work you didn't do), and cancel each one that no longer matters with list_cancel, giving the reason")
	if to != "" {
		fmt.Fprintf(&b, "; hand each item someone else should carry on to %s with send_message, then tick it", to)
	}
	b.WriteString(". Don't skip this or leave it for last.")
	if held {
		b.WriteString(" Anything still open when you go idle keeps this session running until the user decides what to do with it, so don't leave items open that you could settle now. The user reads what you leave open: make its text one plain sentence saying what is left and for what, with the detail in its notes (list_edit).")
	}
	return b.String()
}

// closeNoticeText is what the session is asked, with no parent to hand
// over to. ref marks it in the transcript, so its arrival can be seen;
// held is todosStep's.
func closeNoticeText(timeout time.Duration, ref string, held bool) string {
	return fmt.Sprintf("This session is about to be closed (notice %s). Stop at a safe point now and start nothing new. "+
		"%s "+
		"Step 2: commit or stash work worth keeping, stop the background tasks you started, and remove the git worktrees you created that nothing still needs. "+
		"Step 3: say, in one short message in this conversation, what you finished and what is left undone, naming any todo you left open and why. "+
		"The session is stopped as soon as you go idle after this, or in %s at the latest.", ref, todosStep("", held), timeout)
}

// SendCloseNotice sends text to the Claude Code session on pid over its
// socket, in ccs close's own envelope, with no typing fallback. Stubbed in
// tests.
var SendCloseNotice = func(pid int, f SessionFile, text string) error {
	if f.Socket == "" {
		return errors.New("it has no message socket")
	}
	_, err := SendEnvelope(f.Socket, PeerToken(pid, f.Socket), closeSender, CloseNote, text, false)
	return err
}

// transcriptOf is the path of a Claude Code session's transcript, "" if none.
func transcriptOf(id string) string {
	return transcript.TranscriptPath(id)
}

// appendedHas: the file at path holds want somewhere after offset.
func appendedHas(path string, offset int64, want string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || info.Size() < offset {
		offset = 0 // rewritten (a prune): look at all of it
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return false
	}
	data, err := io.ReadAll(f)
	return err == nil && bytes.Contains(data, []byte(want))
}

// AppendedHas: the file at path has gained want past offset (all of it
// when it shrank). The TUI's turn keys confirm their effect with it.
func AppendedHas(path string, offset int64, want string) bool { return appendedHas(path, offset, want) }

// lastSaidBy is the session's last message of its own in the transcript at
// path, cut to a few lines' worth, "" if none.
func lastSaidBy(path string) string {
	text := lastReportAt(path)
	if r := []rune(text); len(r) > 1500 {
		return string(r[:1500]) + "…"
	}
	return text
}

// lastReportAt reads the complete report for the parent. Truncating the
// queued message would only confirm delivery of the first few lines.
func lastReportAt(path string) string {
	c, err := transcript.ParseConversationFile(path, time.Time{}, 0)
	if err != nil || c == nil {
		return ""
	}
	return lastAssistant(c)
}

func lastAssistant(c *transcript.Conversation) string {
	for i := len(c.Messages) - 1; i >= 0; i-- {
		if m := c.Messages[i]; m.Role == "assistant" && strings.TrimSpace(m.Text) != "" {
			return transcript.CleanText(strings.TrimSpace(m.Text))
		}
	}
	return ""
}

// CloseGracefully asks the one running Claude Code session called name to
// wrap up, waits until it has gone idle after the notice reached it (or
// timeout passes), then closes it as CloseByName does. Nothing is stopped
// when the notice can't be sent: the caller asked for a graceful close, and
// can still close it plainly.
func CloseGracefully(name string, timeout time.Duration) (string, error) {
	return CloseGracefullyNotify(name, timeout, nil)
}

// CloseGracefullyNotify is CloseGracefully, calling onSent (when not nil)
// with the pid as soon as the wrap-up notice is sent, before the wait: so a
// caller with a deadline of its own (an MCP tool call) can answer then and
// leave the wait to run on.
func CloseGracefullyNotify(name string, timeout time.Duration, onSent func(pid int)) (string, error) {
	return CloseGracefullyNotifyID(name, "", timeout, onSent)
}

// CloseGracefullyNotifyID is CloseGracefullyNotify, refused unless the
// session is still id (SameSession).
func CloseGracefullyNotifyID(name, id string, timeout time.Duration, onSent func(pid int)) (string, error) {
	msg, _, err := closeGraceful(name, id, timeout, onSent, func(ref string) string { return closeNoticeText(timeout, ref, false) })
	return msg, err
}

// graceful is what closeGraceful saw: the session it asked, where its
// transcript stood when it was asked, and how the wait ended.
type graceful struct {
	pid       int
	sessionID string
	path      string       // its transcript
	offset    int64        // the transcript's size when the notice was sent
	ref       string       // the notice's mark
	notice    string       // exact text sent, before the fixed envelope
	end       os.FileInfo  // transcript at idle, before any handover
	idleAt    int64        // statusUpdatedAt seen on that turn
	since     time.Time    // effective idle time, including a newer turn end
	exited    bool         // it exited on its own during the wait
	check     func() error // last check immediately before the signal
	how       string
	// noNotice: refused because no notice could reach it (Codex, agy, no
	// socket, a send that failed); nothing was stopped.
	noNotice bool
	// ranOut: stopped at the timeout, not after going idle.
	ranOut bool
}

// closeGraceful is CloseGracefullyNotifyID with the notice's text from
// notice, given the notice's mark.
func closeGraceful(name, id string, timeout time.Duration, onSent func(pid int), notice func(ref string) string) (string, graceful, error) {
	return closeGracefulHold(name, CloseOpts{ID: id, Timeout: timeout, OnSent: onSent}, notice, nil)
}

// closeGracefulHold is closeGraceful asking hold, once the wait has ended
// and just before the stop, whether to keep the session running: a non-nil
// error leaves it running and is returned (Close's open todos).
func closeGracefulHold(name string, o CloseOpts, notice func(ref string) string, hold func(g *graceful) error) (string, graceful, error) {
	said, g, err := waitForWrap(name, o, notice, nil)
	if err != nil || g.exited {
		return said, g, err
	}
	pid, how := g.pid, g.how
	if hold != nil {
		if err := hold(&g); err != nil {
			state.LogActivity("close %s: %s; left running: %v", name, how, err)
			return "", g, err
		}
	}
	msg, err := CloseChecked(name, pid, g.sessionID, func() error {
		if err := o.Process.check(pid); err != nil {
			return err
		}
		if g.check != nil {
			return g.check()
		}
		return nil
	})
	if err != nil {
		return "", g, fmt.Errorf("%s: %s; then %v", name, how, err)
	}
	return msg + ": " + how + said, g, nil
}

// waitForWrap asks for one final turn. It never stops a process. A direct
// reader supplies a final eligibility check and leaves the tab untouched.
func waitForWrap(name string, o CloseOpts, notice func(string) string, before func() error) (string, graceful, error) {
	id, timeout, onSent := o.ID, o.Timeout, o.OnSent
	var g graceful
	if timeout <= 0 {
		timeout = GracefulTimeout
	}
	pids, err := Named(name)
	if err != nil {
		return "", g, err
	}
	switch len(pids) {
	case 0:
		return "", g, notRunning(name)
	case 1:
	default:
		return "", g, fmt.Errorf("%d running sessions are named %s (pids %v): close one by hand", len(pids), name, pids)
	}
	pid := pids[0]
	if err := o.Process.check(pid); err != nil {
		return "", g, err
	}
	plain := fmt.Sprintf("nothing was stopped; ccs close %s stops it at once", name)
	f, err := ReadSessionFile(pid)
	if err != nil || f.SessionID == "" {
		// Codex and agy have no session file and no socket: nothing can ask
		// them to wrap up.
		g.noNotice = true
		return "", g, fmt.Errorf("%s (pid %d) isn't a Claude Code session ccs can send a notice to (%s), so it can't be closed gracefully: %s", name, pid, notClaude(pid), plain)
	}
	if f.Name != name {
		return "", g, fmt.Errorf("pid %d is now another session (%s): %s", pid, f.Name, plain)
	}
	if id != "" && f.SessionID != id {
		return "", g, fmt.Errorf("%s (pid %d) isn't session %s any more: %s", name, pid, id, plain)
	}
	if f.Socket == "" {
		g.noNotice = true
		return "", g, fmt.Errorf("%s (pid %d) has no message socket, so it can't be sent a notice: %s", name, pid, plain)
	}
	tty := proc.TTYOf(pid)
	if tty == "" {
		return "", g, fmt.Errorf("%s (pid %d) has no terminal: an app or claude --bg started it, close it there", name, pid)
	}
	var tab Tab
	if before == nil {
		tab = FindTab(tty)
	} // a direct read never closes a tab
	path := transcriptOf(f.SessionID)
	var offset int64
	startFile, statErr := os.Stat(path)
	if statErr == nil {
		offset = startFile.Size()
	}
	var b [4]byte
	rand.Read(b[:])
	ref := hex.EncodeToString(b[:])
	if err := o.Process.check(pid); err != nil {
		return "", g, err
	}
	if before != nil {
		if err := before(); err != nil {
			return "", g, err
		}
		cur, err := ReadSessionFile(pid)
		info, statErr := os.Stat(path)
		if err != nil || cur.SessionID != f.SessionID || cur.Name != name || cur.Socket != f.Socket || cur.StatusUpdatedAt != f.StatusUpdatedAt || FileStat(cur).Status != "idle" || statErr != nil || !sameWrapFile(startFile, info) {
			return "", g, errors.New("worker changed before the wrap-up request")
		}
	}
	sent := time.Now()
	body := notice(ref)
	if err := SendCloseNotice(pid, f, body); err != nil {
		g.noNotice = true
		return "", g, fmt.Errorf("couldn't ask %s (pid %d) to wrap up: %v: %s", name, pid, err, plain)
	}
	state.LogActivity("close %s: asked it to wrap up (notice %s), waiting up to %s", name, ref, timeout)
	if onSent != nil {
		onSent(pid)
	}

	// Idle after the notice: its status changed since the notice was sent (or
	// it was seen busy since, for a session file with no status time) and the
	// notice is in its transcript, so the idle it's in now isn't the one it
	// was in before it read it.
	deadline := sent.Add(timeout)
	var idleAt int64
	var since time.Time
	var end os.FileInfo
	arrived, sawBusy, how, replaced, ranOut := false, false, "", false, false
	for how == "" {
		Sleep(GracefulPoll)
		switch cur, err := ReadSessionFile(pid); {
		case !proc.PIDAlive(pid):
			how = "it exited by itself"
		case errors.Is(err, fs.ErrNotExist) || err == nil && cur.SessionID != f.SessionID:
			how, replaced = "its session ended", true
		case err != nil:
			// Caught mid-rewrite (written in place, so briefly empty): look again.
		default:
			if path == "" {
				path = transcriptOf(f.SessionID)
			}
			arrived = arrived || path != "" && appendedHas(path, offset, ref)
			st := FileStat(cur)
			sawBusy = sawBusy || st.Status == "busy"
			if arrived && st.Status == "idle" && (sawBusy || st.Since.After(sent)) {
				idleAt, since = cur.StatusUpdatedAt, st.Since
				end, _ = os.Stat(path)
				how = fmt.Sprintf("it went idle %s after being asked to wrap up", time.Since(sent).Round(time.Second))
			}
		}
		if how == "" && time.Now().After(deadline) {
			ranOut = true
			switch {
			case !arrived:
				how = fmt.Sprintf("the notice never showed in its transcript within %s (it may be holding it for approval)", timeout)
			default:
				how = fmt.Sprintf("it hadn't gone idle %s after being asked to wrap up", timeout)
			}
		}
	}
	said := ""
	if before == nil && strings.HasPrefix(how, "it went idle") {
		if text := lastSaidBy(path); text != "" {
			said = "\nIts last message:\n" + text
		}
	}
	state.LogActivity("close %s: %s", name, how)
	g = graceful{pid: pid, sessionID: f.SessionID, path: path, offset: offset, ref: ref, how: how, ranOut: ranOut, notice: body, idleAt: idleAt, since: since, end: end}
	// Its conversation ended while the process lives on (/clear, or a resume
	// in place): whatever runs there now isn't what was asked to wrap up, so
	// it's left running.
	if replaced && proc.PIDAlive(pid) {
		state.LogActivity("close %s: pid %d now runs another conversation, left running", name, pid)
		return "", g, fmt.Errorf("%s (pid %d): %s, and the process now runs another conversation, so nothing was stopped", name, pid, how)
	}
	if !proc.PIDAlive(pid) {
		g.exited = true
		if before == nil {
			CloseTab(tab)
		}
		return fmt.Sprintf("%s (pid %d): %s%s", name, pid, how, said), g, nil
	}
	return said, g, nil
}

// RunClose is `ccs close`.
func RunClose(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("close", flag.ContinueOnError)
	fs.SetOutput(stderr)
	force := fs.Bool("force", false, "stop it at once, with no turn to wrap up or hand over (for a stuck session); refused while it has open todos unless --todos answers")
	todos := fs.String("todos", "", "the user's answer for todos it still has open: move (to its parent's todos, then close) or leave (close, leaving them on its list); without it, open todos keep it running")
	graceful := fs.Bool("graceful", false, "the default now; kept so older scripts work")
	handover := fs.Bool("handover", false, "as the default, but refused (nothing sent or stopped) when it has no running parent or can't be sent the notice")
	timeout := fs.Duration("timeout", GracefulTimeout, "how long its turn may take before it is stopped anyway")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: ccs close [--force | --handover] [--todos move|leave] [--timeout 2m] <name>\n\n"+
			"Close the named session and its tab. A Claude Code session first gets a turn: it is asked to evaluate\n"+
			"its own todos (tick, drop, or hand items to its parent or a sibling) and send its parent its handover,\n"+
			"and is stopped once it goes idle (or at --timeout). If todos are still open then, it is left running\n"+
			"and you're asked: close it again with --todos move (to its parent's todos) or --todos leave.\n"+
			"Once closed, its PR and Slack claims and child sessions move to its parent, which is told.\n"+
			"A Codex or agy session gets no turn: it is stopped at once, unless it has open todos and no --todos.")
		fs.PrintDefaults()
	}
	// The name may come first, as it always did.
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
	if *force && (*graceful || *handover) {
		fmt.Fprintln(stderr, "ccs close: --force stops it at once: drop --graceful and --handover")
		return 2
	}
	var msg string
	var err error
	msg, err = Close(name, CloseOpts{Timeout: *timeout, Force: *force, Todos: *todos, RequireParent: *handover})
	if err != nil {
		fmt.Fprintln(stderr, "ccs close:", err)
		return 1
	}
	fmt.Fprintln(stdout, msg)
	return 0
}
