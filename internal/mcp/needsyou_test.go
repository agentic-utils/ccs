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
		"All built.\n\nLinks work. Shall I **merge** `it` now?": "Shall I merge it now?",
		"I would drop v1.2 of it. OK?":                          "I would drop v1.2 of it. OK?",
		"Two ways:\n- Keep both. Do you want the old one too?":  "Do you want the old one too?",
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
