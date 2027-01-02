package github

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAsideActivity(t *testing.T) {
	for _, tc := range []struct {
		author, kind string
		want         bool
	}{
		{"ME", "User", false}, {"helper", "Bot", false}, {"other", "User", true},
	} {
		for _, section := range []string{"comment", "review", "reply"} {
			empty := `{"totalCount":0,"nodes":[]}`
			full := fmt.Sprintf(`{"totalCount":1,"nodes":[{"author":{"login":%q,"__typename":%q},"createdAt":"2027-01-01T00:00:00Z","submittedAt":"2027-01-01T00:00:00Z","state":"COMMENTED"}]}`, tc.author, tc.kind)
			comments, reviews, replies := empty, empty, empty
			switch section {
			case "comment":
				comments = full
			case "review":
				reviews = full
			case "reply":
				replies = full
			}
			data := fmt.Sprintf(`{"data":{"repository":{"pullRequest":{"headRefOid":"a","comments":%s,"reviews":%s,"reviewThreads":{"totalCount":1,"nodes":[{"comments":%s}]}}}}}`, comments, reviews, replies)
			for _, sample := range []string{data, strings.Replace(data, `"data":`, `"errors":[{}],"data":`, 1), strings.ReplaceAll(data, `"totalCount":1`, `"totalCount":2`)} {
				a := activityRead{complete: true}
				a.observe([]byte(sample), "a", map[string]bool{"me": true})
				if a.failed != strings.Contains(sample, "errors") || a.complete != (sample == data) || a.complete && (a.latest > 0) != tc.want {
					t.Fatal(section, tc, sample, a)
				}
			}
		}
	}
}

func TestAsideWatchPass(t *testing.T) {
	g := watchWorld(t)
	p := &fakePR{repo: "o/shop", number: 8, state: "open", head: "abc", mergeable: "clean", runs: [][3]string{{"build", "completed", "failure"}}}
	g.prs = []*fakePR{p}
	now := time.Now()
	passEvents(t, now)
	if _, err := ChangeAside(p.url(), 0, Aside{Set: now.UnixNano(), Head: p.head}); err != nil {
		t.Fatal(err)
	}
	author := "alice"
	RunGH = func(args ...string) ([]byte, error) {
		if len(args) > 1 && args[1] == "graphql" && strings.Contains(strings.Join(args, " "), "submittedAt") {
			return []byte(fmt.Sprintf(`{"data":{"repository":{"pullRequest":{"headRefOid":"abc","comments":{"totalCount":1,"nodes":[{"createdAt":"2026-12-02T00:00:00Z","author":{"login":"%s","__typename":"User"}}]},"reviews":{"totalCount":0,"nodes":[]},"reviewThreads":{"totalCount":0,"nodes":[]}}}}}`, author)), nil
		}
		return g.run(args...)
	}
	passEvents(t, now.Add(time.Minute))
	a := LoadAsides()[p.url()]
	if !a.Known || a.Human == 0 {
		t.Fatal(a)
	}
	passEvents(t, now.Add(2*time.Minute))
	if LoadAsides()[p.url()] != a {
		t.Fatal("unchanged read restored a PR")
	}
	p.state = "closed"
	passEvents(t, now.Add(3*time.Minute))
	if len(LoadAsides()) != 0 {
		t.Fatal("closed mark kept")
	}
}

