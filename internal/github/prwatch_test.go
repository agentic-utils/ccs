package github

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// fakePR is one PR in fakeGitHub.
type fakePR struct {
	repo        string
	number      int
	state       string // open, merged, closed
	head        string
	draft       bool
	mergeable   string
	runs        [][3]string // name, status, conclusion
	started     []string    // runs[i]'s started_at, when set
	reviews     [][2]string // login, state
	reviewOn    []string    // reviews[i]'s commit_id, when set and not empty
	mergedAt    time.Time
	createdAt   time.Time // what the search says; zero leaves it out
	autoMerge   bool      // GitHub will merge it by itself
	failDetails bool
	unresolved  int          // review threads not resolved, each last commented on by a reviewer
	threadsFail bool         // the GraphQL thread count fails
	threads     []fakeThread // when set, the unresolved threads instead of unresolved
	updatedAt   string       // what the search says; empty leaves it out
	base        string       // its base branch; empty leaves it out
	decision    string       // GitHub's reviewDecision, answered with the threads; empty works it out (reviewDecision)
	noReview    bool         // its base requires no review: GitHub's reviewDecision is null
	queue       string       // its merge queue entry's state; empty is not in a queue
	hasQueue    bool         // its base has a merge queue
	dequeued    string       // why the queue removed it, with nothing pushed since
	statuses    [][2]string  // commit statuses on its head: context, state
	listedDraft *bool        // what the search says of draft, when it lags the pull; nil is draft
	body        string       // the pull's body
}

// fakeThread is an unresolved review thread: its id, last comment id and who wrote it.
type fakeThread struct {
	id   string
	last int64
	by   string
}

func (p *fakePR) url() string { return fmt.Sprintf("https://github.com/%s/pull/%d", p.repo, p.number) }

// reviewDecision is GitHub's: null when its base requires no review.
func (p *fakePR) reviewDecision() any {
	if p.noReview {
		return nil
	}
	if p.decision != "" {
		return p.decision
	}
	latest := map[string]string{}
	for _, r := range p.reviews {
		latest[r[0]] = r[1]
	}
	d := "REVIEW_REQUIRED"
	for _, s := range latest {
		switch s {
		case "CHANGES_REQUESTED":
			return s
		case "APPROVED":
			d = s
		}
	}
	return d
}

// queueFields is what GitHub's GraphQL says of its merge state and queue.
func (p *fakePR) queueFields() map[string]any {
	m := map[string]any{"mergeStateStatus": strings.ToUpper(p.mergeable), "isInMergeQueue": p.queue != "", "isMergeQueueEnabled": p.hasQueue}
	if p.queue != "" {
		m["mergeQueueEntry"] = map[string]any{"state": p.queue}
	}
	if p.dequeued != "" {
		m["timelineItems"] = map[string]any{"nodes": []map[string]any{{"__typename": "RemovedFromMergeQueueEvent", "reason": p.dequeued}}}
	}
	return m
}

// fakeGitHub answers the gh calls the watcher makes; mergedSince records the
// merged-at filters it was asked for.
type fakeGitHub struct {
	sync.Mutex
	prs         []*fakePR
	searchFails bool
	mergedSince []string
	hideMerged  string // a merged PR the merged search leaves out (search lag)
	staleOpen   string // an ended PR the open search still lists (search lag)
	// byOwner: the search keeps only repos of the owners --owner names
	// (any, with none); searchOwners records each search's, comma-joined.
	byOwner      bool
	searchOwners []string
	queueAsks    int // refreshQueues' queries
}

var queueQuery = regexp.MustCompile(`(p\d+):repository\(owner:"([^"]+)",name:"([^"]+)"\)\{pullRequest\(number:(\d+)\)`)

