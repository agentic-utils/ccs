package sessions

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// A handover close: a graceful close whose notice asks the session to hand
// its leftovers to its parent first, after which what it owned (its PR
// claims, its child sessions) moves to the parent, and the parent is told.

// HandoverParent is the running session a handover from child
// goes to: its recorded parent (launch, adoption, a brief), by session id
// when the record has one, else by name.
type HandoverParent struct {
	Name, ID    string
	Kind, Start string
	record      ParentRec
	PID         int
	File        SessionFile
}

// agentArticle names a non-Claude agent kind with its article: "a Codex",
// "an agy".
func agentArticle(kind string) string {
	if kind == transcript.KindAgy {
		return "an agy"
	}
	return "a Codex"
}

// notClaude says what a running session with no Claude Code session file is:
// an agy or a Codex session when either's scan has its pid, else a guess.
func notClaude(pid int) string {
	for _, s := range LiveAgySessions() {
		if s.PID == pid {
			return "an agy session"
		}
	}
	for _, s := range LiveCodexSessions() {
		if s.PID == pid {
			return "a Codex session"
		}
	}
	return "a Codex or agy session, perhaps"
}

// MoveClaims moves the live PR claims of the session with id from to the
// running session called to, returning the PRs moved. The claims registry
// lives in the github package, which sets this (it imports this one); nil
// leaves claims as they are.
var MoveClaims func(from, to string) ([]string, error)

// A restart's part in the claims registry, set by the github package as
// MoveClaims is: HoldClaims keeps a copy of the claims session id's process
// pid holds, before it is stopped; CarryClaims gives every held session that
// runs again its claims back; DropHeldClaims forgets id's, when it wasn't
// stopped after all.
var (
	HoldClaims     func(id string, pid int) error
	CarryClaims    func() error
	DropHeldClaims func(id string)
)

// A manually named Codex thread can be renamed while its children run.
// Follow only the recorded ID, never another session that took its name.
// A CLI launched with a name marker may have no thread title yet.
func codexParentName(rec ParentRec) string {
	return cmp.Or(CodexName(rec.ParentID), rec.Parent)
}

// parentOf finds child's running parent, or says why there is none to hand
// over to. id is child's session id, "" when the caller has only its name
// (looked up when a record is kept by id). Nothing is sent or stopped
// either way.
func parentOf(child, id string) (HandoverParent, error) {
	none := fmt.Errorf("%s has no running parent: use ^X K to close it, or adopt it first", child)
	rec, ok := recordOf(child, id)
	if !ok || rec.Parent == "" {
		return HandoverParent{}, none
	}
	if rec.ParentKind == transcript.KindCodex {
		proc.Fresh()
		CodexLiveCache.Lock()
		CodexLiveCache.Out = nil
		CodexLiveCache.Unlock()
		l := LiveCodexSessions()[rec.ParentID]
		name := codexParentName(rec)
		ids, _ := Named(name)
		if rec.ParentID == "" || child == name || id == rec.ParentID || rec.ChildID == rec.ParentID || !l.Codex || l.Unverified || l.Start == "" || l.PID <= 0 || len(l.Copies) != 0 || len(ids) != 1 || ids[0] != l.PID {
			return HandoverParent{}, fmt.Errorf("cannot verify Codex parent %s for %s", name, child)
		}
		return HandoverParent{Name: name, ID: rec.ParentID, PID: l.PID, Kind: rec.ParentKind, Start: l.Start, record: rec}, nil
	}
	if rec.ParentKind == transcript.KindAgy {
		return HandoverParent{}, fmt.Errorf("%s's parent %s is %s session, which can't be sent a handover: use ^X K to close it, or adopt it to a Claude Code session first", child, rec.Parent, agentArticle(rec.ParentKind))
	}
	var pids []int
	for id, s := range ScanSessions(nil) {
		if s.Codex || s.Agy {
			continue
		}
		if rec.ParentID != "" && id == rec.ParentID || rec.ParentID == "" && s.Stat.Name == rec.Parent {
			pids = append(pids, s.PID)
		}
	}
	if len(pids) != 1 {
		if len(pids) > 1 {
			return HandoverParent{}, fmt.Errorf("%d running sessions are %s's parent %s: close it by hand", len(pids), child, rec.Parent)
		}
		return HandoverParent{}, fmt.Errorf("%s's parent %s isn't running: use ^X K to close it, or adopt it first", child, rec.Parent)
	}
	f, err := ReadSessionFile(pids[0])
	if err != nil || f.Socket == "" {
		return HandoverParent{}, fmt.Errorf("%s's parent %s has no message socket, so it can't be sent a handover: use ^X K to close it", child, rec.Parent)
	}
	if f.Name == child {
		return HandoverParent{}, fmt.Errorf("%s can't hand over to itself", child)
	}
	return HandoverParent{Name: f.Name, ID: f.SessionID, PID: pids[0], File: f}, nil
}

// HandoverParentName is the running parent a handover from child would go
// to, or why there is none.
func HandoverParentName(child string) (string, error) {
	p, err := parentOf(child, "")
	return p.Name, err
}

