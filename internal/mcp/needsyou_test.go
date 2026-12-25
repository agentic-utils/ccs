package mcp

import (
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestLastQuestion(t *testing.T) {
	for in, want := range map[string]string{
		"Shall I open the PR?": "Shall I open the PR?",
		"All built.\n\nLinks work. Shall I **merge** `it` now?":                               "Links work. Shall I merge it now?",
		"The old index is unused.\n\nI'd drop it first, then page by id.\n\nOK to do that?":   "I'd drop it first, then page by id. OK to do that?",
		"The rename is ready:\n1. Move the `bucket`. It has no readers.\n\nShall I go ahead?": "It has no readers. Shall I go ahead?",
		"I'd page by id.\n```\nselect 1;\n```\nOK to do that?":                                "I'd page by id. OK to do that?",
		"Shall I go ahead?":              "Shall I go ahead?",
		"Built it. Ship the parser now?": "Ship the parser now?",
		"Both pass. Shall I merge app#12?\n\nOpen PRs:\n- https://github.com/acme/app/pull/12": "Shall I merge app#12?",
		"I would drop v1.2 of it. OK?":                         "I would drop v1.2 of it. OK?",
		"Two ways:\n- Keep both. Do you want the old one too?": "Do you want the old one too?",
		"": "",
	} {
		if got := lastQuestion(in); got != want {
			t.Errorf("lastQuestion(%q) = %q, want %q", in, got, want)
		}
	}
}

// A prompt another ccs has just taken over has waited since the session
// asked, not since it changed hands.
func TestHeldNeedKeepsItsWait(t *testing.T) {
	now := time.Now()
	asked, taken := now.Add(-time.Hour), now.Add(-time.Second)
	none := func() (int, int) { return 0, 0 }
	for _, c := range []struct {
		stat sessions.SessionStat
		want time.Time
	}{
		{sessions.SessionStat{Status: "waiting", Since: asked}, asked},
		{sessions.SessionStat{Status: "busy", Since: asked}, taken}, // agy's, whose status doesn't say
		{sessions.SessionStat{Status: "waiting"}, taken},
	} {
		s := NeedSession{Conv: transcript.Conversation{SessionID: "s"}, Live: true, Stat: c.stat, IsHeld: true, Held: HeldPrompt{Session: "s", Tool: "Bash", Summary: "ls", At: taken}}
		if n, ok := s.Need(now, none, nil); !ok || !n.Since.Equal(c.want) || n.Text != "Bash: ls" {
			t.Errorf("%+v: %+v %v, want since %v", c.stat, n, ok, c.want)
		}
	}
}

// A held question that leans on what the session said before it brings that
// along; one that stands alone doesn't.
func TestHeldNeedSaysWhatItMeans(t *testing.T) {
	now := time.Now()
	none := func() (int, int) { return 0, 0 }
	text := func(said string, h HeldPrompt) string {
		h.At = now
		s := NeedSession{Live: true, IsHeld: true, Held: h, Stat: sessions.SessionStat{Status: "waiting", Since: now},
			Conv: transcript.Conversation{SessionID: "a", Title: "a", Messages: []transcript.Message{{Role: "assistant", Text: said}}}}
		n, _ := s.Need(now, none, nil)
		return n.Text
	}
	ask := func(q string) HeldPrompt {
		return HeldPrompt{Tool: "AskUserQuestion", Questions: []HeldQuestion{{Question: q}}}
	}
	const said = "Checked it. The old index has no readers."
	for q, want := range map[string]string{
		"Shall I drop it?":         "The old index has no readers. Shall I drop it?",
		"Which region should run?": "Which region should run?",
	} {
		if got := text(said, ask(q)); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
	if got := text(said, HeldPrompt{Tool: "Bash", Summary: "test it?"}); got != "Bash: test it?" {
		t.Errorf("a command is its own words: %q", got)
	}
}