func (g *fakeGitHub) run(args ...string) ([]byte, error) {
	g.Lock()
	defer g.Unlock()
	if args[0] == "search" {
		if g.searchFails {
			return nil, errors.New("rate limited")
		}
		var rows []map[string]any
		filter := args[len(args)-2:]
		var owners []string
		for i, a := range args[:len(args)-1] {
			if a == "--owner" {
				owners = append(owners, args[i+1])
			}
		}
		g.searchOwners = append(g.searchOwners, strings.Join(owners, ","))
		for _, p := range g.prs {
			if o, _, _ := strings.Cut(p.repo, "/"); g.byOwner && len(owners) > 0 && !slices.Contains(owners, o) {
				continue
			}
			switch filter[0] {
			case "--state":
				if p.state != "open" && p.url() != g.staleOpen {
					continue
				}
			case "--merged-at":
				since, _ := time.Parse(time.RFC3339, strings.TrimPrefix(filter[1], ">="))
				if p.state != "merged" || p.mergedAt.Before(since) || p.url() == g.hideMerged {
					continue
				}
			}
			listed := p.draft
			if p.listedDraft != nil {
				listed = *p.listedDraft
			}
			row := map[string]any{"url": p.url(), "title": "t" + fmt.Sprint(p.number), "number": p.number, "isDraft": listed, "updatedAt": p.updatedAt, "repository": map[string]string{"nameWithOwner": p.repo}, "closedAt": "0001-01-01T00:00:00Z"}
			if !p.createdAt.IsZero() {
				row["createdAt"] = p.createdAt.UTC().Format(time.RFC3339)
			}
			if p.state == "merged" {
				row["closedAt"] = p.mergedAt.UTC().Format(time.RFC3339)
			}
			rows = append(rows, row)
		}
		if filter[0] == "--merged-at" {
			g.mergedSince = append(g.mergedSince, filter[1])
		}
		rows = append(rows, map[string]any{"url": "  "}) // a blank row is dropped
		return json.Marshal(rows)
	}
	if args[1] == "graphql" {
		if asked := queueQuery.FindAllStringSubmatch(args[len(args)-1], -1); asked != nil { // refreshQueues
			g.queueAsks++
			data := map[string]any{}
			for _, a := range asked {
				for _, p := range g.prs {
					if p.repo == a[2]+"/"+a[3] && fmt.Sprint(p.number) == a[4] {
						data[a[1]] = map[string]any{"pullRequest": p.queueFields()}
					}
				}
			}
			return json.Marshal(map[string]any{"data": data})
		}
		var owner, name, number string
		for i, a := range args {
			if a == "-F" {
				k, v, _ := strings.Cut(args[i+1], "=")
				switch k {
				case "owner":
					owner = v
				case "name":
					name = v
				case "number":
					number = v
				}
			}
		}
		for _, p := range g.prs {
			if p.repo == owner+"/"+name && fmt.Sprint(p.number) == number {
				if p.threadsFail {
					return nil, errors.New("RESOURCE_LIMITS_EXCEEDED")
				}
				comment := func(id int64, by string) map[string]any {
					return map[string]any{"nodes": []map[string]any{{"databaseId": id, "author": map[string]string{"login": by}}}}
				}
				nodes := []map[string]any{{"id": "resolved", "isResolved": true, "comments": comment(1, "reviewer")}} // one resolved thread besides
				threads := p.threads
				if threads == nil {
					for i := range p.unresolved {
						threads = append(threads, fakeThread{fmt.Sprintf("T%d", i), int64(100 + i), "reviewer"})
					}
				}
				for _, t := range threads {
					nodes = append(nodes, map[string]any{"id": t.id, "isResolved": false, "comments": comment(t.last, t.by)})
				}
				start := 0 // served 100 a page, the cursor being the next index
				for i, a := range args {
					if a == "-f" && strings.HasPrefix(args[i+1], "after=") {
						start, _ = strconv.Atoi(strings.TrimPrefix(args[i+1], "after="))
					}
				}
				end := min(start+100, len(nodes))
				more := end < len(nodes)
				pull := p.queueFields()
				pull["reviewDecision"] = p.reviewDecision()
				pull["reviewThreads"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": more, "endCursor": fmt.Sprint(end)}, "nodes": nodes[start:end]}
				return json.Marshal(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": pull}}})
			}
		}
		return nil, fmt.Errorf("unexpected graphql %v", args)
	}
	path, query, _ := strings.Cut(args[1], "?")
	page := func(n int) (int, int) { // REST paging from per_page and page, as GitHub serves it
		vals, _ := url.ParseQuery(query)
		per, _ := strconv.Atoi(vals.Get("per_page"))
		pg, _ := strconv.Atoi(vals.Get("page"))
		if per == 0 {
			per = 30
		}
		pg = max(pg, 1)
		return min((pg-1)*per, n), min(pg*per, n)
	}
	for _, p := range g.prs {
		base := fmt.Sprintf("repos/%s/pulls/%d", p.repo, p.number)
		commit := fmt.Sprintf("repos/%s/commits/%s/", p.repo, p.head)
		switch {
		case p.failDetails && strings.HasPrefix(path, "repos/"+p.repo):
			return nil, errors.New("502")
		case path == base:
			merged := ""
			if p.state == "merged" {
				merged = p.mergedAt.Format(time.RFC3339)
			}
			state := "open"
			if p.state != "open" {
				state = "closed"
			}
			pull := map[string]any{"draft": p.draft, "mergeable_state": p.mergeable, "head": map[string]string{"sha": p.head}, "state": state, "merged_at": merged, "auto_merge": nil, "body": p.body}
			if p.base != "" {
				pull["base"] = map[string]string{"ref": p.base}
			}
			if p.updatedAt != "" {
				pull["updated_at"] = p.updatedAt
			}
			if p.autoMerge {
				pull["auto_merge"] = map[string]string{"merge_method": "merge"}
			}
			return json.Marshal(pull)
		case strings.HasPrefix(path, commit+"check-runs"):
			var runs []map[string]string
			for i, r := range p.runs {
				run := map[string]string{"name": r[0], "status": r[1], "conclusion": r[2]}
				if i < len(p.started) {
					run["started_at"] = p.started[i]
				}
				runs = append(runs, run)
			}
			a, b := page(len(runs))
			return json.Marshal(map[string]any{"check_runs": runs[a:b]})
		case path == commit+"status":
			sts := []map[string]string{}
			for _, s := range p.statuses {
				sts = append(sts, map[string]string{"context": s[0], "state": s[1]})
			}
			return json.Marshal(map[string]any{"statuses": sts})
		case strings.HasPrefix(path, base+"/reviews"):
			var rs []map[string]any
			for i, r := range p.reviews {
				rv := map[string]any{"user": map[string]string{"login": r[0]}, "state": r[1]}
				if i < len(p.reviewOn) && p.reviewOn[i] != "" {
					rv["commit_id"] = p.reviewOn[i]
				}
				rs = append(rs, rv)
			}
			a, b := page(len(rs))
			return json.Marshal(rs[a:b])
		}
	}
	return nil, fmt.Errorf("unexpected gh %v", args)
}

// watchWorld stubs gh with a fake GitHub and points the watcher's files at a
// fresh directory.
func watchWorld(t *testing.T) *fakeGitHub {
	t.Helper()
	g := &fakeGitHub{}
	oldRun, oldSettings, oldLog := RunGH, state.SettingsPath, state.UpdateLogPath
	dir := t.TempDir()
	RunGH, state.SettingsPath, state.UpdateLogPath = g.run, dir+"/settings.json", dir+"/update.log"
	t.Cleanup(func() { RunGH, state.SettingsPath, state.UpdateLogPath = oldRun, oldSettings, oldLog })
	return g
}

// passEvents runs one pass at now and returns its events as "event url" lines.
func passEvents(t *testing.T, now time.Time) []string {
	t.Helper()
	before, _ := os.ReadFile(PREventsPath())
	if err := WatchPass("me", "o", now); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(PREventsPath())
	var got []string
	for _, line := range strings.Split(strings.TrimSpace(string(after[len(before):])), "\n") {
		if line == "" {
			continue
		}
		var e PREvent
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("not JSON: %q", line)
		}
		got = append(got, strings.TrimSpace(e.Event+" "+e.PR))
	}
	return got
}

func green(p *fakePR)   { p.runs = [][3]string{{"test", "completed", "success"}} }
func pending(p *fakePR) { p.runs = [][3]string{{"test", "in_progress", ""}} }

func TestWatchSeedsQuietly(t *testing.T) {
	g := watchWorld(t)
	now := time.Now()
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean"}
	green(a)
	old := &fakePR{repo: "o/a", number: 2, state: "merged", head: "h2", mergedAt: now.Add(-time.Hour)}
	g.prs = []*fakePR{a, old}
	// The first pass says it started, and which PRs await review already
	// (a consumer starting with it must know); nothing else.
	if got := passEvents(t, now); !slices.Equal(got, []string{"watch_started", "needs_review " + a.url()}) {
		t.Errorf("the first pass says it started and what awaits review: %v", got)
	}
	if got := passEvents(t, now.Add(3*time.Minute)); len(got) != 0 {
		t.Errorf("nothing changed, nothing reported, and a PR green before the start isn't asked about: %v", got)
	}
	s, ok := LoadPRWatchState()
	if !ok || s.Updated.IsZero() || s.PRs[a.url()].Checks != "success" {
		t.Errorf("state is readable with its freshness: %+v", s)
	}
}

func TestWatchTransitions(t *testing.T) {
	g := watchWorld(t)
	now := time.Now()
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean"}
	pending(a)
	g.prs = []*fakePR{a}
	passEvents(t, now)
	step := func(want ...string) {
		t.Helper()
		now = now.Add(3 * time.Minute)
		got := passEvents(t, now)
		for i := range got {
			got[i] = strings.Fields(got[i])[0]
		}
		if !slices.Equal(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	}
	b := &fakePR{repo: "o/b", number: 7, state: "open", head: "b1", mergeable: "clean"}
	pending(b)
	g.prs = append(g.prs, b)
	step("new")
	a.runs = [][3]string{{"lint", "completed", "success"}, {"test", "completed", "failure"}}
	step("checks_failing")
	step() // still failing, same head: once
	a.head = "h2"
	a.runs = [][3]string{{"test", "completed", "failure"}}
	step("checks_failing") // a new commit that fails again
	green(a)
	step("checks_passed", "needs_review")
	a.mergeable = "unknown"
	step() // mergeability still being worked out: no change
	a.mergeable = "dirty"
	step("conflicts")
	a.mergeable = "unknown"
	step() // keeps the conflict, no repeat
	a.mergeable = "clean"
	a.reviews = [][2]string{{"rev", "COMMENTED"}, {"rev", "APPROVED"}}
	step("review_not_needed", "approved", "ready") // approved: no longer awaiting review
	a.head = "h3"
	a.reviews = [][2]string{{"rev", "DISMISSED"}}
	step("needs_review") // new head, approval dismissed: asked again
	a.state, a.mergedAt = "merged", now
	b.state = "closed"
	step("review_not_needed", "merged", "closed") // a was awaiting review again at h3
	step()                                        // never again
}

func TestWatchSaysAReviewersVerdictAsItLands(t *testing.T) {
	g := watchWorld(t)
	now := time.Now()
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean"}
	pending(a) // checks still running: neither ready nor needs_review can speak
	g.prs = []*fakePR{a}
	passEvents(t, now)
	verdict := func(want string, by ...string) {
		t.Helper()
		now = now.Add(3 * time.Minute)
		before, _ := os.ReadFile(PREventsPath())
		if err := WatchPass("me", "o", now); err != nil {
			t.Fatal(err)
		}
		after, _ := os.ReadFile(PREventsPath())
		lines := strings.Fields(strings.TrimSpace(string(after[len(before):])))
		if want == "" {
			if len(lines) != 0 {
				t.Errorf("nothing new to say: %s", lines)
			}
			return
		}
		var e PREvent
		if len(lines) != 1 || json.Unmarshal([]byte(lines[0]), &e) != nil || e.Event != want || e.Review != want || !slices.Equal(e.By, by) {
			t.Errorf("want %s by %v, got %s", want, by, lines)
		}
	}
	a.reviews = [][2]string{{"zed", "APPROVED"}, {"amy", "COMMENTED"}}
	verdict("approved", "zed")
	verdict("") // said once
	a.reviews = append(a.reviews, [2]string{"amy", "APPROVED"})
	verdict("") // a second approval changes nothing
	a.reviews = append(a.reviews, [2]string{"amy", "CHANGES_REQUESTED"})
	verdict("changes_requested", "amy") // one reviewer asking for changes outweighs an approval
	a.reviews = append(a.reviews, [2]string{"amy", "APPROVED"})
	verdict("approved", "amy", "zed")
	a.reviews = append(a.reviews, [2]string{"amy", "DISMISSED"}, [2]string{"zed", "DISMISSED"})
	verdict("") // back to needing a review: needs_review's to say, once the checks pass
}

func TestWatchMergedWindow(t *testing.T) {
	g := watchWorld(t)
	start := time.Now()
	g.prs = []*fakePR{{repo: "o/a", number: 1, state: "merged", mergedAt: start.Add(-48 * time.Hour)}}
	passEvents(t, start)
	// days later, a merge from before the watch started is still not news,
	// and the search never looks back past the window.
	later := start.Add(5 * 24 * time.Hour)
	if got := passEvents(t, later); len(got) != 0 {
		t.Errorf("an old merge is never new: %v", got)
	}
	last := g.mergedSince[len(g.mergedSince)-1]
	if since, _ := time.Parse(time.RFC3339, strings.TrimPrefix(last, ">=")); since.Before(later.Add(-MergedWindow - time.Second)) {
		t.Errorf("merged search looks back at most mergedWindow: %s", last)
	}
	// a PR opened and merged between two passes is reported once.
	g.prs = append(g.prs, &fakePR{repo: "o/a", number: 3, state: "merged", mergedAt: later.Add(time.Minute)})
	if got := passEvents(t, later.Add(3*time.Minute)); !slices.Equal(got, []string{"merged https://github.com/o/a/pull/3"}) {
		t.Errorf("got %v", got)
	}
	if got := passEvents(t, later.Add(6*time.Minute)); len(got) != 0 {
		t.Errorf("reported once: %v", got)
	}
}

func TestWatchFailuresChangeNothing(t *testing.T) {
	g := watchWorld(t)
	now := time.Now()
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean"}
	pending(a)
	g.prs = []*fakePR{a}
	passEvents(t, now)
	g.searchFails = true
	if err := WatchPass("me", "o", now.Add(time.Minute)); err == nil {
		t.Error("a failed search is an error")
	}
	g.searchFails = false
	a.failDetails = true
	green(a)
	if got := passEvents(t, now.Add(2*time.Minute)); len(got) != 0 {
		t.Errorf("a PR that couldn't be read reports nothing: %v", got)
	}
	a.failDetails = false
	if got := passEvents(t, now.Add(3*time.Minute)); !slices.Contains(got, "checks_passed "+a.url()) {
		t.Errorf("the change is reported once it can be read, not lost: %v", got)
	}
}

func TestWatchRestartDoesntReplay(t *testing.T) {
	g := watchWorld(t)
	now := time.Now()
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean"}
	pending(a)
	g.prs = []*fakePR{a}
	passEvents(t, now)
	green(a)
	passEvents(t, now.Add(time.Minute))
	// a new process reads the same state file: nothing is reported again
	if got := passEvents(t, now.Add(2*time.Minute)); len(got) != 0 {
		t.Errorf("restart replays nothing: %v", got)
	}
	// a change while it was down is reported, not lost
	a.state, a.mergedAt = "merged", now.Add(time.Hour)
	if got := passEvents(t, now.Add(2*time.Hour)); !slices.Equal(got, []string{"review_not_needed " + a.url(), "merged " + a.url()}) {
		t.Errorf("got %v", got)
	}
}

func TestWatchSingleInstance(t *testing.T) {
	watchWorld(t)
	f, err := LockPRWatch()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LockPRWatch(); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Errorf("a second watcher is refused: %v", err)
	}
	f.Close()
	g, err := LockPRWatch()
	if err != nil {
		t.Errorf("free again once the first exits: %v", err)
	}
	g.Close()
}

func TestWatchAnyFailedCheckIsNotReady(t *testing.T) {
	g := watchWorld(t)
	now := time.Now()
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "unstable", reviews: [][2]string{{"rev", "APPROVED"}}}
	b := &fakePR{repo: "o/b", number: 2, state: "open", head: "b1", mergeable: "unstable"}
	pending(a)
	pending(b)
	g.prs = []*fakePR{a, b}
	passEvents(t, now)
	// GitHub calls these mergeable (unstable), but setup failed and the
	// rest were skipped: not ready, never asked to review.
	for _, p := range []*fakePR{a, b} {
		p.runs = [][3]string{{"setup", "completed", "failure"}, {"build", "completed", "skipped"}, {"lint", "completed", "success"}}
	}
	got := passEvents(t, now.Add(3*time.Minute))
	if !slices.Equal(got, []string{"checks_failing " + a.url(), "checks_failing " + b.url()}) {
		t.Errorf("any failed check is checks_failing, never ready or needs_review: %v", got)
	}
}

