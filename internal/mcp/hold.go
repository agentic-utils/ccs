package mcp

// The holder: whoever owns serve-hook.sock (and serve-control.sock with it)
// holds the prompts `ccs hook permission` hands over until they're answered
// or let go to their tabs. Ownership is an flock on serve-hook.lock beside
// the sockets, held for as long as it owns them, so two owners can never
// bind at once and a crashed owner's lock goes with its process.
//
// `ccs serve --allow-write` always wins: finding the lock taken, it asks the
// owner to yield over the control socket; a TUI owner lets every held
// prompt go to its tab (no decision), closes both sockets and unlocks; a
// serve owner refuses. A TUI takes the lock only when it's free, and is
// otherwise a client of the owner, answering through the control socket.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// HoldConfig says how a holder holds.
type HoldConfig struct {
	Who string // the activity log's name for it: "serve" or "tui"
	// Wait is how long a prompt is held before it goes to its tab; nil or 0
	// holds it until it's answered, its session ends or Claude Code's own
	// limit on the hook (HookTimeout) passes.
	Wait    func() time.Duration
	MayHold func() bool // nil: always; false lets a new prompt go at once
	Yields  bool        // a TUI yields to ccs serve; ccs serve never does
	Now     func() time.Time
	OnYield func() // after it has yielded to ccs serve
}

// Holder holds prompts for whoever answers them: ccs serve's page, or the
// ccs TUI.
type Holder struct {
	cfg  HoldConfig
	book *promptBook

	mu      sync.Mutex
	rel     chan struct{} // closed to let every held prompt go
	lock    *os.File      // the flock; nil when not owning
	stops   []func()
	closing bool

	active atomic.Int32 // prompts held now, an answer on its way included

	// bound is, per session, the newest wait (statusUpdatedAt, epoch ms)
	// already bound to one of its copies, held or dropped: a later copy
	// binds only to a newer wait, never to its predecessor's.
	boundMu sync.Mutex
	bound   map[string]int64

	// handingOff: Handoff closed it, so its prompts are handed back for
	// the next holder (Retry), not let go to their tabs.
	handingOff atomic.Bool
}

// Active is how many prompts this holder has right now, held or with an
// answer still being delivered: an automatic update waits for none, so a
// question being answered isn't cut off by the restart (held ones come back).
func (h *Holder) Active() int { return int(h.active.Load()) }

// NewHolder makes a holder; Listen makes it the owner.
func NewHolder(cfg HoldConfig) *Holder {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Wait == nil {
		cfg.Wait = func() time.Duration { return 0 }
	}
	return &Holder{cfg: cfg, book: &promptBook{}, rel: make(chan struct{})}
}

// ErrHeldElsewhere: another holder owns the sockets (and wouldn't yield).
var ErrHeldElsewhere = errors.New("another ccs already holds prompts")

func holdLockPath() string { return filepath.Join(filepath.Dir(hookSockPath()), "serve-hook.lock") }

// takeoverPath marks a ccs serve taking the hold over: while it's fresh
// (takeoverFresh), no TUI claims the lock, so a TUI can't grab it in the
// moment between another TUI yielding and serve locking.
func takeoverPath() string { return filepath.Join(filepath.Dir(hookSockPath()), "serve-hook.takeover") }

const takeoverFresh = 10 * time.Second

// takeoverWait bounds how long ccs serve keeps asking owners to yield.
var takeoverWait = 5 * time.Second

func takeoverPending() bool {
	fi, err := os.Stat(takeoverPath())
	return err == nil && time.Since(fi.ModTime()) < takeoverFresh
}

// handoffPath marks a holder handing off (a restart into an update, a quit,
// a yield to ccs serve): written before its sockets close, removed when the
// next holder listens. While it's fresh (handoffFresh), a hook that finds
// no holder waits for the next one instead of leaving its question to the
// tab alone, since a question asked in the moments between two holders
// would otherwise never reach ccs.
func handoffPath() string { return filepath.Join(filepath.Dir(hookSockPath()), "serve-hook.handoff") }

// handoffFresh bounds how long a handoff is waited out: an update's restart
// takes a few seconds; a ccs that quit for good costs a hook this long,
// with its menu in its tab all the while. Atomic: tests change it while a
// hook from an earlier test may still be reading it.
var handoffFresh atomic.Int64

