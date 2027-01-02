package sessions

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Every close of a Claude Code session gives it a turn first: a notice asks
// it to review its own todos (tick what's done, drop what's stale, hand open
// items to its parent or a sibling and tick them), ccs waits until it goes
// idle (at most CloseOpts.Timeout), then stops it and hands what it owned
// (PR and Slack claims, child sessions) to its parent, which is told.
//
// A session with todos still open is never stopped unless the user has
// said what to do with them (CloseOpts.Todos: move them to the parent's
// todos, or leave them on its list): without an answer the close leaves it
// running and fails with an *OpenTodosError, which the TUI turns into a
// question and the tools pass back to their caller (and Close tells the
// parent) to ask the user. That holds at the timeout too, for force, and
// for a session ccs can't send a notice to (Codex, agy, no socket), which
// gets no turn and is checked before it's stopped.

// Todos answers: what the user said to do with open todos.
const (
	TodosMove  = "move"  // to the parent's todos list, then close
	TodosLeave = "leave" // close and leave them on its own list
)

// CloseProcess identifies the process chosen by an interactive close.
// PID zero leaves selection to the usual name and session checks.
type CloseProcess struct {
	PID   int
	Start string
}

// check supplements SameSession. A resume can run the same thread
// under a new pid, or reuse the original pid after a delay.
func (p CloseProcess) check(pid int) error {
	if p.PID == 0 {
		return nil
	}
	if pid != p.PID {
		return errors.New("the session process changed, so nothing was stopped")
	}
	if p.Start != "" {
		if same, known := sameStart(p.Start, startOf(pid)); !known || !same {
			return errors.New("cannot verify the original process start, so nothing was stopped")
		}
	}
	return nil
}

// CloseOpts is how Close closes a session.
type CloseOpts struct {
	Process CloseProcess
	ID      string        // the session it must still be ("" any)
	Timeout time.Duration // the turn's cap; 0 is GracefulTimeout
	// Force stops it at once, with no turn and no handover of claims or
	// children; still refused with open todos unless Todos answers.
	Force         bool
	OnSent        func(pid int)     // called once the notice is sent, before the wait
	OnReceiptWait func(ReceiptWait) // called once if still waiting for the Codex parent
	// Why, when set, opens the notice: who is closing it and why (the
	// reaper says it has sat idle with nothing open).
	Why string
	// Todos is the user's answer for todos left open: TodosMove,
	// TodosLeave, or "" (not answered: open todos keep it running).
	Todos string
	// SkipTurn stops it at once but still hands over (claims, children,
	// todos as answered): for a close the user answered right after its
	// turn held it, as ^X K's question does.
	SkipTurn bool
	pending  *OpenTodosError
	// RequireParent refuses (nothing sent or stopped) when it has no
	// running parent to hand over to, and when the notice can't be sent:
	// ccs close --handover, ^X W.
	RequireParent bool
}

// WithOpenTodos binds the answer to the destination and report of the original turn.
func (o CloseOpts) WithOpenTodos(e *OpenTodosError) CloseOpts {
	o.pending = e
	return o
}

// OpenTodosError is a close held because the session still has open
// todos and the user hasn't said what to do with them: it is still running.
type OpenTodosError struct {
	parentID, parentKind string
	turn                 graceful
	Name                 string
	Items                []Item
	Parent               string // its running parent, "" none
	How                  string // how its turn ended, "" when it had none
}

func (e *OpenTodosError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "not closed: %s still has %d open todo(s)", e.Name, len(e.Items))
	b.WriteString(unticked(e.How))
	fmt.Fprintf(&b, ": %s. It is still running. Ask the user what to do with them, then close it again with todos %q", todoTexts(e.Items), TodosLeave)
	b.WriteString(" (close it, leaving them on its list)")
	if e.Parent != "" {
		fmt.Fprintf(&b, " or %q (move them to %s's todos, then close it)", TodosMove, e.Parent)
	}
	b.WriteString(", or leave it running")
	return b.String()
}

