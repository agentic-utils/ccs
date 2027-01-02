package github

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// resetSharedLookups clears every answer a lookup takes before GitHub: the
// watcher's state, the shared fetch, the kept answers, and their caches.
func resetSharedLookups(t *testing.T) {
	t.Helper()
	clear := func() {
		os.Remove(PRWatchStatePath())
		os.Remove(prsFetchPath())
		os.Remove(knownPRsPath())
		watchCache.Lock()
		watchCache.ok = false
		watchCache.Unlock()
		fetchCache.Lock()
		fetchCache.mod, fetchCache.size, fetchCache.ok = time.Time{}, -1, false
		fetchCache.Unlock()
	}
	clear()
	old := PRWatchRunning
	PRWatchRunning = func() bool { return false }
	t.Cleanup(func() { PRWatchRunning = old; clear() })
}

// writeFetch saves f as ccs prs's shared fetch and makes the next read see it.
func writeFetch(t *testing.T, f prsFetch) {
	t.Helper()
	if err := WriteJSON(prsFetchPath(), f); err != nil {
		t.Fatal(err)
	}
	fetchCache.Lock()
	fetchCache.mod, fetchCache.size = time.Time{}, -1
	fetchCache.Unlock()
}

// writeWatch saves a watcher state that last passed at at, every PR read then.
func writeWatch(t *testing.T, at time.Time, prs map[string]*WatchedPR) {
	t.Helper()
	for _, p := range prs {
		p.ReadAt, p.FullAt = at, at
	}
	if err := SavePRWatchState(PRWatchState{Author: "me", Updated: at, PRs: prs, Version: PRWatchVersion}); err != nil {
		t.Fatal(err)
	}
	watchCache.Lock()
	watchCache.ok = false
	watchCache.Unlock()
}

// fakeGH answers any lookup of up to PRBatch PRs, each open and ready, and
// appends each request to the returned file.
func fakeGH(t *testing.T) (gh, asked string) {
	t.Helper()
	dir := t.TempDir()
	gh, asked = filepath.Join(dir, "gh"), filepath.Join(dir, "asked")
	var b strings.Builder
	b.WriteString(`{"data":{"viewer":{"login":"me"}`)
	for i := range PRBatch {
		fmt.Fprintf(&b, `,"p%d":{"pullRequest":{"number":%d,"title":"t","state":"OPEN","isDraft":false,"mergeStateStatus":"CLEAN","reviewDecision":"APPROVED","reviewThreads":{"totalCount":0,"nodes":[]},"commits":{"nodes":[]}}}`, i, i+1)
	}
	b.WriteString("}}")
	os.WriteFile(gh, []byte("#!/bin/sh\necho \"$*\" >> '"+asked+"'\necho '"+b.String()+"'\n"), 0o755)
	return gh, asked
}

// askedPRs is how many requests the fake gh had and how many PRs they named.
func askedPRs(asked string) (requests, prs int) {
	b, _ := os.ReadFile(asked)
	s := strings.TrimSpace(string(b))
	if s == "" {
		return 0, 0
	}
	return len(strings.Split(s, "\n")), strings.Count(s, "pullRequest(number:")
}

