package github

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	mergeA = "https://github.com/o/r/pull/1"
	mergeB = "https://github.com/o/r/pull/2"
	mergeC = "https://github.com/o/r/pull/3"
	mergeD = "https://github.com/o/other/pull/4"
)

// fakeHub stands in for GitHub and gh: PRs by address, every merge run, and
// how many ran at once in one repo and in all.
type fakeHub struct {
	sync.Mutex
	prs         map[string]PRInfo
	ran         [][]string
	fail        map[string]error // gh's error for a PR
	mergesFail  map[string]bool  // and the PR merges all the same
	looks       map[string]int
	onLook      func(u string, n int, p *PRInfo) // changes a PR as it's asked about the nth time
	onMerge     func(u string)
	hold        chan struct{} // merges wait on it when set
	now, most   int
	repo        map[string]int
	mostPerRepo int
}

func ready(head string) PRInfo {
	return PRInfo{State: "OPEN", MergeState: "CLEAN", Title: "made-up change " + head, Head: head, BaseRef: "main"}
}

func newFakeHub(t *testing.T) *fakeHub {
	t.Helper()
	claimEnv(t)
	h := &fakeHub{fail: map[string]error{}, mergesFail: map[string]bool{}, looks: map[string]int{}, repo: map[string]int{},
		prs: map[string]PRInfo{mergeA: ready("aaa"), mergeB: ready("bbb"), mergeC: ready("ccc"), mergeD: ready("ddd")}}
	oldLook, oldGH, oldSettings, oldEnd, oldSend := MergeLookup, PRActGH, mergeSettings, PREnd, SendPRNotice
	oldEvery, oldFor, oldErr := mergeCheckEvery, mergeCheckFor, mergeErrFor
	mergeCheckEvery, mergeCheckFor, mergeErrFor = time.Millisecond, 50*time.Millisecond, 50*time.Millisecond
	MergeLookup = func(urls []string) (map[string]PRInfo, error) {
		h.Lock()
		defer h.Unlock()
		out := map[string]PRInfo{}
		for _, u := range urls {
			p, ok := h.prs[u]
			if !ok {
				continue
			}
			h.looks[u]++
			if h.onLook != nil {
				h.onLook(u, h.looks[u], &p)
				h.prs[u] = p
			}
			out[u] = p
		}
		return out, nil
	}
	PRActGH = func(args ...string) ([]byte, error) {
		u := args[2]
		h.Lock()
		h.ran = append(h.ran, args)
		h.now++
		h.repo[RepoOf(u)]++
		h.most, h.mostPerRepo = max(h.most, h.now), max(h.mostPerRepo, h.repo[RepoOf(u)])
		hold, onMerge, err := h.hold, h.onMerge, h.fail[u]
		h.Unlock()
		if onMerge != nil {
			onMerge(u)
		}
		if hold != nil {
			<-hold
		}
		h.Lock()
		defer h.Unlock()
		h.now--
		h.repo[RepoOf(u)]--
		if err == nil || h.mergesFail[u] {
			p := h.prs[u]
			p.State = "MERGED"
			h.prs[u] = p
		}
		return nil, err
	}
	mergeSettings = func(string) (RepoMerges, error) { return RepoMerges{Merge: true, Squash: true}, nil }
	PREnd = func(u string) (string, string, error) {
		h.Lock()
		defer h.Unlock()
		return strings.ToLower(h.prs[u].State), "", nil
	}
	SendPRNotice = func(PRClaim, string) error { return nil }
	t.Cleanup(func() {
		MergeLookup, PRActGH, mergeSettings, PREnd, SendPRNotice = oldLook, oldGH, oldSettings, oldEnd, oldSend
		mergeCheckEvery, mergeCheckFor, mergeErrFor = oldEvery, oldFor, oldErr
	})
	return h
}

func (h *fakeHub) merged() []string {
	h.Lock()
	defer h.Unlock()
	var out []string
	for _, a := range h.ran {
		out = append(out, a[2])
	}
	return out
}

func after(t *testing.T, pr string, needs ...string) {
	t.Helper()
	if err := WithDepends(func(d *DependsFile) bool {
		if d.Depends == nil {
			d.Depends = map[string]*PRDepend{}
		}
		d.Depends[pr] = &PRDepend{After: needs, At: time.Now()}
		return true
	}); err != nil {
		t.Fatal(err)
	}
}

func finish(t *testing.T, r *MergeRun) map[string]MergeProgress {
	t.Helper()
	select {
	case <-r.Done():
	case <-time.After(20 * time.Second):
		t.Fatalf("the run never ended: %+v", r.Progress())
	}
	out := map[string]MergeProgress{}
	for _, p := range r.Progress() {
		out[p.URL] = p
	}
	return out
}