// unticked is what the parent's notice says of todos still open after a
// wrap-up turn that ended as how: that it was asked to settle them first
// and didn't. "" when it had no turn.
func unticked(how string) string {
	if how == "" {
		return ""
	}
	return fmt.Sprintf(" that it didn't tick, cancel, drop or hand over in its wrap-up turn (%s), though it was asked to first", how)
}

// errNoNotice marks a turn that couldn't start because no notice could
// reach the session: Close then stops it at once.
var errNoNotice = errors.New("no notice could be sent")

// CheckInbox is installed by mcp, which owns the message store.
var CheckInbox = func(id string) error { return nil }

// Close closes the one running session called name as described above. No
// automatic restart stops it, or the parent it hands over to, meanwhile.
func Close(name string, o CloseOpts) (string, error) {
	names := []string{name}
	if p, err := parentOf(name, o.ID); err == nil {
		names = append(names, p.Name)
	}
	defer HoldClosing(names...)()
	return closeNow(name, o)
}

func closeNow(name string, o CloseOpts) (string, error) {
	switch o.Todos {
	case "", TodosMove, TodosLeave:
	default:
		return "", fmt.Errorf("todos %q: answer %q or %q", o.Todos, TodosMove, TodosLeave)
	}
	if o.Timeout <= 0 {
		o.Timeout = GracefulTimeout
	}
	if pid := o.Process.PID; pid != 0 {
		if err := SameSession(name, pid, o.ID); err != nil {
			return "", err
		}
		if err := o.Process.check(pid); err != nil {
			return "", err
		}
	}
	p, perr := parentOf(name, o.ID)
	if e := o.pending; e != nil && (e.Name != name || e.Parent != p.Name || e.parentID != p.ID || e.parentKind != p.Kind) {
		return "", fmt.Errorf("handover destination changed while answering open todos for %s", name)
	}
	if perr != nil && (o.RequireParent || !o.Force && parentKind(name, o.ID) == transcript.KindCodex) {
		return "", perr
	}
	var parent *HandoverParent
	if perr == nil {
		parent = &p
	}
	if o.Todos == TodosMove && parent == nil {
		return "", fmt.Errorf("todos %q: %v; answer %q to close it and leave them on its list", TodosMove, perr, TodosLeave)
	}
	// hold keeps it running while todos are open and unanswered.
	hold := func(id, how string) error {
		if !o.Force {
			if err := CheckInbox(id); err != nil {
				return fmt.Errorf("%s left running: %w", name, err)
			}
		}
		if o.Force && o.Todos == TodosLeave {
			return nil
		}
		open, err := checkedOpenTodos(name, id)
		if err != nil {
			return fmt.Errorf("%s left running: cannot read todos (%w). Repair lists.json and retry, or force close with todos %q to leave them in place", name, err, TodosLeave)
		}
		if o.Todos != "" {
			return nil
		}
		if len(open) > 0 {
			e := &OpenTodosError{Name: name, Items: open, How: how}
			if parent != nil {
				e.Parent = parent.Name
				e.parentID, e.parentKind = parent.ID, parent.Kind
				tellParent(name, *parent, fmt.Sprintf("%s was asked to close, but it still has %d open todo(s)%s: %s. So it is still running. Ask the user what to do with them: close it with todos %q (they move to your todos) or %q (they stay on its list), or leave it running.", name, len(open), unticked(how), todoTexts(open), TodosMove, TodosLeave))
			}
			return e
		}
		return nil
	}
	if o.Force {
		id := o.ID
		if id == "" {
			id = idOfNamed(name)
		}
		if err := hold(id, ""); err != nil {
			return "", err
		}
		msg, err := o.Process.closeNamed(name, id)
		if err != nil {
			return "", err
		}
		return msg + moveTodosAnswered(name, id, parent, o.Todos), nil
	}
	// A Codex parent has no socket. Forward the child's report before
	// signalling it, then recheck both ends after the queue call.
	confirmed := false
	stop := o.Process.closeNamed
	prepare := func(g *graceful) error {
		if err := hold(g.sessionID, g.how); err != nil {
			var held *OpenTodosError
			if errors.As(err, &held) {
				held.turn = *g
			}
			return err
		}
		if p.Kind != transcript.KindCodex {
			return nil
		}
		id := g.sessionID
		if id == "" || idOfNamed(name) != id {
			return fmt.Errorf("cannot verify child %s", name)
		}
		path := g.path
		var child LiveSession
		if path == "" {
			path = transcript.CodexRollout(id)
			if path != "" {
				child = LiveCodexSessions()[id]
				if !child.Codex || child.Unverified || child.Start == "" || child.PID <= 0 || len(child.Copies) != 0 {
					return fmt.Errorf("cannot verify a single Codex process for %s", name)
				}
			}
		}
		before, statErr := os.Stat(path)
		if path != "" && statErr != nil {
			return statErr
		}
		said := ""
		if g.path != "" {
			if err := g.checkIdle(name); err != nil {
				return err
			}
			var err error
			said, err = g.claudeReport()
			if err != nil {
				return fmt.Errorf("cannot hand over %s: %w", name, err)
			}
		} else if path != "" {
			if c, err := transcript.ParseCodexFile(path, time.Time{}, 0); err == nil && c != nil && c.SessionID == id {
				said = lastAssistant(c)
			}
		}
		if strings.TrimSpace(said) == "" {
			return fmt.Errorf("cannot hand over %s to %s: missing assistant report", name, p.Name)
		}
		if pid := o.Process.PID; pid > 0 {
			if child.Codex {
				pid = child.PID
			}
			if err := o.Process.check(pid); err != nil {
				return err
			}
			if err := SameSession(name, pid, id); err != nil {
				return err
			}
		}
		if err := p.deliverWaiting(name, id, fmt.Sprintf("Handover from %s (%s) before close:\n%s", name, id, said), o.Timeout, o.OnReceiptWait); err != nil {
			return fmt.Errorf("handover to %s failed: %w", p.Name, err)
		}
		check := func() error {
			if idOfNamed(name) != id {
				return fmt.Errorf("child changed during handover")
			}
			if child.Codex {
				current := LiveCodexSessions()[id]
				if !current.Codex || current.Unverified || current.PID != child.PID || current.Start != child.Start || len(current.Copies) != 0 || transcript.CodexRollout(id) != path {
					return fmt.Errorf("Codex process or transcript changed during handover")
				}
			}
			if g.path != "" {
				if err := g.checkIdle(name); err != nil {
					return err
				}
			}
			now, err := os.Stat(path)
			if err != nil || !sameWrapFile(before, now) {
				return fmt.Errorf("child transcript changed during handover")
			}
			return nil
		}
		if err := check(); err != nil {
			return err
		}
		// Recheck both kinds of child after terminal discovery. A newer
		// prompt or an unread inbox item takes priority even after receipt.
		pid := g.pid
		if child.Codex {
			pid = child.PID
		}
		final := func() error {
			if err := o.Process.check(pid); err != nil {
				return err
			}
			if err := p.verifyQueue(name, id); err != nil {
				return err
			}
			if err := hold(id, g.how); err != nil {
				return err
			}
			return check()
		}
		g.check = final
		stop = func(name, id string) (string, error) { return CloseChecked(name, pid, id, final) }
		confirmed = true
		return hold(id, g.how)
	}
	if o.SkipTurn {
		id := o.ID
		if id == "" {
			id = idOfNamed(name)
		}
		g := graceful{sessionID: id}
		if o.pending != nil {
			g = o.pending.turn
			if g.sessionID != id {
				return "", errors.New("the child changed while answering open todos")
			}
		}
		if err := prepare(&g); err != nil {
			return "", err
		}
		msg, err := stop(name, id)
		if err != nil {
			return "", err
		}
		g.how = "stopped once the user answered for its open todos"
		return msg + afterClose(name, g, parent, perr, o.Todos), nil
	}
	notice := func(ref string) string { return graceNoticeText(o.Timeout, ref, o.Why, parent, name) }
	msg, g, err := closeGracefulVia(name, o, notice, prepare)
	switch {
	case errors.Is(err, errNoNotice) && (!o.RequireParent || p.Kind == transcript.KindCodex && LiveCodexSessions()[idOfNamed(name)].Codex):
		// Codex, agy, no socket, or a send that failed: no turn, so its
		// todos are checked now, and it's stopped as it is.
		state.LogActivity("close %s: no wrap-up notice sent. Checking outstanding work and handover before stopping", name)
		id := o.ID
		if id == "" {
			id = idOfNamed(name)
		}
		if herr := prepare(&graceful{sessionID: id}); herr != nil {
			return "", herr
		}
		if msg, err = stop(name, id); err != nil {
			return "", err
		}
		g = graceful{sessionID: id, how: "stopped without a wrap-up turn"}
	case errors.Is(err, errNoNotice):
		return "", errors.Unwrap(err)
	case err != nil:
		return "", err
	}
	// If it exited on its own, closeGracefulVia had no signal to send
	// and skipped prepare. Never transfer work on an assumed receipt.
	if p.Kind == transcript.KindCodex && !confirmed {
		return msg, fmt.Errorf("%s exited on its own. Handover to %s unconfirmed. Claims, children and todos remain in place", name, p.Name)
	}
	return msg + afterClose(name, g, parent, perr, o.Todos), nil
}

