package transcript

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// Codex subagents (spawn_agent) are threads of their own: a rollout whose
// session_meta source.subagent.thread_spawn.parent_thread_id names the
// thread that spawned it (Conversation.ParentID). They run inside their
// parent's codex process, so no process or session file says whether one is
// running; its own rollout does, since each records its own turns
// (task_started, then task_complete or turn_aborted: CodexBusy).
//
// Measured on real rollouts: every line a subagent wrote came while its
// parent's turn was open, so the parent shows busy throughout and its
// subagents add what it waits on, not a different status.

// codexSubagentsTTL: how often the rollouts are looked through again for
// subagents (the preview asks on every frame).
const codexSubagentsTTL = 2 * time.Second

// CodexSubagent is one of a Codex thread's subagents as last read.
type CodexSubagent struct {
	Conv      Conversation
	Name      string    // its agent_path's last part, else nickname, else its topic
	LastWrite time.Time // its rollout's modification time
}

var codexSubagentIndex = struct {
	sync.Mutex
	at    time.Time
	home  string              // the CodexHome it was built from
	kids  map[string][]string // parent thread → its subagents' rollouts
	metas map[string]codexKid // by rollout path: a session_meta never changes
}{kids: map[string][]string{}, metas: map[string]codexKid{}}

// ResetCodexSubagents forgets the index, so the next CodexSubagentsOf looks
// through the rollouts again (DropParseCache; tests after writing one).
func ResetCodexSubagents() {
	idx := &codexSubagentIndex
	idx.Lock()
	idx.at, idx.home, idx.kids, idx.metas = time.Time{}, "", map[string][]string{}, map[string]codexKid{}
	idx.Unlock()
}

// codexKid is what a rollout's session_meta says about it as a subagent;
// parent "" when it isn't one.
type codexKid struct {
	parent, name string
}

// codexSubagentMeta reads the parent and name from a rollout's first line;
// false when it can't be read yet (a rollout just created), so it's tried
// again rather than kept as no subagent.
func codexSubagentMeta(path string) (codexKid, bool) {
	m, ok := ReadCodexMeta(path)
	if !ok {
		return codexKid{}, false
	}
	_, parent, guardian := codexSource(m.Source)
	if guardian {
		return codexKid{}, true
	}
	name := ""
	if p := strings.TrimRight(m.AgentPath, "/"); p != "" {
		name = filepath.Base(p)
	}
	if name == "" {
		name = m.AgentNickname
	}
	return codexKid{parent: parent, name: CleanText(name)}, true
}

// refreshCodexSubagents rebuilds the parent index from the rollouts written
// within SubagentCallMax: one stat a rollout, and a first-line read only for
// one not seen before. Older rollouts can't hold a running subagent.
func refreshCodexSubagents(now time.Time) {
	idx := &codexSubagentIndex
	home := CodexHome()
	if !idx.at.IsZero() && idx.home == home && now.Sub(idx.at) < codexSubagentsTTL {
		return
	}
	idx.at, idx.home = now, home
	kids := map[string][]string{}
	seen := map[string]bool{}
	oldest := state.AwakeAgo(now, SubagentCallMax)
	for _, path := range CodexRollouts() {
		info, err := os.Stat(path)
		if err != nil || !info.ModTime().After(oldest) {
			continue
		}
		seen[path] = true
		k, ok := idx.metas[path]
		if !ok {
			if k, ok = codexSubagentMeta(path); ok {
				idx.metas[path] = k
			}
		}
		if k.parent != "" {
			kids[k.parent] = append(kids[k.parent], path)
		}
	}
	for path := range idx.metas {
		if !seen[path] {
			delete(idx.metas, path)
		}
	}
	idx.kids = kids
}

// CodexSubagentsOf is the Codex thread parent's subagents whose rollouts
// were written within SubagentCallMax, newest first; nil for anything that
// isn't a Codex thread. Each is parsed through ParseCodexFile, whose cache
// keeps an unchanged one.
func CodexSubagentsOf(parent Conversation) []CodexSubagent {
	return codexSubagentsOf(parent, false)
}

// FreshCodexSubagentsOf notices newly spawned threads before a restart,
// keeping the immutable metadata of rollouts already indexed.
func FreshCodexSubagentsOf(parent Conversation) []CodexSubagent {
	return codexSubagentsOf(parent, true)
}

func codexSubagentsOf(parent Conversation, fresh bool) []CodexSubagent {
	if parent.Kind != KindCodex || parent.SessionID == "" {
		return nil
	}
	now := time.Now()
	idx := &codexSubagentIndex
	idx.Lock()
	defer idx.Unlock()
	if fresh {
		idx.at = time.Time{}
	}
	refreshCodexSubagents(now)
	var out []CodexSubagent
	for _, path := range idx.kids[parent.SessionID] {
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		c, _ := ParseCodexFile(path, time.Time{}, 0)
		if c == nil {
			continue
		}
		name := idx.metas[path].name
		if name == "" {
			name = ShortTopic(*c)
		}
		out = append(out, CodexSubagent{Conv: *c, Name: name, LastWrite: info.ModTime()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastWrite.After(out[j].LastWrite) })
	return out
}

// CodexSubagentRunning: s's own turn is open (CodexBusy) and it is still
// writing (within SubagentIdle), or, while its parent's turn is open too,
// quiet inside one long call for up to SubagentCallMax. The parent's open
// turn is what covers a quiet subagent: a run killed with its process
// leaves both turns open, which the cap ends; a subagent whose parent's
// turn has ended counts only while it writes.
func CodexSubagentRunning(s CodexSubagent, parentBusy bool, now time.Time) bool {
	if !s.Conv.CodexBusy {
		return false
	}
	return !state.AwakeFor(s.LastWrite, now, SubagentIdle) || parentBusy && !state.AwakeFor(s.LastWrite, now, SubagentCallMax)
}

// CodexSubagentsRunning counts parent's subagents CodexSubagentRunning says
// are running.
func CodexSubagentsRunning(parent Conversation, now time.Time) int {
	n := 0
	for _, s := range CodexSubagentsOf(parent) {
		if CodexSubagentRunning(s, parent.CodexBusy, now) {
			n++
		}
	}
	return n
}
