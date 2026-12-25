package mcp

import (
	"testing"

	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestStuckWords(t *testing.T) {
	for in, want := range map[string]string{
		"mid-turn for 3h with nothing written for 2h: hung, or stuck in a foreground command": stuckSilent,
		"idle 20m, nothing pending": stuckQuiet,
		"idle 20m, app#3 checks failing; won't be closed automatically: open PR":                        "stopped with app#3 checks failing",
		"its last turn ended on an API error (500 server_error computer_slept) 5m ago: stuck":           "cut off when the Mac slept",
		"its last turn ended on an API error (529 overloaded (try later)) just now ago: stuck":          "Claude was overloaded",
		"idle 20m, nothing pending; idle with 1 open todo, so it won't be closed automatically for now": stuckTodos,
	} {
		if got := StuckWords(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestOutcomeOf(t *testing.T) {
	said := func(texts ...string) transcript.Conversation {
		c := transcript.Conversation{Title: "worker"}
		for _, s := range texts {
			c.Messages = append(c.Messages, transcript.Message{Role: "assistant", Text: s})
		}
		return c
	}
	for want, c := range map[string]transcript.Conversation{
		"The new export is merged and released.": said("**The new export is merged and released.** Nothing is left.", "I've handed over to the parent and can be closed now.", "Done."),
		"Fix the login":                          {Title: "Fix the login"},
	} {
		if got := outcomeOf(c, "worker"); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
	if got := outcomeOf(said("Done."), "worker"); got != "" {
		t.Errorf("only its name is no outcome: %q", got)
	}
}
