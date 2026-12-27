package tui

import (
	"fmt"
	"maps"
	"strings"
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
	// A second recipient with the same text must not change the label.
	for _, id := range []string{"s9", "s2"} {
		c := at(id)
		c.Peers = append(c.Peers, transcript.PeerRef{Key: "new", Addr: "uds:/x/1.sock", Name: "boss"})
		if got := strip2(check("also at " + id)[sent]); got != "task 4 ✓ arrived" {
			t.Errorf("same message elsewhere changed the recipient to %q", got)
		}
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
	builds := m.peerNotes.builds
	before := m.peerNotes.ends.taken
	if before == 0 {
		t.Fatal("nothing was taken in")
	}
	w, _ := m.itemAt("s3")
	c := &m.items[w].conv
	c.Peers = append(c.Peers, transcript.PeerRef{Key: "one more", Sent: true, Addr: "uds:/x/104.sock"})
	m.listGen++
	m.cachedPeerLabels(m.items[boss].conv)
	if m.peerNotes.builds != builds {
		t.Error("an unrelated receipt rebuilt the labels")
	}
	if n := m.peerNotes.ends.taken - before; n != 1 {
		t.Errorf("one new message made ccs read %d, want 1", n)
	}
}

func TestPeerArrivalFollowsTheSocket(t *testing.T) {
	m, boss := peerTraffic(t, 60, 0)
	c := &m.items[boss].conv
	for _, pid := range []int{104, 109} {
		c.Peers = append(c.Peers, transcript.PeerRef{Idx: len(c.Messages), Key: "ok", Sent: true, Addr: fmt.Sprintf("uds:/x/%d.sock", pid)})
		c.Messages = append(c.Messages, transcript.Message{Role: "sent", Text: "ok"})
	}
	w, _ := m.itemAt("s4")
	recv := &m.items[w].conv
	recv.Peers = []transcript.PeerRef{{Idx: 1, Key: "ok", Name: "boss", Addr: "uds:/x/1.sock"}}
	recv.Messages = append(recv.Messages, transcript.Message{Role: "user", Text: "ok"})
	check := func(what, first string) {
		t.Helper()
		m.listGen++
		got := m.cachedPeerLabels(*c)
		if strip2(got[1]) != first || strip2(got[2]) != "task 9" {
			t.Errorf("%s: %q and %q", what, strip2(got[1]), strip2(got[2]))
		}
	}
	check("one copy", "task 4 ✓ arrived")
	recv.Peers = []transcript.PeerRef{{Idx: 1, Key: "ok", Name: "task 2", Addr: "uds:/x/102.sock"}}
	check("replaced, different sender", "task 4")
	recv.Peers = []transcript.PeerRef{{Idx: 1, Key: "ok", Name: transcript.CcsSender}}
	check("user message", "task 4")
	recv.Peers = []transcript.PeerRef{{Idx: 1, Key: "ok", Name: "boss", Addr: "uds:/x/1.sock"}}
	check("original restored", "task 4 ✓ arrived")
	c.Peers = append(c.Peers, transcript.PeerRef{Idx: 3, Key: "ok", Sent: true, Addr: "uds:/x/104.sock"})
	c.Messages = append(c.Messages, transcript.Message{Role: "sent", Text: "ok"})
	m.listGen++
	for i, label := range m.cachedPeerLabels(*c) {
		if strings.Contains(label, "arrived") {
			t.Errorf("one receipt cannot prove repeat %d: %q", i, label)
		}
	}
}

func TestPeerBodyCannotReuseAnotherReceipt(t *testing.T) {
	conv := func(body string) transcript.Conversation {
		return transcript.Conversation{SessionID: "same", Messages: []transcript.Message{{Role: "sent", To: "uds:/x/2.sock", Text: body}, {Role: "assistant", Text: "done"}}, Peers: []transcript.PeerRef{{Idx: 0, Sent: true, Key: body, Addr: "uds:/x/2.sock"}}}
	}
	for _, tick := range []bool{false, true} {
		old, next := conv("hold fire"), conv("send now")
		if tick {
			next.PeerNotes = map[int]string{0: "worker ✓ arrived"}
		}
		cache := new(previewCache)
		cachedPreview(cache, old, "", 80)
		if cache.keepsFor(next.SessionID, []listItem{{conv: next}}) {
			t.Error("kept a changed message after rescan")
		}
		check := func(where string, lines []string) {
			t.Helper()
			got := strings.Join(lines, " ")
			if strings.Contains(got, "hold fire") || !strings.Contains(got, "send now") || strings.Contains(got, "arrived") != tick {
				t.Errorf("%s stale body with tick=%v: %s", where, tick, got)
			}
		}
		check("terminal", cachedPreview(cache, next, "", 80))
		s := testWeb(t)
		var sent webBodySent
		s.page(&webSnap{conv: &old}, 80, webBodyLines, &sent)
		check("browser", s.page(&webSnap{conv: &next}, 80, webBodyLines, &sent).Body)
	}
}

func TestPeerReusedSocketCannotRelabelSender(t *testing.T) {
	sender := transcript.Conversation{SessionID: "replacement", Title: "replacement", Peers: []transcript.PeerRef{{Key: "ok", Sent: true, Addr: "uds:/x/2.sock"}}}
	recipient := transcript.Conversation{SessionID: "receiver", Title: "receiver", Peers: []transcript.PeerRef{{Key: "ok", Name: "earlier", Addr: "uds:/x/1.sock"}}}
	m := initialModel(buildItems([]transcript.Conversation{sender, recipient}), "", nil)
	m.livePIDs = map[string]int{"replacement": 1, "receiver": 2}
	if got := m.cachedPeerLabels(sender)[0]; strings.Contains(got, "arrived") {
		t.Error("borrowed a receipt after a process change")
	}
	if got := m.cachedPeerLabels(recipient)[0]; got == "replacement" {
		t.Error("label replaced a recorded sender with a later process")
	}
}