// parentKind is the kind of the parent recorded for the session called name
// with id, "" for Claude Code or none.
func parentKind(name, id string) string {
	r, _ := recordOf(name, id)
	return r.ParentKind
}

// idOfNamed is the session id the one running session called name has
// now, "" when that can't be told.
func idOfNamed(name string) string {
	if pids, err := Named(name); err == nil && len(pids) == 1 {
		if got, err := IdentityOf(pids[0]); err == nil {
			return got
		}
	}
	return ""
}

// moveTodosAnswered moves the closed session's open todos to its parent
// when the user answered TodosMove, returning what the result adds.
func moveTodosAnswered(name, id string, p *HandoverParent, answer string) string {
	open := openTodos(name, id)
	if len(open) == 0 {
		return ""
	}
	if answer != TodosMove || p == nil {
		state.LogActivity("close %s: %d open todo(s) left on its list, as asked", name, len(open))
		return fmt.Sprintf("\n%d open todo(s) left on its list, as asked: %s", len(open), todoTexts(open))
	}
	moved, err := MoveOpenTodos(name, id, *p)
	if err != nil {
		state.LogActivity("close %s: couldn't move all its open todos to %s: %v", name, p.Name, err)
	}
	state.LogActivity("close %s: moved %d open todo(s) to %s, as asked", name, len(moved), p.Name)
	return fmt.Sprintf("\nmoved %d open todo(s) to %s's todos, as asked", len(moved), p.Name)
}

