package github

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// GitHub Event Streams (public preview), for ccs watch --streams: one
// subscription per open PR (POST /event-subscriptions), each read as a
// server-sent event stream from its events_url.
//
// The invariant: a stream only ever makes ccs read a PR sooner, never
// later. An event is a nudge, never a state (its payload is only an
// address, and a check suite's conclusion): it marks the PR dirty in the
// parts it names (eventParts), and a quick pass reads just those parts of
// that PR (prRead), the rest standing as its last read left them, through
// the same diff as a full pass, so pr-events.jsonl and the nudges read the
// same. Only a full read moves FullAt. A PR counts as streamed
// (Streamer.streamed) only while its stream has stayed open since that PR
// was last read, so nothing GitHub sent while it was down (GitHub replays
// nothing) can be missing: a PR whose stream dropped is polled exactly as
// without --streams until its next read. Only a streamed PR with no commit
// statuses (no event covers them) gets the slower StreamFullEvery read
// and has running checks count as settled. A stream GitHub keeps answering
// with an error goes back to polling for streamBench (the breaker); one
// whose connection is lost (the network down, the Mac asleep) is opened
// again, more slowly when that keeps happening (streamLostWait), never
// benched; and stream opens honour the shared core rate-limit backoff, so a
// failing stream never costs more than polling.
//
// Subscriptions are created, renewed and deleted through gh api (ghCall);
// the streams are read with Go's HTTP client and gh's token, sent only to
// streamHost, never following a redirect. Every subscription made, and any
// whose delete failed, is recorded in streamsPath at once, and deleted on
// exit or by the next ccs watch --streams.

// StreamFullEvery is how long a streamed PR goes at least between full
// reads (plus its fullStagger): the safety net for anything an event missed.
const StreamFullEvery = 2 * PRFullEvery

// DefaultStreamsMax is how many PRs ccs watch streams at most: GitHub allows
// 100 subscriptions a token, shared with anything else using gh's token.
const DefaultStreamsMax = 80

const (
	// streamRenewBefore: a subscription expires 24h after it was made; it is
	// made again from this long before (plus up to streamRenewSpread, its
	// own, so they don't all fall due in one pass). GitHub hands back the
	// same subscription for a second POST, so renewing is delete, then make.
	streamRenewBefore = time.Hour
	streamRenewSpread = 2 * time.Hour
	// streamRenewPerSync caps the renewals in one Sync: the rest wait.
	streamRenewPerSync = 8
	// streamIdle: GitHub sends a heartbeat within 15s; this long with no
	// byte at all is a dead connection, opened again.
	streamIdle = 45 * time.Second
	// StreamDebounce gathers a burst of events (check suites finish
	// together) into one quick pass.
	StreamDebounce = 2 * time.Second
	// streamFollowUp: an event is read again this long after, in case
	// GitHub's API didn't yet show the change at the first read.
	streamFollowUp = 30 * time.Second
	// streamLimitWait: after GitHub refuses a subscription for the limit,
	// no new one is asked for this long.
	streamLimitWait = 10 * time.Minute
	// streamMaxBackoff caps the wait between attempts to open a stream;
	// streamReconnectSpread spreads GitHub's reconnect requests, which come
	// to every stream at once.
	streamMaxBackoff      = 2 * time.Minute
	streamReconnectSpread = 30 * time.Second
	// streamStable: a stream up this long resets its backoff.
	streamStable = time.Minute
	// The breaker: more than streamMaxDrops errors GitHub answered with (or
	// one refusal) in streamDropWindow ends the PR's subscription and polls
	// it for streamBench. A lost connection isn't the PR's doing (every
	// stream shares one host), so it never benches: past streamMaxDrops
	// streams opened and lost in the window (each open costs a core point),
	// the next is opened streamLostWait later, the PR polled meanwhile.
	streamMaxDrops   = 6
	streamDropWindow = time.Hour
	streamBench      = 6 * time.Hour
	streamLostWait   = 10 * time.Minute
	// streamLostGather: connections are lost together, so the log gets one
	// line for those lost within this long of the first.
	streamLostGather = 10 * time.Second
	// streamMaxData caps one event's data; GitHub's events are a few KB.
	streamMaxData = 1 << 20
	// streamSharedSlack: a subscription GitHub says was made more than this
	// before the POST already existed (GitHub hands back a match rather than
	// make a second), so it isn't ccs's to delete.
	streamSharedSlack = time.Minute
	// streamCloseWait bounds deleting the subscriptions on exit; what's
	// left is recorded for the next run.
	streamCloseWait = 20 * time.Second
)

