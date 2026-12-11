package github

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeHistory is what GitHub keeps of one PR's past, for the catch-up's
// reads: its timeline, each head's check-run attempts and statuses, and its
// reviews with their times.
type fakeHistory struct {
	timeline []map[string]any
	runs     map[string][]map[string]any // by head
	statuses map[string][]map[string]any
	reviews  []map[string]any
}

// withHistory serves the catch-up's reads from hist (by PR address) and
// everything else from g; it counts the timeline reads.
func withHistory(t *testing.T, g *fakeGitHub, hist map[string]*fakeHistory, timelines *atomic.Int32) {
	t.Helper()
	prev := RunGH
	RunGH = func(args ...string) ([]byte, error) {
		if args[0] == "api" && args[1] != "graphql" {
			path, query, _ := strings.Cut(args[1], "?")
			if strings.Contains(query, "page=") && !strings.Contains(query, "page=1") {
				return []byte("[]"), nil // everything fits the first page
			}
			for _, p := range g.prs {
				h := hist[p.url()]
				if h == nil {
					continue
				}
				commits := fmt.Sprintf("repos/%s/commits/", p.repo)
				switch {
				case path == fmt.Sprintf("repos/%s/issues/%d/timeline", p.repo, p.number):
					timelines.Add(1)
					return json.Marshal(h.timeline)
				case path == fmt.Sprintf("repos/%s/pulls/%d/reviews", p.repo, p.number):
					return json.Marshal(h.reviews)
				case strings.HasPrefix(path, commits) && strings.HasSuffix(path, "/check-runs") && strings.Contains(query, "filter=all"):
					sha := strings.TrimSuffix(strings.TrimPrefix(path, commits), "/check-runs")
					return json.Marshal(map[string]any{"check_runs": append([]map[string]any{}, h.runs[sha]...)})
				case strings.HasPrefix(path, commits) && strings.HasSuffix(path, "/statuses"):
					sha := strings.TrimSuffix(strings.TrimPrefix(path, commits), "/statuses")
					return json.Marshal(append([]map[string]any{}, h.statuses[sha]...))
				}
			}
		}
		return prev(args...)
	}
	t.Cleanup(func() { RunGH = prev })
}

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func run(name, conclusion string, started, completed time.Time) map[string]any {
	return map[string]any{"name": name, "status": "completed", "conclusion": conclusion, "started_at": ts(started), "completed_at": ts(completed)}
}

// gapEvents runs a full pass at now as ccs watch makes it, catching up after
// a gap of over six minutes, and returns the lines it wrote.
func gapEvents(t *testing.T, now time.Time) []PREvent {
	t.Helper()
	before, _ := os.ReadFile(PREventsPath())
	if err := watchPass("me", "o", now, passOpts{gapAfter: 6 * time.Minute}); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(PREventsPath())
	var got []PREvent
	for _, line := range strings.Split(strings.TrimSpace(string(after[len(before):])), "\n") {
		if line == "" {
			continue
		}
		var e PREvent
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("not JSON: %q", line)
		}
		got = append(got, e)
	}
	return got
}

func describe(es []PREvent, pr string) []string {
	var out []string
	for _, e := range es {
		if e.PR == pr {
			out = append(out, fmt.Sprintf("%s %s %s %v", e.Event, e.Head, e.At, e.CaughtUp))
		}
	}
	return out
}