func init() { handoffFresh.Store(int64(30 * time.Second)) }

// handoffPending says a holder handed off within handoffFresh and none has
// taken over since.
func handoffPending() bool {
	fi, err := os.Stat(handoffPath())
	return err == nil && time.Since(fi.ModTime()) < time.Duration(handoffFresh.Load())
}

// markHandoff writes handoffPath, or touches it.
func markHandoff() {
	if f, err := os.OpenFile(handoffPath(), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600); err == nil {
		f.Close()
	}
	now := time.Now()
	os.Chtimes(handoffPath(), now, now)
}

// tryLock takes the ownership lock without waiting.
func tryLock() (*os.File, error) {
	path := holdLockPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, ErrHeldElsewhere
	}
	return f, nil
}

// Listen makes h the owner: it takes the lock (with takeOver, asking a TUI
// owner to yield first and waiting up to 3s for it) and opens both
// sockets. ErrHeldElsewhere when another owns them.
func (h *Holder) Listen(takeOver bool) error {
	if !takeOver && takeoverPending() {
		return ErrHeldElsewhere // ccs serve is taking the hold
	}
	lock, err := tryLock()
	if errors.Is(err, ErrHeldElsewhere) && takeOver {
		// Mark the takeover, so no TUI claims meanwhile, then ask whoever
		// owns now to yield, again each round, until the lock is ours or
		// takeoverWait passes. A ccs serve owner refuses: that's final.
		if f, ferr := os.OpenFile(takeoverPath(), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600); ferr == nil {
			f.Close()
		}
		defer os.Remove(takeoverPath())
		for deadline := time.Now().Add(takeoverWait); errors.Is(err, ErrHeldElsewhere) && time.Now().Before(deadline); {
			if _, yerr := controlCall(controlRequest{Op: "yield"}); yerr != nil && strings.Contains(yerr.Error(), "doesn't yield") {
				return fmt.Errorf("%w: %v", ErrHeldElsewhere, yerr)
			}
			for retry := time.Now().Add(200 * time.Millisecond); errors.Is(err, ErrHeldElsewhere) && time.Now().Before(retry); {
				time.Sleep(5 * time.Millisecond)
				lock, err = tryLock()
			}
		}
	}
	if err != nil {
		return err
	}
	// Owning the lock, any socket files left are a crashed owner's.
	stopHook, err := listenUnix(hookSockPath(), h.holdPrompt)
	if err != nil {
		lock.Close()
		return err
	}
	stopControl, err := listenUnix(ControlSockPath(), h.serveControl)
	if err != nil {
		stopHook()
		lock.Close()
		return err
	}
	os.Remove(handoffPath()) // taken over: a hook with no holder needn't wait any more
	h.mu.Lock()
	h.lock, h.stops, h.closing = lock, []func(){stopControl, stopHook}, false
	h.rel = make(chan struct{})
	h.mu.Unlock()
	state.LogActivity("%s: holding prompts from ccs hook permission", h.cfg.Who)
	return nil
}

// Owns says whether h owns the sockets now.
func (h *Holder) Owns() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lock != nil
}

func listenUnix(path string, handle func(net.Conn)) (func(), error) {
	os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go handle(c)
		}
	}()
	return func() { ln.Close(); os.Remove(path) }, nil
}

// ReleaseAll lets every held prompt go to its tab, with no decision.
func (h *Holder) ReleaseAll(why string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.book.list("")) > 0 {
		state.LogActivity("%s: letting every held prompt go to its tab: %s", h.cfg.Who, why)
	}
	close(h.rel)
	h.rel = make(chan struct{})
}

// Close lets every held prompt go, closes both sockets and unlocks.
// closing and the release happen together, so no prompt registers in
// between and stays held.
func (h *Holder) Close(why string) { h.close(why, false) }

// Handoff is Close for a holder going away while its prompts still want
// answering (a quit, a restart, a yield to ccs serve): each hook is told
// to retry, and dials the next holder, which holds it afresh.
func (h *Holder) Handoff(why string) { h.close(why, true) }

