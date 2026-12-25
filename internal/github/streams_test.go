package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

func TestReadSSE(t *testing.T) {
	in := ": keep-alive\n\n" +
		"id: 1\nevent: com.github.pull_request.head.changed.v1\ndata: {\"time\":\"2026-12-01T00:00:00Z\"}\n\n" +
		": keep-alive\n\n" +
		"event: two\ndata: a\ndata: b\n\n"
	var got []sseEvent
	beats := 0
	err := readSSE(strings.NewReader(in), func() { beats++ }, func(e sseEvent) error {
		got = append(got, e)
		return nil
	})
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("a stream that ends with no github.stream.end is opened again: %v", err)
	}
	want := []sseEvent{{Event: "com.github.pull_request.head.changed.v1", Data: `{"time":"2026-12-01T00:00:00Z"}`}, {Event: "two", Data: "a\nb"}}
	if !slices.Equal(got, want) {
		t.Errorf("events %+v, want %+v", got, want)
	}
	if beats == 0 {
		t.Error("every line, heartbeats included, keeps the connection alive")
	}
	stop := errors.New("stop")
	if err := readSSE(strings.NewReader("event: x\ndata: {}\n\nevent: y\n\n"), func() {}, func(sseEvent) error { return stop }); err != stop {
		t.Errorf("an error from the handler ends the read: %v", err)
	}
	big := strings.Repeat("data: "+strings.Repeat("x", 1000)+"\n", streamMaxData/1000+2)
	if err := readSSE(strings.NewReader(big), func() {}, func(sseEvent) error { return nil }); !errors.Is(err, errEventTooBig) {
		t.Errorf("an event's data is bounded: %v", err)
	}
}

func TestStreamEndOutcomes(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	s := &Streamer{dirty: map[string]time.Time{}, wake: make(chan struct{}, 1), ctx: ctx, stop: cancel}
	defer cancel() // no follow-up read fires after the test
	sub := &streamSub{pr: "https://github.com/o/r/pull/1"}
	for data, want := range map[string]error{
		`{"outcome":"subscription_ended","reason":"expired"}`: errSubEnded,
		`{"data":{"outcome":"subscription_ended"}}`:           errSubEnded,
		`{"outcome":"reconnect"}`:                             errReconnect,
		`{"outcome":"something_new"}`:                         errReconnect, // an outcome not known yet opens it again
	} {
		if err := s.handle(ctx, sub, sseEvent{Event: "github.stream.end", Data: data}); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", data, err, want)
		}
	}
	if prs, _ := s.TakeDirty(); len(prs) != 0 {
		t.Errorf("an end is no change to the PR: %v", prs)
	}
	s.handle(ctx, sub, sseEvent{Event: "com.github.pull_request.review.submitted.v1", Data: `{}`})
	s.handle(ctx, sub, sseEvent{Event: "com.github.pull_request.review.submitted.v1", Data: `{}`})
	if prs, first := s.TakeDirty(); !slices.Equal(prs, []string{sub.pr}) || first.IsZero() {
		t.Errorf("two events for one PR make it dirty once: %v %v", prs, first)
	}
}

func TestStreamPicks(t *testing.T) {
	st := PRWatchState{PRs: map[string]*WatchedPR{
		"d": {URL: "d", State: "open", Draft: true, Checks: "pending", UpdatedAt: "2026-12-01T09:00:00Z"},
		"p": {URL: "p", State: "open", Checks: "pending", UpdatedAt: "2026-12-01T01:00:00Z"},
		"n": {URL: "n", State: "open", Checks: "success", UpdatedAt: "2026-12-01T08:00:00Z"},
		"o": {URL: "o", State: "open", Checks: "success", UpdatedAt: "2026-12-01T02:00:00Z"},
		"s": {URL: "s", State: "open", Checks: "pending", HasStatuses: true, UpdatedAt: "2026-12-01T10:00:00Z"},
		"b": {URL: "b", State: "open", Checks: "pending", UpdatedAt: "2026-12-01T10:00:00Z"},
		"m": {URL: "m", State: "merged"},
	}}
	benched := func(pr string) bool { return pr == "b" }
	if got := streamPicks(st, 10, benched); !slices.Equal(got, []string{"p", "n", "o", "d", "s"}) {
		t.Errorf("checks running first, then newest updated, drafts and then commit statuses last, never a benched or ended PR: %v", got)
	}
	if got := streamPicks(st, 2, benched); !slices.Equal(got, []string{"p", "n"}) {
		t.Errorf("at most max: %v", got)
	}
}

