package github

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// watchServing writes a watcher state holding prs, last passed at updated,
// and has PRWatchRunning say running.
func watchServing(t *testing.T, running bool, updated time.Time, prs map[string]*WatchedPR) {
	t.Helper()
	old := PRWatchRunning
	PRWatchRunning = func() bool { return running }
	t.Cleanup(func() {
		PRWatchRunning = old
		os.Remove(PRWatchStatePath())
		watchCache.Lock()
		watchCache.ok = false
		watchCache.Unlock()
	})
	if err := SavePRWatchState(PRWatchState{Author: "me", Updated: updated, PRs: prs, Version: PRWatchVersion}); err != nil {
		t.Fatal(err)
	}
	// A new mtime each time, so the cache can't keep an earlier test's state.
	at := time.Now().Add(time.Duration(len(prs)+1) * time.Second)
	os.Chtimes(PRWatchStatePath(), at, at)
}

// The list takes a running watcher's PRs from its state and asks GitHub
// only about the ones it doesn't hold.
func TestLookupTakesWatchedPRsFromTheWatcher(t *testing.T) {
	now := time.Now()
	threads := 1
	watchServing(t, true, now.Add(-time.Minute), map[string]*WatchedPR{
		prA: {URL: prA, Number: 1, Title: "watched", State: "open", Checks: "success", Review: "approved", Threads: &threads, Unanswered: map[string]int64{"t1": 7}},
	})
	dir := t.TempDir()
	gh := filepath.Join(dir, "gh")
	asked := filepath.Join(dir, "asked")
	os.WriteFile(gh, []byte(`#!/bin/sh
echo "$*" >> '`+asked+`'
echo '{"data":{"viewer":{"login":"me"},"p0":{"pullRequest":{"number":2,"title":"other","state":"OPEN","isDraft":false,"mergeStateStatus":"CLEAN","reviewDecision":"APPROVED","reviewThreads":{"totalCount":0,"nodes":[]},"commits":{"nodes":[]}}}}}'
`), 0o755)
	got, err := lookupPRs(gh, []string{prA, prB}, now)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(asked)
	if n := len(strings.Split(strings.TrimSpace(string(b)), "\n")); n != 1 {
		t.Fatalf("one query, for the PR the watcher lacks: %d", n)
	}
	if !strings.Contains(string(b), "pullRequest(number:2)") || strings.Contains(string(b), "pullRequest(number:1)") {
		t.Errorf("asked about the wrong PRs: %s", b)
	}
	a := got[prA]
	if a.Title != "watched" || a.State != "OPEN" {
		t.Errorf("the watcher's record: %+v", a)
	}
	if g, why := a.Status(); g != PRFix || why != "1 unanswered thread" {
		t.Errorf("the watcher's verdict: %d %q", g, why)
	}
	if g, _ := got[prB].Status(); g != PRReady {
		t.Errorf("GitHub's answer for the rest: %+v", got[prB])
	}
	// The merge order as it stands now still holds a watched PR.
	a.BlockedBy = []string{prB}
	if g, _ := a.Status(); g != PRFix {
		t.Errorf("unanswered threads still need you first: %d", g)
	}
}

// No watcher, or one stuck (no full pass within watchStuck), answers nothing.
func TestLookupAsksGitHubWithoutAFreshWatcher(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		name    string
		running bool
		updated time.Time
	}{
		{"not running", false, now},
		{"stuck", true, now.Add(-watchStuck - time.Minute)},
	} {
		watchServing(t, c.running, c.updated, map[string]*WatchedPR{prA: {URL: prA, Number: 1, State: "open"}})
		have, rest := fromWatch([]string{prA}, now)
		if have != nil || len(rest) != 1 {
			t.Errorf("%s: answered from the watcher: %v %v", c.name, have, rest)
		}
	}
}

// A PR found with unresolved threads whose follow-up query fails is left
// out, never shown as answered.
func TestQueryPRsDropsThreadsItCouldNotRead(t *testing.T) {
	dir := t.TempDir()
	gh := filepath.Join(dir, "gh")
	os.WriteFile(gh, []byte(`#!/bin/sh
case "$*" in *'comments(last:1)'*) echo 'boom' >&2; exit 1;; esac
echo '{"data":{"viewer":{"login":"me"},"p0":{"pullRequest":{"number":1,"title":"t","state":"OPEN","isDraft":false,"mergeStateStatus":"CLEAN","reviewDecision":"","reviewThreads":{"totalCount":1,"nodes":[{"isResolved":false}]},"commits":{"nodes":[]}}},"p1":{"pullRequest":{"number":2,"title":"u","state":"MERGED","isDraft":false,"mergeStateStatus":"UNKNOWN","reviewDecision":"","reviewThreads":{"totalCount":0,"nodes":[]},"commits":{"nodes":[]}}}}}'
`), 0o755)
	got, err := QueryPRs(gh, []string{prA, prB})
	if err == nil {
		t.Error("the failed follow-up isn't reported")
	}
	if _, ok := got[prA]; ok {
		t.Errorf("unknown threads shown: %+v", got[prA])
	}
	if got[prB].State != "MERGED" {
		t.Errorf("the rest kept: %+v", got)
	}
}

