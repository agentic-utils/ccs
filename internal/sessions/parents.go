package sessions

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// ParentRec is who launched (or last adopted) a named session: the session
// that ran launch_session or ccs launch for it, by name and session id. A
// session that starts others is an orchestrator, and the list draws it as a
// tree of what it started.
type ParentRec struct {
	Child      string    `json:"child"`              // the launched session's name
	ChildID    string    `json:"child_id,omitempty"` // its session id, once one registered
	Parent     string    `json:"parent"`             // the launching session's name
	ParentID   string    `json:"parent_id"`          // and its session id
	ParentKind string    `json:"parent_kind,omitempty"`
	At         time.Time `json:"at"`
	// Source is what set it: "" a launch or adopt, "reorg" ccs reorg,
	// "start" the SessionStart hook, "brief" a handoff brief's first line
	// (RecordBriefParents), "default" a launch from outside any session put
	// under the orchestrator (SourceDefault), "handover" moved to the parent
	// of a session closed with --handover, "switch" moved to a session that
	// replaced its child, "reorg-run" a ccs reorg's own claude -p run,
	// "branch" the parent of the session it was branched from (branch.go).
	Source string `json:"source,omitempty"`
	// Via is how the SessionStart hook found a "start" record's parent:
	// ViaProcess, ViaLaunchSession or ViaCommand; "" for any other source,
	// and for a "start" record from a ccs that didn't keep it.
	Via string `json:"via,omitempty"`
}

// How the SessionStart hook found a session's parent (ParentRec.Via).
const (
	// ViaProcess: the new session's process runs under the parent's.
	ViaProcess = "process"
	// ViaLaunchSession: the parent's transcript called launch_session with
	// the new session's name.
	ViaLaunchSession = "launch_session"
	// ViaCommand: a Bash command in the parent's transcript named the new
	// session (session-handoff's open-tab.sh, claude --name, ccs launch).
	ViaCommand = "command"
)

// Launched says whether r shows its parent launched or adopted its child
// through ccs (ccs launch, launch_session, ccs adopt, adopt_session), the
// test of an orchestrator: a launch or adoption (""), a launch from outside
// any session put under the orchestrator (SourceDefault), a ccs reorg the
// user accepted, a handover or a switch (both move an existing record), and
// a SessionStart record whose child's process ran under the parent's or
// whose parent called launch_session for it. Not a handoff brief's first
// line, a command that merely named the child, a reorg's own run, or a
// SessionStart record from before Via was kept.
func (r ParentRec) Launched() bool {
	switch r.Source {
	case "", SourceDefault, "reorg", "handover", "switch", SourceCloud:
		return true
	case "start":
		return r.Via == ViaProcess || r.Via == ViaLaunchSession
	}
	return false
}

// ParentsFile is launch-parents.json: one record per child name (or, for
// one adopted by session id or with no name, per id: recordByID), the
// latest launch or adoption winning.
type ParentsFile struct {
	Parents map[string]ParentRec `json:"parents"`
	// Detached is each child `ccs adopt <name> --to none` detached, by the
	// same key as Parents, so a brief's "Parent session:" line never puts it
	// back; any later record for it (a launch, an adoption) clears it.
	Detached map[string]time.Time `json:"detached,omitempty"`
}

// ParentsPath is launch-parents.json beside the session marks.
var ParentsPath = func() string { return filepath.Join(filepath.Dir(state.MarksPath), "launch-parents.json") }

// LoadParents reads the records without the lock (a reader sees the old or
// the new file, never half of one).
func LoadParents() ParentsFile {
	f, _ := readParents()
	return f
}

// readParents is LoadParents saying why the records couldn't be read; no
// file yet is no records, not an error.
func readParents() (ParentsFile, error) {
	var f ParentsFile
	data, err := os.ReadFile(ParentsPath())
	if err == nil {
		err = json.Unmarshal(data, &f)
	} else if os.IsNotExist(err) {
		err = nil
	}
	if f.Parents == nil {
		f.Parents = map[string]ParentRec{}
	}
	if f.Detached == nil {
		f.Detached = map[string]time.Time{}
	}
	return f, err
}

