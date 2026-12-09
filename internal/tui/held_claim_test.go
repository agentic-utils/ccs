package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
)

// stubClaim makes claimHold take the hold (holdsNow true from then on).
func stubClaim(t *testing.T) {
	t.Helper()
	oldClaim, oldHolds := claimHold, holdsNow
	holds := false
	claimHold = func() { holds = true }
	holdsNow = func() bool { return holds }
	t.Cleanup(func() { claimHold, holdsNow = oldClaim, oldHolds })
}

// After a restart (an update), a question the old ccs held is handed back
// and comes to this one only when its hook dials again, a second or more
// after this ccs takes the hold. Meanwhile the pane waits for it with a
// neutral line rather than flash the transcript's view, asking quickly.
func TestHeldNoFlashAfterTakingTheHold(t *testing.T) {
	m, now := flashModel(t)
	var prompts []mcp.HeldPrompt
	stubHeld(t)
	stubClaim(t)
	heldPrompts = func() ([]mcp.HeldPrompt, error) { return prompts, nil }

	// The new ccs's first tick: a session already waiting (since before
	// the restart), and the hold taken in the same update.
	m.applyStats(map[string]sessions.SessionStat{"live": waiting(now.Add(-time.Minute), "input needed")})
	cmd := m.heldCmd()
	if cmd == nil || m.holdTaken.IsZero() {
		t.Fatal("the first ask takes the hold and notes when")
	}
	m.applyHeld(cmd().(heldMsg)) // the hook hasn't dialled yet: nothing held

	*now = now.Add(heldGrace + 500*time.Millisecond) // past heldGrace, within heldClaimGrace
	if fallbackShown(m) || !strings.Contains(strip2(m.View()), "waiting on you…") {
		t.Fatalf("just after taking the hold, a neutral line stands in for the transcript's view:\n%s", strip2(m.View()))
	}
	if !m.heldDue() {
		t.Error("while handed-back prompts are on their way, asks come every heldQuick")
	}

	prompts = []mcp.HeldPrompt{fruitHeld()} // its hook dialled again
	m.applyHeld(heldMsg{prompts: prompts})
	if !heldShown(m) || fallbackShown(m) {
		t.Fatalf("held again, only the held menu shows:\n%s", strip2(m.View()))
	}
}

// A question nothing hands back (no hook for it) still shows from the
// transcript once heldClaimGrace has passed.
func TestHeldClaimGraceEnds(t *testing.T) {
	m, now := flashModel(t)
	stubHeld(t)
	stubClaim(t)
	m.applyStats(map[string]sessions.SessionStat{"live": waiting(now.Add(-time.Minute), "input needed")})
	if cmd := m.heldCmd(); cmd != nil {
		m.applyHeld(cmd().(heldMsg))
	}
	held := m.holdTaken
	m.heldAt = time.Time{}
	m.heldCmd() // already holding: not taken again
	if !m.holdTaken.Equal(held) {
		t.Error("only taking the hold moves holdTaken")
	}
	*now = now.Add(heldClaimGrace)
	if !fallbackShown(m) {
		t.Fatalf("past heldClaimGrace, a question nothing holds shows from the transcript:\n%s", strip2(m.View()))
	}
	if m.heldDue() {
		t.Error("past heldClaimGrace, asks go back to heldEvery")
	}
}