func TestStreamedPRSettles(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	p := WatchedPR{URL: "https://github.com/o/r/pull/1", UpdatedAt: "2026-12-01T08:00:00Z"}
	old := &WatchedPR{State: "open", Head: "h", Checks: "pending", UpdatedAt: p.UpdatedAt, FullAt: now.Add(-time.Minute)}
	if prSettled(old, p, now, false) {
		t.Error("polled, running checks are read every pass")
	}
	if !prSettled(old, p, now, true) {
		t.Error("streamed, a finished check suite is an event")
	}
	old.HasStatuses = true
	if prSettled(old, p, now, true) {
		t.Error("commit statuses have no event: polled as without streams")
	}
	old.Checks = "failing"
	if prSettled(old, p, now.Add(2*PRFullEvery), true) {
		t.Error("commit statuses: read in full every PRFullEvery, streamed or not")
	}
	old.HasStatuses = false
	at := old.FullAt.Add(PRFullEvery + fullStagger(p.URL) + time.Second) // due for a polled full read, not a streamed one
	if prSettled(old, p, at, false) {
		t.Error("polled, read in full after PRFullEvery and its stagger")
	}
	if !prSettled(old, p, at, true) {
		t.Error("streamed, the full read waits for StreamFullEvery")
	}
	if prSettled(old, p, now.Add(StreamFullEvery+PRFullEvery), true) {
		t.Error("streamed, still read in full after StreamFullEvery and its (unscaled) stagger")
	}
	moved := p
	moved.UpdatedAt = "2026-12-01T08:59:00Z"
	if prSettled(old, moved, now, true) {
		t.Error("a PR whose updatedAt moved is read, streamed or not")
	}
}

func TestStreamedOnlySinceTheLastRead(t *testing.T) {
	s := &Streamer{subs: map[string]*streamSub{}}
	pr := "https://github.com/o/r/pull/1"
	read := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	sub := &streamSub{pr: pr}
	s.subs[pr] = sub
	if s.streamed(pr, read) {
		t.Error("a stream not open streams nothing")
	}
	sub.openSince.Store(read.Add(-time.Minute).UnixNano())
	if !s.streamed(pr, read) {
		t.Error("open since before the last read: everything since is an event")
	}
	sub.openSince.Store(read.Add(time.Minute).UnixNano())
	if s.streamed(pr, read) {
		t.Error("(re)opened after the last read: what came while it was down is unknown, so it's polled")
	}
	sub.openSince.Store(read.Add(-time.Minute).UnixNano())
	sub.ended.Store(true)
	if s.streamed(pr, read) {
		t.Error("an ended subscription streams nothing")
	}
	if (*Streamer)(nil).streamed(pr, read) {
		t.Error("no streams, nothing streamed")
	}
}

// quickPass runs a quick pass for prs at now.
func quickPass(t *testing.T, now time.Time, prs ...string) string {
	t.Helper()
	before, _ := os.ReadFile(PREventsPath())
	if err := watchPass("me", "o", now, passOpts{quick: prs}); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(PREventsPath())
	return string(after[len(before):])
}

// countReadsOf counts the REST reads of one repo's PRs.
func countReadsOf(t *testing.T, repo string) *atomic.Int64 {
	t.Helper()
	n, run := new(atomic.Int64), RunGH
	RunGH = func(a ...string) ([]byte, error) {
		if a[0] == "api" && strings.HasPrefix(a[1], "repos/"+repo+"/") {
			n.Add(1)
		}
		return run(a...)
	}
	t.Cleanup(func() { RunGH = run })
	return n
}