// WithParents changes the records under a flock, written through a unique
// temp file; f returns whether to save.
func WithParents(f func(p *ParentsFile) bool) error {
	path := ParentsPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	p := LoadParents()
	if !f(&p) {
		return nil
	}
	data, err := json.MarshalIndent(p, "", " ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "launch-parents-*.tmp")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	tmp.Close()
	if err := os.Rename(tmp.Name(), path); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}

// parentBackupKeep is how many reorg backups of launch-parents.json are kept.
const parentBackupKeep = 20

// ReorgBackup is launch-parents.json as it was just before one ccs reorg
// wrote its records, all stamped At: what --undo puts back.
type ReorgBackup struct {
	At      time.Time            `json:"at"`
	Parents map[string]ParentRec `json:"parents"`
}

// ParentBackups is the reorg backups not yet undone, newest first.
func ParentBackups() []string {
	found, _ := filepath.Glob(filepath.Join(filepath.Dir(ParentsPath()), "launch-parents-reorg-*.json.bak"))
	slices.Sort(found) // timestamped names sort by time
	slices.Reverse(found)
	return found
}

// BackupParents saves the records as they are now, before a reorg writes
// its own stamped at, keeping the newest parentBackupKeep. It returns the
// backup's path and the records it saved.
func BackupParents(at time.Time) (string, map[string]ParentRec, error) {
	path := filepath.Join(filepath.Dir(ParentsPath()), "launch-parents-reorg-"+at.UTC().Format("20060102T150405.000000000Z")+".json.bak")
	var saved map[string]ParentRec
	var werr error
	err := WithParents(func(f *ParentsFile) bool {
		saved = maps.Clone(f.Parents)
		data, err := json.MarshalIndent(ReorgBackup{At: at.UTC(), Parents: f.Parents}, "", " ")
		if err == nil {
			err = os.WriteFile(path, data, 0o600)
		}
		werr = err
		return false
	})
	if err = cmp.Or(err, werr); err != nil {
		return "", nil, err
	}
	if all := ParentBackups(); len(all) > parentBackupKeep {
		for _, old := range all[parentBackupKeep:] {
			os.Remove(old)
		}
	}
	return path, saved, nil
}

// ReadReorgBackup reads one backup.
func ReadReorgBackup(path string) (ReorgBackup, error) {
	var b ReorgBackup
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, &b)
	}
	if err != nil {
		return b, fmt.Errorf("%s: %w", path, err)
	}
	return b, nil
}

// reorgWrote: r is a record the reorg of backup b wrote, still unchanged.
func reorgWrote(r ParentRec, b ReorgBackup) bool { return r.Source == "reorg" && r.At.Equal(b.At) }

// UndoCount is how many records undoing backup b would put back: those its
// reorg wrote that nothing has changed since.
func UndoCount(b ReorgBackup) int {
	n := 0
	for _, r := range LoadParents().Parents {
		if reorgWrote(r, b) {
			n++
		}
	}
	return n
}

// UndoReorg puts back what the reorg of the backup at path changed: each
// record it wrote that nothing has changed since goes back to its value in
// the backup, or is dropped if it had none. Anything written since (a
// launch, an adopt, another reorg) stays. The backup is then marked undone,
// so the next undo reaches the reorg before it. Nothing is backed up.
func UndoReorg(path string) (int, error) {
	b, err := ReadReorgBackup(path)
	if err != nil {
		return 0, err
	}
	n := 0
	err = WithParents(func(f *ParentsFile) bool {
		for key, r := range f.Parents {
			if !reorgWrote(r, b) {
				continue
			}
			if old, ok := b.Parents[key]; ok {
				f.Parents[key] = old
			} else {
				delete(f.Parents, key)
			}
			n++
		}
		return n > 0
	})
	if err != nil {
		return 0, err
	}
	return n, os.Rename(path, strings.TrimSuffix(path, ".bak")+".undone")
}

// RestoreParentRecs puts keys back as they were in saved (dropping those it
// didn't have): how a reorg takes back the records of an orchestrator whose
// launch failed.
func RestoreParentRecs(saved map[string]ParentRec, keys []string) error {
	return WithParents(func(f *ParentsFile) bool {
		for _, k := range keys {
			if old, ok := saved[k]; ok {
				f.Parents[k] = old
			} else {
				delete(f.Parents, k)
			}
		}
		return len(keys) > 0
	})
}

// Caller is the session a ccs command or MCP call runs under.
type Caller struct {
	ID, Name, Kind string
}

// CallingSession is the session this process runs under: the Codex thread
// in CODEX_THREAD_ID (or agy conversation), which Codex gives the commands
// it runs, else the first ancestor that is a running session's process:
// Claude Code's (the MCP server is its session's child; ccs launch run from
// Bash a grandchild), or a Codex or agy TUI's, since Codex starts its MCP
// servers without CODEX_THREAD_ID. Stubbed in tests.
var CallingSession = func() (Caller, bool) {
	if c, ok := callerFromEnv(); ok {
		return c, true
	}
	byPID := map[int]Caller{}
	for id, s := range ScanSessions(nil) {
		switch {
		case s.Unverified && (s.Codex || s.Agy):
		case s.Codex:
			byPID[s.PID] = Caller{ID: id, Name: CodexName(id), Kind: transcript.KindCodex}
		case s.Agy:
			byPID[s.PID] = Caller{ID: id, Name: AgyName(id), Kind: transcript.KindAgy}
		default:
			byPID[s.PID] = Caller{ID: id, Name: s.Stat.Name}
		}
	}
	return ancestorIn(byPID)
}

// CodexName is the name a Codex thread goes by: its ccs launch name, else
// Codex's own thread name.
func CodexName(thread string) string {
	if m, ok := transcript.ReadCodexMeta(transcript.CodexRollout(thread)); ok {
		if n := transcript.CodexLaunchName(m); n != "" {
			return n
		}
	}
	return CodexThreadName(thread)
}

// callerFromEnv is the Codex thread or agy conversation the agent named in
// the environment it gave this process.
func callerFromEnv() (Caller, bool) {
	if t := os.Getenv("CODEX_THREAD_ID"); transcript.CodexThreadID.MatchString(t) {
		return Caller{ID: t, Name: CodexName(t), Kind: transcript.KindCodex}, true
	}
	if id := os.Getenv("ANTIGRAVITY_CONVERSATION_ID"); transcript.AgyConvID.MatchString(id) {
		return Caller{ID: id, Name: AgyName(id), Kind: transcript.KindAgy}, true
	}
	return Caller{}, false
}