func leftOut(p MergePlan) map[string]string {
	out := map[string]string{}
	for _, l := range p.Left {
		out[l.URL] = l.Why
	}
	return out
}

func planned(p MergePlan) []string {
	var out []string
	for _, i := range p.PRs {
		out = append(out, i.URL)
	}
	return out
}

func TestMergesOnlyEverByMergeCommitAtTheListedHead(t *testing.T) {
	h := newFakeHub(t)
	res := finish(t, StartMerges(PlanMerges([]string{mergeA, mergeB, mergeC, mergeD}), 4))
	for u, p := range res {
		if p.State != MergeMerged || p.Info.State != "MERGED" {
			t.Errorf("%s: %+v", u, p)
		}
	}
	if len(h.ran) != 4 {
		t.Fatalf("each merged once: %v", h.ran)
	}
	for _, args := range h.ran {
		if want := []string{"pr", "merge", args[2], "--merge", "--match-head-commit", h.prs[args[2]].Head}; !slices.Equal(args, want) {
			t.Errorf("ran %v, want %v", args, want)
		}
		for _, a := range args {
			if a == "--squash" || a == "--rebase" || a == "--auto" || a == "--admin" {
				t.Errorf("never %s: %v", a, args)
			}
		}
	}
	if h.mostPerRepo != 1 {
		t.Errorf("%d merges at once in one repo", h.mostPerRepo)
	}
	if got := slices.DeleteFunc(h.merged(), func(u string) bool { return u == mergeD }); !slices.Equal(got, []string{mergeA, mergeB, mergeC}) {
		t.Errorf("a repo's PRs go in the plan's order: %v", got)
	}
}

func TestMergesAtMostMaxAtOnce(t *testing.T) {
	h := newFakeHub(t)
	urls := []string{mergeA, mergeD}
	for _, repo := range []string{"x", "y", "z"} {
		u := "https://github.com/o/" + repo + "/pull/1"
		h.prs[u] = ready(repo)
		urls = append(urls, u)
	}
	h.hold = make(chan struct{})
	started := make(chan string, len(urls))
	h.onMerge = func(u string) { started <- u }
	r := StartMerges(PlanMerges(urls), 2)
	<-started
	<-started // two repos at once
	close(h.hold)
	finish(t, r)
	if h.most != 2 {
		t.Errorf("%d merges at once, want 2", h.most)
	}
}

func TestPlanLeavesOutWhatCannotMerge(t *testing.T) {
	h := newFakeHub(t)
	h.prs[mergeA] = PRInfo{State: "OPEN", MergeState: "BLOCKED", Review: "REVIEW_REQUIRED", Head: "aaa", BaseRef: "main"}
	h.prs[mergeB] = PRInfo{State: "MERGED", Head: "bbb", BaseRef: "main"}
	delete(h.prs, mergeC)
	mergeSettings = func(u string) (RepoMerges, error) {
		return RepoMerges{Merge: RepoOf(u) != "o/other", Squash: true}, nil
	}
	p := PlanMerges([]string{mergeA, mergeB, mergeC, mergeD})
	left := leftOut(p)
	if len(p.PRs) != 0 || len(left) != 4 {
		t.Fatalf("all left out: %+v", p)
	}
	for u, want := range map[string]string{mergeA: "review required", mergeB: "merged", mergeC: "couldn't ask GitHub", mergeD: "o/other doesn't allow merge commits"} {
		if !strings.Contains(left[u], want) {
			t.Errorf("%s left out for %q, want %q", u, left[u], want)
		}
	}
	mergeSettings = func(string) (RepoMerges, error) { return RepoMerges{}, errors.New("can't see the settings") }
	if p := PlanMerges([]string{mergeD}); len(p.PRs) != 1 {
		t.Errorf("settings that can't be read don't leave it out: %+v", p)
	}
}

func TestPlanWaitsForMergeability(t *testing.T) {
	h := newFakeHub(t)
	h.onLook = func(u string, n int, p *PRInfo) {
		p.MergeState = "UNKNOWN"
		if n >= 3 && u == mergeA {
			p.MergeState = "CLEAN"
		}
	}
	p := PlanMerges([]string{mergeA, mergeB})
	if !slices.Equal(planned(p), []string{mergeA}) || !strings.Contains(leftOut(p)[mergeB], "github is checking it") {
		t.Errorf("waits briefly, then leaves it out: %+v", p)
	}
}