func TestQuickPassReadsOnlyThePRsNamed(t *testing.T) {
	g := watchWorld(t)
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean", updatedAt: "2026-12-01T08:00:00Z"}
	b := &fakePR{repo: "o/b", number: 2, state: "open", head: "b1", mergeable: "clean", updatedAt: "2026-12-01T08:00:00Z"}
	pending(a)
	pending(b)
	g.prs = []*fakePR{a, b}
	passEvents(t, now)
	a.head, a.updatedAt = "h2", "2026-12-01T09:00:30Z" // a push: the pull says so before the search does
	a.runs = [][3]string{{"test", "completed", "failure"}}
	b.runs = [][3]string{{"test", "completed", "failure"}}
	readsB := countReadsOf(t, "o/b")
	got := quickPass(t, now.Add(time.Minute), a.url())
	if !strings.Contains(got, `"checks_failing"`) || !strings.Contains(got, a.url()) || strings.Contains(got, b.url()) {
		t.Errorf("only the PR named is read and reported: %s", got)
	}
	if readsB.Load() != 0 {
		t.Errorf("a PR not named isn't read: %d reads", readsB.Load())
	}
	st, _ := LoadPRWatchState()
	if st.PRs[b.url()].Checks != "pending" || !st.Updated.Equal(now) {
		t.Errorf("the rest stand as they were, and Updated stays the last full pass: %+v %v", st.PRs[b.url()], st.Updated)
	}
	if st.PRs[a.url()].UpdatedAt != a.updatedAt {
		t.Errorf("a PR read takes the pull's updatedAt: %q", st.PRs[a.url()].UpdatedAt)
	}
	// The full pass after it says b's failure, not a's again, and doesn't read a again.
	readsA := countReadsOf(t, "o/a")
	if got := passEvents(t, now.Add(3*time.Minute)); !slices.Equal(got, []string{"checks_failing " + b.url()}) {
		t.Errorf("the next full pass: %v", got)
	}
	if readsA.Load() != 0 {
		t.Errorf("a PR a quick pass read is settled for the next search: %d reads", readsA.Load())
	}

	a.state, a.mergedAt = "merged", now.Add(4*time.Minute)
	if got := quickPass(t, now.Add(4*time.Minute), a.url()); !strings.Contains(got, `"merged"`) {
		t.Errorf("a quick pass says a merge: %s", got)
	}
	b.state = "closed"
	if got := quickPass(t, now.Add(5*time.Minute), b.url()); !strings.Contains(got, `"closed"`) {
		t.Errorf("a quick pass says a close: %s", got)
	}
	if got := passEvents(t, now.Add(6*time.Minute)); len(got) != 0 {
		t.Errorf("what a quick pass said isn't said again: %v", got)
	}
}

func TestQuickPassNeedsAFullPassFirst(t *testing.T) {
	watchWorld(t)
	if err := watchPass("me", "o", time.Now(), passOpts{quick: []string{"https://github.com/o/a/pull/1"}}); err == nil {
		t.Error("no state: a quick pass has nothing to diff against")
	}
}

func TestPRDetailsKnowsCommitStatuses(t *testing.T) {
	g := watchWorld(t)
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean", statuses: [][2]string{{"deploy", "success"}}}
	green(a)
	g.prs = []*fakePR{a}
	d, err := PRDetails(WatchedPR{URL: a.url(), Repo: a.repo, Number: a.number})
	if err != nil || !d.HasStatuses {
		t.Errorf("a head with commit statuses is polled as without streams: %+v %v", d, err)
	}
}

// fakeStreams is GitHub's Event Streams for one test: subscriptions made
// and deleted through the gh stub, streams served over TLS.
type fakeStreams struct {
	sync.Mutex
	srv        *httptest.Server
	created    []string // resource_url of each POST
	deleted    []string
	refuse     string // a gh error for every POST
	failDelete bool   // every DELETE fails
	madeBefore bool   // every POST hands back one made an hour ago (another consumer's)
	code       int    // the stream's answer, 200 when 0
	opens      int
	events     chan string
	n          int
}