// SenderSession is the session a message from this process is sent as:
// the first ancestor that is a running session of any kind (Claude Code,
// Codex or agy; the MCP server is its agent's child), else, only when none
// is, the thread or conversation the environment names. Never a name the
// caller gives. Stubbed in tests.
var SenderSession = func() (Caller, bool) {
	if c, ok := liveAncestor(); ok {
		return c, true
	}
	return callerFromEnv()
}

// EventThread requires a live ancestor, never the environment fallback.
func EventThread() string {
	c, ok := liveAncestor()
	if !ok || c.Kind != transcript.KindCodex || !transcript.CodexThreadID.MatchString(c.ID) {
		return ""
	}
	if id := os.Getenv("CODEX_THREAD_ID"); id != "" && id != c.ID {
		return ""
	}
	return c.ID
}

func liveAncestor() (Caller, bool) {
	byPID := map[int]Caller{}
	for id, s := range ScanSessions(nil) {
		switch {
		case s.Unverified:
		case s.Codex:
			byPID[s.PID] = Caller{ID: id, Name: CodexName(id), Kind: transcript.KindCodex}
		case s.Agy:
			byPID[s.PID] = Caller{ID: id, Name: AgyName(id), Kind: transcript.KindAgy}
		default:
			byPID[s.PID] = Caller{ID: id, Name: s.Stat.Name, Kind: "claude"}
		}
	}
	return ancestorIn(byPID)
}

// ancestorIn is the first of this process's ancestors in byPID.
func ancestorIn(byPID map[int]Caller) (Caller, bool) {
	tree, err := proc.PsTree()
	if err != nil {
		return Caller{}, false
	}
	ppid := map[int]int{}
	for _, line := range strings.Split(tree, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		pp, err2 := strconv.Atoi(f[1])
		if err1 == nil && err2 == nil {
			ppid[pid] = pp
		}
	}
	pid := os.Getppid()
	for range 30 {
		if pid <= 1 {
			break
		}
		if c, ok := byPID[pid]; ok {
			return c, true
		}
		pid = ppid[pid]
	}
	return Caller{}, false
}

// recordLaunchParent notes that the calling session launched name (childID
// "" while it hasn't registered). A launch from outside any session (^X N,
// a shell) goes under the orchestrator ccs set up (DefaultLaunchParent), so
// ccs watch can close it once it's finished: ccs watch never closes a session
// with no parent. With no orchestrator, or a name that already has a record
// or was detached, it records nothing and leaves the record as it was.
func recordLaunchParent(name string, childPID int) (ParentRec, bool) {
	me, ok := CallingSession()
	source := ""
	if !ok {
		me, ok = DefaultLaunchParent(name)
		source = SourceDefault
	}
	if !ok || me.Name == name {
		return ParentRec{}, false
	}
	if IsOrchestrator(name, "") {
		state.LogActivity("launch %s: it is the orchestrator, so %s isn't recorded as its parent", name, me.Name)
		return ParentRec{}, false
	}
	childID := ""
	if childPID > 0 {
		for id, s := range ScanSessions(nil) {
			if s.PID == childPID {
				childID = id
				break
			}
		}
	}
	rec := ParentRec{Child: name, ChildID: childID, Parent: me.Name, ParentID: me.ID, ParentKind: me.Kind, Source: source}
	if err := SetParents([]ParentRec{rec}); err != nil {
		state.LogActivity("launch %s: couldn't record its parent %s: %v", name, me.Name, err)
		return ParentRec{}, false
	}
	if source == SourceDefault && childPID == 0 {
		state.LogActivity("launch %s: launched from outside any session, so it goes under the orchestrator %s", name, me.Name)
	}
	return rec, true
}

// SourceDefault is a ParentRec's Source when a launch from outside any
// session put it under the orchestrator.
const SourceDefault = "default"

// DefaultLaunchParent is the parent a launch from outside any session gets:
// the orchestrator in orchestrator.json, unless it was released, name is
// the orchestrator itself, or name already has a record (other than one
// this fallback wrote) or was detached with ccs adopt --to none. Stubbed in
// tests.
var DefaultLaunchParent = func(name string) (Caller, bool) {
	r, ok := readOrchestrator()
	if !ok || r.Released || r.SessionID == "" {
		return Caller{}, false
	}
	if name == r.Name {
		return Caller{}, false
	}
	f := LoadParents()
	if _, ok := f.Detached[name]; ok {
		return Caller{}, false
	}
	if old, ok := f.Parents[name]; ok && old.Source != SourceDefault {
		return Caller{}, false
	}
	return Caller{ID: r.SessionID, Name: r.Name}, true
}

// orchRecord is orchestrator.json as the parent records need it.
type orchRecord struct {
	SessionID string `json:"session_id"`
	Name      string `json:"name"`
	Released  bool   `json:"released"`
}

// orchDefaultName is the name ccs orchestrator gives the orchestrator when
// its record names none.
const orchDefaultName = "orchestrator"

