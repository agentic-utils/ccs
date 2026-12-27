package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// orchestratorLike is a made-up orchestrator: 6000 messages, half of them to
// or from its 150 workers, a tool call after most replies, and PR links;
// beside it the workers, each holding its end of those messages.
func orchestratorLike() []transcript.Conversation {
	orch := transcript.Conversation{SessionID: "orch", Title: "orchestrator", Cwd: "/w/orch",
		FirstTimestamp: "2026-12-01T09:00:00Z", LastTimestamp: "2026-12-08T09:00:00Z", Size: 40 << 20}
	workers := make([]transcript.Conversation, 150)
	for i := range workers {
		workers[i] = transcript.Conversation{SessionID: fmt.Sprintf("w%03d", i), Title: fmt.Sprintf("worker-%d", i),
			Cwd: "/w/x", FirstTimestamp: "2026-12-02T09:00:00Z", LastTimestamp: "2026-12-03T09:00:00Z", Size: 1 << 20}
		workers[i].Messages = []transcript.Message{{Role: "user", Text: "brief", Ts: "2026-12-02T09:00:00Z"}}
	}
	for n := range 6000 {
		ts := fmt.Sprintf("2026-12-0%dT%02d:%02d:00Z", 1+n/1000, (n/60)%24, n%60)
		w := &workers[n%150]
		text := fmt.Sprintf("Step %d: please carry on with https://github.com/o/r/pull/%d and **tell me** when `make test` passes.\n\n- one\n- two %s", n, n, strings.Repeat("words ", 40))
		key := strings.Join(strings.Fields(text), " ")[:100]
		switch n % 4 {
		case 0:
			orch.Messages = append(orch.Messages, transcript.Message{Role: "assistant", Ts: ts, Text: text})
			orch.Tools = append(orch.Tools, transcript.ToolUse{At: len(orch.Messages), Name: "Bash", Arg: fmt.Sprintf("gh pr view %d --repo o/r", n), Ts: ts})
		case 1:
			orch.Messages = append(orch.Messages, transcript.Message{Role: "sent", To: "uds:/tmp/" + w.SessionID + ".sock", Note: "next step", Ts: ts, Text: text})
			orch.Peers = append(orch.Peers, transcript.PeerRef{Idx: len(orch.Messages) - 1, Key: key, Sent: true, Addr: "uds:/tmp/1.sock"})
			w.Peers = append(w.Peers, transcript.PeerRef{Idx: 0, Key: key, Addr: "uds:/tmp/9.sock", Name: "orchestrator"})
		case 2:
			orch.Messages = append(orch.Messages, transcript.Message{Role: "user", Ts: ts, Text: text})
			orch.Peers = append(orch.Peers, transcript.PeerRef{Idx: len(orch.Messages) - 1, Key: key, Addr: "uds:/tmp/2.sock", Name: w.Title})
			w.Peers = append(w.Peers, transcript.PeerRef{Idx: 0, Key: key, Sent: true, Addr: "uds:/tmp/9.sock"})
		default:
			orch.Messages = append(orch.Messages, transcript.Message{Role: "assistant", Ts: ts, Text: "Done: " + text})
		}
	}
	return append([]transcript.Conversation{orch}, workers...)
}

// TestBigPreviewDrawsItsNewestAtOnce: selecting a big conversation draws
// its newest messages in the same frame, built in place from a part at its
// end, with no placeholder and no background build; nothing before that
// part is built.
func TestBigPreviewDrawsItsNewestAtOnce(t *testing.T) {
	m := initialModel(buildItems(orchestratorLike()), "", nil)
	m.width, m.height = 200, 50
	at := func(id string) int {
		i := slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == id })
		if i < 0 {
			t.Fatalf("%s isn't listed", id)
		}
		return i
	}
	m.cursor = at("w001")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	m.cursor = at("orch") + 1
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyUp})
	v := strip2(m.View())
	if !strings.Contains(v, "Done: Step 5999") || strings.Contains(v, "drawing 6000") {
		t.Fatalf("the newest message should be drawn at once:\n%s", v)
	}
	if m.preview.building != (previewKey{}) {
		t.Errorf("a background build started without a search (cmd %v)", cmd != nil)
	}
	if r := m.preview.resume; r == nil || r.from == 0 || r.from < 6000-2*lazyChunk {
		t.Fatalf("built from message %v, want only a part at the end", r)
	}
	if strings.Contains(strings.Join(m.previewLines(), "\n"), "Step 0:") {
		t.Error("the first message was built")
	}
}

// TestBigSearchBuildsInBackground: a search over a big conversation needs
// all of it, so it's built off the UI goroutine while the preview shows its
// header and a placeholder; once that lands it's drawn.
func TestBigSearchBuildsInBackground(t *testing.T) {
	m := initialModel(buildItems(orchestratorLike()), "", nil)
	m.width, m.height = 200, 50
	m.textInput.SetValue("passes")
	m.updateFilter()
	m.cursor = slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == "orch" })
	res, _ := m.Update(previewSettledMsg{})
	m = res.(model)
	if v := strip2(m.View()); !strings.Contains(v, "drawing 6000 messages…") {
		t.Fatalf("a big search should show a placeholder while it's built:\n%s", v)
	}
	if m.preview.building.id != "orch" {
		t.Fatal("no background build started")
	}
	if again := m.previewBuildCmd(); again != nil {
		t.Error("a second build started while one runs")
	}
	k := m.preview.building
	lines, stamps, next := buildPreviewFrom(m.filtered[m.cursor].conv, k.query, k.width, nil)
	res, _ = m.Update(previewBuilt{k, m.preview.gen, lines, stamps, next})
	m = res.(model)
	if v := strip2(m.View()); strings.Contains(v, "drawing 6000") {
		t.Fatalf("the build should be drawn once it lands:\n%s", v)
	}
}