func TestPlanFollowsCcsDepends(t *testing.T) {
	newFakeHub(t)
	after(t, mergeA, mergeD) // listed first, merges after one in another repo
	after(t, mergeB, "https://github.com/o/elsewhere/pull/9")
	after(t, mergeC, mergeB) // and so must wait on one left out
	p := PlanMerges([]string{mergeA, mergeB, mergeC, mergeD})
	if !slices.Equal(planned(p), []string{mergeD, mergeA}) || !slices.Equal(p.PRs[1].After, []string{mergeD}) {
		t.Errorf("order: %+v", p.PRs)
	}
	left := leftOut(p)
	if !strings.Contains(left[mergeB], "after elsewhere#9") || !strings.Contains(left[mergeC], "after r#2") {
		t.Errorf("left out: %v", left)
	}
}

func TestDependentMergesOnlyOnceItsPrerequisiteHas(t *testing.T) {
	h := newFakeHub(t)
	after(t, mergeA, mergeD)
	var early bool
	h.onMerge = func(u string) {
		h.Lock()
		defer h.Unlock()
		early = early || u == mergeA && h.prs[mergeD].State != "MERGED"
	}
	res := finish(t, StartMerges(PlanMerges([]string{mergeA, mergeD}), 4))
	if early || !slices.Equal(h.merged(), []string{mergeD, mergeA}) || res[mergeA].State != MergeMerged {
		t.Errorf("early %v, merged %v, %+v", early, h.merged(), res[mergeA])
	}

	h = newFakeHub(t)
	after(t, mergeA, mergeD)
	h.fail[mergeD] = errors.New("refused")
	res = finish(t, StartMerges(PlanMerges([]string{mergeA, mergeD, mergeB}), 4))
	if res[mergeD].State != MergeFailed || res[mergeA].State != MergeSkipped || !strings.Contains(res[mergeA].Why, "other#4 didn't merge") || res[mergeB].State != MergeMerged {
		t.Errorf("what waited on a failure is skipped, the rest merges: %+v", res)
	}
}

func TestMergeSkipsWhatChangedSinceItWasListed(t *testing.T) {
	for _, c := range []struct {
		name, want string
		change     func(p *PRInfo)
	}{
		{"head moved", "new commits", func(p *PRInfo) { p.Head = "zzz" }},
		{"base changed", "now merges into release", func(p *PRInfo) { p.BaseRef = "release" }},
		{"no longer ready", "no longer ready: checks failing", func(p *PRInfo) { p.MergeState, p.Checks = "BLOCKED", "FAILURE" }},
		{"closed", "already closed", func(p *PRInfo) { p.State = "CLOSED" }},
		{"mergeability unknown", "hadn't worked out", func(p *PRInfo) { p.MergeState = "UNKNOWN" }},
	} {
		h := newFakeHub(t)
		plan := PlanMerges([]string{mergeA, mergeB})
		p := h.prs[mergeA]
		c.change(&p)
		h.prs[mergeA] = p
		res := finish(t, StartMerges(plan, 4))
		if res[mergeA].State != MergeSkipped || !strings.Contains(res[mergeA].Why, c.want) {
			t.Errorf("%s: %+v", c.name, res[mergeA])
		}
		if !slices.Equal(h.merged(), []string{mergeB}) {
			t.Errorf("%s: only the other merges: %v", c.name, h.merged())
		}
	}
}

func TestOneFailureDoesNotStopTheRest(t *testing.T) {
	h := newFakeHub(t)
	h.fail[mergeA] = errors.New("exit status 1: not mergeable")
	res := finish(t, StartMerges(PlanMerges([]string{mergeA, mergeB, mergeC}), 4))
	if res[mergeA].State != MergeFailed || !strings.Contains(res[mergeA].Why, "not mergeable") || res[mergeB].State != MergeMerged || res[mergeC].State != MergeMerged {
		t.Errorf("%+v", res)
	}
}

func TestMergeBelievesGitHubNotGh(t *testing.T) {
	h := newFakeHub(t)
	h.fail[mergeA], h.mergesFail[mergeA] = errors.New("timed out"), true // it went through all the same
	res := finish(t, StartMerges(PlanMerges([]string{mergeA}), 4))
	if res[mergeA].State != MergeMerged {
		t.Errorf("GitHub says merged: %+v", res[mergeA])
	}

	h = newFakeHub(t)
	plan := PlanMerges([]string{mergeA})
	h.onLook = func(u string, n int, p *PRInfo) { p.State = "OPEN" }
	res = finish(t, StartMerges(plan, 4))
	if res[mergeA].State != MergeFailed || !strings.Contains(res[mergeA].Why, "still shows it open") {
		t.Errorf("not called merged while it's open: %+v", res[mergeA])
	}
}

