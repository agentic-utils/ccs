package github

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestAsideWake(t *testing.T) {
	watchWorld(t)
	now := time.Now()
	const u = "https://github.com/example/shop/pull/1"
	fresh := func() *WatchedPR {
		return &WatchedPR{State: "open", Head: "a", Checks: "failing", FullAt: now, activity: &activityRead{complete: true, latest: 10}}
	}
	mark := func() {
		t.Helper()
		if _, err := ChangeAside(u, 0, Aside{Set: 1, Head: "a"}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(p *WatchedPR, want bool) {
		t.Helper()
		if err := settleAsides(map[string]*WatchedPR{u: p}, now); err != nil {
			t.Fatal(err)
		}
		if a := LoadAsides()[u]; (a.Set != 0) != want {
			t.Fatalf("aside=%+v, want marked %v", a, want)
		}
	}
	mark()
	check(fresh(), true)
	if a := LoadAsides()[u]; !a.Known || a.Human != 10 {
		t.Fatal(a)
	}
	p := fresh()
	p.Base = "other"
	p.UpdatedAt = "changed"
	p.Checks = "pending"
	check(p, true)
	p.Head = "b"
	p.activity.failed, p.activity.complete = true, false
	check(p, true)
	p.activity = nil
	check(p, true)
	p.activity = &activityRead{complete: true, latest: 11}
	p.FullAt = now.Add(-time.Minute)
	check(p, true)
	p = fresh()
	p.activity.latest++
	check(p, false)
	for _, reason := range []string{"head", "ready", "merged", "closed"} {
		mark()
		p = fresh()
		p.activity.complete = false // known transitions do not depend on the activity window
		switch reason {
		case "head":
			p.Head = "b"
		case "ready":
			p.Checks = "success"
			p.Review = "approved"
			p.Threads = new(int)
		default:
			p.State = reason
		}
		check(p, false)
	}
}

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

func TestAsideFailingPRUsesOneReviewRequest(t *testing.T) {
	watchWorld(t)
	calls := 0
	RunGH = func(args ...string) ([]byte, error) {
		calls++
		if !strings.Contains(strings.Join(args, " "), "submittedAt") {
			t.Fatal(args)
		}
		return []byte(`{"data":{"repository":{"pullRequest":{"headRefOid":"a","comments":{"totalCount":0,"nodes":[]},"reviews":{"totalCount":1,"nodes":[{"author":{"login":"other","__typename":"User"},"state":"APPROVED","commit":{"oid":"a"},"submittedAt":"2027-01-01T12:00:00Z"}]},"reviewThreads":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}}`), nil
	}
	p := WatchedPR{Repo: "example/shop", Number: 1, Head: "a", Checks: "failing", activity: &activityRead{complete: true}}
	if err := readReviews(&p); err != nil || calls != 1 || p.Review != "approved" || p.Threads != nil || !p.activity.complete || p.activity.latest == 0 {
		t.Fatal(err, calls, p.Review, p.activity)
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
			return []byte(fmt.Sprintf(`{"data":{"repository":{"pullRequest":{"headRefOid":"abc","comments":{"totalCount":1,"nodes":[{"createdAt":"2026-12-02T00:00:00Z","author":{"login":"%s","__typename":"User"}}]},"reviews":{"totalCount":0,"nodes":[]},"reviewThreads":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}}`, author)), nil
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
	if _, err := ObserveAsidePage(p, marks[p.URL]); err != nil || len(LoadAsides()) != 1 {
		t.Fatal("partial page")
	}
	p.Incomplete = false
	if _, err := ObserveAsidePage(p, marks[p.URL]); err != nil || len(LoadAsides()) != 0 {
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
			threads := `{"pageInfo":{"hasNextPage":false},"nodes":[` + thread + `]}`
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

// On a failing PR the first page still supplies approval history. Only
// the newest page can tell us about review 101 without an extra request.
func TestAsideReviewWindows(t *testing.T) {
	watchWorld(t)
	calls := 0
	RunGH = func(args ...string) ([]byte, error) {
		calls++
		q := strings.Join(args, " ")
		if calls == 2 {
			if !strings.Contains(q, "reviews?per_page=100&page=2") {
				t.Fatal(q)
			}
			return []byte(`[{"state":"COMMENTED","user":{"login":"other"}}]`), nil
		}
		for _, field := range []string{"reviews(last:100)", "firstReviews:reviews(first:100)", "reviewThreads(last:100"} {
			if !strings.Contains(q, field) {
				t.Fatal(q)
			}
		}
		middle := strings.Repeat(`{"author":{"login":"helper","__typename":"Bot"},"state":"COMMENTED"},`, 99)
		first := `{"author":{"login":"reviewer"},"state":"APPROVED","commit":{"oid":"a"}}`
		last := `{"author":{"login":"other","__typename":"User"},"state":"COMMENTED","submittedAt":"2027-01-01T12:00:00Z"}`
		return []byte(fmt.Sprintf(`{"data":{"repository":{"pullRequest":{"headRefOid":"a","comments":{"totalCount":0,"nodes":[]},"firstReviews":{"totalCount":101,"nodes":[%s,%s]},"reviews":{"totalCount":101,"nodes":[%s%s]},"reviewThreads":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}}`, first, strings.TrimSuffix(middle, ","), middle, last)), nil
	}
	p := WatchedPR{Repo: "example/shop", Number: 1, Head: "a", Checks: "failing", activity: &activityRead{complete: true}}
	if err := readReviews(&p); err != nil || calls != 2 || p.Review != "approved" || !p.activity.complete || p.activity.latest == 0 {
		t.Fatal(err, calls, p.Review, p.activity)
	}
}
