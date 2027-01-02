package github

import (
	"cmp"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// watchServeFresh is how old a running ccs watch's last full pass may be
// for its state to answer the list's PR lookups as current. Older, up to
// watchStuck, it still answers for the PRs it holds, marked AsOf its last
// read: a watcher falls behind when GitHub refuses its searches (a spent
// GraphQL allowance), and asking GitHub about every PR it holds just then
// spent the allowance again the moment it came back (11 Dec: 3,762 PR
// lookups in three minutes while the watcher caught up from a 26-minute
// gap). It catches up by itself within a rate-limit window.
const watchServeFresh = 15 * time.Minute

// watchStuck: a running watcher whose last full pass is older than this
// (longer than any rate-limit window, limitMax) is stuck, and the list asks
// GitHub itself.
const watchStuck = limitMax

// watchCache keeps the last pr-watch.json read, read again only when the
// file changes: the list asks once a minute and on every selection.
var watchCache struct {
	sync.Mutex
	mod  time.Time
	size int64
	st   PRWatchState
	ok   bool
}

// servingWatch is the running watcher's state when it may answer for the
// PRs it holds (within watchStuck), and whether it is behind (older than
// watchServeFresh: its answers are then marked AsOf). Stubbed in tests
// through PRWatchRunning and the state path.
func servingWatch(now time.Time) (st PRWatchState, behind, ok bool) {
	if !PRWatchRunning() {
		return PRWatchState{}, false, false
	}
	st, ok = cachedWatchState()
	if !ok || now.Sub(st.Updated) > watchStuck {
		return PRWatchState{}, false, false
	}
	return st, now.Sub(st.Updated) > watchServeFresh, true
}

// cachedWatchState is pr-watch.json whatever its age, read again only when
// the file changes.
func cachedWatchState() (PRWatchState, bool) {
	fi, err := os.Stat(PRWatchStatePath())
	if err != nil {
		return PRWatchState{}, false
	}
	watchCache.Lock()
	defer watchCache.Unlock()
	if !watchCache.ok || !fi.ModTime().Equal(watchCache.mod) || fi.Size() != watchCache.size {
		watchCache.st, watchCache.ok = LoadPRWatchState()
		watchCache.mod, watchCache.size = fi.ModTime(), fi.Size()
	}
	return watchCache.st, watchCache.ok
}

// fromWatch splits urls into those a running ccs watch already holds, as
// PRInfo, and the rest, which only GitHub can answer (another author's PR a
// session touched, or one older than the watcher keeps). A watcher that is
// behind answers too, each PR marked AsOf when it last read it. With no
// watcher serving, every url is in rest.
func fromWatch(urls []string, now time.Time) (map[string]PRInfo, []string) {
	return fromWatchWithin(urls, now, 0)
}

// fromWatchWithin is fromWatch where, with maxAge set, the watcher answers
// for an open PR only if it read it within maxAge; the rest go to GitHub.
func fromWatchWithin(urls []string, now time.Time, maxAge time.Duration) (map[string]PRInfo, []string) {
	st, behind, ok := servingWatch(now)
	if !ok {
		return nil, urls
	}
	have := map[string]PRInfo{}
	var rest []string
	for _, u := range urls {
		w := st.PRs[u]
		if w == nil || maxAge > 0 && w.State == "open" && now.Sub(w.readAt()) > maxAge {
			rest = append(rest, u)
			continue
		}
		info := watchedInfo(w)
		if behind {
			info.AsOf = cmp.Or(w.FullAt, st.Updated)
		}
		have[u] = info
	}
	return have, rest
}

// watchedInfo is the list's PRInfo for a PR ccs watch holds: its status is
// the watcher's (WatchedPR.status), the rules ccs prs uses.
func watchedInfo(w *WatchedPR) PRInfo {
	c := *w
	info := PRInfo{Number: w.Number, Title: w.Title, State: strings.ToUpper(w.State), Draft: w.Draft, Watched: &c, Read: w.readAt(),
		HeadRef: w.HeadRef, Head: w.Head, BaseRef: w.Base, AutoMerge: w.AutoMerge, AutoMergeMethod: w.AutoMergeMethod, CreatedAt: w.CreatedAt, UpdatedAt: w.UpdatedAt,
		Queued: w.Queued, HasQueue: w.HasQueue, QueueStuck: w.QueueStuck, Dequeued: w.Dequeued}
	if w.Threads != nil {
		info.Unresolved, info.Unanswered = *w.Threads, len(w.Unanswered)
	}
	return info
}

// lookupPRs answers the list's lookups in the one order every PR reader
// shares, asking GitHub (QueryPRs) only about what none of the others
// covers: a serving ccs watch for the PRs it holds (fromWatchWithin), then
// ccs prs's shared fetch while it is fresh (fromFetchWithin), then an answer
// another ccs process (or this one) wrote to pr-known.json within
// knownShare, or a merged or closed one whatever its age (fromKnownWithin).
// Every answer is kept as the PR's last known status (keepKnownPRs). While GitHub
// rate-limits the lookups or can't be reached, a PR it didn't answer gets its last known status
// instead (lastKnown), marked AsOf, so a rate limit never hides what was
// known; the error is still returned, so the list knows to wait.
func lookupPRs(gh string, urls []string, now time.Time) (map[string]PRInfo, error) {
	return lookupPRsWithin(gh, urls, now, 0)
}

// lookupPRsWithin is lookupPRs with a maxAge every source honours. Each
// answer carries when it was read (PRInfo.Read): a GitHub answer now, a
// watcher's when it read the PR, the shared fetch's when it ran, a kept
// answer's when it was GitHub's.
func lookupPRsWithin(gh string, urls []string, now time.Time, maxAge time.Duration) (map[string]PRInfo, error) {
	have, rest := fromWatchWithin(urls, now, maxAge)
	if have == nil {
		have = map[string]PRInfo{}
	}
	if shareLookups {
		rest = fromFetchWithin(have, urls, rest, now, maxAge)
		rest = fromKnownWithin(have, rest, now, maxAge)
	}
	var err error
	if len(rest) > 0 {
		var got map[string]PRInfo
		got, err = QueryPRs(gh, rest)
		if err == nil {
			observeAsideLookups(got, now)
		}
		for u, p := range got {
			p.Read = now
			have[u] = p
		}
	}
	keepKnownPRs(have, now)
	if IsRateLimited(err) || errors.Is(err, ErrUnreachable) {
		var missing []string
		for _, u := range rest {
			if _, ok := have[u]; !ok {
				missing = append(missing, u)
			}
		}
		for u, p := range lastKnown(missing) {
			have[u] = p
		}
	}
	return have, err
}

// lastKnown is the newest status known of each of urls without asking
// GitHub: ccs watch's record whatever its age, or the one kept from an
// earlier answer, whichever is newer. AsOf says when it was GitHub's.
func lastKnown(urls []string) map[string]PRInfo {
	snapshot := PRSnapshot{}.Refresh()
	out := map[string]PRInfo{}
	for _, u := range urls {
		if p := snapshot.latest(u); !p.Read.IsZero() {
			out[u] = p
		}
	}
	return out
}

// PRSnapshot is immutable after publication. Refresh runs at startup and
// on the live worker. Lookup never stats a file or waits on a cache lock.
type PRSnapshot struct {
	watch PRWatchState
	known map[string]knownPR
	files [2]prFileStamp
}

type prFileStamp struct {
	path string
	mod  time.Time
	size int64
}

func (s PRSnapshot) Refresh() PRSnapshot {
	s.watch, _ = cachedWatchState()
	var files [2]prFileStamp
	for i, path := range []string{knownPRsPath(), finalPRsPath()} {
		if fi, err := os.Stat(path); err == nil {
			files[i] = prFileStamp{path, fi.ModTime(), fi.Size()}
		}
	}
	if files != s.files {
		s.known = loadKnownPRs()
		s.files = files
	}
	return s
}

func (s PRSnapshot) latest(u string) PRInfo {
	var best PRInfo
	if w := s.watch.PRs[u]; w != nil && !w.readAt().IsZero() {
		best = watchedInfo(w)
		best.AsOf = w.readAt()
	}
	if k, ok := s.known[u]; ok && k.At.After(best.AsOf) {
		best = k.Info
		best.AsOf = k.At
	}
	best.Read = best.AsOf
	return best
}

func (s PRSnapshot) Lookup(u string, now time.Time) PRInfo {
	p := s.latest(u)
	if now.Sub(p.Read) < knownShare {
		p.AsOf = time.Time{}
	}
	return p
}

// knownPRsPath keeps every PR's last answer, so a restarted list (an update
// restarts it) shows each PR's last known status at once: a merged or
// closed one is never asked about again, and an open one is shown as it
// was until its lookup lands, even while GitHub rate-limits it.
func knownPRsPath() string { return filepath.Join(filepath.Dir(state.SettingsPath), "pr-known.json") }

// knownKeep is how long a PR's last answer is kept; the list asks only
// about PRs of sessions from the last week (prScope) unless selected.
const knownKeep = 30 * 24 * time.Hour

// knownRefresh: an unchanged answer is written again only this long after
// the kept one, so the file isn't rewritten on every lookup. Well under
// knownShare, since the time kept is what lets another ccs process take
// the answer instead of asking GitHub again.
const knownRefresh = 20 * time.Second

// knownShare is how recent an open PR's answer in pr-known.json must be for
// a lookup to take it instead of asking GitHub: the list's round interval,
// so with several ccs processes open each PR is asked about about once a
// minute between them, not once a minute by each.
const knownShare = time.Minute

// shareLookups turns on the shared fetch and pr-known.json as answers
// (lookupPRsWithin). Only a test turns it off, to measure the calls they save.
var shareLookups = true

// fetchCache keeps the last prs-fetch.json read, read again only when the
// file changes, as watchCache does for the watcher's state.
var fetchCache struct {
	sync.Mutex
	path string
	mod  time.Time
	size int64
	f    prsFetch
	ok   bool
}

// cachedFetch is prs-fetch.json whatever its author, owner or age.
func cachedFetch() (prsFetch, bool) {
	path := prsFetchPath()
	fi, err := os.Stat(path)
	if err != nil {
		return prsFetch{}, false
	}
	fetchCache.Lock()
	defer fetchCache.Unlock()
	if path != fetchCache.path || !fi.ModTime().Equal(fetchCache.mod) || fi.Size() != fetchCache.size {
		var f prsFetch
		b, err := os.ReadFile(path)
		fetchCache.ok = err == nil && json.Unmarshal(b, &f) == nil && f.PRs != nil
		fetchCache.f, fetchCache.path, fetchCache.mod, fetchCache.size = f, path, fi.ModTime(), fi.Size()
	}
	return fetchCache.f, fetchCache.ok
}

// fromFetchWithin answers from ccs prs's shared fetch (prs-fetch.json),
// while it is under prsFresh old (and, with maxAge set, under maxAge), for
// each PR of urls it lists: those in rest, and those a watcher that is
// behind answered with an older record. It returns what is left for the
// next source. A PR it doesn't list may have ended, so it stays in rest.
func fromFetchWithin(have map[string]PRInfo, urls, rest []string, now time.Time, maxAge time.Duration) []string {
	f, ok := cachedFetch()
	age := now.Sub(f.Updated)
	if !ok || age >= prsFresh || maxAge > 0 && age > maxAge {
		return rest
	}
	asked := map[string]bool{}
	for _, u := range rest {
		asked[u] = true
	}
	var left []string
	for _, u := range urls {
		w := f.PRs[u]
		if w == nil {
			if asked[u] {
				left = append(left, u)
			}
			continue
		}
		if h, ok := have[u]; ok && (h.AsOf.IsZero() || !h.AsOf.Before(f.Updated)) {
			continue // the watcher's own answer is current
		}
		info := watchedInfo(w)
		info.Read = cmp.Or(w.readAt(), f.Updated)
		if info.Read.After(f.Updated) {
			info.Read = f.Updated
		}
		have[u] = info
	}
	return left
}

// fromKnownWithin answers from pr-known.json for each PR of rest whose
// kept answer is under knownShare old (and under maxAge, when set), or
// merged or closed whatever its age, since those don't change. It returns
// what is left for GitHub.
func fromKnownWithin(have map[string]PRInfo, rest []string, now time.Time, maxAge time.Duration) []string {
	if len(rest) == 0 {
		return rest
	}
	limit := knownShare
	if maxAge > 0 && maxAge < limit {
		limit = maxAge
	}
	known := loadKnownPRs()
	var left []string
	for _, u := range rest {
		k, ok := known[u]
		if !ok || k.Info.State == "" || !k.Info.Final() && now.Sub(k.At) >= limit {
			left = append(left, u)
			continue
		}
		p := k.Info
		p.Read = k.At
		have[u] = p
	}
	return left
}

type knownPR struct {
	Info PRInfo    `json:"info"`
	At   time.Time `json:"at"` // when GitHub (or the watcher) said so
}

var knownMu sync.Mutex

// KnownPRs is every PR's last known status, as earlier lookups left it,
// each marked AsOf when it was known.
func KnownPRs() map[string]PRInfo { return PRSnapshot{known: loadKnownPRs()}.KnownPRs() }

func (s PRSnapshot) KnownPRs() map[string]PRInfo {
	out := map[string]PRInfo{}
	for u, k := range s.known {
		p := k.Info
		p.AsOf, p.Read = k.At, k.At
		out[u] = p
	}
	return out
}

func loadKnownPRs() map[string]knownPR {
	knownMu.Lock()
	defer knownMu.Unlock()
	return readKnownPRs()
}

func readKnownPRs() map[string]knownPR {
	m := readKnownFile(knownPRsPath())
	// pr-final.json, the merged and closed PRs v0.257.5 kept (same shape),
	// fills in what pr-known.json doesn't have yet, so the first start after
	// an update from it doesn't forget them; knownKeep ages them out.
	for u, k := range readKnownFile(finalPRsPath()) {
		if _, ok := m[u]; !ok && k.Info.State != "" {
			m[u] = k
		}
	}
	return m
}

// finalPRsPath is where v0.257.5 kept the PRs it looked up merged or closed.
func finalPRsPath() string { return filepath.Join(filepath.Dir(state.SettingsPath), "pr-final.json") }

func readKnownFile(path string) map[string]knownPR {
	var m map[string]knownPR
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &m) != nil || m == nil {
		return map[string]knownPR{}
	}
	return m
}

