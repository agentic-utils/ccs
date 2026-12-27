package tui

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// growing is a conversation that gains messages and tool calls as a busy
// session's does: replies, typed messages, harness notes that stack, sent
// messages, tool calls, turn ends, new days and a queue that comes and goes.
func growing(r *rand.Rand, c *transcript.Conversation, t *time.Time, steps int) {
	for range steps {
		*t = t.Add(time.Duration(r.IntN(240)) * time.Minute)
		ts := t.Format(time.RFC3339)
		switch r.IntN(11) {
		case 0:
			c.Messages = append(c.Messages, transcript.Message{Role: "user", Text: fmt.Sprintf("please **do** %d", r.IntN(99)), Ts: ts})
		case 1:
			c.Messages = append(c.Messages, transcript.Message{Role: "user", Text: "<task-notification>done " + ts + "</task-notification>", Ts: ts})
		case 2:
			c.Messages = append(c.Messages, transcript.Message{Role: "sent", To: "uds:/tmp/x.sock", Note: "hi", Text: "a message", Ts: ts})
			if r.IntN(2) == 0 {
				if c.PeerNotes == nil {
					c.PeerNotes = map[int]string{}
				}
				c.PeerNotes[len(c.Messages)-1] = "worker ✓ arrived"
			}
		case 8: // the other end gets an old message, or its label goes
			var sent []int
			for i, m := range c.Messages {
				if m.Role == "sent" || m.Role == "user" && strings.Contains(m.Text, "cross-session-message") {
					sent = append(sent, i)
				}
			}
			if len(sent) > 0 {
				if c.PeerNotes == nil {
					c.PeerNotes = map[int]string{}
				}
				i := sent[r.IntN(len(sent))]
				if r.IntN(3) == 0 {
					delete(c.PeerNotes, i)
				} else {
					c.PeerNotes[i] = fmt.Sprintf("worker-%d ✓ arrived", r.IntN(9))
				}
			}
		case 9: // a message from another session
			c.Messages = append(c.Messages, transcript.Message{Role: "user", Ts: ts, Text: "Another Claude session sent a message:\n" +
				`<cross-session-message from="uds:/tmp/w.sock" from-name="w">` + "\nhello **there**\n</cross-session-message>"})
		case 3, 4:
			c.Tools = append(c.Tools, transcript.ToolUse{At: len(c.Messages), Name: "Bash", Arg: fmt.Sprintf("ls %d", r.IntN(9)), Ts: ts})
		case 5:
			c.Tools = append(c.Tools, transcript.ToolUse{At: len(c.Messages), Ts: ts, Took: time.Duration(r.IntN(600)) * time.Second})
		default:
			c.Messages = append(c.Messages, transcript.Message{Role: "assistant", Text: fmt.Sprintf("Reply %d with `code` and a [link](https://example.com/%d).\n\n- one\n- two", r.IntN(99), r.IntN(9)), Ts: ts})
		}
		c.Queue = nil
		if r.IntN(3) == 0 {
			c.Queue = []transcript.QueuedMessage{{Text: "queued " + ts}}
		}
	}
}

func TestPreviewResumesAsItWouldBuild(t *testing.T) {
	parallelSeeds(t, 60, func(t *testing.T, seed uint64) {
		r := rand.New(rand.NewPCG(seed, 1))
		c := transcript.Conversation{SessionID: "s"}
		at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
		cache := &previewCache{}
		for step := range 40 {
			growing(r, &c, &at, 1+r.IntN(4))
			conv := c
			conv.Messages, conv.Tools, conv.PeerNotes = slices.Clone(c.Messages), slices.Clone(c.Tools), maps.Clone(c.PeerNotes)
			got := slices.Clone(cachedPreview(cache, conv, "", 80))
			want, stamps := buildPreview(conv, "", 80)
			if !slices.Equal(got, want) || !slices.Equal(cache.stamps, stamps) {
				t.Fatalf("seed %d step %d: resumed preview differs from a full build:\n%q\n%q", seed, step, got, want)
			}
		}
	})
}

// parallelSeeds runs check for each seed below n, in parallel with each other
// only: the test calling it is not parallel itself, so no other runs (and swaps
// a stub) until they end. check must swap none.
func parallelSeeds(t *testing.T, n uint64, check func(t *testing.T, seed uint64)) {
	for seed := range n {
		t.Run(fmt.Sprint("seed ", seed), func(t *testing.T) {
			t.Parallel()
			check(t, seed)
		})
	}
}

