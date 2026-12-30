package github

import (
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Merging several PRs with one answer: PlanMerges asks GitHub about the PRs
// picked and says which would merge, in order, and which are left out and
// why; StartMerges merges a plan the user agreed to. Only ever a merge
// commit (never squash, rebase, auto-merge or admin), of the head and into
// the base the plan listed, and only while GitHub calls the PR ready: each
// is asked about again just before its merge, and one that changed is
// skipped. PRs of one repo go one after another, since each merge moves the
// base; different repos run at once. No drawing here: any screen can use it.

// MergeItem is a PR a plan would merge.
type MergeItem struct {
	URL, Title   string
	Base         string        // destination shown in the plan
	originalBase string        // branch before GitHub retargets a stack
	lower        []StackMember // all must merge in this run before retargeting
	Head         string        // the commit it merges, and no other
	After        []string      // PRs of the plan that must merge first (ccs depends)
	Optional     []string      // its failing checks, none required (PRInfo.OptionalFailing)
}

// MergeLeft is a PR left out of a plan, and why.
type MergeLeft struct{ URL, Why string }

// MergePlan is what StartMerges would do: PRs in merge order.
type MergePlan struct {
	PRs  []MergeItem
	Left []MergeLeft
}

// MergeState is how far one PR of a run has got.
type MergeState int

const (
	MergeQueued   MergeState = iota // not started
	MergeChecking                   // GitHub is being asked about it again
	MergeMerging                    // gh pr merge is running
	MergeMerged
	MergeInQueue // in its base's merge queue: GitHub merges it by itself, or drops it
	MergePending // GitHub accepted it but is still merging
	MergeSkipped // not tried: Why says what changed
	MergeFailed  // tried, and not merged as far as ccs knows
)

// Ended says nothing more happens to it.
func (s MergeState) Ended() bool { return s >= MergeMerged }

// MergeProgress is one PR of a run: Info is the PR as GitHub gave it after
// the merge (InfoOK), Told and TellErr the owning sessions, as PRActResult.
type MergeProgress struct {
	MergeItem
	State   MergeState
	Why     string
	Info    PRInfo
	InfoOK  bool
	Told    []string
	TellErr []string
}

// mergeCheckEvery and mergeCheckFor are how often and for how long a PR
// whose mergeability GitHub is still working out is asked about again.
var (
	mergeCheckEvery = 2 * time.Second
	mergeCheckFor   = 20 * time.Second
)

// mergeErrFor is how long GitHub is asked whether an action went through after
// gh failed in a way that doesn't say (unsure).
var mergeErrFor = 6 * time.Second

var unsureErr = regexp.MustCompile(`(?i)timed? ?out|deadline|http 5\d\d|\beof\b|connection|network|i/o|tls`)

// unsure says err leaves open whether GitHub did what gh asked: gh gave up or
// lost it, where a refusal says why.
func unsure(err error) bool {
	return errors.Is(err, proc.ErrTimedOut) || unsureErr.MatchString(err.Error())
}

// MergeLookup asks GitHub about urls, never the watcher; stubbed in tests.
var MergeLookup = func(urls []string) (map[string]PRInfo, error) {
	gh, err := exec.LookPath("gh")
	if err != nil {
		return nil, err
	}
	out := map[string]PRInfo{}
	var failed error
	for batch := range slices.Chunk(urls, PRBatch) {
		infos, err := QueryPRs(gh, batch)
		for u, p := range infos {
			out[u] = p
		}
		if err != nil {
			failed = err
		}
	}
	return out, failed
}

// MergeReady says GitHub calls p ready to merge, whatever ccs depends says
// it waits on, and if not, why.
func MergeReady(p PRInfo) (bool, string) {
	g, why := p.ByHand().Status()
	return p.State == "OPEN" && g == PRReady, why
}

// settling: GitHub is still working out whether p can merge, as it does for
// a while after its base moved, and nothing else is wrong with it.
func settling(p PRInfo) bool {
	g, _ := MergeReady(p)
	if g || p.State != "OPEN" || p.MergeState != "UNKNOWN" {
		return false
	}
	group, why := p.ByHand().Status()
	return group == PRWaiting && why != "draft"
}

// waitsOn is the PRs u must merge after (ccs depends) that haven't merged,
// GitHub asked about each one saved state calls open.
func waitsOn(u string) []string {
	deps := LoadDepends()
	if deps.Depends[u] == nil {
		return nil
	}
	st, _ := LoadPRWatchState()
	blocked, _ := listBlocked(u, deps, st, true)
	return slices.DeleteFunc(blocked, func(a string) bool {
		ended, _, err := prereqEnd(a)
		return err == nil && ended == "merged"
	})
}

// PlanMerges asks GitHub about urls now and plans their merges. It blocks:
// call it off the UI goroutine.
func PlanMerges(urls []string) MergePlan {
	var plan MergePlan
	why := map[string]string{} // each one left out
	infos, err := MergeLookup(urls)
	for end := time.Now().Add(mergeCheckFor); time.Now().Before(end); {
		var again []string
		for _, u := range urls {
			if settling(infos[u]) {
				again = append(again, u)
			}
		}
		if len(again) == 0 {
			break
		}
		time.Sleep(mergeCheckEvery)
		more, moreErr := MergeLookup(again)
		if moreErr != nil {
			break // what it last said stands
		}
		for u, p := range more {
			infos[u] = p
		}
	}
	stacks := map[string]stackInfo{}
	after := map[string][]string{}
	for _, u := range urls {
		p, ok := infos[u]
		if !ok {
			why[u] = "couldn't ask GitHub about it"
			if err != nil {
				why[u] += ": " + cleanErr(err)
			}
			continue
		}
		if ready, status := MergeReady(p); !ready {
			why[u] = "not ready: " + status
			continue
		}
		if p.Head == "" {
			why[u] = "GitHub didn't say which commit it's at"
			continue
		}
		// Settings that can't be read don't leave it out: GitHub refuses a
		// merge commit where they're off, and nothing else is ever tried.
		if r, err := mergeSettings(u); err == nil && !r.Merge {
			why[u] = RepoOf(u) + " doesn't allow merge commits: merge it on its own"
			continue
		}
		stack, e := readStack(u, p.Head)
		if e != nil {
			why[u] = cleanErr(e)
			continue
		}
		after[u] = waitsOn(u)
		if len(stack.below) > 0 {
			if stack.base == "" {
				why[u] = "GitHub didn't give the stack base"
				continue
			}
			stacks[u] = stack
		}
		for _, member := range stack.below {
			if !slices.Contains(after[u], member.URL) {
				after[u] = append(after[u], member.URL)
			}
		}
	}
	// One waiting on something that won't merge here is left out, and so is
	// whatever waits on that one.
	for changed := true; changed; {
		changed = false
		for _, u := range urls {
			if why[u] != "" {
				continue
			}
			for _, a := range after[u] {
				if !slices.Contains(urls, a) || why[a] != "" {
					why[u], changed = "must merge after "+PRName(a)+", which isn't merging here", true
					break
				}
			}
		}
	}
	placed := map[string]bool{}
	for moved := true; moved; {
		moved = false
		for _, u := range urls {
			if placed[u] || why[u] != "" || slices.ContainsFunc(after[u], func(a string) bool { return !placed[a] }) {
				continue
			}
			p := infos[u]
			item := MergeItem{URL: u, Title: p.Title, Base: p.BaseRef, Head: p.Head, After: after[u], Optional: p.OptionalFailing()}
			if stack, ok := stacks[u]; ok {
				item.originalBase, item.Base, item.lower = p.BaseRef, stack.base, stack.below
			}
			plan.PRs = append(plan.PRs, item)
			placed[u], moved = true, true
			break // from the top again, so the order stays as close to urls as it can
		}
	}
	for _, u := range urls {
		switch {
		case why[u] != "":
			plan.Left = append(plan.Left, MergeLeft{u, why[u]})
		case !placed[u]: // ccs depends refuses a circle, but the file could hold one
			plan.Left = append(plan.Left, MergeLeft{u, "it and another wait on each other (ccs depends)"})
		}
	}
	return plan
}

// mergeSettings is a PR's repo's merge methods; stubbed in tests.
var mergeSettings = LookupRepoMerges

// MergeRun is a plan being merged. Its methods may be called from any
// goroutine.
type MergeRun struct {
	mu      sync.Mutex
	prs     []MergeProgress
	stopped bool
	changed chan struct{} // holds one token when Progress has something new
	stop    chan struct{}
	done    chan struct{}
}

// StartMerges merges plan's PRs off the caller's goroutine, at most max at
// once, one at a time in each repo. Each outcome goes to the activity log
// as it lands, whoever is still watching.
func StartMerges(plan MergePlan, max int) *MergeRun {
	r := &MergeRun{changed: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{})}
	for _, p := range plan.PRs {
		r.prs = append(r.prs, MergeProgress{MergeItem: p})
	}
	state.LogActivity("merging %d PRs: started; %d left out", len(plan.PRs), len(plan.Left))
	go r.run(max)
	return r
}

