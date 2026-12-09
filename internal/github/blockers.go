package github

import (
	"fmt"
	"os"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
)

// clearPRBlockers drops the list items' PR blockers (sessions.Blocker)
// whose PR has merged or closed: as ccs watch's state has it, else, for a
// PR it doesn't watch (someone else's), as GitHub says (PREnd, an
// ETag-conditional GET). Run after each pass.
func clearPRBlockers(now time.Time) {
	st, _ := LoadPRWatchState()
	ended := func(pr string) string {
		if p := st.PRs[pr]; p != nil {
			if p.State == "open" {
				return ""
			}
			return p.State
		}
		e, _, err := PREnd(pr)
		if err != nil || e == "open" {
			return ""
		}
		return e
	}
	if err := sessions.ClearPRBlockers(ended, now); err != nil {
		fmt.Fprintln(os.Stderr, "ccs watch: list blockers:", err)
		state.LogActivity("list blockers: %v", err)
	}
}