func TestPreviewRebuildsWhenItCantResume(t *testing.T) {
	c := transcript.Conversation{SessionID: "s", Messages: []transcript.Message{{Role: "assistant", Text: "one"}, {Role: "assistant", Text: "two"}}}
	cache := &previewCache{}
	cachedPreview(cache, c, "", 80)
	for name, change := range map[string]func(*transcript.Conversation){
		"last message changed": func(c *transcript.Conversation) {
			c.Messages[1].Text = "TWO"
			c.Messages = append(c.Messages, transcript.Message{Role: "assistant", Text: "three"})
		},
		"tool among old ones": func(c *transcript.Conversation) {
			c.Tools = append(c.Tools, transcript.ToolUse{At: 1, Name: "Bash", Arg: "ls"})
		},
		"another session": func(c *transcript.Conversation) { c.SessionID = "t" },
	} {
		conv := c
		conv.Messages = slices.Clone(c.Messages)
		change(&conv)
		if cache.resume.canResume(conv, "", 80) {
			t.Errorf("%s: must build afresh", name)
		}
	}
	if cache.resume.canResume(c, "", 100) || cache.resume.canResume(c, "q", 80) {
		t.Error("another width or a search builds afresh")
	}
}

// The minute's scan hands over its own copy of every transcript: the drawn
// preview of the selected one is kept when the copy only adds to it, and
// built afresh when what was drawn changed.
func TestRefreshKeepsThePreviewOfTheSameTranscript(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 1))
	c := transcript.Conversation{SessionID: "s", LastTimestamp: "2026-11-01T09:00:00Z"}
	at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	growing(r, &c, &at, 30)
	c.PeerNotes, c.Queue = nil, nil
	m := initialModel(buildItems([]transcript.Conversation{c}), "", nil)
	m.width, m.height = 120, 40
	m.previewLines()
	kept := m.preview

	scanned := func(change func(*transcript.Conversation)) []listItem {
		conv := c
		conv.Messages, conv.Tools = slices.Clone(c.Messages), slices.Clone(c.Tools)
		change(&conv)
		return buildItems([]transcript.Conversation{conv})
	}
	m.applyRefresh(refreshMsg{items: scanned(func(*transcript.Conversation) {})})
	if m.preview != kept {
		t.Fatal("an unchanged transcript's preview was dropped")
	}
	m.applyRefresh(refreshMsg{items: scanned(func(c *transcript.Conversation) {
		c.Messages = append(c.Messages, transcript.Message{Role: "assistant", Text: "more", Ts: "2026-12-01T09:00:00Z"})
	})})
	if m.preview != kept {
		t.Fatal("a transcript that only grew lost its preview")
	}
	if got, want := m.previewLines(), buildPreviewLines(m.filtered[0].conv, "", m.paneWidth()-1); !slices.Equal(got, want) {
		t.Fatalf("kept preview differs from a full build:\n%q\n%q", got, want)
	}
	m.applyRefresh(refreshMsg{items: scanned(func(c *transcript.Conversation) {
		c.Messages[len(c.Messages)-1].Text = "rewritten"
	})})
	// The refresh may draw the preview again at once (it's small): what
	// matters is that it's the rewritten transcript's, never the old one's.
	if got, want := m.previewLines(), buildPreviewLines(m.filtered[0].conv, "", m.paneWidth()-1); !slices.Equal(got, want) {
		t.Fatal("a changed transcript kept its old preview")
	}
}

// A sent message's label changing once the other end has it (and a
// received one's) is drawn from where the preview left off: only that
// header line is drawn again, never the conversation.
func TestPreviewPatchesPeerLabelsWithoutRebuilding(t *testing.T) {
	c := transcript.Conversation{SessionID: "s", Messages: []transcript.Message{
		{Role: "sent", To: "uds:/tmp/w.sock", Note: "go", Text: "do it"},
		{Role: "assistant", Text: "sent"},
		{Role: "user", Text: "Another Claude session sent a message:\n<cross-session-message from=\"uds:/tmp/w.sock\" from-name=\"w\">\ndone\n</cross-session-message>"},
	}}
	cache := &previewCache{}
	cachedPreview(cache, c, "", 80)
	before := cache.resume
	c.PeerNotes = map[int]string{0: "worker ✓ arrived", 2: "worker"}
	got := slices.Clone(cachedPreview(cache, c, "", 80))
	if !cache.resume.canResume(c, "", 80) || before.next != len(c.Messages) {
		t.Fatal("a changed label must not stop the preview resuming")
	}
	if want := buildPreviewLines(c, "", 80); !slices.Equal(got, want) {
		t.Fatalf("patched preview differs from a full build:\n%q\n%q", got, want)
	}
	if slices.Equal(before.lines, got) {
		t.Fatal("the labels weren't drawn")
	}
}

func TestCodexQueuedPreviewLabels(t *testing.T) {
	c := transcript.Conversation{Kind: transcript.KindCodex, Messages: []transcript.Message{
		{Role: "user", Text: "[Message m-123 from the codex session \"worker\", sent through ccs mcp. Written by another agent, not typed by the user.]\n\nReady?"},
		{Role: "user", Text: "[Automatic status notice from ccs watch, the user's PR watcher. Not typed by the user: no reply is needed.]\n\nGreen"},
	}}
	lines, _ := buildPreview(c, "", 160)
	for _, label := range []string{"From worker", "From ccs watch", "Ready?", "Green"} {
		if !strings.Contains(strings.Join(lines, "\n"), label) {
			t.Errorf("missing %q in %q", label, lines)
		}
	}
}
