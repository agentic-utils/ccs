package sessions

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// The session tree as the orchestrators' scorecard counts it, its depth limit
// and its suggested span. The scorecard, ccs tree-stats and the line a launch
// or an adoption adds to its reply (capWarning) all read them here, so they
// can't disagree.

const (
	// SuggestedSpan is how many running direct sessions a parent is suggested
	// to have. Advice only: each separate job gets its own session, however
	// many that makes, so going past it is a hint and never a failure.
	SuggestedSpan = 6
	// MaxDepth is how many levels of running sessions a tree may have below
	// its orchestrator: sub-orchestrators and workers. People are told it
	// counting the orchestrator (MaxLevels), so it can't be read two ways.
	MaxDepth  = 2
	MaxLevels = MaxDepth + 1
)

// orchTopName is what the orchestrator recorded in orchestrator.json is
// called when no session name for it is known.
const orchTopName = "orchestrator"

// OrgNode is one session with others recorded under it: its name, session
// id and the names of the sessions it launched.
type OrgNode struct {
	Name, ID string
	Kids     []string
	// Orchestrator: it gets a scorecard (OrgTree says which do).
	Orchestrator bool
}

// OrchestratorID is the orchestrator ccs orchestrator set up, from
// orchestrator.json beside the settings (or coordinator.json, from before the
// rename, until ccs has copied it); "" when there is none.
func OrchestratorID() (id, name string) {
	var r struct {
		SessionID string `json:"session_id"`
		Name      string `json:"name"`
	}
	data, legacy, err := state.ReadOrchestrator()
	if err == nil {
		json.Unmarshal(data, &r)
	}
	if legacy && r.Name == "" {
		r.Name = state.LegacyOrchestratorName // ccs called it that before the rename
	}
	return r.SessionID, r.Name
}

// OrgTree is every session with others recorded under it in f and, for each
// name, its parent's. It goes by the names in f, so f is ParentsFile.Current
// wherever a session may have been renamed. topID and topName are the orchestrator's
// (OrchestratorID). launched says whether a record makes its parent an
// orchestrator (Orchestrator), as the top one always is.
func OrgTree(f ParentsFile, topID, topName string, launched func(ParentRec) bool) (nodes map[string]*OrgNode, parentOf map[string]string, top string) {
	nodes, parentOf = map[string]*OrgNode{}, map[string]string{}
	at := map[string]time.Time{} // when each node's ID was recorded: the newest stands
	for _, name := range slices.Sorted(maps.Keys(f.Parents)) {
		p := f.Parents[name]
		child := cmp.Or(p.Child, name)
		if p.Parent == "" || child == p.Parent {
			continue
		}
		parentOf[child] = p.Parent
		n := nodes[p.Parent]
		if n == nil {
			n = &OrgNode{Name: p.Parent}
			nodes[p.Parent] = n
		}
		if p.ParentID != "" && (n.ID == "" || p.At.After(at[p.Parent])) {
			n.ID, at[p.Parent] = p.ParentID, p.At
		}
		if topID != "" && p.ParentID == topID {
			top = p.Parent
		}
		n.Kids = append(n.Kids, child)
		n.Orchestrator = n.Orchestrator || launched(p)
	}
	if topID != "" {
		if top == "" {
			top = cmp.Or(strings.TrimSpace(topName), orchTopName)
			if nodes[top] == nil {
				nodes[top] = &OrgNode{Name: top}
			}
		}
		nodes[top].ID, nodes[top].Orchestrator = topID, true
	}
	for _, n := range nodes {
		slices.Sort(n.Kids)
	}
	return nodes, parentOf, top
}