// handoverNoticeText is what the session is asked: the session-handoff
// skill's handback, sent to the parent, then a line in its own
// conversation, after todosStep. ref marks it in the transcript; to is who
// todo items others should carry on go to (the parent, or it and siblings),
// held is todosStep's.
func handoverNoticeText(timeout time.Duration, ref string, p HandoverParent, to string, held bool) string {
	return fmt.Sprintf("This session is about to be closed and its leftovers handed to its parent, %[2]s (notice %[1]s). Stop at a safe point now and start nothing new. "+
		"%[5]s "+
		"Step 2: send %[2]s your handover with SendMessage (to: \"%[2]s\", its address uds:%[3]s): "+
		"1. what you finished, with PR URLs; "+
		"2. every piece of leftover work: open PRs and their state, review threads, follow-ups to schedule, and any todo you left open, with why; "+
		"3. everything you created that should go once you're closed: worktrees and their branches, background processes you started with & or nohup (each with its pid and command), and temp files and directories. "+
		"%[2]s takes all of it over and cleans it up, so leave nothing only you know about; don't remove worktrees or stop processes that hold leftover work, list them instead. "+
		"Step 3: say, in one line in this conversation, that you've handed over to %[2]s. "+
		"The session is stopped as soon as you go idle after this, or in %[4]s at the latest.", ref, p.Name, p.File.Socket, timeout, todosStep(to, held))
}

// handoverSeen: the transcript at path holds, after offset, a message to the
// parent (by name, name [ref] or its socket): a SendMessage call, or a call
// of ccs's MCP send_message tool (transcript.MessagesSession).
func handoverSeen(path string, offset int64, p HandoverParent) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || info.Size() < offset {
		offset = 0
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return false
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 64<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if !bytes.Contains(line, []byte(`"tool_use"`)) || !bytes.Contains(line, []byte(`"SendMessage"`)) && !bytes.Contains(line, []byte(`send_message"`)) {
			continue // the cheap test first: most lines are neither
		}
		var l struct {
			Type    string `json:"type"`
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &l) != nil || l.Type != "assistant" {
			continue
		}
		var blocks []struct {
			Type  string `json:"type"`
			Name  string `json:"name"`
			Input struct {
				To string `json:"to"`
			} `json:"input"`
		}
		json.Unmarshal(l.Message.Content, &blocks)
		for _, b := range blocks {
			if b.Type == "tool_use" && transcript.MessagesSession(b.Name) && addressedTo(b.Input.To, p) {
				return true
			}
		}
	}
	return false
}

// addressedTo: a message's "to" names p, by name (with or without a
// " [ref]"), or by its socket, with or without uds:.
func addressedTo(to string, p HandoverParent) bool {
	to = strings.TrimSpace(to)
	if to == "" {
		return false
	}
	if p.File.Socket != "" && strings.TrimPrefix(to, "uds:") == p.File.Socket {
		return true
	}
	name, _, _ := strings.Cut(to, " [")
	return p.Name != "" && name == p.Name
}

// MovedChild is a child session moved to a new parent, with its state when
// it moved: its session file's status (idle, busy, waiting), "running" for
// a Codex or agy session (no status to read), "" when not running.
type MovedChild struct {
	Name, Status string
}

// moveChildren re-parents child's children (by its session id, or by name
// when the parent recorded isn't another session that had it: stillIs)
// to p (of kind, a Caller.Kind), recorded as source, so closing it orphans
// nobody. Returns them, by name, and how many it left. With liveOnly (a
// close) only its running children move: closed ones stay under it, where
// its tree in the list keeps them, so closing a sub-orchestrator doesn't
// pour its whole history into its parent's tree. A switch moves every one,
// since the session itself carries on under a new id.
func moveChildren(child, childID string, p HandoverParent, kind, source string, liveOnly bool) ([]MovedChild, int, error) {
	var moved []MovedChild
	kept := 0
	status := childRunning()
	err := WithParents(func(f *ParentsFile) bool {
		moved, kept = nil, 0
		x := newIdentities(*f)
		for k, r := range f.Parents {
			isChild := x.stillIs(ListActor{Name: child, ID: childID}, ListActor{Name: r.Parent, ID: r.ParentID})
			if k == child || !isChild {
				continue
			}
			name := cmp.Or(r.Child, k)
			if recordByID(k, r) {
				name = "" // another session may run under its title
			}
			st := status(name, r.ChildID)
			if st != "" && name != "" && r.ChildID != "" && status("", r.ChildID) == "" && x.renamedFrom(r.ChildID, name) {
				st = "" // closed after a rename: what runs is another using its old name
			}
			if liveOnly && st == "" {
				kept++
				continue // a closed child stays where it is
			}
			if r.Launched() { // a record that isn't a ccs launch stays one that isn't (Launched)
				r.Source = source
			}
			r.Parent, r.ParentID, r.ParentKind, r.At = p.Name, p.ID, kind, time.Now().UTC()
			f.Parents[k] = r
			moved = append(moved, MovedChild{Name: cmp.Or(r.Child, k), Status: st})
		}
		return len(moved) > 0
	})
	if err != nil {
		state.LogActivity("close %s: couldn't move its children to %s: %v", child, p.Name, err)
		return nil, 0, err
	}
	slices.SortFunc(moved, func(a, b MovedChild) int { return cmp.Compare(a.Name, b.Name) })
	return moved, kept, nil
}

