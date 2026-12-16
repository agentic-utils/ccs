package github

import (
	"testing"
	"time"
)

// ccs prs's rows carry each PR's record as the list's PRInfo and when it
// was opened, so the all-PRs popup shows and acts on them without asking
// GitHub; JSON leaves the record out.
func TestPRsListRowsCarryTheirRecord(t *testing.T) {
	claimEnv(t)
	now := time.Now()
	writeWatchState(t, now.Add(-time.Minute),
		&WatchedPR{URL: claimA, Repo: "o/r", Number: 1, Title: "made-up change", State: "open", Checks: "success", Review: "approved", CreatedAt: "2026-12-01T10:00:00Z"},
	)
	rep, err := PRsList("me", "o", false, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.PRs) != 1 {
		t.Fatalf("rows: %+v", rep.PRs)
	}
	r := rep.PRs[0]
	if r.CreatedAt != "2026-12-01T10:00:00Z" {
		t.Errorf("when it was opened: %q", r.CreatedAt)
	}
	if r.Info.State != "OPEN" || r.Info.Title != "made-up change" || r.Info.Watched == nil || r.Info.Read.IsZero() {
		t.Errorf("its record, with a read time: %+v", r.Info)
	}
}