func streamWorld(t *testing.T) (*fakeGitHub, *fakeStreams) {
	t.Helper()
	g := watchWorld(t)
	f := &fakeStreams{events: make(chan string, 8)}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" || r.Header.Get("Accept") != "text/event-stream" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		f.Lock()
		code := f.code
		f.opens++
		f.Unlock()
		if code != 0 {
			http.Error(w, "no", code)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, ": keep-alive\n\n")
		w.(http.Flusher).Flush()
		for {
			select {
			case <-r.Context().Done():
				return
			case e := <-f.events:
				fmt.Fprint(w, e)
				w.(http.Flusher).Flush()
			}
		}
	}))
	oldRun, oldHost, oldClient, oldToken := RunGH, streamHost, streamClient, streamToken
	run := RunGH
	RunGH = func(args ...string) ([]byte, error) {
		if len(args) > 1 && args[0] == "api" && strings.HasPrefix(args[1], "event-subscriptions") {
			f.Lock()
			defer f.Unlock()
			if slices.Contains(args, "DELETE") {
				if f.failDelete {
					return nil, errors.New("gh: Server Error (HTTP 502)")
				}
				f.deleted = append(f.deleted, strings.TrimPrefix(args[1], "event-subscriptions/"))
				return nil, nil
			}
			if f.refuse != "" {
				return nil, errors.New(f.refuse)
			}
			var pr string
			for _, a := range args {
				if v, ok := strings.CutPrefix(a, "resource_url="); ok {
					pr = v
				}
			}
			f.created = append(f.created, pr)
			f.n++
			id := fmt.Sprintf("sub_%d", f.n)
			created := time.Now()
			if f.madeBefore {
				created = created.Add(-time.Hour)
			}
			return json.Marshal(map[string]string{"id": id, "events_url": f.srv.URL + "/event-subscriptions/" + id + "/events", "expires_at": created.Add(24 * time.Hour).UTC().Format(time.RFC3339), "created_at": created.UTC().Format(time.RFC3339)})
		}
		return run(args...)
	}
	streamHost, streamClient = f.srv.URL+"/", f.srv.Client()
	streamToken = func() (string, error) { return "tok", nil }
	t.Cleanup(func() {
		f.srv.Close()
		RunGH, streamHost, streamClient, streamToken = oldRun, oldHost, oldClient, oldToken
	})
	return g, f
}

func (f *fakeStreams) get(fn func()) {
	f.Lock()
	defer f.Unlock()
	fn()
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// twoPRs is a state with a (checks running) and b (green), from one pass.
func twoPRs(t *testing.T, g *fakeGitHub) (a, b *fakePR, st PRWatchState) {
	t.Helper()
	a = &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean", updatedAt: "2026-12-01T08:00:00Z"}
	b = &fakePR{repo: "o/b", number: 2, state: "open", head: "b1", mergeable: "clean", updatedAt: "2026-12-01T07:00:00Z"}
	pending(a)
	green(b)
	g.prs = []*fakePR{a, b}
	passEvents(t, time.Now())
	st, _ = LoadPRWatchState()
	return a, b, st
}

func TestStreamerSubscribesStreamsAndDeletes(t *testing.T) {
	g, f := streamWorld(t)
	a, b, st := twoPRs(t, g)
	now := time.Now()
	s := NewStreamer(1)
	defer s.Close() // a failure below still closes the streams before the server goes
	s.Sync(t.Context(), st, now)
	var created []string
	f.get(func() { created = slices.Clone(f.created) })
	if !slices.Equal(created, []string{a.url()}) {
		t.Fatalf("one subscription, for the PR most likely to change: %v", created)
	}
	if b, err := os.ReadFile(streamsPath()); err != nil || !strings.Contains(string(b), "sub_1") {
		t.Errorf("the subscription is recorded: %s %v", b, err)
	}
	waitFor(t, "the stream to open", func() bool { return s.streamed(a.url(), time.Now()) })
	if s.streamed(a.url(), now.Add(-time.Hour)) {
		t.Error("a PR last read before its stream opened is polled until it's read again")
	}
	if prs, _ := s.TakeDirty(); len(prs) != 0 {
		t.Errorf("opening a stream reads nothing by itself: %v", prs)
	}
	if s.streamed(b.url(), time.Now()) {
		t.Error("a PR past the cap isn't streamed")
	}
	f.events <- "event: com.github.pull_request.check_suite.status.changed.v1\ndata: {\"time\":\"2026-12-01T00:00:00Z\"}\n\n"
	<-s.Wake()
	if prs, _ := s.TakeDirty(); !slices.Equal(prs, []string{a.url()}) {
		t.Errorf("an event makes its PR dirty: %v", prs)
	}

	s.Sync(t.Context(), st, now.Add(24*time.Hour)) // about to expire: made again
	var deleted []string
	f.get(func() { created, deleted = slices.Clone(f.created), slices.Clone(f.deleted) })
	if !slices.Equal(deleted, []string{"sub_1"}) || len(created) != 2 {
		t.Errorf("renewed before it expires: created %v deleted %v", created, deleted)
	}

	s.Close()
	f.get(func() { deleted = slices.Clone(f.deleted) })
	if !slices.Equal(deleted, []string{"sub_1", "sub_2"}) {
		t.Errorf("every subscription deleted on close: %v", deleted)
	}
	if _, err := os.Stat(streamsPath()); !os.IsNotExist(err) {
		t.Errorf("nothing left to delete: %v", err)
	}
}

func TestStreamerBenchesARefusedStream(t *testing.T) {
	g, f := streamWorld(t)
	a, _, st := twoPRs(t, g)
	f.get(func() { f.code = http.StatusForbidden })
	s := NewStreamer(1)
	defer s.Close()
	now := time.Now()
	s.Sync(t.Context(), st, now)
	waitFor(t, "the refusal to end the subscription", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.subs[a.url()] != nil && s.subs[a.url()].ended.Load()
	})
	var opens int
	f.get(func() { opens = f.opens })
	if opens != 1 {
		t.Errorf("a refused stream isn't opened again: %d opens", opens)
	}
	s.Sync(t.Context(), st, now.Add(time.Minute))
	var created []string
	f.get(func() { created = slices.Clone(f.created) })
	if slices.Contains(created[1:], a.url()) {
		t.Errorf("a benched PR isn't subscribed again: %v", created)
	}
	if len(created) != 2 {
		t.Errorf("its slot goes to the next PR: %v", created)
	}
}