func TestAsidePageAndConcurrentToggle(t *testing.T) {
	watchWorld(t)
	p := PRPage{URL: "example", Head: "h", Fetched: time.Now(), Human: 10, HumanKnown: true}
	old := Aside{Set: 1, Head: "h"}
	if _, err := ChangeAside(p.URL, 0, old); err != nil {
		t.Fatal(err)
	}
	marks, err := ObserveAsidePage(p, old)
	if err != nil || !marks[p.URL].Known {
		t.Fatal(err, marks)
	}
	p.Human++
	p.Incomplete = true
	if _, err := ObserveAsidePage(p, old); err != nil || len(LoadAsides()) != 1 {
		t.Fatal("partial page")
	}
	p.Incomplete = false
	if _, err := ObserveAsidePage(p, old); err != nil || len(LoadAsides()) != 0 {
		t.Fatal("new activity")
	}
	if _, err := ChangeAside(p.URL, 0, Aside{Set: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := ChangeAside(p.URL, 1, Aside{}); err == nil || len(LoadAsides()) != 1 {
		t.Fatal("stale undo")
	}
}

func TestAsideLongActivity(t *testing.T) {
	empty := `{"totalCount":0,"nodes":[]}`
	human := `{"author":{"login":"other","__typename":"User"},"createdAt":"2027-01-01T00:00:00Z","submittedAt":"2027-01-01T00:00:00Z","state":"COMMENTED"}`
	window := func(n int, last string) string {
		return fmt.Sprintf(`{"totalCount":%d,"nodes":[%s%s]}`, n+1, strings.Repeat(`{"author":{"login":"helper","__typename":"Bot"}},`, n-1), last)
	}
	for _, section := range []string{"comments", "reviews", "replies", "threads"} {
		t.Run(section, func(t *testing.T) {
			comments, reviews, replies := empty, empty, empty
			switch section {
			case "comments":
				comments = window(100, human)
			case "reviews":
				reviews = window(100, human)
			case "replies":
				replies = window(20, human)
			case "threads":
				replies = fmt.Sprintf(`{"totalCount":1,"nodes":[%s]}`, human)
			}
			thread := `{"comments":` + replies + `}`
			threads := `{"totalCount":1,"nodes":[` + thread + `]}`
			if section == "threads" {
				threads = `{"totalCount":101,"nodes":[` + strings.Repeat(`{"comments":`+empty+`},`, 99) + thread + `]}`
			}
			data := fmt.Sprintf(`{"data":{"repository":{"pullRequest":{"headRefOid":"a","comments":%s,"reviews":%s,"reviewThreads":%s}}}}`, comments, reviews, threads)
			a := activityRead{complete: true}
			a.observe([]byte(data), "a", map[string]bool{})
			if !a.complete || a.latest == 0 {
				t.Fatal("newest human activity ignored")
			}
		})
	}
}

const asideURL = "https://github.com/example/shop/pull/1"

func testAside(t *testing.T, ready bool) Aside {
	t.Helper()
	a := Aside{Set: time.Now().Add(-time.Minute).UnixNano(), Ready: ready, Head: "a"}
	if _, err := ChangeAside(asideURL, 0, a); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestAsideFirstBaseline(t *testing.T) {
	watchWorld(t)
	a := testAside(t, false)
	p := PRPage{URL: asideURL, Head: "a", Fetched: time.Now(), HumanKnown: true, Human: time.Unix(0, a.Set).Add(time.Second).UnixNano()}
	if _, err := ObserveAsidePage(p, a); err != nil || len(LoadAsides()) != 0 {
		t.Fatal(err, LoadAsides())
	}
}

func TestAsideReadyAgain(t *testing.T) {
	watchWorld(t)
	testAside(t, true)
	p := PRInfo{State: "OPEN", Head: "a", Checks: "FAILURE", MergeState: "CLEAN", Review: "APPROVED"}
	check := func(want bool) {
		t.Helper()
		observeAsideLookups(map[string]PRInfo{asideURL: p}, time.Now())
		if a := LoadAsides()[asideURL]; (a.Set != 0) != want {
			t.Fatal(a)
		}
	}
	check(true)
	if LoadAsides()[asideURL].Ready {
		t.Fatal("did not rearm")
	}
	p.Checks = "SUCCESS"
	p.ThreadsUnread = true
	check(true)
	p.ThreadsUnread = false
	check(false)
}

func TestAsideSharedFetch(t *testing.T) {
	watchWorld(t)
	testAside(t, false)
	old := FetchOpenPRs
	t.Cleanup(func() { FetchOpenPRs = old })
	FetchOpenPRs = func(string, string) (map[string]*WatchedPR, error) {
		return map[string]*WatchedPR{asideURL: {State: "open", Head: "a", Checks: "success", Threads: new(int), Review: "approved"}}, nil
	}
	if _, err := sharedFetch("me", "example", time.Now()); err != nil || len(LoadAsides()) != 0 {
		t.Fatal(err, LoadAsides())
	}
}

func TestAsideDependencyAndFailedRead(t *testing.T) {
	watchWorld(t)
	testAside(t, false)
	now := time.Now()
	p := &WatchedPR{Repo: "example/shop", Number: 1, State: "open", Head: "a", Checks: "success", Threads: new(int), Review: "approved", FullAt: now, BlockedBy: []string{"other"}}
	failed := false
	RunGH = func(args ...string) ([]byte, error) {
		if failed {
			return nil, fmt.Errorf("unavailable")
		}
		return []byte(fmt.Sprintf(`{"data":{"repository":{"pullRequest":{"headRefOid":%q,"comments":{"totalCount":0,"nodes":[]},"reviews":{"totalCount":0,"nodes":[]},"reviewThreads":{"totalCount":0,"nodes":[]}}}}}`, p.Head)), nil
	}
	check := func(want bool) {
		t.Helper()
		settleAsides(map[string]*WatchedPR{asideURL: p}, now, true)
		if a := LoadAsides()[asideURL]; (a.Set != 0) != want {
			t.Fatal(a)
		}
	}
	check(true)
	p.BlockedBy = nil
	failed = true
	check(true)
	failed = false
	check(false)
	testAside(t, false)
	p.Head = "b"
	p.Checks = "failing"
	p.FullAt = now.Add(-time.Minute)
	check(true)
	p.FullAt = now
	check(false)
}

func TestAsideRESTFailurePreservesWatch(t *testing.T) {
	g := watchWorld(t)
	p := &fakePR{repo: "example/shop", number: 1, state: "open", head: "a", mergeable: "clean", runs: [][3]string{{"build", "completed", "failure"}}}
	g.prs = []*fakePR{p}
	now := time.Now()
	passEvents(t, now)
	testAside(t, false)
	p.reviews = [][2]string{{"other", "APPROVED"}}
	reviews, activity := 0, 0
	RunGH = func(args ...string) ([]byte, error) {
		if len(args) > 1 && strings.Contains(args[1], "/reviews?") {
			reviews++
			return nil, fmt.Errorf("reviews unavailable")
		}
		if strings.Contains(strings.Join(args, " "), asideQuery) {
			activity++
		}
		return g.run(args...)
	}
	events := passEvents(t, now.Add(time.Minute))
	if reviews == 0 || activity != 0 || len(events) > 0 || len(LoadAsides()) != 1 {
		t.Fatal(reviews, activity, events)
	}
}

func TestAsideOutsideOwnerLookup(t *testing.T) {
	watchWorld(t)
	testAside(t, false)
	gh := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(gh, []byte(`#!/bin/sh
echo '{"data":{"viewer":{"login":"me"},"p0":{"pullRequest":{"number":1,"state":"OPEN","headRefOid":"a","mergeStateStatus":"CLEAN","reviewDecision":"APPROVED","reviewThreads":{"totalCount":0,"nodes":[]},"commits":{"nodes":[]}}}}}'
`), 0755); err != nil {
		t.Fatal(err)
	}
	got, err := lookupPRs(gh, []string{asideURL}, time.Now())
	if err != nil || len(LoadAsides()) != 0 || got[asideURL].Head != "a" {
		t.Fatal(err, got, LoadAsides())
	}
}