// TestStaleBackgroundBuildIsIgnored: a scan that finds the transcript
// changed while its preview is built in the background drops that build, so
// the old text is never drawn, and a new build starts.
func TestStaleBackgroundBuildIsIgnored(t *testing.T) {
	m := initialModel(buildItems(orchestratorLike()), "", nil)
	m.width, m.height = 200, 50
	m.textInput.SetValue("passes")
	m.updateFilter()
	m.cursor = slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == "orch" })
	res, _ := m.Update(previewSettledMsg{})
	m = res.(model)
	if m.preview.building.id != "orch" {
		t.Fatal("no background build started")
	}
	old := m.preview.building
	stale := previewBuilt{old, m.preview.gen, []string{"OLD TEXT"}, nil, nil}
	m.preview.drop("orch")
	res, _ = m.Update(stale)
	m = res.(model)
	if m.preview.key == old || strings.Contains(m.View(), "OLD TEXT") {
		t.Fatal("a build from before the transcript changed was drawn")
	}
	if m.preview.building.id != "orch" {
		t.Error("no new build started after the stale one")
	}
}

// BenchmarkSelectOrchestrator is selecting the orchestrator's row after a
// worker's, back and forth: ui-ms/op is what the keys wait for (the key's
// Update and the frame drawn after it), the selections to the worker and
// back together; body-ms/op is from the key on the orchestrator to its
// newest message drawn, a build in the background included.
func BenchmarkSelectOrchestrator(b *testing.B) { benchSelectOrchestrator(b, false) }

// BenchmarkSelectOrchestratorCold is the same with every cache emptied
// first, as the first time it's selected.
func BenchmarkSelectOrchestratorCold(b *testing.B) { benchSelectOrchestrator(b, true) }

func benchSelectOrchestrator(b *testing.B, cold bool) {
	m := initialModel(buildItems(orchestratorLike()), "", nil)
	m.width, m.height = 200, 50
	m.View()
	at := func(id string) int {
		for i, it := range m.filtered {
			if it.conv.SessionID == id {
				return i
			}
		}
		b.Fatalf("%s isn't listed", id)
		return -1
	}
	var ui, body time.Duration
	b.ReportAllocs()
	for b.Loop() {
		m.cursor = at("w001")
		start := time.Now()
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
		m.View()
		ui += time.Since(start)
		if cold {
			m.preview = &previewCache{background: true}
			m.peerNotes = &peerLabelCache{}
		}
		m.cursor = at("orch") + 1
		start = time.Now()
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyUp})
		v := m.View()
		ui += time.Since(start)
		if id := m.filtered[m.cursor].conv.SessionID; id != "orch" {
			b.Fatalf("selected %s, not the orchestrator", id)
		}
		if !strings.Contains(v, "Done: Step 5999") {
			// Built in the background: run that build as the program would.
			m.preview.building = previewKey{}
			build := m.previewBuildCmd()
			if build == nil {
				b.Fatal("nothing drawn and no build started")
			}
			res, _ := m.Update(build())
			m = res.(model)
			if !strings.Contains(m.View(), "Done: Step 5999") {
				b.Fatal("the orchestrator's newest message isn't drawn")
			}
		}
		body += time.Since(start)
	}
	b.ReportMetric(ui.Seconds()*1000/float64(b.N), "ui-ms/op")
	b.ReportMetric(body.Seconds()*1000/float64(b.N), "body-ms/op")
}

func TestReadingSearch(t *testing.T) {
	m := initialModel(buildItems(orchestratorLike()[:1]), "", nil)
	m.width, m.height = 200, 50
	m.textInput.SetValue("passes")
	m.updateFilter()
	res, _ := m.Update(previewSettledMsg{})
	m = res.(model)
	finish := func() {
		k := m.preview.building
		if k.id != "orch" {
			t.Fatal("missing rebuild")
		}
		lines, stamps, next := buildPreviewFrom(m.filtered[m.cursor].conv, k.query, k.width, nil)
		res, _ := m.Update(previewBuilt{k, m.preview.gen, lines, stamps, next})
		m = res.(model)
	}
	finish()
	lines := m.previewLines()
	c := m.filtered[m.cursor].conv
	m.hitCur = 0
	m.previewScroll = len(lines) - m.previewMessageRows(c) - m.preview.hitsIn(lines)[0]
	c.Tools = append(c.Tools, transcript.ToolUse{At: len(c.Messages), Name: "Bash", Arg: "echo done"})
	c.Size++
	m.applyLive([]transcript.Conversation{c})
	m.previewBuildCmd()
	finish()
	lines = m.previewLines()
	start, end, _ := m.previewWindow(lines, m.previewMessageRows(c))
	if hit := m.preview.hitsIn(lines)[0]; hit < start || hit >= end {
		t.Fatalf("first hit %d outside %d..%d", hit, start, end)
	}
}