// With no watcher, a lookup takes a PR from ccs prs's fresh shared fetch,
// then from an answer kept within knownShare (or a merged one, whatever its
// age), and asks GitHub only about the rest.
func TestLookupTakesTheSharedFetchThenFreshKnownAnswers(t *testing.T) {
	resetSharedLookups(t)
	now := time.Now()
	prD := "https://github.com/o/r/pull/4"
	prE := "https://github.com/o/r/pull/5"
	writeFetch(t, prsFetch{Author: "me", Tried: now.Add(-2 * time.Minute), Updated: now.Add(-2 * time.Minute), PRs: map[string]*WatchedPR{
		prA: {URL: prA, Number: 1, Title: "fetched", State: "open", Checks: "success"},
	}})
	keepKnownPRs(map[string]PRInfo{prB: {Number: 2, Title: "kept just now", State: "OPEN"}}, now.Add(-30*time.Second))
	keepKnownPRs(map[string]PRInfo{prC: {Number: 3, Title: "merged long ago", State: "MERGED"}}, now.Add(-48*time.Hour))
	keepKnownPRs(map[string]PRInfo{prD: {Number: 4, Title: "kept a while ago", State: "OPEN"}}, now.Add(-5*time.Minute))
	gh, asked := fakeGH(t)
	got, err := lookupPRs(gh, []string{prA, prB, prC, prD, prE}, now)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(asked)
	for _, n := range []string{"1", "2", "3"} {
		if strings.Contains(string(b), "pullRequest(number:"+n+")") {
			t.Errorf("#%s asked again: %s", n, b)
		}
	}
	if !strings.Contains(string(b), "pullRequest(number:4)") || !strings.Contains(string(b), "pullRequest(number:5)") {
		t.Errorf("an old kept answer and an unknown PR go to GitHub: %s", b)
	}
	if p := got[prA]; p.Title != "fetched" || !p.Read.Equal(now.Add(-2*time.Minute)) {
		t.Errorf("the shared fetch's answer, read when it ran: %+v", p)
	}
	if p := got[prB]; p.Title != "kept just now" || !p.Read.Equal(now.Add(-30*time.Second)) || !p.AsOf.IsZero() {
		t.Errorf("a fresh kept answer, as current: %+v", p)
	}
	if p := got[prC]; p.State != "MERGED" {
		t.Errorf("a merged PR stays merged: %+v", p)
	}
	if !got[prD].Read.Equal(now) {
		t.Errorf("GitHub's answer for the old kept one: %+v", got[prD])
	}
}

// Landing on a session wants answers under LandingFresh: an answer kept 45
// seconds ago, or a shared fetch that old, goes to GitHub; and a shared
// fetch older than prsFresh never answers.
func TestLookupSourcesHonourMaxAge(t *testing.T) {
	resetSharedLookups(t)
	now := time.Now()
	writeFetch(t, prsFetch{Author: "me", Updated: now.Add(-45 * time.Second), PRs: map[string]*WatchedPR{prA: {URL: prA, Number: 1, State: "open"}}})
	keepKnownPRs(map[string]PRInfo{prB: {Number: 2, State: "OPEN"}}, now.Add(-45*time.Second))
	have := map[string]PRInfo{}
	rest := fromFetchWithin(have, []string{prA, prB}, []string{prA, prB}, now, LandingFresh)
	rest = fromKnownWithin(have, rest, now, LandingFresh)
	if len(rest) != 2 || len(have) != 0 {
		t.Errorf("answers older than LandingFresh taken: %v %v", have, rest)
	}
	rest = fromFetchWithin(have, []string{prA, prB}, []string{prA, prB}, now, 0)
	rest = fromKnownWithin(have, rest, now, 0)
	if len(rest) != 0 || len(have) != 2 {
		t.Errorf("the minute's round takes both: %v %v", have, rest)
	}
	writeFetch(t, prsFetch{Author: "me", Updated: now.Add(-prsFresh - time.Second), PRs: map[string]*WatchedPR{prA: {URL: prA, Number: 1, State: "open"}}})
	have = map[string]PRInfo{}
	if rest := fromFetchWithin(have, []string{prA}, []string{prA}, now, 0); len(rest) != 1 {
		t.Errorf("a shared fetch older than prsFresh answered: %v", have)
	}
}

// A watcher that is behind answers with its old record; a fresher shared
// fetch replaces it.
func TestFresherSharedFetchBeatsABehindWatcher(t *testing.T) {
	resetSharedLookups(t)
	PRWatchRunning = func() bool { return true }
	now := time.Now()
	writeWatch(t, now.Add(-watchServeFresh-time.Minute), map[string]*WatchedPR{prA: {URL: prA, Number: 1, Title: "behind", State: "open"}})
	writeFetch(t, prsFetch{Author: "me", Updated: now.Add(-time.Minute), PRs: map[string]*WatchedPR{prA: {URL: prA, Number: 1, Title: "fetched", State: "open"}}})
	gh, asked := fakeGH(t)
	got, err := lookupPRs(gh, []string{prA}, now)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := askedPRs(asked); n != 0 {
		t.Errorf("GitHub asked: %d", n)
	}
	if p := got[prA]; p.Title != "fetched" || !p.AsOf.IsZero() {
		t.Errorf("the fresher fetch wins: %+v", p)
	}
}

