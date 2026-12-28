package github

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestUnstableSaysWhyNotClean(t *testing.T) {
	for _, c := range []struct {
		p     PRInfo
		group int
		want  string
	}{
		{PRInfo{State: "OPEN", MergeState: "UNSTABLE", Checks: "PENDING"}, PRReady, "ready to merge · optional checks running"},
		// GitHub would merge it: ready, naming every failed check
		{PRInfo{State: "OPEN", MergeState: "UNSTABLE", Checks: "FAILURE", Failing: []string{"lint", "docs", "e2e", "size"}}, PRReady, "ready to merge; optional checks failing: lint, docs, e2e, size"},
		{PRInfo{State: "OPEN", MergeState: "UNSTABLE", Checks: "SUCCESS"}, PRReady, "ready to merge"},
	} {
		if g, why := c.p.Status(); g != c.group || why != c.want {
			t.Errorf("%+v: %d %q, want %q", c.p, g, why, c.want)
		}
	}
}

func TestUnresolvedThreadsNeedYou(t *testing.T) {
	for _, c := range []struct {
		p     PRInfo
		group int
		want  string
	}{
		{PRInfo{State: "OPEN", MergeState: "CLEAN", Checks: "SUCCESS", Unresolved: 2, Unanswered: 2}, PRFix, "2 unanswered threads"},
		{PRInfo{State: "OPEN", MergeState: "UNSTABLE", Checks: "PENDING", Unresolved: 1, Unanswered: 1}, PRFix, "1 unanswered thread"},
		{PRInfo{State: "OPEN", MergeState: "CLEAN", Checks: "SUCCESS", Unresolved: 3, Unanswered: 1}, PRFix, "3 unresolved, 1 unanswered"},
		// all answered: waiting on the reviewer to resolve them, never ready
		{PRInfo{State: "OPEN", MergeState: "CLEAN", Checks: "SUCCESS", Unresolved: 3}, PRWaiting, "3 unresolved threads, all answered"},
		{PRInfo{State: "OPEN", MergeState: "UNSTABLE", Checks: "SUCCESS", Unresolved: 1}, PRWaiting, "1 unresolved thread, answered"},
		{PRInfo{State: "OPEN", MergeState: "BLOCKED", Review: "CHANGES_REQUESTED", Unresolved: 1}, PRFix, "changes requested"},
		{PRInfo{State: "OPEN", MergeState: "BEHIND", Unresolved: 1}, PRFix, "behind its base"},
		{PRInfo{State: "OPEN", MergeState: "CLEAN", Checks: "SUCCESS", Unresolved: 1, BlockedBy: []string{prB}}, PRWaiting, "blocked: after r#2"},
		// conflicts and failing checks still say so first
		{PRInfo{State: "OPEN", MergeState: "DIRTY", Unresolved: 1}, PRFix, "conflicts"},
		{PRInfo{State: "OPEN", MergeState: "BLOCKED", Checks: "FAILURE", Failing: []string{"test"}, Unresolved: 1}, PRFix, "checks failing: test"},
		{PRInfo{State: "OPEN", Draft: true, Unresolved: 1}, PRWaiting, "draft"},
		{PRInfo{State: "OPEN", MergeState: "CLEAN", Checks: "SUCCESS"}, PRReady, "ready to merge"},
	} {
		if g, why := c.p.Status(); g != c.group || why != c.want {
			t.Errorf("%+v: %d %q, want %d %q", c.p, g, why, c.group, c.want)
		}
	}
}

func TestThreadsBeyondTheBatchAreNotClear(t *testing.T) {
	p := PRInfo{State: "OPEN", MergeState: "CLEAN", Checks: "SUCCESS", ThreadsUnread: true}
	if g, why := p.Status(); g == PRReady || !strings.Contains(why, "100 review threads") {
		t.Errorf("unread threads: never ready: %d %q", g, why)
	}
	p.Unresolved, p.Unanswered = 2, 1
	if g, why := p.Status(); g != PRFix || why != "2 unresolved, 1 unanswered" {
		t.Errorf("an unanswered one read is the reason: %d %q", g, why)
	}
	p.Unanswered = 0 // answered among the first 100, more unread: can't say all answered
	if g, why := p.Status(); g != PRWaiting || !strings.Contains(why, "100 review threads") {
		t.Errorf("answered threads read, more unread: %d %q", g, why)
	}
}

