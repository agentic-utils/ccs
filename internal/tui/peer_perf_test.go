package tui

import (
	"fmt"
	"maps"
	"testing"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// peerTraffic is a busy orchestrator among n sessions: msgs messages each way
// with its workers, and as many automatic notices from senders that are no
// session (ccs hook, ccs watch), which only a look through every title rules
// out. It returns the model and the orchestrator's place in m.items.
func peerTraffic(tb testing.TB, n, msgs int) (model, int) {
	const workers = 20
	convs := make([]transcript.Conversation, n)
	for i := range convs {
		convs[i] = transcript.Conversation{SessionID: fmt.Sprintf("s%d", i), Title: fmt.Sprintf("task %d", i), Cwd: "/p",
			Messages: []transcript.Message{{Role: "user", Text: "hi", Ts: "2026-10-30T10:00:00Z"}}}
	}
	boss := &convs[n/2]
	boss.SessionID, boss.Title = "boss", "boss"
	add := func(c *transcript.Conversation, p transcript.PeerRef) {
		p.Idx = len(c.Messages)
		c.Messages = append(c.Messages, transcript.Message{Role: "user", Text: p.Key})
		c.Peers = append(c.Peers, p)
	}
	for k := range msgs {
		w := &convs[k%workers]
		addr := fmt.Sprintf("uds:/x/%d.sock", 100+k%workers)
		out, back := fmt.Sprintf("do %d", k), fmt.Sprintf("done %d", k)
		add(boss, transcript.PeerRef{Key: out, Sent: true, Addr: addr})
		add(w, transcript.PeerRef{Key: out, Addr: "uds:/x/1.sock", Name: "boss"})
		add(w, transcript.PeerRef{Key: back, Sent: true, Addr: "uds:/x/1.sock"})
		add(boss, transcript.PeerRef{Key: back, Addr: addr, Name: w.Title})
		add(boss, transcript.PeerRef{Key: fmt.Sprintf("notice %d", k), Name: []string{"ccs hook", "ccs watch"}[k%2]})
	}
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 170, 50
	m.livePIDs = map[string]int{"boss": 1}
	for i := range workers {
		m.livePIDs[fmt.Sprintf("s%d", i)] = 100 + i
	}
	i, ok := m.itemAt("boss")
	if !ok {
		tb.Fatal("no boss")
	}
	return m, i
}

// BenchmarkPeerLabelsNewMessage is what one new message between two other
// sessions costs the orchestrator's labels.
func BenchmarkPeerLabelsNewMessage(b *testing.B) {
	m, boss := peerTraffic(b, 2000, 1000)
	w, _ := m.itemAt("s3")
	k := 0
	b.ReportAllocs()
	for b.Loop() {
		k++
		c := &m.items[w].conv
		c.Peers = append(c.Peers, transcript.PeerRef{Key: fmt.Sprintf("other %d", k), Sent: true, Addr: "uds:/x/104.sock"})
		m.listGen++
		m.cachedPeerLabels(m.items[boss].conv)
	}
}

// The index the labels are found through is only ever added to, so after each
// kind of change they must read as they would from a fresh one.
func TestPeerLabelsAddedToMatchAFreshBuild(t *testing.T) {
	m, _ := peerTraffic(t, 60, 100)
	at := func(id string) *transcript.Conversation {
		i, ok := m.itemAt(id)
		if !ok {
			t.Fatalf("%s isn't listed", id)
		}
		return &m.items[i].conv
	}
	check := func(what string) map[int]string {
		t.Helper()
		m.listGen++
		got := m.cachedPeerLabels(*at("boss"))
		fresh := m
		fresh.peerNotes = nil
		if want := fresh.peerLabels(*at("boss")); !maps.Equal(got, want) {
			t.Fatalf("%s: labels differ from a fresh build:\ngot  %v\nwant %v", what, got, want)
		}
		return got
	}
	check("at first")

	b := at("boss")
	sent := len(b.Messages)
	b.Messages = append(b.Messages, transcript.Message{Role: "sent", Text: "new"})
	b.Peers = append(b.Peers, transcript.PeerRef{Idx: sent, Key: "new", Sent: true, Addr: "uds:/x/104.sock"})
	if got := check("one sent, not arrived")[sent]; got != "task 4" {
		t.Errorf("sent, not arrived: %q, want the session on its socket", got)
	}
	c := at("s4")
	c.Peers = append(c.Peers, transcript.PeerRef{Key: "new", Addr: "uds:/x/1.sock", Name: "boss"})
	if got := strip2(check("it arrives")[sent]); got != "task 4 ✓ arrived" {
		t.Errorf("arrived: %q", got)
	}
	// The same text sent to several: the last listed names it, whichever
	// transcript showed it first.
	for _, id := range []string{"s9", "s2"} {
		c := at(id)
		c.Peers = append(c.Peers, transcript.PeerRef{Key: "new", Addr: "uds:/x/1.sock", Name: "boss"})
		check("also at " + id)
	}
	at("s9").Title = "renamed"
	check("a rename")
	at("s31").Title = "ccs hook"
	check("a session titled as a sender that was none")
	at("s9").Peers = at("s9").Peers[:3]
	check("a transcript replaced by a shorter one")
	at("s2").Peers = []transcript.PeerRef{{Key: "x"}, {Key: "y"}, {Key: "z"}, {Key: "w"}, {Key: "v"}, {Key: "u"}, {Key: "t"}, {Key: "s"}, {Key: "r"}, {Key: "q"}, {Key: "p"}, {Key: "o"}}
	check("a transcript replaced by another")
	m.items[3], m.items[7] = m.items[7], m.items[3]
	check("the rows in another order")
	m.items = append([]listItem{{conv: transcript.Conversation{SessionID: "young", Title: "young", Peers: []transcript.PeerRef{{Key: "new"}}}}}, m.items...)
	check("a new session first")
	m.items = append(m.items[:5:5], m.items[6:]...)
	check("a session gone")
}

// A new message costs itself: no other session's messages are read again.
func TestNewPeerMessageReadsOnlyItself(t *testing.T) {
	m, boss := peerTraffic(t, 60, 100)
	m.cachedPeerLabels(m.items[boss].conv)
	before := m.peerNotes.ends.taken
	if before == 0 {
		t.Fatal("nothing was taken in")
	}
	w, _ := m.itemAt("s3")
	c := &m.items[w].conv
	c.Peers = append(c.Peers, transcript.PeerRef{Key: "one more", Sent: true, Addr: "uds:/x/104.sock"})
	m.listGen++
	m.cachedPeerLabels(m.items[boss].conv)
	if n := m.peerNotes.ends.taken - before; n != 1 {
		t.Errorf("one new message made ccs read %d, want 1", n)
	}
}