// ccs prs drops a claim whose PR a list already knows merged, without
// asking GitHub.
func TestPRsListTakesKnownEndsBeforeAsking(t *testing.T) {
	claimEnv(t)
	now := time.Now()
	if _, err := Claim(claimA, false, now); err != nil {
		t.Fatal(err)
	}
	keepKnownPRs(map[string]PRInfo{claimA: {Number: 1, State: "MERGED"}}, now.Add(-time.Hour))
	FetchOpenPRs = func(string, string) (map[string]*WatchedPR, error) { return map[string]*WatchedPR{}, nil }
	asked := 0
	EndState = func(string) (string, error) { asked++; return "open", nil }
	if _, err := PRsList("a", "o", false, now); err != nil {
		t.Fatal(err)
	}
	if asked != 0 {
		t.Errorf("asked GitHub about a PR known merged: %d", asked)
	}
	if _, ok := LoadClaims().Claims[claimA]; ok {
		t.Error("the merged PR's claim kept")
	}
}

// Triage reads ccs prs's shared fetch when it is newer than the watcher's
// state, or there is none, still without asking GitHub.
func TestOpenPRsByOwnerReadsTheSharedFetch(t *testing.T) {
	claimEnv(t)
	now := time.Now()
	if _, err := Claim(claimA, false, now); err != nil {
		t.Fatal(err)
	}
	writeFetch(t, prsFetch{Author: "a", Owner: "o", Updated: now, PRs: map[string]*WatchedPR{
		claimA: {URL: claimA, Repo: "o/r", Number: 1, State: "open", Checks: "success", Review: "approved"},
	}})
	got, ok := OpenPRsByOwner()
	if !ok {
		t.Fatal("a shared fetch has something to say")
	}
	var rows []PRRow
	for _, r := range got {
		rows = append(rows, r...)
	}
	if len(rows) != 1 || rows[0].PR != claimA {
		t.Errorf("the fetched PR, under its owner: %+v", got)
	}
}

// The calls the shared order saves, measured: two lists (TUIs) on one
// machine, each with a round of every session PR once a minute and a
// landing on a session once a minute, for ten minutes, with the PRs looked
// up through lookupPRsWithin as prCmd does, sharing pr-known.json as two
// processes would. Counted by callcount.go (graphql) and by the fake gh
// (PRs named). Only the lists' own lookups: a watcher's passes and ccs
// prs's shared fetch cost the same either way. Logged for the PR body.
func TestSharedLookupsCutGitHubCalls(t *testing.T) {
	var mine, others []string
	for i := range 30 {
		mine = append(mine, fmt.Sprintf("https://github.com/o/r/pull/%d", 101+i))
	}
	for i := range 10 {
		others = append(others, fmt.Sprintf("https://github.com/x/y/pull/%d", 201+i))
	}
	all := append(append([]string{}, mine...), others...)
	minePRs := func() map[string]*WatchedPR {
		m := map[string]*WatchedPR{}
		for i, u := range mine {
			m[u] = &WatchedPR{URL: u, Number: 101 + i, Title: "t", State: "open", Checks: "success", Review: "approved"}
		}
		return m
	}
	const minutes = 10
	type sim struct {
		name           string
		watcher, fetch bool
	}
	run := func(t *testing.T, s sim, share bool) (requests, prs int) {
		resetSharedLookups(t)
		old := shareLookups
		shareLookups = share
		t.Cleanup(func() { shareLookups = old })
		gh, asked := fakeGH(t)
		start := time.Now()
		if s.watcher {
			PRWatchRunning = func() bool { return true }
		}
		if s.fetch {
			writeFetch(t, prsFetch{Author: "me", Tried: start, Updated: start, PRs: minePRs()})
		}
		takeCallCounts()
		for sec := 0; sec < minutes*60; sec++ {
			now := start.Add(time.Duration(sec) * time.Second)
			if s.watcher && sec%180 == 0 { // a pass every 3 minutes, ccs watch's default
				writeWatch(t, now, minePRs())
			}
			lookup := func(urls []string, maxAge time.Duration) {
				for i := 0; i < len(urls); i += PRBatch {
					lookupPRsWithin(gh, urls[i:min(i+PRBatch, len(urls))], now, maxAge)
				}
			}
			switch sec % 60 {
			case 0, 25: // list A's round, then list B's
				lookup(all, 0)
			case 10, 40: // list A lands on a session, then list B on another
				k := sec / 60 % len(others)
				lookup([]string{mine[k], mine[k+1], others[k]}, LandingFresh)
			}
		}
		spend := takeCallCounts()
		requests, prs = askedPRs(asked)
		if spend.GraphQL != requests {
			t.Errorf("callcount.go counted %d graphql calls, the fake gh %d", spend.GraphQL, requests)
		}
		return requests, prs
	}
	for _, s := range []sim{
		{"one watcher, two lists", true, false},
		{"no watcher, a fresh shared fetch, two lists", false, true},
		{"neither, two lists", false, false},
	} {
		bReq, bPRs := run(t, s, false)
		aReq, aPRs := run(t, s, true)
		t.Logf("calls a minute, %s: before %.1f requests (%.1f PRs), after %.1f requests (%.1f PRs)",
			s.name, float64(bReq)/minutes, float64(bPRs)/minutes, float64(aReq)/minutes, float64(aPRs)/minutes)
		if aPRs > bPRs || aReq > bReq {
			t.Errorf("%s: the shared order asked more: %d/%d PRs, %d/%d requests", s.name, aPRs, bPRs, aReq, bReq)
		}
		if aPRs >= bPRs {
			t.Errorf("%s: the shared order saved nothing: %d PRs either way", s.name, aPRs)
		}
	}
}