func TestNeedsReviewNeedsAThreadCount(t *testing.T) {
	zero, one := 0, 1
	p := WatchedPR{State: "open", Checks: "success", Review: "required"}
	if p.NeedsReview() {
		t.Error("threads never counted: not yet")
	}
	p.Threads, p.Unanswered = &one, map[string]int64{"T1": 7}
	if p.NeedsReview() {
		t.Error("an unanswered thread: no")
	}
	if g, why := p.status(); g != PRFix || why != "1 unanswered thread" {
		t.Errorf("ccs prs shows the unanswered thread: %d %q", g, why)
	}
	p.Unanswered = nil
	if !p.NeedsReview() {
		t.Error("an unresolved thread you've answered is the reviewer's: a review can be asked for")
	}
	if g, why := p.status(); g != PRWaiting || why != "1 unresolved thread, answered" {
		t.Errorf("ccs prs: answered threads wait on the reviewer: %d %q", g, why)
	}
	if p.Review = "approved"; p.ready() {
		t.Error("approved with a thread open, even answered: never ready")
	}
	p.Review = "required"
	if p.Threads = &zero; !p.NeedsReview() {
		t.Error("green, counted, none open: yes")
	}
	if g, why := p.status(); g != PRWaiting || why != "review required" {
		t.Errorf("ccs prs: %d %q", g, why)
	}
	p.Threads, p.Unanswered = &one, map[string]int64{"T1": 7}
	if g, why := p.status(); g != PRFix || why != "1 unanswered thread" {
		t.Errorf("ccs prs shows the threads: %d %q", g, why)
	}
	two := 2
	p.Threads = &two
	if g, why := p.status(); g != PRFix || why != "2 unresolved, 1 unanswered" {
		t.Errorf("ccs prs counts both: %d %q", g, why)
	}
}

