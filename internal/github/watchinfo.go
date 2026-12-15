package github

import (
	"cmp"
	"encoding/json"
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
	info := PRInfo{Number: w.Number, Title: w.Title, State: strings.ToUpper(w.State), Draft: w.Draft, Watched: &c, Read: w.readAt()}
	if w.Threads != nil {
		info.Unresolved, info.Unanswered = *w.Threads, len(w.Unanswered)
	}
	return info
}

// lookupPRs answers the list's lookups: from a serving ccs watch for the
// PRs it holds, from GitHub (QueryPRs) for the rest only. Every answer is
// kept as the PR's last known status (keepKnownPRs). While GitHub
// rate-limits the lookups, a PR it didn't answer gets its last known status
// instead (lastKnown), marked AsOf, so a rate limit never hides what was
// known; the error is still returned, so the list knows to wait.
func lookupPRs(gh string, urls []string, now time.Time) (map[string]PRInfo, error) {
	return lookupPRsWithin(gh, urls, now, 0)
}

// lookupPRsWithin is lookupPRs with fromWatchWithin's maxAge. Each answer
// carries when it was read (PRInfo.Read): a GitHub answer now, a watcher's
// when it read the PR.
func lookupPRsWithin(gh string, urls []string, now time.Time, maxAge time.Duration) (map[string]PRInfo, error) {
	have, rest := fromWatchWithin(urls, now, maxAge)
	if have == nil {
		have = map[string]PRInfo{}
	}
	var err error
	if len(rest) > 0 {
		var got map[string]PRInfo
		got, err = QueryPRs(gh, rest)
		for u, p := range got {
			p.Read = now
			have[u] = p
		}
	}
	keepKnownPRs(have, now)
	if IsRateLimited(err) {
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
	st, _ := cachedWatchState()
	known := loadKnownPRs()
	out := map[string]PRInfo{}
	for _, u := range urls {
		var best PRInfo
		if w := st.PRs[u]; w != nil && !w.readAt().IsZero() {
			best = watchedInfo(w)
			best.AsOf = w.readAt()
		}
		if k, ok := known[u]; ok && k.At.After(best.AsOf) {
			best = k.Info
			best.AsOf = k.At
		}
		if !best.AsOf.IsZero() {
			best.Read = best.AsOf
			out[u] = best
		}
	}
	return out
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
// the kept one, so the file isn't rewritten on every lookup.
const knownRefresh = 10 * time.Minute

type knownPR struct {
	Info PRInfo    `json:"info"`
	At   time.Time `json:"at"` // when GitHub (or the watcher) said so
}

var knownMu sync.Mutex

// KnownPRs is every PR's last known status, as earlier lookups left it,
// each marked AsOf when it was known.
func KnownPRs() map[string]PRInfo {
	out := map[string]PRInfo{}
	for u, k := range loadKnownPRs() {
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
