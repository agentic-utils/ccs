package tui

import (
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

// bigTreeModel is a list with one orchestrator (boss) over kids children,
// each with grandkids of its own, every session with two PRs and a
// transcript on disk (with a subagents folder, so github.PRsOf has
// something to stat), plus others sessions outside the tree. The boss is
// selected, its preview's details shown.
func bigTreeModel(tb testing.TB, kids, grandkids, others int) model {
	tb.Helper()
	dir := tb.TempDir()
	at := func(m int) string { return time.Now().UTC().Add(-time.Duration(m) * time.Minute).Format(time.RFC3339) }
	n := 0
	conv := func(id, title string) transcript.Conversation {
		n++
		path := filepath.Join(dir, id+".jsonl")
		if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
			tb.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, id, "subagents"), 0o700); err != nil {
			tb.Fatal(err)
		}
		for a := range 3 { // subagents written just now, so PRsOf reads them again once its TTL passes
			line := fmt.Sprintf("{\"type\":\"user\",\"message\":{\"content\":\"agent %d\"}}\n", a)
			if err := os.WriteFile(filepath.Join(dir, id, "subagents", fmt.Sprintf("agent-%d.jsonl", a)), []byte(line), 0o600); err != nil {
				tb.Fatal(err)
			}
		}
		return transcript.Conversation{
			SessionID: id, Title: title, IsCustomTitle: true, FilePath: path, Size: 3,
			LastTimestamp: at(n), FirstTimestamp: at(n + 1000),
			PRs:      []string{fmt.Sprintf("https://github.com/o/r/pull/%d", 2*n), fmt.Sprintf("https://github.com/o/r/pull/%d", 2*n+1)},
			Messages: []transcript.Message{{Role: "user", Text: "go", Ts: at(n + 1000)}, {Role: "assistant", Text: "done", Ts: at(n)}},
		}
	}
	recs := map[string]sessions.ParentRec{}
	convs := []transcript.Conversation{conv("boss", "boss")}
	for k := range kids {
		name := fmt.Sprintf("kid-%d", k)
		convs = append(convs, conv("k"+name, name))
		recs[name] = sessions.ParentRec{Child: name, Parent: "boss"}
		for g := range grandkids {
			gname := fmt.Sprintf("grandkid-%d-%d", k, g)
			convs = append(convs, conv("g"+gname, gname))
			recs[gname] = sessions.ParentRec{Child: gname, Parent: name}
		}
	}
	for o := range others {
		convs = append(convs, conv(fmt.Sprintf("x%d", o), fmt.Sprintf("other-%d", o)))
	}
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 160, 50
	m.launchRecs = sessions.ParentsFile{Parents: recs}
	m.launchLoaded, m.launchResN = true, -1
	m.fetchPRs = func([]string) (map[string]github.PRInfo, error) { return nil, nil } // never asked: prCmd only runs with gh
	m.prs = map[string]github.PRInfo{}
	for _, c := range convs {
		for _, u := range c.PRs {
			m.prs[u] = github.PRInfo{State: "OPEN", MergeState: "CLEAN", Title: "work"}
		}
	}
	m.sortList()
	m.cursor = slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == "boss" })
	if m.cursor < 0 {
		tb.Fatal("boss not listed")
	}
	return m
}

// countPRsOf counts prsOf calls until the test ends.
func countPRsOf(tb testing.TB) *int {
	tb.Helper()
	calls := 0
	old := prsOf
	prsOf = func(c transcript.Conversation) []string { calls++; return old(c) }
	tb.Cleanup(func() { prsOf = old })
	return &calls
}

// prsOfPer counts the prsOf calls of n runs of step, after one run to
// settle any cache.
func prsOfPer(tb testing.TB, n int, step func()) int {
	tb.Helper()
	step()
	calls := countPRsOf(tb)
	for range n {
		step()
	}
	return *calls
}

// selectID selects the listed session id.
func selectID(tb testing.TB, m *model, id string) {
	tb.Helper()
	m.cursor = slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == id })
	if m.cursor < 0 {
		tb.Fatalf("%s not listed", id)
	}
}

