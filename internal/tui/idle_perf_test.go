package tui

import (
	"fmt"
	"testing"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// BenchmarkSortList is one sort of a list of about 760 sessions, an
// orchestrator's tree among them: what every change a live tick brings costs.
func BenchmarkSortList(b *testing.B) {
	m := bigTreeModel(b, 40, 4, 600)
	b.ReportAllocs()
	for b.Loop() {
		m.sortList()
	}
}

// BenchmarkSortListFolded is BenchmarkSortList with the list's own fold on,
// as in ccs itself: the closed sessions outside the tree and the
// orchestrator's closed children are folded away, so each sort puts them
// back and takes them out again.
func BenchmarkSortListFolded(b *testing.B) {
	foldsTop = true
	b.Cleanup(func() { foldsTop = false })
	m := bigTreeModel(b, 40, 4, 600)
	if len(m.foldedAway) == 0 {
		b.Fatal("nothing folded away")
	}
	b.ReportAllocs()
	for b.Loop() {
		m.sortList()
	}
}

// BenchmarkIdleHeldPoll is a held poll's answer, nothing held, and the
// frame after it, with that list: what an idle ccs does about once a second.
func BenchmarkIdleHeldPoll(b *testing.B) {
	m := bigTreeModel(b, 40, 4, 600)
	m.frame = &frameCache{} // as Main gives it
	res, _ := m.Update(heldMsg{})
	m = res.(model)
	m.View()
	b.ReportAllocs()
	for b.Loop() {
		m.heldBusy = true // heldCmd asked
		res, _ := m.Update(heldMsg{})
		m = res.(model)
		m.View()
	}
}

// BenchmarkPreviewPeerArrives is an orchestrator's preview, 3000 messages
// half of them to or from other sessions, after it sends one more and an
// earlier one's label becomes "✓ arrived": what each message it sends costs.
func BenchmarkPreviewPeerArrives(b *testing.B) {
	c := transcript.Conversation{SessionID: "o", PeerNotes: map[int]string{}}
	add := func(n int) {
		if n%2 == 0 {
			c.Messages = append(c.Messages, transcript.Message{Role: "assistant", Ts: "2026-12-04T10:00:00Z",
				Text: fmt.Sprintf("Reply %d with **markdown**, `code` and a [link](https://github.com/o/r/pull/%d).\n\n- one\n- two", n, n)})
			return
		}
		c.Messages = append(c.Messages, transcript.Message{Role: "sent", To: "uds:/tmp/w.sock", Note: "next step", Ts: "2026-12-04T10:00:00Z",
			Text: fmt.Sprintf("Please carry on with step %d and tell me when it's done.", n)})
		c.PeerNotes[len(c.Messages)-1] = "worker"
	}
	for n := range 3000 {
		add(n)
	}
	cache := &previewCache{}
	cachedPreview(cache, c, "", 100)
	n := 3000
	b.ReportAllocs()
	for b.Loop() {
		add(n)
		add(n + 1)
		n += 2
		c.PeerNotes[len(c.Messages)-3] = "worker \033[32m✓ arrived\033[0m" // the one sent before reached its session
		cachedPreview(cache, c, "", 100)
	}
}