// readOrchestrator reads orchestrator.json (or the legacy coordinator.json),
// its name filled in with the default when it has none; false when there is
// no readable record.
func readOrchestrator() (orchRecord, bool) {
	var r orchRecord
	data, legacy, err := state.ReadOrchestrator()
	if err != nil || json.Unmarshal(data, &r) != nil {
		return orchRecord{}, false
	}
	if r.Name == "" {
		r.Name = orchDefaultName // the TUI's default name for it
		if legacy {
			r.Name = state.LegacyOrchestratorName
		}
	}
	return r, true
}

// IsOrchestrator says whether the session called name, or with session id,
// is the orchestrator ccs set up: the session orchestrator.json records
// (unless released), or the name it gives (ccs orchestrator's default name
// when there is no record). The orchestrator is the top of every tree and
// never anyone's child: a launch from inside another session, an adoption
// or a brief never records a parent for it, and a scan drops one that
// exists (DropOrchestratorParents), since a session under a parent can be
// closed by ccs watch's reaper. Stubbed in tests.
var IsOrchestrator = func(name, id string) bool {
	r, ok := readOrchestrator()
	if !ok {
		return name == orchDefaultName
	}
	if id != "" && !r.Released && r.SessionID == id {
		return true
	}
	return name != "" && name == r.Name
}

// orchestratorChild: rec makes the orchestrator someone's child.
func orchestratorChild(rec ParentRec) bool {
	return IsOrchestrator(rec.Child, rec.ChildID)
}

// DropOrchestratorParents removes every record that makes the orchestrator
// a child, logging each, and returns how many it removed. A scan runs it
// (RecordBriefParents, and ccs watch's session tick), so a record written
// before the guard, or by hand, doesn't stand.
func DropOrchestratorParents() int {
	n := 0
	WithParents(func(f *ParentsFile) bool {
		n = dropOrchestratorParents(f)
		return n > 0
	})
	return n
}

func dropOrchestratorParents(f *ParentsFile) int {
	n := 0
	for key, r := range f.Parents {
		if orchestratorChild(r) {
			delete(f.Parents, key)
			state.LogActivity("parents: dropped the record putting the orchestrator %s under %s: the orchestrator never has a parent", cmp.Or(r.Child, r.ChildID), r.Parent)
			n++
		}
	}
	return n
}

// SetParents writes recs under one lock, each keyed by its child's name, or
// its id when it has no name, stamped now.
func SetParents(recs []ParentRec) error { return SetParentsAt(recs, time.Now()) }

// SetParentsAt is SetParents stamped at: a reorg stamps its records with its
// backup's time, so --undo finds exactly them.
func SetParentsAt(recs []ParentRec, at time.Time) error {
	at = at.UTC()
	return WithParents(func(f *ParentsFile) bool {
		for _, r := range recs {
			if orchestratorChild(r) {
				// The last guard for every writer (launch, adopt, reorg,
				// handover, the SessionStart hook): never under anyone.
				state.LogActivity("parents: not recording %s as the orchestrator's parent: the orchestrator never has a parent", r.Parent)
				continue
			}
			r.At = at
			key := cmp.Or(r.Child, r.ChildID)
			f.keepRenamed(key, r.ChildID)
			f.Parents[key] = r
			delete(f.Detached, key) // an explicit record ends a detach
			delete(f.Detached, r.ChildID)
			f.dropBranchRecord(r.ChildID, key) // and replaces a parent it only inherited
		}
		return len(recs) > 0
	})
}

// briefPrefix starts a session-handoff brief, whose first line names the
// session that handed it off: "Parent session: `<name>`. Report back …".
const briefPrefix = "Parent session: `"

// BriefParent is the parent a handoff brief names, when text (a session's
// first user message) starts with exactly "Parent session: `<name>`.".
func BriefParent(text string) (string, bool) {
	rest, ok := strings.CutPrefix(text, briefPrefix)
	if !ok {
		return "", false
	}
	name, tail, ok := strings.Cut(rest, "`")
	if !ok || !strings.HasPrefix(tail, ".") || !state.SessionName.MatchString(name) {
		return "", false
	}
	return name, true
}

// firstUserText is a conversation's first user message, "" when it has none.
func firstUserText(c transcript.Conversation) string {
	for _, msg := range c.Messages {
		if msg.Role == "user" {
			return msg.Text
		}
	}
	return ""
}

// briefRecs is a record for each of convs that has no record and wasn't
// detached, whose first user message is a handoff brief naming a session
// among convs (the newest with that name) other than itself. A session
// started by session-handoff's open-tab.sh, which ccs didn't launch, gets
// its parent this way even without the SessionStart hook.
func briefRecs(convs []transcript.Conversation, f ParentsFile) []ParentRec {
	newest := map[string]transcript.Conversation{}
	for _, c := range convs {
		if c.Title == "" {
			continue
		}
		if n, ok := newest[c.Title]; !ok || c.LastTimestamp > n.LastTimestamp {
			newest[c.Title] = c
		}
	}
	x := newParentIndex(convs, f)
	var recs []ParentRec
	for _, c := range convs {
		child := ""
		if c.IsCustomTitle {
			child = c.Title // records are keyed by the name a launch gives
		}
		key := cmp.Or(child, c.SessionID)
		if _, ok := f.Parents[key]; ok {
			continue
		}
		if _, ok := f.Parents[c.SessionID]; ok {
			continue
		}
		if _, ok := f.Detached[key]; ok {
			continue
		}
		if _, ok := f.Detached[c.SessionID]; ok {
			continue
		}
		if _, _, detached := x.inherited(c); detached {
			continue // its brief is the detached original's, copied
		}
		name, ok := BriefParent(firstUserText(c))
		if !ok || name == child {
			continue
		}
		p, ok := newest[name]
		if !ok || p.SessionID == c.SessionID {
			continue
		}
		recs = append(recs, ParentRec{Child: child, ChildID: c.SessionID, Parent: name, ParentID: p.SessionID, ParentKind: p.Kind, Source: "brief"})
	}
	return recs
}

