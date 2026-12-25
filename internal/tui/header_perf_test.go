package tui

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// manySessionsModel is a long history: n sessions, each with two PRs, the
// newest live of them running and busy, and only the oldest session's PRs
// still open.
func manySessionsModel(tb testing.TB, n, live int) model {
	tb.Helper()
	m := bigTreeModel(tb, 0, 0, n-1)
	m.live, m.chatStatus = map[string]bool{}, map[string]sessions.SessionStat{}
	for i := range live {
		id := fmt.Sprintf("x%d", i)
		m.live[id] = true
		m.chatStatus[id] = sessions.SessionStat{Status: "busy", Since: time.Now()}
	}
	old := fmt.Sprintf("x%d", n-2)
	for _, it := range m.items {
		if it.conv.SessionID == old {
			continue
		}
		for _, u := range it.conv.PRs {
			p := m.prs[u]
			p.State = "MERGED"
			m.prs[u] = p
		}
	}
	m.prsGen++
	m.prNext = time.Now().Add(time.Hour)
	m.prSelected = "boss"
	return m
}

// BenchmarkManySessionsHeader is the header's hint and counts alone.
func BenchmarkManySessionsHeader(b *testing.B) {
	m := manySessionsModel(b, 2000, 20)
	m.noteHeader()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		m.noteHeader()
	}
}

// BenchmarkManySessionsUpdate is a whole Update that changed something.
func BenchmarkManySessionsUpdate(b *testing.B) {
	m := manySessionsModel(b, 2000, 20)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		nm, _ := m.Update(noopMsg{})
		m = nm.(model)
	}
}

// BenchmarkManySessionsView is the frame drawn after it.
func BenchmarkManySessionsView(b *testing.B) {
	m := manySessionsModel(b, 2000, 20)
	nm, _ := m.Update(noopMsg{})
	m = nm.(model)
	m.View()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		m.View()
	}
}

// headerAsTab checks the header against what it stands for: the word against
// the tier Tab's own walk of every session finds, the count against every
// listed session asked one by one.
func headerAsTab(t *testing.T, m *model, when string) {
	t.Helper()
	m.noteHeader()
	want := ""
	switch _, tier, ok := m.nextWaiting(); {
	case ok && tier >= attentionReady:
		want = "PRs"
	case ok:
		want = "needs you"
	}
	waiting := 0
	for _, it := range m.items {
		if m.waitSignal(it.conv) == waitPrompt || m.launchStuck(it.conv) {
			waiting++
		}
	}
	if m.hdr.hint != want || m.hdr.waiting != waiting {
		t.Errorf("%s: the header says %q and %d waiting, Tab and the list say %q and %d", when, m.hdr.hint, m.hdr.waiting, want, waiting)
	}
}