func TestWatchUnresolvedThreads(t *testing.T) {
	g := watchWorld(t)
	pr := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean", runs: [][3]string{{"test", "completed", "success"}}}
	g.prs = []*fakePR{pr}
	now := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	pass := func() []string {
		t.Helper()
		now = now.Add(3 * time.Minute)
		got := passEvents(t, now)
		for i := range got {
			got[i] = strings.Fields(got[i])[0]
		}
		return got
	}
	pass() // seeds: green, no review, no thread, so no event even then

	pr.unresolved = 2
	pr.head = "h2" // a new head: needs_review would fire again, but threads are open
	// It was awaiting review (needs_review at the seed): a new head says it
	// no longer is, then the threads.
	if got := pass(); !slices.Equal(got, []string{"review_not_needed", "threads_unresolved", "threads_unanswered"}) {
		t.Errorf("open threads: %v, want review_not_needed, threads_unresolved, threads_unanswered and no needs_review", got)
	}
	if data, _ := os.ReadFile(PREventsPath()); !strings.Contains(string(data), `"event":"review_not_needed"`) || !strings.Contains(string(data), `"reason":"new_head"`) {
		t.Errorf("review_not_needed says why: %s", data)
	}
	if data, _ := os.ReadFile(PREventsPath()); !strings.Contains(string(data), `"event":"threads_unresolved","pr":"https://github.com/o/a/pull/1"`) || !strings.Contains(string(data), `"unresolved":2`) {
		t.Errorf("the event carries the count: %s", data)
	}
	if st, _ := LoadPRWatchState(); st.PRs[pr.url()].NeedsReview() {
		t.Error("a PR with unresolved threads never needs review")
	}

	pr.threadsFail = true // unknown: no change, no events, count kept
	if got := pass(); len(got) != 0 {
		t.Errorf("a failed count changes nothing: %v", got)
	}
	if st, _ := LoadPRWatchState(); st.PRs[pr.url()].Threads == nil || *st.PRs[pr.url()].Threads != 2 {
		t.Errorf("the last count is kept: %+v", st.PRs[pr.url()])
	}

	pr.threadsFail, pr.unresolved = false, 0
	if got := pass(); !slices.Equal(got, []string{"threads_resolved", "needs_review"}) {
		t.Errorf("resolved: %v, want threads_resolved then needs_review", got)
	}

	pr.runs = [][3]string{{"test", "completed", "failure"}}
	pr.head, pr.unresolved = "h3", 1 // not counted while checks fail
	if got := pass(); !slices.Equal(got, []string{"review_not_needed", "checks_failing"}) {
		t.Errorf("failing checks: %v", got)
	}
}

