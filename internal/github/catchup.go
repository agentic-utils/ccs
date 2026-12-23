package github

import (
	"bufio"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Catching up after a gap. A pass diffs each PR's state now against what
// the last pass saw, so when ccs watch didn't run for a while (the Mac
// slept, it was offline, a pass failed) a PR that went red then green, or
// was approved then merged, would show only its last change. When the last
// full pass's Updated is older than the gap (two intervals), the full pass
// rebuilds what each PR it reads went through since it was last read, from
// its timeline, every attempt of every check run on each head it had, its
// commit statuses and its reviews, and writes those transitions at their
// own times (caught_up), before the pass's own events. The pass then diffs
// against the state the replay ended in, so nothing is said twice; and a
// replayed event already in pr-events.jsonl (a pass that wrote its events
// but couldn't save its state) isn't written again. Nudges are unchanged:
// they read only the state as it is now.
//
// Every read goes through ghJSON (ghGet, so ETags, and ghCall, so the
// shared rate-limit backoff). A PR whose history can't be read is diffed
// as without the catch-up.

// catchUpMaxHeads bounds the heads a PR's replay reads the checks of: the
// latest pushed, besides the one it had when last read.
const catchUpMaxHeads = 10

// catchUpTailBytes is how much of pr-events.jsonl's end is read for the
// replayed events already written.
const catchUpTailBytes = 8 << 20

// CatchUpAfter is the gap after which a full pass catches up: two passes.
func CatchUpAfter(interval time.Duration) time.Duration {
	return max(2*interval, time.Minute)
}

// gapped: the last full pass ended longer than after ago (0: never). It
// counts from the end, never the start: a pass that takes longer than after
// (a hundred PRs, a slow network) would otherwise make the next pass a
// catch-up, which reads every PR's history and takes longer still, so
// every pass after it would catch up too.
func gapped(old PRWatchState, now time.Time, after time.Duration) bool {
	end := lastPassEnd(old)
	return after > 0 && !end.IsZero() && now.Sub(end) > after
}

// lastPassEnd is when the last full pass ended: Finished, or for a state
// from before it was kept, when that pass started.
func lastPassEnd(s PRWatchState) time.Time {
	if s.Finished.After(s.Updated) {
		return s.Finished
	}
	return s.Updated
}

// replaysFor: a catch-up pass replays the history of n, an open PR it read
// in full this pass (o is what was known of it).
func replaysFor(catchUp bool, n, o *WatchedPR, now time.Time) bool {
	return catchUp && n.FullAt.Equal(now) && (o == nil || o.State == "open")
}

// catchUpFrom is when an open PR's replay starts: its last full read, else
// for a PR new to the watcher when it was opened, if after the last pass.
func catchUpFrom(n, o *WatchedPR, updated time.Time) time.Time {
	from := updated
	if o != nil && !o.FullAt.IsZero() {
		from = o.FullAt
	} else if o == nil {
		if c := parseTime(n.CreatedAt); c.After(from) {
			from = c
		}
	}
	return from
}

// replayRead is one PR's history as prefetchReplays read it.
type replayRead struct {
	r   *replay
	err error
}

// prefetchReplays reads the history of every open PR a catch-up pass will
// replay (replaysFor, and not joined), prWatchParallel at a time, by
// address. The diff takes the PRs one at a time, so reading each there in
// turn made a catch-up over a hundred PRs take about seven minutes.
func prefetchReplays(open []WatchedPR, details []*WatchedPR, old map[string]*WatchedPR, updated, now time.Time, joined func(string) bool) map[string]replayRead {
	out := map[string]replayRead{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, prWatchParallel)
	for i, p := range open {
		n, o := details[i], old[p.URL]
		if n == nil || joined(p.Repo) || !replaysFor(true, n, o, now) {
			continue
		}
		was := ""
		if o != nil {
			was = o.Head
		}
		from := catchUpFrom(n, o, updated)
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			r, err := readReplay(n, was, n.Head, from)
			mu.Lock()
			out[n.URL] = replayRead{r, err}
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

type timelineEvent struct {
	Event     string `json:"event"`
	CreatedAt string `json:"created_at"`
	SHA       string `json:"sha"`       // committed
	CommitID  string `json:"commit_id"` // head_ref_force_pushed
	Committer struct {
		Date string `json:"date"`
	} `json:"committer"`
	DismissedReview struct {
		ReviewID int64  `json:"review_id"`
		State    string `json:"state"` // what the review said before it was dismissed
	} `json:"dismissed_review"`
}

type checkRunAt struct {
	Name        string `json:"name"`
	Status      string `json:"status"`
	Conclusion  string `json:"conclusion"`
	StartedAt   string `json:"started_at"`
	CompletedAt string `json:"completed_at"`
}

type statusAt struct {
	Context   string `json:"context"`
	State     string `json:"state"`
	CreatedAt string `json:"created_at"`
}

type reviewAt struct {
	ID   int64 `json:"id"`
	User struct {
		Login string `json:"login"`
	} `json:"user"`
	State       string `json:"state"`
	SubmittedAt string `json:"submitted_at"`
	CommitID    string `json:"commit_id"` // the head it reviewed
}

// replayHead is one head the PR had: when it arrived (zero for the head it
// had when last read) and its checks' history.
type replayHead struct {
	sha      string
	arrived  time.Time
	runs     []checkRunAt
	statuses []statusAt
}

// verdict is one reviewer's review or a dismissal, at its time.
type verdict struct {
	at     time.Time
	login  string
	state  string // APPROVED, CHANGES_REQUESTED or DISMISSED
	commit string // the head it reviewed
}

// replay is a PR's history since it was last read.
type replay struct {
	heads    []replayHead
	verdicts []verdict
	endAt    time.Time // when it merged or closed, zero while open
}

// readReplay reads what p did after from: its timeline, its reviews, and
// the check runs (every attempt) and commit statuses of each head it had.
// was is the head it had when last read ("" for a PR new to the watcher)
// and now the head it has, or had when it ended.
func readReplay(p *WatchedPR, was, now string, from time.Time) (*replay, error) {
	base := "repos/" + p.Repo
	timeline, err := ghPaged[timelineEvent](fmt.Sprintf("%s/issues/%d/timeline", base, p.Number), "")
	if err != nil {
		return nil, fmt.Errorf("timeline: %w", err)
	}
	reviews, err := ghPaged[reviewAt](fmt.Sprintf("%s/pulls/%d/reviews", base, p.Number), "") // PRDetails' path: its ETag serves both
	if err != nil {
		return nil, fmt.Errorf("reviews: %w", err)
	}
	r := &replay{}
	// The heads pushed since: the commits after was in the timeline (all
	// those dated after from when was isn't there, as after a force push),
	// and every force push's head, in order.
	type candidate struct {
		sha  string
		at   time.Time // a force push's own time, else the commit's date
		push bool      // a force push: it arrived then
	}
	listed := slices.ContainsFunc(timeline, func(e timelineEvent) bool { return e.Event == "committed" && was != "" && e.SHA == was })
	var cands []candidate
	dismissed := map[int64]string{}
	for _, e := range timeline {
		switch e.Event {
		case "committed":
			at := parseTime(e.Committer.Date)
			switch {
			case listed && e.SHA == was:
				cands = cands[:0] // only what came after it
			case listed || was == "" || at.After(from):
				cands = append(cands, candidate{sha: e.SHA, at: at})
			}
		case "head_ref_force_pushed":
			if t := parseTime(e.CreatedAt); t.After(from) {
				cands = append(cands, candidate{sha: e.CommitID, at: t, push: true})
			}
		case "review_dismissed":
			if t := parseTime(e.CreatedAt); !t.IsZero() {
				dismissed[e.DismissedReview.ReviewID] = strings.ToUpper(e.DismissedReview.State)
				r.verdicts = append(r.verdicts, verdict{at: t, state: "DISMISSED", login: reviewer(reviews, e.DismissedReview.ReviewID)})
			}
		case "merged", "closed":
			if t := parseTime(e.CreatedAt); t.After(from) && (r.endAt.IsZero() || e.Event == "merged") {
				r.endAt = t
			}
		case "reopened":
			r.endAt = time.Time{}
		}
	}
	if now != "" && now != was && !slices.ContainsFunc(cands, func(c candidate) bool { return c.sha == now }) {
		cands = append(cands, candidate{sha: now})
	}
	seen := map[string]bool{was: true}
	var picked []candidate
	for i := len(cands) - 1; i >= 0 && len(picked) < catchUpMaxHeads; i-- { // the latest pushed
		c := cands[i]
		if c.sha == "" || seen[c.sha] {
			continue
		}
		seen[c.sha] = true
		picked = append(picked, c)
	}
	slices.Reverse(picked)
	if was != "" {
		picked = append([]candidate{{sha: was}}, picked...)
	}
	for i, c := range picked {
		h := replayHead{sha: c.sha}
		if h.runs, err = ghPaged[checkRunAt](fmt.Sprintf("%s/commits/%s/check-runs?filter=all", base, c.sha), "check_runs"); err != nil {
			return nil, fmt.Errorf("check runs of %s: %w", c.sha, err)
		}
		if h.statuses, err = ghPaged[statusAt](fmt.Sprintf("%s/commits/%s/statuses", base, c.sha), ""); err != nil {
			return nil, fmt.Errorf("statuses of %s: %w", c.sha, err)
		}
		if i > 0 || was == "" { // pushed since: it arrived with its push, else its first check
			if c.push {
				h.arrived = c.at
			}
			for _, run := range h.runs {
				h.arrived = earliest(h.arrived, parseTime(run.StartedAt))
			}
			for _, s := range h.statuses {
				h.arrived = earliest(h.arrived, parseTime(s.CreatedAt))
			}
			if h.arrived.IsZero() && c.sha == now {
				h.arrived = c.at // nothing ran on the head it ended on: its commit's date
			}
			if h.arrived.IsZero() {
				continue // nothing ran on it: an intermediate commit, never a head with checks
			}
		}
		r.heads = append(r.heads, h)
	}
	for _, rv := range reviews {
		state := rv.State
		if state == "DISMISSED" {
			state = dismissed[rv.ID] // what it said until dismissed
		}
		if state != "APPROVED" && state != "CHANGES_REQUESTED" {
			continue
		}
		if t := parseTime(rv.SubmittedAt); !t.IsZero() {
			r.verdicts = append(r.verdicts, verdict{at: t, login: rv.User.Login, state: state, commit: rv.CommitID})
		}
	}
	slices.SortStableFunc(r.verdicts, func(a, b verdict) int { return a.at.Compare(b.at) })
	return r, nil
}

func reviewer(reviews []reviewAt, id int64) string {
	for _, r := range reviews {
		if r.ID == id {
			return r.User.Login
		}
	}
	return ""
}

func earliest(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}
	return a
}

// headAt is the head the PR had at t.
func (r *replay) headAt(t time.Time) *replayHead {
	var h *replayHead
	for i := range r.heads {
		if !r.heads[i].arrived.After(t) && (h == nil || !r.heads[i].arrived.Before(h.arrived)) {
			h = &r.heads[i]
		}
	}
	return h
}

// checksAt is h's checks as they stood at t, judged as PRDetails judges
// them: each check's latest attempt begun by then, each status context's
// latest state.
func (h *replayHead) checksAt(t time.Time) (checks string, failing []string) {
	type attempt struct {
		at  time.Time
		run checkRunAt
	}
	latest := map[string]attempt{}
	for _, run := range h.runs {
		at := parseTime(run.StartedAt)
		if at.IsZero() || at.After(t) {
			continue
		}
		if l, ok := latest[run.Name]; !ok || !at.Before(l.at) {
			latest[run.Name] = attempt{at, run}
		}
	}
	pending, total := false, 0
	for _, a := range latest {
		total++
		done := a.run.Status == "completed" && !parseTime(a.run.CompletedAt).IsZero() && !parseTime(a.run.CompletedAt).After(t)
		switch {
		case !done:
			pending = true
		case failedCheck[strings.ToUpper(a.run.Conclusion)]:
			failing = append(failing, transcript.CleanText(a.run.Name))
		}
	}
	type status struct {
		at    time.Time
		state string
	}
	contexts := map[string]status{}
	for _, s := range h.statuses {
		at := parseTime(s.CreatedAt)
		if at.IsZero() || at.After(t) {
			continue
		}
		if l, ok := contexts[s.Context]; !ok || at.After(l.at) {
			contexts[s.Context] = status{at, s.State}
		}
	}
	for name, s := range contexts {
		total++
		switch s.state {
		case "pending":
			pending = true
		case "failure", "error":
			failing = append(failing, transcript.CleanText(name))
		}
	}
	slices.Sort(failing)
	failing = slices.Compact(failing)
	switch {
	case len(failing) > 0:
		return "failing", failing
	case pending:
		return "pending", nil
	case total == 0:
		return "none", nil
	}
	return "success", nil
}

// reviewAt is the reviewers' verdict at t with head the PR's head then, as
// PRDetails reads it (an approval counts only on head: reviewVerdict), held
// to GitHub's review decision now (decision), so an approval its rules
// don't count is never said. stale is reviewVerdict's.
func (r *replay) reviewAt(t time.Time, head, decision string) (review string, by, stale []string) {
	latest := map[string]reviewOf{}
	for _, v := range r.verdicts {
		if v.at.After(t) {
			break
		}
		if v.login != "" {
			latest[v.login] = reviewOf{state: v.state, commit: v.commit}
		}
	}
	p := WatchedPR{ReviewDecision: decision}
	p.Review, p.ReviewBy, p.StaleBy = reviewVerdict(latest, head)
	p.restrictReview()
	return p.Review, p.ReviewBy, p.StaleBy
}

// catchUp replays p's history from from to until (or its end), starting from
// was, what the watcher last knew of it (a PR new to the watcher: just
// open, and known false, so it gets no checks_passed, as in the diff). It
// returns the transitions, each at its own time, and the comparison state
// for the final diff (the last decisive check result on this head). decision is GitHub's
// review decision now.
func catchUp(p *WatchedPR, was WatchedPR, known bool, from, until time.Time, decision string, r *replay) ([]PREvent, WatchedPR) {
	if !r.endAt.IsZero() && r.endAt.Before(until) {
		until = r.endAt
	}
	var instants []time.Time
	add := func(t time.Time) {
		if t.After(from) && !t.After(until) {
			instants = append(instants, t)
		}
	}
	for _, h := range r.heads {
		add(h.arrived)
		for _, run := range h.runs {
			add(parseTime(run.StartedAt))
			add(parseTime(run.CompletedAt))
		}
		for _, s := range h.statuses {
			add(parseTime(s.CreatedAt))
		}
	}
	reviewed := map[int64]bool{}
	for _, v := range r.verdicts {
		add(v.at)
		reviewed[v.at.Unix()] = true
	}
	slices.SortFunc(instants, time.Time.Compare)
	instants = slices.Compact(instants)

	seen := was
	var events []PREvent
	emit := func(t time.Time, event, head string) *PREvent {
		events = append(events, PREvent{At: t.UTC().Format(time.RFC3339), Event: event, PR: p.URL, Repo: p.Repo, Number: p.Number, Title: p.Title, Head: head, CaughtUp: true})
		return &events[len(events)-1]
	}
	for _, t := range instants {
		if h := r.headAt(t); h != nil {
			if seen.Head != h.sha {
				seen.Head, seen.Checks, seen.Failing = h.sha, "", nil
			}
			// Staggered jobs and retries can take the aggregate back to
			// pending between identical results. Keep the last outcome
			// through those gaps, including for the final live diff.
			checks, failing := h.checksAt(t)
			switch {
			case checks == "failing" && seen.Checks != "failing":
				emit(t, "checks_failing", h.sha).Checks = failing
			case checks == "success" && known && seen.Checks != "success":
				emit(t, "checks_passed", h.sha)
			}
			if checks == "success" || checks == "failing" {
				seen.Checks, seen.Failing = checks, failing
			}
		}
		if reviewed[t.Unix()] {
			review, by, stale := r.reviewAt(t, seen.Head, decision)
			if review != seen.Review && (review == "approved" || review == "changes_requested") {
				e := emit(t, review, seen.Head)
				e.Review, e.By = review, by
			}
			seen.Review, seen.ReviewBy, seen.StaleBy = review, by, stale
		}
	}
	return events, seen
}

// eventKey is what makes two event lines the same event.
func eventKey(e PREvent) string { return e.Event + " " + e.PR + " " + e.Head + " " + e.At }

// writtenSince is the keys of the events in pr-events.jsonl's last
// catchUpTailBytes whose at is from since on.
func writtenSince(since time.Time) map[string]bool {
	got := map[string]bool{}
	f, err := os.Open(PREventsPath())
	if err != nil {
		return got
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && info.Size() > catchUpTailBytes {
		f.Seek(info.Size()-catchUpTailBytes, io.SeekStart)
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for sc.Scan() {
		var e PREvent
		if json.Unmarshal(sc.Bytes(), &e) != nil || parseTime(e.At).Before(since) {
			continue // a cut first line, or too old
		}
		got[eventKey(e)] = true
	}
	return got
}

// caughtUpOrder drops the replayed events already written and puts the
// pass's events in the order they happened (stable: same-time events keep
// the pass's order).
func caughtUpOrder(events []PREvent) []PREvent {
	var since time.Time // the earliest replayed event: older lines can't match
	for _, e := range events {
		if e.CaughtUp {
			since = earliest(since, parseTime(e.At))
		}
	}
	written := writtenSince(since)
	kept := events[:0]
	for _, e := range events {
		if e.CaughtUp && written[eventKey(e)] {
			continue
		}
		kept = append(kept, e)
	}
	slices.SortStableFunc(kept, func(a, b PREvent) int { return cmp.Compare(parseTime(a.At).Unix(), parseTime(b.At).Unix()) })
	return kept
}

// caughtUp is catchUp for an open PR n the pass read, from what was known
// of it (prev, known false for a PR new to the watcher) at from; ok false
// when its history couldn't be read (logged), and the pass diffs as usual.
// The history comes from read (prefetchReplays) when it has n, else it is
// read here.
func caughtUp(n *WatchedPR, prev WatchedPR, known bool, from, until time.Time, head, decision string, read map[string]replayRead) ([]PREvent, WatchedPR, bool) {
	got, ok := read[n.URL]
	if !ok {
		got.r, got.err = readReplay(n, prev.Head, head, from)
	}
	r, err := got.r, got.err
	if err != nil {
		state.LogActivity("pr watch: couldn't catch up on %s: %v", n.URL, err)
		return nil, prev, false
	}
	events, seen := catchUp(n, prev, known, from, until, decision, r)
	return events, seen, true
}

// endedCatchUp adds what n, which ended while ccs watch wasn't looking, did
// before it ended, and returns when it ended by its timeline (zero when
// unknown).
func endedCatchUp(events *[]PREvent, n, o *WatchedPR, on bool, updated, now time.Time) time.Time {
	if !on || o == nil || o.State != "open" {
		return time.Time{}
	}
	from := cmp.Or(o.FullAt, updated)
	r, err := readReplay(n, o.Head, "", from)
	if err != nil {
		state.LogActivity("pr watch: couldn't catch up on %s: %v", n.URL, err)
		return time.Time{}
	}
	ev, _ := catchUp(n, *o, true, from, now, "", r)
	*events = append(*events, ev...)
	return r.endAt
}

// retime puts the event just emitted (merged or closed), and the
// review_not_needed just before it for the same PR, at at: when it really
// ended, found while catching up.
func retime(events *[]PREvent, on bool, at, now time.Time) {
	if !on || at.IsZero() || !at.Before(now) || len(*events) == 0 {
		return
	}
	es := *events
	last := len(es) - 1
	es[last].At = at.UTC().Format(time.RFC3339)
	if last > 0 && es[last-1].Event == "review_not_needed" && es[last-1].PR == es[last].PR {
		es[last-1].At = es[last].At
	}
}