// childNames are moved children's names.
func childNames(cs []MovedChild) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Name)
	}
	return out
}

// childRunning reads once which sessions are running and answers, for a
// child by name and session id, its state: a Claude Code session's status
// from its session file (idle, busy, waiting), "running" for a Codex or agy
// session ccs launched (found by its launch folder on the command line), ""
// when it isn't running. Stubbed in tests.
var childRunning = func() func(name, id string) string {
	ids, names := map[string]string{}, map[string]string{}
	for id, s := range ScanSessions(nil) {
		st := cmp.Or(LiveStat(id, s).Status, "running")
		if s.Codex || s.Agy {
			st = "running"
		}
		ids[id] = st
		if s.Stat.Name != "" {
			names[s.Stat.Name] = st
		}
	}
	if out, err := proc.PsAll(); err == nil {
		base := state.LaunchDir() + string(filepath.Separator)
		for _, line := range strings.Split(out, "\n") {
			if !strings.Contains(line, "codex") && !strings.Contains(line, "agy") {
				continue
			}
			for _, prefix := range []string{"--add-dir " + base, `"` + base} { // a codex resume names it in writable_roots
				if _, rest, ok := strings.Cut(line, prefix); ok {
					name, _, _ := strings.Cut(rest, " ")
					name, _, _ = strings.Cut(name, `"`)
					if state.SessionName.MatchString(name) && names[name] == "" {
						names[name] = "running"
					}
				}
			}
		}
	}
	return func(name, id string) string {
		if id != "" && ids[id] != "" {
			return ids[id]
		}
		return names[name]
	}
}

const recordedHandover = "recorded in parent rollout"

// handoverParentNote is the automatic notice the parent gets once the child
// is closed, so it learns of the handover even when the child didn't send it.
// Each child moved is listed with its state, and the idle ones are named as
// the parent's to close: ccs closes none of them itself.
func handoverParentNote(child string, g graceful, delivery, said string, claims []string, children []MovedChild, kept int) string {
	var b strings.Builder
	if g.ref == "" {
		fmt.Fprintf(&b, "%s was closed.\n", child)
	} else {
		fmt.Fprintf(&b, "%s was closed after being asked to hand its leftovers over to you (notice %s): %s.\n", child, g.ref, g.how)
	}
	if delivery == recordedHandover {
		b.WriteString("Its handover was recorded in your session before the close.\n")
	} else {
		fmt.Fprintf(&b, "Its handover message to you: %s in its transcript.\n", delivery)
		if said != "" {
			b.WriteString("Its last message:\n" + said + "\n")
		}
	}
	list := func(xs []string) string {
		if len(xs) == 0 {
			return "none"
		}
		return strings.Join(xs, ", ")
	}
	var kids, idle []string
	for _, c := range children {
		kids = append(kids, c.Name+" ("+cmp.Or(c.Status, "running")+")")
		if c.Status == "idle" {
			idle = append(idle, c.Name)
		}
	}
	fmt.Fprintf(&b, "Moved to you: PR claims: %s; running child sessions: %s.", list(claims), list(kids))
	if len(idle) > 0 {
		fmt.Fprintf(&b, "\nIdle now: %s. They are yours: close any with nothing left to do (close_session), or give them work.", strings.Join(idle, ", "))
	}
	if kept > 0 {
		fmt.Fprintf(&b, "\n%d closed child session(s) stay under %s in the list.", kept, child)
	}
	return b.String()
}

func (p HandoverParent) verifyQueue(child, id string) error {
	current, err := parentOf(child, id)
	if err != nil || current.record != p.record || current.ID != p.ID || current.Name != p.Name || current.PID != p.PID || current.Start != p.Start || id == p.ID || p.record.ChildID != "" && p.record.ChildID != id {
		return fmt.Errorf("cannot verify handover from %s to %s", child, p.Name)
	}
	return nil
}

func (p HandoverParent) queue(child, id, text string) error {
	if err := p.verifyQueue(child, id); err != nil {
		return err
	}
	return CodexQueue(p.ID, agentData+text)
}

// ReceivingParent binds an explicit receipt to the calling Codex process.
// A caller name or a thread id inherited through the environment is not proof.
func ReceivingParent(child, id string) (HandoverParent, error) {
	p, err := parentOf(child, id)
	if err != nil {
		return HandoverParent{}, err
	}
	if p.Kind != transcript.KindCodex || p.ID == "" || p.record.ChildID != id || p.ID != EventThread() {
		return HandoverParent{}, fmt.Errorf("only the live Codex parent may receive this handover")
	}
	if err := p.verifyQueue(child, id); err != nil {
		return HandoverParent{}, err
	}
	return p, nil
}