// streamEventTypes are the events asked for: every pull request event
// Event Streams has.
var streamEventTypes = []string{
	"com.github.pull_request.check_suite.status.changed.v1",
	"com.github.pull_request.head.changed.v1",
	"com.github.pull_request.merge_conflict.v1",
	"com.github.pull_request.review.submitted.v1",
	"com.github.pull_request.state.changed.v1",
}

// eventParts is what of a PR an event says changed, so a quick pass reads
// only that (prRead). The events carry no state, only an address (a check
// suite's, with its conclusion, or the pull's), so each is a pointer to
// what to read. A review also reads the pull, whose updated_at it moves:
// otherwise the next full pass would see the PR changed and read it all.
// A new head is everything. Anything unknown is a full read.
func eventParts(event string) readParts {
	switch event {
	case "com.github.pull_request.check_suite.status.changed.v1":
		return partChecks
	case "com.github.pull_request.review.submitted.v1":
		return partPull | partReviews
	case "com.github.pull_request.state.changed.v1", "com.github.pull_request.merge_conflict.v1":
		return partPull
	}
	return partAll
}

// streamHost is the only address gh's token is ever sent to; tests point it
// at their server.
var streamHost = "https://api.github.com/"

// streamClient reads the streams: it never follows a redirect (the token
// would go with it), and pings an HTTP/2 connection gone quiet, so a dead
// one is dropped rather than reused. Tests swap in their server's client.
var streamClient = &http.Client{
	Transport:     streamTransport(),
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func streamTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.HTTP2 = &http.HTTP2Config{SendPingTimeout: 30 * time.Second, PingTimeout: 10 * time.Second}
	return t
}

// streamToken is gh's token for the streams; tests stub it.
var streamToken = func() (string, error) {
	out, err := RunGH("auth", "token")
	if err != nil {
		return "", err
	}
	t := strings.TrimSpace(string(out))
	if t == "" {
		return "", errors.New("gh auth token printed nothing")
	}
	return t, nil
}

// streamsPath records the subscriptions this ccs watch holds, and those it
// couldn't delete, so a run that didn't get to delete them has them deleted
// next time.
func streamsPath() string {
	return filepath.Join(filepath.Dir(state.SettingsPath), "pr-streams.json")
}

// streamSub is one PR's subscription and the goroutine reading its stream.
type streamSub struct {
	pr, id, eventsURL string
	renewAt           time.Time // when to make it again, before it expires
	// shared: GitHub handed back a subscription that already existed (made
	// before this POST, by another consumer of gh's token): streamed, never
	// deleted or recorded, and not renewed (its maker does that; when it
	// ends, the next Sync makes one of ccs's own).
	shared    bool
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}
	openSince atomic.Int64 // unix nanoseconds its stream opened, 0 while it isn't open
	ended     atomic.Bool  // gone or benched: ended and not made again at the next Sync
}

// Streamer holds ccs watch's subscriptions and streams.
type Streamer struct {
	mu      sync.Mutex
	subs    map[string]*streamSub // by PR address
	max     int
	off     string               // why streams are off for this process, "" while on
	limited time.Time            // no new subscription before this (GitHub's limit)
	bench   map[string]time.Time // PRs polled, not streamed, until then (the breaker)
	undead  []string             // subscription ids whose delete failed: tried again each Sync
	dirty   map[string]time.Time
	parts   map[string]readParts // per dirty PR, what its events named (eventParts)
	wake    chan struct{}
	ctx     context.Context
	stop    context.CancelFunc

	tokenMu sync.Mutex
	token   string

	events atomic.Int64 // events received, for the log

	lost lostStreams // the streams whose connection is lost, for the log
}

// NewStreamer starts with no subscriptions, first deleting any a previous
// run left behind.
func NewStreamer(max int) *Streamer {
	ctx, stop := context.WithCancel(context.Background())
	s := &Streamer{subs: map[string]*streamSub{}, max: max, bench: map[string]time.Time{}, dirty: map[string]time.Time{}, parts: map[string]readParts{}, wake: make(chan struct{}, 1), ctx: ctx, stop: stop}
	s.undead = s.recorded()
	s.deleteUndead()
	return s
}

