package github

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// watchServeFresh is how old a running ccs watch's last full pass may be
// for its state to answer the list's PR lookups. A watcher passes every few
// minutes (and reads a streamed PR again on each of its events), so older
// than this it is stuck or rate-limited, and the list asks GitHub itself.
const watchServeFresh = 15 * time.Minute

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
// PRs it holds (watchServeFresh), else false. Stubbed in tests through
// PRWatchRunning and the state path.
func servingWatch(now time.Time) (PRWatchState, bool) {
	if !PRWatchRunning() {
		return PRWatchState{}, false
	}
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
	if !watchCache.ok || now.Sub(watchCache.st.Updated) > watchServeFresh {
		return PRWatchState{}, false
	}
	return watchCache.st, true
}

// fromWatch splits urls into those a running, fresh ccs watch already
// holds, as PRInfo, and the rest, which only GitHub can answer (another
// author's PR a session touched, or one older than the watcher keeps).
// With no watcher serving, every url is in rest.
func fromWatch(urls []string, now time.Time) (map[string]PRInfo, []string) {
	st, ok := servingWatch(now)
	if !ok {
		return nil, urls
	}
	have := map[string]PRInfo{}
	var rest []string
	for _, u := range urls {
		if w := st.PRs[u]; w != nil {
			have[u] = watchedInfo(w)
		} else {
			rest = append(rest, u)
		}
	}
	return have, rest
}

// watchedInfo is the list's PRInfo for a PR ccs watch holds: its status is
// the watcher's (WatchedPR.status), the rules ccs prs uses.
func watchedInfo(w *WatchedPR) PRInfo {
	c := *w
	info := PRInfo{Number: w.Number, Title: w.Title, State: strings.ToUpper(w.State), Draft: w.Draft, watched: &c}
	if w.Threads != nil {
		info.Unresolved, info.Unanswered = *w.Threads, len(w.Unanswered)
	}
	return info
}

// lookupPRs answers the list's lookups: from a serving ccs watch for the
// PRs it holds, from GitHub (QueryPRs) for the rest only.
func lookupPRs(gh string, urls []string, now time.Time) (map[string]PRInfo, error) {
	have, rest := fromWatch(urls, now)
	if len(rest) == 0 {
		keepFinalPRs(have, now)
		return have, nil
	}
	got, err := QueryPRs(gh, rest)
	if have == nil {
		have = got
	} else {
		for u, p := range got {
			have[u] = p
		}
	}
	keepFinalPRs(have, now)
	return have, err
}

// finalPRsPath keeps the PRs looked up merged or closed, which never change,
// so a restarted list (an update restarts it) doesn't ask GitHub about each
// of them again: hundreds of PRs a week of sessions links.
func finalPRsPath() string { return filepath.Join(filepath.Dir(state.SettingsPath), "pr-final.json") }

// finalKeep is how long a merged or closed PR is remembered; the list only
// asks about PRs of sessions from the last week (prScope) unless selected.
const finalKeep = 30 * 24 * time.Hour

type finalPR struct {
	Info PRInfo    `json:"info"`
	At   time.Time `json:"at"` // when it was looked up
}

var finalMu sync.Mutex

// KnownFinalPRs is the merged and closed PRs earlier lookups found.
func KnownFinalPRs() map[string]PRInfo {
	finalMu.Lock()
	defer finalMu.Unlock()
	out := map[string]PRInfo{}
	for u, f := range loadFinalPRs() {
		out[u] = f.Info
	}
	return out
}

func loadFinalPRs() map[string]finalPR {
	var m map[string]finalPR
	b, err := os.ReadFile(finalPRsPath())
	if err != nil || json.Unmarshal(b, &m) != nil || m == nil {
		return map[string]finalPR{}
	}
	return m
}

// keepFinalPRs adds the merged and closed PRs among got to finalPRsPath,
// dropping those older than finalKeep. The watcher's answers count too,
// since it forgets a merged PR after a week.
func keepFinalPRs(got map[string]PRInfo, now time.Time) {
	finalMu.Lock()
	defer finalMu.Unlock()
	m := loadFinalPRs()
	changed := false
	for u, p := range got {
		if _, have := m[u]; p.Final() && !have {
			m[u], changed = finalPR{Info: p, At: now}, true
		}
	}
	for u, f := range m {
		if now.Sub(f.At) > finalKeep {
			delete(m, u)
			changed = true
		}
	}
	if !changed {
		return
	}
	if err := WriteJSON(finalPRsPath(), m); err != nil {
		state.LogActivity("pr lookups: couldn't keep the merged and closed PRs: %v", err)
	}
}