// RecordBriefParents records briefRecs for convs, once each: worked out
// under the records' lock, so a launch or adoption written meanwhile wins.
// It returns the records it added.
func RecordBriefParents(convs []transcript.Conversation) ([]ParentRec, error) {
	var added []ParentRec
	err := WithParents(func(f *ParentsFile) bool {
		dropped := dropOrchestratorParents(f)
		added = slices.DeleteFunc(briefRecs(convs, *f), orchestratorChild)
		at := time.Now().UTC()
		for i := range added {
			added[i].At = at
			f.Parents[cmp.Or(added[i].Child, added[i].ChildID)] = added[i]
		}
		return len(added) > 0 || dropped > 0
	})
	if err != nil {
		return nil, err
	}
	return added, nil
}

// DropParent removes key's record if it is still rec (a reorg's planning
// run whose plan failed).
func DropParent(key string, rec ParentRec) {
	WithParents(func(f *ParentsFile) bool {
		if r, ok := f.Parents[key]; ok && r.Source == rec.Source && r.Parent == rec.Parent {
			delete(f.Parents, key)
			return true
		}
		return false
	})
}

// Adopt makes parent ("" for the calling session) the parent of the session
// child names, as if it had launched it; to "none" drops its record, so it
// goes back to the list's ordinary sections. The parent must be running
// (it's the one that will look after it); the child needn't be. Either may
// be given by name or by session id (adopteeOf, runningCaller). Taking the
// tree over its caps is never refused: the reply warns (capWarning).
func Adopt(child, parent string) (string, error) {
	live := ScanSessions(nil)
	c, err := adopteeOf(child, live)
	if err != nil {
		return "", err
	}
	if parent == "none" {
		had, err := c.detach()
		if err != nil {
			return "", err
		}
		if !had {
			return c.label() + " had no parent", nil
		}
		return c.label() + " has no parent now", nil
	}
	var p Caller
	if parent == "" {
		var ok bool
		if p, ok = CallingSession(); !ok {
			return "", errors.New("not run from a Claude Code or Codex session: name the parent with --to")
		}
	} else if p, err = runningCaller(parent, live); err != nil {
		return "", err
	}
	p.Name = cmp.Or(p.Name, p.ID)
	if !c.byID && p.Name == c.name || c.id != "" && p.ID == c.id {
		return "", fmt.Errorf("%s can't be its own parent", c.label())
	}
	if IsOrchestrator(c.name, c.id) {
		return "", fmt.Errorf("%s is the orchestrator, which is never anyone's child: adopt its sessions under it instead", c.label())
	}
	loopName := c.name
	if c.byID {
		loopName = "" // others may share its title: only its id tells
	}
	if LoadParents().isAbove(loopName, c.id, p.Name, p.ID) {
		return "", fmt.Errorf("%s is under %s already: adopting it would make a loop", p.Name, c.label())
	}
	before, beforeErr := readParents()
	if err := c.setParent(p); err != nil {
		return "", err
	}
	msg := fmt.Sprintf("%s is under %s now", c.label(), p.Name)
	if w := c.capWarning(p, before, beforeErr, live); w != "" {
		msg += "\n" + w
	}
	return msg, nil
}

// adoptee is the session an adoption moves. Its record is kept under its
// name, as a launch's is, unless byID: one given by session id whose name
// can't stand for it (not a session name, shared, or not running, when who
// else has it isn't known) has its record kept under its id.
type adoptee struct {
	id, name string // either may be "": an unnamed session, or a name nothing runs
	byID     bool
}

// adoptIDPrefix is an argument that may be a session id or the start of
// one: at least 8 characters, so a short name (cafe) is never taken for one.
var adoptIDPrefix = regexp.MustCompile(`^[0-9a-f][0-9a-f-]{7,35}$`)

// adopteeOf is the session arg names. A name a running session or a record
// has is always that name; otherwise a session id, or a unique prefix of
// one, is that session; anything else is a name, running or not.
func adopteeOf(arg string, live map[string]LiveSession) (adoptee, error) {
	id := childIDOf(arg, live)
	rec, recorded := LoadParents().Parents[arg]
	if adoptIDPrefix.MatchString(arg) && id == "" && (!recorded || recordByID(arg, rec)) {
		ids := transcript.SessionIDsWithPrefix(arg)
		for x := range live { // one too new to have a transcript
			if strings.HasPrefix(x, arg) && !slices.Contains(ids, x) {
				ids = append(ids, x)
			}
		}
		got, err := oneID(arg, ids)
		if err != nil {
			return adoptee{}, err
		}
		if got != "" {
			return adopteeByID(got, live), nil
		}
		if len(arg) == 36 {
			return adoptee{}, fmt.Errorf("no session with id %s", arg)
		}
	}
	if !state.SessionName.MatchString(arg) {
		return adoptee{}, fmt.Errorf("name %q: use letters, digits, '.', '_' and '-' (at most 64), or give its session id (list_sessions shows it)", arg)
	}
	return adoptee{id: id, name: arg}, nil
}