// keepKnownPRs records got as each PR's last known status, dropping those
// older than knownKeep. Only fresh answers: one marked AsOf is old news.
func keepKnownPRs(got map[string]PRInfo, now time.Time) {
	knownMu.Lock()
	defer knownMu.Unlock()
	m := readKnownPRs()
	changed := false
	for u, p := range got {
		if !p.AsOf.IsZero() || p.State == "" {
			continue
		}
		p.BlockedBy, p.ClosedAfter = nil, nil // the merge order is read as it is now, never kept
		at := cmp.Or(p.Read, now)             // when GitHub said so: a watcher's answer may be older than this lookup
		p.Read = time.Time{}
		if k, ok := m[u]; ok && (!at.After(k.At) || at.Sub(k.At) < knownRefresh) && reflect.DeepEqual(k.Info, p) {
			continue
		}
		if k, ok := m[u]; ok && at.Before(k.At) {
			continue // a newer answer is kept already
		}
		m[u], changed = knownPR{Info: p, At: at}, true
	}
	for u, k := range m {
		if now.Sub(k.At) > knownKeep {
			delete(m, u)
			changed = true
		}
	}
	if !changed {
		return
	}
	if err := WriteJSON(knownPRsPath(), m); err != nil {
		state.LogActivity("pr lookups: couldn't keep the PRs' last known status: %v", err)
	}
}