// Off says why streams are off for this process ("" while on).
func (s *Streamer) Off() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.off
}

// Wake is signalled when a PR becomes dirty.
func (s *Streamer) Wake() <-chan struct{} { return s.wake }

// streamed says pr's stream has been open since read, its last full read:
// everything since is covered by events. A nil Streamer streams nothing.
func (s *Streamer) streamed(pr string, read time.Time) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	sub := s.subs[pr]
	s.mu.Unlock()
	if sub == nil || sub.ended.Load() {
		return false
	}
	since := sub.openSince.Load()
	return since != 0 && !read.IsZero() && since <= read.UnixNano()
}

// markDirty notes that pr may have changed (at is when ccs learned it), in
// the parts named (eventParts); a burst's parts add up.
func (s *Streamer) markDirty(pr string, at time.Time, parts readParts) {
	s.mu.Lock()
	if t, ok := s.dirty[pr]; !ok || at.Before(t) {
		s.dirty[pr] = at
	}
	s.parts[pr] |= parts
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// hasDirty says a PR is waiting to be read.
func (s *Streamer) hasDirty() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.dirty) > 0
}

// TakeDirty returns the dirty PRs, sorted, and when the first of them was
// learned of, and clears them.
func (s *Streamer) TakeDirty() ([]string, time.Time) {
	prs, _, first := s.takeDirtyParts()
	return prs, first
}

// takeDirtyParts is TakeDirty with what each PR's events named.
func (s *Streamer) takeDirtyParts() ([]string, map[string]readParts, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	parts := s.parts
	s.parts = map[string]readParts{}
	var first time.Time
	prs := make([]string, 0, len(s.dirty))
	for pr, at := range s.dirty {
		prs = append(prs, pr)
		if first.IsZero() || at.Before(first) {
			first = at
		}
	}
	slices.Sort(prs)
	s.dirty = map[string]time.Time{}
	return prs, parts, first
}

// Counts is how many subscriptions there are, how many streams are open,
// and how many events have arrived.
func (s *Streamer) Counts() (subs, open int, events int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sub := range s.subs {
		if sub.openSince.Load() != 0 {
			open++
		}
	}
	return len(s.subs), open, s.events.Load()
}

// streamPicks is the open PRs to stream, at most max, those most likely to
// change first: not drafts, then checks running, then the latest updated.
// A PR with commit statuses goes last (it is read every pass while they
// run whatever the stream says), and a benched one not at all.
func streamPicks(st PRWatchState, max int, benched func(string) bool) []string {
	var open []*WatchedPR
	for _, p := range st.PRs {
		if p.State == "open" && !benched(p.URL) {
			open = append(open, p)
		}
	}
	rank := func(p *WatchedPR) int {
		r := 0
		if p.HasStatuses {
			r += 4
		}
		if p.Draft {
			r += 2
		}
		if p.Checks != "pending" {
			r++
		}
		return r
	}
	slices.SortFunc(open, func(a, b *WatchedPR) int {
		if ra, rb := rank(a), rank(b); ra != rb {
			return ra - rb
		}
		if c := strings.Compare(b.UpdatedAt, a.UpdatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.URL, b.URL)
	})
	var out []string
	for _, p := range open[:min(len(open), max)] {
		out = append(out, p.URL)
	}
	return out
}

// benched says pr is polled, not streamed, for now (the lock held).
func (s *Streamer) benchedLocked(pr string, now time.Time) bool {
	until, ok := s.bench[pr]
	if ok && !now.Before(until) {
		delete(s.bench, pr)
		return false
	}
	return ok
}