// adopteeByID is the session with id: under its name when that is a session
// name and it is the one running session that has it.
func adopteeByID(id string, live map[string]LiveSession) adoptee {
	c := adoptee{id: id, byID: true}
	s, running := live[id]
	if !running {
		if convs := transcript.GetConversationsFor([]string{id}); len(convs) == 1 {
			c.name = convs[0].Title
		}
		return c
	}
	c.name = liveName(id, s)
	same := 0
	for x, o := range live {
		if liveName(x, o) == c.name {
			same++
		}
	}
	c.byID = same != 1 || !state.SessionName.MatchString(c.name)
	return c
}

// oneID is the one of ids that prefix means: itself when whole, "" when
// there are none, an error listing them when there are several.
func oneID(prefix string, ids []string) (string, error) {
	switch {
	case len(ids) == 0:
		return "", nil
	case len(ids) == 1:
		return ids[0], nil
	case slices.Contains(ids, prefix):
		return prefix, nil
	}
	slices.Sort(ids)
	return "", fmt.Errorf("%d sessions have an id starting %s: %s", len(ids), prefix, strings.Join(ids, ", "))
}

// liveName is what running session s, with id, is called.
func liveName(id string, s LiveSession) string {
	switch {
	case s.Codex: // a Codex session file carries no name
		return CodexName(id)
	case s.Agy:
		return cmp.Or(s.Stat.Name, AgyName(id))
	}
	return s.Stat.Name
}

// runningCaller is the one running session called arg, else the one whose
// id is or starts with arg.
func runningCaller(arg string, live map[string]LiveSession) (Caller, error) {
	caller := func(id string) Caller {
		c := Caller{ID: id, Name: liveName(id, live[id])}
		switch s := live[id]; {
		case s.Codex:
			c.Kind = transcript.KindCodex
		case s.Agy:
			c.Kind = transcript.KindAgy
		}
		return c
	}
	var named, ids []string
	for id, s := range live {
		if s.Codex && CodexName(id) == arg || !s.Codex && s.Stat.Name == arg {
			named = append(named, id)
		}
		if strings.HasPrefix(id, arg) {
			ids = append(ids, id)
		}
	}
	switch len(named) {
	case 0:
	case 1:
		return caller(named[0]), nil
	default:
		return Caller{}, fmt.Errorf("%d running sessions are named %s: give the session id of one", len(named), arg)
	}
	if adoptIDPrefix.MatchString(arg) {
		if id, err := oneID(arg, ids); err != nil {
			return Caller{}, err
		} else if id != "" {
			return caller(id), nil
		}
	}
	return Caller{}, fmt.Errorf("no running session named %s", arg)
}

// label is what messages call it.
func (c adoptee) label() string {
	switch {
	case !c.byID:
		return c.name
	case c.name == "":
		return c.id
	}
	return fmt.Sprintf("%q (%s)", c.name, c.id)
}

// setParent records p as its parent, dropping what an earlier adoption by
// the other key left.
func (c adoptee) setParent(p Caller) error {
	return WithParents(func(f *ParentsFile) bool {
		key := c.name
		if c.byID {
			key = c.id
		}
		for k, r := range f.Parents {
			if c.id != "" && r.ChildID == c.id && (c.byID || recordByID(k, r)) {
				delete(f.Parents, k)
			}
		}
		f.keepRenamed(key, c.id)
		f.Parents[key] = ParentRec{Child: c.name, ChildID: c.id, Parent: p.Name, ParentID: p.ID, ParentKind: p.Kind, At: time.Now().UTC()}
		delete(f.Detached, key)
		delete(f.Detached, c.id)
		return true
	})
}

// detach drops its record, saying whether it had one, and leaves a mark so
// that neither a brief's first line nor a record kept for another session
// of its name puts it back.
func (c adoptee) detach() (had bool, err error) {
	err = WithParents(func(f *ParentsFile) bool {
		now := time.Now().UTC()
		if c.byID {
			_, had = f.RecordFor(c.name, c.id)
			for k, r := range f.Parents {
				if r.ChildID == c.id {
					delete(f.Parents, k)
				}
			}
			f.Detached[c.id] = now
			return true
		}
		_, had = f.Parents[c.name]
		delete(f.Parents, c.name)
		f.Detached[c.name] = now
		// One adopted by id has its record there: the running session's,
		// else the only one with this name.
		var kept []string
		for k, r := range f.Parents {
			if recordByID(k, r) && (r.ChildID == c.id || c.id == "" && r.Child == c.name) {
				kept = append(kept, k)
			}
		}
		if len(kept) == 1 {
			had = true
			delete(f.Parents, kept[0])
			f.Detached[kept[0]] = now
		}
		return true
	})
	return had, err
}

// recordByID: the record kept under key is for exactly the session with
// that id, whatever others share its title: an adoption by session id, or
// a session with no name.
func recordByID(key string, r ParentRec) bool { return r.ChildID != "" && key == r.ChildID }

