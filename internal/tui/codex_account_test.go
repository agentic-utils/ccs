package tui

import (
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestAccountPickerShowsCodexIdentity(t *testing.T) {
	previous := accountOf
	t.Cleanup(func() { accountOf = previous })
	stub := sessions.Account{Agent: "codex"}
	accountOf = func(c transcript.Conversation) sessions.Account {
		if c.Kind != transcript.KindCodex || c.Plan != "" {
			t.Fatalf("using a different session identity: %q %q", c.Kind, c.Plan)
		}
		return stub
	}
	m := chatModel(t)
	m.acctOpen = true
	m.account = "claude@example.org [Team]"
	m.geminiLogin = "gemini@example.org"
	for _, readonly := range []bool{true, false} {
		m.acctReadOnly = readonly
		for _, tc := range []struct{ name, plan, want string }{
			{"codex@example.org", "plus", "codex@example.org · plus"},
			{"API key", "", "API key"},
			{sessions.Unknown, "", "not known"},
			{"", "", "not known"},
		} {
			stub.Name, stub.Plan = tc.name, tc.plan
			text := strip2(m.acctPopup())
			for _, want := range []string{"Claude " + m.account, "Codex " + tc.want, "Gemini " + m.geminiLogin} {
				if !strings.Contains(text, want) {
					t.Errorf("missing %q on account picker: %q", want, text)
				}
			}
			if tc.name != "codex@example.org" && strings.Contains(text, "codex@example.org") {
				t.Error("showed the old login")
			}
		}
	}
}