// Sync brings the subscriptions in line with st's open PRs: streams the
// picks (streamPicks), renews a few of those about to expire, deletes the
// rest, and tries again the deletes that failed. It stops early when ctx
// ends.
func (s *Streamer) Sync(ctx context.Context, st PRWatchState, now time.Time) {
	s.deleteUndead()
	s.mu.Lock()
	want := streamPicks(st, s.max, func(pr string) bool { return s.benchedLocked(pr, now) })
	if s.off != "" {
		want = nil // off: whatever is held goes
	}
	var drop []*streamSub
	renewals := 0
	for pr, sub := range s.subs {
		renew := !now.Before(sub.renewAt)
		if renew && !sub.ended.Load() && slices.Contains(want, pr) {
			if renewals >= streamRenewPerSync {
				continue // its turn comes at a later Sync
			}
			renewals++
		}
		if renew || sub.ended.Load() || !slices.Contains(want, pr) {
			drop = append(drop, sub)
			delete(s.subs, pr)
		}
	}
	s.mu.Unlock()
	for _, sub := range drop {
		s.end(sub)
	}
	for _, pr := range want {
		if ctx.Err() != nil {
			break
		}
		s.mu.Lock()
		have, limited := s.subs[pr] != nil, now.Before(s.limited)
		s.mu.Unlock()
		if have {
			continue
		}
		if limited || s.Off() != "" {
			break
		}
		sub, err := s.subscribe(pr, now)
		if err != nil {
			if s.refusal(pr, err, now) {
				break
			}
			continue
		}
		s.mu.Lock()
		s.subs[pr] = sub
		s.undead = slices.DeleteFunc(s.undead, func(id string) bool { return id == sub.id }) // GitHub handed back one whose delete failed: it's live again
		s.mu.Unlock()
		s.record() // at once: a crash mid-Sync leaves nothing unrecorded
		go s.run(sub)
	}
	s.record()
}

// refusal handles a failed subscription: a rate limit stops this sync,
// GitHub not enabling streams for the account turns them off for good, its
// limit pauses new ones; anything else is that PR's alone (polled as
// before). It says whether to stop subscribing this sync.
func (s *Streamer) refusal(pr string, err error, now time.Time) bool {
	msg := transcript.Truncate(transcript.CleanText(err.Error()), 200)
	switch {
	case IsRateLimited(err), errors.Is(err, ErrUnreachable): // before 403: a secondary limit says HTTP 403 too
		return true
	case strings.Contains(msg, "not enabled"):
		s.mu.Lock()
		s.off = "GitHub refused: " + msg
		s.mu.Unlock()
		state.LogActivity("pr streams: off, polling as before: %s", msg)
		fmt.Fprintln(os.Stderr, "ccs watch: event streams off, polling as before:", msg)
		return true
	case strings.Contains(msg, "HTTP 422") && strings.Contains(strings.ToLower(msg), "limit"):
		s.mu.Lock()
		s.limited = now.Add(streamLimitWait)
		s.mu.Unlock()
		state.LogActivity("pr streams: GitHub's subscription limit reached at %s: the rest are polled, asking again after %s", pr, streamLimitWait)
		return true
	}
	state.LogActivity("pr streams: %s polled, couldn't subscribe: %s", pr, msg)
	return false
}

// subscribe makes pr's subscription.
func (s *Streamer) subscribe(pr string, now time.Time) (*streamSub, error) {
	args := []string{"api", "event-subscriptions", "-X", "POST", "-f", "resource_url=" + pr}
	for _, t := range streamEventTypes {
		args = append(args, "-f", "event_types[]="+t)
	}
	out, err := ghCall(args...)
	if err != nil {
		return nil, err
	}
	var r struct {
		ID        string `json:"id"`
		EventsURL string `json:"events_url"`
		ExpiresAt string `json:"expires_at"`
		CreatedAt string `json:"created_at"`
	}
	if err := json.Unmarshal(out, &r); err != nil {
		return nil, fmt.Errorf("reading the subscription: %w", err)
	}
	if !validSubID(r.ID) || !strings.HasPrefix(r.EventsURL, streamHost) {
		if validSubID(r.ID) {
			s.forget(r.ID)
		}
		return nil, fmt.Errorf("unexpected subscription %q at %q", transcript.CleanText(r.ID), transcript.CleanText(r.EventsURL))
	}
	expires := parseTime(r.ExpiresAt)
	if expires.IsZero() {
		expires = now.Add(24 * time.Hour)
	}
	sub := &streamSub{pr: pr, id: r.ID, eventsURL: r.EventsURL, done: make(chan struct{})}
	sub.renewAt = expires.Add(-streamRenewBefore - time.Duration(rand.Int64N(int64(streamRenewSpread))))
	if created := parseTime(r.CreatedAt); !created.IsZero() && created.Before(time.Now().Add(-streamSharedSlack)) {
		sub.shared, sub.renewAt = true, expires
	}
	sub.ctx, sub.cancel = context.WithCancel(s.ctx)
	return sub, nil
}