// tellParent sends p an automatic notice about child, if it still runs as
// it did; failures are only logged.
func tellParent(child string, p HandoverParent, text string) {
	if p.Kind == transcript.KindCodex {
		if err := p.queue(child, idOfNamed(child), text); err != nil {
			state.LogActivity("close %s: %v", child, err)
		}
		return
	}
	f, err := ReadSessionFile(p.PID)
	if err != nil || f.SessionID != p.ID {
		state.LogActivity("close %s: %s isn't running as it was, so it wasn't told", child, p.Name)
		return
	}
	if err := SendCloseNotice(p.PID, f, text); err != nil {
		state.LogActivity("close %s: couldn't tell %s: %v", child, p.Name, err)
	}
}

// CloseHandover is Close refusing when there is no running parent to hand
// over to, or no notice can be sent: ccs close --handover and ^X W.
func CloseHandover(name, id string, timeout time.Duration, onSent func(pid int)) (string, error) {
	return Close(name, CloseOpts{ID: id, Timeout: timeout, OnSent: onSent, RequireParent: true})
}

// closeGracefulVia is closeGraceful, with a refusal because no notice could
// be sent wrapped in errNoNotice (the reason underneath, for errors.Unwrap).
func closeGracefulVia(name string, o CloseOpts, notice func(string) string, hold func(*graceful) error) (string, graceful, error) {
	msg, g, err := closeGracefulHold(name, o, notice, hold)
	if err != nil && g.noNotice {
		return "", g, &noNoticeErr{err}
	}
	return msg, g, err
}

