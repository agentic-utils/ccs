package tui

import (
	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/decisions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// readDecisions brings the decisions record up to date. Stubbed in tests.
var readDecisions = decisions.Read

// readRecordsCmd brings the records made from transcripts up to date, the
// decisions and what each session used, off the UI goroutine with each
// scheduled scan. One after the other: each has readers of its own.
func readRecordsCmd() tea.Msg {
	defer transcript.RecoverWorker()
	keepUsage(nil)
	keepDecisions(nil)
	return nil
}

// keepDecisions reads what the transcripts gained since the last run, from
// the list and from ccs watch, whichever gets there first.
func keepDecisions(stop func() bool) {
	r, err := readDecisions(stop)
	switch {
	case err != nil:
		state.LogActivity("decisions: %v", err)
	case r.First && r.Added > 0:
		state.LogActivity("decisions: %d past ones found in %d transcripts in %.1fs", r.Added, r.Files, r.Took.Seconds())
	}
}