// anyByID: some record is kept by id, so a name alone may miss one.
func (f ParentsFile) anyByID() bool {
	for k, r := range f.Parents {
		if recordByID(k, r) {
			return true
		}
	}
	return false
}

// detachedSince: the session with id was detached by id after r was
// written, so r (kept under a name it shares) doesn't speak for it.
func (f ParentsFile) detachedSince(id string, r ParentRec) bool {
	t, ok := f.Detached[id]
	return ok && !r.At.After(t)
}

// RecordFor is the record of the session called name with session id (""
// when not known), as ResolveParents picks it: the later of the one under
// its name and the one kept by its id, else the latest under a name it had
// before a rename. The one under its name isn't its own when that is about a
// session that has moved on to another name (stillIs).
func (f ParentsFile) RecordFor(name, id string) (ParentRec, bool) {
	best, found := f.Parents[name]
	if id == "" {
		return best, found
	}
	if found && best.ChildID != "" && !newIdentities(f).stillIs(ListActor{Name: name, ID: id}, ListActor{Name: name, ID: best.ChildID}) {
		best, found = ParentRec{}, false
	}
	if r, ok := f.Parents[id]; ok && (!found || r.At.After(best.At)) {
		best, found = r, true
	}
	if !found {
		was := ""
		for k, r := range f.Parents {
			if r.ChildID == id && (!found || r.At.After(best.At) || r.At.Equal(best.At) && k > was) {
				best, was, found = r, k, true
			}
		}
	}
	if found && f.detachedSince(id, best) {
		return ParentRec{}, false
	}
	return best, found
}

// recordOf is RecordFor over the saved records, looking up the running
// session's id when the caller has only its name and some record is kept
// by id, or none under that name (a rename since), or that one may be
// another session's.
func recordOf(name, id string) (ParentRec, bool) {
	f := LoadParents()
	if r, named := f.Parents[name]; id == "" && (!named || r.ChildID != "" || f.anyByID()) {
		id = idOfNamed(name)
	}
	return f.RecordFor(name, id)
}

// childIDOf is the running session called child's id among live, "" if none.
func childIDOf(child string, live map[string]LiveSession) string {
	childID := ""
	for id, s := range live {
		if s.Stat.Name == child || (s.Codex && CodexName(id) == child) {
			childID = id
		}
	}
	return childID
}

// isAbove: the session called name, or with session id (either may be ""),
// is among the parents above the session called who with id whoID. One that
// only uses the name a parent had is not (stillIs).
func (f ParentsFile) isAbove(name, id, who, whoID string) bool {
	x := newIdentities(f)
	for range len(f.Parents) + 1 {
		r, ok := f.RecordFor(who, whoID)
		if !ok {
			return false
		}
		if x.stillIs(ListActor{Name: name, ID: id}, ListActor{Name: r.Parent, ID: r.ParentID}) {
			return true
		}
		who, whoID = r.Parent, r.ParentID
	}
	return false
}

// IsAncestor: the session called name, or with session id, is among the
// parents above the one called child (childID "" when not known) in the
// records. ccs claim lets an orchestrator take a claim from any session
// under it.
func IsAncestor(name, id, child, childID string) bool {
	return LoadParents().isAbove(name, id, child, childID)
}

// RunAdopt is `ccs adopt <name or id> [--to <parent>|none]`.
func RunAdopt(args []string, stdout, stderr io.Writer) int {
	usage := "usage: ccs adopt <name or session id> [--to <parent> | --to none]\n  makes the calling session (or --to's) the parent of that session; --to none detaches it.\n  A session id may be cut to a unique prefix of at least 8 characters, for the parent too"
	var name, to string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--to" && i+1 < len(args):
			to = args[i+1]
			i++
		case strings.HasPrefix(a, "--to="):
			to = strings.TrimPrefix(a, "--to=")
		case strings.HasPrefix(a, "-") || name != "":
			fmt.Fprintln(stderr, usage)
			return 2
		default:
			name = a
		}
	}
	if name == "" {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	msg, err := Adopt(name, to)
	if err != nil {
		fmt.Fprintln(stderr, "ccs adopt:", err)
		return 1
	}
	fmt.Fprintln(stdout, msg)
	return 0
}

// ResolveParents is each session's recorded parent among convs, by session
// id: a record's child is the newest session with its name (a /clear makes
// a new id under the same name), else the one with its id; its parent
// likewise by name, else id. A record kept by id (recordByID) is only ever
// that session's. Older sessions with that name follow the
// newest. Records whose ends aren't both listed, and any that would make a
// loop, are left out.
func ResolveParents(convs []transcript.Conversation, f ParentsFile) map[string]string {
	return ResolveLiveParents(convs, f, nil)
}

