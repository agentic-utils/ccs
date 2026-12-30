package github

import (
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// PRAction is something the user does to a PR from ccs (the ^O popup's PR
// rows): each is one gh command, run as the user.
type PRAction string

const (
	ActMerge     PRAction = "merge"       // gh pr merge --merge (or the method the user picked)
	ActAutoMerge PRAction = "auto_merge"  // gh pr merge --auto --merge: GitHub merges it once it may
	ActAdmin     PRAction = "admin_merge" // gh pr merge --admin --merge: past checks and reviews
	ActDraft     PRAction = "draft"       // gh pr ready --undo
	ActReady     PRAction = "ready"       // gh pr ready
	ActClose     PRAction = "close"       // gh pr close
	ActReopen    PRAction = "reopen"      // gh pr reopen
)

// MergeMethod is how a merge lands: a merge commit (ccs's default, always
// used when the repo allows it), or squash or rebase, only ever when the
// repo turned merge commits off and the user picked one.
type MergeMethod string

const (
	MethodMerge  MergeMethod = "merge"
	MethodSquash MergeMethod = "squash"
	MethodRebase MergeMethod = "rebase"
)

// IsMerge says a merges the PR (merge, auto-merge, admin merge), so it takes
// a MergeMethod.
func (a PRAction) IsMerge() bool {
	return a == ActMerge || a == ActAutoMerge || a == ActAdmin
}

// Args is the gh command for a on the PR at url, merging with a merge
// commit.
func (a PRAction) Args(url string) []string { return a.ArgsWith(url, MethodMerge) }

// ArgsWith is the gh command for a on the PR at url, a merge landing by
// method ("" is a merge commit); method means nothing to the other actions.
func (a PRAction) ArgsWith(url string, method MergeMethod) []string {
	flag := "--merge"
	switch method {
	case MethodSquash:
		flag = "--squash"
	case MethodRebase:
		flag = "--rebase"
	}
	switch a {
	case ActMerge:
		return []string{"pr", "merge", url, flag}
	case ActAutoMerge:
		return []string{"pr", "merge", url, "--auto", flag}
	case ActAdmin:
		return []string{"pr", "merge", url, "--admin", flag}
	case ActDraft:
		return []string{"pr", "ready", url, "--undo"}
	case ActReady:
		return []string{"pr", "ready", url}
	case ActClose:
		return []string{"pr", "close", url}
	case ActReopen:
		return []string{"pr", "reopen", url}
	}
	return nil
}

// RepoMerges is which merge methods a repo allows, from its settings.
type RepoMerges struct {
	Merge  bool `json:"allow_merge_commit"`
	Squash bool `json:"allow_squash_merge"`
	Rebase bool `json:"allow_rebase_merge"`
}

// Others is the methods other than a merge commit the repo allows, in the
// order offered: squash, then rebase.
func (r RepoMerges) Others() []MergeMethod {
	var out []MergeMethod
	if r.Squash {
		out = append(out, MethodSquash)
	}
	if r.Rebase {
		out = append(out, MethodRebase)
	}
	return out
}

// repoMerges caches each repo's answer ("owner/repo") for the process: a
// repo's merge settings rarely change, and a wrong guess only costs a
// refusal (MergeCommitsRefused), which offers the choice then.
var (
	repoMergesMu sync.Mutex
	repoMerges   = map[string]RepoMerges{}
)

// repoMergesGet reads a repo's settings; through ghJSON, so the rate limit
// and ETags apply. Stubbed in tests.
var repoMergesGet = func(repo string) (RepoMerges, error) {
	var r struct {
		RepoMerges
		Merge *bool `json:"allow_merge_commit"`
	}
	if err := ghJSON(&r, "repos/"+repo); err != nil {
		return RepoMerges{}, err
	}
	if r.Merge == nil { // a token that can't see the settings: GitHub leaves them out
		return RepoMerges{}, errors.New("GitHub didn't say which merge methods " + repo + " allows")
	}
	r.RepoMerges.Merge = *r.Merge
	return r.RepoMerges, nil
}

// RepoOf is "owner/repo" from a PR address, "" for anything else.
func RepoOf(url string) string {
	if p := transcript.PRURL.FindStringSubmatch(url); p != nil {
		return p[1] + "/" + p[2]
	}
	return ""
}

// CachedRepoMerges is the PR's repo's merge methods if this process already
// knows them; it never asks GitHub, so it may run on the UI goroutine.
func CachedRepoMerges(url string) (RepoMerges, bool) {
	repoMergesMu.Lock()
	defer repoMergesMu.Unlock()
	r, ok := repoMerges[RepoOf(url)]
	return r, ok
}

// LookupRepoMerges asks GitHub which merge methods the PR's repo allows,
// once per repo per process; a failure isn't kept, so the next try asks
// again. It blocks: call it off the UI goroutine.
func LookupRepoMerges(url string) (RepoMerges, error) {
	repo := RepoOf(url)
	if repo == "" {
		return RepoMerges{}, fmt.Errorf("not a PR address: %s", url)
	}
	if r, ok := CachedRepoMerges(url); ok {
		return r, nil
	}
	r, err := repoMergesGet(repo)
	if err != nil {
		return RepoMerges{}, err
	}
	repoMergesMu.Lock()
	repoMerges[repo] = r
	repoMergesMu.Unlock()
	return r, nil
}

// MergeCommitsRefused says err is GitHub refusing a merge commit because the
// repo turned them off ("Merge commits are not allowed on this repository").
func MergeCommitsRefused(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "merge commits are not allowed")
}

