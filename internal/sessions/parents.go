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
	// replaced its child, "reorg-run" a ccs reorg's own claude -p run.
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

// ParentsFile is launch-parents.json: one record per child name, the latest
// launch or adoption winning.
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
	var f ParentsFile
	if data, err := os.ReadFile(ParentsPath()); err == nil {
		json.Unmarshal(data, &f)
	}
	if f.Parents == nil {
		f.Parents = map[string]ParentRec{}
	}
	if f.Detached == nil {
		f.Detached = map[string]time.Time{}
	}
	return f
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

func setParent(name, childID string, p Caller) error {
	return SetParents([]ParentRec{{Child: name, ChildID: childID, Parent: p.Name, ParentID: p.ID, ParentKind: p.Kind}})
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
			f.Parents[key] = r
			delete(f.Detached, key) // an explicit record ends a detach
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
// named child, as if it had launched it; to "none" drops its record, so it
// goes back to the list's ordinary sections. The parent must be running
// (it's the one that will look after it); the child needn't be.
func Adopt(child, parent string) (string, error) {
	if !state.SessionName.MatchString(child) {
		return "", fmt.Errorf("name %q: use letters, digits, '.', '_' and '-' (at most 64)", child)
	}
	if parent == "none" {
		had := false
		err := WithParents(func(f *ParentsFile) bool {
			_, had = f.Parents[child]
			delete(f.Parents, child)
			f.Detached[child] = time.Now().UTC() // a brief's first line mustn't put it back
			return true
		})
		if err != nil {
			return "", err
		}
		if !had {
			return child + " had no parent", nil
		}
		return child + " has no parent now", nil
	}
	var p Caller
	live := ScanSessions(nil)
	if parent == "" {
		var ok bool
		if p, ok = CallingSession(); !ok {
			return "", errors.New("not run from a Claude Code or Codex session: name the parent with --to")
		}
	} else {
		var found []Caller
		for id, s := range live {
			switch {
			case s.Codex && CodexName(id) == parent: // a Codex session file carries no name
				found = append(found, Caller{ID: id, Name: parent, Kind: transcript.KindCodex})
			case !s.Codex && s.Stat.Name == parent:
				c := Caller{ID: id, Name: parent}
				if s.Agy {
					c.Kind = transcript.KindAgy
				}
				found = append(found, c)
			}
		}
		switch len(found) {
		case 0:
			return "", fmt.Errorf("no running session named %s", parent)
		case 1:
			p = found[0]
		default:
			return "", fmt.Errorf("%d running sessions are named %s", len(found), parent)
		}
	}
	if p.Name == child {
		return "", fmt.Errorf("%s can't be its own parent", child)
	}
	if IsOrchestrator(child, childIDOf(child, live)) {
		return "", fmt.Errorf("%s is the orchestrator, which is never anyone's child: adopt its sessions under it instead", child)
	}
	if ancestorOf(child, p.Name) {
		return "", fmt.Errorf("%s is under %s already: adopting it would make a loop", p.Name, child)
	}
	if err := setParent(child, childIDOf(child, live), p); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s is under %s now", child, p.Name), nil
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

// ancestorOf: name is among the parents above who, by the records' names.
func ancestorOf(name, who string) bool {
	f := LoadParents()
	for range len(f.Parents) + 1 {
		r, ok := f.Parents[who]
		if !ok {
			return false
		}
		if r.Parent == name {
			return true
		}
		who = r.Parent
	}
	return false
}

// IsAncestor: the session called name, or with session id, is among the
// parents above child (a name) in the records. ccs claim lets an
// orchestrator take a claim from any session under it.
func IsAncestor(name, id, child string) bool {
	f := LoadParents()
	for range len(f.Parents) + 1 {
		r, ok := f.Parents[child]
		if !ok {
			return false
		}
		if (name != "" && r.Parent == name) || (id != "" && r.ParentID == id) {
			return true
		}
		child = r.Parent
	}
	return false
}

// RunAdopt is `ccs adopt <name> [--to <parent>|none]`.
func RunAdopt(args []string, stdout, stderr io.Writer) int {
	usage := "usage: ccs adopt <name> [--to <parent> | --to none]\n  makes the calling session (or --to's) the parent of the session named <name>; --to none detaches it"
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
// likewise by name, else id. Older sessions with that name follow the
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
		if id != "" && ids[id] && live[id] {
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
		parent, _ := find(r.Parent, r.ParentID)
		if child == "" || parent == "" || child == parent {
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
		n := newest[c.Title]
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
	byName bool // by the name it has now, not by a saved id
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
// its parent in session_triage and list_sessions.
func ParentNamesLoaded(convs []transcript.Conversation) map[string]string {
	out := ParentNames(convs)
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
	for key, r := range LoadParents().Parents {
		child, named := byName[r.Child], true
		if child == "" && ids[r.ChildID] {
			child, named = r.ChildID, false
		}
		if child == "" || resolved[child] != "" || r.Parent == "" {
			continue
		}
		c := claim{named, r.At, key} // as in ResolveParents
		if w, ok := won[child]; ok && !c.beats(w) {
			continue
		}
		won[child], out[child] = c, r.Parent
	}
	return out
}

// ParentNames is each session's recorded parent's name, by the child's
// session id, for list_sessions and session_triage.
func ParentNames(convs []transcript.Conversation) map[string]string {
	f := LoadParents()
	ids := ResolveParents(convs, f)
	title := map[string]string{}
	for _, c := range convs {
		title[c.SessionID] = cmp.Or(c.Title, c.SessionID)
	}
	out := map[string]string{}
	for child, parent := range ids {
		out[child] = title[parent]
	}
	return out
}