func TestStreamerOffWhenNotEnabled(t *testing.T) {
	g, f := streamWorld(t)
	a, _, st := twoPRs(t, g)
	f.get(func() { f.refuse = "gh: Event subscriptions are not enabled for this account (HTTP 403)" })
	s := NewStreamer(80)
	defer s.Close()
	s.Sync(t.Context(), st, time.Now())
	if s.Off() == "" || s.streamed(a.url(), time.Now()) {
		t.Errorf("not enabled: off for the run, everything polled (%q)", s.Off())
	}
}

func TestStreamerRateLimitIsNotARefusal(t *testing.T) {
	s := &Streamer{}
	err := &RateLimitedError{Resource: "core", Until: time.Now().Add(time.Minute), Err: errors.New("gh: You have exceeded a secondary rate limit (HTTP 403)")}
	if !s.refusal("https://github.com/o/r/pull/1", err, time.Now()) || s.Off() != "" {
		t.Errorf("a rate limit stops this sync and nothing more: %q", s.Off())
	}
}

func TestStreamerStopsAtGitHubsLimit(t *testing.T) {
	g, f := streamWorld(t)
	_, _, st := twoPRs(t, g)
	f.get(func() { f.refuse = "gh: Subscription limit exceeded (HTTP 422)" })
	s := NewStreamer(80)
	defer s.Close()
	now := time.Now()
	s.Sync(t.Context(), st, now)
	if s.Off() != "" {
		t.Errorf("the limit isn't the account: %q", s.Off())
	}
	f.get(func() { f.refuse = "" })
	s.Sync(t.Context(), st, now.Add(time.Minute))
	f.get(func() {
		if len(f.created) != 0 {
			t.Errorf("no new subscription until streamLimitWait passes: %v", f.created)
		}
	})
	s.Sync(t.Context(), st, now.Add(streamLimitWait))
	f.get(func() {
		if len(f.created) != 2 {
			t.Errorf("asked again after streamLimitWait: %v", f.created)
		}
	})
}

func TestStreamerDeletesWhatAnEarlierRunLeft(t *testing.T) {
	g, f := streamWorld(t)
	_, _, st := twoPRs(t, g)
	if err := WriteJSON(streamsPath(), map[string]any{"subscriptions": []string{"sub_old", "../bad"}}); err != nil {
		t.Fatal(err)
	}
	f.get(func() { f.failDelete = true })
	s := NewStreamer(80)
	defer s.Close()
	s.Sync(t.Context(), st, time.Now())
	if b, _ := os.ReadFile(streamsPath()); !strings.Contains(string(b), "sub_old") || strings.Contains(string(b), "bad") {
		t.Errorf("a leftover whose delete failed stays recorded through a Sync, and nothing that isn't an id: %s", b)
	}
	f.get(func() { f.failDelete = false })
	s.Sync(t.Context(), st, time.Now())
	f.get(func() {
		if !slices.Equal(f.deleted, []string{"sub_old"}) {
			t.Errorf("tried again at the next Sync: %v", f.deleted)
		}
	})
}