// Stop leaves alone every PR whose merge hasn't started; one gh is merging
// now runs to its end.
func (r *MergeRun) Stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.stopped {
		r.stopped = true
		close(r.stop)
	}
}

// Stopping says Stop was called.
func (r *MergeRun) Stopping() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stopped
}

// Progress is each PR as it stands, in the plan's order.
func (r *MergeRun) Progress() []MergeProgress {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.prs)
}

// Changed gets a value when Progress has something new.
func (r *MergeRun) Changed() <-chan struct{} { return r.changed }

// Done is closed once every PR has ended.
func (r *MergeRun) Done() <-chan struct{} { return r.done }

func (r *MergeRun) set(i int, f func(*MergeProgress)) {
	r.mu.Lock()
	f(&r.prs[i])
	r.mu.Unlock()
	select {
	case r.changed <- struct{}{}:
	default:
	}
}

func (r *MergeRun) run(max int) {
	defer close(r.done)
	max = min(max, len(r.prs))
	finished := make(chan int)
	running := map[string]bool{} // the repos with one under way
	for {
		waiting := 0
		now := r.Progress()
		stateOf := map[string]MergeState{}
		for _, p := range now {
			stateOf[p.URL] = p.State
		}
		for i, p := range now {
			if p.State != MergeQueued {
				continue
			}
			bad, wait := "", false
			for _, a := range p.After {
				switch s := stateOf[a]; {
				case s == MergeMerged:
				case s == MergePending:
					bad = PRName(a) + " is still merging"
				case s == MergeInQueue:
					bad = PRName(a) + " is only queued to merge, and this must merge after it"
				case s.Ended():
					bad = PRName(a) + " didn't merge, and this must merge after it"
				default:
					wait = true
				}
			}
			switch {
			case r.Stopping():
				bad = "stopped before it started"
			case bad == "" && (wait || len(running) >= max || running[RepoOf(p.URL)]):
				waiting++
				continue
			}
			if bad != "" {
				r.end(i, MergeProgress{State: MergeSkipped, Why: bad})
				stateOf[p.URL] = MergeSkipped
				continue
			}
			running[RepoOf(p.URL)] = true
			stateOf[p.URL] = MergeChecking
			r.set(i, func(p *MergeProgress) { p.State = MergeChecking })
			go func() {
				r.end(i, r.mergeOne(i, p.MergeItem))
				finished <- i
			}()
		}
		if len(running) == 0 {
			if waiting == 0 {
				return
			}
			continue // a skip above settled what these waited on
		}
		i := <-finished
		delete(running, RepoOf(now[i].URL))
	}
}