// A frame must not walk the tree: drawing the selected orchestrator asks
// for no more sessions' PRs than drawing a session with no children does
// (the Tab hint asks for every session's either way).
func TestBigTreeFrameDoesNotWalkTree(t *testing.T) {
	m := bigTreeModel(t, 40, 4, 100)
	boss := prsOfPer(t, 5, func() { m.View() })
	walks := m.kidPRs.walks
	selectID(t, &m, "x0")
	leaf := prsOfPer(t, 5, func() { m.View() })
	if boss > leaf+3*5 { // the selected session's own PRs are asked a few times a frame, whatever it is
		t.Errorf("5 frames of the selected orchestrator asked prsOf %d times, of a session with no children %d: the tree is walked per frame", boss, leaf)
	}
	if walks != 1 {
		t.Errorf("the orchestrator's frames walked its tree %d times, want once", walks)
	}
	selectID(t, &m, "boss")
	if lines := m.prLines(m.filtered[m.cursor].conv, 160, github.MaxPRLines, true); !slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(strip2(l), "children: ✓400") }) {
		t.Errorf("the children's line still counts every child's and grandchild's PRs: %q", lines)
	}
}

// An Update that changes nothing about the tree (a tick that brings
// nothing new) must not walk it either.
func TestBigTreeUpdateDoesNotWalkTree(t *testing.T) {
	m := bigTreeModel(t, 40, 4, 100)
	m.prNext = time.Now().Add(time.Hour)
	update := func() {
		m.prSelBusy = false // the last lookup has come back, as it soon does
		nm, _ := m.Update(noopMsg{})
		m = nm.(model)
	}
	m.prSelected = "boss"
	boss := prsOfPer(t, 5, update)
	selectID(t, &m, "x0")
	m.prSelected = "x0"
	leaf := prsOfPer(t, 5, update)
	if boss > leaf+3*5 { // the selected session's own PRs are asked a few times a frame, whatever it is
		t.Errorf("5 updates with the orchestrator selected asked prsOf %d times, with a session with no children %d", boss, leaf)
	}
}

// The kept answer follows what it is made of: a child's new PR (a live
// tick's rows), a lookup's answer, and the launch records.
func TestChildPRsCacheFollowsChanges(t *testing.T) {
	m := childPRModel(t)
	boss := m.filtered[m.cursor].conv
	if got := m.childPRURLs(boss); len(got) != 4 {
		t.Fatalf("want the four children's PRs: %q", got)
	}
	walks := m.kidPRs.walks
	m.childPRLine(boss)
	m.childPRs(boss)
	if m.kidPRs.walks != walks {
		t.Errorf("asking again walked the tree again")
	}

	// A live tick brings kid-b a new PR.
	i := slices.IndexFunc(m.items, func(it listItem) bool { return it.conv.SessionID == "kb" })
	kb := m.items[i].conv
	kb.PRs = append(slices.Clone(kb.PRs), "https://github.com/o/r/pull/42")
	kb.ReadAt = time.Now()
	m.applyLive([]transcript.Conversation{kb})
	if got := m.childPRURLs(boss); !slices.Contains(got, "https://github.com/o/r/pull/42") {
		t.Errorf("a child's new PR is listed after the live tick: %q", got)
	}

	// A lookup lands.
	m.applyPRs(prDoneMsg{infos: map[string]github.PRInfo{"https://github.com/o/r/pull/42": {State: "MERGED"}}})
	if line := strip2(m.childPRLine(boss)); !strings.Contains(line, "+1") {
		t.Errorf("the children's line counts the lookup's answer: %q", line)
	}

	// The launch records drop kid-b's branch.
	delete(m.launchRecs.Parents, "kid-b")
	m.launchResN = -1
	m.launchParents()
	if got := m.childPRURLs(boss); slices.Contains(got, prC) || slices.Contains(got, prD) {
		t.Errorf("kid-b and its grandchild are no longer below: %q", got)
	}
}

func BenchmarkBigTreeView(b *testing.B) {
	m := bigTreeModel(b, 40, 4, 300)
	m.View()
	b.ResetTimer()
	for b.Loop() {
		m.View()
	}
}

func BenchmarkBigTreeUpdate(b *testing.B) {
	m := bigTreeModel(b, 40, 4, 300)
	m.prNext = time.Now().Add(time.Hour)
	m.prSelected = "boss"
	msg := noopMsg{}
	b.ResetTimer()
	for b.Loop() {
		nm, _ := m.Update(msg)
		m = nm.(model)
	}
}

// noopMsg is a message Update has no case for, standing in for the ticks
// that arrive while nothing changes.
type noopMsg struct{}

// expireSubagentPRs ages each session's last read of its subagents past
// github's TTL, as the frame 10s after it finds them.
func expireSubagentPRs() { github.ExpireSubagentPRs() }