func TestStreamTokenGoesOnlyToGitHub(t *testing.T) {
	streamWorld(t)
	s := NewStreamer(1)
	defer s.Close()
	sub := &streamSub{pr: "https://github.com/o/r/pull/1", eventsURL: "https://elsewhere.example/events"}
	if err := s.listen(t.Context(), sub); !errors.Is(err, errSubEnded) {
		t.Errorf("an events_url off streamHost is never opened: %v", err)
	}
}

func TestStreamClientFollowsNoRedirect(t *testing.T) {
	if streamClient.CheckRedirect == nil || streamClient.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Error("a redirect would carry the token: the stream client never follows one")
	}
}

func TestTokenAskedAgainOncePerRefusal(t *testing.T) {
	asked := 0
	old := streamToken
	streamToken = func() (string, error) { asked++; return fmt.Sprintf("t%d", asked), nil }
	t.Cleanup(func() { streamToken = old })
	s := &Streamer{}
	t1, _ := s.tokenFor("")
	s.tokenFor(t1)
	s.tokenFor(t1) // a second stream turned down with the same token
	if asked != 2 {
		t.Errorf("gh asked once at first and once for the refused token: %d", asked)
	}
}

func TestCallSpend(t *testing.T) {
	takeCallCounts()
	countCall("core")
	countCall("core")
	countCall("search")
	countCall("graphql")
	countNotModified()
	countStreamOpen()
	c := takeCallCounts()
	if c.Charged() != 1+1+1+1 || c.Core != 2 || c.NotModified != 1 {
		t.Errorf("a 304 costs nothing, a stream opened costs one: %+v = %d", c, c.Charged())
	}
	if takeCallCounts() != (callSpend{}) {
		t.Error("taken counts start again")
	}
}

func TestStreamerNeverDeletesAnotherConsumersSubscription(t *testing.T) {
	g, f := streamWorld(t)
	a, _, st := twoPRs(t, g)
	f.get(func() { f.madeBefore = true })
	s := NewStreamer(1)
	s.Sync(t.Context(), st, time.Now())
	waitFor(t, "the stream to open", func() bool { return s.streamed(a.url(), time.Now()) })
	if _, err := os.Stat(streamsPath()); !os.IsNotExist(err) {
		t.Errorf("a subscription ccs didn't make isn't recorded for deleting: %v", err)
	}
	s.Close()
	f.get(func() {
		if len(f.deleted) != 0 {
			t.Errorf("it's streamed, never deleted: %v", f.deleted)
		}
	})
}

func TestQuickPassAsksAboutAPrerequisiteItDidntRead(t *testing.T) {
	g := watchWorld(t)
	claimEnv(t)
	localWorld(t)
	now := time.Now().Truncate(time.Second)
	first := &fakePR{repo: "o/infra", number: 1, state: "open", head: "h1", mergeable: "clean", updatedAt: "u1"}
	second := &fakePR{repo: "o/infra", number: 2, state: "open", head: "h2", mergeable: "clean", updatedAt: "u2"}
	green(first)
	green(second)
	g.prs = []*fakePR{first, second}
	Depend(second.url(), []string{first.url()}, now)
	eventsSince(t, now)
	// Both merge in order, but only the second's event has come: the state
	// still has the first open, and the quick pass reads only the second.
	first.state, first.mergedAt = "merged", now.Add(time.Minute)
	second.state, second.mergedAt = "merged", now.Add(time.Minute+12*time.Second)
	got := quickPass(t, now.Add(2*time.Minute), second.url())
	if !strings.Contains(got, `"merged"`) || strings.Contains(got, "merged_early") {
		t.Errorf("a prerequisite open only in the saved state is asked about, not trusted: %s", got)
	}
}