// Done is how a reads once done: "merged", "auto-merge on", ...
func (a PRAction) Done() string {
	switch a {
	case ActMerge:
		return "merged"
	case ActAutoMerge:
		return "auto-merge turned on"
	case ActAdmin:
		return "merged as admin"
	case ActDraft:
		return "turned back to a draft"
	case ActReady:
		return "marked ready for review"
	case ActClose:
		return "closed"
	case ActReopen:
		return "reopened"
	}
	return string(a)
}

// PRActResult is what ActOnPR did: Err is gh's failure (the PR unchanged as
// far as ccs knows); Info is the PR as GitHub tells it straight after, ok
// false when that lookup failed; Told the owning sessions told of it and
// TellErr the notices that couldn't be sent. Landing is how far a merge got.
type PRActResult struct {
	Below   []StackMember // open lower PRs needing confirmation before submission
	Err     error
	Landing Landing
	Info    PRInfo
	InfoOK  bool
	Told    []string
	TellErr []string
}

// Landing is how far a merge gh accepted has got, by GitHub's word: gh also
// says yes when the PR only joined a merge queue.
type Landing int

const (
	Landed        Landing = iota // merged (or the action is no merge)
	LandingQueued                // in its base's merge queue, or joining it once its checks pass
	LandingUnseen                // GitHub still shows it open, or couldn't be asked
)

// landingOf is how far a merge gh accepted got, from GitHub's answer since
// (ok: it gave one).
func landingOf(p PRInfo, ok bool) Landing {
	switch {
	case ok && p.State == "MERGED":
		return Landed
	case ok && p.State == "OPEN" && (p.Queued || p.HasQueue):
		return LandingQueued
	}
	return LandingUnseen
}

// wentThrough asks GitHub whether a happened on the PR at url though gh failed
// with err: it can time out after GitHub did it. A refusal is asked about
// once, an unsure failure for up to mergeErrFor.
func wentThrough(a PRAction, url, head string, err error) bool {
	if MergeCommitsRefused(err) {
		return false
	}
	end := time.Now()
	if unsure(err) {
		end = end.Add(mergeErrFor)
	}
	for ; ; time.Sleep(mergeCheckEvery) {
		infos, lookErr := PRActLookup(url)
		if p, ok := infos[url]; ok && lookErr == nil {
			switch {
			case a.IsMerge() && p.MergeHead() == head && (p.State == "MERGED" || p.Queued),
				a == ActClose && p.State == "CLOSED",
				a == ActReopen && p.State == "OPEN",
				a == ActDraft && p.State == "OPEN" && p.Draft,
				a == ActReady && p.State == "OPEN" && !p.Draft:
				return true
			}
		}
		if !time.Now().Before(end) {
			return false
		}
	}
}