// ResolveLiveParents prefers a listed live endpoint, even after a rename.
// Once it closes, a replacement under the recorded name can take over.
func ResolveLiveParents(convs []transcript.Conversation, f ParentsFile, live map[string]bool) map[string]string {
	if len(f.Parents) == 0 {
		return nil
	}
	newest := map[string]transcript.Conversation{}
	ids := map[string]bool{}
	for _, c := range convs {
		ids[c.SessionID] = true
		if c.Title == "" {
			continue
		}
		n, ok := newest[c.Title]
		if !ok || (live[c.SessionID] && !live[n.SessionID]) ||
			(live[c.SessionID] == live[n.SessionID] && c.LastTimestamp > n.LastTimestamp) {
			newest[c.Title] = c
		}
	}
	find := func(name, id string) (string, bool) {
		if id != "" && live[id] {
			if !ids[id] {
				return "", false // running, just not listed: never whoever has its old name
			}
			return id, newest[name].SessionID == id
		}
		if c, ok := newest[name]; ok {
			return c.SessionID, true
		}
		if id != "" && ids[id] {
			return id, false
		}
		return "", false
	}
	out := map[string]string{}
	won := map[string]claim{}
	for key, r := range f.Parents {
		child, byName := find(r.Child, r.ChildID)
		if recordByID(key, r) {
			child, byName = "", true
			if ids[key] {
				child = key
			}
		}
		parent, _ := find(r.Parent, r.ParentID)
		if child == "" || parent == "" || child == parent || f.detachedSince(child, r) {
			continue
		}
		// Two records can reach one session: a renamed session is still
		// its old name's record's ChildID, and has its new name's record
		// once it's adopted under that. The one naming it as it is now
		// wins, then the newer; never the map's order.
		c := claim{byName, r.At, key}
		if w, ok := won[child]; ok && !c.beats(w) {
			continue
		}
		won[child], out[child] = c, parent
	}
	// The older sessions with a record's name (before a /clear, or the name
	// used again) go where the newest does, unless a record of their own
	// says otherwise: records are kept one per name, so they'd have none.
	for _, c := range convs {
		if _, ok := out[c.SessionID]; ok || c.Title == "" {
			continue
		}
		if _, ok := f.Detached[c.SessionID]; ok {
			continue
		}
		n := newest[c.Title]
		if w := won[n.SessionID]; w.key == n.SessionID {
			continue // kept by its id: only ever its own, whoever shares its title
		}
		if p := out[n.SessionID]; p != "" && p != c.SessionID && n.SessionID != c.SessionID {
			out[c.SessionID] = p
		}
	}
	for child := range out { // break any loop the records make
		seen := map[string]bool{child: true}
		for p := out[child]; p != ""; p = out[p] {
			if seen[p] {
				delete(out, child)
				break
			}
			seen[p] = true
		}
	}
	return out
}

// claim is how a record reached the session it names, for ResolveParents
// to choose between two records that reach one session.
type claim struct {
	byName bool // by the name it has now or a record kept by its id, not by a name's saved id
	at     time.Time
	key    string
}

// beats: c is the record to follow over w, by name before by id, then the
// newer, then by key so the answer never depends on the map's order.
func (c claim) beats(w claim) bool {
	if c.byName != w.byName {
		return c.byName
	}
	if !c.at.Equal(w.at) {
		return c.at.After(w.at)
	}
	return c.key > w.key
}

// ParentNamesLoaded is ParentNames for a load of only some sessions (the
// running ones): a child whose parent isn't among convs still gets the name
// its record gives, so a running session under a closed orchestrator keeps
// its parent in session_triage and list_sessions. running is the running
// sessions' names by id: a renamed parent goes by the name it has now.
func ParentNamesLoaded(convs []transcript.Conversation, running map[string]string) map[string]string {
	f := LoadParents()
	out := f.parentNames(convs, running)
	byName, ids := map[string]string{}, map[string]bool{}
	for _, c := range convs {
		ids[c.SessionID] = true
		if c.Title != "" {
			if _, ok := byName[c.Title]; !ok {
				byName[c.Title] = c.SessionID
			}
		}
	}
	resolved := maps.Clone(out)
	won := map[string]claim{}
	parentNow := f.ParentNow(running)
	for key, r := range f.Parents {
		child, named := byName[r.Child], true
		if recordByID(key, r) {
			child = ""
			if ids[key] {
				child = key
			}
		} else if n := running[r.ChildID]; n != "" { // it, not whoever has its old name
			child, named = "", n == r.Child
			if ids[r.ChildID] {
				child = r.ChildID
			}
		} else if child == "" && ids[r.ChildID] {
			child, named = r.ChildID, false
		}
		if child == "" || f.detachedSince(child, r) || resolved[child] != "" || r.Parent == "" {
			continue
		}
		c := claim{named, r.At, key} // as in ResolveParents
		if w, ok := won[child]; ok && !c.beats(w) {
			continue
		}
		name, _ := parentNow(r)
		won[child], out[child] = c, name
	}
	return out
}

// ParentNames is each session's recorded parent's name, by the child's
// session id, for list_sessions and session_triage. running is the running
// sessions' names by id.
func ParentNames(convs []transcript.Conversation, running map[string]string) map[string]string {
	return LoadParents().parentNames(convs, running)
}

func (f ParentsFile) parentNames(convs []transcript.Conversation, running map[string]string) map[string]string {
	live := map[string]bool{}
	for id := range running {
		live[id] = true
	}
	ids := ResolveLiveParents(convs, f, live)
	title := map[string]string{}
	for _, c := range convs {
		title[c.SessionID] = cmp.Or(c.Title, c.SessionID)
	}
	out := map[string]string{}
	for child, parent := range ids {
		out[child] = cmp.Or(running[parent], title[parent])
	}
	return out
}