func TestStatusAuditWatch(t *testing.T) {
	g := watchWorld(t)
	now := time.Now()
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h", mergeable: "clean", threadsFail: true, reviews: [][2]string{{"r", "APPROVED"}}}
	green(a)
	b := &fakePR{repo: "o/a", number: 2, state: "open", failDetails: true}
	g.prs = []*fakePR{a, b}
	passEvents(t, now)
	st, _ := LoadPRWatchState()
	if group, _ := st.PRs[a.url()].status(); group == PRReady {
		t.Error("unknown reviews ready")
	}
	if st.PRs[b.url()] == nil {
		t.Error("new PR missing")
	}
	a.failDetails = true
	passEvents(t, now.Add(time.Hour))
	st, _ = LoadPRWatchState()
	if !watchedInfo(st.PRs[a.url()]).AsOf.Equal(now) {
		t.Error("missing stale timestamp")
	}
}

func TestStatusAuditClosed(t *testing.T) {
	claimEnv(t)
	now := time.Now()
	if _, err := Claim(claimA, false, now); err != nil {
		t.Fatal(err)
	}
	keepKnownPRs(map[string]PRInfo{claimA: {State: "CLOSED"}}, now.Add(-time.Hour))
	if len(fromKnownWithin(map[string]PRInfo{}, []string{claimA}, now, 0)) == 0 {
		t.Error("closed cached forever")
	}
	FetchOpenPRs = func(string, string) (map[string]*WatchedPR, error) { return map[string]*WatchedPR{}, nil }
	EndState = func(string) (string, error) { return "open", nil }
	if _, err := PRsList("a", "o", false, now); err != nil {
		t.Fatal(err)
	}
	if _, ok := LoadClaims().Claims[claimA]; !ok {
		t.Error("lost reopened claim")
	}
}

func TestStatusAuditActions(t *testing.T) {
	for _, op := range []string{"ready", "close", "reopen"} {
		if ghResource([]string{"pr", op}) != "graphql" {
			t.Error(op)
		}
	}
}

func TestStatusAuditConcurrent(t *testing.T) {
	resetSharedLookups(t)
	old := shareLookups
	shareLookups = true
	defer func() { shareLookups = old }()
	gh, asked := fakeGH(t)
	now := time.Now()
	done := make(chan error, 8)
	for range cap(done) {
		go func() { _, err := lookupPRs(gh, []string{claimA}, now); done <- err }()
	}
	for range cap(done) {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if n, _ := askedPRs(asked); n != 1 {
		t.Errorf("%d calls", n)
	}
}