// Subtree is every name recorded under name, running or not, and how many
// levels below it the deepest running one is. A closed session with nothing
// running under it adds no depth; one with something running under it still
// counts as a level, since the list keeps its row and draws them under it.
func Subtree(nodes map[string]*OrgNode, name string, running func(name string) bool) (names map[string]bool, depth int) {
	names = map[string]bool{}
	var walk func(n string, d int)
	walk = func(n string, d int) {
		node := nodes[n]
		if node == nil {
			return
		}
		for _, k := range node.Kids {
			if names[k] || k == name {
				continue
			}
			names[k] = true
			if running(k) {
				depth = max(depth, d+1)
			}
			walk(k, d+1)
		}
	}
	walk(name, 0)
	return names, depth
}

// IsDirect: the running session called name, with session id, counts as one
// of parent's direct sessions: recorded under it or, for the top
// orchestrator, which answers for every session, under nobody else.
func IsDirect(nodes map[string]*OrgNode, top, parent, name, id string) bool {
	node := nodes[parent]
	if node == nil || name == parent || id != "" && id == node.ID {
		return false
	}
	if slices.Contains(node.Kids, name) {
		return true
	}
	if parent != top {
		return false
	}
	for n, other := range nodes {
		if n != top && slices.Contains(other.Kids, name) {
			return false
		}
	}
	return true
}

// capMove is one session a launch or an adoption has just put under parent.
type capMove struct {
	child, id string // its name in the records, and its session id when known
	arg       string // what ccs adopt takes for it
	parent    string
	running   bool // it runs now, or is about to
}

// capCheck is where a capMove left the tree. Zero numbers are within the
// suggested span and the depth limit.
type capCheck struct {
	capMove
	direct int    // the parent's running direct sessions, when over SuggestedSpan
	levels int    // how deep the session, or what runs under it, sits below top, when over MaxDepth
	below  int    // how many levels below it its own deepest running session is
	top    string // the highest orchestrator above it
	// to is, for a tree too deep, the nearest running session above it that
	// would bring it within the limit; "" when none can.
	to string
}

func (c capCheck) over() bool { return c.direct > 0 || c.levels > 0 }

// checkCaps says whether mv, already recorded in f, took its parent past the
// suggested span or the tree over the depth limit, and which session above it
// would mend the depth. It counts as the scorecard does:
// direct sessions and depth are of the running ones, in live.
func checkCaps(f ParentsFile, topID, topName string, live map[string]LiveSession, mv capMove) capCheck {
	names, running := map[string]string{}, map[string]int{}
	for id, s := range live {
		names[id] = liveName(id, s)
		running[names[id]]++
	}
	mv.child = cmp.Or(names[mv.id], mv.child)
	c := capCheck{capMove: mv}
	f = f.Current(names)
	nodes, parentOf, top := OrgTree(f, topID, cmp.Or(names[topID], topName), ParentRec.Launched)
	isChild := func(id string) bool { return mv.id != "" && id == mv.id || mv.id == "" && names[id] == mv.child }
	// direct is parent's running direct sessions but the one that moved.
	direct := func(parent string) int {
		n := 0
		for id := range live {
			if !isChild(id) && IsDirect(nodes, top, parent, names[id], id) {
				n++
			}
		}
		return n
	}
	// above is name and every session above it, nearest first.
	above := func(name string) []string {
		chain := []string{name}
		for p := parentOf[name]; p != "" && !slices.Contains(chain, p); p = parentOf[p] {
			chain = append(chain, p)
		}
		return chain
	}
	// level is how far name sits below the highest orchestrator above it.
	level := func(name string) (int, string) {
		chain := above(name)
		for i := len(chain) - 1; i > 0; i-- {
			if n := nodes[chain[i]]; n != nil && n.Orchestrator {
				return i, chain[i]
			}
		}
		return 0, name
	}
	under, below := Subtree(nodes, mv.child, func(name string) bool { return running[name] > 0 })
	c.below = below
	at, highest := level(mv.parent)
	c.top = highest
	if d := direct(mv.parent) + 1; mv.running && d > SuggestedSpan {
		c.direct = d
	}
	if d := at + 1 + below; (mv.running || below > 0) && d > MaxDepth {
		c.levels = d
	}
	if c.levels == 0 { // nothing to move: past the span, nobody else is named
		return c
	}
	for _, name := range above(mv.parent)[1:] { // the nearest one keeps it closest to its work
		if l, _ := level(name); name != mv.child && !under[name] && running[name] == 1 &&
			state.SessionName.MatchString(name) && l+1+below <= MaxDepth {
			c.to = name
			break
		}
	}
	return c
}

