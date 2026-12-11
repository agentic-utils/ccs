package github

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestSupersededCancels(t *testing.T) {
	names := []string{"approval", "approval", "test", "test", "lint", "lint", "build"}
	concl := []string{"cancelled", "success", "failure", "success", "CANCELLED", "cancelled", "cancelled"}
	started := []string{"2026-12-11T09:36:58Z", "2026-12-11T09:37:10Z", "2026-12-11T09:00:00Z", "2026-12-11T09:05:00Z", "", "2026-12-11T09:00:00Z", "2026-12-11T09:00:00Z"}
	got := supersededCancels(names, concl, started)
	want := []bool{
		true,  // cancelled, then a later run of the same name
		false, // the later run itself
		false, // a failure is never forgiven, however much ran after it
		false,
		false, // no start time: never forgiven
		false, // the newest of its name
		false, // the only one of its name
	}
	if !slices.Equal(got, want) {
		t.Errorf("supersededCancels = %v, want %v", got, want)
	}
}

// A cancelled run that a later run of the same check replaced, as
// concurrency cancel-in-progress does when a review lands seconds after a
// push, isn't a failing check; a cancellation with nothing after it still is.
func TestWatchReplacedCancellationIsNotFailing(t *testing.T) {
	g := watchWorld(t)
	now := time.Now()
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "blocked"}
	b := &fakePR{repo: "o/b", number: 2, state: "open", head: "b1", mergeable: "blocked"}
	pending(a)
	pending(b)
	g.prs = []*fakePR{a, b}
	passEvents(t, now)
	a.runs = [][3]string{{"approval", "completed", "cancelled"}, {"approval", "completed", "success"}, {"test", "completed", "success"}}
	a.started = []string{"2026-12-11T09:36:58Z", "2026-12-11T09:37:10Z", "2026-12-11T09:37:10Z"}
	b.runs = [][3]string{{"approval", "completed", "cancelled"}, {"test", "completed", "success"}}
	b.started = []string{"2026-12-11T09:36:58Z", "2026-12-11T09:37:10Z"}
	got := passEvents(t, now.Add(3*time.Minute))
	if slices.Contains(got, "checks_failing "+a.url()) {
		t.Errorf("a replaced cancellation reported as failing: %v", got)
	}
	if !slices.Contains(got, "checks_failing "+b.url()) {
		t.Errorf("a cancellation nothing replaced isn't failing: %v", got)
	}
}

// GitHub's rollup says FAILURE for a replaced cancellation; QueryPRs reads
// past it to what the other checks say, and keeps a real failure failing.
func TestQueryPRsForgivesAReplacedCancellation(t *testing.T) {
	dir := t.TempDir()
	gh := filepath.Join(dir, "gh")
	node := func(n int, contexts string) string {
		return `"p` + string(rune('0'+n-1)) + `":{"pullRequest":{"number":` + string(rune('0'+n)) + `,"title":"t","state":"OPEN","isDraft":false,"mergeStateStatus":"BLOCKED","reviewDecision":"","reviewThreads":{"totalCount":0,"nodes":[]},"commits":{"nodes":[{"commit":{"statusCheckRollup":{"state":"FAILURE","contexts":{"nodes":[` + contexts + `]}}}}]}}}`
	}
	cancelled := `{"name":"approval","conclusion":"CANCELLED","startedAt":"2026-12-11T09:36:58Z"}`
	os.WriteFile(gh, []byte(`#!/bin/sh
echo '{"data":{"viewer":{"login":"me"},`+
		node(1, cancelled+`,{"name":"approval","conclusion":"SUCCESS","startedAt":"2026-12-11T09:37:10Z"}`)+`,`+
		node(2, cancelled+`,{"name":"approval","conclusion":"SUCCESS","startedAt":"2026-12-11T09:37:10Z"},{"name":"test","conclusion":"","startedAt":"2026-12-11T09:37:10Z"}`)+`,`+
		node(3, cancelled+`,{"name":"approval","conclusion":"SUCCESS","startedAt":"2026-12-11T09:37:10Z"},{"name":"test","conclusion":"FAILURE","startedAt":"2026-12-11T09:37:10Z"}`)+`}}'
`), 0o755)
	urls := []string{"https://github.com/o/r/pull/1", "https://github.com/o/r/pull/2", "https://github.com/o/r/pull/3"}
	got, err := QueryPRs(gh, urls)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"SUCCESS", "PENDING", "FAILURE"} {
		if p := got[urls[i]]; p.Checks != want {
			t.Errorf("PR %d: Checks = %q (failing %v), want %q", i+1, p.Checks, p.Failing, want)
		}
	}
	if f := got[urls[2]].Failing; !slices.Equal(f, []string{"test"}) {
		t.Errorf("only the real failure is failing: %v", f)
	}
}