func (h *Holder) close(why string, retry bool) {
	h.mu.Lock()
	if len(h.book.list("")) > 0 && retry {
		state.LogActivity("%s: handing every held prompt back for a restart: %s", h.cfg.Who, why)
	} else if len(h.book.list("")) > 0 {
		state.LogActivity("%s: letting every held prompt go to its tab: %s", h.cfg.Who, why)
	}
	if !h.closing {
		h.handingOff.Store(retry)
	}
	h.closing = true
	close(h.rel)
	h.rel = make(chan struct{})
	stops, lock := h.stops, h.lock
	h.stops, h.lock = nil, nil
	h.mu.Unlock()
	if retry && lock != nil {
		markHandoff() // before the sockets close, so a hook that finds none waits for the next holder
	}
	for _, stop := range stops {
		stop()
	}
	if lock != nil {
		lock.Close() // drops the flock
	}
}

func (h *Holder) release() <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.rel
}

// holdSeam runs between holdPrompt's may-hold check and its registration,
// under the holder's lock; nil but in tests.
var holdSeam func(*Holder)

// holdPrompt keeps one hook's prompt until it's answered or let go.
func (h *Holder) holdPrompt(c net.Conn) {
	defer c.Close()
	// Only this user's own hooks: the socket's 0600 should already see to it.
	if uid, err := peerUID(c); err != nil || uid != uint32(os.Getuid()) {
		state.LogActivity("%s: refused a hook connection from uid %d (%v)", h.cfg.Who, uid, err)
		return
	}
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	if !sc.Scan() {
		return
	}
	var hello hookHello
	if json.Unmarshal(sc.Bytes(), &hello) != nil || hello.Nonce == "" || hello.Request.SessionID == "" || hello.Request.ToolName == "" {
		return
	}
	req := hello.Request
	c.SetReadDeadline(time.Time{})
	c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if json.NewEncoder(c).Encode(hookReply{Nonce: hello.Nonce, Held: true}) != nil {
		return
	}
	letGo := func(why string, retry bool) {
		if retry {
			state.LogActivity("%s: handed %s's %s prompt back for a restart: %s", h.cfg.Who, shortID(req.SessionID), req.ToolName, why)
		} else {
			state.LogActivity("%s: let %s's %s prompt go to its tab: %s", h.cfg.Who, shortID(req.SessionID), req.ToolName, why)
		}
		c.SetWriteDeadline(time.Now().Add(5 * time.Second))
		json.NewEncoder(c).Encode(hookReply{Nonce: hello.Nonce, Retry: retry})
	}
	// A hook that knows its own wait (a re-registration after a restart, or
	// one that read it at its start) is held on exactly that wait, and only
	// while its session still shows it: a copy whose wait is over is never
	// listed.
	if hello.WaitAt > 0 {
		if ls, ok := liveSessions()[req.SessionID]; ok && (ls.Stat.Status != "waiting" || ls.Stat.Since.UnixMilli() != hello.WaitAt) {
			letGo("its wait was already over", false)
			return
		}
	}
	// The may-hold check and the registration happen under one lock, the
	// one ReleaseAll and Close take, so a blur or a yield either comes
	// before (and it isn't held) or closes the very channel it captured.
	p := &heldPrompt{id: newPromptID(), nonce: hello.Nonce, req: req, at: h.cfg.Now(), reply: make(chan hookReply, 1), drop: make(chan struct{})}
	h.mu.Lock()
	if h.closing || (h.cfg.MayHold != nil && !h.cfg.MayHold()) {
		retry := h.closing && h.handingOff.Load()
		h.mu.Unlock()
		letGo("not holding now", retry)
		return
	}
	if hello.WaitAt > 0 {
		p.waitAt.Store(hello.WaitAt)
		h.noteBound(req.SessionID, hello.WaitAt)
	}
	if holdSeam != nil {
		holdSeam(h)
	}
	rel := h.rel
	h.book.add(p)
	h.active.Add(1)
	h.mu.Unlock()
	defer h.active.Add(-1) // once the handler returns: after any reply is written
	defer h.book.take(p.id)
	state.LogActivity("%s: holding %s's %s prompt %s", h.cfg.Who, shortID(req.SessionID), req.ToolName, p.id)

	gone := make(chan struct{}) // the hook went away: Claude Code killed it, or the session ended
	go func() {
		buf := make([]byte, 1)
		c.Read(buf)
		close(gone)
	}()
	// No limit unless one is set (ccs serve's --hook-wait): a held prompt
	// stays until it's answered here or in its tab, its session ends, or
	// Claude Code stops the hook (HookTimeout). Claude Code shows the same
	// menu in its tab all the while, so holding takes nothing from it.
	var limit <-chan time.Time
	wait := h.cfg.Wait()
	if wait > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
		limit = t.C
	}
	// letGoOrAnswer: let it go to its tab, unless an answer has already
	// taken it from the book (confirmed with y, about to be delivered): an
	// answer you've confirmed goes through even if ccs loses focus or the
	// wait ends a moment later, never reported as sent but dropped.
	letGoOrAnswer := func(why string, retry bool) {
		if h.book.take(p.id) != nil {
			letGo(why, retry)
			return
		}
		// Taken by an answer (its reply comes) or by a drop (Reconcile, or
		// an answer refused once its tab settled it): wake on either.
		select {
		case r := <-p.reply:
			r.Nonce = p.nonce
			c.SetWriteDeadline(time.Now().Add(5 * time.Second))
			json.NewEncoder(c).Encode(r)
		case <-p.drop:
			letGo(p.why, false)
		}
	}
	for {
		select {
		case r := <-p.reply:
			r.Nonce = p.nonce
			c.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if err := json.NewEncoder(c).Encode(r); err != nil {
				state.LogActivity("%s: answering prompt %s failed: %v", h.cfg.Who, p.id, err)
			}
			return
		case <-gone:
			state.LogActivity("%s: %s's prompt %s ended before an answer", h.cfg.Who, shortID(req.SessionID), p.id)
			return
		case <-p.drop: // already taken from the book: no answer can be on its way
			letGo(p.why, false)
			return
		case <-rel:
			h.mu.Lock()
			retry := h.closing && h.handingOff.Load()
			h.mu.Unlock()
			letGoOrAnswer("released", retry)
			return
		case <-limit:
			letGoOrAnswer(fmt.Sprintf("no answer within %s", wait), false)
			return
		}
	}
}