func TestNeedsReviewIsRecheckedAndEndsWithReviewNotNeeded(t *testing.T) {
	g := watchWorld(t)
	now := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean"}
	pending(a)
	g.prs = []*fakePR{a}
	passEvents(t, now) // seed: not green yet

	// The pass says green and waiting, but GitHub, asked again just before
	// the event, has it approved: no needs_review.
	green(a)
	old := ReviewRecheck
	t.Cleanup(func() { ReviewRecheck = old })
	ReviewRecheck = func(p WatchedPR) (*WatchedPR, error) { p.Review = "approved"; return &p, nil }
	if got := passEvents(t, now.Add(3*time.Minute)); slices.Contains(got, "needs_review "+a.url()) {
		t.Errorf("stale pass data never says awaiting review: %v", got)
	}
	ReviewRecheck = old
	if got := passEvents(t, now.Add(6*time.Minute)); !slices.Contains(got, "needs_review "+a.url()) {
		t.Errorf("asked again next pass, and still waiting: %v", got)
	}
	if st, _ := LoadPRWatchState(); !st.PRs[a.url()].Awaiting || st.Version != PRWatchVersion {
		t.Errorf("awaiting is kept: %+v", st.PRs[a.url()])
	}

	a.draft = true
	got := passEvents(t, now.Add(9*time.Minute))
	data, _ := os.ReadFile(PREventsPath())
	if !slices.Contains(got, "review_not_needed "+a.url()) || !strings.Contains(string(data), `"reason":"draft"`) {
		t.Errorf("leaving it says so, with why: %v\n%s", got, data)
	}
	if got := passEvents(t, now.Add(12*time.Minute)); len(got) != 0 {
		t.Errorf("said once: %v", got)
	}
}

