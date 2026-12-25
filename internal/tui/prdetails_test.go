package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/github"
)

// stubPROwners has the claims read for a PR's details answer row; the
// count is how many times they were read.
func stubPROwners(t *testing.T, row github.ClaimRow) *int {
	t.Helper()
	old := prOwnersOf
	n := new(int)
	prOwnersOf = func(string) (github.ClaimRow, error) {
		*n++
		return row, nil
	}
	t.Cleanup(func() { prOwnersOf = old })
	return n
}

// noGitHub fails the test if the PR lookups or the repo settings are asked
// for.
func noGitHub(t *testing.T, m *model) {
	t.Helper()
	m.fetchPRs = func([]string) (map[string]github.PRInfo, error) {
		t.Error("a PR's details asked GitHub")
		return nil, nil
	}
	old := prMergesLookup
	prMergesLookup = func(string) (github.RepoMerges, error) {
		t.Error("a PR's details asked for the repo's settings")
		return github.RepoMerges{}, nil
	}
	t.Cleanup(func() { prMergesLookup = old })
}

// detailedPR is a made-up open PR the watcher holds, with something in
// every field the details show.
func detailedPR() github.PRInfo {
	created := time.Date(2025, 3, 4, 10, 30, 0, 0, time.UTC).Format(time.RFC3339)
	threads := 2
	return github.PRInfo{
		Number: 7, Title: "a made-up change with a title long enough to be cut on its one-line row, so only the details show all of it",
		State: "OPEN", Unresolved: 2, Unanswered: 1,
		BlockedBy: []string{"https://github.com/o/r/pull/5", "https://github.com/o/r/pull/6"}, ClosedAfter: []string{"https://github.com/o/r/pull/6"},
		HeadRef: "feat/made-up", BaseRef: "main", AutoMerge: true, AutoMergeMethod: "squash", CreatedAt: created, UpdatedAt: created,
		Watched: &github.WatchedPR{
			URL: hubPR, Repo: "o/r", Number: 7, State: "open", Checks: "failing", Failing: []string{"lint", "unit tests"},
			Optional: []string{"preview deploy"}, Review: "changes_requested", ReviewBy: []string{"rev-one"}, Threads: &threads,
			Unanswered: map[string]int64{"t1": 1}, OpenedBy: &github.PRActor{Name: "builder", Session: "u"}, Origin: github.OriginLocal,
			HeadRef: "feat/made-up", Base: "main", AutoMerge: true, AutoMergeMethod: "squash", CreatedAt: created, UpdatedAt: created,
		},
	}
}

// Enter on a PR row in ^O expands it with every field ccs knows, read from
// its record and the claims, never GitHub; Enter again collapses it.
func TestPRDetailsShowEachField(t *testing.T) {
	reads := stubPROwners(t, github.ClaimRow{Owners: []string{"a topic"}, Detail: []github.PROwner{{Name: "a topic", Session: "u"}}})
	m := hubModel(t)
	noGitHub(t, &m)
	m.prs[hubPR] = detailedPR()
	m = openPop(m)
	if m.linksTab != tabPRs || m.prRow() != hubPR {
		t.Fatalf("opens on the PR: %q %q", m.linksTab, m.prRow())
	}
	if v := strip2(m.View()); !strings.Contains(v, "enter details") {
		t.Errorf("the hint row says what Enter does:\n%s", v)
	}
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.prOpen != hubPR || cmd == nil {
		t.Fatalf("Enter expands it and reads its claims: %q", m.prOpen)
	}
	if v := strip2(m.View()); !strings.Contains(v, "owned by checking…") {
		t.Errorf("the owners say they're being read:\n%s", v)
	}
	msg := cmd()
	if _, ok := msg.(prOwnersMsg); !ok {
		t.Fatalf("Enter's only command is the claims read: %T", msg)
	}
	res, _ := m.Update(msg)
	m = res.(model)
	if !strings.Contains(strip2(m.View()), "enter hide details") {
		t.Errorf("the hint row says Enter hides them:\n%s", strip2(m.View()))
	}
	lines, _ := m.expandPR(m.linksShown()[m.linksCursor], m.linksView().prCols, m.linksView().width-1)
	v := strings.Join(strings.Fields(strip2(strings.Join(lines, "\n"))), " ")
	for _, s := range []string{
		"title a made-up change with a title long enough to be cut on its one-line row, so only the details show all of it",
		"pr o/r#7",
		"status checks failing: lint, unit tests",
		"failing lint, unit tests",
		"optional failing preview deploy",
		"threads 2 unresolved, 1 unanswered",
		"review changes requested by rev-one",
		"blocked by r#5",
		"waits on closed r#6",
		"auto-merge on (squash)",
		"branch feat/made-up → main",
		"opened by builder (a session here)",
		"owned by a topic",
		"created " + rfcWhen(detailedPR().CreatedAt),
		"updated ",
		"link https://github.com/o/r/pull/7",
	} {
		if !strings.Contains(v, s) {
			t.Errorf("%q missing:\n%s", s, v)
		}
	}
	if *reads != 1 {
		t.Errorf("the claims read once: %d", *reads)
	}
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.prOpen != "" || cmd != nil || strings.Contains(strip2(m.View()), "owned by") {
		t.Error("Enter again collapses it, reading nothing")
	}
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil || *reads != 1 {
		t.Error("the claims aren't read again while the popup is open")
	}
}