// tabGrace is how long a held prompt's session may go without showing
// `waiting` before the prompt counts as settled in its tab anyway (the
// status is written a moment after the hook starts).
var tabGrace = 10 * time.Second

// waitSlack is how far before a prompt's arrival its own wait may be
// stamped: the hook and the status write happen within a second of each
// other, in either order.
const waitSlack = 2 * time.Second

// pidAlive is proc.PIDAlive; stubbed in tests.
var pidAlive = proc.PIDAlive

// procStart is a process's start time (whole seconds, as ps gives it); not
// ok when it can't be read. Stubbed in tests.
var procStart = func(pid int) (time.Time, bool) {
	t, ok := proc.ProcessStartTimes(map[string]int{strconv.Itoa(pid): pid})[pid]
	return t, ok
}

// sameProcess says whether pid is still the claude process last seen for a
// session: alive, and (when its start time was read) started at the same
// time, so a recycled pid doesn't count.
func sameProcess(pid int, start int64) bool {
	if !pidAlive(pid) {
		return false
	}
	if start == 0 {
		return true
	}
	t, ok := procStart(pid)
	return !ok || t.Unix() == start
}

// Reconcile drops the held prompts their session no longer waits on.
// Claude Code shows the same menu in the session's tab while the hook
// holds it, and doesn't stop the hook when it's answered there, so without
// this ccs would keep an answerable copy of a settled prompt. live is a
// sessions.ScanSessions result; the TUI calls this from its live tick and
// ccs serve from its own loop, every 2s.
func (h *Holder) Reconcile(live map[string]sessions.LiveSession) {
	now := h.cfg.Now()
	for _, p := range h.book.list("") {
		if why := h.settled(p, live, now); why != "" {
			h.drop(p, why)
		}
	}
}

