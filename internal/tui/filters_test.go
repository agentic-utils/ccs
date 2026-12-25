package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// filterModel is a list of made-up sessions, one for each state a filter
// tells apart.
func filterModel(t *testing.T) model {
	t.Helper()
	now := time.Now().UTC()
	ago := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }
	conv := func(id, cwd string, last time.Duration, text string) transcript.Conversation {
		return transcript.Conversation{SessionID: id, Title: id, Cwd: cwd, LastTimestamp: ago(last),
			Messages: []transcript.Message{{Role: "user", Text: "start"}, {Role: "assistant", Text: text, Ts: ago(last)}}}
	}
	convs := []transcript.Conversation{
		conv("waiter", "/w/alpha", time.Minute, "working on the login"),
		conv("held", "/w/alpha", time.Minute, "one more"),
		conv("asker", "/w/alpha", 2*time.Minute, "shall I push?"),
		conv("worker", "/w/beta/.claude/worktrees/feat", 3*time.Minute, "fixing the login"),
		conv("finished", "/w/beta", 4*time.Hour, "all done"),
		conv("quiet", "/w/beta", 5*time.Hour, "nothing new"),
		conv("gone", "/w/gamma", 10*24*time.Hour, "old login work"),
		conv("pinme", "/w/gamma", 2*24*time.Hour, "keep this"),
		conv("napping", "/w/gamma", 3*24*time.Hour, "later"),
		conv("restful", "/w/gamma", 3*24*time.Hour, "settled"),
	}
	cx := conv("cx", "/w/delta", time.Hour, "codex reply")
	cx.Kind = transcript.KindCodex
	exec := conv("cxexec", "/w/delta", time.Hour, "one-shot")
	exec.Kind, exec.CodexExec = transcript.KindCodex, true
	ag := conv("ag", "/w/delta", time.Hour, "agy reply")
	ag.Kind = transcript.KindAgy
	sub := conv("sub", "/w/delta", time.Hour, "subagent reply")
	sub.Kind = transcript.KindSubagent
	convs = append(convs, cx, exec, ag, sub)
	for i := range convs {
		if convs[i].SessionID == "worker" || convs[i].SessionID == "finished" || convs[i].SessionID == "gone" {
			convs[i].PRs = []string{"https://github.com/o/r/pull/" + convs[i].SessionID}
		}
	}

	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 160, 60
	m.live = map[string]bool{"waiter": true, "held": true, "asker": true, "worker": true, "finished": true, "quiet": true}
	m.chatStatus = map[string]sessions.SessionStat{
		"waiter": {Status: "waiting"}, "held": {Status: "busy"}, "asker": {Status: "idle"},
		"worker": {Status: "busy"}, "finished": {Status: "idle"}, "quiet": {Status: "idle"},
	}
	m.heldPrompt = map[string]mcp.HeldPrompt{"held": {}}
	m.marks = &sessionMarks{
		Since:  now.Add(-30 * 24 * time.Hour),
		Seen:   map[string]time.Time{"quiet": now, "gone": now, "pinme": now, "napping": now, "restful": now, "cx": now, "cxexec": now, "ag": now, "sub": now, "waiter": now, "held": now, "asker": now, "worker": now},
		Pinned: []string{"pinme"},
	}
	old := prsOf
	prsOf = func(c transcript.Conversation) []string { return c.PRs }
	t.Cleanup(func() { prsOf = old })
	m.prs = map[string]github.PRInfo{
		"https://github.com/o/r/pull/worker":   {State: "OPEN", MergeState: "DIRTY"},
		"https://github.com/o/r/pull/finished": {State: "OPEN", MergeState: "CLEAN"},
		"https://github.com/o/r/pull/gone":     {State: "MERGED"},
	}
	return m
}

// search types q into the search and returns the session ids listed.
func search(m *model, q string) []string {
	m.textInput.SetValue(q)
	m.updateFilter()
	var ids []string
	for _, it := range m.filtered {
		ids = append(ids, it.conv.SessionID)
	}
	slices.Sort(ids)
	return ids
}