type noNoticeErr struct{ err error }

func (e *noNoticeErr) Error() string        { return e.err.Error() }
func (e *noNoticeErr) Unwrap() error        { return e.err }
func (e *noNoticeErr) Is(target error) bool { return target == errNoNotice }

// graceNoticeText is what the session is asked: review its todos, hand
// open items to its parent (or a sibling), then the handover (with a
// parent) or the wrap-up (without one). why opens it when set.
func graceNoticeText(timeout time.Duration, ref, why string, p *HandoverParent, name string) string {
	var b strings.Builder
	if why != "" {
		b.WriteString(why + " ")
	}
	if p == nil {
		b.WriteString(closeNoticeText(timeout, ref, true))
		b.WriteString(" This session has no running parent to hand todo items to.")
		return b.String()
	}
	sibs := siblingsOf(name, *p)
	to := p.Name
	if len(sibs) > 0 {
		to += " or a sibling better placed for it (" + strings.Join(sibs, ", ") + ")"
	}
	if p.Kind == transcript.KindCodex {
		b.WriteString(strings.Replace(closeNoticeText(timeout, ref, true), todosStep("", true), todosStep(to, true), 1))
		b.WriteString(" ccs will forward your final message to " + p.Name + " as your handover.")
		return b.String()
	}
	b.WriteString(handoverNoticeText(timeout, ref, *p, to, true))
	return b.String()
}

// siblingsOf is the running sessions recorded under p, child aside, by the
// name each has now, at most a handful.
func siblingsOf(child string, p HandoverParent) []string {
	running := map[string]string{}
	for id, s := range ScanSessions(nil) {
		if !s.Codex && !s.Agy && s.Stat.Name != "" {
			running[id] = s.Stat.Name
		}
	}
	f := LoadParents().Current(running)
	x := newIdentities(f)
	var out []string
	for k, r := range f.Parents {
		name := cmp.Or(r.Child, k)
		id := r.ChildID
		if running[id] == "" {
			id = IDNamed(running, name) // a /clear since, or no id recorded
		}
		if id == "" || name == child || slices.Contains(out, name) ||
			!x.stillIs(ListActor{Name: name, ID: id}, ListActor{Name: name, ID: r.ChildID}) ||
			!x.stillIs(ListActor{Name: p.Name, ID: p.ID}, ListActor{Name: r.Parent, ID: r.ParentID}) {
			continue
		}
		out = append(out, name)
	}
	slices.Sort(out)
	if len(out) > 6 {
		out = out[:6]
	}
	return out
}