// validSubID keeps a subscription id to what can go in a path.
func validSubID(id string) bool {
	if id == "" || len(id) > 200 {
		return false
	}
	for _, r := range id {
		if !(r == '_' || r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return true
}

// deleteSub deletes a subscription; one already gone is fine.
func deleteSub(id string) error {
	_, err := ghCall("api", "event-subscriptions/"+id, "-X", "DELETE")
	if err != nil && strings.Contains(err.Error(), "HTTP 404") {
		return nil
	}
	return err
}

// forget deletes a subscription, or keeps it to try again.
func (s *Streamer) forget(id string) {
	if err := deleteSub(id); err != nil {
		logUnlessOut(err, "pr streams: couldn't delete subscription %s, trying again later: %s", id, transcript.Truncate(transcript.CleanText(err.Error()), 200))
		s.mu.Lock()
		s.undead = append(s.undead, id)
		s.mu.Unlock()
	}
}

// deleteUndead tries again the deletes that failed.
func (s *Streamer) deleteUndead() {
	s.mu.Lock()
	ids := s.undead
	s.undead = nil
	s.mu.Unlock()
	for _, id := range ids {
		s.forget(id)
	}
	if len(ids) > 0 {
		s.record()
	}
}

// end closes sub's stream, then deletes it (deleting doesn't close a
// stream).
func (s *Streamer) end(sub *streamSub) {
	sub.cancel()
	<-sub.done
	if !sub.shared {
		s.forget(sub.id)
	}
	s.record()
}

// Close closes every stream, then deletes every subscription, at most
// streamCloseWait in all: what isn't deleted by then is recorded for the
// next run.
func (s *Streamer) Close() { s.CloseWithin(streamCloseWait) }

// CloseWithin is Close in at most wait: ccs watch told to stop gives it
// stopGrace.
func (s *Streamer) CloseWithin(wait time.Duration) {
	deadline, end := context.WithTimeout(context.Background(), wait)
	defer end()
	timeout := deadline.Done() // stays closed once it ends, so every wait below sees it
	s.mu.Lock()
	ids := s.undead
	var subs []*streamSub
	for _, sub := range s.subs {
		subs = append(subs, sub)
		if !sub.shared {
			ids = append(ids, sub.id)
		}
	}
	s.subs, s.undead = map[string]*streamSub{}, nil
	s.mu.Unlock()
	s.stop()
	for _, sub := range subs {
		select {
		case <-sub.done:
		case <-timeout: // a stream slow to end: its subscription is still deleted, or recorded
		}
	}
	var mu sync.Mutex
	left := map[string]bool{}
	for _, id := range ids {
		left[id] = true
	}
	work := make(chan string)
	var wg sync.WaitGroup
	for range prWatchParallel {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range work {
				if deleteSub(id) == nil {
					mu.Lock()
					delete(left, id)
					mu.Unlock()
				}
			}
		}()
	}
feed:
	for _, id := range ids {
		select {
		case work <- id:
		case <-timeout:
			break feed
		}
	}
	close(work)
	finished := make(chan struct{})
	go func() { wg.Wait(); close(finished) }()
	select {
	case <-finished:
	case <-timeout:
	}
	mu.Lock()
	rest := slices.Sorted(func(yield func(string) bool) {
		for id := range left {
			if !yield(id) {
				return
			}
		}
	})
	mu.Unlock()
	if len(rest) > 0 {
		s.recordIDs(rest)
		state.LogActivity("pr streams: closed, %d of %d subscriptions left for the next run to delete", len(rest), len(ids))
		return
	}
	os.Remove(streamsPath())
	state.LogActivity("pr streams: closed, %d subscriptions deleted", len(ids))
}

// record writes the subscriptions held now, and those whose delete failed,
// to streamsPath.
func (s *Streamer) record() {
	s.mu.Lock()
	ids := slices.Clone(s.undead)
	for _, sub := range s.subs {
		if !sub.shared {
			ids = append(ids, sub.id)
		}
	}
	s.mu.Unlock()
	slices.Sort(ids)
	s.recordIDs(slices.Compact(ids))
}

func (s *Streamer) recordIDs(ids []string) {
	if len(ids) == 0 {
		os.Remove(streamsPath())
		return
	}
	if err := WriteJSON(streamsPath(), map[string]any{"subscriptions": ids}); err != nil {
		state.LogActivity("pr streams: couldn't record the subscriptions: %v", err)
	}
}

// recorded is the subscription ids streamsPath holds.
func (s *Streamer) recorded() []string {
	var r struct {
		Subscriptions []string `json:"subscriptions"`
	}
	b, err := os.ReadFile(streamsPath())
	if err != nil || json.Unmarshal(b, &r) != nil {
		return nil
	}
	return slices.DeleteFunc(r.Subscriptions, func(id string) bool { return !validSubID(id) })
}

// errSubEnded: the subscription is gone (expired, access lost, deleted):
// made again at the next sync.
var errSubEnded = errors.New("subscription ended")

// errRefused: GitHub refused the stream (403): the PR is benched.
var errRefused = errors.New("stream refused")

// errReconnect: GitHub asked for the stream to be opened again.
var errReconnect = errors.New("reconnect")

// run reads sub's stream until it is closed or the subscription ends,
// opening it again after a drop with a growing, jittered wait, and benching
// the PR (the breaker) when it keeps dropping or is refused.
func (s *Streamer) run(sub *streamSub) {
	defer close(sub.done)
	defer s.lost.forget(sub.pr)
	ctx := sub.ctx
	fails := 0
	var drops streamDrops
	for ctx.Err() == nil {
		opened := time.Now()
		err := s.listen(ctx, sub)
		wasOpen := sub.openSince.Load() != 0
		up := wasOpen && time.Since(opened) >= streamStable
		sub.openSince.Store(0)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errSubEnded) {
			sub.ended.Store(true)
			state.LogActivity("pr streams: %s: subscription ended, polled until the next pass subscribes again", sub.pr)
			return
		}
		now := time.Now()
		bench, slow := drops.add(err, wasOpen, now)
		if bench {
			s.mu.Lock()
			s.bench[sub.pr] = now.Add(streamBench)
			s.mu.Unlock()
			sub.ended.Store(true)
			state.LogActivity("pr streams: %s: polled for %s, its stream keeps failing (%v)", sub.pr, streamBench, err)
			return
		}
		var wait time.Duration
		switch {
		case errors.Is(err, errReconnect):
			fails, wait = 0, time.Second+time.Duration(rand.Int64N(int64(streamReconnectSpread)))
		default:
			if up {
				fails = 0
			}
			fails++
			wait = min(time.Duration(1<<min(fails, 7))*time.Second, streamMaxBackoff)
			var ra retryAfter
			if errors.As(err, &ra) && time.Duration(ra) > wait {
				wait = time.Duration(ra)
			}
			if slow {
				wait = streamLostWait
			}
			wait += time.Duration(rand.Int64N(int64(wait/2) + 1))
			if connectionLost(err) {
				s.lost.note(sub.pr, err, now)
			} else {
				state.LogActivity("pr streams: %s: stream dropped (%v), again in %s", sub.pr, err, wait.Round(time.Second))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// streamDrops is one stream's drops within streamDropWindow: the errors
// GitHub answered with, and the times it was open and lost its connection.
type streamDrops struct{ errs, losses []time.Time }

// add records a drop at now: bench says the breaker trips, slow that the
// next open waits streamLostWait. A connection that never opened reached
// nobody and cost nothing, so it counts for neither.
func (d *streamDrops) add(err error, wasOpen bool, now time.Time) (bench, slow bool) {
	switch {
	case errors.Is(err, errRefused):
		return true, false
	case errors.Is(err, errReconnect):
	case !connectionLost(err):
		d.errs = within(d.errs, now)
		return len(d.errs) > streamMaxDrops, false
	case wasOpen:
		d.losses = within(d.losses, now)
		return false, len(d.losses) > streamMaxDrops
	}
	return false, false
}

// within is times' last streamDropWindow, with now added.
func within(times []time.Time, now time.Time) []time.Time {
	return append(slices.DeleteFunc(times, func(t time.Time) bool { return now.Sub(t) > streamDropWindow }), now)
}

// streamStatus is an HTTP status GitHub answered a stream's open with.
type streamStatus int

func (c streamStatus) Error() string { return "HTTP " + strconv.Itoa(int(c)) }

// errNoToken: gh gave no token to open the stream with.
var errNoToken = errors.New("no token from gh")

// errSilent: nothing came for streamIdle, not even GitHub's heartbeat.
var errSilent = errors.New("no heartbeat for " + streamIdle.String())

// connectionLost says a stream ended because the connection to GitHub
// failed or was lost (DNS, the dial, TLS, a reset, silence), rather than on
// an answer GitHub gave.
func connectionLost(err error) bool {
	var status streamStatus
	var wait retryAfter
	switch {
	case err == nil, errors.As(err, &status), errors.As(err, &wait):
		return false
	}
	for _, e := range []error{errSubEnded, errRefused, errReconnect, errEventTooBig, errNoToken, bufio.ErrTooLong} {
		if errors.Is(err, e) {
			return false
		}
	}
	return true
}

// lostStreams keeps the log to a line when streams lose their connection
// and one when the last is open again, however many streams there are and
// however often each tries meanwhile.
type lostStreams struct {
	mu    sync.Mutex
	down  map[string]bool // PRs whose stream is down
	since time.Time       // when the first of them went
	most  int             // the most down at once since then
	said  bool            // the line for them is written
}

// note records that pr's connection was lost; the first starts the line,
// written streamLostGather later with all that went by then.
func (l *lostStreams) note(pr string, err error, now time.Time) {
	var u *url.Error // its text has the subscription's address in it
	if errors.As(err, &u) {
		err = u.Err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	first := len(l.down) == 0
	if first {
		l.down, l.since, l.most, l.said = map[string]bool{}, now, 0, false
	}
	l.down[pr] = true
	l.most = max(l.most, len(l.down))
	if first {
		time.AfterFunc(streamLostGather, func() { l.say(now, err) })
	}
}

// say writes the line for the loss that began at since, unless every
// stream was open again before it was due.
func (l *lostStreams) say(since time.Time, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.down) == 0 || !l.since.Equal(since) {
		return
	}
	l.said = true
	state.LogActivity("pr streams: %d stream(s) lost their connection (%v): those PRs are polled until they open again", len(l.down), err)
}

// opened records that pr's stream is open, forget that it is no longer
// ccs's to open.
func (l *lostStreams) opened(pr string) { l.up(pr, true) }
func (l *lostStreams) forget(pr string) { l.up(pr, false) }

func (l *lostStreams) up(pr string, open bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.down[pr] {
		return
	}
	delete(l.down, pr)
	if len(l.down) == 0 && l.said && open {
		state.LogActivity("pr streams: open again after %s (%d were down)", time.Since(l.since.Round(0)).Round(time.Second), l.most)
	}
}

// retryAfter is a refusal that said how long to wait.
type retryAfter time.Duration

func (r retryAfter) Error() string { return "retry after " + time.Duration(r).String() }

// tokenFor returns gh's token; refused is a token GitHub turned down, asked
// of gh again only while it is still the one held (so many streams turned
// down together ask once).
func (s *Streamer) tokenFor(refused string) (string, error) {
	s.tokenMu.Lock()
	defer s.tokenMu.Unlock()
	if s.token == "" || (refused != "" && s.token == refused) {
		t, err := streamToken()
		if err != nil {
			return "", err
		}
		s.token = t
	}
	return s.token, nil
}

// listen opens sub's stream once and reads it until it ends.
func (s *Streamer) listen(ctx context.Context, sub *streamSub) (err error) {
	if !strings.HasPrefix(sub.eventsURL, streamHost) {
		return errSubEnded // never send the token elsewhere
	}
	if until, ok := limitedUntil("core", time.Now()); ok {
		return retryAfter(time.Until(until)) // an open costs a core point: wait out the backoff
	}
	token, err := s.tokenFor("")
	if err != nil {
		return fmt.Errorf("%w: %w", errNoToken, err)
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	idle := time.AfterFunc(streamIdle, func() { cancel(errSilent) }) // no heartbeat: a dead connection
	defer idle.Stop()
	defer func() {
		if err != nil && context.Cause(ctx) == errSilent {
			err = errSilent // not the "context canceled" it shows as
		}
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sub.eventsURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Cache-Control", "no-cache")
	countStreamOpen()
	resp, err := streamClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode == http.StatusUnauthorized:
		s.tokenFor(token) // a new token for the next attempt
		return streamStatus(resp.StatusCode)
	case resp.StatusCode == http.StatusNotFound:
		return errSubEnded
	case resp.StatusCode == http.StatusForbidden:
		if resp.Header.Get("X-Ratelimit-Remaining") == "0" || resp.Header.Get("Retry-After") != "" {
			return retryAfterOf(resp, time.Minute) // a rate limit, not a refusal
		}
		return errRefused
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return retryAfterOf(resp, 0)
	default:
		return streamStatus(resp.StatusCode)
	}
	sub.openSince.Store(time.Now().UnixNano())
	s.lost.opened(sub.pr)
	return readSSE(resp.Body, func() { idle.Reset(streamIdle) }, func(e sseEvent) error {
		return s.handle(ctx, sub, e)
	})
}

// retryAfterOf is the wait a refusal names (Retry-After, else the rate
// limit's reset), never less than least, at most an hour.
func retryAfterOf(resp *http.Response, least time.Duration) error {
	wait := least
	if secs, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && secs > 0 {
		wait = max(wait, time.Duration(secs)*time.Second)
	} else if reset, err := strconv.ParseInt(resp.Header.Get("X-Ratelimit-Reset"), 10, 64); err == nil {
		wait = max(wait, time.Until(time.Unix(reset, 0)))
	}
	if wait <= 0 {
		return streamStatus(resp.StatusCode)
	}
	return retryAfter(min(wait, time.Hour))
}

// handle acts on one event from sub's stream: an end, or a change to read
// now and once more streamFollowUp later.
func (s *Streamer) handle(ctx context.Context, sub *streamSub, e sseEvent) error {
	if e.Event == "github.stream.end" {
		var d struct {
			Outcome string `json:"outcome"`
			Data    struct {
				Outcome string `json:"outcome"`
			} `json:"data"`
		}
		json.Unmarshal([]byte(e.Data), &d)
		if d.Outcome == "subscription_ended" || d.Data.Outcome == "subscription_ended" {
			return errSubEnded
		}
		return errReconnect // reconnect, or anything new: open it again
	}
	now := time.Now()
	s.events.Add(1)
	var d struct {
		Time string `json:"time"`
	}
	json.Unmarshal([]byte(e.Data), &d)
	lag := ""
	if at := parseTime(d.Time); !at.IsZero() {
		lag = fmt.Sprintf(", %.1fs after GitHub's time", now.Sub(at).Seconds())
	}
	state.LogActivity("pr streams: %s: %s%s", sub.pr, transcript.Truncate(transcript.CleanText(e.Event), 120), lag)
	parts := eventParts(e.Event)
	s.markDirty(sub.pr, now, parts)
	time.AfterFunc(streamFollowUp, func() {
		if ctx.Err() == nil && s.ctx.Err() == nil {
			s.markDirty(sub.pr, now.Add(streamFollowUp), parts)
		}
	})
	return nil
}

// sseEvent is one server-sent event.
type sseEvent struct{ Event, Data string }

// errEventTooBig: an event's data went past streamMaxData.
var errEventTooBig = errors.New("event too big")

// readSSE reads a text/event-stream: beat is called for every line (a
// heartbeat comment included), on for every event, until the stream ends or
// on returns an error. A stream that ends with no github.stream.end is
// io.ErrUnexpectedEOF, to be opened again.
func readSSE(r io.Reader, beat func(), on func(sseEvent) error) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), streamMaxData)
	var e sseEvent
	var data []string
	size := 0
	for sc.Scan() {
		beat()
		line := sc.Text()
		if line == "" { // the end of an event
			if e.Event != "" || len(data) > 0 {
				e.Data = strings.Join(data, "\n")
				if e.Event == "" {
					e.Event = "message"
				}
				if err := on(e); err != nil {
					return err
				}
			}
			e, data, size = sseEvent{}, nil, 0
			continue
		}
		if strings.HasPrefix(line, ":") { // a comment: the heartbeat
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			e.Event = value
		case "data":
			if size += len(value); size > streamMaxData {
				return errEventTooBig
			}
			data = append(data, value)
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

// quickOpen is the open PRs in the state as the search gives them
// (searchView), for a quick pass, in address order.
func quickOpen(prs map[string]*WatchedPR) []WatchedPR {
	var open []WatchedPR
	for _, p := range prs {
		if p.State == "open" {
			open = append(open, searchView(p))
		}
	}
	slices.SortFunc(open, func(a, b WatchedPR) int { return strings.Compare(a.URL, b.URL) })
	return open
}