// The batch lookup reads each unresolved thread's last author and judges it
// answered as the watcher does: the gh viewer, or a --self-logins the
// watcher saved.
func TestGhPRBatchCountsUnansweredThreads(t *testing.T) {
	oldSelves := threadSelves
	t.Cleanup(func() { threadSelves = oldSelves })
	threadSelves = map[string]bool{}
	SavePRWatchState(PRWatchState{PRs: map[string]*WatchedPR{}, SelfLogins: []string{"helper-bot"}})
	t.Cleanup(func() { os.Remove(PRWatchStatePath()) })
	dir := t.TempDir()
	gh := filepath.Join(dir, "gh")
	thread := func(resolved bool, by string) string {
		return fmt.Sprintf(`{"isResolved":%t,"comments":{"nodes":[{"author":{"login":%q}}]}}`, resolved, by)
	}
	nodes := func(ts ...string) string {
		return fmt.Sprintf(`{"totalCount":%d,"nodes":[%s]}`, len(ts), strings.Join(ts, ","))
	}
	pr := func(n int, threads string) string {
		return fmt.Sprintf(`{"pullRequest":{"number":%d,"title":"t","state":"OPEN","isDraft":false,"mergeStateStatus":"CLEAN","reviewDecision":"REVIEW_REQUIRED","reviewThreads":%s,"commits":{"nodes":[]}}}`, n, threads)
	}
	body := fmt.Sprintf(`{"data":{"viewer":{"login":"Me"},"p0":%s,"p1":%s}}`,
		pr(1, nodes(thread(false, "me"), thread(false, "helper-bot"), thread(true, "reviewer"))),
		pr(2, nodes(thread(false, "me"), thread(false, "reviewer"), thread(false, "reviewer"))))
	os.WriteFile(filepath.Join(dir, "body.json"), []byte(body), 0o644)
	// The first query leaves out the last comments (they price each PR at
	// ~100 nodes); only PRs with an unresolved thread are asked again with
	// them. The fake answers the lean one without comments.
	os.WriteFile(filepath.Join(dir, "lean.json"), []byte(strings.ReplaceAll(body, `"comments"`, `"x"`)), 0o644)
	calls := filepath.Join(dir, "calls")
	os.WriteFile(gh, []byte(`#!/bin/sh
case "$*" in *'viewer{login}'*) ;; *) exit 3;; esac
case "$*" in
*'comments(last:1){nodes{author{login}}}'*) echo full >> '`+calls+`'; cat '`+filepath.Join(dir, "body.json")+`' ;;
*) echo lean >> '`+calls+`'; cat '`+filepath.Join(dir, "lean.json")+`' ;;
esac
`), 0o755)
	got, err := QueryPRs(gh, []string{prA, prB})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(calls); string(b) != "lean\nfull\n" {
		t.Errorf("a lean query, then one with comments for the PRs with unresolved threads: %q", b)
	}
	if a := got[prA]; a.Unresolved != 2 || a.Unanswered != 0 {
		t.Errorf("answered by the viewer and a saved self login: %+v", a)
	} else if g, why := a.Status(); g != PRWaiting || why != "2 unresolved threads, all answered" {
		t.Errorf("all answered waits on the reviewer: %d %q", g, why)
	}
	if b := got[prB]; b.Unresolved != 3 || b.Unanswered != 2 {
		t.Errorf("a reviewer's last comment is unanswered: %+v", b)
	} else if g, why := b.Status(); g != PRFix || why != "3 unresolved, 2 unanswered" {
		t.Errorf("unanswered needs you: %d %q", g, why)
	}
}

func TestWatchDefaultsToTheGhUserInEveryOwner(t *testing.T) {
	old, oldRun := Login, RunGH
	t.Cleanup(func() { Login, RunGH = old, oldRun })
	Login = func() (string, error) { return "someone", nil }
	a := ""
	if err := defaultAuthor(&a); err != nil || a != "someone" {
		t.Errorf("author defaults to the gh user: %q %v", a, err)
	}
	a = "given"
	if defaultAuthor(&a); a != "given" {
		t.Errorf("--author wins: %q", a)
	}
	Login = func() (string, error) { return "", errors.New("not logged in") }
	a = ""
	if err := defaultAuthor(&a); err == nil {
		t.Error("no gh user: accepted")
	}
	var args []string
	RunGH = func(a ...string) ([]byte, error) { args = a; return []byte("[]"), nil }
	searchPRs("someone", "", "--state", "open")
	if slices.Contains(args, "--owner") {
		t.Errorf("no owner searches every owner: %v", args)
	}
	searchPRs("someone", "o", "--state", "open")
	if i := slices.Index(args, "--owner"); i < 0 || args[i+1] != "o" {
		t.Errorf("--owner o: %v", args)
	}
	calls := 0
	RunGH = func(a ...string) ([]byte, error) { args = a; calls++; return []byte("[]"), nil }
	searchPRs("someone", "b,A", "--state", "open")
	if want := []string{"search", "prs", "--author", "someone", "--owner", "a", "--owner", "b"}; calls != 1 || !slices.Equal(args[:len(want)], want) {
		t.Errorf("several owners: one search with each --owner: %d calls, %v", calls, args)
	}
}

