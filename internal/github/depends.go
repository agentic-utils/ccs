package github

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Merge order: `ccs depends <PR> --after <PR>` records that one PR must not
// merge before another has (or before a commit, or another PR's merge
// commit, is on a branch: dependref.go). ccs watch then holds the dependent's ready event,
// ccs prs shows it blocked, and the events say at once when auto-merge is on
// for a blocked PR or one merged early. ccs refuses no merge: GitHub's
// auto-merge, the browser and other machines are out of its reach, so it
// tells, and the owner acts.

// PRDepend is one PR's prerequisites.
type PRDepend struct {
	After []string `json:"after"` // the PRs that must merge first
	// Dropped is the waits ccs watch forgot because their PR closed without
	// merging, kept only until its dependency_dropped event is written.
	Dropped []string  `json:"dropped,omitempty"`
	By      string    `json:"by,omitempty"` // the session that last declared it, when one did
	At      time.Time `json:"at"`
}

// DependsFile is dependsPath: each dependent PR's prerequisites, and what
// GitHub last said of the PRs they name that the watcher's state doesn't
// know (another author's, another owner's, or ended longer ago than it keeps
// them).
type DependsFile struct {
	Depends map[string]*PRDepend `json:"depends"`
	Ends    map[string]*PREndRec `json:"ends,omitempty"`
}

// PREndRec is what GitHub said of a PR when Checked: "merged" (final),
// "closed" or "open" (asked again after endRecheck).
type PREndRec struct {
	State    string    `json:"state"`
	MergedAt string    `json:"merged_at,omitempty"`
	Checked  time.Time `json:"checked"`
}

// endRecheck is how long an answer of open or closed is trusted; merged is
// for good. dependsLookups is how many PRs one pass of ccs watch, or one
// ccs depends listing, asks GitHub about beyond those it must judge this
// pass; the rest wait for the next, oldest answer first.
const (
	endRecheck     = 30 * time.Minute
	dependsLookups = 20
)

func DependsPath() string { return filepath.Join(filepath.Dir(state.SettingsPath), "depends.json") }

func dependsLockPath() string {
	return filepath.Join(filepath.Dir(state.SettingsPath), "depends.lock")
}

// LoadDepends reads the dependencies without the lock (a reader sees the old
// or the new file, never half of one).
func LoadDepends() DependsFile {
	var d DependsFile
	if b, err := os.ReadFile(DependsPath()); err == nil {
		json.Unmarshal(b, &d)
	}
	if d.Depends == nil {
		d.Depends = map[string]*PRDepend{}
	}
	return d
}

