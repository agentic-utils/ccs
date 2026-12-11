package tui

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// lazyConv is a made-up conversation of n messages with every kind the
// preview draws differently: prompts, replies, notes from the harness and
// channels (which stack), messages sent to and from other sessions, tool
// calls and turn ends between them. step apart in time, so a part's edge
// falls inside a day or on a new one.
func lazyConv(n int, step time.Duration) transcript.Conversation {
	c := transcript.Conversation{SessionID: "big", PeerNotes: map[int]string{}}
	t0 := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	for i := range n {
		ts := t0.Add(time.Duration(i) * step).Format(time.RFC3339)
		var m transcript.Message
		switch i % 7 {
		case 0:
			m = transcript.Message{Role: "user", Text: fmt.Sprintf("question %d about **things**", i)}
		case 1, 4:
			m = transcript.Message{Role: "assistant", Text: fmt.Sprintf("Reply %d with `code`, a [link](https://github.com/o/r/pull/%d) and\n\n- a list\n- of two", i, i)}
		case 2:
			m = transcript.Message{Role: "user", Text: fmt.Sprintf("<system-reminder>reminder %d</system-reminder>", i)}
		case 3:
			m = transcript.Message{Role: "user", Text: fmt.Sprintf("<task-notification>task %d done</task-notification>", i)}
		case 5:
			m = transcript.Message{Role: "sent", To: "uds:/tmp/w.sock", Note: "next", Text: fmt.Sprintf("Please do step %d", i)}
		case 6:
			m = transcript.Message{Role: "user", Text: fmt.Sprintf("Another Claude session sent a message:\n<cross-session-message from=\"uds:/tmp/w.sock\" from-name=\"w\">\nstep %d done\n</cross-session-message>", i)}
		}
		m.Ts = ts
		c.Messages = append(c.Messages, m)
		if i%3 == 1 {
			c.Tools = append(c.Tools, transcript.ToolUse{At: i + 1, Name: "Bash", Arg: fmt.Sprintf("echo %d", i), Ts: ts})
		}
		if i%20 == 19 {
			c.Tools = append(c.Tools, transcript.ToolUse{At: i + 1, Took: 65 * time.Second, Ts: ts})
		}
	}
	return c
}

// TestLazyPreviewMatchesWholeBuild: a big conversation built from its end
// and then part by part back to its start is line for line, stamp for
// stamp, what building it whole gives, and a peer note that changes later
// patches the same line in both.
func TestLazyPreviewMatchesWholeBuild(t *testing.T) {
	for _, step := range []time.Duration{7 * time.Minute, 25 * time.Hour} {
		conv := lazyConv(1500, step)
		c := &previewCache{}
		first := cachedPreviewNeed(c, conv, "", 90, 10)
		if c.resume == nil || c.resume.from == 0 || c.above(conv) == 0 {
			t.Fatalf("step %v: built whole, want a part at the end", step)
		}
		if !strings.Contains(strings.Join(first, "\n"), " earlier messages") {
			t.Errorf("step %v: a part should say what's before it", step)
		}
		for need := 100; c.resume.from > 0; need += 300 {
			cachedPreviewNeed(c, conv, "", 90, need)
		}
		lines, stamps, _ := buildPreviewFrom(conv, "", 90, nil)
		if !slices.Equal(c.lines, lines) {
			for i := range min(len(c.lines), len(lines)) {
				if c.lines[i] != lines[i] {
					t.Fatalf("step %v: line %d of %d/%d differs:\n got %q\nwant %q", step, i, len(c.lines), len(lines), c.lines[i], lines[i])
				}
			}
			t.Fatalf("step %v: %d lines, want %d", step, len(c.lines), len(lines))
		}
		if !slices.Equal(c.stamps, stamps) {
			t.Fatalf("step %v: stamps differ from a whole build", step)
		}
		if c.above(conv) != 0 {
			t.Errorf("step %v: built from the start, nothing should be above", step)
		}
		conv.PeerNotes[5] = "worker ✓ arrived" // the first message sent, now arrived
		got := cachedPreviewNeed(c, conv, "", 90, -1)
		want, _, _ := buildPreviewFrom(conv, "", 90, nil)
		if !slices.Equal(got, want) {
			t.Fatalf("step %v: a changed peer note patched a different line from a whole build", step)
		}
	}
}

// TestScrollingBackBuildsEarlierParts: Page Up through a big conversation
// builds earlier parts as it goes, never moving what's on screen, until it
// reaches the first message; Shift+↑ builds the rest at once.
func TestScrollingBackBuildsEarlierParts(t *testing.T) {
	conv := lazyConv(1500, 7*time.Minute)
	conv.Title = "big"
	m := initialModel(buildItems([]transcript.Conversation{conv}), "", nil)
	m.width, m.height = 160, 40
	m.View()
	built := len(m.previewLines())
	whole := len(buildPreviewLines(conv, "", m.paneWidth()-1))
	if built >= whole/2 {
		t.Fatalf("selecting it built %d of %d lines", built, whole)
	}
	rows := m.previewMessageRows(m.filtered[0].conv)
	for range 150 {
		lines := m.previewLines()
		s, e := scrollWindow(len(lines), rows, m.previewScroll+10)
		before := slices.Clone(lines[s:e])
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyPgUp})
		lines = m.previewLines()
		s, e = scrollWindow(len(lines), rows, m.previewScroll)
		if !slices.Equal(lines[s:e], before) {
			t.Fatalf("at scroll %d the view moved as an earlier part was built", m.previewScroll)
		}
	}
	if n := len(m.previewLines()); n <= built {
		t.Fatalf("scrolling back built nothing more (%d lines)", n)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyShiftUp})
	if n := len(m.previewLines()); n != whole || m.previewScroll != m.maxPreviewScroll() {
		t.Fatalf("Shift+↑: %d of %d lines, scroll %d of %d", n, whole, m.previewScroll, m.maxPreviewScroll())
	}
	if m.previewScroll > math.MaxInt/8 {
		t.Fatal("Shift+↑ left the scroll unclamped")
	}
}

// TestWebBuildsOnlyWhatThePageAsks: a page gets a big conversation's end
// without the rest being built or held, is told there's more before it, and
// gets all of it when it asks for everything.
func TestWebBuildsOnlyWhatThePageAsks(t *testing.T) {
	m := chatModel(t)
	snap := m.webSnapshot(webSnapReq{force: true, paneCols: 80})
	if snap == nil || snap.conv == nil {
		t.Fatal("no conversation in the snapshot")
	}
	big := lazyConv(3000, 7*time.Minute)
	snap.conv = &big
	s := testWeb(t)
	whole := len(buildPreviewLines(big, "", 80))
	p := s.page(snap, 80, 100, nil)
	if len(s.raw) >= whole/4 {
		t.Fatalf("a page asking for 100 lines had %d of %d built", len(s.raw), whole)
	}
	if len(p.Body) != 100 || p.BodyFrom <= len(s.raw)-100 {
		t.Fatalf("got %d lines from %d: the page should hear there's more before", len(p.Body), p.BodyFrom)
	}
	p = s.page(snap, 80, webMaxBodyLines, nil)
	if len(p.Body) != whole || p.BodyFrom != 0 {
		t.Fatalf("asking for everything: %d of %d lines from %d", len(p.Body), whole, p.BodyFrom)
	}
}