// end records and logs a PR's outcome.
func (r *MergeRun) end(i int, out MergeProgress) {
	r.set(i, func(p *MergeProgress) {
		out.MergeItem = p.MergeItem
		*p = out
	})
	what := map[MergeState]string{MergeMerged: "merged", MergePending: "pending", MergeInQueue: QueuedToMerge, MergeSkipped: "skipped", MergeFailed: "failed"}[out.State]
	if out.Why != "" {
		what += ": " + out.Why
	}
	state.LogActivity("merging PRs: %s: %s; told %v; couldn't tell %v", out.URL, what, out.Told, out.TellErr)
}

// mergeOne asks GitHub about p again and, when it's still what was listed
// and still ready, merges it.
func (r *MergeRun) mergeOne(i int, p MergeItem) MergeProgress {
	for try := 0; ; try++ {
		end := time.Now().Add(mergeCheckFor)
		var stack stackInfo
		var err error
		for {
			if why := r.recheck(p, end); why != "" {
				return MergeProgress{State: MergeSkipped, Why: why}
			}
			stack, err = readStack(p.URL, p.Head)
			if err != nil {
				return MergeProgress{State: MergeSkipped, Why: cleanErr(err)}
			}
			if len(p.lower) > 0 && stack.below != nil && stack.base != p.Base {
				return MergeProgress{State: MergeSkipped, Why: "stack base changed"}
			}
			if len(stack.below) == 0 {
				break
			}
			// GitHub may list a PR we just merged as open for another read.
			for _, member := range stack.below {
				if !slices.Contains(p.lower, member) || !time.Now().Before(end) {
					return MergeProgress{State: MergeSkipped, Why: "still open below: " + PRName(member.URL)}
				}
			}
			r.pause()
		}
		if r.Stopping() {
			return MergeProgress{State: MergeSkipped, Why: "stopped before it started"}
		}
		r.set(i, func(p *MergeProgress) { p.State = MergeMerging })
		state.LogActivity("merging PRs: %s at %s into %s: merging", p.URL, p.Head, p.Base)
		args := append(ActMerge.ArgsWith(p.URL, MethodMerge), "--match-head-commit", p.Head)
		var async MergeState
		if stack.below != nil {
			async, err = asyncMerge(ActMerge, p.URL, MethodMerge, p.Head)
		} else {
			_, err = PRActGH(args...)
		}
		if err != nil && try == 0 && strings.Contains(strings.ToLower(err.Error()), "base branch was modified") {
			// The merge before it is still settling: look again, once.
			r.set(i, func(p *MergeProgress) { p.State = MergeChecking })
			r.pause()
			continue
		}
		return confirm(p, err, async)
	}
}