func TestSearchFiltersEachQualifier(t *testing.T) {
	m := filterModel(t)
	for _, tc := range []struct {
		q    string
		want []string
	}{
		{"is:waiting", []string{"held", "waiter"}},
		{"is:asked", []string{"asker"}},
		{"is:busy", []string{"worker"}},
		{"is:idle", []string{"finished", "quiet"}},
		{"is:done", []string{"finished"}},
		{"is:unread", []string{"finished"}},
		{"is:live", []string{"asker", "finished", "held", "quiet", "waiter", "worker"}},
		{"is:closed", []string{"ag", "cx", "gone", "napping", "pinme", "restful", "sub"}}, // the headless run stays hidden
		{"-is:live", []string{"ag", "cx", "gone", "napping", "pinme", "restful", "sub"}},
		{"is:pinned", []string{"pinme"}},
		{"is:headless", []string{"cxexec"}},
		{"pr:any", []string{"finished", "gone", "worker"}},
		{"pr:ready", []string{"finished"}},
		{"pr:failing", []string{"worker"}},
		{"pr:open", []string{"finished", "worker"}},
		{"pr:merged", []string{"gone"}},
		{"-pr:any is:live", []string{"asker", "held", "quiet", "waiter"}},
		{"in:beta", []string{"finished", "quiet", "worker"}}, // the worktree with its repo
		{"in:feat", nil},
		{"age:<1d is:closed", []string{"ag", "cx", "sub"}},
		{"age:>7d", []string{"gone"}},
		{"kind:codex", []string{"cx"}},
		{"kind:codex is:headless", []string{"cxexec"}},
		{"kind:agy", []string{"ag"}},
		{"kind:subagent", []string{"sub"}},
		{"kind:claude in:alpha", []string{"asker", "held", "waiter"}},
		{"login", []string{"gone", "waiter", "worker"}},
		{"login is:live", []string{"waiter", "worker"}},
		{"login -is:live", []string{"gone"}},
	} {
		if got := search(&m, tc.q); !slices.Equal(got, tc.want) {
			t.Errorf("%q lists %q, want %q", tc.q, got, tc.want)
		}
	}
}

func TestSearchFiltersHaveNoHits(t *testing.T) {
	m := filterModel(t)
	search(&m, "is:live")
	if m.hasFreeWords() || m.freeQuery() != "" {
		t.Error("a filter alone has no words to find")
	}
	if strings.Contains(m.View(), hitGlyph) {
		t.Error("filters alone draw no HITS")
	}
	search(&m, "is:live login")
	if m.freeQuery() != "login" {
		t.Errorf("free words = %q, want login", m.freeQuery())
	}
	i := slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == "worker" })
	if i < 0 || m.hitCount(m.filtered[i]) != 1 {
		t.Error("HITS count the free words only: is:live is in no message")
	}
	if !strings.Contains(m.View(), hitGlyph) {
		t.Error("words draw HITS")
	}
}

func TestSearchFilterNarrowsOnlyWhenItCan(t *testing.T) {
	m := filterModel(t)
	if got := search(&m, "age:<1d"); len(got) == 0 {
		t.Fatal("age:<1d lists the recent ones")
	}
	// age:<10d is wider than age:<1d: narrowing from the last results
	// would miss what it adds.
	if got := search(&m, "age:<10d"); !slices.Contains(got, "pinme") {
		t.Errorf("age:<10d after age:<1d lists %q, missing pinme", got)
	}
	search(&m, "is:")
	if got := search(&m, "is:headless"); !slices.Equal(got, []string{"cxexec"}) {
		t.Errorf("is:headless after is: lists %q: the hidden runs need a full pass", got)
	}
	search(&m, "login")
	if got := search(&m, "login is:headless"); len(got) != 0 {
		t.Errorf("login is:headless = %q", got)
	}
}

func TestSearchStateFilterFollowsTheSessions(t *testing.T) {
	m := filterModel(t)
	search(&m, "is:busy")
	m.chatStatus["quiet"] = sessions.SessionStat{Status: "busy", Since: time.Now()}
	m.refilterState()
	if !slices.ContainsFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == "quiet" }) {
		t.Error("a session that turned busy joins is:busy")
	}
}

func TestSearchFilterHint(t *testing.T) {
	m := filterModel(t)
	m.textInput.SetValue("login is:")
	if h := m.filterHint(200); !strings.Contains(h, "waiting") || !strings.Contains(h, "headless") {
		t.Errorf("is: lists its values: %q", h)
	}
	_, usage, _ := m.searchRowParts()
	if !strings.Contains(usage, "busy") {
		t.Errorf("the search row shows them: %q", usage)
	}
	m.textInput.SetValue("pr:re")
	if h := m.filterHint(200); !strings.Contains(h, "ready") || strings.Contains(h, "merged") {
		t.Errorf("pr:re offers ready only: %q", h)
	}
	m.textInput.SetValue("is:busy")
	if h := m.filterHint(200); h != "" {
		t.Errorf("a finished filter offers nothing: %q", h)
	}
}

// is:stuck lists the sessions marked with a red !, and the other states
// leave them out, as the title's colour does.
func TestSearchFiltersStuck(t *testing.T) {
	m := stuckModel(t)
	for q, want := range map[string][]string{
		"is:stuck": {"failed", "hung"}, "-is:stuck": {"asks", "works"}, "is:asked": {"asks"}, "is:busy": {"works"}, "is:idle": nil,
	} {
		if got := search(&m, q); !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", q, got, want)
		}
	}
}
