package github

import (
	"errors"
	"slices"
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

// The all-PRs list holds every open PR of the author's: the watcher's for
// the owner it watches, then one author-wide search for the rest, shared
// by every ccs process (at most one per prsFresh), its rows saying their
// status wasn't looked up.
func TestBoardAddsPRsOutsideTheWatchersOwner(t *testing.T) {
	claimEnv(t)
	now := time.Now()
	writeWatchState(t, now.Add(-time.Minute),
		&WatchedPR{URL: claimA, Repo: "o/r", Number: 1, Title: "watched change", State: "open", Checks: "success", Review: "approved"},
	)
	searches := 0
	prev := RunGH
	RunGH = func(args ...string) ([]byte, error) {
		if len(args) < 2 || args[0] != "search" || slices.Contains(args, "--owner") {
			t.Errorf("only an author-wide search: %v", args)
			return nil, errors.New("unexpected")
		}
		searches++
		return []byte(`[
{"url":"https://github.com/o/r/pull/1","title":"watched change","number":1,"repository":{"nameWithOwner":"o/r"},"isDraft":false,"updatedAt":"2026-12-01T10:00:00Z","createdAt":"2026-12-01T09:00:00Z","closedAt":"0001-01-01T00:00:00Z"},
{"url":"https://github.com/elsewhere/tool/pull/7","title":"outside change","number":7,"repository":{"nameWithOwner":"elsewhere/tool"},"isDraft":false,"updatedAt":"2026-12-01T10:00:00Z","createdAt":"2026-12-01T09:00:00Z","closedAt":"0001-01-01T00:00:00Z"},
{"url":"https://github.com/elsewhere/tool/pull/8","title":"outside sketch","number":8,"repository":{"nameWithOwner":"elsewhere/tool"},"isDraft":true,"updatedAt":"2026-12-01T10:00:00Z","createdAt":"2026-12-01T09:00:00Z","closedAt":"0001-01-01T00:00:00Z"}
]`), nil
	}
	t.Cleanup(func() { RunGH = prev })
	b, err := BoardPRs(now)
	if err != nil {
		t.Fatal(err)
	}
	byURL := map[string]PRRow{}
	for _, r := range b.PRs {
		byURL[r.PR] = r
	}
	if len(b.PRs) != 3 {
		t.Fatalf("the watched PR once, and both outside it: %+v", b.PRs)
	}
	if r := byURL[claimA]; r.Outside || r.Info.State != "OPEN" {
		t.Errorf("the watched PR keeps the watcher's record: %+v", r)
	}
	out := byURL["https://github.com/elsewhere/tool/pull/7"]
	if !out.Outside || out.Status != OutsideStatus || out.Title != "outside change" || out.Info.State != "" || !out.Unowned {
		t.Errorf("an outside row says what it lacks: %+v", out)
	}
	if d := byURL["https://github.com/elsewhere/tool/pull/8"]; d.Status != "draft" {
		t.Errorf("an outside draft goes with the drafts: %+v", d)
	}
	if _, err := BoardPRs(now.Add(time.Minute)); err != nil || searches != 1 {
		t.Errorf("the search is shared for prsFresh: %d searches, %v", searches, err)
	}
	if _, err := BoardPRs(now.Add(prsFresh + time.Minute)); err != nil || searches != 2 {
		t.Errorf("and made again after it: %d searches, %v", searches, err)
	}
}