// The Mac slept for two hours: one PR went red, was pushed again, went green
// and was approved; another went green, was approved and merged. Each step
// is written at its own time, in order, and the pass's own diff adds only
// what's new now.
func TestWatchCatchesUpAfterAGap(t *testing.T) {
	g := watchWorld(t)
	var timelines atomic.Int32
	t0 := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean"}
	pending(a)
	b := &fakePR{repo: "o/b", number: 2, state: "open", head: "b1", mergeable: "clean"}
	pending(b)
	g.prs = []*fakePR{a, b}
	hist := map[string]*fakeHistory{}
	withHistory(t, g, hist, &timelines)
	passEvents(t, t0) // seeds: both pending

	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	hist[a.url()] = &fakeHistory{
		timeline: []map[string]any{
			{"event": "committed", "sha": "h1", "committer": map[string]string{"date": ts(at(-60))}},
			{"event": "committed", "sha": "h2", "committer": map[string]string{"date": ts(at(30))}},
			{"event": "reviewed", "state": "approved"},
		},
		runs: map[string][]map[string]any{
			"h1": {run("test", "failure", at(-5), at(10))},
			"h2": {run("test", "failure", at(31), at(40)), run("test", "success", at(50), at(60))}, // failed, re-run green
		},
		reviews: []map[string]any{{"id": 7, "user": map[string]string{"login": "rev"}, "state": "APPROVED", "submitted_at": ts(at(70))}},
	}
	a.head, a.reviews = "h2", [][2]string{{"rev", "APPROVED"}}
	green(a)
	hist[b.url()] = &fakeHistory{
		timeline: []map[string]any{
			{"event": "committed", "sha": "b1", "committer": map[string]string{"date": ts(at(-60))}},
			{"event": "merged", "created_at": ts(at(90))},
			{"event": "closed", "created_at": ts(at(90))},
		},
		runs:    map[string][]map[string]any{"b1": {run("test", "success", at(-5), at(20))}},
		reviews: []map[string]any{{"id": 8, "user": map[string]string{"login": "rev"}, "state": "APPROVED", "submitted_at": ts(at(80))}},
	}
	b.state, b.mergedAt = "merged", at(90)

	got := gapEvents(t, at(120))
	wantA := []string{
		"checks_failing h1 " + ts(at(10)) + " true",
		"checks_failing h2 " + ts(at(40)) + " true", // a new head failing again
		"checks_passed h2 " + ts(at(60)) + " true",  // its re-run
		"approved h2 " + ts(at(70)) + " true",
		"ready h2 " + ts(at(120)) + " false", // the diff's own, now
	}
	if d := describe(got, a.url()); !slices.Equal(d, wantA) {
		t.Errorf("a's history:\n got %q\nwant %q", d, wantA)
	}
	wantB := []string{
		"checks_passed b1 " + ts(at(20)) + " true",
		"approved b1 " + ts(at(80)) + " true",
		"merged b1 " + ts(at(90)) + " false", // merged and closed keep their fields
	}
	if d := describe(got, b.url()); !slices.Equal(d, wantB) {
		t.Errorf("b's history:\n got %q\nwant %q", d, wantB)
	}
	for i := 1; i < len(got); i++ {
		if parseTime(got[i].At).Before(parseTime(got[i-1].At)) {
			t.Errorf("not in the order they happened: %s before %s", got[i-1].At, got[i].At)
		}
	}
	for _, e := range got {
		if e.Event == "checks_failing" && !slices.Equal(e.Checks, []string{"test"}) {
			t.Errorf("checks_failing names its checks: %+v", e)
		}
		if e.Event == "approved" && !slices.Equal(e.By, []string{"rev"}) {
			t.Errorf("approved names its reviewers: %+v", e)
		}
	}
	if n := timelines.Load(); n != 2 {
		t.Errorf("each PR's timeline read once: %d", n)
	}

	// The next pass, on time: no gap, no history read, nothing repeated.
	if got := gapEvents(t, at(123)); len(got) != 0 {
		t.Errorf("nothing new: %+v", got)
	}
	if n := timelines.Load(); n != 2 {
		t.Errorf("no catch-up without a gap: %d timeline reads", n)
	}
}

// A pass that wrote its events but couldn't save its state is run again:
// the events it caught up on aren't written twice.
func TestWatchCatchUpWritesNothingTwice(t *testing.T) {
	g := watchWorld(t)
	var timelines atomic.Int32
	t0 := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean"}
	pending(a)
	g.prs = []*fakePR{a}
	hist := map[string]*fakeHistory{}
	withHistory(t, g, hist, &timelines)
	passEvents(t, t0)
	saved, err := os.ReadFile(PRWatchStatePath())
	if err != nil {
		t.Fatal(err)
	}
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	hist[a.url()] = &fakeHistory{
		timeline: []map[string]any{{"event": "committed", "sha": "h1", "committer": map[string]string{"date": ts(at(-60))}}},
		runs:     map[string][]map[string]any{"h1": {run("test", "failure", at(-5), at(10)), run("test", "success", at(20), at(30))}},
	}
	green(a)
	first := gapEvents(t, at(60))
	if d := describe(first, a.url()); !slices.Equal(d, []string{"checks_failing h1 " + ts(at(10)) + " true", "checks_passed h1 " + ts(at(30)) + " true", "needs_review h1 " + ts(at(60)) + " false"}) {
		t.Errorf("red then green on one head, by its re-run: %q", d)
	}
	if err := os.WriteFile(PRWatchStatePath(), saved, 0o600); err != nil { // as if that pass hadn't saved
		t.Fatal(err)
	}
	for _, e := range gapEvents(t, at(61)) {
		if e.CaughtUp {
			t.Errorf("written again: %+v", e)
		}
	}
}

// A PR whose history can't be read is diffed as without the catch-up.
func TestWatchCatchUpFallsBackToTheDiff(t *testing.T) {
	g := watchWorld(t)
	t0 := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean"}
	pending(a)
	g.prs = []*fakePR{a}
	passEvents(t, t0) // no history served: the timeline read fails
	a.runs = [][3]string{{"test", "completed", "failure"}}
	got := gapEvents(t, t0.Add(time.Hour))
	if d := describe(got, a.url()); !slices.Equal(d, []string{"checks_failing h1 " + ts(t0.Add(time.Hour)) + " false"}) {
		t.Errorf("the end state, now: %q", d)
	}
}