// MergeHead uses the same status record as the action. Older watcher
// records keep the commit only in Watched.
func (p PRInfo) MergeHead() string {
	if p.Head == "" && p.Watched != nil {
		return p.Watched.Head
	}
	return p.Head
}

// ActOnPR runs a on the PR at url with gh (a merge landing by method, "" a
// merge commit), asks GitHub for the PR's state
// again (not the watcher, whose record is now behind), and tells each live
// session that claims it (PRActionNotice). Nothing is told when it failed,
// by GitHub's word when gh's isn't enough (wentThrough).
// It blocks: call it off the UI goroutine.
func ActOnPR(a PRAction, url string, method MergeMethod, head string) PRActResult {
	return ActWithStack(a, url, method, head, nil)
}

// ActWithStack repeats the stack read and submits only the approved lower heads.
func ActWithStack(a PRAction, url string, method MergeMethod, head string, approved []StackMember) PRActResult {
	var r PRActResult
	if !transcript.PRURL.MatchString(url) {
		r.Err = fmt.Errorf("not a PR address: %s", url)
		return r
	}
	args := a.ArgsWith(url, method)
	if args == nil {
		r.Err = fmt.Errorf("unknown PR action %q", a)
		return r
	}
	if a.IsMerge() {
		if strings.TrimSpace(head) == "" {
			r.Err = fmt.Errorf("missing PR head, refresh before merging")
			return r
		}
		args = append(args, "--match-head-commit", head)
	}
	var below []StackMember
	var err error
	if a == ActMerge || a == ActAdmin {
		stack, err := readStack(url, head)
		below = stack.below
		if err != nil {
			return PRActResult{Err: err}
		}
		if approved != nil && !slices.Equal(approved, below) {
			return PRActResult{Err: fmt.Errorf("stack changed since confirmation, refresh before merging")}
		}
		if approved == nil && len(below) > 0 {
			return PRActResult{Below: below, Err: fmt.Errorf("confirm the open PRs below before merging")}
		}
	}
	var async MergeState
	if below != nil {
		async, err = asyncMerge(a, url, method, head)
	} else {
		_, err = PRActGH(args...)
	}
	if err != nil && !wentThrough(a, url, head, err) {
		if a == ActAutoMerge && strings.Contains(strings.ToLower(err.Error()), "part of a stack") {
			err = fmt.Errorf("GitHub refused auto-merge for this stacked PR")
		}
		for _, p := range below {
			notifyStackOwner(&r, p, a, method)
		}
		r.Err = err
		return r
	}
	for end := time.Now().Add(mergeCheckFor); ; time.Sleep(mergeCheckEvery) {
		if infos, err := PRActLookup(url); err == nil {
			r.Info, r.InfoOK = infos[url]
			if a.IsMerge() && r.InfoOK && r.Info.MergeHead() != head {
				// A later push may already be in the queue. Never tell
				// owners to clean up based on a different commit.
				r.Landing = LandingUnseen
				return r
			}
		}
		switch a {
		case ActMerge:
			r.Landing = landingOf(r.Info, r.InfoOK)
		case ActAdmin: // goes past the queue, so open is only not seen yet
			if r.Landing = LandingUnseen; r.InfoOK && r.Info.State == "MERGED" {
				r.Landing = Landed
			}
		case ActAutoMerge: // a PR that could merge at once joins the queue
			if r.InfoOK && r.Info.Queued {
				r.Landing = LandingQueued
			}
		}
		if async == MergePending && r.Landing != Landed && !r.Info.Queued {
			r.Landing = LandingUnseen
		}
		if async == MergeInQueue && r.Landing != Landed {
			r.Landing = LandingQueued
		}
		if async == MergePending || r.Landing != LandingUnseen || !time.Now().Before(end) {
			break
		}
	}
	r.Told, r.TellErr = tellOwners(a, url, method, r.Landing)
	for _, p := range below {
		notifyStackOwner(&r, p, a, method)
	}
	return r
}

// PRActGH runs one PR action's gh command, with a deadline; stubbed in tests.
var PRActGH = func(args ...string) ([]byte, error) { return ghCall(args...) }

