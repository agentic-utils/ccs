package github

import (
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

// No watcher, or one whose last full pass is stale, answers nothing.
func TestLookupAsksGitHubWithoutAFreshWatcher(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		name    string
		running bool
		updated time.Time
	}{
		{"not running", false, now},
		{"stale", true, now.Add(-watchServeFresh - time.Minute)},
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

// Merged and closed PRs are kept across runs, so a restarted list asks
// GitHub nothing about them; open ones never are, and old ones go.
func TestFinalPRsAreKeptAcrossRuns(t *testing.T) {
	t.Cleanup(func() { os.Remove(finalPRsPath()) })
	now := time.Now()
	keepFinalPRs(map[string]PRInfo{
		prA: {Number: 1, Title: "done", State: "MERGED"},
		prB: {Number: 2, Title: "open", State: "OPEN"},
	}, now.Add(-finalKeep-time.Hour))
	keepFinalPRs(map[string]PRInfo{"https://github.com/o/r/pull/3": {Number: 3, State: "CLOSED"}}, now)
	got := KnownFinalPRs()
	if _, ok := got[prB]; ok {
		t.Errorf("an open PR kept: %v", got)
	}
	if _, ok := got[prA]; ok {
		t.Errorf("a PR older than finalKeep kept: %v", got)
	}
	if p := got["https://github.com/o/r/pull/3"]; p.State != "CLOSED" || !p.Final() {
		t.Errorf("a closed PR forgotten: %v", got)
	}
}
