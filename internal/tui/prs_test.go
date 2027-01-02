package tui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

const (
	prA = "https://github.com/o/r/pull/1"
	prB = "https://github.com/o/r/pull/2"
	prC = "https://github.com/o/r/pull/3"
	prD = "https://github.com/o/r/pull/4"
)

func TestPRLinksParsed(t *testing.T) {
	var c transcript.Conversation
	for _, l := range []string{
		`{"type":"pr-link","prUrl":"` + prA + `"}`,
		`{"type":"pr-link","prUrl":"` + prB + `"}`,
		`{"type":"pr-link","prUrl":"` + prA + `"}`,                         // linked again
		`{"type":"pr-link","prUrl":"https://github.com/o/r\")}{x/pull/5"}`, // not a PR address
		`{"type":"pr-link","prUrl":"https://gitlab.com/o/r/pull/6"}`,       // not github.com
	} {
		transcript.ParseLine(&c, []byte(l))
	}
	if !slices.Equal(c.PRs, []string{prA, prB}) {
		t.Errorf("each github.com PR once, first touched first: %v", c.PRs)
	}
}

// ghLines is a Bash call running cmd and its result printing out.
func ghLines(id, cmd, out string) []string {
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	return []string{
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"` + id + `","name":"Bash","input":{"command":` + q(cmd) + `}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"` + id + `","content":` + q(out) + `}]}}`,
	}
}

func TestSubagentPRs(t *testing.T) {
	dir := t.TempDir()
	conv := transcript.Conversation{FilePath: filepath.Join(dir, "s.jsonl"), PRs: []string{prA}}
	sub := filepath.Join(dir, "s", "subagents")
	os.MkdirAll(filepath.Join(sub, "workflows", "wf_1"), 0o755)
	write := func(path string, lines []string) {
		f, _ := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		f.WriteString(strings.Join(lines, "\n") + "\n")
		f.Close()
	}
	a := filepath.Join(sub, "agent-a.jsonl")
	write(a, ghLines("t1", "gh pr create --fill", prA+"\n"+prB))
	write(filepath.Join(sub, "workflows", "wf_1", "agent-w.jsonl"), ghLines("t2", "gh pr create --fill", prC))
	if got := github.PRsOf(conv); !slices.Equal(got, []string{prA, prB, prC}) {
		t.Errorf("the session's own PRs, then its subagents' not among them: %v", got)
	}
	write(a, ghLines("t3", "gh pr merge 4 --merge", "✓ Merged pull request o/r#4"))
	github.SubPRCache.Lock()
	delete(github.SubPRCache.Dirs, conv.FilePath) // past subagentPRsTTL
	github.SubPRCache.Unlock()
	if got := github.PRsOf(conv); !slices.Contains(got, prD) {
		t.Errorf("a subagent's later output is read too: %v", got)
	}
}

func TestPRsOrderedReadyFirstMergedLast(t *testing.T) {
	m := model{prs: map[string]github.PRInfo{
		prA: {State: "MERGED", Title: "old"},
		prB: {State: "OPEN", MergeState: "BLOCKED", Review: "REVIEW_REQUIRED", Title: "waits"},
		prC: {State: "OPEN", MergeState: "CLEAN", Title: "go"},
		prD: {State: "OPEN", MergeState: "BLOCKED", Checks: "FAILURE", Failing: []string{"lint", "unit tests"}, Title: "broken"},
	}, width: 100}
	conv := transcript.Conversation{PRs: []string{prA, prB, prC, prD}}
	if got := m.sessionPRs(conv); !slices.Equal(got, []string{prC, prD, prB, prA}) {
		t.Errorf("ready, needs you, waiting, merged: %v", got)
	}
	lines := m.prLines(conv, 100, github.MaxPRLines, true)
	for i, want := range []string{"r#3 go · ready to merge", "r#4 broken · 2 checks failing", "r#2 waits · review required", "1 merged · ^O all"} {
		if !strings.Contains(strip2(lines[i]), want) {
			t.Errorf("line %d = %q, want %q", i, strip2(lines[i]), want)
		}
	}
	if got := strings.TrimSpace(m.prCell(conv, false)); got != "✓1 ✗1 ◷1 +1" {
		t.Errorf("PRS column counts every group: %q", got)
	}
	m.prs["https://github.com/o/r/pull/5"] = github.PRInfo{State: "CLOSED"}
	m.prs["https://github.com/o/r/pull/6"] = github.PRInfo{State: "GONE"}
	if got := strings.TrimSpace(m.prCell(transcript.Conversation{PRs: []string{prA, "https://github.com/o/r/pull/5", "https://github.com/o/r/pull/6"}}, false)); got != "+1" {
		t.Errorf("merged counted as +, closed and not found left out: %q", got)
	}
	if got := m.prCell(transcript.Conversation{PRs: []string{"https://github.com/o/r/pull/6"}}, false); strings.TrimSpace(got) != "" {
		t.Errorf("nothing found, nothing shown: %q", got)
	}
	m.prs[prB] = github.PRInfo{State: "OPEN", Draft: true, MergeState: "CLEAN"}
	if _, why := m.prs[prB].Status(); why != "draft" {
		t.Errorf("a draft is never ready to merge: %s", why)
	}
}

func TestPRFetchScope(t *testing.T) {
	var asked [][]string
	m := initialModel(buildItems([]transcript.Conversation{
		{SessionID: "new", LastTimestamp: time.Now().UTC().Format(time.RFC3339), PRs: []string{prA, prB}},
		{SessionID: "old", LastTimestamp: "2020-01-01T00:00:00Z", PRs: []string{prC}},
	}), "", nil)
	m.fetchPRs = func(urls []string) (map[string]github.PRInfo, error) { asked = append(asked, urls); return nil, nil }
	sel := func(id string) {
		m.cursor = slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == id })
	}
	// run sends what prCmd wants and applies the answers (none: the fake knows nothing).
	run := func() {
		var msgs []prDoneMsg
		var collect func(tea.Msg)
		collect = func(msg tea.Msg) {
			switch msg := msg.(type) {
			case tea.BatchMsg:
				for _, c := range msg {
					if c != nil {
						collect(c())
					}
				}
			case prDoneMsg:
				msgs = append(msgs, msg)
			}
		}
		if cmd := m.prCmd(); cmd != nil {
			collect(cmd())
		}
		for _, msg := range msgs {
			m.applyPRs(msg)
		}
	}
	sel("old")
	run()
	if len(asked) != 2 || !slices.Equal(asked[0], []string{prC}) || !slices.Equal(asked[1], []string{prA, prB}) {
		t.Fatalf("the selected session's PRs go first on their own, then a round of recent and selected sessions: %v", asked)
	}
	asked = nil
	run()
	if len(asked) != 0 {
		t.Fatalf("nothing more until the next round: %v", asked)
	}
	m.prs[prA] = github.PRInfo{State: "MERGED"}
	m.prs[prB] = github.PRInfo{State: "OPEN"}
	m.prs[prC] = github.PRInfo{State: "CLOSED", Read: time.Now()}
	m.prNext = time.Time{}
	run()
	if len(asked) != 1 || !slices.Equal(asked[0], []string{prB}) {
		t.Errorf("a round re-asks open PRs only, skip merged and recently closed ones: %v", asked)
	}
	// While a round is out, a newly selected session isn't kept waiting.
	m.prs = map[string]github.PRInfo{}
	m.prSelAsked = map[string]bool{}
	m.prNext, m.prRound = time.Time{}, prParallel
	asked = nil
	sel("new")
	run()
	if len(asked) != 1 || !slices.Equal(asked[0], []string{prA, prB}) {
		t.Errorf("the selected session is asked about at once: %v", asked)
	}
}

func TestSelectingASessionRefreshesItsOpenPRs(t *testing.T) {
	var asked [][]string
	now := time.Now().UTC().Format(time.RFC3339)
	m := initialModel(buildItems([]transcript.Conversation{
		{SessionID: "a", LastTimestamp: now, PRs: []string{prA, prB}},
		{SessionID: "b", LastTimestamp: now, PRs: []string{prC}},
	}), "", nil)
	m.prs[prA] = github.PRInfo{State: "OPEN"}
	m.prs[prB] = github.PRInfo{State: "MERGED"}
	m.prs[prC] = github.PRInfo{State: "OPEN"}
	m.fetchPRs = func(urls []string) (map[string]github.PRInfo, error) { asked = append(asked, urls); return nil, nil }
	m.prNext = time.Now().Add(time.Hour) // no round in the way
	run := func(id string) {
		t.Helper()
		asked = nil
		m.cursor = slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == id })
		cmd := m.prCmd()
		if cmd == nil {
			return
		}
		switch msg := cmd().(type) {
		case tea.BatchMsg:
			for _, c := range msg {
				if c != nil {
					m.applyPRs(c().(prDoneMsg))
				}
			}
		case prDoneMsg:
			m.applyPRs(msg)
		}
	}
	run("a")
	if len(asked) != 1 || !slices.Equal(asked[0], []string{prA}) {
		t.Fatalf("landing refreshes its open PRs, not merged ones: %v", asked)
	}
	run("a")
	if len(asked) != 0 {
		t.Errorf("staying on it asks once: %v", asked)
	}
	run("b")
	if len(asked) != 1 || !slices.Equal(asked[0], []string{prC}) {
		t.Errorf("landing on another refreshes that one: %v", asked)
	}
	run("a")
	if len(asked) != 1 || !slices.Equal(asked[0], []string{prA}) {
		t.Errorf("coming back refreshes again: %v", asked)
	}
}

func TestPRColoursMatchGitHub(t *testing.T) {
	u := func(n int) string { return fmt.Sprint("https://github.com/o/r/pull/", n) }
	conv := transcript.Conversation{SessionID: "s", PRs: []string{u(1), u(2), u(3), u(4), u(5)}}
	m := initialModel(buildItems([]transcript.Conversation{conv}), "", nil)
	m.prs = map[string]github.PRInfo{
		u(1): {State: "OPEN", MergeState: "CLEAN"},
		u(2): {State: "OPEN", Checks: "PENDING", MergeState: "BLOCKED"},
		u(3): {State: "OPEN", Draft: true},
		u(4): {State: "MERGED"},
		u(5): {State: "CLOSED"},
	}
	lines := m.prLines(conv, 200, github.MaxPRLines, true)
	for i, want := range []string{"\033[32m✓", "\033[" + amber + "m◷", "\033[90m◇"} {
		if !strings.Contains(lines[i], want) {
			t.Errorf("line %d should start %q: %q", i, want, lines[i])
		}
	}
	if last := lines[len(lines)-1]; !strings.Contains(last, "\033["+prPurple+"m1 merged") || !strings.Contains(last, "\033[31m1 closed") {
		t.Errorf("merged should be purple and closed red: %q", last)
	}
}

// A draft is counted apart from PRs waiting on checks or a review, grey, and
// every count in the column carries a glyph.
func TestPRCellDraftApartFromWaiting(t *testing.T) {
	u := func(n int) string { return fmt.Sprint("https://github.com/o/r/pull/", n) }
	conv := transcript.Conversation{SessionID: "s", PRs: []string{u(1), u(2), u(3), u(4), u(5), u(6)}}
	m := initialModel(buildItems([]transcript.Conversation{conv}), "", nil)
	m.prs = map[string]github.PRInfo{
		u(1): {State: "OPEN", MergeState: "CLEAN"},
		u(2): {State: "OPEN", Checks: "FAILURE", MergeState: "BLOCKED"},
		u(3): {State: "OPEN", Checks: "PENDING", MergeState: "BLOCKED"},
		u(4): {State: "OPEN", Draft: true},
		u(5): {State: "OPEN", Draft: true, Checks: "PENDING"},
		u(6): {State: "MERGED", Draft: true}, // a merged PR is merged, whatever it once was
	}
	if got := strings.TrimSpace(m.prCell(conv, false)); got != "✓1 ✗1 ◷1 ◇2 +1" {
		t.Errorf("ready, needs you, waiting, draft, merged: %q", got)
	}
	coloured := m.prCell(conv, true)
	for _, want := range []string{"\033[" + amber + "m◷1", "\033[90m◇2", "\033[" + prPurple + "m+1"} {
		if !strings.Contains(coloured, want) {
			t.Errorf("want %q in %q", want, coloured)
		}
	}
	if strings.Contains(coloured, "●") {
		t.Errorf("no circle among the PR counts, which would read as a state: %q", coloured)
	}
	for _, word := range strings.Fields(strip2(coloured)) {
		if word[0] >= '0' && word[0] <= '9' {
			t.Errorf("a bare number with no glyph: %q in %q", word, strip2(coloured))
		}
	}
	// The preview's line and the ^O popup use the same mark as the column.
	if l := m.prLine(u(4)); !strings.Contains(l, "\033[90m◇") || !strings.Contains(strip2(l), "draft") {
		t.Errorf("a draft's line is a grey ◇: %q", l)
	}
	if l := m.prLinkText(u(3)); !strings.Contains(l, "\033["+amber+"m◷") {
		t.Errorf("a waiting PR's link is an amber ◷: %q", l)
	}
	// Not looked up yet: waiting's mark in grey, never counted.
	m.prs[u(7)] = github.PRInfo{Draft: true}
	if l := m.prLine(u(7)); !strings.Contains(l, "\033[90m◷") {
		t.Errorf("unknown is a grey ◷, even if an old answer said draft: %q", l)
	}
}

// The ? help explains every glyph the list puts before a count.
func TestHelpLegendNamesEveryCountGlyph(t *testing.T) {
	m := initialModel([]listItem{{conv: transcript.Conversation{SessionID: "s"}}}, "", nil)
	m.width, m.height = 120, 100 // tall enough that the popup doesn't scroll
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("?")})
	v := strip2(m.View())
	for _, want := range []string{"⌕ search hits",
		"✓ ready", "✗ needs you", "◷ waiting", "◇ draft", "+ merged"} {
		if !strings.Contains(v, want) {
			t.Errorf("legend missing %q:\n%s", want, v)
		}
	}
}

// childPRModel is a parent ("boss") with two children and a grandchild in
// the launch records, and a session outside its tree, each with PRs.
func childPRModel(t *testing.T) model {
	t.Helper()
	at := func(h int) string { return time.Now().UTC().Add(-time.Duration(h) * time.Hour).Format(time.RFC3339) }
	pr := func(n int) string { return fmt.Sprintf("https://github.com/o/r/pull/%d", n) }
	m := initialModel(buildItems([]transcript.Conversation{
		{SessionID: "o", Title: "boss", IsCustomTitle: true, LastTimestamp: at(0), PRs: []string{prA}},
		{SessionID: "ka", Title: "kid-a", IsCustomTitle: true, LastTimestamp: at(1), PRs: []string{prA, prB}},
		{SessionID: "ka-old", Title: "kid-a", IsCustomTitle: true, LastTimestamp: at(9), PRs: []string{pr(7)}}, // before a /clear
		{SessionID: "kb", Title: "kid-b", IsCustomTitle: true, LastTimestamp: at(3), PRs: []string{prC}},
		{SessionID: "gk", Title: "grandkid", IsCustomTitle: true, LastTimestamp: at(2), PRs: []string{prD, prB}},
		{SessionID: "x", Title: "elsewhere", IsCustomTitle: true, LastTimestamp: at(0), PRs: []string{pr(9)}},
	}), "", nil)
	m.width, m.height = 140, 40
	m.launchRecs = sessions.ParentsFile{Parents: map[string]sessions.ParentRec{
		"kid-a":    {Child: "kid-a", Parent: "boss"},
		"kid-b":    {Child: "kid-b", Parent: "boss"},
		"grandkid": {Child: "grandkid", Parent: "kid-b"},
	}}
	m.launchLoaded, m.launchResN = true, -1
	m.sortList()
	m.cursor = slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == "o" })
	return m
}

func TestChildPRsRollUp(t *testing.T) {
	m := childPRModel(t)
	boss := m.filtered[m.cursor].conv
	var got []string
	for _, g := range m.childPRs(boss) {
		got = append(got, g.name+":"+strings.Join(g.urls, ","))
	}
	want := []string{
		"kid-a:" + prB + ",https://github.com/o/r/pull/7", // the newest child first, its /clear'd session with it; prA is the parent's own
		"grandkid:" + prD, // a grandchild counts; prB is already under kid-a
		"kid-b:" + prC,
	}
	if !slices.Equal(got, want) {
		t.Errorf("children's PRs by child, newest first, each once, none of the parent's:\n got %q\nwant %q", got, want)
	}

	m.prs = map[string]github.PRInfo{
		prA: {State: "OPEN", MergeState: "CLEAN"},
		prB: {State: "OPEN", MergeState: "CLEAN", Title: "kid work"},
		prC: {State: "OPEN", MergeState: "BLOCKED", Checks: "FAILURE"},
		prD: {State: "MERGED"},
	}
	m.prsGen++ // as applyPRs does
	lines := strip2(strings.Join(m.prLines(boss, 140, github.MaxPRLines, true), "\n"))
	if !strings.Contains(lines, "children: ✓1 ✗1 +1 1 not looked up yet · ^O open") {
		t.Errorf("one dim line counts the children's PRs by group:\n%s", lines)
	}
	if strings.Contains(lines, "kid work") || strings.Contains(lines, "r#2") {
		t.Errorf("the header lists only the session's own PRs:\n%s", lines)
	}
	if cell := strings.TrimSpace(m.prCell(boss, false)); cell != "✓1" {
		t.Errorf("the row's PR cell stays the session's own: %q", cell)
	}
	if hidden := m.prLines(boss, 140, github.MaxPRLines, false); slices.ContainsFunc(hidden, func(l string) bool { return strings.Contains(l, "children") }) {
		t.Errorf("the hidden-details header has no children's line: %q", hidden)
	}

	links := m.prLinks(boss)
	if len(links) != 4 || links[0].url != prA || links[0].from != "" || links[1].url != prB || links[1].from != "kid-a" {
		t.Fatalf("^O lists the own PRs, then the children's under their names: %+v", links)
	}
	if slices.ContainsFunc(links, func(l linkItem) bool { return l.url == prD }) {
		t.Errorf("a child's merged PR isn't in the parent's ^O: %+v", links)
	}
	if links[1].group != "kid-a" || links[1].groupN != 2 || links[0].group != "" {
		t.Errorf("a child's PRs are under its name, the session's own under none: %+v", links)
	}

	kid := m.items[slices.IndexFunc(m.items, func(it listItem) bool { return it.conv.SessionID == "gk" })].conv
	if lines := m.prLines(kid, 140, github.MaxPRLines, true); slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, "children") }) {
		t.Errorf("a session with no children has no children's line: %q", lines)
	}
	elsewhere := m.items[slices.IndexFunc(m.items, func(it listItem) bool { return it.conv.SessionID == "x" })].conv
	if g := m.childPRs(elsewhere); len(g) != 0 {
		t.Errorf("a session outside the tree has no children: %v", g)
	}
}

func TestChildPRsLookedUpWithTheParent(t *testing.T) {
	m := childPRModel(t)
	var asked [][]string
	m.fetchPRs = func(urls []string) (map[string]github.PRInfo, error) { asked = append(asked, urls); return nil, nil }
	m.prNext = time.Now().Add(time.Hour) // no round yet
	if cmd := m.prCmd(); cmd != nil {
		cmd()
	}
	want := []string{prA, prB, "https://github.com/o/r/pull/7", prD, prC}
	if len(asked) != 1 || !slices.Equal(asked[0], want) {
		t.Fatalf("selecting the parent asks about its own PRs and its children's not looked up, in one request: %v", asked)
	}
	m.prSelBusy, m.prNext, asked = false, time.Time{}, nil
	m.prs = map[string]github.PRInfo{prA: {State: "OPEN"}}
	for i := range m.items {
		if m.items[i].conv.SessionID != "o" {
			m.items[i].conv.LastTimestamp = "2020-01-01T00:00:00Z" // past prScope: only the parent is in the round of its own
		}
	}
	if cmd := m.prCmd(); cmd != nil {
		if b, ok := cmd().(tea.BatchMsg); ok {
			for _, c := range b {
				if c != nil {
					c()
				}
			}
		}
	}
	var round []string
	for _, b := range asked {
		round = append(round, b...)
	}
	if slices.Contains(round, "https://github.com/o/r/pull/9") {
		t.Errorf("a session outside the tree, past prScope, stays out of the round: %v", round)
	}
	for _, u := range []string{prA, prB, prC, prD} {
		if !slices.Contains(round, u) {
			t.Errorf("the minute's round keeps the selected session's children's PRs fresh too: %s not in %v", u, round)
		}
	}
}

// A PR's last known status from an earlier run, or from a stale watcher
// while GitHub rate-limits the lookups, shows with when it was known; a
// merged or closed one needs no date.
func TestLastKnownPRStatusSaysAsOf(t *testing.T) {
	m := model{fetchPRs: func([]string) (map[string]github.PRInfo, error) { return nil, nil }}
	at := time.Now().Add(-time.Hour)
	p := github.PRInfo{State: "OPEN", MergeState: "CLEAN", AsOf: at}
	if got, want := m.prWhy(p), "ready to merge · as of "+at.Local().Format("15:04"); got != want && at.YearDay() == time.Now().YearDay() {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := m.prWhy(github.PRInfo{State: "MERGED", AsOf: at}); got != "merged" {
		t.Errorf("a final PR has no date: %q", got)
	}
	if got := m.prWhy(github.PRInfo{State: "OPEN", MergeState: "CLEAN"}); got != "ready to merge" {
		t.Errorf("a fresh answer has no date: %q", got)
	}
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.Local)
	for at, want := range map[time.Time]string{
		now.Add(-time.Hour):           "11:00",
		now.Add(-48 * time.Hour):      "Wed 12:00",
		now.Add(-10 * 24 * time.Hour): "1 Dec",
	} {
		if got := asOfText(at, now); got != want {
			t.Errorf("asOfText(%v) = %q, want %q", at, got, want)
		}
	}
}

func TestPRsRateLimitedSayUntilWhen(t *testing.T) {
	limited := true
	until := time.Now().Add(20 * time.Minute)
	var asked [][]string
	m := initialModel(buildItems([]transcript.Conversation{
		{SessionID: "s", LastTimestamp: time.Now().UTC().Format(time.RFC3339), PRs: []string{prA, prB}},
	}), "", nil)
	m.prs[prA] = github.PRInfo{State: "OPEN", MergeState: "CLEAN", Title: "known"}
	m.fetchPRs = func(urls []string) (map[string]github.PRInfo, error) {
		asked = append(asked, urls)
		if limited {
			return nil, &github.RateLimitedError{Resource: "graphql", Until: until}
		}
		return map[string]github.PRInfo{prA: {State: "OPEN", MergeState: "CLEAN", Title: "known"}, prB: {State: "MERGED", Title: "new"}}, nil
	}
	run := func() {
		var collect func(tea.Msg)
		collect = func(msg tea.Msg) {
			switch msg := msg.(type) {
			case tea.BatchMsg:
				for _, c := range msg {
					if c != nil {
						collect(c())
					}
				}
			case prDoneMsg:
				m.applyPRs(msg)
			}
		}
		if cmd := m.prCmd(); cmd != nil {
			collect(cmd())
		}
	}
	run()
	conv := m.filtered[0].conv
	text := strip2(strings.Join(m.prLines(conv, 120, github.MaxPRLines, true), "\n"))
	if !strings.Contains(text, "r#1 known · ready to merge") {
		t.Errorf("a PR looked up before keeps its last status:\n%s", text)
	}
	if want := "r#2  · limited until " + until.Local().Format("15:04"); !strings.Contains(text, want) {
		t.Errorf("one never looked up says until when, want %q:\n%s", want, text)
	}
	if strings.Contains(text, "checking…") || strings.Contains(text, "couldn't ask GitHub") {
		t.Errorf("no checking… and no failure line while backed off:\n%s", text)
	}
	if got := strip2(m.prLinkText(prB)); !strings.Contains(got, "rate-limited until") {
		t.Errorf("^O says it too: %q", got)
	}
	// Once the backoff ends, the next round asks again and the answer lands.
	limited, asked = false, nil
	m.prLimit = time.Now().Add(-time.Second)
	m.prNext = time.Time{}
	run()
	if len(asked) == 0 || !slices.Contains(asked[len(asked)-1], prB) {
		t.Fatalf("asked again after the backoff: %v", asked)
	}
	text = strip2(strings.Join(m.prLines(conv, 120, github.MaxPRLines, true), "\n"))
	if strings.Contains(text, "limited until") || !m.prLimit.IsZero() {
		t.Errorf("an answer clears the backoff note:\n%s", text)
	}
}

// ^O's PRs tab counts what the summary line does, open PRs, the session's
// own and its children's, and lists them first; under a "done" heading come
// the session's own merged and closed, never its children's, which in a big
// tree run to hundreds.
func TestPRTabCountsOpen(t *testing.T) {
	m := childPRModel(t)
	boss := m.filtered[m.cursor].conv
	m.prs = map[string]github.PRInfo{
		prA:                             {State: "MERGED", Title: "old work"},                      // boss's own, merged
		prB:                             {State: "OPEN", MergeState: "CLEAN", Title: "kid work"},   // kid-a's, ready
		prC:                             {State: "OPEN", MergeState: "BLOCKED", Checks: "FAILURE"}, // kid-b's, failing
		prD:                             {State: "MERGED", Title: "grandkid's merged"},             // grandkid's, merged
		"https://github.com/o/r/pull/7": {State: "CLOSED", Title: "gone"},                          // kid-a's before a /clear, closed
	}
	m.prsGen++
	links := m.prLinks(boss)
	var got []string
	for _, l := range links {
		got = append(got, github.PRName(l.url)+"/"+l.section)
	}
	if want := []string{"r#2/", "r#3/", "r#1/done"}; !slices.Equal(got, want) {
		t.Errorf("open first, then the session's own done PRs: got %q, want %q", got, want)
	}
	m = openPop(m)
	v := strip2(m.View())
	if !strings.Contains(v, "PRs 2 ") || len(m.screenRows()) != 3 || m.screenRows()[2].section != "done" {
		t.Fatalf("open count excludes done PRs: %s", v)
	}
	if strings.Contains(v, "grandkid's merged") || strings.Contains(v, "r#7") {
		t.Errorf("the children's merged and closed aren't listed:\n%s", v)
	}
	if line := m.childPRLine(boss); !strings.Contains(strip2(line), "^O open") {
		t.Errorf("the children's line points at ^O while they have open PRs: %q", strip2(line))
	}
	m.prs[prB], m.prs[prC] = github.PRInfo{State: "MERGED"}, github.PRInfo{State: "CLOSED"}
	m.prsGen++
	if line := strip2(m.childPRLine(boss)); strings.Contains(line, "^O") {
		t.Errorf("with none open, ^O has none of theirs to show: %q", line)
	}
}

func TestPRsOrderedReviewRequiredBeforeDraft(t *testing.T) {
	m := model{prs: map[string]github.PRInfo{
		prA: {State: "OPEN", Draft: true, Title: "draft"},
		prB: {State: "OPEN", MergeState: "BLOCKED", Checks: "PENDING", Title: "checks"},
		prC: {State: "OPEN", MergeState: "BLOCKED", Review: "REVIEW_REQUIRED", Title: "review"},
		prD: {State: "OPEN", Draft: true, Title: "second draft"},
	}, width: 100}
	// Touched draft first, as in a session that opened a draft, then the PR
	// waiting for a review.
	conv := transcript.Conversation{PRs: []string{prA, prB, prC, prD}}
	if got := m.sessionPRs(conv); !slices.Equal(got, []string{prC, prB, prA, prD}) {
		t.Errorf("review required, checks running, then drafts in the order touched: %v", got)
	}
	links := m.prLinks(conv)
	var got []string
	for _, l := range links {
		got = append(got, l.url)
	}
	if !slices.Equal(got, []string{prC, prB, prA, prD}) {
		t.Errorf("^O lists them in the same order: %v", got)
	}
	kids := m.sortChildPRs([]childPRGroup{{name: "kid", urls: []string{prA, prB, prC, prD}}}, nil)
	if !slices.Equal(kids[0].urls, []string{prC, prB, prA, prD}) {
		t.Errorf("a child's PRs sort the same way: %v", kids[0].urls)
	}
}

// A merge the watcher hasn't caught up with shows within a round: each new
// round asks again about the selected session's open PRs through the
// landing lookup (fetchPRsFresh, which goes to GitHub for what the watcher
// read long ago), and the watcher's older record from the same round never
// puts it back to open, whichever answer lands first.
func TestSelectedSessionShowsAMergeWithinARound(t *testing.T) {
	now := time.Now()
	stale := github.PRInfo{State: "OPEN", Review: "REVIEW_REQUIRED", Read: now.Add(-3 * time.Minute)}
	merged := github.PRInfo{State: "MERGED", Read: now}
	for _, freshFirst := range []bool{true, false} {
		m := initialModel(buildItems([]transcript.Conversation{
			{SessionID: "a", LastTimestamp: now.UTC().Format(time.RFC3339), PRs: []string{prA}},
		}), "", nil)
		m.prs[prA] = stale
		var round, fresh int
		m.fetchPRs = func(urls []string) (map[string]github.PRInfo, error) {
			round++
			return map[string]github.PRInfo{prA: stale}, nil
		}
		m.fetchPRsFresh = func(urls []string) (map[string]github.PRInfo, error) {
			fresh++
			return map[string]github.PRInfo{prA: merged}, nil
		}
		m.prSelected = "a"               // landed already: only the new round asks
		m.prNext = now.Add(-time.Second) // a round is due
		var msgs []prDoneMsg
		var collect func(tea.Msg)
		collect = func(msg tea.Msg) {
			switch msg := msg.(type) {
			case tea.BatchMsg:
				for _, c := range msg {
					if c != nil {
						collect(c())
					}
				}
			case prDoneMsg:
				msgs = append(msgs, msg)
			}
		}
		if cmd := m.prCmd(); cmd != nil {
			collect(cmd())
		}
		if round != 0 || fresh != 1 || len(msgs) != 1 {
			t.Fatalf("the round and the selected session's own lookup: round %d, fresh %d, %d answers", round, fresh, len(msgs))
		}
		// An earlier round may still be in flight when selection changes.
		msgs = append(msgs, prDoneMsg{round: true, infos: map[string]github.PRInfo{prA: stale}})
		m.prRound++
		slices.SortFunc(msgs, func(x, y prDoneMsg) int {
			if x.round == freshFirst {
				return 1
			}
			return -1
		})
		for _, msg := range msgs {
			m.applyPRs(msg)
		}
		if m.prs[prA].State != "MERGED" {
			t.Errorf("fresh first %v: shown %s, want MERGED", freshFirst, m.prs[prA].State)
		}
	}
}

func TestStatusAuditAnswers(t *testing.T) {
	now := time.Now()
	m := model{prActedAt: map[string]time.Time{prA: now}, prLimit: now.Add(time.Hour)}
	if !m.staleAfterAct(prA, github.PRInfo{Read: now.Add(-time.Minute)}) {
		t.Error("older direct answer accepted")
	}
	m.applyPRs(prDoneMsg{})
	if m.prLimit.IsZero() {
		t.Error("cache cleared limit")
	}
}