// Every PR's last answer is kept across runs, marked with when it was
// known; old ones go, and an unchanged answer isn't rewritten each lookup.
func TestKnownPRsAreKeptAcrossRuns(t *testing.T) {
	t.Cleanup(func() { os.Remove(knownPRsPath()) })
	now := time.Now()
	keepKnownPRs(map[string]PRInfo{prA: {Number: 1, Title: "old", State: "MERGED"}}, now.Add(-knownKeep-time.Hour))
	keepKnownPRs(map[string]PRInfo{
		prB:                             {Number: 2, Title: "open", State: "OPEN", BlockedBy: []string{prA}},
		"https://github.com/o/r/pull/3": {Number: 3, State: "CLOSED"},
		"https://github.com/o/r/pull/4": {Number: 4, State: "OPEN", AsOf: now.Add(-time.Hour)}, // old news: not kept
	}, now)
	got := KnownPRs()
	if _, ok := got[prA]; ok {
		t.Errorf("a PR older than knownKeep kept: %v", got)
	}
	if p := got[prB]; p.State != "OPEN" || !p.AsOf.Equal(now) || p.BlockedBy != nil {
		t.Errorf("an open PR's last answer, as of when it came, without the merge order: %+v", p)
	}
	if p := got["https://github.com/o/r/pull/3"]; !p.Final() {
		t.Errorf("a closed PR forgotten: %v", got)
	}
	if _, ok := got["https://github.com/o/r/pull/4"]; ok {
		t.Errorf("a last known status kept again as if fresh: %v", got)
	}
	fi, _ := os.Stat(knownPRsPath())
	keepKnownPRs(map[string]PRInfo{prB: {Number: 2, Title: "open", State: "OPEN"}}, now.Add(time.Minute))
	if fi2, _ := os.Stat(knownPRsPath()); !fi2.ModTime().Equal(fi.ModTime()) {
		t.Error("an unchanged answer rewrote the file")
	}
}

// While GitHub rate-limits the lookups, a PR keeps its last known status,
// from the kept answers or a stale watcher, whichever is newer, marked AsOf,
// and the rate limit is still reported.
func TestRateLimitedLookupShowsTheLastKnownStatus(t *testing.T) {
	t.Cleanup(func() { os.Remove(knownPRsPath()) })
	now := time.Now()
	watchedAt := now.Add(-2 * time.Hour)
	threads := 0
	limitEnv(t, map[string]bool{"graphql": true}, fmt.Sprintf(`{"resources":{"graphql":{"limit":5000,"remaining":0,"reset":%d}}}`, now.Add(time.Hour).Unix()))
	watchServing(t, false, watchedAt, map[string]*WatchedPR{
		prA: {URL: prA, Number: 1, Title: "from the watcher", State: "open", Checks: "failing", Failing: []string{"test"}, Threads: &threads, FullAt: watchedAt},
		prB: {URL: prB, Number: 2, Title: "stale watcher", State: "open", FullAt: now.Add(-3 * time.Hour)},
	})
	keepKnownPRs(map[string]PRInfo{prB: {Number: 2, Title: "kept", State: "OPEN", MergeState: "CLEAN"}}, now.Add(-time.Hour))
	dir := t.TempDir()
	gh := filepath.Join(dir, "gh")
	os.WriteFile(gh, []byte("#!/bin/sh\necho '{\"errors\":[{\"type\":\"RATE_LIMITED\",\"message\":\"API rate limit exceeded for user ID 1.\"}]}'\nexit 1\n"), 0o755)
	got, err := lookupPRs(gh, []string{prA, prB}, now)
	if !IsRateLimited(err) {
		t.Errorf("the rate limit is still reported: %v", err)
	}
	if p := got[prA]; p.Title != "from the watcher" || !p.AsOf.Equal(watchedAt) {
		t.Errorf("the watcher's record, however old: %+v", p)
	} else if _, why := p.Status(); why != "checks failing: test" {
		t.Errorf("its status as the watcher had it: %q", why)
	}
	if p := got[prB]; p.Title != "kept" || p.AsOf.IsZero() {
		t.Errorf("the newer of the kept answer and the watcher's: %+v", p)
	}
}

// The merged and closed PRs v0.257.5 kept in pr-final.json are known after
// an update from it, without asking GitHub; pr-known.json's answer wins.
func TestKnownPRsStartFromTheFinalOnes(t *testing.T) {
	t.Cleanup(func() { os.Remove(knownPRsPath()); os.Remove(finalPRsPath()) })
	now := time.Now()
	old := map[string]knownPR{
		prA: {Info: PRInfo{Number: 1, State: "MERGED"}, At: now.Add(-time.Hour)},
		prB: {Info: PRInfo{Number: 2, State: "CLOSED"}, At: now.Add(-time.Hour)},
	}
	if err := WriteJSON(finalPRsPath(), old); err != nil {
		t.Fatal(err)
	}
	keepKnownPRs(map[string]PRInfo{prB: {Number: 2, State: "OPEN"}}, now) // reopened since
	got := KnownPRs()
	if p := got[prA]; p.State != "MERGED" || !p.Final() {
		t.Errorf("a merged PR from pr-final.json: %+v", p)
	}
	if p := got[prB]; p.State != "OPEN" {
		t.Errorf("pr-known.json's newer answer wins: %+v", p)
	}
}