// settled says why p's prompt is no longer waiting in its session ("" if it
// still is, or it can't be told).
//
// Measured on Claude Code 2.1.328: a session asks one permission or
// question at a time, even for tool calls made together. Each prompt gets
// its own hook run and its own wait, a `waiting` status with a newer
// statusUpdatedAt, written within about a second of the hook starting.
// Answering it in the tab sets `busy` (about a second), then the next
// prompt's wait with a newer time, or `idle`. So each prompt is bound to the
// first wait stamped no earlier than its arrival (less waitSlack); an older
// wait still on show is the file not caught up yet, never this prompt's.
// Once bound, the status leaving `waiting` with a stamp no older than that
// wait, or a newer wait, means it was answered in its tab; a status stamped
// before the wait is a scan read before it began, and changes nothing. A session missing from a scan (file unreadable or
// mid-rewrite) is unknown and keeps the copy; it ends only when its claude
// process, as last seen, has exited.
//
// A copy binds only to a wait newer than any an earlier copy of the same
// session bound to (Holder.bound): the slack can't make it take its
// predecessor's wait, which would then be "answered" and drop it.
func (h *Holder) settled(p *heldPrompt, live map[string]sessions.LiveSession, now time.Time) string {
	ls, ok := live[p.req.SessionID]
	pid := int(p.pid.Load())
	// A resumed session can have the same ID and a different process.
	// Its wait belongs to a different hook. Keep the original binding.
	if !ok || pid > 0 && ls.PID > 0 && ls.PID != pid {
		if pid > 0 && !sameProcess(pid, p.start.Load()) {
			return "its session ended"
		}
		return ""
	}
	if ls.PID > 0 && p.pid.CompareAndSwap(0, int64(ls.PID)) {
		st := int64(0)
		if t, ok := procStart(ls.PID); ok {
			st = t.Unix()
		}
		p.start.Store(st)
	}
	if p.req.Agent == transcript.KindAgy || p.req.Agent == transcript.KindCodex {
		// agy and Codex show the question only once the hook lets it
		// through, so its tab can't have answered it: only the session ending (above)
		// settles it.
		return ""
	}
	at := int64(0)
	if !ls.Stat.Since.IsZero() {
		at = ls.Stat.Since.UnixMilli()
	}
	was := p.waitAt.Load()
	switch ls.Stat.Status {
	case "":
		return "" // status not read this time
	case "waiting":
		switch {
		case was == 0 && at == 0:
			p.waitAt.Store(-1) // its file has no time: bound, without one
		case was == 0 && at < p.at.Add(-waitSlack).UnixMilli():
			return "" // an older wait still on show: not this prompt's yet
		case was == 0 && !h.bindWait(p.req.SessionID, at):
			return "" // an earlier copy's wait: not this prompt's yet
		case was == 0:
			p.waitAt.Store(at)
		case was > 0 && at > was:
			return "answered in its tab" // the next prompt's wait
		}
		return ""
	}
	if was > 0 && at > 0 && at < was {
		// A status stamped before this prompt's own wait was read before
		// that wait began: a live tick's scan started just ahead of the
		// hook (the session busy on the call that asks) and applied after
		// it registered. Answering it in its tab stamps a newer status.
		return ""
	}
	if was == 0 && now.Sub(p.at) < tabGrace {
		return "" // not shown as waiting yet
	}
	return "answered in its tab"
}

// bindWait records at as bound for session when it's newer than any wait an
// earlier copy bound to; false (and nothing recorded) when it isn't.
func (h *Holder) bindWait(session string, at int64) bool {
	h.boundMu.Lock()
	defer h.boundMu.Unlock()
	if h.bound == nil {
		h.bound = map[string]int64{}
	}
	if at <= h.bound[session] {
		return false
	}
	h.bound[session] = at
	return true
}

// noteBound records at as bound for session, keeping the newest.
func (h *Holder) noteBound(session string, at int64) {
	h.boundMu.Lock()
	defer h.boundMu.Unlock()
	if h.bound == nil {
		h.bound = map[string]int64{}
	}
	h.bound[session] = max(h.bound[session], at)
}

// drop lets p go with no decision, unless an answer took it first.
func (h *Holder) drop(p *heldPrompt, why string) {
	if h.book.take(p.id) == nil || p.drop == nil {
		return
	}
	p.letGoNow(why)
}