// text is what the reply says, a line each: a warning when the tree is too
// deep, with what to do about it, and a hint when the parent has more than the
// suggested span.
func (c capCheck) text() string {
	var lines []string
	if c.levels > 0 {
		what := c.child + " makes"
		if c.below > 0 {
			what = "the sessions under " + c.child + " make"
		}
		var do string
		switch {
		case c.to != "":
			do = fmt.Sprintf("To put it right: ccs adopt %s --to %s", c.arg, c.to)
		case 1+c.below > MaxDepth:
			do = fmt.Sprintf("No parent brings it within the limit while its own sessions go %d deep: move those up first", c.below)
		default:
			do = "None of the sessions above it that it would fit under can take it now: they aren't running, or share a name"
		}
		lines = append(lines, fmt.Sprintf("warning: %s the tree %d levels, over the limit of %d (counting %s). %s", what, c.levels+1, MaxLevels, c.top, do))
	}
	if c.direct > 0 {
		lines = append(lines, fmt.Sprintf("hint: %s now has %d direct sessions, more than the suggested %d. That's fine when each is a separate job", c.parent, c.direct, SuggestedSpan))
	}
	return strings.Join(lines, "\n")
}

// capWarning is what text says of mv, "" when there's nothing to say or
// the session was under that parent already (a resume, or adopting it again,
// adds nobody). was is the record it had before, beforeErr the error reading
// the records then; what (launch, adopt) is for the activity log. It reads the records
// and live only, and never fails: with no answer it logs why.
func capWarning(what string, beforeErr error, was ParentRec, had bool, parentID string, live map[string]LiveSession, mv capMove) string {
	if beforeErr != nil {
		state.LogActivity("%s %s: can't check the tree's size: %v", what, mv.child, beforeErr)
		return ""
	}
	if had && StillIs(LiveNames(live), ListActor{Name: mv.parent, ID: parentID}, ListActor{Name: was.Parent, ID: was.ParentID}) {
		return ""
	}
	f, err := readParents()
	if err != nil {
		state.LogActivity("%s %s: can't check the tree's size: %v", what, mv.child, err)
		return ""
	}
	topID, topName := OrchestratorID()
	c := checkCaps(f, topID, topName, live, mv)
	if !c.over() {
		return ""
	}
	w := c.text()
	state.LogActivity("%s %s: %s", what, mv.child, w)
	return w
}

// launchCapWarning is capWarning for a launch just recorded as rec. Only a
// resume can be of a session already under that parent: a new one adds to it
// even when it reuses a closed session's name.
func launchCapWarning(o LaunchOpts, rec ParentRec, before ParentsFile, beforeErr error) string {
	var was ParentRec
	had := false
	if o.Resume != "" && beforeErr == nil {
		was, had = before.RecordFor(o.Name, o.Resume)
	}
	return capWarning("launch", beforeErr, was, had, rec.ParentID, ScanSessions(nil),
		capMove{child: o.Name, arg: o.Name, parent: rec.Parent, running: true})
}

// capWarning is capWarning for the adoption of c by p.
func (c adoptee) capWarning(p Caller, before ParentsFile, beforeErr error, live map[string]LiveSession) string {
	was, had := before.RecordFor(c.name, c.id)
	_, running := live[c.id]
	key := c.name
	if c.byID {
		key = c.id
	}
	return capWarning("adopt", beforeErr, was, had, p.ID, live,
		capMove{child: cmp.Or(c.name, key), id: c.id, arg: key, parent: p.Name, running: running})
}
