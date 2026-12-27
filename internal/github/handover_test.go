package github

import (
	"slices"
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/sessions"
)

// A handover moves the closed session's claims to its parent, as a claim run
// there would record them, and drops the closed session's; a claim of a
// session that isn't running goes with it (one owner per PR), and PRs the
// closed session didn't claim aren't touched.
func TestMoveClaimsToTheParent(t *testing.T) {
	claimEnv(t)
	old := LiveNamed
	t.Cleanup(func() { LiveNamed = old })
	LiveNamed = func(name string) []PRClaim {
		if name == "lead" {
			return []PRClaim{{Session: "s-lead", Name: "lead", PID: 4242, ProcStart: "Tue Nov  3 08:00:00 2026"}}
		}
		return nil
	}
	if sessions.MoveClaims == nil {
		t.Fatal("the github package sets sessions.MoveClaims")
	}
	WithClaims(func(c *ClaimsFile) bool {
		c.Claims[claimA] = []PRClaim{{Session: "s-worker", Name: "worker"}, {Session: "s-other", Name: "other"}}
		c.Claims[claimB] = []PRClaim{{Session: "s-worker", Name: "worker"}}
		c.Claims[claimC] = []PRClaim{{Session: "s-other", Name: "other"}}
		return true
	})
	moved, err := sessions.MoveClaims("s-worker", "lead")
	if err != nil || !slices.Equal(moved, []string{claimA, claimB}) {
		t.Fatalf("moved %v: %v", moved, err)
	}
	c := LoadClaims().Claims
	names := func(pr string) []string {
		var out []string
		for _, x := range c[pr] {
			out = append(out, x.Name)
		}
		return out
	}
	if got := names(claimA); !slices.Equal(got, []string{"lead"}) {
		t.Errorf("A: worker's claim goes to lead, other's stopped session's with it: %v", got)
	}
	if got := names(claimB); !slices.Equal(got, []string{"lead"}) || c[claimB][0].Session != "s-lead" || c[claimB][0].PID != 4242 {
		t.Errorf("B: lead owns it now: %+v", c[claimB])
	}
	if got := names(claimC); !slices.Equal(got, []string{"other"}) {
		t.Errorf("C isn't touched: %v", got)
	}
	if _, err := MoveClaims("s-worker", "nobody"); err == nil {
		t.Error("a parent that isn't running is refused")
	}
}

func TestMoveClaimsReportsAnUnmovedPR(t *testing.T) {
	claimEnv(t)
	old := LiveNamed
	t.Cleanup(func() { LiveNamed = old })
	requests := 0
	LiveNamed = func(name string) []PRClaim {
		if name != "lead" {
			return nil
		}
		requests++
		if requests > 2 {
			return nil
		}
		return []PRClaim{{Session: "s-lead", Name: "lead", PID: 4242}}
	}
	if err := WithClaims(func(c *ClaimsFile) bool {
		for _, pr := range []string{claimA, claimB} {
			c.Claims[pr] = []PRClaim{{Session: "s-worker", Name: "worker"}}
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	moved, err := MoveClaims("s-worker", "lead")
	if len(moved) != 1 || err == nil || !strings.Contains(err.Error(), claimB) {
		t.Fatalf("missing failure: moved %v, err %v", moved, err)
	}
	c := LoadClaims().Claims
	if len(c[claimA]) != 1 || c[claimA][0].Session != "s-lead" || len(c[claimB]) != 1 || c[claimB][0].Session != "s-worker" {
		t.Errorf("wrong partial transfer: %+v", c)
	}
}