func TestWatchStateFromBeforeAwaitingIsMigratedQuietly(t *testing.T) {
	g := watchWorld(t)
	now := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean"}
	green(a)
	g.prs = []*fakePR{a}
	passEvents(t, now)
	st, _ := LoadPRWatchState()
	st.Version, st.PRs[a.url()].Awaiting = 0, false // as an older ccs wrote it
	SavePRWatchState(st)
	if got := passEvents(t, now.Add(3*time.Minute)); len(got) != 0 {
		t.Errorf("an upgrade emits nothing: %v", got)
	}
	a.reviews = [][2]string{{"rev", "APPROVED"}}
	if got := passEvents(t, now.Add(6*time.Minute)); !slices.Equal(got, []string{"review_not_needed " + a.url(), "approved " + a.url(), "ready " + a.url()}) {
		t.Errorf("but knows it was awaiting: %v", got)
	}
}

func TestThreadsUnansweredByTheOperator(t *testing.T) {
	g := watchWorld(t)
	pr := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean", runs: [][3]string{{"test", "completed", "success"}}}
	g.prs = []*fakePR{pr}
	SetThreadSelves("me", "my-bot, Co-Author")
	t.Cleanup(func() { SetThreadSelves("", "") })
	now := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	pass := func() []string {
		t.Helper()
		now = now.Add(3 * time.Minute)
		got := passEvents(t, now)
		for i := range got {
			got[i] = strings.Fields(got[i])[0]
		}
		return got
	}
	pass() // seeds

	pr.threads = []fakeThread{{"T1", 10, "reviewer"}, {"T2", 20, "me"}, {"T3", 30, "my-bot"}, {"T4", 40, "co-author"}}
	if got := pass(); !slices.Equal(got, []string{"review_not_needed", "threads_unresolved", "threads_unanswered"}) {
		t.Errorf("four unresolved, one unanswered: %v", got)
	}
	st, _ := LoadPRWatchState()
	if p := st.PRs[pr.url()]; len(p.Unanswered) != 1 || p.Unanswered["T1"] != 10 || *p.Threads != 4 {
		t.Errorf("the operator's, its bot's and co-author's replies answer a thread: %+v", p)
	}
	if data, _ := os.ReadFile(PREventsPath()); !strings.Contains(string(data), `"event":"threads_unanswered"`) || !strings.Contains(string(data), `"count":1,"threads":["T1"]`) {
		t.Errorf("the event carries the count and ids: %s", data)
	}

	pr.threads[0].by, pr.threads[0].last = "me", 11 // answered
	if got := pass(); len(got) != 0 {
		t.Errorf("answered, still unresolved: no event: %v", got)
	}
	pr.threads[1].by, pr.threads[1].last = "reviewer", 21 // a reviewer replies again
	if got := pass(); !slices.Equal(got, []string{"threads_unanswered"}) {
		t.Errorf("a new reviewer comment: %v", got)
	}
}