// PRActLookup asks GitHub about url, never the watcher; stubbed in tests.
var PRActLookup = func(url string) (map[string]PRInfo, error) {
	gh, err := exec.LookPath("gh")
	if err != nil {
		return nil, err
	}
	return QueryPRs(gh, []string{url})
}

// prActSender is the from-name of the notice an owning session gets: not
// ccsSender, which says the user typed it.
const (
	prActSender  = "ccs pr action"
	PRActionNote = "[Automatic notice from ccs: the user acted on a PR this session claims, from ccs's PR popup. Not typed by the user and not from another Claude session: there is no one to reply to.]\n\n"
)

// PRActionText is what an owning session is told; method is how a merge
// landed ("" a merge commit), and landing how far it got: only one GitHub
// says has merged is called merged, since the session then cleans up.
func PRActionText(a PRAction, url string, method MergeMethod, landing Landing) string {
	switch landing {
	case LandingQueued:
		return fmt.Sprintf("The user queued %s to merge from ccs. It hasn't merged yet: GitHub merges it by itself once the merge queue's checks pass, or drops it from the queue if they fail. Keep its branch and worktree until it has merged.", url)
	case LandingUnseen:
		return fmt.Sprintf("The user asked GitHub to merge %s from ccs, but GitHub hasn't shown it merged yet. Check that it has before you clean up its branch or worktree.", url)
	}
	how := ""
	if a.IsMerge() && method != "" && method != MethodMerge {
		how = " (" + string(method) + ", since the repo allows no merge commits)"
	}
	s := fmt.Sprintf("The user %s %s from ccs%s.", map[PRAction]string{
		ActMerge:     "merged",
		ActAutoMerge: "turned on auto-merge (merge commit) for",
		ActAdmin:     "merged, as admin past checks and reviews,",
		ActDraft:     "turned back to a draft",
		ActReady:     "marked ready for review",
		ActClose:     "closed",
		ActReopen:    "reopened",
	}[a], url, how)
	switch a {
	case ActMerge, ActAdmin:
		s += " Clean up what was only for it (its worktree and local branch) and stop watching it."
	case ActClose:
		s += " Stop work on it unless the user says otherwise."
	}
	return s
}

// SendPRNotice tells one live session what was done to its PR; stubbed in
// tests. As SendNudge, over its socket (Codex: its queue; agy: its inbox),
// never typed.
var SendPRNotice = func(c PRClaim, text string) error {
	if c.Kind == transcript.KindCodex {
		return CodexNotice(c.Thread, c.Name, prActSender, sessions.CodexNudgeNote+text)
	}
	if c.Kind == transcript.KindAgy {
		return agyInbox(c, prActSender, PRActionNote+text)
	}
	f, err := sessions.ReadSessionFile(c.PID)
	if err != nil {
		return fmt.Errorf("session file: %w", err)
	}
	if f.SessionID != c.Session {
		return fmt.Errorf("pid %d is now another session", c.PID)
	}
	if f.Socket == "" {
		return errors.New("it has no message socket")
	}
	_, err = sessions.SendEnvelope(f.Socket, sessions.PeerToken(c.PID, f.Socket), prActSender, PRActionNote, text, false)
	return err
}

// tellOwners sends PRActionText to each live session claiming url, once per
// session; told names those reached, failed says who wasn't and why.
func tellOwners(a PRAction, url string, method MergeMethod, landing Landing) (told, failed []string) {
	claims := LoadClaims().Claims[url]
	if len(claims) == 0 {
		return nil, nil
	}
	live := LiveByPID()
	seen := map[string]bool{}
	text := PRActionText(a, url, method, landing)
	for _, c := range claims {
		if !claimLive(c, live) {
			continue
		}
		o := OwnerOf(c, live)
		if seen[o.Kind+" "+o.Session] {
			continue
		}
		seen[o.Kind+" "+o.Session] = true
		name := o.Name
		if name == "" {
			name = o.Session
		}
		if err := SendPRNotice(c, text); err != nil {
			failed = append(failed, name+": "+firstLine(err.Error()))
			continue
		}
		told = append(told, name)
	}
	return told, failed
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}