// confirm asks GitHub whether p has really merged, whatever gh said: gh may
// fail or time out after the merge went through, and says yes when it only
// joined a merge queue (MergeInQueue).
func confirm(p MergeItem, ghErr error, async MergeState) MergeProgress {
	out := MergeProgress{State: MergeFailed}
	long := mergeCheckFor
	if ghErr != nil {
		if long = 0; unsure(ghErr) {
			long = mergeErrFor
		}
	}
	for end := time.Now().Add(long); ; time.Sleep(mergeCheckEvery) {
		infos, err := MergeLookup([]string{p.URL})
		info, ok := infos[p.URL]
		if ok {
			out.Info, out.InfoOK = info, true
			if info.State == "MERGED" {
				out.State = MergeMerged
				out.Told, out.TellErr = tellOwners(ActMerge, p.URL, MethodMerge, Landed)
				return out
			}
			if info.Queued || async != MergePending && ghErr == nil && landingOf(info, true) == LandingQueued {
				out.State = MergeInQueue
				out.Told, out.TellErr = tellOwners(ActMerge, p.URL, MethodMerge, LandingQueued)
				return out
			}
		}
		if async == MergePending {
			out.State = MergePending
			out.Why = "GitHub is still merging it, check before trying again"
			out.Told, out.TellErr = tellOwners(ActMerge, p.URL, MethodMerge, LandingUnseen)
			return out
		}
		if async == MergeInQueue {
			out.State = MergeInQueue
			out.Told, out.TellErr = tellOwners(ActMerge, p.URL, MethodMerge, LandingQueued)
			return out
		}
		if time.Now().Before(end) {
			continue
		}
		switch {
		case ghErr != nil:
			if out.Why = cleanErr(ghErr); !ok {
				out.Why += "; GitHub couldn't be asked whether it merged all the same, so look before trying again"
			}
		case out.InfoOK:
			out.Why = "gh accepted it, but GitHub still shows it open"
		case err != nil:
			out.Why = "gh accepted it, but GitHub couldn't be asked whether it merged: " + cleanErr(err)
		default:
			out.Why = "gh accepted it, but GitHub didn't say whether it merged"
		}
		return out
	}
}

// recheck is why p mustn't merge now, "" when it may: asked of GitHub
// again, waiting only mergeCheckFor for it to work out mergeability.
func (r *MergeRun) recheck(p MergeItem, end time.Time) string {
	for {
		infos, err := MergeLookup([]string{p.URL})
		if r.Stopping() {
			return "stopped before it started"
		}
		info, ok := infos[p.URL]
		ready, why := MergeReady(info)
		switch {
		case !ok && err != nil:
			return "couldn't ask GitHub about it again: " + cleanErr(err)
		case !ok:
			return "GitHub said nothing about it when asked again"
		case info.State != "OPEN":
			return "already " + strings.ToLower(why)
		case info.Head != p.Head:
			return "it has new commits since it was listed"
		case len(p.lower) > 0 && info.BaseRef == p.originalBase && info.BaseRef != p.Base && time.Now().Before(end):
		// Wait for GitHub to retarget the PR after its prerequisites merged.
		case info.BaseRef != p.Base:
			return "it now merges into " + info.BaseRef + ", not " + p.Base
		case ready:
			return r.stillWaits(p)
		case !settling(info):
			return "no longer ready: " + why
		case !time.Now().Before(end):
			return "GitHub hadn't worked out whether it can merge after " + mergeCheckFor.String()
		}
		r.pause()
	}
}

// stillWaits says p must merge after something that hasn't merged, as
// ccs depends has it now.
func (r *MergeRun) stillWaits(p MergeItem) string {
	merged := map[string]bool{}
	for _, q := range r.Progress() {
		merged[q.URL] = q.State == MergeMerged
	}
	for _, a := range waitsOn(p.URL) {
		if !merged[a] {
			return "must merge after " + PRName(a)
		}
	}
	if r.Stopping() {
		return "stopped before it started"
	}
	return ""
}

// pause waits mergeCheckEvery, or until Stop.
func (r *MergeRun) pause() {
	select {
	case <-r.stop:
	case <-time.After(mergeCheckEvery):
	}
}

// cleanErr is an error on one line, safe to draw.
func cleanErr(err error) string {
	if IsRateLimited(err) {
		var limited *RateLimitedError
		if errors.As(err, &limited) {
			return fmt.Sprintf("GitHub rate-limited until %s", limited.Until.Local().Format("15:04"))
		}
	}
	return strings.Join(strings.Fields(transcript.CleanText(err.Error())), " ")
}
