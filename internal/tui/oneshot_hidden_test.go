package tui

import (
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// A hidden one-shot run writes lines while it works: each one reaches the
// list through the live tick, which mustn't put its row back.
func TestHiddenRunStaysHiddenAsItWrites(t *testing.T) {
	at := time.Now().UTC().Format(time.RFC3339)
	run := transcript.Conversation{
		SessionID: "run", Kind: transcript.KindAgy, AgyPrint: true, Spawned: true, LastTimestamp: at,
		Messages: []transcript.Message{{Role: "user", Text: "try the flux app", Ts: at}},
	}
	m := initialModel(buildItems([]transcript.Conversation{{SessionID: "lead", Title: "lead", LastTimestamp: at}, run}), "", nil)
	if len(m.filtered) != 1 {
		t.Fatalf("%d rows at first, want the lead alone", len(m.filtered))
	}
	run.Size, run.ReadAt = 10, time.Now()
	m.applyLive([]transcript.Conversation{run})
	if len(m.filtered) != 1 || m.filtered[0].conv.SessionID != "lead" {
		t.Errorf("%d rows after the run wrote a line, want the lead alone", len(m.filtered))
	}
}