// afterClose hands what the closed session owned to its parent (its PR and
// Slack claims, its children; its open todos when the user answered
// TodosMove), logs it and tells the parent, returning what the close result
// adds. With no parent, its open todos are only reported.
func afterClose(name string, g graceful, p *HandoverParent, perr error, answer string) string {
	open := openTodos(name, g.sessionID)
	if p != nil && p.Kind == transcript.KindCodex {
		if err := p.verifyQueue(name, g.sessionID); err != nil {
			return fmt.Sprintf("\n%v; claims, children and todos left in place", err)
		}
	}
	if p == nil {
		why := "no running parent"
		if perr != nil {
			why = perr.Error()
		}
		state.LogActivity("close %s: no parent to hand over to (%s); %d open todo(s) left on its list", name, why, len(open))
		if len(open) == 0 {
			return ""
		}
		return fmt.Sprintf("\nno running parent to hand over to; %d open todo(s) left on its list, as asked: %s", len(open), todoTexts(open))
	}
	seen := p.Kind == "" && g.path != "" && handoverSeen(g.path, g.offset, *p)
	// The stop has already succeeded. Keep partial progress and tell
	// both parties which work still needs attention.
	var warnings strings.Builder
	warn := func(what string, err error) {
		if err == nil {
			return
		}
		if warnings.Len() == 0 {
			warnings.WriteString("\nHandover incomplete.")
		}
		fmt.Fprintf(&warnings, " CCS could not move %s to %s (%v).", what, p.Name, err)
	}
	var claims []string
	var err error
	if MoveClaims != nil && g.sessionID != "" {
		claims, err = MoveClaims(g.sessionID, p.Name)
		warn("all claims", err)
	}
	children, kept, childErr := moveChildren(name, g.sessionID, *p, p.Kind, "handover", true)
	warn("child sessions", childErr)
	var moved []Item
	left := open
	if answer == TodosMove && len(open) > 0 {
		moved, err = MoveOpenTodos(name, g.sessionID, *p)
		warn("all open todos", err)
		left = openTodos(name, g.sessionID)
	}
	if warnings.Len() > 0 {
		state.LogActivity("close %s: %s", name, strings.TrimSpace(warnings.String()))
	}
	seenText := "not seen"
	if p.Kind == transcript.KindCodex {
		seenText = recordedHandover
	} else if seen {
		seenText = "seen"
	}
	state.LogActivity("close %s: handed over to %s (handover message: %s); moved claims %v, children %v (%d closed left under it), %d todo(s); %d todo(s) left open", name, p.Name, seenText, claims, children, kept, len(moved), len(left))
	said := ""
	if p.Kind == "" && !seen && g.path != "" {
		said = lastSaidBy(g.path)
	}
	todoSummary := todosNote(moved, left, p.Name, answer)
	tell := handoverParentNote(name, g, seenText, said, claims, children, kept) + warnings.String() + todoSummary
	var b strings.Builder
	if p.Kind == transcript.KindCodex {
		if err := p.queue(name, g.sessionID, tell); err != nil {
			fmt.Fprintf(&b, "\ncouldn't tell %s: %v", p.Name, err)
		}
	} else {
		switch f, err := ReadSessionFile(p.PID); {
		case err != nil || f.SessionID != p.ID:
			state.LogActivity("close %s: %s isn't running as it was, so it wasn't told", name, p.Name)
			fmt.Fprintf(&b, "\n%s isn't running as it was, so it wasn't told", p.Name)
		default:
			if err := SendCloseNotice(p.PID, f, tell); err != nil {
				state.LogActivity("close %s: couldn't tell %s: %v", name, p.Name, err)
				fmt.Fprintf(&b, "\ncouldn't tell %s: %v", p.Name, err)
			}
		}
	}
	fmt.Fprintf(&b, "\nhanded over to %s (its handover message: %s); moved to %s: %d claim(s), %d child session(s), %d todo(s)", p.Name, seenText, p.Name, len(claims), len(children), len(moved))
	b.WriteString(warnings.String())
	if len(left) > 0 {
		if answer == TodosLeave {
			fmt.Fprintf(&b, "; %d open todo(s) left on its list, as asked: %s", len(left), todoTexts(left))
		} else {
			fmt.Fprintf(&b, "\n%d open todo(s) remain on %s's list. %s", len(left), name, todoTexts(left))
		}
	}
	return b.String()
}

// todosNote is what the parent's notice adds about the closed session's
// todos.
func todosNote(moved, left []Item, parent, answer string) string {
	var b strings.Builder
	if len(moved) > 0 {
		fmt.Fprintf(&b, "\nIts open todos, moved to your todos (%s's list_items) as the user asked: %s.", parent, todoTexts(moved))
	}
	if len(left) > 0 && answer != TodosLeave {
		fmt.Fprintf(&b, "\n%d open todo(s) remain on the original list. %s", len(left), todoTexts(left))
	} else if len(left) > 0 {
		fmt.Fprintf(&b, "\nTodos left open on its own list, as the user asked: %s.", todoTexts(left))
	}
	return b.String()
}