// BenchmarkBigTreeViewExpired is a frame once github.PRsOf's subagent reads
// have gone stale (every 10s while ccs runs).
func BenchmarkBigTreeViewExpired(b *testing.B) {
	m := bigTreeModel(b, 40, 4, 300)
	m.View()
	b.ResetTimer()
	for b.Loop() {
		expireSubagentPRs()
		m.View()
	}
}

func BenchmarkBigTreeUpdateExpired(b *testing.B) {
	m := bigTreeModel(b, 40, 4, 300)
	m.prNext = time.Now().Add(time.Hour)
	m.prSelected = "boss"
	b.ResetTimer()
	for b.Loop() {
		expireSubagentPRs()
		nm, _ := m.Update(noopMsg{})
		m = nm.(model)
	}
}

// The same frame with a session outside the tree selected, to compare.
func BenchmarkBigTreeViewExpiredLeaf(b *testing.B) {
	m := bigTreeModel(b, 40, 4, 300)
	m.cursor = slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == "x0" })
	m.View()
	b.ResetTimer()
	for b.Loop() {
		expireSubagentPRs()
		m.View()
	}
}

func BenchmarkBigTreeViewLeaf(b *testing.B) {
	m := bigTreeModel(b, 40, 4, 300)
	m.cursor = slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == "x0" })
	m.View()
	b.ResetTimer()
	for b.Loop() {
		m.View()
	}
}

// BenchmarkBigTreeViewGrowing is a frame of the orchestrator after a new
// message, its transcript msgs long, half of them to or from children.
func BenchmarkBigTreeViewGrowing(b *testing.B) {
	m := bigTreeModel(b, 40, 4, 300)
	i := slices.IndexFunc(m.items, func(it listItem) bool { return it.conv.SessionID == "boss" })
	c := &m.items[i].conv
	for n := range 3000 {
		txt := fmt.Sprintf("message %d: some **markdown** text with `code` and a https://github.com/o/r/pull/%d link", n, n)
		c.Messages = append(c.Messages, transcript.Message{Role: []string{"user", "assistant"}[n%2], Text: txt, Ts: c.LastTimestamp})
		if n%2 == 1 {
			c.Peers = append(c.Peers, transcript.PeerRef{Idx: len(c.Messages) - 1, Key: fmt.Sprintf("k%d", n), Sent: true, Addr: "uds:/x/1.sock"})
		}
	}
	m.filtered[m.cursor].conv = *c
	m.preview.background = false // a frame drawing the whole preview, as it grows
	m.View()
	b.ResetTimer()
	for b.Loop() {
		c.Messages = append(c.Messages, transcript.Message{Role: "assistant", Text: "more", Ts: c.LastTimestamp})
		c.Size++
		m.filtered[m.cursor].conv = *c
		m.View()
	}
}

// benchSelect times selecting id from the row above it: the key's Update,
// the settled preview's Update, and the frame drawn after each.
func benchSelect(b *testing.B, id string) {
	m := bigTreeModel(b, 40, 4, 300)
	previewDebounce = 0
	b.Cleanup(func() { previewDebounce = 150 * time.Millisecond })
	at := slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == id })
	m.View()
	b.ResetTimer()
	for b.Loop() {
		k := tea.KeyDown
		m.cursor = at - 1
		if at == 0 {
			m.cursor, k = at+1, tea.KeyUp
		}
		m.prSelected, m.selectedID = "", ""
		clear(m.prSelAsked)
		m.prSelBusy = false
		nm, _ := m.Update(tea.KeyMsg{Type: k})
		nm.View()
		nm, _ = nm.Update(previewSettledMsg{})
		nm.View()
	}
}

func BenchmarkBigTreeSelectBoss(b *testing.B) { benchSelect(b, "boss") }
func BenchmarkBigTreeSelectLeaf(b *testing.B) { benchSelect(b, "x5") }

// BenchmarkBigTreeViewExpiredBackground is BenchmarkBigTreeViewExpired as
// the TUI runs it: subagents are read by the live tick (warmPRsKey), so a
// frame past github's TTL answers from the last read.
func BenchmarkBigTreeViewExpiredBackground(b *testing.B) {
	github.BackgroundSubagentPRs(true)
	b.Cleanup(func() { github.BackgroundSubagentPRs(false) })
	m := bigTreeModel(b, 40, 4, 300)
	m.View()
	b.ResetTimer()
	for b.Loop() {
		github.ExpireSubagentPRs()
		m.View()
	}
}
