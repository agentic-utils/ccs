package tui

import (
	"maps"
	"slices"
	"strings"
)

// A live update can replace the session behind a name, remove the PR
// under the cursor, or change Close into Reopen between two keys.
type actionTarget struct {
	session                string
	pid                    int
	prScreen               bool
	aside                  int64
	pr, head, state, merge string
	intent                 mergeTarget
	draft                  bool
	marks, hidden          string
}

func (m model) actionTarget() actionTarget {
	if !m.screenCovers() {
		id := m.selectedSession()
		return actionTarget{session: id, pid: m.livePIDs[id]}
	}
	u := m.prRow()
	p := m.prs[u]
	merge, _, _ := prKeys(p)
	t := actionTarget{prScreen: true, aside: m.asides[u].Set, pr: u, head: p.MergeHead(), intent: m.mergeTarget(u), state: p.State, merge: merge, draft: p.Draft}
	if len(m.prMarks) > 0 {
		t.marks = strings.Join(slices.Sorted(maps.Keys(m.prMarks)), "\n")
		t.hidden = strings.Join(m.hiddenMarks(), "\n")
	}
	return t
}