func TestSearchOpenPRsExcludesArchivedBeforeLimit(t *testing.T) {
	old := RunGH
	defer func() { RunGH = old }()
	const active = "https://github.com/example/active/pull/1"
	const archived = "https://github.com/example/archived/pull/2"
	RunGH = func(args ...string) ([]byte, error) {
		if slices.Contains(args, "--merged-at") {
			if slices.Contains(args, "--archived=false") {
				return []byte("[]"), nil
			}
			return []byte(`[{"url":"` + archived + `","closedAt":"2025-02-01T00:00:00Z"}]`), nil
		}
		if !slices.Contains(args, "--archived=false") {
			return []byte(`[{"url":"` + archived + `"}]`), nil
		}
		return []byte(`[{"url":"` + active + `"}]`), nil
	}
	for _, owner := range []string{"", "example"} {
		got, err := searchOpenPRs("someone", owner)
		if err != nil || len(got) != 1 || got[0].URL != active {
			t.Fatalf("open owner %q: %v, %v", owner, got, err)
		}
	}
	got, err := searchPRs("someone", "", "--merged-at", ">=2025-01-01")
	if err != nil || len(got) != 1 || got[0].URL != archived || got[0].MergedAt == "" {
		t.Fatalf("merged history: %v, %v", got, err)
	}
}

func TestRemovedReviewFlagsSayWhereReviewsWent(t *testing.T) {
	for _, args := range [][]string{{"--review"}, {"--once", "-review-channel=C1"}, {"--dry-run"}, {"--review-hook", "x"}} {
		if got := RunWatch(args); got != 2 {
			t.Errorf("%v: exit %d, want 2 before anything runs", args, got)
		}
	}
}

// A fake gh answering one PR and failing another the way GitHub does: the
// data for the rest, an error for that field, and a non-zero exit.
func TestGhPRBatchReadsPartialAnswers(t *testing.T) {
	dir := t.TempDir()
	gh := filepath.Join(dir, "gh")
	os.WriteFile(gh, []byte(`#!/bin/sh
case "$*" in *'repository(owner:"o",name:"r"){pullRequest(number:1)'*) ;; *) exit 3;; esac
echo '{"data":{"p0":{"pullRequest":{"number":1,"title":"t","state":"OPEN","isDraft":false,"mergeStateStatus":"BLOCKED","reviewDecision":"APPROVED","commits":{"nodes":[{"commit":{"statusCheckRollup":{"state":"FAILURE","contexts":{"nodes":[{"name":"test","conclusion":"FAILURE"},{"name":"lint","conclusion":"SUCCESS"},{"context":"ci/deploy","state":"ERROR"}]}}}}]}}},"p1":{"pullRequest":null}},"errors":[{"type":"NOT_FOUND"}]}'
exit 1
`), 0o755)
	got, err := QueryPRs(gh, []string{prA, prB})
	want := PRInfo{Number: 1, Title: "t", State: "OPEN", MergeState: "BLOCKED", Review: "APPROVED", Checks: "FAILURE", Failing: []string{"test", "ci/deploy"}}
	if err != nil || !reflect.DeepEqual(got[prA], want) {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, why := got[prA].Status(); why != "checks failing: test, ci/deploy" {
		t.Errorf("a PR with failing checks names them: %q", why)
	}
	if got[prB].State != "GONE" {
		t.Errorf("a PR GitHub couldn't find says so instead of checking forever: %+v", got[prB])
	}
}

const (
	prA = "https://github.com/o/r/pull/1"
	prB = "https://github.com/o/r/pull/2"
	prC = "https://github.com/o/r/pull/3"
	prD = "https://github.com/o/r/pull/4"
)

func TestDefaultAuthorRecovery(t *testing.T) {
	old := Login
	t.Cleanup(func() { Login = old })
	for _, tc := range []struct {
		cause error
		want  string
	}{
		{&exec.Error{Name: "gh", Err: exec.ErrNotFound}, "install the GitHub CLI"},
		{fmt.Errorf("%w since noon", ErrUnreachable), "retry"},
		{errors.New("not logged in"), "gh auth login"},
	} {
		Login = func() (string, error) { return "", tc.cause }
		var author string
		err := defaultAuthor(&author)
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "gh auth login") != (tc.want == "gh auth login") {
			t.Errorf("%v: want %q, got %v", tc.cause, tc.want, err)
		}
	}
}