// todoTexts is items as "#id text", joined, cut to a readable length.
func todoTexts(items []Item) string {
	parts := make([]string, 0, len(items))
	for _, t := range items {
		parts = append(parts, fmt.Sprintf("#%d %s", t.ID, t.Text))
	}
	s := strings.Join(parts, "; ")
	if r := []rune(s); len(r) > 1500 {
		s = string(r[:1500]) + "…"
	}
	return s
}

// openTodos is the open items on the todos list of the session called name
// (or last changed by id), in the order added.
// Those on lists it still has under an older name count too.
func openTodos(name, id string) []Item {
	open, _ := checkedOpenTodos(name, id)
	return open
}

func checkedOpenTodos(name, id string) ([]Item, error) {
	lf, err := LoadListsChecked()
	if err != nil {
		return nil, err
	}
	if _, s := ownLists(newIdentities(LoadParents()), &lf, name, id); s == nil {
		return nil, nil
	}
	var out []Item
	for _, s := range lf.FindAll(name, id) {
		for _, t := range s.List(DefaultList).Sorted() {
			if t.Open() {
				out = append(out, t)
			}
		}
	}
	return out, nil
}

// ownLists is lf.Find, but nil when what it finds under name is kept for
// another session, which had that name before (stillIs).
func ownLists(x *identities, lf *ListsFile, name, id string) (string, *SessionLists) {
	key, s := lf.Find(name, id)
	if s != nil && id != "" && !x.stillIs(ListActor{Name: name, ID: id}, ListActor{Name: name, ID: s.OwnerID}) {
		return "", nil
	}
	return key, s
}

// movedBy is DoneBy on an item ccs moved to the parent's list.
const movedBy = "ccs close"

// MoveOpenTodos copies the open items on from's todos list to p's todos
// (its text with "(from <from>)" added, progress cleared for the new owner) and
// ticks the originals done by ccs close, under one lock, returning the
// items as added. It stops, with an error, where p's list is full. Items on
// lists from still has under an older name stay there (openTodos has them).
func MoveOpenTodos(from, fromID string, p HandoverParent) ([]Item, error) {
	var moved []Item
	var ferr error
	now := time.Now().UTC()
	x := newIdentities(LoadParents())
	err := WithLists(func(lf *ListsFile) bool {
		srcKey, src := ownLists(x, lf, from, fromID)
		sl := src.List(DefaultList)
		if sl.OpenCount() == 0 {
			return false
		}
		x.freeName(lf, p.Name, p.ID)
		key, dst := lf.Find(p.Name, p.ID)
		if dst == nil {
			dst = &SessionLists{OwnerID: p.ID, Lists: map[string]*List{}}
		}
		at := lf.keepAt(key, p.Name)
		lf.Sessions[at] = dst
		dl := dst.List(DefaultList)
		if dl == nil {
			if len(dst.Lists) >= listsMax {
				ferr = fmt.Errorf("%s has %d lists, the most it can", p.Name, len(dst.Lists))
				return false
			}
			dl = &List{Next: 1}
			dst.Lists[DefaultList] = dl
		}
		newID := map[int]int{} // from's item id -> its copy's on p's todos
		for i := range sl.Items {
			it := &sl.Items[i]
			if !it.Open() {
				continue
			}
			if len(dl.Items) >= listItemsMax {
				ferr = fmt.Errorf("%s's todos list is full (%d items)", p.Name, listItemsMax)
				break
			}
			dl.Next = max(dl.Next, 1)
			t := Item{ID: dl.Next, Text: withFrom(it.Text, from), Notes: it.Notes, Link: it.Link, Assignee: it.Assignee, Created: now, extra: maps.Clone(it.extra)}
			dl.Next++
			dl.Items = append(dl.Items, t)
			it.InProgress = false
			it.Done, it.DoneBy = now, movedBy
			moved = append(moved, t)
			newID[it.ID] = t.ID
		}
		if len(moved) == 0 {
			return false
		}
		m := todoMove{src: src, srcKeys: []string{srcKey, from}, dst: at, dstID: dst.OwnerID, newID: newID}
		for _, o := range lf.FindAll(from, fromID) {
			if o.Key != srcKey {
				m.apart = append(m.apart, o.Key)
			}
		}
		for i := range sl.Items {
			if n, ok := newID[sl.Items[i].ID]; ok && len(sl.Items[i].BlockedBy) > 0 {
				t := dl.item(n)
				t.BlockedBy = m.carried(sl.Items[i].BlockedBy)
				moved[slices.IndexFunc(moved, func(x Item) bool { return x.ID == n })] = *t
			}
		}
		m.repoint(lf, dl)
		return true
	})
	if err != nil {
		// WithLists failed before committing the new items.
		return nil, errors.Join(err, ferr)
	}
	return moved, ferr
}