// WithDepends runs f on the dependencies under an exclusive lock and saves
// them if f says they changed (a unique temp file, then a rename).
func WithDepends(f func(d *DependsFile) bool) error {
	path := DependsPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(dependsLockPath(), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	d := LoadDepends()
	if !f(&d) {
		return nil
	}
	data, err := json.MarshalIndent(d, "", " ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "depends-*.tmp")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	tmp.Close()
	if err := os.Rename(tmp.Name(), path); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}

var prShort = regexp.MustCompile(`^(?:([A-Za-z0-9_.-]+)/)?([A-Za-z0-9_.-]+)#([0-9]+)$`)

// resolvePR turns what was typed into a PR's address: the address itself,
// owner/repo#N, or repo#N when the PRs ccs knows (the watcher's state, the
// claims and the dependencies) have exactly one repo of that name.
func resolvePR(ref string) (string, error) {
	// One spelling per PR: "02" and "2" are the same number, and what is
	// stored must be what the watcher looks up.
	address := func(owner, repo, number string) string {
		n, _ := strconv.Atoi(number)
		return fmt.Sprintf("https://github.com/%s/%s/pull/%d", owner, repo, n)
	}
	if p := transcript.PRURL.FindStringSubmatch(ref); p != nil {
		return address(p[1], p[2], p[3]), nil
	}
	m := prShort.FindStringSubmatch(ref)
	if m == nil {
		return "", fmt.Errorf("not a PR: %s (give its address, owner/repo#N, or repo#N)", ref)
	}
	if m[1] != "" {
		return address(m[1], m[2], m[3]), nil
	}
	switch owners := knownOwners(m[2]); len(owners) {
	case 0:
		return "", fmt.Errorf("ccs knows no repo called %s: give %s as owner/%s#%s or its address", m[2], ref, m[2], m[3])
	case 1:
		return address(owners[0], m[2], m[3]), nil
	}
	return "", fmt.Errorf("more than one owner has a repo called %s: give %s as owner/%s#%s", m[2], ref, m[2], m[3])
}

// dependsOn: pr waits, through any chain, for target. A wait on a PR
// reaching a branch is a wait on that PR.
func (d DependsFile) dependsOn(pr, target string, seen map[string]bool) bool {
	if seen[pr] {
		return false
	}
	seen[pr] = true
	dep := d.Depends[pr]
	if dep == nil {
		return false
	}
	for _, a := range dep.After {
		if b := basePR(a); b == target || d.dependsOn(b, target, seen) {
			return true
		}
	}
	return false
}

// Depend records that pr must merge after each of after (PRs, or commits or
// PRs reaching a branch: dependref.go). A PR can't wait for itself (on any
// branch), nor for one that waits for it.
func Depend(pr string, after []string, now time.Time) (string, error) {
	by := ""
	if me, err := callingSession(); err == nil {
		by = me.Name
	}
	var msg string
	var failed error
	err := WithDepends(func(d *DependsFile) bool {
		dep := d.Depends[pr]
		if dep == nil {
			dep = &PRDepend{}
		}
		added := false
		for _, a := range after {
			if basePR(a) == pr {
				failed = fmt.Errorf("%s can't wait for itself", PRName(pr))
				return false
			}
			if d.dependsOn(a, pr, map[string]bool{}) {
				failed = fmt.Errorf("%s already waits for %s: that would be a circle", PRName(a), PRName(pr))
				return false
			}
			if !slices.Contains(dep.After, a) {
				dep.After = append(dep.After, a)
				added = true
			}
		}
		msg = fmt.Sprintf("%s waits for %s", PRName(pr), prNames(dep.After))
		if !added {
			return false
		}
		dep.By, dep.At = by, now
		d.Depends[pr] = dep
		return true
	})
	if failed != nil {
		return "", failed
	}
	return msg, err
}

// Undepend drops pr's prerequisites.
func Undepend(pr string) (string, error) {
	msg := PRName(pr) + " waited for nothing"
	err := WithDepends(func(d *DependsFile) bool {
		if d.Depends[pr] == nil {
			return false
		}
		delete(d.Depends, pr)
		msg = PRName(pr) + " no longer waits for anything"
		return true
	})
	return msg, err
}

func prNames(urls []string) string {
	names := make([]string, len(urls))
	for i, u := range urls {
		names[i] = PRName(u)
	}
	return strings.Join(names, ", ")
}

// unmetAfter is the prerequisites of pr that haven't merged, by what merged
// says of each (unknown counts as not merged).
func (d DependsFile) unmetAfter(pr string, merged func(string) bool) []string {
	dep := d.Depends[pr]
	if dep == nil {
		return nil
	}
	var unmet []string
	for _, a := range dep.After {
		if !merged(a) {
			unmet = append(unmet, a)
		}
	}
	return unmet
}

// PREnd is a PR's end state as GitHub has it now ("merged", "closed" or
// "open") and when it merged. Stubbed in tests.
var PREnd = func(pr string) (ended, mergedAt string, err error) {
	p := transcript.PRURL.FindStringSubmatch(pr)
	if p == nil {
		return "", "", fmt.Errorf("not a PR: %s", pr)
	}
	n, _ := strconv.Atoi(p[3])
	return prEnd(&WatchedPR{Repo: p[1] + "/" + p[2], Number: n})
}

// mergeOrder answers, for one pass, whether and when a prerequisite merged:
// this pass's searches first, then what the state knew, and GitHub itself
// (PREnd, once a pass) for a PR neither settles: one the watch doesn't
// cover, or one the state has open that the open search no longer lists
// (the merged search can lag); a merge GitHub told of on an earlier pass
// (deps.Ends) is final and never asked again. Not knowing counts as not
// merged. What GitHub says is kept in learned, for settleDepends to save.
type mergeOrder struct {
	deps  DependsFile
	known map[string]*WatchedPR
	open  map[string]bool
	// unread: of open, those a quick pass took from the saved state without
	// reading them: open as last seen, so mergedAt asks rather than trusts it.
	unread  map[string]bool
	merged  map[string]time.Time // each PR known to have merged, and when (zero: time unknown)
	closed  map[string]bool      // each PR known to have closed without merging
	fresh   map[string]bool      // of those, the ones GitHub said so of this pass
	asked   map[string]bool
	learned map[string]*PREndRec // GitHub's answers this pass
	now     time.Time
}

func newMergeOrder(deps DependsFile, known map[string]*WatchedPR, open, merged []WatchedPR, now time.Time) *mergeOrder {
	q := &mergeOrder{deps: deps, known: known, open: map[string]bool{}, merged: map[string]time.Time{}, closed: map[string]bool{}, fresh: map[string]bool{}, asked: map[string]bool{}, learned: map[string]*PREndRec{}, now: now}
	for _, p := range open {
		q.open[p.URL] = true
	}
	for u, e := range deps.Ends {
		if e.State == "merged" {
			q.merged[u] = parseTime(e.MergedAt)
		}
	}
	for u, p := range known {
		if p.State == "merged" {
			q.merged[u] = parseTime(p.MergedAt)
		}
	}
	for _, p := range merged {
		q.merged[p.URL] = parseTime(p.MergedAt)
	}
	return q
}

// ask is PREnd, its answer kept in learned.
func (q *mergeOrder) ask(u string) (ended, at string, err error) {
	q.asked[u] = true
	ended, at, err = prereqEnd(u)
	if err == nil {
		q.learned[u] = &PREndRec{State: ended, MergedAt: at, Checked: q.now}
	}
	return ended, at, err
}

// mergedAt: whether u has merged, and when.
func (q *mergeOrder) mergedAt(u string) (bool, time.Time) {
	if at, ok := q.merged[u]; ok {
		return true, at
	}
	if (q.open[u] && !q.unread[u]) || q.asked[u] {
		return false, time.Time{}
	}
	if p := q.known[u]; p != nil && p.State == "closed" {
		q.closed[u] = true
		return false, time.Time{}
	}
	ended, at, err := q.ask(u)
	if err != nil {
		logUnlessOut(err, "pr watch: couldn't tell whether %s, which another PR waits for, has merged: %v", u, err)
		return false, time.Time{}
	}
	if ended != "merged" {
		q.closed[u], q.fresh[u] = ended == "closed", ended == "closed"
		return false, time.Time{}
	}
	q.merged[u] = parseTime(at)
	return true, q.merged[u]
}

// ended says the pass knows u has ended although the open search (or a
// quick pass's saved state) still lists it: GitHub said this pass that it
// merged or closed, or a merge was recorded earlier (depends.json's Ends).
// It never asks.
func (q *mergeOrder) ended(u string) bool {
	_, merged := q.merged[u]
	return merged || q.fresh[u]
}

// unmet is the prerequisites of pr that haven't merged.
func (q *mergeOrder) unmet(pr string) []string {
	return q.deps.unmetAfter(pr, func(a string) bool {
		ok, _ := q.mergedAt(a)
		return ok
	})
}

// closedAfter is the prerequisites of pr that closed without merging: a
// wait that can never end as declared.
func (q *mergeOrder) closedAfter(pr string) []string {
	var closed []string
	for _, a := range q.unmet(pr) {
		if q.closed[a] {
			closed = append(closed, a)
		}
	}
	return closed
}

// ClosedReason is why a dependency was dropped, on dependency_dropped.
const ClosedReason = "closed without merging"

// dropClosed forgets, for each open PR, the prerequisites that closed
// without merging (they never will, so the PR would wait for ever), and
// says what each open PR has had forgotten and not yet been told of. A wait
// is forgotten only when GitHub says now that its PR is closed (the saved
// state may be stale: a PR reopened since). It moves from After to Dropped
// in the file as it is under the lock, and this pass judges by that file,
// so a declaration made meanwhile holds. Dropped is cleared by
// clearDropped once the events are written, so a pass that dies between
// says it again rather than never. On an error nothing is forgotten, and
// the PRs show "waits on a closed PR" until a later pass manages it.
func (q *mergeOrder) dropClosed() (map[string][]string, error) {
	want := map[string][]string{}
	told := false
	for u, dep := range q.deps.Depends {
		if !q.open[u] {
			continue
		}
		told = told || len(dep.Dropped) > 0
		for _, a := range q.closedAfter(u) {
			if q.closedNow(a) {
				want[u] = append(want[u], a)
			}
		}
	}
	if len(want) == 0 && !told {
		return nil, nil
	}
	var saved DependsFile
	err := WithDepends(func(d *DependsFile) bool {
		changed := false
		for u, closed := range want {
			dep := d.Depends[u]
			if dep == nil {
				continue
			}
			for _, a := range closed {
				if i := slices.Index(dep.After, a); i >= 0 {
					dep.After = slices.Delete(dep.After, i, i+1)
					if !slices.Contains(dep.Dropped, a) {
						dep.Dropped = append(dep.Dropped, a)
					}
					changed = true
				}
			}
		}
		saved = *d
		return changed
	})
	if err != nil {
		return nil, err
	}
	q.deps = saved
	dropped := map[string][]string{}
	for u, dep := range saved.Depends {
		if q.open[u] && len(dep.Dropped) > 0 {
			dropped[u] = slices.Clone(dep.Dropped)
		}
	}
	return dropped, nil
}

// closedNow: GitHub says now that u closed without merging. Asked at most
// once a pass; an answer of open or merged corrects what the pass knew.
func (q *mergeOrder) closedNow(u string) bool {
	if q.fresh[u] {
		return true
	}
	if q.asked[u] {
		return false
	}
	ended, at, err := q.ask(u)
	if err != nil {
		logUnlessOut(err, "pr watch: couldn't tell whether %s, which another PR waits for, is still closed: %v", u, err)
		return false
	}
	switch ended {
	case "closed":
		q.fresh[u] = true
		return true
	case "merged":
		q.merged[u] = parseTime(at)
	}
	q.closed[u] = false
	return false
}

// clearDropped forgets the dropped waits the events have now told of
// (dependent to dropped PRs), and the records left with nothing to wait for.
func clearDropped(told map[string][]string) {
	if len(told) == 0 {
		return
	}
	err := WithDepends(func(d *DependsFile) bool {
		changed := false
		for u, gone := range told {
			dep := d.Depends[u]
			if dep == nil {
				continue
			}
			kept := slices.DeleteFunc(slices.Clone(dep.Dropped), func(a string) bool { return slices.Contains(gone, a) })
			if len(kept) != len(dep.Dropped) {
				dep.Dropped, changed = kept, true
			}
			if len(dep.After) == 0 && len(dep.Dropped) == 0 {
				delete(d.Depends, u)
				changed = true
			}
		}
		return changed
	})
	if err != nil {
		state.LogActivity("pr watch: couldn't clear the dropped waits already told of: %v", err)
	}
}

// early is what pr, merged at t, was to merge after that hadn't merged by
// then: not merged at all, or merged later.
func (q *mergeOrder) early(pr string, t time.Time) []string {
	return q.deps.unmetAfter(pr, func(a string) bool {
		ok, at := q.mergedAt(a)
		return ok && (t.IsZero() || !at.After(t))
	})
}

// listBlocked is what an open PR still waits for, for ccs prs and the list,
// which have no pass of their own, and which of those closed without
// merging: what the watcher's state st knows has merged or closed; for a
// prerequisite it doesn't list, the watcher's own answer when it has judged
// this declaration (made before its last pass), else GitHub when online,
// else not merged (and not known closed).
func listBlocked(u string, deps DependsFile, st PRWatchState, online bool) (blocked, closed []string) {
	dep := deps.Depends[u]
	if dep == nil {
		return nil, nil
	}
	judged := st.PRs[u] != nil && st.PRs[u].State == "open" && !dep.At.After(st.Updated)
	blocked = deps.unmetAfter(u, func(a string) bool {
		if p := st.PRs[a]; p != nil {
			if p.State == "closed" {
				closed = append(closed, a)
			}
			return p.State == "merged"
		}
		if e := deps.Ends[a]; e != nil && e.State == "merged" {
			return true // final
		}
		if judged {
			if slices.Contains(st.PRs[u].ClosedAfter, a) {
				closed = append(closed, a)
			}
			return !slices.Contains(st.PRs[u].BlockedBy, a)
		}
		if online {
			ended, _, err := prereqEnd(a)
			if err == nil && ended == "closed" {
				closed = append(closed, a)
			}
			return err == nil && ended == "merged"
		}
		return false
	})
	return blocked, closed
}

// BlockedNow is what pr still waits for, and which of those closed without
// merging, from saved state only (no network): for the list, which draws
// each PR's status from GitHub's own answer.
func BlockedNow(pr string) (blocked, closed []string) {
	deps := LoadDepends()
	if deps.Depends[pr] == nil {
		return nil, nil
	}
	st, _ := LoadPRWatchState()
	return listBlocked(pr, deps, st, false)
}

// blockedText is a waiting PR's status: "blocked: after" the prerequisites
// still open (or not known), and "waits on a closed PR" for those that
// closed without merging, never called plain blocked.
func blockedText(blocked, closed []string) string {
	var parts []string
	if open := openBlockers(blocked, closed); len(open) > 0 {
		parts = append(parts, "blocked: after "+prNames(open))
	}
	if len(closed) > 0 {
		parts = append(parts, closedText(closed))
	}
	return strings.Join(parts, "; ")
}

// closedText says a PR waits on closed (non-empty) PRs.
func closedText(closed []string) string {
	what := "waits on a closed PR: "
	if len(closed) > 1 {
		what = "waits on closed PRs: "
	}
	return what + prNames(closed) + " (closed without merging; ccs depends --drop to free it)"
}

// openBlockers is blocked without the closed ones.
func openBlockers(blocked, closed []string) []string {
	var open []string
	for _, a := range blocked {
		if !slices.Contains(closed, a) {
			open = append(open, a)
		}
	}
	return open
}

// endView is what is known of the PRs the merge order names: the watcher's
// state st, then GitHub's answers in ends (merged for good, the others while
// under endRecheck old).
type endView struct {
	st   PRWatchState
	ends map[string]*PREndRec
	now  time.Time
}

// answer is ends[u] when it can still be trusted.
func (v endView) answer(u string) *PREndRec {
	if e := v.ends[u]; e != nil && (e.State == "merged" || v.now.Sub(e.Checked) < endRecheck) {
		return e
	}
	return nil
}

// end is a dependent PR's state ("open", "merged" or "closed"), if known.
// The watcher's state comes first: a PR it has open is one it will judge
// (merged_early needs its record) when it sees it end.
func (v endView) end(u string) (string, bool) {
	if p := v.st.PRs[u]; p != nil {
		return p.State, true
	}
	if e := v.answer(u); e != nil {
		return e.State, true
	}
	return "", false
}

// prereq is a prerequisite's state, if known: a merge GitHub told of is
// final, whatever the watcher's state last saw.
func (v endView) prereq(u string) (string, bool) {
	if e := v.ends[u]; e != nil && e.State == "merged" {
		return "merged", true
	}
	return v.end(u)
}

// unsettled is the PRs the records name whose state isn't known: each
// record's own PR, and the prerequisites of those not known to have ended.
// Never asked first, then the longest unasked.
func (v endView) unsettled(d DependsFile) []string {
	seen := map[string]bool{}
	var out []string
	add := func(u string) {
		if !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	for u, dep := range d.Depends {
		s, ok := v.end(u)
		if !ok {
			add(u)
		} else if s != "open" {
			continue
		}
		for _, a := range dep.After {
			if _, ok := v.prereq(a); !ok {
				add(a)
			}
		}
	}
	checked := func(u string) time.Time {
		if e := v.ends[u]; e != nil {
			return e.Checked
		}
		return time.Time{}
	}
	slices.SortFunc(out, func(a, b string) int {
		if c := checked(a).Compare(checked(b)); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	return out
}

// settledRecord: a record that can go, since its PR has merged or closed,
// or every PR it waits for has merged (and no dropped wait is still to be
// told of).
func (v endView) settledRecord(u string, dep *PRDepend) bool {
	if s, ok := v.end(u); ok && s != "open" {
		return true
	}
	if len(dep.After) == 0 || len(dep.Dropped) > 0 {
		return false
	}
	for _, a := range dep.After {
		if s, _ := v.prereq(a); s != "merged" {
			return false
		}
	}
	return true
}

// settle asks GitHub about at most dependsLookups of the PRs the records
// name that neither st nor an earlier answer settles (learned: answers this
// pass already has), and saves the answers in the file's Ends; with prune it
// also forgets the records that are settled, and the answers no record
// names any more. It returns the view with every answer, and the records as
// they now stand (in memory, if saving failed).
func settle(st PRWatchState, learned map[string]*PREndRec, now time.Time, prune bool) (endView, DependsFile) {
	d := LoadDepends()
	v := endView{st: st, ends: map[string]*PREndRec{}, now: now}
	for u, e := range d.Ends {
		v.ends[u] = e
	}
	fresh := map[string]*PREndRec{}
	for u, e := range learned {
		v.ends[u], fresh[u] = e, e
	}
	asked := 0
	for _, u := range v.unsettled(d) {
		if asked == dependsLookups {
			break
		}
		asked++
		ended, at, err := prereqEnd(u)
		if err != nil {
			logUnlessOut(err, "ccs depends: couldn't tell whether %s has merged: %v", u, err)
			continue
		}
		e := &PREndRec{State: ended, MergedAt: at, Checked: now}
		v.ends[u], fresh[u] = e, e
	}
	apply := func(d *DependsFile) bool {
		changed := false
		if d.Ends == nil {
			d.Ends = map[string]*PREndRec{}
		}
		for u, e := range fresh {
			if o := d.Ends[u]; o != nil && (o.State == "merged" || *o == *e) {
				continue // merged is final
			}
			d.Ends[u], changed = e, true
		}
		if prune {
			for u, dep := range d.Depends {
				if v.settledRecord(u, dep) {
					delete(d.Depends, u)
					changed = true
				}
			}
		}
		named := map[string]bool{}
		for u, dep := range d.Depends {
			named[u] = true
			for _, a := range dep.After {
				named[a] = true
			}
		}
		for u := range d.Ends {
			if !named[u] {
				delete(d.Ends, u)
				changed = true
			}
		}
		return changed
	}
	// A dry run on a copy first, so a pass with nothing to change takes no lock.
	dry := DependsFile{Depends: maps.Clone(d.Depends), Ends: maps.Clone(d.Ends)}
	if !apply(&dry) {
		return v, d
	}
	var saved DependsFile
	if err := WithDepends(func(f *DependsFile) bool { c := apply(f); saved = *f; return c }); err != nil {
		state.LogActivity("ccs depends: couldn't save what GitHub said of the merge order's PRs: %v", err)
		return v, dry
	}
	return v, saved
}

// settleDepends is a ccs watch pass's settle, once its events are written
// and its state saved: the records of PRs that have ended, or whose waits
// have all merged, go, whether or not the watch covers them (another
// author's PR, another owner's, or one merged longer ago than it keeps).
func settleDepends(st *PRWatchState, learned map[string]*PREndRec, now time.Time) {
	settle(*st, learned, now, true)
}

// DependRow is one line of ccs depends: a PR and what it still waits for.
type DependRow struct {
	PR        string   `json:"pr"`
	After     []string `json:"after"`
	Waiting   []string `json:"waiting"`             // those of After not known to have merged
	Closed    []string `json:"closed,omitempty"`    // those of Waiting closed without merging (ccs watch drops them)
	Unchecked []string `json:"unchecked,omitempty"` // those of Waiting GitHub hasn't been asked about yet
	By        string   `json:"by,omitempty"`
}

// DependsList is every recorded dependency whose PR is still open (or not
// known to have ended), each prerequisite judged by the watcher's state,
// then GitHub's answers: at most dependsLookups asked now, the answers
// saved for the next listing and ccs watch. With no ccs watch running, it
// also forgets the settled records, as a pass would.
func DependsList() []DependRow {
	st, _ := LoadPRWatchState()
	v, d := settle(st, nil, time.Now(), !PRWatchRunning())
	rows := []DependRow{}
	for u, dep := range d.Depends {
		if len(dep.After) == 0 {
			continue // only dropped waits, about to be cleared
		}
		if s, ok := v.end(u); ok && s != "open" {
			continue // ended: nothing left to order
		}
		w := d.unmetAfter(u, func(a string) bool { s, _ := v.prereq(a); return s == "merged" })
		if w == nil {
			w = []string{}
		}
		var closed, unchecked []string
		for _, a := range w {
			switch s, ok := v.prereq(a); {
			case !ok:
				unchecked = append(unchecked, a)
			case s == "closed":
				closed = append(closed, a)
			}
		}
		rows = append(rows, DependRow{PR: u, After: dep.After, Waiting: w, Closed: closed, Unchecked: unchecked, By: dep.By})
	}
	slices.SortFunc(rows, func(a, b DependRow) int { return strings.Compare(a.PR, b.PR) })
	return rows
}

// afterFlag collects repeated --after values.
type afterFlag []string

func (a *afterFlag) String() string     { return strings.Join(*a, ",") }
func (a *afterFlag) Set(v string) error { *a = append(*a, v); return nil }

// RunDepends is `ccs depends [<PR> --after <PR>... | <PR> --drop] [--json]`.
func RunDepends(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("depends", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var after afterFlag
	fs.Var(&after, "after", "what must come first (repeat for several): a PR that must merge, <PR>@<branch>, or owner/repo@<sha>[:<branch>]")
	drop := fs.Bool("drop", false, "forget what the PR waits for")
	asJSON := fs.Bool("json", false, "print the list as JSON")
	fs.Usage = func() {
		fmt.Fprint(stderr, "Usage: ccs depends                          list the recorded merge order\n       ccs depends <PR> --after <PR>...     <PR> must not merge before the others have\n       ccs depends <PR> --after <PR>@<branch>\n                                            ... before the other's merge commit is on <branch>\n       ccs depends <PR> --after owner/repo@<sha>[:<branch>]   (or repo@<sha>, or the commit's address)\n                                            ... before that commit is on <branch> (default: the\n                                            repo's default branch)\n       ccs depends <PR> --drop              forget what <PR> waits for\n\nA PR is its address, owner/repo#N, or repo#N. ccs watch holds a waiting PR's ready\nevent, ccs prs shows it blocked, and blocked_automerge and merged_early say when\nauto-merge is on for it or it merged first. A wait on a PR closed without merging\nis dropped by ccs watch (dependency_dropped). ccs refuses no merge itself.\n\n")
		fs.PrintDefaults()
	}
	var refs []string
	for len(args) > 0 { // flags may come after the PR
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return 0
			}
			return 2
		}
		args = fs.Args()
		if len(args) > 0 {
			refs, args = append(refs, args[0]), args[1:]
		}
	}
	fail := func(err error) int {
		fmt.Fprintln(stderr, "ccs depends:", err)
		return 1
	}
	if len(refs) == 0 && len(after) == 0 && !*drop {
		rows := DependsList()
		if *asJSON {
			b, _ := json.MarshalIndent(rows, "", "  ")
			fmt.Fprintln(stdout, string(b))
			return 0
		}
		if len(rows) == 0 {
			fmt.Fprintln(stdout, "no merge order recorded")
		}
		for _, r := range rows {
			line := fmt.Sprintf("%s after %s", PRName(r.PR), prNames(r.After))
			if len(r.Waiting) == 0 {
				line += "  (all merged: free to merge)"
			} else if len(r.Waiting) < len(r.After) {
				line += "  (still waiting for " + prNames(r.Waiting) + ")"
			}
			if len(r.Closed) > 0 {
				line += "  (" + prNames(r.Closed) + " closed without merging: ccs watch drops it)"
			}
			if len(r.Unchecked) > 0 {
				line += "  (not checked with GitHub yet: " + prNames(r.Unchecked) + ")"
			}
			fmt.Fprintf(stdout, "%s\n   %s\n", line, r.PR)
		}
		return 0
	}
	if len(refs) != 1 || *drop == (len(after) > 0) {
		fs.Usage()
		return 2
	}
	pr, err := resolvePR(refs[0])
	if err != nil {
		return fail(err)
	}
	if *drop {
		msg, err := Undepend(pr)
		if err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, msg)
		return 0
	}
	var afters []string
	for _, a := range after {
		u, err := resolveAfter(a)
		if err != nil {
			return fail(err)
		}
		afters = append(afters, u)
	}
	msg, err := Depend(pr, afters, time.Now())
	if err != nil {
		return fail(err)
	}
	fmt.Fprintln(stdout, msg)
	return 0
}
