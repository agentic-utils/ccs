package github

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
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
	// Another test's kept answers or shared fetch would answer before GitHub.
	os.Remove(knownPRsPath())
	os.Remove(prsFetchPath())
	t.Cleanup(func() {
		PRWatchRunning = old
		os.Remove(knownPRsPath())
		os.Remove(prsFetchPath())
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
	os.Remove(knownPRsPath()) // an earlier test's newer answers would rightly outlast this test's old one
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
	keepKnownPRs(map[string]PRInfo{prB: {Number: 2, Title: "open", State: "OPEN"}}, now.Add(knownRefresh/2))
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

// Landing on a session asks GitHub about an open PR the watcher hasn't read
// within LandingFresh (one whose merge it hasn't caught up with), and takes
// the rest from the watcher; every answer says when it was read.
func TestLandingLookupAsksAboutWhatTheWatcherReadLongAgo(t *testing.T) {
	t.Cleanup(func() { os.Remove(knownPRsPath()) })
	now := time.Now()
	watchServing(t, true, now.Add(-time.Minute), map[string]*WatchedPR{
		prA: {URL: prA, Number: 1, Title: "stale", State: "open", Review: "required", ReadAt: now.Add(-5 * time.Minute)},
		prB: {URL: prB, Number: 2, Title: "fresh", State: "open", ReadAt: now.Add(-5 * time.Second)},
		prC: {URL: prC, Number: 3, Title: "gone", State: "merged", ReadAt: now.Add(-time.Hour)},
	})
	dir := t.TempDir()
	gh := filepath.Join(dir, "gh")
	asked := filepath.Join(dir, "asked")
	os.WriteFile(gh, []byte(`#!/bin/sh
echo "$*" >> '`+asked+`'
echo '{"data":{"viewer":{"login":"me"},"p0":{"pullRequest":{"number":1,"title":"stale","state":"MERGED","isDraft":false,"mergeStateStatus":"UNKNOWN","reviewDecision":"REVIEW_REQUIRED","reviewThreads":{"totalCount":0,"nodes":[]},"commits":{"nodes":[]}}}}}'
`), 0o755)
	got, err := lookupPRsWithin(gh, []string{prA, prB, prC}, now, LandingFresh)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(asked)
	if !strings.Contains(string(b), "pullRequest(number:1)") || strings.Contains(string(b), "pullRequest(number:2)") || strings.Contains(string(b), "pullRequest(number:3)") {
		t.Errorf("only the PR the watcher read long ago goes to GitHub: %s", b)
	}
	if got[prA].State != "MERGED" || !got[prA].Read.Equal(now) {
		t.Errorf("GitHub's answer, read now: %+v", got[prA])
	}
	if got[prB].Title != "fresh" || !got[prB].Read.Equal(now.Add(-5*time.Second)) {
		t.Errorf("the watcher's fresh record, read when it read it: %+v", got[prB])
	}
	if got[prC].State != "MERGED" {
		t.Errorf("an ended record stands whatever its age: %+v", got[prC])
	}
	// The minute's lookups still take every PR from the watcher.
	if have, rest := fromWatch([]string{prA, prB}, now); len(rest) != 0 || have[prA].State != "OPEN" {
		t.Errorf("the round's lookup: %v %v", have, rest)
	}
}

// Between two answers for one PR the one read later wins, either way round;
// an answer whose time is unknown never counts as older.
func TestOlderAnswerNeverReplacesANewer(t *testing.T) {
	now := time.Now()
	gh := PRInfo{State: "MERGED", Read: now}
	watched := PRInfo{State: "OPEN", Read: now.Add(-3 * time.Minute)}
	if !watched.Older(gh) || gh.Older(watched) {
		t.Error("the GitHub answer read later wins over the watcher's older record")
	}
	later := PRInfo{State: "MERGED", Read: now.Add(time.Minute)}
	if later.Older(gh) || !gh.Older(later) {
		t.Error("and a watcher record read later wins over an earlier GitHub answer")
	}
	known := PRInfo{State: "OPEN", AsOf: now.Add(-time.Hour)}
	if !known.Older(gh) {
		t.Error("a last known status counts from when it was known")
	}
	if (PRInfo{State: "OPEN"}).Older(gh) || gh.Older(PRInfo{State: "OPEN"}) {
		t.Error("an answer with no time is never older or newer")
	}
}

func TestCachedPRs(t *testing.T) {
	now := time.Now()
	watchServing(t, false, now, map[string]*WatchedPR{prA: {URL: prA, State: "open", ReadAt: now.Add(-time.Hour)}})
	snapshot := PRSnapshot{}.Refresh()
	if p := snapshot.Lookup(prA, now); p.State != "OPEN" || p.AsOf.IsZero() {
		t.Fatal(p)
	}
	keepKnownPRs(map[string]PRInfo{prA: {State: "MERGED"}}, now)
	next := snapshot.Refresh()
	if next.Lookup(prA, now).State != "MERGED" || next.Lookup("unknown", now).State != "" || snapshot.Lookup(prA, now).State != "OPEN" {
		t.Fatal("refresh changed the wrong snapshot")
	}
	if again := next.Refresh(); reflect.ValueOf(again.known).Pointer() != reflect.ValueOf(next.known).Pointer() {
		t.Fatal("unchanged known file parsed twice")
	}
}