// todoMove is one MoveOpenTodos: from's todos (src, kept under any of
// srcKeys) copied to dst's todos, newID mapping each moved item's id to its
// copy's. Blockers move with the items: the work hasn't finished, it has
// changed hands, so neither a moved item's own blockers nor another item's
// blocker on a moved one may clear as if it were done.
type todoMove struct {
	src     *SessionLists
	srcKeys []string
	apart   []string // where the same session has other lists, with ids of their own
	dst     string
	dstID   string
	newID   map[int]int
}

// names: b names an item on from's todos.
func (m todoMove) names(b Blocker) bool {
	if b.ID == 0 || slices.Contains(m.apart, b.Session) {
		return false
	}
	return b.SessionID != "" && b.SessionID == m.src.OwnerID || b.Session != "" && slices.Contains(m.srcKeys, b.Session)
}

// carried is a moved item's blockers as its copy on dst's todos keeps them:
// one on another moved item names that item's copy ("#N" on dst's todos);
// one on an item of from's todos that didn't move keeps naming it there;
// the rest are kept as they were.
func (m todoMove) carried(bs []Blocker) []Blocker {
	out := make([]Blocker, 0, len(bs))
	for _, b := range bs {
		if b.ID != 0 && (b.Session == "" || m.names(b)) {
			if n, ok := m.newID[b.ID]; ok {
				b.Session, b.SessionID, b.ID = "", "", n
			} else {
				b.Session, b.SessionID = m.srcKeys[0], m.src.OwnerID
			}
		}
		out = append(out, b)
	}
	return out
}

// repoint makes every other open item's blocker on a moved item name its
// copy instead, on dst's todos (dl): "#N" there, dst#N elsewhere. The
// copies' own blockers were already carried, and name no moved item.
func (m todoMove) repoint(lf *ListsFile, dl *List) {
	for _, s := range lf.Sessions {
		for _, l := range s.Lists {
			for i := range l.Items {
				it := &l.Items[i]
				if !it.Open() {
					continue
				}
				for j, b := range it.BlockedBy {
					n, ok := m.newID[b.ID]
					if !ok || !m.names(b) {
						continue
					}
					if l == dl {
						it.BlockedBy[j] = Blocker{ID: n, At: b.At}
					} else {
						it.BlockedBy[j] = Blocker{Session: m.dst, SessionID: m.dstID, ID: n, At: b.At}
					}
				}
			}
		}
	}
}

// withFrom is text with " (from <name>)" added, whole however long that
// makes it: itemTitleMax holds only what a session writes, and a move must
// neither fail nor lose text.
func withFrom(text, name string) string { return text + " (from " + name + ")" }

// TellSession sends the running Claude Code session with id an automatic
// notice in ccs close's envelope.
func TellSession(id, text string) error {
	for sid, l := range ScanSessions(nil) {
		if sid != id || l.Codex || l.Agy {
			continue
		}
		f, err := ReadSessionFile(l.PID)
		if err != nil || f.SessionID != id {
			return fmt.Errorf("its session file: %v", err)
		}
		return SendCloseNotice(l.PID, f, text)
	}
	return errors.New("it isn't running")
}
