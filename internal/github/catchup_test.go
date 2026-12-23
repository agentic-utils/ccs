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

// A gap counts from the end of the last full pass, never its start; a state
// from before Finished was kept counts from Updated.
func TestGappedCountsFromThePassEnd(t *testing.T) {
	t0 := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	slow := PRWatchState{Updated: t0, Finished: t0.Add(7 * time.Minute)} // a seven-minute pass
	if gapped(slow, t0.Add(10*time.Minute), 6*time.Minute) {
		t.Error("three minutes after a slow pass ended is no gap")
	}
	if !gapped(slow, t0.Add(14*time.Minute), 6*time.Minute) {
		t.Error("seven minutes after it ended is a gap")
	}
	if old := (PRWatchState{Updated: t0}); !gapped(old, t0.Add(10*time.Minute), 6*time.Minute) {
		t.Error("an older state counts from Updated")
	}
	if gapped(slow, t0.Add(time.Hour), 0) {
		t.Error("0 never catches up")
	}
}

// A full pass that took longer than the gap doesn't make the next pass a
// catch-up: each catch-up reads every PR's history and takes longer still,
// so every pass after one slow pass caught up.
func TestWatchSlowPassIsNotAGap(t *testing.T) {
	g := watchWorld(t)
	var timelines atomic.Int32
	t0 := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean"}
	pending(a)
	g.prs = []*fakePR{a}
	hist := map[string]*fakeHistory{a.url(): {timeline: []map[string]any{{"event": "committed", "sha": "h1", "committer": map[string]string{"date": ts(t0.Add(-time.Hour))}}}}}
	withHistory(t, g, hist, &timelines)
	passEvents(t, t0)
	s, ok := LoadPRWatchState()
	if !ok || s.Finished.Before(s.Updated) {
		t.Fatalf("a full pass records when it ended: %+v", s)
	}
	s.Finished = t0.Add(7 * time.Minute) // as if the pass took seven minutes
	if err := SavePRWatchState(s); err != nil {
		t.Fatal(err)
	}
	gapEvents(t, t0.Add(10*time.Minute)) // ten minutes after it started, three after it ended
	if n := timelines.Load(); n != 0 {
		t.Errorf("no catch-up three minutes after the last pass ended: %d timeline reads", n)
	}
	s, _ = LoadPRWatchState()
	s.Finished = time.Time{} // a state from an older ccs: counted from Updated
	if err := SavePRWatchState(s); err != nil {
		t.Fatal(err)
	}
	gapEvents(t, t0.Add(20*time.Minute))
	if n := timelines.Load(); n != 1 {
		t.Errorf("an older state's gap counts from Updated: %d timeline reads", n)
	}
}

// A catch-up reads the PRs' histories in parallel, prWatchParallel at most at
// once, before the diff: read in the diff, one PR after another, a catch-up
// over a hundred PRs took about seven minutes.
func TestWatchCatchUpReadsHistoriesInParallel(t *testing.T) {
	g := watchWorld(t)
	var timelines atomic.Int32
	t0 := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	hist := map[string]*fakeHistory{}
	for i := range 3 * prWatchParallel {
		p := &fakePR{repo: fmt.Sprintf("o/r%d", i), number: i + 1, state: "open", head: fmt.Sprintf("h%d", i), mergeable: "clean"}
		pending(p)
		g.prs = append(g.prs, p)
		hist[p.url()] = &fakeHistory{timeline: []map[string]any{{"event": "committed", "sha": p.head, "committer": map[string]string{"date": ts(t0.Add(-time.Hour))}}}}
	}
	withHistory(t, g, hist, &timelines)
	passEvents(t, t0)
	var inFlight, most atomic.Int32
	served := RunGH
	RunGH = func(args ...string) ([]byte, error) {
		if len(args) > 1 && strings.HasSuffix(strings.SplitN(args[1], "?", 2)[0], "/timeline") {
			n := inFlight.Add(1)
			defer inFlight.Add(-1)
			for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
			}
			time.Sleep(20 * time.Millisecond)
		}
		return served(args...)
	}
	t.Cleanup(func() { RunGH = served })
	gapEvents(t, t0.Add(time.Hour))
	if n := timelines.Load(); n != int32(len(g.prs)) {
		t.Errorf("each PR's history read once: %d of %d", n, len(g.prs))
	}
	if m := most.Load(); m < 2 || m > prWatchParallel {
		t.Errorf("histories read %d at once, want between 2 and %d", m, prWatchParallel)
	}
}

func TestCatchUpStaggeredChecks(t *testing.T) {
	from := time.Unix(1700000000, 0).UTC()
	at := func(i time.Duration) time.Time { return from.Add(i * time.Minute) }
	run := func(name, result string, start time.Duration) checkRunAt {
		return checkRunAt{Name: name, Status: "completed", Conclusion: result, StartedAt: ts(at(start)), CompletedAt: ts(at(start + 1))}
	}
	r := &replay{heads: []replayHead{
		{sha: "a", runs: []checkRunAt{
			run("build", "success", 1), run("test", "success", 3),
			run("lint", "failure", 5), run("lint", "failure", 7),
			run("lint", "success", 9),
		}},
		{sha: "b", arrived: at(11), statuses: []statusAt{
			{Context: "test", State: "success", CreatedAt: ts(at(11))},
			{Context: "test", State: "pending", CreatedAt: ts(at(12))},
		}},
	}}
	was := WatchedPR{Head: "a", Checks: "success"}
	events, seen := catchUp(&was, was, true, from, at(13), "", r)
	want := []string{
		"checks_failing a " + ts(at(6)) + " true",
		"checks_passed a " + ts(at(10)) + " true",
		"checks_passed b " + ts(at(11)) + " true",
	}
	if got := describe(events, was.URL); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if seen.Head != "b" || seen.Checks != "success" {
		t.Errorf("final diff baseline = %s %s", seen.Head, seen.Checks)
	}
}