func TestPRDetailsReadsEveryPage(t *testing.T) {
	g := watchWorld(t)
	var ok [][3]string
	for i := range 100 {
		ok = append(ok, [3]string{fmt.Sprintf("job-%d", i), "completed", "success"})
	}
	var comments [][2]string
	for range 100 {
		comments = append(comments, [2]string{"bot", "COMMENTED"})
	}
	var resolvedOnly []fakeThread // 120 threads answered by the operator, one unresolved on page 2
	for i := range 120 {
		resolvedOnly = append(resolvedOnly, fakeThread{fmt.Sprintf("T%d", i), int64(i), "me"})
	}
	resolvedOnly = append(resolvedOnly, fakeThread{"late", 999, "reviewer"})
	g.prs = []*fakePR{
		{repo: "o/r", number: 1, state: "open", head: "a", runs: append(slices.Clone(ok), [3]string{"late", "completed", "failure"})},
		{repo: "o/r", number: 2, state: "open", head: "b", runs: ok, reviews: append(slices.Clone(comments), [2]string{"x", "APPROVED"})},
		{repo: "o/r", number: 3, state: "open", head: "c", runs: ok, threads: resolvedOnly},
	}
	SetThreadSelves("me", "")
	d := func(n int) *WatchedPR {
		p, err := PRDetails(WatchedPR{URL: fmt.Sprintf("https://github.com/o/r/pull/%d", n), Repo: "o/r", Number: n})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if p := d(1); p.Checks != "failing" || !slices.Equal(p.Failing, []string{"late"}) {
		t.Errorf("a failing check on page 2 counts: %s %v", p.Checks, p.Failing)
	}
	if p := d(2); p.Review != "approved" {
		t.Errorf("an approval on page 2 counts: %s", p.Review)
	}
	if p := d(3); p.Threads == nil || *p.Threads != 121 || len(p.Unanswered) != 1 {
		t.Errorf("threads on page 2 count: %v %v", p.Threads, p.Unanswered)
	}
}

// countDetailReads counts the REST calls about PRs from here on.
func countDetailReads(t *testing.T) *atomic.Int64 {
	t.Helper()
	n, run := new(atomic.Int64), RunGH
	RunGH = func(a ...string) ([]byte, error) {
		if a[0] == "api" && strings.HasPrefix(a[1], "repos/") {
			n.Add(1) // prDetailsAll reads PRs in parallel
		}
		return run(a...)
	}
	return n
}

func TestWatchSkipsAnUnchangedSettledPRUntilAFullRead(t *testing.T) {
	g := watchWorld(t)
	now := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean", updatedAt: "2026-11-03T08:00:00Z"}
	green(a)
	g.prs = []*fakePR{a}
	passEvents(t, now)
	reads := countDetailReads(t)
	a.runs = [][3]string{{"test", "completed", "failure"}} // a re-run: updatedAt doesn't move

	if got := passEvents(t, now.Add(3*time.Minute)); len(got) != 0 || reads.Load() != 0 {
		t.Errorf("unchanged: events %v, %d reads", got, reads.Load())
	}
	if got := passEvents(t, now.Add(2*PRFullEvery)); !strings.Contains(strings.Join(got, " "), "checks_failing") || reads.Load() == 0 {
		t.Errorf("after PRFullEvery and its stagger: events %v, %d reads", got, reads.Load())
	}
}

func TestFullReadsAreStaggered(t *testing.T) {
	due := map[time.Duration]int{}
	for i := range 60 {
		d := fullStagger(fmt.Sprintf("https://github.com/o/r/pull/%d", i))
		if d < 0 || d >= PRFullEvery {
			t.Fatalf("a stagger within PRFullEvery: %v", d)
		}
		due[d/(3*time.Minute)]++ // the pass, at ccs watch's interval
	}
	if len(due) < 4 {
		t.Errorf("PRs read together at the start fall due in different passes: %v", due)
	}
	if fullStagger("https://github.com/o/r/pull/1") != fullStagger("https://github.com/o/r/pull/1") {
		t.Error("a PR's stagger stays put")
	}
}

func TestNoChecksPRSettlesAfterAGrace(t *testing.T) {
	now := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	p := WatchedPR{URL: "https://github.com/o/r/pull/1", UpdatedAt: "2026-11-03T08:55:00Z"}
	old := &WatchedPR{State: "open", Head: "h", Checks: "none", UpdatedAt: p.UpdatedAt, FullAt: now.Add(-time.Minute)}
	if prSettled(old, p, now, false) {
		t.Error("just pushed: its checks may still register")
	}
	if !prSettled(old, p, now.Add(noChecksGrace), false) {
		t.Error("no checks long after its last update: nothing to wait for")
	}
	old.Checks = "pending"
	if prSettled(old, p, now.Add(noChecksGrace), false) {
		t.Error("checks running are read every pass")
	}
}

func TestWatchReadsAPRWhoseUpdatedAtMoved(t *testing.T) {
	g := watchWorld(t)
	now := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean", updatedAt: "2026-11-03T08:00:00Z"}
	green(a)
	g.prs = []*fakePR{a}
	passEvents(t, now)
	a.head, a.updatedAt = "h2", "2026-11-03T09:01:00Z"
	a.runs = [][3]string{{"test", "completed", "failure"}}
	if got := passEvents(t, now.Add(3*time.Minute)); !strings.Contains(strings.Join(got, " "), "checks_failing") {
		t.Errorf("a moved PR is read: %v", got)
	}
}

func TestWatchKeepsReadingPRsNotSettled(t *testing.T) {
	g := watchWorld(t)
	now := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	const at = "2026-11-03T08:00:00Z"
	running := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean", updatedAt: at}
	pending(running)
	uncounted := &fakePR{repo: "o/a", number: 2, state: "open", head: "h2", mergeable: "clean", updatedAt: at, threadsFail: true}
	green(uncounted)
	noChecks := &fakePR{repo: "o/a", number: 3, state: "open", head: "h3", mergeable: "clean", updatedAt: at}
	g.prs = []*fakePR{running, uncounted, noChecks}
	passEvents(t, now)
	reads := countDetailReads(t)
	green(running)
	if got := passEvents(t, now.Add(3*time.Minute)); !strings.Contains(strings.Join(got, " "), "checks_passed") {
		t.Errorf("pending checks are read every pass: %v", got)
	}
	if reads.Load() < 3 { // each of the three PRs at least once
		t.Errorf("%d reads, want every PR read", reads.Load())
	}
}

func TestWatchKeepsThreadCountsOfASkippedPR(t *testing.T) {
	g := watchWorld(t)
	now := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean", updatedAt: "2026-11-03T08:00:00Z", unresolved: 2}
	green(a)
	g.prs = []*fakePR{a}
	passEvents(t, now)
	if got := passEvents(t, now.Add(3*time.Minute)); len(got) != 0 {
		t.Errorf("a skipped PR emits nothing: %v", got)
	}
	st, _ := LoadPRWatchState()
	p := st.PRs[a.url()]
	if p.Threads == nil || *p.Threads != 2 || p.Head != "h1" {
		t.Errorf("skipped PR's state kept: %+v", p)
	}
	if !p.FullAt.Equal(now) {
		t.Errorf("a skip must not move FullAt: %v", p.FullAt)
	}
}

func TestWatchSkipsAnUnchangedGreenDraft(t *testing.T) {
	g := watchWorld(t)
	now := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean", draft: true, updatedAt: "2026-11-03T08:00:00Z"}
	green(a)
	g.prs = []*fakePR{a}
	passEvents(t, now)
	reads := countDetailReads(t)
	if got := passEvents(t, now.Add(3*time.Minute)); len(got) != 0 || reads.Load() != 0 {
		t.Errorf("unchanged draft: events %v, %d reads", got, reads.Load())
	}
	a.draft, a.updatedAt = false, "2026-11-03T09:04:00Z" // marked ready: updatedAt moves
	if passEvents(t, now.Add(6*time.Minute)); reads.Load() == 0 {
		t.Error("a draft marked ready must be read")
	}
	if p := func() *WatchedPR { st, _ := LoadPRWatchState(); return st.PRs[a.url()] }(); p.Draft || p.Threads == nil {
		t.Errorf("after ready: draft %v threads %v", p.Draft, p.Threads)
	}
}

// GitHub's search can list a PR as open for minutes after it merged; the
// pull read in the same pass already says so, and that pass says merged.
func TestWatchEndsAPRTheOpenSearchStillLists(t *testing.T) {
	g := watchWorld(t)
	localWorld(t)
	now := time.Now().Truncate(time.Second)
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean"}
	pending(a)
	g.prs = []*fakePR{a}
	passEvents(t, now)
	a.state, a.mergedAt = "merged", now.Add(time.Minute)
	g.staleOpen, g.hideMerged = a.url(), a.url() // neither search has caught up
	got := passEvents(t, now.Add(2*time.Minute))
	if !slices.Contains(got, "merged "+a.url()) {
		t.Fatalf("the pass that read it merged says so: %v", got)
	}
	if s, _ := LoadPRWatchState(); s.PRs[a.url()] == nil || s.PRs[a.url()].State != "merged" || s.PRs[a.url()].ReadAt.IsZero() {
		t.Errorf("saved merged, with when it learned so: %+v", s.PRs[a.url()])
	}
	g.staleOpen, g.hideMerged = "", "" // the searches catch up
	if got := passEvents(t, now.Add(5*time.Minute)); slices.Contains(got, "merged "+a.url()) {
		t.Errorf("merged once only: %v", got)
	}
}

// A quick pass that learns from GitHub, for the merge order, that a PR it
// didn't read has merged says merged in that pass too, not only unblocked
// for what waited on it; the next full pass, whose merged search lists it,
// doesn't say it again.
func TestQuickPassEndsAPrerequisiteItLearnsMerged(t *testing.T) {
	g := watchWorld(t)
	claimEnv(t)
	localWorld(t)
	now := time.Now().Truncate(time.Second)
	first := &fakePR{repo: "o/app", number: 1, state: "open", head: "h1", mergeable: "clean"}
	second := &fakePR{repo: "o/app", number: 2, state: "open", head: "h2", mergeable: "clean"}
	pending(first)
	pending(second)
	g.prs = []*fakePR{first, second}
	passEvents(t, now)
	Depend(second.url(), []string{first.url()}, now)
	if got := passEvents(t, now.Add(time.Minute)); !slices.Contains(got, "blocked "+second.url()) {
		t.Fatalf("waits for the first: %v", got)
	}
	first.state, first.mergedAt = "merged", now.Add(90*time.Second)
	asked := stubEnds(t, map[string][2]string{first.url(): {"merged", first.mergedAt.UTC().Format(time.RFC3339)}})
	got := quickPass(t, now.Add(2*time.Minute), second.url())
	if !strings.Contains(got, `"event":"unblocked"`) || !strings.Contains(got, `"event":"merged","pr":"`+first.url()) {
		t.Fatalf("unblocked and merged in the same pass: %s", got)
	}
	if asked[first.url()] != 1 {
		t.Errorf("asked once: %v", asked)
	}
	if s, _ := LoadPRWatchState(); s.PRs[first.url()].State != "merged" {
		t.Errorf("saved merged: %+v", s.PRs[first.url()])
	}
	if got := passEvents(t, now.Add(4*time.Minute)); slices.Contains(got, "merged "+first.url()) {
		t.Errorf("merged once only: %v", got)
	}
}

// A record of a merge another ccs learned (depends.json's Ends) that GitHub,
// asked again, contradicts leaves the PR open as the pass read it.
func TestWatchKeepsAPROpenWhenGitHubSaysSo(t *testing.T) {
	g := watchWorld(t)
	claimEnv(t)
	localWorld(t)
	now := time.Now().Truncate(time.Second)
	first := &fakePR{repo: "o/app", number: 1, state: "open", head: "h1", mergeable: "clean"}
	second := &fakePR{repo: "o/app", number: 2, state: "open", head: "h2", mergeable: "clean"}
	pending(first)
	pending(second)
	g.prs = []*fakePR{first, second}
	passEvents(t, now)
	Depend(second.url(), []string{first.url()}, now)
	if err := WithDepends(func(d *DependsFile) bool {
		d.Ends = map[string]*PREndRec{first.url(): {State: "merged", MergedAt: now.UTC().Format(time.RFC3339), Checked: now}}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	got := passEvents(t, now.Add(time.Minute))
	if slices.Contains(got, "merged "+first.url()) {
		t.Errorf("GitHub says open: %v", got)
	}
	if s, _ := LoadPRWatchState(); s.PRs[first.url()] == nil || s.PRs[first.url()].State != "open" || s.PRs[first.url()].Head != "h1" {
		t.Errorf("kept open as read: %+v", s.PRs[first.url()])
	}
}