// The header's word and count follow every change of PRs, claims, statuses,
// rows and marks, on one model, so whatever it keeps between them is tried.
func TestHeaderHintFollowsChanges(t *testing.T) {
	claimEnv(t)
	m := manySessionsModel(t, 60, 5)
	m.marks = &sessionMarks{Since: time.Now().Add(time.Hour)} // everything read
	check := func(when, hint string, waiting int) {
		t.Helper()
		headerAsTab(t, &m, when)
		if m.hdr.hint != hint || m.hdr.waiting != waiting {
			t.Errorf("%s: header %q, %d waiting; want %q, %d", when, m.hdr.hint, m.hdr.waiting, hint, waiting)
		}
	}
	prs := func(id string) []string {
		i, ok := m.itemAt(id)
		if !ok {
			t.Fatalf("%s not listed", id)
		}
		return m.items[i].conv.PRs
	}
	answer := func(p github.PRInfo, urls ...string) {
		infos := map[string]github.PRInfo{}
		for _, u := range urls {
			infos[u] = p
		}
		m.applyPRs(prDoneMsg{infos: infos})
	}
	status := func(id, s string) {
		m.setStat(id, sessions.SessionStat{Status: s, Since: time.Now()})
	}
	merged, open := github.PRInfo{State: "MERGED"}, github.PRInfo{State: "OPEN", MergeState: "CLEAN"}

	check("one old session's PRs open", "PRs", 0)
	answer(merged, prs("x58")[0])
	check("one of its two merged", "PRs", 0)
	answer(merged, prs("x58")[1])
	check("both merged: none open anywhere", "", 0)
	check("asked again", "", 0)
	answer(open, prs("x30")[0])
	check("another session's PR open", "PRs", 0)
	answer(open, prs("x40")[0])
	answer(github.PRInfo{State: "CLOSED"}, prs("x30")[0])
	check("the first closed, another open", "PRs", 0)
	answer(github.PRInfo{State: "GONE"}, prs("x40")[0])
	check("that one not found", "", 0)

	// A live tick brings a session a new PR.
	const added = "https://github.com/o/r/pull/9001"
	answer(open, added)
	check("a PR no session has", "", 0)
	i, _ := m.itemAt("x20")
	c := m.items[i].conv
	c.PRs = append(slices.Clone(c.PRs), added)
	c.ReadAt = time.Now()
	m.applyLive([]transcript.Conversation{c})
	check("a session gained it", "PRs", 0)
	m.applyRefresh(refreshMsg{items: slices.DeleteFunc(slices.Clone(m.items), func(it listItem) bool { return it.conv.SessionID == "x20" })})
	check("that session left the list", "", 0)

	// A claim, which nothing but the header may have looked for.
	const claimed = "https://github.com/o/r/pull/9002"
	answer(open, claimed)
	check("an unclaimed PR", "", 0)
	claim := func(on bool) {
		github.WithClaims(func(f *github.ClaimsFile) bool {
			delete(f.Claims, claimed)
			if on {
				f.Claims[claimed] = []github.PRClaim{{Session: "x33", Name: "other-33"}}
			}
			return true
		})
		github.ResetClaimedPRs() // its few seconds between looks have passed
	}
	claim(true)
	check("claimed for a session", "PRs", 0)
	claim(false)
	check("the claim released", "", 0)

	// Statuses.
	status("x2", "waiting")
	check("a session on a menu", "needs you", 1)
	status("x3", "waiting")
	check("two on menus", "needs you", 2)
	status("x2", "busy")
	status("x3", "busy")
	check("both answered", "", 0)
	m.heldPrompt = map[string]mcp.HeldPrompt{"x4": {ID: "p"}}
	check("a held question", "needs you", 0)
	m.heldPrompt = nil
	m.marks.Since = time.Now().Add(-1000 * time.Hour)
	check("unread, but busy", "", 0)
	status("x1", "idle")
	check("one finished, unread", "needs you", 0)
	m.viewing = "x1"
	check("being read", "", 0)
	m.viewing = ""
	m.live["x1"] = false
	check("it stopped", "", 0)
	m.live["not-listed"] = true
	status("not-listed", "waiting")
	check("one running that isn't listed", "", 0)

	// Starting in its tab, past the grace.
	long := time.Now().Add(-2 * launchNeedsYouAfter)
	m.applyLaunching([]sessions.StartingTab{{Name: "new-worker", Since: long}})
	check("a launch stuck at a question", "needs you", 1)
	m.applyLaunching(nil)
	check("it registered", "", 0)
	m.starting = map[string]sessions.ResumeStart{"x50": {Since: long}}
	check("a resume stuck at a question", "needs you", 1)
	m.starting = nil
	check("it came up", "", 0)
}

// The header must not walk the list: however many sessions there are, an
// Update asks for the PRs of only a few, with an open PR somewhere and with
// none anywhere.
func TestHeaderDoesNotWalkEverySession(t *testing.T) {
	const n = 400
	m := manySessionsModel(t, n, 20)
	if calls := prsOfPer(t, 5, m.noteHeader); calls > 2*5 {
		t.Errorf("5 headers over %d sessions asked prsOf %d times, want at most twice each", n, calls)
	}
	update := func() {
		m.prSelBusy = false
		nm, _ := m.Update(noopMsg{})
		m = nm.(model)
	}
	if calls := prsOfPer(t, 5, update); calls > n/4 {
		t.Errorf("5 updates over %d sessions asked prsOf %d times: every session is walked", n, calls)
	}
	for u, p := range m.prs {
		p.State = "MERGED"
		m.prs[u] = p
	}
	m.prsGen++
	if calls := prsOfPer(t, 5, m.noteHeader); calls > 2*5 {
		t.Errorf("5 headers with no PR open asked prsOf %d times, want at most twice each", calls)
	}
}

// A running session that isn't listed doesn't rebuild the index of the rows
// on every look, and is found once it is listed.
func TestItemAtRemembersWhatIsNotListed(t *testing.T) {
	m := manySessionsModel(t, 20, 0)
	if _, ok := m.itemAt("later"); ok {
		t.Fatal("not listed yet")
	}
	if n := testing.AllocsPerRun(10, func() { m.itemAt("later") }); n != 0 {
		t.Errorf("looking again for one not listed allocated %v times: the index is rebuilt", n)
	}
	items := append(slices.Clone(m.items), buildItems([]transcript.Conversation{{SessionID: "later", Title: "later"}})...)
	m.applyRefresh(refreshMsg{items: items})
	if i, ok := m.itemAt("later"); !ok || m.items[i].conv.SessionID != "later" {
		t.Errorf("listed now: %d, %v", i, ok)
	}
}

// BenchmarkManySessionsPeerLabels is asking for the selected session's peer
// labels again with nothing changed, as each Update and frame does.
func BenchmarkManySessionsPeerLabels(b *testing.B) {
	m := manySessionsModel(b, 2000, 20)
	i, _ := m.itemAt("boss")
	c := m.items[i].conv
	c.Peers = []transcript.PeerRef{{Key: "k", Sent: true, Addr: "uds:/x/1.sock"}}
	m.cachedPeerLabels(c)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		m.cachedPeerLabels(c)
	}
}