// gh giving up says nothing about GitHub: ccs keeps asking for a while, and
// says so when it never got an answer. A refusal is asked about once.
func TestMergeThatLandsAfterGhGaveUp(t *testing.T) {
	h := newFakeHub(t)
	h.fail[mergeA] = errors.New("exit status 1: HTTP 502")
	plan := PlanMerges([]string{mergeA})
	h.Lock()
	h.onLook = func(u string, n int, p *PRInfo) {
		if len(h.ran) > 0 && n > 5 {
			p.State = "MERGED"
		}
	}
	h.Unlock()
	if res := finish(t, StartMerges(plan, 4)); res[mergeA].State != MergeMerged {
		t.Errorf("it merged a moment later: %+v", res[mergeA])
	}

	h = newFakeHub(t)
	h.fail[mergeA] = errors.New("timed out")
	plan = PlanMerges([]string{mergeA})
	h.onMerge = func(u string) { // GitHub can't be reached from here on
		h.Lock()
		delete(h.prs, u)
		h.Unlock()
	}
	if res := finish(t, StartMerges(plan, 4)); res[mergeA].State != MergeFailed || !strings.Contains(res[mergeA].Why, "timed out; GitHub couldn't be asked whether it merged") {
		t.Errorf("not known: %+v", res[mergeA])
	}

	h = newFakeHub(t)
	h.fail[mergeA] = errors.New("exit status 1: not mergeable")
	finish(t, StartMerges(PlanMerges([]string{mergeA}), 4))
	if h.looks[mergeA] != 3 { // the plan, the recheck, and once after gh
		t.Errorf("a refusal is asked about once: %d looks", h.looks[mergeA])
	}
}

func TestMergeIntoAQueueIsQueuedNotMergedOrFailed(t *testing.T) {
	h := newFakeHub(t)
	after(t, mergeB, mergeA)
	plan := PlanMerges([]string{mergeA, mergeB})
	h.onLook = func(u string, n int, p *PRInfo) {
		if p.State == "MERGED" { // the queue took it
			p.State, p.Queued, p.HasQueue = "OPEN", true, true
		}
	}
	res := finish(t, StartMerges(plan, 4))
	if res[mergeA].State != MergeInQueue || !res[mergeA].State.Ended() {
		t.Errorf("it's queued to merge: %+v", res[mergeA])
	}
	if res[mergeB].State != MergeSkipped || !strings.Contains(res[mergeB].Why, "only queued to merge") {
		t.Errorf("one that must merge after it isn't merged before it: %+v", res[mergeB])
	}
	if again := PlanMerges([]string{mergeA}); len(again.PRs) != 0 || len(again.Left) != 1 || !strings.Contains(again.Left[0].Why, QueuedToMerge) {
		t.Errorf("one already queued isn't merged again: %+v", again)
	}
}

func TestMergeTriesAgainOnceWhenItsBaseJustMoved(t *testing.T) {
	h := newFakeHub(t)
	h.fail[mergeA] = errors.New("GraphQL: Base branch was modified. Review and try the merge again.")
	res := finish(t, StartMerges(PlanMerges([]string{mergeA}), 4))
	if len(h.ran) != 2 || res[mergeA].State != MergeFailed {
		t.Errorf("tried twice, no more: %v %+v", h.ran, res[mergeA])
	}
}

func TestStopLeavesTheRestAlone(t *testing.T) {
	h := newFakeHub(t)
	h.hold = make(chan struct{})
	started := make(chan string, 3)
	h.onMerge = func(u string) { started <- u }
	r := StartMerges(PlanMerges([]string{mergeA, mergeB, mergeC}), 4)
	<-started
	r.Stop()
	r.Stop() // twice is once
	close(h.hold)
	res := finish(t, r)
	if res[mergeA].State != MergeMerged || !slices.Equal(h.merged(), []string{mergeA}) {
		t.Errorf("the one under way ends as it would: %+v", res[mergeA])
	}
	for _, u := range []string{mergeB, mergeC} {
		if res[u].State != MergeSkipped || !strings.Contains(res[u].Why, "stopped") {
			t.Errorf("%s: %+v", u, res[u])
		}
	}
}

func TestMergeTellsTheOwningSessions(t *testing.T) {
	h := newFakeHub(t)
	var told []string
	SendPRNotice = func(c PRClaim, text string) error { told = append(told, c.Name+": "+text); return nil }
	if _, err := Claim(mergeA, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	res := finish(t, StartMerges(PlanMerges([]string{mergeA}), 4))
	if len(h.ran) != 1 || len(told) != 1 || !strings.HasPrefix(told[0], "alpha: The user merged "+mergeA+" from ccs.") || !slices.Equal(res[mergeA].Told, []string{"alpha"}) {
		t.Errorf("told %q, %+v", told, res[mergeA])
	}
}