// Every stream shares one host, so a lost connection says nothing about its
// PR: only what GitHub answers with counts towards the breaker.
func TestLostConnectionsNeverBench(t *testing.T) {
	open := &url.Error{Op: "Get", URL: "https://api.github.com/event-subscriptions/sub_1/events", Err: &net.DNSError{Err: "no such host", Name: "api.github.com"}}
	for _, err := range []error{open, io.ErrUnexpectedEOF, errSilent, errors.New("http2: client connection lost")} {
		if !connectionLost(err) {
			t.Errorf("%v is a lost connection", err)
		}
	}
	for _, err := range []error{nil, streamStatus(401), retryAfter(time.Minute), errRefused, errReconnect, errSubEnded, errEventTooBig, fmt.Errorf("%w: gh said no", errNoToken)} {
		if connectionLost(err) {
			t.Errorf("%v isn't a lost connection", err)
		}
	}
	now := time.Now()
	var d streamDrops
	for i := range 50 { // the network down: no open ever reaches GitHub
		if bench, slow := d.add(open, false, now.Add(time.Duration(i)*time.Second)); bench || slow {
			t.Fatalf("open %d that never connected: bench %v slow %v", i, bench, slow)
		}
	}
	for i := range streamMaxDrops + 1 { // open, then lost, over and over
		bench, slow := d.add(io.ErrUnexpectedEOF, true, now)
		if bench || slow != (i == streamMaxDrops) {
			t.Errorf("loss %d: bench %v slow %v", i+1, bench, slow)
		}
	}
	if _, slow := d.add(io.ErrUnexpectedEOF, true, now.Add(streamDropWindow+time.Second)); slow {
		t.Error("losses past the window are forgotten")
	}
	for i := range streamMaxDrops + 1 {
		if bench, _ := d.add(streamStatus(500), false, now); bench != (i == streamMaxDrops) {
			t.Errorf("GitHub's error %d: bench %v", i+1, bench)
		}
	}
	if bench, _ := new(streamDrops).add(errRefused, false, now); !bench {
		t.Error("one refusal benches")
	}
}

// However many streams go down together, the log gets one line, and one more
// when the last is open again.
func TestLostStreamsAreOneLogLine(t *testing.T) {
	old := state.ActivityLogPath
	state.ActivityLogPath = filepath.Join(t.TempDir(), "activity.log")
	defer func() { state.ActivityLogPath = old }()
	logged := func() string { b, _ := os.ReadFile(state.ActivityLogPath); return string(b) }

	var l lostStreams
	at := time.Now().Add(-time.Hour)
	err := &url.Error{Op: "Get", URL: "https://api.github.com/event-subscriptions/sub_secret/events", Err: errors.New("no such host")}
	for range 3 { // each tries again and again
		l.note("a", err, at)
		l.note("b", err, at)
		l.note("c", err, at)
	}
	l.say(at, errors.New("no such host"))
	if got := logged(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "3 stream(s) lost their connection (no such host)") {
		t.Errorf("one line for all three: %q", got)
	}
	l.opened("a")
	l.forget("b")
	l.opened("a") // already up
	l.opened("c")
	if got := logged(); strings.Count(got, "\n") != 2 || !strings.Contains(got, "open again after 1h0m0s (3 were down)") {
		t.Errorf("one line once the last is open: %q", got)
	}

	blip := time.Now()
	l.note("a", err, blip)
	l.opened("a")
	l.say(blip, err)
	if got := logged(); strings.Count(got, "\n") != 2 {
		t.Errorf("a stream open again at once says nothing: %q", got)
	}
}

// A stream that drops and comes back is still followed: the PR isn't benched.
func TestStreamerOpensALostStreamAgain(t *testing.T) {
	g, f := streamWorld(t)
	a, _, st := twoPRs(t, g)
	s := NewStreamer(1)
	defer s.Close()
	s.Sync(t.Context(), st, time.Now())
	waitFor(t, "the stream to open", func() bool { return s.streamed(a.url(), time.Now()) })
	f.srv.CloseClientConnections()
	waitFor(t, "the stream to open again", func() bool {
		var opens int
		f.get(func() { opens = f.opens })
		return opens >= 2 && s.streamed(a.url(), time.Now())
	})
	var created []string
	f.get(func() { created = slices.Clone(f.created) })
	if len(created) != 1 {
		t.Errorf("the same subscription is opened again: %v", created)
	}
}