// The phone and the terminal both check the original session before
// claiming a prompt and immediately before sending the answer. A missed
// scan alone is inconclusive. An exited or replaced process is not.
func (h *Holder) answerPrompt(p *heldPrompt, reply hookReply, gone string) (time.Time, string) {
	check := func(live map[string]sessions.LiveSession) string {
		if why := h.settled(p, live, h.cfg.Now()); why != "" {
			return why
		}
		if start := p.start.Load(); start != 0 && !sameProcess(int(p.pid.Load()), start) {
			return "its session ended"
		}
		return ""
	}
	refused := func(why string) (time.Time, string) {
		if why == "answered in its tab" {
			return time.Time{}, "answered in its tab already: nothing was sent"
		}
		return time.Time{}, "The session ended. No answer was sent."
	}
	if why := check(liveSessions()); why != "" {
		h.drop(p, why)
		return refused(why)
	}
	if p = h.book.take(p.id); p == nil {
		return time.Time{}, gone
	}
	live := liveSessions()
	if why := check(live); why != "" {
		if p.drop != nil {
			p.letGoNow(why)
		}
		return refused(why)
	}
	p.reply <- reply
	return live[p.req.SessionID].Stat.Since, ""
}

// serveControl answers one control request: list, answer or yield.
func (h *Holder) serveControl(c net.Conn) {
	defer c.Close()
	if uid, err := peerUID(c); err != nil || uid != uint32(os.Getuid()) {
		state.LogActivity("%s: refused a control connection from uid %d (%v)", h.cfg.Who, uid, err)
		return
	}
	c.SetDeadline(time.Now().Add(5 * time.Second))
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 4096), 64<<10)
	if !sc.Scan() {
		return
	}
	var req controlRequest
	var reply controlReply
	if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
		reply.Error = "bad request"
	} else if req.Op == "yield" {
		if !h.cfg.Yields {
			reply.Error = "ccs serve holds prompts here and doesn't yield"
		} else {
			reply.Text = "yielding"
		}
	} else {
		reply = h.control(req, tuiUser)
	}
	json.NewEncoder(c).Encode(reply)
	if req.Op == "yield" && h.cfg.Yields {
		h.Handoff("ccs serve took over holding prompts")
		if h.cfg.OnYield != nil {
			h.cfg.OnYield()
		}
	}
}

// control is a list or an answer, from the control socket or, for a TUI
// that owns the hold, called directly (Answer, List).
func (h *Holder) control(req controlRequest, who string) controlReply {
	switch req.Op {
	case "list":
		return controlReply{Prompts: heldList(h.book)}
	case "answer":
		gone := "that prompt isn't waiting any more (answered, shown in its tab, or ended): nothing was sent"
		p := h.book.get(req.Prompt)
		if p == nil {
			return controlReply{Error: gone}
		}
		reply, what, err := promptDecision(p, req.Choice, req.Answers, req.Other, req.Notes, who)
		if err != nil {
			return controlReply{Error: err.Error()}
		}
		if _, failure := h.answerPrompt(p, reply, gone); failure != "" {
			return controlReply{Error: failure}
		}
		state.LogActivity("%s: %s settled %s's %s prompt %s: %s", h.cfg.Who, who, shortID(p.req.SessionID), p.req.ToolName, p.id, req.Choice)
		return controlReply{Text: what}
	}
	return controlReply{Error: fmt.Sprintf("unknown op %q", req.Op)}
}

// List is the prompts h holds, for a TUI that owns the hold.
func (h *Holder) List() []HeldPrompt { return heldList(h.book) }

// Answer settles a prompt h holds, as the control socket's answer does.
func (h *Holder) Answer(id, choice string, labels map[int][]string, other map[int]bool, notes map[int]string) (string, error) {
	r := h.control(controlRequest{Op: "answer", Prompt: id, Choice: choice, Answers: labelAnswers(labels), Other: otherFlags(other), Notes: noteFields(notes)}, tuiUser)
	if r.Error != "" {
		return "", errors.New(r.Error)
	}
	return r.Text, nil
}

func noteFields(notes map[int]string) map[string]string {
	out := map[string]string{}
	for i, n := range notes {
		if n != "" {
			out["q"+strconv.Itoa(i)] = n
		}
	}
	return out
}

func otherFlags(other map[int]bool) map[string]bool {
	out := map[string]bool{}
	for i, on := range other {
		if on {
			out["q"+strconv.Itoa(i)] = true
		}
	}
	return out
}

func labelAnswers(labels map[int][]string) map[string][]string {
	answers := map[string][]string{}
	for i, ls := range labels {
		answers["q"+strconv.Itoa(i)] = ls
	}
	return answers
}