// A PR that merged: how it merged, its lines all grey, no owner or
// auto-merge; a PR GitHub answered for (no watcher) shows the review as
// GitHub gives it.
func TestPRDetailsMergedAndUnwatched(t *testing.T) {
	stubPROwners(t, github.ClaimRow{})
	m := hubModel(t)
	noGitHub(t, &m)
	m.prs[hubPR] = github.PRInfo{State: "MERGED", Title: "made-up change", Watched: &github.WatchedPR{State: "merged", Merge: github.MergeLocal, MergedBy: &github.PRActor{Name: "builder"}}}
	m = openPop(m)
	if rows := m.linksShown(); len(rows) != 1 || !rows[0].disclosure {
		t.Fatalf("finished only: %v", rows)
	}
	m = pressKey(m, tea.KeyEnter)
	m = pressKey(m, tea.KeyDown)
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	res, _ := m.Update(cmd())
	m = res.(model)
	lines, _ := m.expandPR(m.linksShown()[m.linksCursor], m.linksView().prCols, 80)
	v := strip2(strings.Join(lines, "\n"))
	if !strings.Contains(v, "merged by builder (gh pr merge)") || strings.Contains(v, "owned by") || strings.Contains(v, "auto-merge") {
		t.Errorf("how it merged, and nothing only an open PR has:\n%s", v)
	}
	for _, l := range lines[1:] {
		if !strings.HasPrefix(strings.TrimLeft(l, " "), detailDim) {
			t.Errorf("a merged PR's details are grey: %q", l)
		}
	}

	m.prs[hubPR] = github.PRInfo{State: "OPEN", MergeState: "BLOCKED", Review: "REVIEW_REQUIRED", Title: "made-up change"}
	lines, _ = m.expandPR(m.linksShown()[m.linksCursor], m.linksView().prCols, 80)
	v = strip2(strings.Join(lines, "\n"))
	if !strings.Contains(v, "review required") || !strings.Contains(v, "auto-merge off") || !strings.Contains(v, "owned by nobody") {
		t.Errorf("GitHub's answer, with no watcher:\n%s", v)
	}
}

// The PR actions and the moved keys work on an expanded row: ^X M merges
// it, ^X O opens it, ^X S selects the session its claim names.
func TestPRDetailsKeepTheActions(t *testing.T) {
	stubPROwners(t, github.ClaimRow{Owners: []string{"a topic"}, Detail: []github.PROwner{{Name: "a topic", Session: "u"}}})
	ran := stubPRAct(t, "MERGED", nil)
	var opened []string
	oldOpen := openURL
	openURL = func(u string) error { opened = append(opened, u); return nil }
	t.Cleanup(func() { openURL = oldOpen })
	m := openPop(hubModel(t))
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	res, _ := m.Update(cmd())
	m = res.(model)

	m, cmd = chord(m, "o")
	if cmd == nil || !m.linksOpen || m.prOpen != hubPR {
		t.Fatal("^X O opens it, the popup and its details kept")
	}
	cmd()
	if len(opened) != 1 || opened[0] != hubPR {
		t.Errorf("opened %v", opened)
	}

	m, cmd = chord(m, "m")
	if cmd == nil || m.prAsk != nil {
		t.Fatalf("^X M merges the expanded, ready PR at once: %+v", m.prAsk)
	}
	m = runCmd(t, m, cmd)
	if len(*ran) != 1 || (*ran)[0] != github.ActMerge {
		t.Errorf("merged: %v", *ran)
	}

	m, _ = chord(m, "s")
	if m.linksOpen {
		t.Fatal("^X S closes the popup")
	}
	if id := m.filtered[m.cursor].conv.SessionID; id != "u" {
		t.Errorf("the claiming session selected: %q", id)
	}
	if m.prOpen != "" {
		t.Error("closing the popup forgets the expanded row")
	}
}
