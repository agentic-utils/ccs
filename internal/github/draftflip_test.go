package github

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// A ready PR converted to draft with its head unchanged: GitHub's search can
// go on listing it as it was, isDraft and updatedAt alike. Once a read of the
// pull has seen the draft, a pass that skips the PR must keep it, so the
// watcher's state, ccs prs and triage all say draft, never ready.
func TestDraftFlipWithTheSameHeadStaysDraft(t *testing.T) {
	g := watchWorld(t)
	claimEnv(t) // after watchWorld: the state and the claims share its folder
	now := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean", updatedAt: "2026-11-03T08:00:00Z", reviews: [][2]string{{"rev", "APPROVED"}}}
	green(a)
	g.prs = []*fakePR{a}
	passEvents(t, now)
	if p := watched(t, a); !p.ready() {
		t.Fatalf("set up as ready: %+v", p)
	}
	if _, err := Claim(a.url(), false, now); err != nil {
		t.Fatal(err)
	}

	stale := false
	a.draft, a.listedDraft = true, &stale // the search hasn't seen it
	step := func(at time.Duration) []string {
		t.Helper()
		got := passEvents(t, now.Add(at))
		for i := range got {
			got[i] = strings.Fields(got[i])[0]
		}
		return got
	}
	// Settled and listed as before: skipped until its full read is due.
	step(3 * time.Minute)
	if got := step(2 * PRFullEvery); !slices.Equal(got, []string{"draft"}) {
		t.Errorf("the full read sees the draft: %v", got)
	}
	// The next pass skips it again, and the search still lists it as ready.
	if got := step(2*PRFullEvery + 3*time.Minute); len(got) != 0 {
		t.Errorf("a skipped pass says nothing: %v", got)
	}
	if p := watched(t, a); !p.Draft || p.ready() {
		t.Errorf("watcher state after a skipped pass: draft %v ready %v", p.Draft, p.ready())
	}
	rep, err := PRsList("me", "o", true, now.Add(2*PRFullEvery+3*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.PRs) != 1 || rep.PRs[0].Group != "waiting" || rep.PRs[0].Status != "draft" {
		t.Errorf("ccs prs: %+v", rep.PRs)
	}
	byOwner, _ := OpenPRsByOwner()
	if r := byOwner[OwnerKey("claude", "s-alpha")]; len(r) != 1 || r[0].Group != "waiting" || r[0].Status != "draft" {
		t.Errorf("triage: %+v", r)
	}

	// The search catches up, updatedAt unchanged: read again, nothing to say.
	a.listedDraft = nil
	if got := step(2*PRFullEvery + 6*time.Minute); len(got) != 0 {
		t.Errorf("the search catching up: %v", got)
	}
	// Marked ready again, the search still saying draft: its full read says so.
	stillDraft := true
	a.draft, a.listedDraft = false, &stillDraft
	if got := step(5 * PRFullEvery); !slices.Equal(got, []string{"ready_for_review", "ready"}) {
		t.Errorf("marked ready for review: %v", got)
	}
	if got := step(5*PRFullEvery + 3*time.Minute); len(got) != 0 {
		t.Errorf("a skipped pass after ready_for_review: %v", got)
	}
	if p := watched(t, a); p.Draft || !p.ready() {
		t.Errorf("ready again: draft %v ready %v", p.Draft, p.ready())
	}
}

// The search changing its mind on draft since the PR was read is a change,
// even with the same updatedAt.
func TestSettledUnlessTheSearchFlipsDraft(t *testing.T) {
	now := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	p := WatchedPR{URL: "https://github.com/o/r/pull/1", UpdatedAt: "2026-11-03T08:00:00Z"}
	old := &WatchedPR{State: "open", Head: "h", Checks: "failing", UpdatedAt: p.UpdatedAt, FullAt: now.Add(-time.Minute)}
	if !prSettled(old, p, now, false) {
		t.Fatal("unchanged: settled")
	}
	p.Draft = true
	if prSettled(old, p, now, false) {
		t.Error("listed as draft now, not when read: read it")
	}
	old.Draft, old.ListedDraft = true, true
	if !prSettled(old, p, now, false) {
		t.Error("listed as draft then and now: settled")
	}
	old.ListedDraft = false
	if prSettled(old, p, now, false) {
		t.Error("the search caught up with a draft the read saw: read it once")
	}
}

func watched(t *testing.T, p *fakePR) *WatchedPR {
	t.Helper()
	st, ok := LoadPRWatchState()
	if !ok || st.PRs[p.url()] == nil {
		t.Fatalf("%s not in the watcher's state", p.url())
	}
	return st.PRs[p.url()]
}
