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

func TestSharedBoardRejectsPartialDetails(t *testing.T) {
	for _, failure := range []string{"details", "reviews"} {
		t.Run(failure, func(t *testing.T) {
			g := watchWorld(t)
			now := time.Now().UTC().Truncate(time.Second)
			a := &fakePR{repo: "o/widget", number: 1, state: "open", head: "h1", mergeable: "clean"}
			b := &fakePR{repo: "o/tool", number: 2, state: "open", head: "h2", mergeable: "clean", reviews: [][2]string{{"reader", "APPROVED"}}, reviewOn: []string{"h2"}, decision: "REVIEW_REQUIRED"}
			green(a)
			green(b)
			g.prs = []*fakePR{a, b}
			check := func(at time.Time, stale bool) {
				t.Helper()
				rep, err := PRsList("me", "", false, at)
				if err != nil {
					t.Fatal(err)
				}
				if len(rep.PRs) != 2 || rep.Stale != stale || !rep.Updated.Equal(now) {
					t.Errorf("rows=%d stale=%t updated=%v, want both rows, stale=%t from %v", len(rep.PRs), rep.Stale, rep.Updated, stale, now)
				}
				for _, r := range rep.PRs {
					if r.PR == b.url() && r.Group == "ready" {
						t.Error("incomplete review lookup promoted a PR to ready")
					}
				}
			}
			check(now, false)
			b.failDetails, b.threadsFail = failure == "details", failure == "reviews"
			check(now.Add(prsFresh+time.Minute), true)
			check(now.Add(prsFresh+2*time.Minute), true)
			if len(g.searchOwners) != 2 {
				t.Errorf("searches: %v", g.searchOwners)
			}
			b.failDetails, b.threadsFail = false, false
			g.prs = nil
			recovered, err := PRsList("me", "", false, now.Add(2*prsFresh+2*time.Minute))
			if err != nil || len(recovered.PRs) != 0 || recovered.Stale {
				t.Errorf("valid empty refresh: %v %+v", err, recovered)
			}
		})
	}
}

func TestSharedBoardWithoutGoodSnapshot(t *testing.T) {
	g := watchWorld(t)
	b := &fakePR{repo: "o/tool", number: 2, state: "open", head: "h2", failDetails: true}
	g.prs = []*fakePR{b}
	now := time.Now()
	for i := range 2 {
		if rep, err := PRsList("me", "", false, now.Add(time.Duration(i)*time.Second)); err == nil {
			t.Fatalf("unknown board looks empty: %+v", rep)
		}
	}
	if len(g.searchOwners) != 1 {
		t.Fatalf("retried an incomplete result: %v", g.searchOwners)
	}
}

func TestSharedBoardHonoursEndedDetailsAndOwnerScope(t *testing.T) {
	g := watchWorld(t)
	now := time.Now().UTC().Truncate(time.Second)
	closed := &fakePR{repo: "o/tool", number: 2, state: "closed", head: "h2", mergeable: "clean"}
	external := &fakePR{repo: "other/repo", number: 3, state: "open", head: "h3", mergeable: "clean"}
	draft := &fakePR{repo: "o/example", number: 1, state: "open", head: "h1", draft: true, threadsFail: true}
	pendingPR := &fakePR{repo: "o/open", number: 4, state: "open", head: "h4", threadsFail: true}
	pending(pendingPR)
	g.prs = []*fakePR{closed, external, draft, pendingPR}
	g.staleOpen, g.byOwner = closed.url(), true
	writeWatchState(t, now.Add(-2*watchTrust))
	for i := range 2 {
		at := now.Add(time.Duration(i) * time.Second)
		list, err := PRsList("me", "o", false, at)
		if err != nil || list.Stale || len(list.PRs) != 2 {
			t.Errorf("fresh owner list: err=%v stale=%t rows=%d", err, list.Stale, len(list.PRs))
		}
		b, err := BoardPRs(at)
		if err != nil {
			t.Fatal(err)
		}
		have := map[string]bool{}
		for _, r := range b.PRs {
			have[r.PR] = r.Outside
		}
		if len(have) != 3 || !have[external.url()] || have[draft.url()] || have[pendingPR.url()] {
			t.Errorf("wrong board: %v", have)
		}
		if _, ok := have[closed.url()]; ok {
			t.Error("search brought a closed PR back")
		}
	}
}
