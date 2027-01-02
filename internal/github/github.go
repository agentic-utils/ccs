// Package github is ccs's view of the user's pull requests: looking them up
// and grouping their status (ready, needs you, waiting), the PRs each
// session touched, ccs watch and its events, the PR owner registry (ccs
// claim, ccs prs) and the nudges ccs watch sends to the sessions that own
// a PR.
package github

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash/fnv"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// WatchedPR is what the watcher last saw of one PR.
type WatchedPR struct {
	HumanApproval string            `json:"human_approval,omitempty"` // display only, independent of reviewDecision
	URL           string            `json:"url"`
	Repo          string            `json:"repo"` // owner/name
	Number        int               `json:"number"`
	Title         string            `json:"title"`
	State         string            `json:"state"` // open, merged, closed
	Head          string            `json:"head,omitempty"`
	Draft         bool              `json:"draft,omitempty"`
	Checks        string            `json:"checks,omitempty"` // success, pending, failing, none
	JobURLs       map[string]string `json:"job_urls,omitempty"`
	Failing       []string          `json:"failing,omitempty"`
	// ListedDraft is what the open search said of Draft when the pull was
	// last read. Draft itself is the pull's answer: the search can go on
	// listing a PR converted to draft (or back) as it was, with the same
	// updatedAt, so a pass that skips the PR keeps Draft, and the search
	// changing its mind since the read (prSettled) is a reason to read it.
	ListedDraft bool `json:"listed_draft,omitempty"`
	// Base is the branch it merges into. RequiredChecks is the checks'
	// verdict over those Base requires (requiredChecks), "" when they
	// couldn't be read, and Optional the failing checks it doesn't require.
	Base           string   `json:"base,omitempty"`
	RequiredChecks string   `json:"required_checks,omitempty"`
	Optional       []string `json:"optional_failing,omitempty"`
	Review         string   `json:"review,omitempty"` // approved, changes_requested, required, not_required (ReviewNotRequired)
	// ReviewBy is whose reviews decide Review: those asking for changes, else
	// those approving, sorted.
	ReviewBy []string `json:"review_by,omitempty"`
	// StaleBy: the reviewers whose approval is on an older commit than Head,
	// sorted, when no approval is on Head and nobody asks for changes. Such
	// an approval doesn't count (Review stays required): a repo that doesn't
	// dismiss stale reviews still shows it, but it approved other code.
	StaleBy []string `json:"stale_by,omitempty"`
	// ReviewDecision is GitHub's reviewDecision (APPROVED, CHANGES_REQUESTED,
	// REVIEW_REQUIRED, or "" when its base requires no review), read with the
	// review threads; restrictReview lets it overrule Review.
	ReviewDecision string `json:"review_decision,omitempty"`
	Conflicts      bool   `json:"conflicts,omitempty"`
	Threads        *int   `json:"threads,omitempty"` // unresolved review threads; nil until counted (only GraphQL knows)
	// Unanswered: the unresolved threads whose last comment isn't the
	// operator's (threadSelves), thread id to that comment's id.
	Unanswered map[string]int64 `json:"unanswered,omitempty"`
	AskedHead  string           `json:"asked_head,omitempty"` // the head needs_review was emitted for
	Awaiting   bool             `json:"awaiting,omitempty"`   // needs_review emitted and no review_not_needed since
	Ended      string           `json:"ended,omitempty"`      // when it merged or closed (RFC3339), to prune it later
	UpdatedAt  string           `json:"updated_at,omitempty"` // GitHub's updatedAt from the search

	DetailsFailed bool `json:"details_failed,omitempty"` // search found it but the details request failed
	ReviewFailed  bool `json:"review_failed,omitempty"`

	FullAt time.Time `json:"full_at,omitzero"` // when its details were last read
	// ReadAt is when the watcher last learned anything of it from GitHub: a
	// full or partial read, or its end. The list compares it with its own
	// lookups', so the newer answer wins (WatchedPR.readAt).
	ReadAt    time.Time `json:"read_at,omitzero"`
	CreatedAt string    `json:"created_at,omitempty"` // GitHub's createdAt from the search
	MergedAt  string    `json:"merged_at,omitempty"`  // when GitHub says it merged
	// OpenedBy is the local session whose gh pr create opened it. Origin says
	// what is known: OriginLocal, OriginNotLocal (first seen with no local
	// session's gh pr create behind it), "" for one from before ccs looked.
	OpenedBy *PRActor `json:"opened_by,omitempty"`
	Origin   string   `json:"origin,omitempty"`
	// MergedBy and Merge are how it merged (MergeLocal, MergeAuto,
	// MergeNotLocal), "" when ccs wasn't watching then.
	MergedBy *PRActor `json:"merged_by,omitempty"`
	Merge    string   `json:"merge,omitempty"`
	// BlockedBy is the PRs it must not merge before that haven't merged
	// (ccs depends), and AutoMerge whether GitHub will merge it by itself.
	BlockedBy []string `json:"blocked_by,omitempty"`
	AutoMerge bool     `json:"auto_merge,omitempty"`
	// AutoMergeMethod is how GitHub will merge it by itself (merge, squash,
	// rebase), and HeadRef the branch it merges from, both from the pull's
	// own read.
	AutoMergeMethod string `json:"auto_merge_method,omitempty"`
	HeadRef         string `json:"head_ref,omitempty"`
	// CloudSession is the claude.ai/code session its body links (session_…),
	// from the pull's own read: what a cloud session puts on the PRs it
	// opens. "" when it links none.
	CloudSession string `json:"cloud_session,omitempty"`
	// ClosedAfter is those of BlockedBy that closed without merging: ccs
	// watch drops such a wait, so this lasts only while it couldn't.
	ClosedAfter []string `json:"closed_after,omitempty"`

	// HasStatuses: its head had commit statuses (not check runs) at the last
	// read. Event Streams say nothing of commit statuses, so such a PR is
	// polled as without --streams.
	HasStatuses bool `json:"has_statuses,omitempty"`

	// MergeState is GitHub's mergeStateStatus, read with the review threads,
	// so "" until those count. HasQueue: its base has a merge queue. Queued:
	// it's in it; QueueStuck: and the queue can't merge it. Dequeued is why
	// the queue dropped it, with nothing pushed since (queue.go).
	MergeState string `json:"merge_state,omitempty"`
	HasQueue   bool   `json:"has_queue,omitempty"`
	Queued     bool   `json:"queued,omitempty"`
	QueueStuck bool   `json:"queue_stuck,omitempty"`
	Dequeued   string `json:"dequeued,omitempty"`

	conflictsUnknown bool // GitHub hadn't worked out mergeability yet: keep the last answer
	threadsUnknown   bool // not counted this pass (checks not green, or the query failed): keep the last count
	queueUnknown     bool // the merge state and queue weren't read this pass: keepQueue
	// pullState and pullUpdatedAt are the pull's own state (open, closed)
	// and updated_at as PRDetails read them, for dropEnded, which reads them
	// and clears them. Meaningless elsewhere.
	pullState, pullUpdatedAt string
}

// dropEnded is a pass's open PRs and their details without those the read
// found closed or merged: the ending loop asks prEnd about them (a second
// read, on purpose, so merged and closed are decided in one place). A full
// pass needs it too: GitHub's search can list a PR as open for minutes after
// it merged, and the pull read in the same pass already says so. In a quick
// pass (takeUpdated), which has no search, a PR it read takes the pull's
// updatedAt, so the next search doesn't read it again; a full pass keeps the
// search's.
func dropEnded(open []WatchedPR, details []*WatchedPR, takeUpdated bool) ([]WatchedPR, []*WatchedPR) {
	var keptOpen []WatchedPR
	var kept []*WatchedPR
	for i, p := range open {
		d := details[i]
		if d != nil && d.pullState != "" && d.pullState != "open" {
			continue
		}
		if d != nil && takeUpdated && d.pullUpdatedAt != "" {
			d.UpdatedAt = d.pullUpdatedAt
		}
		if d != nil {
			d.pullState, d.pullUpdatedAt = "", ""
		}
		keptOpen, kept = append(keptOpen, p), append(kept, d)
	}
	return keptOpen, kept
}

// searchView is p as the search gives it: what a quick pass starts from.
// searchPRs fills the same fields.
func searchView(p *WatchedPR) WatchedPR {
	return WatchedPR{URL: p.URL, Repo: p.Repo, Number: p.Number, Title: p.Title, Draft: p.Draft, UpdatedAt: p.UpdatedAt, CreatedAt: p.CreatedAt, MergedAt: p.MergedAt, State: "open"}
}

// openBlocked is what it waits for that is still open (or not known): a
// wait on a closed PR never warns of auto-merge.
func (p *WatchedPR) openBlocked() []string { return openBlockers(p.BlockedBy, p.ClosedAfter) }

// threadsClear: its review threads were counted and none is unresolved.
func (p *WatchedPR) threadsClear() bool { return p.Threads != nil && *p.Threads == 0 }

// threadsAnswered: its review threads were counted and every unresolved one
// has your reply last, so resolving them is the reviewer's call.
func (p *WatchedPR) threadsAnswered() bool { return p.Threads != nil && len(p.Unanswered) == 0 }

// ready: approved, or its base requires no review and GitHub would merge it;
// checks green, no unresolved thread, not a draft, waiting for no other PR
// to merge first, and neither in a merge queue nor dropped from one.
func (p *WatchedPR) ready() bool {
	group, _ := p.status()
	return p.State == "open" && p.Checks == "success" && p.threadsClear() && group == PRReady
}

// NeedsReview: green, or only optional checks failing (reviewChecks), no
// unanswered thread (one you've replied to waits on the reviewer) and not a
// draft, waiting for an approval. The one test of whether to ask anyone for
// a review (review batching uses it too).
func (p *WatchedPR) NeedsReview() bool {
	return p.State == "open" && !p.Draft && p.reviewChecks() && p.threadsAnswered() && p.Review == "required"
}

// PRWatchState is the watcher's record, kept between passes and restarts.
// Updated says how fresh it is, for readers such as ccs prs.
type PRWatchState struct {
	Subscriptions map[string]subscriptionSnapshot `json:"subscriptions,omitempty"`
	Author        string                          `json:"author"`
	Owner         string                          `json:"owner"`
	Started       time.Time                       `json:"started"` // the first pass: merges before it are never news
	Updated       time.Time                       `json:"updated"` // the last complete pass, when it started
	// Finished is when the last complete pass ended (zero from an older
	// ccs): a gap (gapped) is counted from it, so a slow pass is never
	// itself a gap.
	Finished time.Time             `json:"finished,omitempty"`
	PRs      map[string]*WatchedPR `json:"prs"`
	Version  int                   `json:"version,omitempty"` // 2: Awaiting is kept
	// SelfLogins is threadSelves as the watcher ran with it (--author and
	// --self-logins), so the list judges a thread answered by the same test.
	SelfLogins []string `json:"self_logins,omitempty"`
}

// ReviewMoved answers ccs watch --review and its flags, and ccs review,
// which are gone: ccs reports, something else posts.
const ReviewMoved = "review requests moved out of ccs: the two-slack plugin's review-requests consumer posts them, reading ccs watch's needs_review and review_not_needed events (or GitHub directly)"

// ReviewRecheck is a PR as GitHub has it now (prDetails), asked just before
// needs_review is emitted. Stubbed in tests.
var ReviewRecheck = func(p WatchedPR) (*WatchedPR, error) { return PRDetails(p) }

// PRWatchVersion is the state format: 2 added Awaiting.
const PRWatchVersion = 2

// PREvent is one line of prEventsPath.
type PREvent struct {
	At     string   `json:"at"`
	Event  string   `json:"event"`
	PR     string   `json:"pr,omitempty"`
	Repo   string   `json:"repo,omitempty"`
	Number int      `json:"number,omitempty"`
	Title  string   `json:"title,omitempty"`
	Head   string   `json:"head,omitempty"`
	Checks []string `json:"checks,omitempty"` // failing checks, on checks_failing
	// OptionalFailing, on needs_review: the failing checks its base doesn't
	// require, when those are the only ones failing (reviewChecks).
	OptionalFailing []string `json:"optional_failing,omitempty"`
	Review          string   `json:"review,omitempty"`
	// Unresolved review threads, on threads_unresolved.
	Unresolved int `json:"unresolved,omitempty"`
	// Unanswered review threads, on threads_unanswered: how many and their ids.
	Count   int      `json:"count,omitempty"`
	Threads []string `json:"threads,omitempty"`
	// Why a PR stopped awaiting review, on review_not_needed.
	Reason string `json:"reason,omitempty"`
	// On new: the local session whose gh pr create opened it, and origin
	// (local, or not_local when none did). On merged: how it merged (merge:
	// local, auto_merge or not_local) and the session that ran gh pr merge,
	// its inferred set when a script or a loop ccs couldn't read ran it.
	OpenedBy *PRActor `json:"opened_by,omitempty"`
	Origin   string   `json:"origin,omitempty"`
	MergedBy *PRActor `json:"merged_by,omitempty"`
	Merge    string   `json:"merge,omitempty"`
	// On claimed: the session that now owns the PR (its name and id), and
	// auto when ccs watch claimed it for the session that opened it.
	Session string `json:"session,omitempty"`
	// On blocked, blocked_automerge and merged_early: the PRs it was to
	// merge after that hadn't merged (blocked and blocked_automerge: those
	// still open). On dependency_dropped: the waits ccs watch forgot (Reason
	// says why); on waits_on_closed: the closed PRs it still waits for,
	// since they couldn't be forgotten.
	After []string `json:"after,omitempty"`
	// On approved and changes_requested: the reviewers whose reviews say so.
	By []string `json:"by,omitempty"`
	// On needs_review: the reviewers whose approval is on an older commit
	// (WatchedPR.StaleBy), so it asks them again.
	StaleBy   []string `json:"stale_by,omitempty"`
	SessionID string   `json:"session_id,omitempty"`
	Auto      bool     `json:"auto,omitempty"`
	// On claimed: the running session the claim was taken from (ccs claim
	// --take, or by its orchestrator), which was told.
	TakenFrom string `json:"taken_from,omitempty"`
	// CaughtUp: rebuilt after a gap in the watch (catchup.go), at the time it
	// happened, rather than seen as it changed.
	CaughtUp bool `json:"caught_up,omitempty"`
}

// Where a PR came from, as WatchedPR.Origin and the new event say it.
const (
	OriginLocal    = "local"     // a local Claude Code session's gh pr create opened it
	OriginNotLocal = "not_local" // none did: a cloud routine, the browser, the API, a Codex session
	// OriginCloud: a cloud session ccs launched (ccs launch --cloud) opened
	// it, as its body's claude.ai/code address says; OpenedBy is that
	// session, by its name and id (session_…).
	OriginCloud = "cloud"
)

// notNeededReason is why p, which was awaiting review at head asked, no
// longer is: "" while it still is.
func notNeededReason(p *WatchedPR, asked string) string {
	switch {
	case p.State == "merged" || p.State == "closed":
		return p.State
	case p.Head != asked:
		return "new_head"
	case p.Review == "approved":
		return "approved"
	case p.Review == "changes_requested":
		return "changes_requested"
	case p.Review == ReviewNotRequired:
		return ReviewNotRequired
	case p.Draft:
		return "draft"
	case !p.reviewChecks():
		return "checks"
	case !p.threadsAnswered():
		return "threads"
	}
	return ""
}

// stillNeedsReview asks GitHub about p again just before needs_review is
// emitted (prDetails, reviewRecheck), so stale pass
// data never says a PR is waiting when it isn't. An error means not now.
func stillNeedsReview(p *WatchedPR) bool {
	f, err := ReviewRecheck(*p)
	if err != nil {
		logUnlessOut(err, "pr watch: couldn't recheck %s before needs_review: %v", p.URL, err)
		return false
	}
	return f.Review != "approved" && f.Review != "changes_requested" && f.Review != ReviewNotRequired && f.Head == p.Head && !f.Draft && f.reviewChecks()
}

func PRWatchStatePath() string {
	return filepath.Join(filepath.Dir(state.SettingsPath), "pr-watch.json")
}

func prWatchLockPath() string {
	return filepath.Join(filepath.Dir(state.SettingsPath), "pr-watch.lock")
}

// PREventsPath is where events go, beside the update and activity logs.
func PREventsPath() string {
	return sessions.PREventsPath()
}

// RunGH runs gh; tests stub it. It honours ghContext: once ccs watch is
// told to stop, gh isn't started and a running gh is killed.
var RunGH = defaultRunGH

func defaultRunGH(args ...string) ([]byte, error) {
	ctx := ghContext()
	out, err := proc.RunBoundedCtx(ctx, 30*time.Second, nil, "gh", args...)
	if ctx.Err() != nil && err != nil {
		return out, fmt.Errorf("%w: %w", ErrStopped, err)
	}
	return out, withStderr(err)
}

// withStderr adds what a command that failed said on stderr to its error.
func withStderr(err error) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) && len(exit.Stderr) > 0 {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exit.Stderr)))
	}
	return err
}

// prWatchParallel is how many PRs one pass asks about at once.
const prWatchParallel = 4

// mergedKeep is how long a merged or closed PR stays in the state, and
// MergedWindow how far back the merged search looks: the window is always
// inside what's kept, so an old merge is never news again.
const (
	mergedKeep   = 7 * 24 * time.Hour
	MergedWindow = 3 * 24 * time.Hour
)

// LoadPRWatchState is the watcher's last record; ok is false when there's
// none (it hasn't run, or the file is unreadable).
func LoadPRWatchState() (s PRWatchState, ok bool) {
	if state.ReadRecord(PRWatchStatePath(), &s) != nil || s.PRs == nil {
		return PRWatchState{}, false
	}
	return s, true
}

func SavePRWatchState(s PRWatchState) error {
	return state.SaveRecord(PRWatchStatePath(), s)
}

// LockPRWatch takes the single-instance lock, held until the process exits.
func LockPRWatch() (*os.File, error) {
	path := prWatchLockPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, err
		}
		b, _ := os.ReadFile(path)
		f.Close()
		return nil, fmt.Errorf("%w (pid %s)", errWatchBusy, strings.TrimSpace(string(b)))
	}
	f.Truncate(0)
	f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	return f, nil
}

// ccs watch: a foreground loop that watches one author's open PRs in one
// GitHub owner and appends an event line for each change (PrEventsPath), for
// a coordinating session to follow with tail -F. REST only: GitHub's GraphQL
// search hits RESOURCE_LIMITS_EXCEEDED across many PRs.

// runWatch is `ccs watch` (RunWatch); checkOnly stops once the flags are
// parsed, for `ccs watch install` (CheckWatchFlags).
func runWatch(args []string, checkOnly bool) int {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	interval := fs.Duration("interval", 3*time.Minute, "time between full passes, and between checks of the running sessions (on their own clock, so a slow pass never holds them up)")
	author := fs.String("author", "", "PR author (default: the user gh is logged in as)")
	owner := new(string)
	fs.Var(ownersFlag{owner}, "owner", "GitHub owner (org or user) whose repos to watch; repeat it or separate with commas for several (--owner a,b --owner c); default: every owner")
	once := fs.Bool("once", false, "make one pass and exit")
	noNudge := fs.Bool("no-nudge", false, "don't tell the sessions that claimed PRs (ccs claim) about failing checks, conflicts or new unanswered review threads, nor stalled sessions about their open unblocked todos")
	selfLogins := fs.String("self-logins", "", "comma-separated GitHub logins whose replies also answer a review thread (bots or co-authors acting for you), besides --author")
	noAutoClaim := fs.Bool("no-auto-claim", false, "don't claim a PR for the running Claude Code session whose gh pr create opened it")
	noSessionEvents := fs.Bool("no-session-events", false, "don't emit session_stalled, session_done, session_active, session_started and session_ended as live sessions stall (idle with nothing pending), finish, work again, start and end")
	noTreeWidth := fs.Bool("no-tree-width", false, "don't write the snapshots, about every ten minutes, of how many running sessions each running parent has (to "+filepath.Base(state.TreeWidthLogPath)+" beside the activity log, read by ccs tree-stats); --no-session-events stops them too")
	stallAfter := fs.Duration("stall-after", 15*time.Minute, "how long a live session must be idle, with nothing pending, before session_stalled")
	reapAfter := fs.Duration("reap-after", 10*time.Minute, "how long a session under a parent must sit idle (or done) with nothing open (no open todos, PRs, Slack threads, tasks, subagents, wake-ups or running children or teammates; never an orchestrator) before ccs closes it as close_session does: a turn to hand over, then stopped (session_reaped, or session_reap_failed when it stays running)")
	noReap := fs.Bool("no-reap", false, "never close idle sessions (no session_reaped or session_reap_failed)")
	streams := fs.Bool("streams", state.WatchStreams(), "also follow the open PRs through GitHub Event Streams (public preview, not on every account): an event reads that PR at once, and a streamed PR with no commit statuses is read in full only every "+StreamFullEvery.String()+" or so; polling carries on for the rest and when streams fail or aren't enabled for the account. Subscriptions are deleted on exit. Default off; \""+state.WatchStreamsKey+"\": true in settings.json makes it on, --streams=false turns it off for one run")
	scorecardAt := fs.String("scorecard-at", DefaultScorecardAt, "local time (HH:MM) from which each running orchestrator is sent its daily scorecard (orchestrator_report), once a day on the first session check at or after it")
	noScorecard := fs.Bool("no-scorecard", false, "don't send orchestrators their daily scorecard")
	streamsMax := fs.Int("streams-max", DefaultStreamsMax, "most PRs to stream at once (GitHub allows 100 subscriptions per token, shared with anything else using gh's token); the PRs most likely to change go first, the rest are polled")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage: ccs watch [flags]\n\nWatch an author's open PRs and append one JSON line per change to\n%s (and stdout).\nEvents: watch_started, watch_restart_required, new, ready, needs_review, review_not_needed, checks_failing, checks_passed,\nconflicts, approved, changes_requested, threads_unresolved, threads_resolved, threads_unanswered, draft, ready_for_review (converted to draft or back), blocked, unblocked, blocked_automerge, merged_early, dependency_dropped, waits_on_closed (ccs depends), merged, closed, claimed; unless --no-session-events, session_stalled and session_done (a live session idle past --stall-after with nothing pending, or saying it is finished, as ccs sessions --triage buckets it), session_active (it left either), session_started and session_ended; unless --no-reap too, session_reaped (a session under a parent idle past --reap-after with nothing open, closed with a turn to hand over first; never agy, an orchestrator or a pinned session) and session_reap_failed (that close left it running); unless --no-nudge, nudged, nudge_unconfirmed and nudge_failed (the live sessions that claimed a PR are told of its failing\nchecks, conflicts and new unanswered review threads), and with session events, session_nudged, session_nudge_unconfirmed and session_nudge_failed (a stalled\nsession with open todos nothing blocks is told to work on one, mark it blocked, or tick or drop it; at most hourly, backing off to 8h while its turns end in an API error); unless --no-scorecard,\nscorecard_sent and scorecard_failed (each running Claude Code orchestrator is sent its orchestrator_report scorecard once a day,\non the first session check at or after --scorecard-at). new says which local session opened the PR\n(opened_by, origin) and merged which one merged it or turned on auto-merge (merged_by, merge),\nread from the sessions' transcripts. Only one ccs watch runs at a time.\n\n", PREventsPath())
		fs.PrintDefaults()
	}
	for _, a := range args {
		name, _, _ := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if strings.HasPrefix(a, "-") && slices.Contains([]string{"review", "dry-run", "review-channel", "review-mention", "review-hook"}, name) {
			fmt.Fprintf(os.Stderr, "ccs watch: --%s is gone: %s\n", name, ReviewMoved)
			return 2
		}
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			if checkOnly {
				return watchHelped
			}
			return 0
		}
		return 2
	}
	at, err := ParseScorecardAt(*scorecardAt)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ccs watch:", err)
		return 2
	}
	if checkOnly {
		return 0
	}
	if err := defaultAuthor(author); err != nil {
		fmt.Fprintln(os.Stderr, "ccs watch:", err)
		return 1
	}
	SetThreadSelves(*author, *selfLogins)
	AutoClaim = !*noAutoClaim
	lock, err := LockPRWatch()
	if err != nil {
		return watchLockRefused(err)
	}
	defer lock.Close() // last: released once everything below has finished
	// SIGTERM, SIGINT or SIGHUP cancels stopped, which every wait, back-off
	// and gh call honours (ghContext), so ccs watch is out within about
	// stopGrace. Caught once: a second signal stops it at once.
	stopped, cancel := watchStopContext()
	defer cancel()
	go func() { <-stopped.Done(); cancel() }()
	defer setGHContext(stopped)()
	if !*once {
		defer recordWatchRun(stopped)() // so a gap in the watch can be told from a quiet spell
	}
	// exitBy is when the waits at exit give up, counted from the first to
	// ask, so together they take stopGrace, not each of them.
	exitBy := sync.OnceValue(func() time.Time { return time.Now().Add(stopGrace) })
	var st *Streamer
	if *streams && !*once {
		st = NewStreamer(max(*streamsMax, 0))
		// Every subscription deleted, whatever the exit; told to stop, in
		// stopGrace at most, the rest recorded for the next run.
		defer func() {
			wait := streamCloseWait
			if stopped.Err() != nil {
				wait = max(time.Until(exitBy()), stopGrace/4)
			}
			// gh calls stopped with the watch: the deletes get their own
			// time, and are killed at its end.
			ctx, end := context.WithTimeout(context.Background(), wait)
			defer end()
			defer setGHContext(ctx)()
			st.CloseWithin(wait)
		}()
	}
	takeCallCounts()
	tickContext, stopTicks := context.WithCancel(stopped)
	defer stopTicks()
	var tick func() ReapProbe // one session tick: triage, events and reaping
	if f := SessionTick; f != nil && (!*noSessionEvents || !*noScorecard) {
		tick = func() ReapProbe {
			var probe ReapProbe
			o := SessionTickOpts{StallAfter: *stallAfter, ReapAfter: *reapAfter, Now: time.Now(), NudgeTodos: !*noNudge, TreeWidth: !*noTreeWidth,
				NoEvents: *noSessionEvents, Scorecard: !*noScorecard, ScorecardAt: at, Stopped: tickContext}
			if *noReap || *reapAfter <= 0 {
				o.ReapAfter = 0
			} else if !*once && !o.NoEvents {
				o.ArmReap = func(p ReapProbe) { probe = p }
			}
			if err := f(o); err != nil {
				fmt.Fprintln(os.Stderr, "ccs watch:", err)
				state.LogActivity("session events: %v", err)
				return nil
			}
			return probe
		}
	}
	endTicks := func() {} // no more session ticks, once the one running ends
	if tick != nil && !*once {
		// Sessions are triaged on their own clock, never after a PR pass:
		// a pass stalled on GitHub (timeouts, a Mac sleeping through one)
		// would otherwise leave sessions unwatched for hours, to be judged
		// on their first sight by idleness nobody saw.
		done := make(chan struct{})
		go func() { defer close(done); sessionTicks(tickContext, *interval, tick) }()
		endTicks = func() { stopTicks(); <-done }
		defer func() {
			stopTicks()
			if stopped.Err() == nil {
				<-done
			} else if !waitBy(done, exitBy()) {
				// Its files are written whole (temp file and rename), so
				// leaving it mid-tick loses that tick, never a file.
				state.LogActivity("pr watch: stopping with a session tick still running")
			}
		}()
	}
	restartDue := watchUpgrade()
	pace := newStreamPace()
	gapAfter := CatchUpAfter(*interval)
	for {
		start := time.Now()
		if !*once && restartDue(start) {
			// Between passes, so the last one's state and events are saved.
			// The sessions being closed get their full turn first.
			untilStopped(stopped, func() {
				endTicks()
				if SessionTickDrain != nil {
					SessionTickDrain()
				}
			})
			if stopped.Err() != nil {
				state.LogActivity("pr watch: stopped by a signal")
				return 0
			}
			return watchUpgradeExit
		}
		pace.fullAt = start.Round(0)
		err := watchPass(*author, *owner, start, passOpts{streams: st, gapAfter: gapAfter})
		if errors.Is(err, ErrUnreachable) && !*once && stopped.Err() == nil {
			// No line for this pass: the outage has its own. The next pass
			// starts as soon as GitHub answers, not an interval later.
			noteMissed(nil, 1)
			fmt.Fprintln(os.Stderr, "ccs watch:", err)
			if waitReachable(stopped) {
				continue
			}
		}
		if err != nil {
			if stopped.Err() == nil || !errors.Is(err, ErrStopped) {
				fmt.Fprintln(os.Stderr, "ccs watch:", err)
				state.LogActivity("pr watch: %v", err)
			}
		} else if stopped.Err() == nil {
			afterPass(!*noNudge)
			if s, ok := LoadPRWatchState(); ok && st != nil && stopped.Err() == nil {
				st.Sync(stopped, s, time.Now())
			}
		}
		pace.fullAt = time.Now().Round(0) // a gap is counted from the end of the last full pass
		logPassSpend("full", st, start)
		if stopped.Err() != nil {
			state.LogActivity("pr watch: stopped by a signal")
			return 0
		}
		if *once {
			if tick != nil {
				untilStopped(stopped, func() { tick() }) // --once: the sessions after the pass, as one pass of each
			}
			if SessionTickDrain != nil {
				untilStopped(stopped, SessionTickDrain) // closes the tick started finish before the process goes
			}
			return 0
		}
		if st == nil {
			if !sleepCtx(stopped, *interval) {
				state.LogActivity("pr watch: stopped by a signal")
				return 0
			}
			continue
		}
		if !waitStreams(stopped, st, *interval, pace, func(prs []string, parts map[string]readParts, first time.Time) {
			at := time.Now()
			if err := watchPass(*author, *owner, at, passOpts{streams: st, quick: prs, parts: parts, gapAfter: pace.catchUpGap(at, gapAfter)}); err != nil {
				if errors.Is(err, ErrUnreachable) {
					noteMissed(prs, 1)
					for _, pr := range prs { // read once GitHub is back
						st.markDirty(pr, first, cmp.Or(parts[pr], partAll))
					}
					return
				}
				if stopped.Err() == nil || !errors.Is(err, ErrStopped) {
					fmt.Fprintln(os.Stderr, "ccs watch:", err)
					state.LogActivity("pr watch: quick pass: %v", err)
				}
				return
			}
			if stopped.Err() != nil {
				return
			}
			afterPass(!*noNudge)
			state.LogActivity("pr watch: quick pass of %d PRs done %.1fs after the first event", len(prs), time.Since(first).Seconds())
			logPassSpend("quick", st, at)
		}) {
			state.LogActivity("pr watch: stopped by a signal")
			return 0
		}
	}
}

// untilStopped runs f, returning when it does or, once stopped ends, after
// stopGrace at most: f is then left to the process's exit.
func untilStopped(stopped context.Context, f func()) {
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-stopped.Done():
		if !waitBy(done, time.Now().Add(stopGrace)) {
			state.LogActivity("pr watch: stopping before a session tick finished")
		}
	}
}

// sessionTicks runs tick at once and then every interval, apart from the
// PR passes, until ctx ends. A tick that runs long delays the next; ticks
// never overlap.
func sessionTicks(ctx context.Context, interval time.Duration, tick func() ReapProbe) {
	if interval <= 0 {
		interval = 3 * time.Minute
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	sessionLoop(ctx, t.C, func() <-chan time.Time { return time.After(5 * time.Second) }, tick)
}

// ReapProbe checks only the parents a session tick is waiting for. Return
// false to disarm until the next regular tick. It runs on the same goroutine
// as tick so a new scan cannot race the session cache or upgrade drain.
type ReapProbe func(context.Context) bool

func sessionLoop(ctx context.Context, regular <-chan time.Time, after func() <-chan time.Time, tick func() ReapProbe) {
full:
	for ctx.Err() == nil {
		probe := tick()
		for ctx.Err() == nil {
			var wake <-chan time.Time
			if probe != nil {
				wake = after()
			}
			select {
			case <-ctx.Done():
				return
			case <-regular:
				continue full
			case <-wake:
				// Coalesce a simultaneous wake with the ordinary pass.
				select {
				case <-regular:
					continue full
				default:
				}
				if ctx.Err() != nil {
					return
				}
				if !probe(ctx) {
					probe = nil
				}
			}
		}
	}
}

// streamQuickGap is the least time from the end of one stream-triggered
// pass to the start of the next. StreamDebounce gathers one burst, but a
// push's check suites finish over tens of seconds and every event is read
// again streamFollowUp (30s) later, so with tens of PRs streaming, events
// never stop for long: without a gap each one started a pass of its own,
// every few seconds. 20s folds most of a push's suites into one or two
// passes, stays under streamFollowUp so the follow-up read still gets a
// pass of its own after GitHub's API has caught up, and caps stream passes
// at three a minute however many PRs stream, while a PR that changed is
// still read within about 20s, against the 3-minute poll.
const streamQuickGap = 20 * time.Second

// streamPace says when Event Streams may start a pass: StreamDebounce after
// the first event of a burst, no sooner than gap after the last stream pass
// ended, and never while GitHub's core allowance (which a quick pass reads
// PRs with) is backed off. The full passes keep their own clock.
type streamPace struct {
	debounce, gap time.Duration
	lastQuick     time.Time // when the last stream pass ended
	// fullAt is when the last full pass (or stream pass made a catch-up
	// pass) started, by the wall clock, which goes on through a sleep.
	fullAt time.Time
	// limited is core's backoff (limitedUntil); stubbed in tests.
	limited func(now time.Time) (time.Time, bool)
	// recheck: while core is backed off, the backoff is read again this
	// often (streamLimitRecheck), since another ccs may clear it early.
	recheck time.Duration
}

func newStreamPace() *streamPace {
	return &streamPace{debounce: StreamDebounce, gap: streamQuickGap, recheck: streamLimitRecheck, limited: func(now time.Time) (time.Time, bool) {
		return limitedUntil("core", now)
	}}
}

// streamLimitRecheck is streamPace.recheck.
const streamLimitRecheck = time.Minute

// wait is how long from now until a stream pass may start (0: now), and
// why when it is held for core's backoff.
func (p *streamPace) wait(now time.Time) (time.Duration, string) {
	if until, ok := p.limited(now); ok {
		return min(until.Sub(now), p.recheck), "GitHub core rate limit until " + until.UTC().Format("15:04:05 UTC")
	}
	if !p.lastQuick.IsZero() {
		if d := p.lastQuick.Add(p.gap).Sub(now); d > 0 {
			return d, ""
		}
	}
	return 0, ""
}

// catchUpGap is the gapAfter a stream pass at now runs with. A stream pass
// after a gap becomes a full catch-up pass (watchPass), which is how a
// watcher waking from a sleep catches up at the first event. That is only
// so when no full pass has started or ended for gapAfter by the wall clock
// (RunWatch sets fullAt at both, so a slow full pass isn't a gap): full
// passes that start on time but fail (a search backed off) leave the state
// looking gapped, and every event would otherwise make a full pass.
func (p *streamPace) catchUpGap(now time.Time, gapAfter time.Duration) time.Duration {
	wall := now.Round(0)
	if gapAfter <= 0 || (!p.fullAt.IsZero() && wall.Sub(p.fullAt) <= gapAfter) {
		return 0
	}
	p.fullAt = wall
	return gapAfter
}

// waitStreams waits interval for the next full pass, running quick for the
// PRs Event Streams make dirty meanwhile, as pace allows: events that come
// while a pass is held stay dirty and are read together by the next one.
// It returns false when ccs watch is told to stop.
func waitStreams(stopped context.Context, st *Streamer, interval time.Duration, pace *streamPace, quick func(prs []string, parts map[string]readParts, first time.Time)) bool {
	next := time.NewTimer(interval)
	defer next.Stop()
	var hold *time.Timer // armed while dirty PRs wait for their pass
	var holdC <-chan time.Time
	arm := func(d time.Duration) {
		if hold != nil {
			hold.Stop()
		}
		hold = time.NewTimer(d)
		holdC = hold.C
	}
	defer func() {
		if hold != nil {
			hold.Stop()
		}
	}()
	if st.hasDirty() { // left from before the full pass, held for a backoff
		arm(pace.debounce)
	}
	heldFor := ""
	for {
		wake := st.Wake()
		if holdC != nil {
			wake = nil // already waiting: what comes meanwhile joins that pass
		}
		select {
		case <-stopped.Done():
			return false
		case <-next.C:
			return true
		case <-wake:
			arm(pace.debounce)
		case <-holdC:
			holdC = nil
			if d, why := pace.wait(time.Now()); d > 0 {
				if why != "" && why != heldFor {
					state.LogActivity("pr watch: stream events wait: %s", why)
				}
				heldFor = why
				arm(d)
				continue
			}
			heldFor = ""
			if prs, parts, first := st.takeDirtyParts(); len(prs) > 0 {
				quick(prs, parts, first)
				pace.lastQuick = time.Now()
				if loadOutage() != nil {
					return true // to the full pass, which waits for GitHub to be back
				}
			}
		}
	}
}

// passPhases is where one pass's time went, for the pass's log line: the
// searches, the details of the open PRs (read of them read, the rest
// settled), and on a catch-up pass the histories read for the replay.
type passPhases struct {
	search, details, replay time.Duration
	open, read, replays     int
	catchUp                 bool
}

// lastPhases is the last pass's passPhases (watchPass sets it, logPassSpend
// reads it; both on ccs watch's one pass goroutine).
var lastPhases passPhases

func (p passPhases) String() string {
	s := fmt.Sprintf("search %.1fs, details %.1fs for %d of %d PRs", p.search.Seconds(), p.details.Seconds(), p.read, p.open)
	if p.catchUp {
		s += fmt.Sprintf(", catch-up history %.1fs for %d PRs", p.replay.Seconds(), p.replays)
	}
	return s
}

// logPassSpend logs what was spent of GitHub's allowance since the last such
// line (the pass, and anything between: stream opens, a session tick), and
// how the streams stand, for comparing ccs watch with and without --streams.
func logPassSpend(kind string, st *Streamer, start time.Time) {
	line := fmt.Sprintf("pr watch: %s pass in %.1fs (%s); since the last line, %s", kind, time.Since(start).Seconds(), lastPhases, takeCallCounts())
	if st != nil {
		subs, open, events := st.Counts()
		line += fmt.Sprintf("; streams: %d subscribed, %d open, %d events so far", subs, open, events)
		if off := st.Off(); off != "" {
			line += " (off: " + off + ")"
		}
	}
	state.LogActivity("%s", line)
}

// SessionTick emits session_stalled and session_done for the live sessions
// that entered those buckets (ccs sessions --triage), after every pass,
// whether or not GitHub answered: set by the caller, since the triage lives
// in the mcp package, which imports this one.
var SessionTick func(SessionTickOpts) error

// SessionTickOpts is what a session tick is given: the stall threshold,
// how long a session sits idle with nothing open before it's reaped (0
// never), and the time.
type SessionTickOpts struct {
	StallAfter, ReapAfter time.Duration
	Now                   time.Time
	// NudgeTodos: tell a stalled session with open unblocked todos to get on
	// with them (off with --no-nudge, as PR nudges are).
	NudgeTodos bool
	// TreeWidth: write a snapshot of how many running sessions each running
	// parent has, about every ten minutes (off with --no-tree-width).
	TreeWidth bool
	// NoEvents: no triage, session events, reaping, todo nudges or tree
	// width (--no-session-events); the tick only sends daily scorecards.
	NoEvents bool
	// Scorecard: send each running orchestrator its daily scorecard on the
	// first tick at or after ScorecardAt past local midnight (--scorecard-at;
	// off with --no-scorecard).
	Scorecard   bool
	ScorecardAt time.Duration
	// Stopped ends when ccs watch is told to stop: the tick then starts
	// nothing it couldn't finish (no reaping, which closes sessions). Nil
	// never ends.
	Stopped context.Context
	// ArmReap installs a temporary probe until the next tick. Nil for --once or no reaping.
	ArmReap func(ReapProbe)
}

// Stopping says the tick's ccs watch has been told to stop.
func (o SessionTickOpts) Stopping() bool { return o.Stopped != nil && o.Stopped.Err() != nil }

// DefaultScorecardAt is --scorecard-at's default.
const DefaultScorecardAt = "09:00"

// ParseScorecardAt reads --scorecard-at, "HH:MM" in 24-hour local time, as
// the time from midnight.
func ParseScorecardAt(s string) (time.Duration, error) {
	t, err := time.Parse("15:04", s)
	if err != nil {
		return 0, fmt.Errorf("--scorecard-at %q: want HH:MM in 24-hour local time, such as 09:00", s)
	}
	return time.Duration(t.Hour())*time.Hour + time.Duration(t.Minute())*time.Minute, nil
}

// SessionTickDrain waits for the closes session ticks started (a reap waits
// up to two minutes for the session's turn): ccs watch --once calls it
// before it exits. Set with SessionTick.
var SessionTickDrain func()

// afterPass runs what follows a successful pass: the status line files,
// the list items' PR blockers that have cleared, then the nudges.
func afterPass(nudge bool) {
	// Also with --no-auto-claim, and for Slack threads.
	if err := CarryClaims(); err != nil {
		state.LogActivity("pr watch: couldn't carry a restarted session's claims over: %v", err)
	}
	logStatusLines("", time.Now())
	clearPRBlockers(time.Now())
	if nudge {
		if err := NudgeTick(time.Now()); err != nil {
			fmt.Fprintln(os.Stderr, "ccs watch:", err)
			state.LogActivity("nudge: %v", err)
		}
	}
}

// WatchPass makes one pass: fetch, diff against the saved state, emit,
// save. With no saved state (or one for another author) it only records
// what it finds and emits watch_started, so the first pass doesn't report
// every PR as news. owner is an owner set (OwnerSet); when it differs from
// the state's, only the PRs in the owners' repos the state didn't cover
// are recorded that way (joined), those of owners no longer watched are
// forgotten without events, and the rest are diffed as usual. A search
// that fails leaves the state untouched.
func WatchPass(author, owner string, now time.Time) error {
	return watchPass(author, owner, now, passOpts{})
}

// passOpts is what sets one pass apart: the streams that say which PRs
// are streamed (none without --streams), and for a quick pass the PRs Event
// Streams said changed. A quick pass has no searches: only those PRs are
// read, everything else stands as the state has it, and the events and
// state are those a full pass would give; a PR the read finds closed or
// merged goes through the full pass's ending, so merged and closed read the
// same. It needs a full pass's state first.
type passOpts struct {
	streams *Streamer
	quick   []string
	// parts: for a quick pass, what each PR's events named (eventParts);
	// a PR with none, or none recorded, is read in full.
	parts map[string]readParts
	// gapAfter: a full pass whose last full pass is older than this catches
	// up on what each PR did meanwhile (catchup.go); 0 never. catchUp is set
	// by the pass itself when it does.
	gapAfter time.Duration
	catchUp  bool
}

// reads says a quick pass reads pr.
func (o passOpts) reads(pr string) bool { return slices.Contains(o.quick, pr) }

func watchPass(author, owner string, now time.Time, opts passOpts) error {
	began, unreachedBefore := time.Now(), unreached.Load()
	var phases passPhases
	defer func() { lastPhases = phases }()
	owner = OwnerSet(owner)
	old, ok := LoadPRWatchState()
	seeding := !ok || old.Author != author
	reowned := !seeding && !sameOwners(old.Owner, owner)
	if (seeding || reowned) && opts.quick != nil {
		return errors.New("a quick pass needs a full pass's state first")
	}
	// joined says a PR is in a repo this pass covers and the state didn't
	// (every repo when seeding): recorded quietly, as a first pass records
	// everything, so a newly watched owner's PRs aren't news.
	joined := func(string) bool { return seeding }
	if reowned {
		was := old.Owner
		joined = func(repo string) bool { return !ownersCover(was, repo) }
		for u, p := range old.PRs { // an owner no longer watched: forgotten, not ended
			if !ownersCover(owner, p.Repo) {
				delete(old.PRs, u)
			}
		}
	}
	if !seeding && gapped(old, now, opts.gapAfter) {
		// After a gap: a full pass, whatever woke it, and it catches up.
		opts.quick, opts.catchUp = nil, true
		phases.catchUp = true
	}
	if seeding {
		old = PRWatchState{Author: author, Owner: owner, Started: now, PRs: map[string]*WatchedPR{}}
	}
	var open, merged []WatchedPR
	if opts.quick == nil {
		var err error
		if open, err = searchOpenPRs(author, owner); err != nil {
			return fmt.Errorf("open PRs: %w", err)
		}
		since := max(old.Started.Unix(), now.Add(-MergedWindow).Unix())
		if merged, err = searchPRs(author, owner, "--merged-at", ">="+time.Unix(since, 0).UTC().Format(time.RFC3339)); err != nil {
			return fmt.Errorf("merged PRs: %w", err)
		}
	} else {
		open = quickOpen(old.PRs)
	}
	phases.search = time.Since(began)

	if !seeding && old.Version < 2 {
		// From before Awaiting was kept: a PR asked about at its current head
		// and still waiting was awaiting review.
		for _, p := range old.PRs {
			p.Awaiting = p.AskedHead != "" && p.AskedHead == p.Head && p.NeedsReview()
		}
	}
	next := PRWatchState{Author: author, Owner: owner, Started: old.Started, Updated: now, PRs: map[string]*WatchedPR{}, Version: PRWatchVersion, SelfLogins: slices.Sorted(maps.Keys(threadSelves))}
	if opts.quick != nil {
		next.Updated, next.Finished = old.Updated, old.Finished // the last complete pass: a quick one read only some PRs
	}
	mark := time.Now()
	details := prDetailsPass(open, old.PRs, now, opts) // open PRs: details for each, in parallel
	phases.details, phases.open = time.Since(mark), len(open)
	for _, d := range details {
		if d != nil && d.ReadAt.Equal(now) {
			phases.read++
		}
	}
	open, details = dropEnded(open, details, opts.quick != nil)
	var replays map[string]replayRead
	if opts.catchUp {
		// Each PR's history, read in parallel before the diff, which takes
		// the PRs one at a time.
		mark = time.Now()
		replays = prefetchReplays(open, details, old.PRs, old.Updated, now, joined)
		phases.replay, phases.replays = time.Since(mark), len(replays)
	}
	local := LocalActs(now)                                           // what the sessions' transcripts say they opened and merged
	clouds := loadCloudOpeners()                                      // the cloud sessions ccs launched, for PRs whose body links one
	order := newMergeOrder(LoadDepends(), old.PRs, open, merged, now) // the merge order declared with ccs depends
	if opts.quick != nil {
		order.unread = map[string]bool{}
		for _, p := range open {
			if !opts.reads(p.URL) {
				order.unread[p.URL] = true
			}
		}
	}
	var events []PREvent
	emit := func(p *WatchedPR, event string) {
		e := PREvent{At: now.UTC().Format(time.RFC3339), Event: event, PR: p.URL, Repo: p.Repo, Number: p.Number, Title: p.Title, Head: p.Head}
		switch event {
		case "checks_failing":
			e.Checks = p.Failing
		case "ready":
			e.Review = p.Review
		case "needs_review":
			e.Review, e.OptionalFailing, e.StaleBy = p.Review, p.reviewOptional(), p.StaleBy
		case "threads_unresolved":
			e.Unresolved = *p.Threads
		case "threads_unanswered":
			e.Count, e.Threads = len(p.Unanswered), sortedKeys(p.Unanswered)
		case "new":
			e.OpenedBy, e.Origin = p.OpenedBy, p.Origin
		case "approved", "changes_requested":
			e.Review, e.By = p.Review, p.ReviewBy
		case "blocked", "blocked_automerge":
			e.After = p.openBlocked()
		case "merged_early":
			e.After = p.BlockedBy
		case "waits_on_closed":
			e.After, e.Reason = p.ClosedAfter, ClosedReason
		case "merged":
			e.MergedBy, e.Merge = p.MergedBy, p.Merge
		}
		events = append(events, e)
	}
	// notNeeded emits review_not_needed for a PR that was awaiting review and
	// isn't now (n carries its state now, o what it was awaiting at).
	notNeeded := func(n, o *WatchedPR) {
		if o == nil || !o.Awaiting {
			return
		}
		why := notNeededReason(n, o.AskedHead)
		if why == "" {
			n.Awaiting = true
			return
		}
		n.Awaiting = false
		e := PREvent{At: now.UTC().Format(time.RFC3339), Event: "review_not_needed", PR: n.URL, Repo: n.Repo, Number: n.Number, Title: n.Title, Head: o.AskedHead, Reason: why}
		events = append(events, e)
	}

	// orderEvents says a PR's merge-order changes: when it starts waiting
	// on an open PR and when it no longer waits at all, when a wait on a
	// closed PR couldn't be dropped, and at once when GitHub would merge a
	// waiting PR by itself.
	orderEvents := func(n, prev *WatchedPR) {
		switch {
		case len(n.openBlocked()) > 0 && len(prev.openBlocked()) == 0:
			emit(n, "blocked")
		case len(n.BlockedBy) == 0 && len(prev.BlockedBy) > 0:
			emit(n, "unblocked")
			events[len(events)-1].After = prev.BlockedBy // what it waited for
		}
		if slices.ContainsFunc(n.ClosedAfter, func(a string) bool { return !slices.Contains(prev.ClosedAfter, a) }) {
			emit(n, "waits_on_closed") // a closed PR's wait that couldn't be dropped
		}
		if len(n.openBlocked()) > 0 && n.AutoMerge && !(len(prev.openBlocked()) > 0 && prev.AutoMerge) {
			emit(n, "blocked_automerge")
		}
	}

	// A wait on a PR closed without merging can never end: forget it, and
	// say so, before the PRs are judged.
	dropped, err := order.dropClosed()
	if err != nil {
		state.LogActivity("pr watch: couldn't drop the waits on PRs closed without merging: %v", err)
	} else {
		for _, p := range open {
			if d := dropped[p.URL]; len(d) > 0 {
				c := p
				emit(&c, "dependency_dropped")
				events[len(events)-1].After, events[len(events)-1].Reason = d, ClosedReason
			}
		}
	}

	// Open PRs: diff each one's details (read above) against what was known.
	openSet := map[string]bool{}
	for i, p := range open {
		openSet[p.URL] = true
		n, o := details[i], old.PRs[p.URL]
		if n == nil { // couldn't be read: keep what was known, report nothing but its merge order
			if o == nil || o.State != "open" {
				p.State, p.DetailsFailed = "open", true
				next.PRs[p.URL] = &p
			} else {
				c := *o
				c.ReadAt, c.DetailsFailed = o.readAt(), true
				c.FullAt = time.Time{}           // read at the next pass, streamed or not: an event may be behind this failed read
				c.BlockedBy = order.unmet(p.URL) // a dependency declared since still holds it
				c.ClosedAfter = order.closedAfter(p.URL)
				next.PRs[p.URL] = &c
				if !joined(p.Repo) && o.State == "open" {
					orderEvents(&c, o)
				}
			}
			continue
		}
		if o != nil {
			n.AskedHead, n.Awaiting = o.AskedHead, o.Awaiting
			n.OpenedBy, n.Origin = o.OpenedBy, o.Origin
			if n.conflictsUnknown {
				n.Conflicts = o.Conflicts
			}
			if n.threadsUnknown { // reviewDecision comes with the threads
				n.Threads, n.Unanswered, n.ReviewDecision = o.Threads, o.Unanswered, o.ReviewDecision
				n.restrictReview()
			}
			if n.queueUnknown {
				n.keepQueue(o)
			}
		}
		next.PRs[p.URL] = n
		n.BlockedBy = order.unmet(p.URL)
		n.ClosedAfter = order.closedAfter(p.URL)
		// Who opened it: looked for until known. Only a PR new to the watcher
		// with no local gh pr create behind it is called not local; one from
		// before the watch may have been opened by a session long gone.
		if n.Origin != OriginLocal {
			if by := local.opener(n); by != nil {
				n.OpenedBy, n.Origin = by, OriginLocal
			} else if by := clouds.opener(n); by != nil {
				n.OpenedBy, n.Origin = by, OriginCloud
			} else if !joined(p.Repo) && (o == nil || o.State != "open") {
				n.Origin = OriginNotLocal // until a gh pr create whose result came late says otherwise
			}
		}
		if joined(p.Repo) {
			// Awaiting review already: said now, so a consumer starting
			// with the watcher knows (once per head, as ever).
			if n.NeedsReview() && stillNeedsReview(n) {
				n.AskedHead, n.Awaiting = n.Head, true
				emit(n, "needs_review")
			}
			// Auto-merge already on for a PR that must wait: never quiet,
			// or no later pass would see it change and say so.
			if len(n.openBlocked()) > 0 && n.AutoMerge {
				emit(n, "blocked_automerge")
			}
			if len(n.ClosedAfter) > 0 {
				emit(n, "waits_on_closed")
			}
			continue
		}
		notNeeded(n, o)
		prev := o
		if prev == nil || prev.State != "open" {
			emit(n, "new")
			if created := parseTime(n.CreatedAt); opts.catchUp && created.After(old.Updated) && created.Before(now) {
				events[len(events)-1].At, events[len(events)-1].CaughtUp = created.UTC().Format(time.RFC3339), true
			}
			prev = &WatchedPR{State: "open"}
		}
		// seen is what the checks and the review are diffed against: what was
		// known, or after a gap the state the catch-up ended in.
		seen := prev
		if replaysFor(opts.catchUp, n, o, now) {
			from := catchUpFrom(n, o, old.Updated)
			if ev, s, ok := caughtUp(n, *prev, o != nil, from, now, n.Head, n.ReviewDecision, replays); ok {
				events, seen = append(events, ev...), &s
			}
		}
		switch {
		case n.Checks == "failing" && (seen.Checks != "failing" || seen.Head != n.Head):
			emit(n, "checks_failing")
		case n.Checks == "success" && o != nil && o.State == "open" && seen.Checks != "success":
			emit(n, "checks_passed")
		}
		if n.Conflicts && !prev.Conflicts {
			emit(n, "conflicts")
		}
		// Converted to draft or back, whatever the head: GitHub's own
		// converted_to_draft and ready_for_review. A PR new to the watcher
		// says neither: new carries no draft flag to flip from.
		if o != nil && o.State == "open" && n.Draft != o.Draft {
			if n.Draft {
				emit(n, "draft")
			} else {
				emit(n, "ready_for_review")
			}
		}
		// A reviewer's verdict, as it lands and whatever the checks say: ready
		// and needs_review only speak once everything else is in order.
		if n.Review != seen.Review && (n.Review == "approved" || n.Review == "changes_requested") {
			emit(n, n.Review)
		}
		if !n.threadsUnknown {
			was := 0
			if prev.Threads != nil {
				was = *prev.Threads
			}
			switch {
			case *n.Threads > was:
				emit(n, "threads_unresolved")
			case *n.Threads == 0 && was > 0:
				emit(n, "threads_resolved")
			}
			if newReplies(n.Unanswered, prev.Unanswered) {
				emit(n, "threads_unanswered")
			}
		}
		orderEvents(n, prev)
		if n.ready() && !prev.ready() {
			emit(n, "ready")
		}
		// The recheck reads the PR: a quick pass leaves it to the full pass,
		// except for the PRs it was asked to read.
		if n.NeedsReview() && n.AskedHead != n.Head && (opts.quick == nil || opts.reads(p.URL)) && stillNeedsReview(n) {
			n.AskedHead, n.Awaiting = n.Head, true
			emit(n, "needs_review")
		}
	}

	// Merged, by the search: a PR merged before the watch started never shows.
	mergedSet := map[string]bool{}
	for _, p := range merged {
		mergedSet[p.URL] = true
		o := old.PRs[p.URL]
		if o != nil && o.State == "merged" {
			if o.Merge == "" && o.MergedAt != "" { // a gh pr merge hadn't come back: look again
				n := *o
				n.MergedBy, n.Merge = local.merger(&n, parseTime(n.MergedAt))
				o = &n
			}
			next.PRs[p.URL] = o
			continue
		}
		n := p
		n.State, n.Ended, n.ReadAt = "merged", now.UTC().Format(time.RFC3339), now
		if o != nil {
			n.Head, n.OpenedBy, n.Origin = o.Head, o.OpenedBy, o.Origin
		}
		next.PRs[p.URL] = &n
		if !joined(p.Repo) {
			n.MergedBy, n.Merge = local.merger(&n, parseTime(n.MergedAt))
			endAt := endedCatchUp(&events, &n, o, opts.catchUp, old.Updated, now)
			notNeeded(&n, o)
			emit(&n, "merged")
			retime(&events, opts.catchUp, cmp.Or(parseTime(n.MergedAt), endAt), now)
			if n.BlockedBy = order.early(n.URL, parseTime(n.MergedAt)); len(n.BlockedBy) > 0 {
				emit(&n, "merged_early") // before what it was to wait for
			}
		}
	}

	// Listed open but known to have ended: a prerequisite the merge order
	// asked GitHub about this pass (a quick pass's unread PR), or one another
	// ccs learned had merged (depends.json's Ends). It ends here, in this
	// pass, as one gone from the open search does, rather than on the pass
	// whose search catches up: the record it had is set aside in case
	// GitHub, asked again below, says it's open after all.
	listedOpen := map[string]*WatchedPR{}
	for url := range openSet {
		if o := old.PRs[url]; o == nil || o.State != "open" || mergedSet[url] || !order.ended(url) {
			continue
		}
		listedOpen[url] = next.PRs[url]
		delete(next.PRs, url)
		delete(openSet, url)
		events = slices.DeleteFunc(events, func(e PREvent) bool { return e.PR == url })
	}

	// Open before, gone now and not in the merged search: ask it directly.
	for url, o := range old.PRs {
		if openSet[url] || mergedSet[url] {
			continue
		}
		if o.State != "open" {
			if t, err := time.Parse(time.RFC3339, o.Ended); err == nil && now.Sub(t) < mergedKeep {
				next.PRs[url] = o
			}
			continue
		}
		ended, mergedAt, err := prEnd(o)
		if err != nil || ended == "open" { // unknown or still open (search lag): keep it as it was
			if err != nil {
				logUnlessOut(err, "pr watch: %s: %v", url, err)
			}
			if kept, ok := listedOpen[url]; ok {
				if kept != nil {
					next.PRs[url] = kept
				}
				continue
			}
			next.PRs[url] = o
			continue
		}
		n := *o
		n.State, n.Ended, n.MergedAt, n.ReadAt = ended, now.UTC().Format(time.RFC3339), mergedAt, now
		if ended == "merged" {
			n.MergedBy, n.Merge = local.merger(&n, parseTime(mergedAt))
		}
		next.PRs[url] = &n
		endAt := endedCatchUp(&events, &n, o, opts.catchUp, old.Updated, now)
		notNeeded(&n, o)
		emit(&n, ended)
		retime(&events, opts.catchUp, cmp.Or(parseTime(mergedAt), endAt), now)
		if n.BlockedBy = order.early(url, parseTime(mergedAt)); ended == "merged" && len(n.BlockedBy) > 0 {
			emit(&n, "merged_early")
		}
	}
	if unreached.Load() != unreachedBefore {
		// GitHub went out of reach mid-pass, so some PRs, histories or
		// threads went unread. Nothing is written, as when told to stop: the
		// pass made once it's back sees everything since the last whole one.
		return fmt.Errorf("pass cut short: %w", ErrUnreachable)
	}
	if AutoClaim {
		events = append(events, claimOpeners(&next, now)...)
	}
	if opts.catchUp {
		events = caughtUpOrder(events)
		state.LogActivity("pr watch: caught up after %s without a full pass", now.Sub(lastPassEnd(old)).Round(time.Second))
	}
	if seeding || reowned {
		// Also when the owners change: what's watched starts afresh, and
		// the newly watched owners' PRs were recorded without events.
		what := fmt.Sprintf("%d open PRs by %s in %s", len(open), author, ownerText(owner))
		if reowned {
			what += " (was " + ownerText(old.Owner) + ")"
		}
		events = append([]PREvent{{At: now.UTC().Format(time.RFC3339), Event: "watch_started", Review: what}}, events...)
	}
	if ghStopped() {
		// Told to stop mid-pass: what gh didn't answer would read as failed
		// lookups. Nothing is written, so the state stays the last whole
		// pass's and the next run makes this one again.
		return ErrStopped
	}
	// Events become visible before their snapshot. Let delivery retry while
	// this pass is publishing, including during explicit subscription reads.
	if err := os.MkdirAll(filepath.Dir(PRWatchStatePath()), 0700); err != nil {
		return err
	}
	publication, err := os.OpenFile(PRWatchStatePath()+".publish", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer publication.Close()
	if err := syscall.Flock(int(publication.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	if err := writePREvents(events); err != nil {
		return fmt.Errorf("writing events: %w", err)
	}
	ended := map[string]string{}
	for _, e := range events {
		if e.Event == "merged" || e.Event == "closed" {
			ended[strings.ToLower(e.PR)] = e.Event
		}
	}
	next.Subscriptions = old.Subscriptions
	if opts.quick == nil {
		if extra := pollSubscriptions(&next, now); len(extra) > 0 {
			if err := appendEventLines(extra); err != nil {
				return err
			}
		}
		for url, sub := range next.Subscriptions {
			if p := sub.Last; p != nil && (p.State == "merged" || p.State == "closed") {
				ended[url] = p.State
				// Keep terminal evidence until the next full poll drops retired targets.
			}
		}
		next.Finished = now.Add(time.Since(began)) // now's clock, so a test's fixed now stays consistent
	}
	if err := SavePRWatchState(next); err != nil {
		return err
	}
	sessions.FinishPRs(ended, now)
	settleDepends(&next, order.learned, now) // only once what they said is written and saved
	clearDropped(dropped)
	settleAsides(next.PRs, now, true)
	return nil
}

// writePREvents appends events to prEventsPath and prints them.
func writePREvents(events []PREvent) error {
	all := make([]any, len(events))
	for i, e := range events {
		all[i] = e
	}
	return WriteEventLines(all)
}

// WriteEventLines appends one JSON line per event to prEventsPath and prints them.
func WriteEventLines(events []any) error {
	text, err := eventLines(events)
	if err == nil {
		fmt.Print(text)
	}
	return err
}

// appendEventLines appends to prEventsPath without printing: for a command
// other than ccs watch, whose stdout is its own answer.
func appendEventLines(events []any) error {
	_, err := eventLines(events)
	return err
}

// AppendEventLines is appendEventLines for other packages: a hook, whose
// stdout Claude Code reads, must print nothing.
func AppendEventLines(events []any) error { return appendEventLines(events) }

// eventNow stamps logged_at. Stubbed in tests.
var eventNow = time.Now

// loggedAtLayout is logged_at's format: UTC with milliseconds, so lines
// written in one second still say which came first.
const loggedAtLayout = "2006-01-02T15:04:05.000Z07:00"

// withLoggedAt adds "logged_at" to the end of a JSON object line: when the
// line was appended, as against "at", which is often GitHub's time for the
// change and so earlier than lines already in the file. A line that isn't an
// object is returned as it was.
func withLoggedAt(line []byte, at string) []byte {
	n := len(line)
	if n < 2 || line[0] != '{' || line[n-1] != '}' {
		return line
	}
	field := `"logged_at":"` + at + `"`
	out := make([]byte, 0, n+len(field)+1)
	out = append(out, line[:n-1]...)
	if n > 2 {
		out = append(out, ',')
	}
	out = append(out, field...)
	return append(out, '}')
}

// eventLines appends one JSON line per event to prEventsPath, each line one
// write so writers never interleave, and returns what it wrote.
func eventLines(events []any) (string, error) {
	if len(events) == 0 {
		return "", nil
	}
	var b strings.Builder
	logged := eventNow().UTC().Format(loggedAtLayout)
	for _, e := range events {
		line, _ := json.Marshal(e)
		line = withLoggedAt(line, logged)
		b.Write(line)
		b.WriteByte('\n')
		var kind struct {
			Event string `json:"event"`
		}
		if json.Unmarshal(line, &kind) == nil {
			stats.Record(stats.Feature("watch."+kind.Event), "") // dropped unless a registered kind
		}
	}
	defer stats.Flush()
	path := PREventsPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.WriteString(b.String()); err != nil {
		return "", err
	}
	return b.String(), nil
}

// Login is the login gh is signed in as. Stubbed in tests.
var Login = func() (string, error) {
	out, err := ghCall("api", "user", "--jq", ".login")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// Board is the PR screen's (^G) answer: ccs prs's list, and whether a
// running ccs watch keeps it current (else it is the shared fetch's, at
// most prsFresh old, or the watcher's last state).
type Board struct {
	PRsReport
	Watching bool
}

// boardLogin is the gh login the PR screen (^G) asked for, kept for the
// process so each opening doesn't ask again.
var boardLogin struct {
	sync.Mutex
	login string
}

// PRsOutOfDate uses the shared fetch's freshness window for a board
// left open while the watcher is stopped.
func PRsOutOfDate(updated, now time.Time) bool {
	return !updated.IsZero() && now.Sub(updated) >= prsFresh
}

// BoardPRs is ccs prs for the PR screen (^G), with ccs prs's
// defaults: the saved watcher state's author and owner, else the gh user's
// PRs in every owner's repos. Without a running ccs watch it goes through
// the shared fetch (sharedFetch: one GitHub pass per prsFresh across every
// ccs process). Stubbed in tests.
var BoardPRs = func(now time.Time) (Board, error) {
	author, owner := "", ""
	if st, ok := LoadPRWatchState(); ok {
		author, owner = st.Author, OwnerSet(st.Owner)
	} else {
		boardLogin.Lock()
		author = boardLogin.login
		err := defaultAuthor(&author)
		boardLogin.login = author
		boardLogin.Unlock()
		if err != nil {
			return Board{}, err
		}
	}
	rep, err := PRsList(author, owner, false, now)
	if err != nil {
		return Board{PRsReport: rep, Watching: PRWatchRunning()}, err
	}
	b := Board{PRsReport: rep, Watching: PRWatchRunning()}
	if owner != "" { // the list covers one owner's repos: the rest from one author-wide search
		b.PRs = append(b.PRs, outsideRows(author, owner, rep.PRs, now)...)
	}
	markOpeners(b.PRs)
	return b, nil
}

// OutsideStatus is the status of a row from the author-wide search, a PR in
// a repo ccs watch's --owner leaves out: only what a search says of it.
const OutsideStatus = "outside ccs watch's --owner: checks not looked up"

// outsideRows is the author's open PRs outside the watched owners, from one
// author-wide search shared by every ccs process (sharedSearch), each with
// only what a search knows (title, draft, times) and its claims; nothing
// when the search fails (logged).
func outsideRows(author, owner string, rows []PRRow, now time.Time) []PRRow {
	found, err := sharedSearch(author, now)
	if err != nil {
		logUnlessOut(err, "all PRs: no author-wide search: %v", err)
		return nil
	}
	have := map[string]bool{}
	for _, r := range rows {
		have[r.PR] = true
	}
	claims := LoadClaims()
	live := LiveAmong(claimPIDs(claims))
	var out []PRRow
	for _, p := range found {
		// A lagging search may still list a PR the owner lookup has
		// already seen close. It cannot be an outside PR.
		if have[p.URL] || p.State != "open" || ownersCover(owner, p.Repo) {
			continue
		}
		have[p.URL] = true
		row := PRRow{PR: p.URL, Repo: p.Repo, Number: p.Number, Title: p.Title, Group: "waiting", Status: OutsideStatus, CreatedAt: p.CreatedAt, Outside: true}
		if p.Draft {
			row.Status = "draft"
		}
		row.Info = PRInfo{Number: p.Number, Title: p.Title, Draft: p.Draft, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt}
		for _, c := range claims.Claims[p.URL] {
			o := OwnerOf(c, live)
			row.Owners = append(row.Owners, o.Name)
			row.OwnersDetail = append(row.OwnersDetail, o)
		}
		row.Unowned = len(row.Owners) == 0
		out = append(out, row)
	}
	slices.SortFunc(out, func(a, b PRRow) int { return strings.Compare(a.PR, b.PR) })
	return out
}

// prsSearch is the last author-wide search of open PRs, shared by every ccs
// process (prsSearchPath) as prsFetch is: Tried when one last tried, and
// Updated and PRs what the last success found.
type prsSearch struct {
	Author  string      `json:"author"`
	Tried   time.Time   `json:"tried"`
	Updated time.Time   `json:"updated"`
	PRs     []WatchedPR `json:"prs"`
}

func prsSearchPath() string {
	return filepath.Join(filepath.Dir(state.SettingsPath), "prs-search.json")
}
func prsSearchLock() string {
	return filepath.Join(filepath.Dir(state.SettingsPath), "prs-search.lock")
}

func loadPRsSearch(author string) (prsSearch, bool) {
	var f prsSearch
	b, err := os.ReadFile(prsSearchPath())
	if err != nil || json.Unmarshal(b, &f) != nil || f.Author != author {
		return prsSearch{}, false
	}
	return f, true
}

// sharedSearch is one gh search prs of author's open PRs in every owner's
// repos, with no details: across every ccs process at most one try each
// prsFresh, successful or not, one at a time; the rest use what the last
// success found. err when there's nothing to use.
func sharedSearch(author string, now time.Time) ([]WatchedPR, error) {
	usable := func(f prsSearch, ok bool) ([]WatchedPR, error) {
		if ok && !f.Updated.IsZero() {
			return f.PRs, nil
		}
		return nil, fmt.Errorf("another ccs searched GitHub at %s, with no answer to use yet", f.Tried.Format(time.RFC3339))
	}
	f, ok := loadPRsSearch(author)
	if ok && now.Sub(f.Tried) < prsFresh {
		return usable(f, ok)
	}
	if err := os.MkdirAll(filepath.Dir(prsSearchLock()), 0o700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(prsSearchLock(), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return usable(f, ok) // another ccs is searching right now
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	if f, ok = loadPRsSearch(author); ok && now.Sub(f.Tried) < prsFresh {
		return usable(f, ok)
	}
	if !ok {
		f = prsSearch{Author: author}
	}
	f.Tried = now
	if err := WriteJSON(prsSearchPath(), f); err != nil { // the try counts even if this process dies in it
		return nil, err
	}
	prs, err := searchOpenPRs(author, "")
	if err != nil {
		if !f.Updated.IsZero() {
			logUnlessOut(err, "all PRs: using the author-wide search from %s: %v", f.Updated.Format(time.RFC3339), err)
			return f.PRs, nil
		}
		return nil, err
	}
	f.Updated, f.PRs = now, prs
	if err := WriteJSON(prsSearchPath(), f); err != nil {
		state.LogActivity("all PRs: couldn't save the author-wide search: %v", err)
	}
	return f.PRs, nil
}

// defaultAuthor fills an empty --author with ghUser, failing loudly when gh
// can't say who it is.
func defaultAuthor(author *string) error {
	if *author != "" {
		return nil
	}
	login, err := Login()
	switch {
	case errors.Is(err, exec.ErrNotFound):
		return fmt.Errorf("install the GitHub CLI (gh) and make sure it is on PATH: %w", err)
	case errors.Is(err, ErrUnreachable):
		return fmt.Errorf("%w. Check your connection and retry", err)
	case err == nil && login == "":
		return errors.New("gh returned no username. Check gh auth status or pass --author")
	case err != nil:
		return fmt.Errorf("--author not given and gh can't say who you are (gh auth login?): %v", err)
	}
	*author = login
	return nil
}

// Filter at GitHub so archived repositories cannot crowd active PRs out
// of the search limit. Merged history still includes archived repositories.
func searchOpenPRs(author, owner string) ([]WatchedPR, error) {
	return searchPRs(author, owner, "--archived=false", "--state", "open")
}

// searchPRs is gh search prs for author's PRs in the repos of owner (an
// owner set, OwnerSet), in one search however many owners it has, with extra
// filters; blank or malformed entries are dropped.
func searchPRs(author, owner string, filters ...string) ([]WatchedPR, error) {
	args := []string{"search", "prs", "--author", author}
	for _, o := range ownerList(owner) { // none: every owner's repos
		args = append(args, "--owner", o) // gh ORs them in one search
	}
	args = append(append(args, "--sort", "updated", "--limit", "200", "--json", "url,title,number,repository,isDraft,updatedAt,createdAt,closedAt"), filters...)
	out, err := ghCall(args...)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		URL        string `json:"url"`
		Title      string `json:"title"`
		Number     int    `json:"number"`
		IsDraft    bool   `json:"isDraft"`
		UpdatedAt  string `json:"updatedAt"`
		CreatedAt  string `json:"createdAt"`
		ClosedAt   string `json:"closedAt"` // a merged PR's merge time
		Repository struct {
			NameWithOwner string `json:"nameWithOwner"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, fmt.Errorf("reading gh search: %w", err)
	}
	var prs []WatchedPR
	for _, r := range rows {
		if strings.TrimSpace(r.URL) == "" || !transcript.PRURL.MatchString(r.URL) {
			continue
		}
		repo := r.Repository.NameWithOwner
		if repo == "" {
			p := transcript.PRURL.FindStringSubmatch(r.URL)
			repo = p[1] + "/" + p[2]
		}
		p := WatchedPR{URL: r.URL, Repo: repo, Number: r.Number, Title: transcript.CleanText(r.Title), Draft: r.IsDraft, UpdatedAt: r.UpdatedAt, CreatedAt: r.CreatedAt, State: "open"}
		if !parseTime(r.ClosedAt).IsZero() { // gh prints the zero time for an open PR
			p.MergedAt = r.ClosedAt
		}
		prs = append(prs, p)
	}
	return prs, nil
}

// parseTime reads a GitHub time, the zero time when there's none.
func parseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil || t.Year() < 2000 {
		return time.Time{}
	}
	return t
}

// prDetails reads an open PR's head, draft, mergeability, checks and
// reviews over REST.
type checkRun struct {
	DetailsURL string `json:"details_url"`
	HTMLURL    string `json:"html_url"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	StartedAt  string `json:"started_at"`
}

type commitStatus struct {
	TargetURL string `json:"target_url"`
	Context   string `json:"context"`
	State     string `json:"state"`
}

type prReview struct {
	User struct {
		Type  string
		Login string `json:"login"`
	} `json:"user"`
	State    string `json:"state"`
	CommitID string `json:"commit_id"` // the head it reviewed
}

// ghMaxPages bounds ghPaged and the thread pages: past it a PR is unread,
// never taken as clear.
const ghMaxPages = 50

// ghPaged is every page of a REST list, 100 at a time until a short page;
// key picks the list out of an object page (check-runs, status).
func ghPaged[T any](path, key string) ([]T, error) {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	var all []T
	for page := 1; page <= ghMaxPages; page++ {
		u := fmt.Sprintf("%s%sper_page=100&page=%d", path, sep, page)
		var items []T
		if key == "" {
			if err := ghJSON(&items, u); err != nil {
				return nil, err
			}
		} else {
			var obj map[string]json.RawMessage
			if err := ghJSON(&obj, u); err != nil {
				return nil, err
			}
			if raw, ok := obj[key]; ok {
				if err := json.Unmarshal(raw, &items); err != nil {
					return nil, err
				}
			}
		}
		all = append(all, items...)
		if len(items) < 100 {
			return all, nil
		}
	}
	return nil, fmt.Errorf("%s: more than %d pages", path, ghMaxPages)
}

// readParts is which parts of a PR a read asks GitHub about: an Event
// Streams event names what changed, so a quick pass reads only that
// (prRead), and everything else stands as the last read left it.
type readParts uint8

const (
	partPull    readParts = 1 << iota // the pull: head, draft, base, mergeability, state, auto-merge
	partChecks                        // the head's check runs and commit statuses
	partReviews                       // the reviews, and the review threads (GraphQL)
	partAll     = partPull | partChecks | partReviews
)

// PRDetails reads every part of p (a full read).
func PRDetails(p WatchedPR) (*WatchedPR, error) { return prRead(p, partAll) }

// prRead reads the parts of p that parts names, starting from p (the last
// record) for the rest, which are marked unknown so the diff keeps their
// last answers. Checks need the head, so with none known the pull is read
// too. The review threads are counted whenever checks or reviews are read
// and the PR could be ready (threadsCountable); counting reads the reviews
// as well, since GitHub's reviewDecision only restricts them.
func prRead(p WatchedPR, parts readParts) (*WatchedPR, error) {
	if parts&partChecks != 0 && p.Head == "" {
		parts |= partPull
	}
	n := p
	if parts == partAll {
		n.DetailsFailed = false
	}
	n.pullState, n.pullUpdatedAt = "", ""
	n.conflictsUnknown, n.threadsUnknown, n.queueUnknown = true, true, true
	if parts&partPull != 0 {
		headWas := n.Head
		if err := readPull(&n); err != nil {
			return nil, err
		}
		if n.Head != headWas && parts&partChecks == 0 { // a new head: its checks are another commit's
			parts |= partChecks
		}
	}
	if parts&partChecks != 0 {
		if err := readChecks(&n); err != nil {
			return nil, err
		}
	}
	if parts&(partChecks|partReviews) != 0 && n.threadsCountable() {
		parts |= partReviews
	}
	if parts&partReviews != 0 {
		if err := readReviews(&n); err != nil {
			return nil, err
		}
	}
	if len(n.StaleBy) > 0 && parts&partPull == 0 {
		// An approval counts only on the head (reviewVerdict): one on
		// another commit than the head the last pass read may be on a newer
		// head, so read the pull before calling it stale.
		headWas := n.Head
		if err := readPull(&n); err != nil {
			return nil, err
		}
		if n.Head != headWas { // a new head: its checks are another commit's
			if err := readChecks(&n); err != nil {
				return nil, err
			}
			if err := readReviews(&n); err != nil {
				return nil, err
			}
		}
	}
	return &n, nil
}

// readPull reads the pull itself into n.
func readPull(n *WatchedPR) error {
	var pr struct {
		MergedAt       string `json:"merged_at"`
		Draft          bool   `json:"draft"`
		State          string `json:"state"`
		UpdatedAt      string `json:"updated_at"`
		MergeableState string `json:"mergeable_state"`
		Body           string `json:"body"`
		AutoMerge      *struct {
			MergeMethod string `json:"merge_method"`
		} `json:"auto_merge"` // set while GitHub will merge it by itself
		Head struct {
			SHA string `json:"sha"`
			Ref string `json:"ref"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	if err := ghJSON(&pr, fmt.Sprintf("repos/%s/pulls/%d", n.Repo, n.Number)); err != nil {
		return err
	}
	// A partial read can skip reviews while the new checks are failing.
	if n.Head != pr.Head.SHA {
		n.HumanApproval = ""
	}
	n.Head, n.Draft, n.AutoMerge = pr.Head.SHA, pr.Draft, pr.AutoMerge != nil
	n.pullState, n.pullUpdatedAt = pr.State, pr.UpdatedAt
	n.MergedAt = pr.MergedAt
	n.Base, n.HeadRef = transcript.CleanText(pr.Base.Ref), transcript.CleanText(pr.Head.Ref)
	n.CloudSession = sessions.CloudIDIn(pr.Body)
	n.AutoMergeMethod = ""
	if pr.AutoMerge != nil {
		n.AutoMergeMethod = strings.ToLower(transcript.CleanText(pr.AutoMerge.MergeMethod))
	}
	n.Conflicts = pr.MergeableState == "dirty"
	n.conflictsUnknown = pr.MergeableState == "unknown" || pr.MergeableState == ""
	return nil
}

// readChecks reads the head's check runs and commit statuses into n.
func readChecks(n *WatchedPR) error {
	base := "repos/" + n.Repo
	n.JobURLs = nil
	n.Failing, n.RequiredChecks, n.Optional, n.HasStatuses = nil, "", nil, false
	var runs struct {
		CheckRuns []checkRun `json:"check_runs"`
	}
	// Every page: a failing or pending check after the first 100 still counts.
	var err error
	if runs.CheckRuns, err = ghPaged[checkRun](fmt.Sprintf("%s/commits/%s/check-runs", base, n.Head), "check_runs"); err != nil {
		return err
	}
	var status struct {
		Statuses []commitStatus `json:"statuses"`
	}
	if status.Statuses, err = ghPaged[commitStatus](fmt.Sprintf("%s/commits/%s/status", base, n.Head), "statuses"); err != nil {
		return err
	}
	pending, total := false, 0
	var each []checkState // by raw name, for requiredState
	names, concl, started := make([]string, len(runs.CheckRuns)), make([]string, len(runs.CheckRuns)), make([]string, len(runs.CheckRuns))
	for i, c := range runs.CheckRuns {
		names[i], concl[i], started[i] = c.Name, c.Conclusion, c.StartedAt
	}
	replaced := supersededCancels(names, concl, started)
	for i, c := range runs.CheckRuns {
		if replaced[i] {
			continue
		}
		total++
		cs := checkState{name: c.Name}
		switch {
		case c.Status != "completed":
			pending, cs.pending = true, true
		case failedCheck[strings.ToUpper(c.Conclusion)]:
			keepJob(&n.JobURLs, c.Name, c.DetailsURL, c.HTMLURL)
			n.Failing, cs.failed = append(n.Failing, transcript.CleanText(c.Name)), true
		}
		each = append(each, cs)
	}
	n.HasStatuses = len(status.Statuses) > 0
	for _, s := range status.Statuses {
		total++
		cs := checkState{name: s.Context}
		switch s.State {
		case "pending":
			pending, cs.pending = true, true
		case "failure", "error":
			keepJob(&n.JobURLs, s.Context, s.TargetURL)
			n.Failing, cs.failed = append(n.Failing, transcript.CleanText(s.Context)), true
		}
		each = append(each, cs)
	}
	if len(n.Failing) > 0 && n.Base != "" { // only a failure makes the difference
		if req, err := requiredChecks(n.Repo, n.Base); err != nil {
			logUnlessOut(err, "pr watch: %s: required checks of %s: %v", n.URL, n.Base, err)
		} else {
			var opt []string
			n.RequiredChecks, opt = requiredState(each, req)
			for _, o := range opt {
				n.Optional = append(n.Optional, transcript.CleanText(o))
			}
		}
	}
	slices.Sort(n.Failing)
	n.Failing = slices.Compact(n.Failing)
	switch {
	case len(n.Failing) > 0:
		n.Checks = "failing"
	case pending:
		n.Checks = "pending"
	case total == 0:
		n.Checks = "none"
	default:
		n.Checks = "success"
	}
	return nil
}

// threadsCountable: only then could it be ready or need a review, optional
// failures aside; "none" too, since status() can call a PR with no checks
// ready.
func (p *WatchedPR) threadsCountable() bool {
	return (p.Checks == "success" || p.Checks == "none" || p.onlyOptionalFailing()) && !p.Draft
}

// readReviews reads the reviews, and the review threads when they count,
// into n.
func readReviews(n *WatchedPR) error {
	var reviews []prReview
	var empty bool
	n.threadsUnknown = true
	n.ReviewFailed = false
	if n.threadsCountable() {
		if c, unanswered, decision, queue, err := unresolvedThreads(*n, &empty); err != nil {
			n.ReviewFailed = true
			empty = false
			logUnlessOut(err, "pr watch: %s: counting review threads: %v", n.URL, err)
		} else {
			n.Threads, n.Unanswered, n.ReviewDecision, n.threadsUnknown = &c, unanswered, decision, false
			n.takeQueue(queue)
		}
	}
	if !empty {
		var err error
		reviews, err = ghPaged[prReview](fmt.Sprintf("repos/%s/pulls/%d/reviews", n.Repo, n.Number), "") // every page: a later approval counts
		if err != nil {
			return err
		}
	}
	bots := map[string]bool{}
	latest := map[string]reviewOf{} // each reviewer's last approve, request-changes or dismissal
	for _, r := range reviews {
		if r.State == "APPROVED" || r.State == "CHANGES_REQUESTED" || r.State == "DISMISSED" {
			bots[r.User.Login] = botReviewer(r.User.Login, r.User.Type)
			latest[r.User.Login] = reviewOf{state: r.State, commit: r.CommitID}
		}
	}
	n.HumanApproval = humanApproval(latest, bots, n.Head)
	n.Review, n.ReviewBy, n.StaleBy = reviewVerdict(latest, n.Head)
	n.restrictReview()
	return nil
}

// reviewOf is one reviewer's latest review: its state and the commit it
// reviewed ("" when not known).
type reviewOf struct {
	state, commit string
}

func botReviewer(login, kind string) bool {
	return kind == "Bot" || strings.HasSuffix(strings.ToLower(login), "[bot]")
}

// humanApproval is a list label only. Keep bots in reviewVerdict and watch events.
func humanApproval(latest map[string]reviewOf, bots map[string]bool, head string) string {
	label := ""
	for who, r := range latest {
		if who == "" || bots[who] || r.state != "APPROVED" || head == "" || r.commit == "" {
			continue
		}
		if r.commit == head {
			return "approved"
		}
		label = "approved, older commit"
	}
	return label
}

// reviewVerdict sums the reviewers' latest reviews (login to review) at head:
// changes_requested when any asks for changes, approved when any approves
// head, else required. An approval counts only on head: one on an older
// commit (a repo that doesn't dismiss stale reviews keeps it as APPROVED)
// approved other code, so it leaves the PR required, with its reviewers in
// stale. An approval whose commit isn't known, or with no head known,
// counts as on head. by is sorted, as is stale.
func reviewVerdict(latest map[string]reviewOf, head string) (review string, by, stale []string) {
	var approved, changes []string
	for who, r := range latest {
		switch r.state {
		case "CHANGES_REQUESTED":
			changes = append(changes, who)
		case "APPROVED":
			if r.commit == "" || head == "" || r.commit == head {
				approved = append(approved, who)
			} else {
				stale = append(stale, who)
			}
		}
	}
	slices.Sort(stale)
	switch {
	case len(changes) > 0:
		slices.Sort(changes)
		return "changes_requested", changes, nil
	case len(approved) > 0:
		slices.Sort(approved)
		return "approved", approved, nil
	}
	return "required", nil, stale
}

// StaleApproval is the status of a PR whose only approvals are on an older
// commit than its head: waiting, as for a review.
const StaleApproval = "approved on an older commit"

// restrictReview lets GitHub's reviewDecision overrule the reviewers' latest
// reviews, never the other way: an approval that doesn't satisfy the base's
// rules (too few, no code owner, not after the last push, dismissed as
// stale) leaves it REVIEW_REQUIRED, so it is never approved, and so never
// ready. With no decision ("") the reviewers' latest reviews stand; when it
// was read (Threads, which come with it, are set), the base requires no
// review, so one nobody has reviewed doesn't wait for any (ReviewNotRequired).
// An approval on an older commit still does: it was reviewed, but not as it is.
func (p *WatchedPR) restrictReview() {
	switch p.ReviewDecision {
	case "REVIEW_REQUIRED":
		if p.Review == "approved" || p.Review == ReviewNotRequired {
			p.Review, p.ReviewBy = "required", nil
		}
	case "":
		if p.Threads != nil && p.Review == "required" && len(p.StaleBy) == 0 {
			p.Review = ReviewNotRequired
		}
	case "CHANGES_REQUESTED":
		if p.Review != "changes_requested" {
			p.Review, p.ReviewBy, p.StaleBy = "changes_requested", nil, nil
		}
	}
}

// threadSelves is the operator: the logins whose replies answer a review
// thread. The gh user ccs watch runs as (--author) and --self-logins.
var threadSelves = map[string]bool{}

// SetThreadSelves sets threadSelves from the author and a comma-separated list.
func SetThreadSelves(author, extra string) {
	threadSelves = map[string]bool{}
	for _, l := range append([]string{author}, strings.Split(extra, ",")...) {
		if l = strings.ToLower(strings.TrimSpace(l)); l != "" {
			threadSelves[l] = true
		}
	}
}

// threadAuthor is a review comment's author; nil for a deleted account.
type threadAuthor struct {
	Kind  string `json:"__typename"`
	Login string `json:"login"`
}

// answeredBy is the one test of whether a thread's last comment answers it:
// its author is one of ops, the operator's logins (lower case).
func answeredBy(ops map[string]bool, a *threadAuthor) bool {
	return a != nil && ops[strings.ToLower(a.Login)]
}

// operatorLogins is the operator for the list's batch lookup: viewer (the
// login gh asks as), threadSelves when set in this process, and the
// --self-logins a ccs watch saved, so both paths judge a thread alike.
func operatorLogins(viewer string) map[string]bool {
	ops := maps.Clone(threadSelves)
	if ops == nil {
		ops = map[string]bool{}
	}
	if viewer != "" {
		ops[strings.ToLower(viewer)] = true
	}
	if st, ok := LoadPRWatchState(); ok {
		for _, l := range st.SelfLogins {
			ops[strings.ToLower(l)] = true
		}
	}
	return ops
}

// unresolvedThreads is how many of a PR's review threads are unresolved,
// and of those the unanswered: thread id to its last comment's id, where
// that comment isn't the operator's (threadSelves), with GitHub's
// reviewDecision and where it stands in its merge queue. A small GraphQL
// query a page (REST doesn't say), every page read.
func unresolvedThreads(p WatchedPR, empty *bool) (int, map[string]int64, string, ghQueue, error) {
	owner, name, _ := strings.Cut(p.Repo, "/")
	n := 0
	unanswered := map[string]int64{}
	after, decision := "", ""
	var queue ghQueue
	for range ghMaxPages {
		args := []string{"api", "graphql",
			"-f", "query=query($owner:String!,$name:String!,$number:Int!,$after:String){repository(owner:$owner,name:$name){pullRequest(number:$number){reviewDecision reviews(first:1){totalCount} " + queueFields + " reviewThreads(first:100,after:$after){pageInfo{hasNextPage endCursor} nodes{id isResolved comments(last:1){nodes{databaseId author{login}}}}}}}}",
			"-F", "owner=" + owner, "-F", "name=" + name, "-F", fmt.Sprintf("number=%d", p.Number)}
		if after != "" {
			args = append(args, "-f", "after="+after)
		}
		out, err := ghCall(args...)
		if err != nil {
			return 0, nil, "", ghQueue{}, err
		}
		var resp struct {
			Data struct {
				Repository *struct {
					PullRequest *struct {
						ghQueue
						Reviews        struct{ TotalCount *int }
						ReviewDecision string `json:"reviewDecision"`
						ReviewThreads  struct {
							PageInfo struct {
								HasNextPage bool   `json:"hasNextPage"`
								EndCursor   string `json:"endCursor"`
							} `json:"pageInfo"`
							Nodes []struct {
								ID         string `json:"id"`
								IsResolved bool   `json:"isResolved"`
								Comments   struct {
									Nodes []struct {
										DatabaseID int64         `json:"databaseId"`
										Author     *threadAuthor `json:"author"`
									} `json:"nodes"`
								} `json:"comments"`
							} `json:"nodes"`
						} `json:"reviewThreads"`
					} `json:"pullRequest"`
				} `json:"repository"`
			} `json:"data"`
		}
		if err := json.Unmarshal(out, &resp); err != nil {
			return 0, nil, "", ghQueue{}, err
		}
		if resp.Data.Repository == nil || resp.Data.Repository.PullRequest == nil {
			return 0, nil, "", ghQueue{}, errors.New("pull request not found")
		}
		pr := resp.Data.Repository.PullRequest
		decision, queue = pr.ReviewDecision, pr.ghQueue
		// Only an explicit zero saves the paginated REST read.
		*empty = pr.Reviews.TotalCount != nil && *pr.Reviews.TotalCount == 0
		rt := pr.ReviewThreads
		for _, t := range rt.Nodes {
			if t.IsResolved {
				continue
			}
			n++
			if c := t.Comments.Nodes; len(c) > 0 {
				last := c[len(c)-1]
				if !answeredBy(threadSelves, last.Author) {
					unanswered[t.ID] = last.DatabaseID
				}
			}
		}
		if !rt.PageInfo.HasNextPage {
			return n, unanswered, decision, queue, nil
		}
		after = rt.PageInfo.EndCursor
	}
	return 0, nil, "", ghQueue{}, fmt.Errorf("more than %d pages of review threads", ghMaxPages)
}

// newReplies: now has a thread, or a later reviewer comment on one, that
// before didn't.
func newReplies(now, before map[string]int64) bool {
	for id, c := range now {
		if b, ok := before[id]; !ok || b != c {
			return true
		}
	}
	return false
}

// sortedKeys is m's keys in order.
func sortedKeys(m map[string]int64) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// prDetailsAll is prDetails for each PR, prWatchParallel at a time; a PR
// that couldn't be read is nil (and logged).
func prDetailsAll(open []WatchedPR) []*WatchedPR { return prDetailsWith(open, PRDetails) }

// prDetailsWith is prDetailsAll reading each PR with read.
func prDetailsWith(open []WatchedPR, read func(WatchedPR) (*WatchedPR, error)) []*WatchedPR {
	details := make([]*WatchedPR, len(open))
	var wg sync.WaitGroup
	var mu sync.Mutex
	var limited, missed []string
	var limitErr error
	sem := make(chan struct{}, prWatchParallel)
	for i, p := range open {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			d, err := read(p)
			switch {
			case IsRateLimited(err): // one line for them all, not one a PR
				mu.Lock()
				limited, limitErr = append(limited, p.URL), err
				mu.Unlock()
			case errors.Is(err, ErrUnreachable): // counted in the outage's line
				mu.Lock()
				missed = append(missed, p.URL)
				mu.Unlock()
			case err != nil:
				state.LogActivity("pr watch: %s skipped this pass: %v", p.URL, err)
			default:
				details[i] = d
			}
		}()
	}
	wg.Wait()
	noteMissed(missed, 0)
	if len(limited) > 0 {
		state.LogActivity("pr watch: %d PRs skipped this pass: %v", len(limited), limitErr)
	}
	return details
}

// PRFullEvery is how long an unchanged PR with settled checks goes at least
// without its details being read; each PR adds its own fullStagger, up to as
// long again. A re-run check or a conflict from the base moving doesn't
// change updatedAt, so those can be noticed this late.
const PRFullEvery = 15 * time.Minute

// noChecksGrace is how long after its last update a PR with no checks at all
// is still read every pass: a push's checks register a moment after it, and
// their arrival doesn't change updatedAt.
const noChecksGrace = 10 * time.Minute

// fullStagger is pr's own share of PRFullEvery, fixed by its address: every
// PR is read in the same pass when ccs watch starts, and without it they'd
// all fall due in the same pass again, a burst of hundreds of gh calls every
// PRFullEvery.
func fullStagger(pr string) time.Duration {
	h := fnv.New32a()
	h.Write([]byte(pr))
	return time.Duration(h.Sum32()%uint32(PRFullEvery/time.Second)) * time.Second
}

// prSettled: what the search shows hasn't changed since old was read, and old
// isn't waiting on anything a pass needs to see, so old can stand in for it.
//
// A streamed PR (its Event Stream open since it was last read,
// Streamer.streamed) is told of new pushes, finished check suites, reviews,
// conflicts and state changes, so it is read in full only every
// StreamFullEvery (plus its stagger), and checks still running count as
// settled. Not if it has commit statuses, which no event covers: it is
// polled as without --streams.
func prSettled(old *WatchedPR, p WatchedPR, now time.Time, streamed bool) bool {
	if old == nil || old.State != "open" || old.Head == "" || p.UpdatedAt == "" || p.UpdatedAt != old.UpdatedAt {
		return false
	}
	if p.Draft != old.ListedDraft { // converted to draft or back since the read
		return false
	}
	if old.Review == "required" && old.Threads != nil && old.ReviewDecision == "" && len(old.StaleBy) == 0 {
		return false // an older ccs's record: it didn't tell no review from one required
	}
	streamed = streamed && !old.HasStatuses
	every := PRFullEvery
	if streamed {
		every = StreamFullEvery
	}
	if now.Sub(old.FullAt) >= every+fullStagger(p.URL) {
		return false
	}
	switch old.Checks {
	case "failing":
		return true
	case "pending": // a check suite finishing is an event
		return streamed
	case "success": // a draft's threads are never counted, so it can't wait for them
		return old.Threads != nil || old.Draft
	case "none": // no checks, and none have come since the last push
		at, err := time.Parse(time.RFC3339, p.UpdatedAt)
		return err == nil && now.Sub(at) >= noChecksGrace
	}
	return false
}

// prDetailsPass is prDetailsAll for one pass, reading only the PRs that aren't
// settled; the rest keep what old says, with the search's title. A quick
// pass reads only the PRs its events named, whatever else is due.
func prDetailsPass(open []WatchedPR, old map[string]*WatchedPR, now time.Time, o passOpts) []*WatchedPR {
	details := make([]*WatchedPR, len(open))
	var read []WatchedPR
	var at []int
	var skipped []*WatchedPR
	for i, p := range open {
		was := old[p.URL]
		var skip bool
		switch {
		case o.catchUp: // every PR is read, so it can be caught up on
		case o.quick != nil:
			skip = was != nil && !o.reads(p.URL)
		default:
			skip = was != nil && prSettled(was, p, now, o.streams.streamed(p.URL, was.FullAt))
		}
		if skip {
			n := *was
			// Draft stays the pull's: the search's can lag it.
			n.Title = p.Title
			n.conflictsUnknown, n.threadsUnknown, n.queueUnknown = true, true, true // the last answers stand
			details[i] = &n
			skipped = append(skipped, &n)
			continue
		}
		read, at = append(read, p), append(at, i)
	}
	if o.quick == nil {
		refreshQueues(skipped)
	}
	// A quick pass reads of a PR only what its events named (partial),
	// from its last record; only a full read moves FullAt, so the full read
	// every StreamFullEvery still comes: the reconciliation that catches
	// anything an event missed.
	partial := func(p WatchedPR) (readParts, *WatchedPR) {
		was := old[p.URL]
		if o.quick == nil || o.catchUp || was == nil || was.State != "open" {
			return partAll, nil
		}
		parts, ok := o.parts[p.URL]
		if !ok || parts == 0 || parts == partAll {
			return partAll, nil
		}
		return parts, was
	}
	for j, d := range prDetailsWith(read, func(p WatchedPR) (*WatchedPR, error) {
		parts, was := partial(p)
		if was == nil {
			d, err := PRDetails(p)
			if d != nil {
				d.FullAt = now
			}
			return d, err
		}
		from := *was
		from.Title = p.Title
		return prRead(from, parts)
	}) {
		if d != nil {
			d.ReadAt = now
			// What the search says now, to tell a later change from lag. A
			// quick pass doesn't search: its PRs are old records.
			if was := old[read[j].URL]; o.quick != nil && was != nil {
				d.ListedDraft = was.ListedDraft
			} else {
				d.ListedDraft = read[j].Draft
			}
		}
		details[at[j]] = d
	}
	return details
}

// readAt is when the watcher last learned anything of p: ReadAt, or for a
// record from before it was kept, its last full read.
func (p *WatchedPR) readAt() time.Time {
	if p.ReadAt.After(p.FullAt) {
		return p.ReadAt
	}
	return p.FullAt
}

// prEndState is "merged", "closed" or "open" for a PR the open search no
// longer lists.
func prEndState(p *WatchedPR) (string, error) {
	s, _, err := prEnd(p)
	return s, err
}

// prEnd is prEndState with when it merged.
func prEnd(p *WatchedPR) (ended, mergedAt string, err error) {
	var pr struct {
		State    string `json:"state"`
		MergedAt string `json:"merged_at"`
	}
	if err := ghJSON(&pr, fmt.Sprintf("repos/%s/pulls/%d", p.Repo, p.Number)); err != nil {
		return "", "", err
	}
	switch {
	case pr.MergedAt != "":
		return "merged", pr.MergedAt, nil
	case pr.State == "closed":
		return "closed", "", nil
	}
	return "open", "", nil
}

func ghJSON(v any, path string) error {
	out, err := ghGet(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(out, v)
}

// The PR owner registry: a session runs `ccs claim <PR>` for each PR it
// owns, and `ccs prs` lists the author's open PRs with their owner, flagging
// PRs nobody owns; each has one owner (claimowner.go). Claims of merged or
// closed PRs, and of sessions no longer running, are dropped on every read.

// PRClaim is one session's claim on a PR.
type PRClaim struct {
	Session   string    `json:"session"`          // Claude Code session id, or a Codex thread id
	Kind      string    `json:"kind,omitempty"`   // "codex" for a Codex session, else Claude Code
	Thread    string    `json:"thread,omitempty"` // a Codex session's thread id
	Name      string    `json:"name"`             // the session's name when it claimed
	PID       int       `json:"pid"`              // its claude process
	ProcStart string    `json:"proc_start"`       // that process's start, as its session file says: a recycled pid isn't it
	ClaimedAt time.Time `json:"claimed_at"`
	Notify    bool      `json:"notify,omitempty"` // reserved: the session asks to be told of its PR's failures
	Auto      bool      `json:"auto,omitempty"`   // ccs watch claimed it for the session that opened the PR
}

// ClaimsFile is claimsPath: each PR's claims, in the order they were made.
type ClaimsFile struct {
	Claims map[string][]PRClaim `json:"claims"`
	// Checked is when each claimed PR outside the watcher's state was last
	// asked about, so every session's status line shares one check.
	Checked map[string]time.Time `json:"checked,omitempty"`
	// Released is the sessions that gave each PR up (ccs claim --release), so
	// ccs watch doesn't claim it for them again.
	Released map[string][]string `json:"released,omitempty"`
	// Threads is each Slack thread's claims (threads.go), keyed
	// slack:<channel id>/<thread ts>.
	Threads map[string][]PRClaim `json:"threads,omitempty"`
}

// AutoClaim: ccs watch claims a PR for the live session that opened it.
// --no-auto-claim turns it off.
var AutoClaim = true

// claimOpeners claims each open PR nobody live owns for the session that
// opened it, when that session is running and hasn't released it, and returns
// a claimed event for each. Only Claude Code sessions: the transcripts read
// for who opened what are theirs.
func claimOpeners(st *PRWatchState, now time.Time) []PREvent {
	if err := CarryClaims(); err != nil { // a restarted session's own come first
		state.LogActivity("pr watch: couldn't carry a restarted session's claims over: %v", err)
	}
	restarting := heldPRs(now)
	want := map[string]PRClaim{}
	var live map[int]PRClaim
	for u, p := range st.PRs {
		if p.State != "open" || p.OpenedBy == nil || restarting[u] {
			continue
		}
		if live == nil {
			live = LiveByPID()
		}
		owner := p.OpenedBy.Session
		parentName := ""
		if p.Origin == OriginCloud { // a cloud session runs nowhere here: its parent owns its PRs
			c, ok := sessions.CloudByID(owner)
			if !ok || c.Parent == "" && c.ParentID == "" {
				continue
			}
			owner, parentName = c.ParentID, c.Parent
		}
		found := false
		for _, s := range live {
			if s.Session == owner {
				want[u], found = s, true
			}
		}
		for _, s := range live { // by name too: a /clear gives the parent a new id
			if !found && parentName != "" && s.Name == parentName {
				want[u] = s
			}
		}
	}
	released := len(LoadClaims().Released) > 0
	if len(want) == 0 && !released {
		return nil
	}
	var events []PREvent
	err := WithClaims(func(c *ClaimsFile) bool {
		changed := false
		for u := range c.Released { // a release lasts while its PR is open
			if p := st.PRs[u]; p != nil && p.State != "open" { // not one this watch doesn't cover
				delete(c.Released, u)
				changed = true
			}
		}
		for u, me := range want {
			owned := slices.ContainsFunc(c.Claims[u], func(x PRClaim) bool { return claimLive(x, live) })
			if owned || slices.Contains(c.Released[u], me.Session) {
				continue
			}
			me.ClaimedAt, me.Auto = now, true
			c.Claims[u] = []PRClaim{me} // nobody running owns it: any dead claims go

			p := st.PRs[u]
			events = append(events, PREvent{At: now.UTC().Format(time.RFC3339), Event: "claimed", PR: u, Repo: p.Repo, Number: p.Number, Title: p.Title, Head: p.Head, Session: me.Name, SessionID: me.Session, Auto: true})
			changed = true
		}
		return changed
	})
	if err != nil {
		state.LogActivity("pr watch: couldn't claim PRs for the sessions that opened them: %v", err)
		return nil
	}
	slices.SortFunc(events, func(a, b PREvent) int { return strings.Compare(a.PR, b.PR) })
	return events
}

func ClaimsPath() string { return filepath.Join(filepath.Dir(state.SettingsPath), "claims.json") }

func claimsLockPath() string { return filepath.Join(filepath.Dir(state.SettingsPath), "claims.lock") }

// prsFresh is how old the watcher's state may be before ccs prs asks GitHub itself.
const prsFresh = 10 * time.Minute

// EndCheckEvery is how often a claimed PR outside the watcher's state is asked
// about, across all sessions: ccs prs runs per session, about once a minute.
const EndCheckEvery = 10 * time.Minute

// dueEndChecks stamps and returns the claimed PRs in urls not asked about
// within endCheckEvery. Stamping under the lock makes one caller do each check,
// and a failed check waits too, so a refused request isn't retried every run.
func dueEndChecks(urls []string, now time.Time) ([]string, error) {
	var due []string
	err := WithClaims(func(c *ClaimsFile) bool {
		for _, u := range urls {
			if _, claimed := c.Claims[u]; !claimed || now.Sub(c.Checked[u]) < EndCheckEvery {
				continue
			}
			if c.Checked == nil {
				c.Checked = map[string]time.Time{}
			}
			c.Checked[u] = now
			due = append(due, u)
		}
		return len(due) > 0
	})
	return due, err
}

var saveClaimsRecord = state.SaveRecord

// WithClaims runs f on the claims under an exclusive lock and saves them if
// f says they changed (a unique temp file, then a rename), so sessions
// claiming at once never lose each other's claims.
func WithClaims(f func(c *ClaimsFile) bool) error {
	return withClaims(f, nil)
}

// after runs under the same lock, only once any changes are on disk.
func withClaims(f func(*ClaimsFile) bool, after func() error) error {
	path := ClaimsPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	unlock, err := state.LockRecord(claimsLockPath())
	if err != nil {
		return err
	}
	defer unlock()
	c, err := readClaims()
	if state.Unreadable(err) {
		return err
	}
	if f(&c) {
		if err := saveClaimsRecord(path, c); err != nil {
			return err
		}
	}
	if after != nil {
		return after()
	}
	return nil
}

// LoadClaims reads the claims without the lock (a reader sees the old or the
// new file, never half of one).
func LoadClaims() ClaimsFile {
	c, _ := readClaims()
	return c
}

// readClaims is LoadClaims saying why the claims couldn't be read.
func readClaims() (ClaimsFile, error) {
	var c ClaimsFile
	err := state.ReadRecord(ClaimsPath(), &c)
	if c.Claims == nil {
		c.Claims = map[string][]PRClaim{}
	}
	return c, err
}

// ParentPID is pid's parent, 0 when unknown. Stubbed in tests.
var ParentPID = func(pid int) int {
	out, err := proc.RunBounded(2*time.Second, nil, "ps", "-o", "ppid=", "-p", strconv.Itoa(pid))
	if err != nil {
		return 0
	}
	p, _ := strconv.Atoi(strings.TrimSpace(string(out)))
	return p
}

// LiveByPID is each running claude session by its pid, as scanSessions
// checks them (the pid's start time matches its session file). Stubbed in tests.
var LiveByPID = func() map[int]PRClaim {
	out := map[int]PRClaim{}
	for id, s := range sessions.ScanSessions(nil) {
		out[s.PID] = PRClaim{Session: id, Name: s.Stat.Name, PID: s.PID, ProcStart: s.Start}
	}
	return out
}

// LiveAmong is LiveByPID for the given pids only (sessions.LiveAmong): what
// checking claims needs, without listing every process, since each
// session's status line runs ccs prs. Tests point it at their LiveByPID stub.
var LiveAmong = func(pids []int) map[int]PRClaim {
	out := map[int]PRClaim{}
	for id, s := range sessions.LiveAmong(pids) {
		out[s.PID] = PRClaim{Session: id, Name: s.Stat.Name, PID: s.PID, ProcStart: s.Start}
	}
	return out
}

// claimPIDs is the pids of the Claude Code sessions holding claims: the only
// ones claimLive, ownerName and OwnerOf look up.
func claimPIDs(c ClaimsFile) []int {
	var pids []int
	for _, cs := range c.Claims {
		for _, x := range cs {
			if x.Kind != transcript.KindCodex && x.Kind != transcript.KindAgy && x.PID > 0 {
				pids = append(pids, x.PID)
			}
		}
	}
	return pids
}

// callingSession is the claude session this process runs under: the first
// ancestor that is a live session's claude process.
func callingSession() (PRClaim, error) {
	if c, ok := codexSession(); ok {
		return c, nil
	}
	if c, ok := agySession(); ok {
		return c, nil
	}
	live := LiveByPID()
	pid := os.Getppid()
	for range 30 {
		if pid <= 1 {
			break
		}
		if s, ok := live[pid]; ok {
			return s, nil
		}
		pid = ParentPID(pid)
	}
	return PRClaim{}, errors.New("not run from a Claude Code, Codex or agy session: ccs claim must be run by the session that owns the PR")
}

// LiveNamed is the running sessions called name: Claude Code ones as
// LiveByPID has them, Codex ones as claims keyed by thread, and agy ones by
// conversation id. Stubbed in tests.
var LiveNamed = func(name string) []PRClaim {
	var out []PRClaim
	for id, s := range sessions.ScanSessions(nil) {
		switch {
		case s.Codex && codexName(id) == name: // CodexStat carries no name
			out = append(out, PRClaim{Session: id, Kind: "codex", Thread: id, Name: name})
		case s.Agy && sessions.AgyName(id) == name:
			out = append(out, PRClaim{Session: id, Kind: transcript.KindAgy, Name: name})
		case !s.Codex && !s.Agy && s.Stat.Name == name:
			out = append(out, PRClaim{Session: id, Name: name, PID: s.PID, ProcStart: s.Start})
		}
	}
	return out
}

// namedSession is the one running session called name.
func namedSession(name string) (PRClaim, error) {
	found := LiveNamed(name)
	switch len(found) {
	case 0:
		return PRClaim{}, fmt.Errorf("no running session named %s", name)
	case 1:
		return found[0], nil
	}
	return PRClaim{}, fmt.Errorf("%d running sessions are named %s: claim from the one that owns it", len(found), name)
}

// claimLive: the claim's session still runs in the same process (Codex:
// CodexLive; agy: AgyLive).
func claimLive(c PRClaim, live map[int]PRClaim) bool {
	if c.Kind == transcript.KindCodex {
		return sessions.CodexLive(c.Thread)
	}
	if c.Kind == transcript.KindAgy {
		return sessions.AgyLive(c.Session)
	}
	s, ok := live[c.PID]
	return ok && s.Session == c.Session && s.ProcStart == c.ProcStart
}

// ownerName is the name c's session goes by now: a /rename after the claim
// changes the session file's name, never the claim's session or pid.
func ownerName(c PRClaim, live map[int]PRClaim) string {
	if s, ok := live[c.PID]; ok && c.Kind != transcript.KindCodex && c.Kind != transcript.KindAgy && s.Session == c.Session && s.Name != "" {
		return s.Name
	}
	return c.Name
}

// Claim records (or with release, drops) the calling session's Claim on pr.
// A PR another running session owns is refused (settleClaim).
func Claim(pr string, release bool, now time.Time) (string, error) {
	return ClaimAs(pr, "", release, false, now)
}

// ClaimAs is Claim for the running session called name, or with name ""
// the calling session: claim_pr, which an orchestrator calls for the sessions
// it runs. The name must be one running session's. With take, a PR or thread
// another running session owns moves to it, and that session is told.
func ClaimAs(pr, name string, release, take bool, now time.Time) (string, error) {
	if err := CarryClaims(); err != nil {
		state.LogActivity("ccs claim: couldn't carry a restarted session's claims over: %v", err)
	}
	if IsThreadRef(pr) {
		return claimThread(pr, name, release, take, now)
	}
	if !transcript.PRURL.MatchString(pr) {
		return "", fmt.Errorf("not a GitHub PR address or a Slack thread: %s", pr)
	}
	var me PRClaim
	var err error
	if name == "" {
		me, err = callingSession()
	} else {
		me, err = namedSession(name)
	}
	if err != nil {
		return "", err
	}
	var msg string
	var took *taken
	var refused error // the claim isn't this session's to make
	fresh := false    // a claim this session didn't have
	err = WithClaims(func(c *ClaimsFile) bool {
		mine := func(x PRClaim) bool { return x.Session == me.Session }
		has := slices.ContainsFunc(c.Claims[pr], mine)
		if release {
			if !has {
				msg = fmt.Sprintf("%s hadn't claimed %s", me.Name, pr)
				return false
			}
			c.Claims[pr] = slices.DeleteFunc(slices.Clone(c.Claims[pr]), mine)
			if len(c.Claims[pr]) == 0 {
				delete(c.Claims, pr)
			}
			if !slices.Contains(c.Released[pr], me.Session) { // so ccs watch doesn't claim it back
				if c.Released == nil {
					c.Released = map[string][]string{}
				}
				c.Released[pr] = append(c.Released[pr], me.Session)
			}
			msg = fmt.Sprintf("%s released %s", me.Name, pr)
			return true
		}
		me.ClaimedAt = now
		kept, t, serr := settleClaim(pr, c.Claims[pr], me, take, LiveAmong(claimPIDsOf(c.Claims[pr])))
		if serr != nil {
			refused = serr
			return false
		}
		c.Claims[pr], took, fresh = kept, t, !has
		if rel := slices.DeleteFunc(slices.Clone(c.Released[pr]), func(s string) bool { return s == me.Session }); len(rel) == 0 {
			delete(c.Released, pr)
		} else {
			c.Released[pr] = rel
		}
		msg = fmt.Sprintf("%s owns %s", me.Name, pr)
		return true
	})
	if err = errors.Join(err, refused); err != nil {
		return "", err
	}
	msg += noticeTaken(took, me)
	if me.Kind != transcript.KindCodex && me.Kind != transcript.KindAgy {
		logStatusLines(me.Session, now) // its status line shows the change at once
	}
	if fresh {
		// Said in the events too, so whoever follows them (an orchestrator) knows
		// the owner without being told by the session.
		e := PREvent{At: now.UTC().Format(time.RFC3339), Event: "claimed", PR: pr, Session: me.Name, SessionID: cmp.Or(me.Thread, me.Session)}
		if took != nil {
			e.TakenFrom = took.name
		}
		if m := transcript.PRURL.FindStringSubmatch(pr); m != nil {
			e.Repo = m[1] + "/" + m[2]
			e.Number, _ = strconv.Atoi(m[3])
		}
		if werr := appendEventLines([]any{e}); werr != nil {
			state.LogActivity("ccs claim: couldn't record the claim in %s: %v", PREventsPath(), werr)
		}
	}
	return msg, err
}

// PRRow is one line of ccs prs.
type PRRow struct {
	PR     string   `json:"pr"`
	Repo   string   `json:"repo"`
	Number int      `json:"number"`
	Title  string   `json:"title"`
	Owners []string `json:"owners"` // names of the live sessions claiming it
	// OwnersDetail is the same owners with their kind ("claude" or "codex")
	// and id (the Claude Code session id, or the Codex thread id).
	OwnersDetail []PROwner `json:"owners_detail,omitempty"`
	Head         string    `json:"head,omitempty"` // head commit SHA
	// NeedsReview: awaiting review now (watchedPR.needsReview, as the
	// needs_review event); from a fresh fetch, the same pass data.
	NeedsReview bool   `json:"needs_review"`
	Group       string `json:"group"`  // ready, needs_you, waiting
	Status      string `json:"status"` // why, as the list says it
	Unowned     bool   `json:"unowned,omitempty"`
	// OpenedBy is the local session whose gh pr create opened it, and Origin
	// what ccs watch knows of where it came from (local, not_local, or
	// nothing for a PR from before it looked), so an unowned PR says whether
	// a session here should own it.
	OpenedBy *PRActor `json:"opened_by,omitempty"`
	Origin   string   `json:"origin,omitempty"`
	// OpenerRunning: nobody claims it, but the session that opened it (a
	// cloud session's parent) was running when the list was made (markOpeners).
	OpenerRunning bool `json:"opener_running,omitempty"`
	// BlockedBy is the PRs it must merge after (ccs depends) that haven't
	// merged, and WaitsOnClosed those of them closed without merging.
	BlockedBy     []string `json:"blocked_by,omitempty"`
	WaitsOnClosed []string `json:"waits_on_closed,omitempty"`
	// OptionalFailing (triage only, OpenPRsByOwner): its failing checks
	// when none of them is required by its base branch, so Group and Status
	// are where its required checks put it.
	OptionalFailing []string `json:"optional_failing,omitempty"`
	// CreatedAt is when it was opened (GitHub's createdAt), when known.
	CreatedAt string `json:"created_at,omitempty"`
	// Outside: the all-PRs list's row for a PR in a repo ccs watch's
	// --owner leaves out, from the author-wide search: no checks, reviews or
	// mergeability until something looks it up.
	Outside bool `json:"outside,omitempty"`
	// Info is the same record as the list's PRInfo (ccs prs's lists only),
	// so the PR screen (^G) shows and acts on it without asking GitHub.
	Info PRInfo `json:"-"`
}

// MergedRow is one line of ccs prs --merged: a PR ccs watch saw merge, and how.
type MergedRow struct {
	PR       string   `json:"pr"`
	Repo     string   `json:"repo"`
	Number   int      `json:"number"`
	Title    string   `json:"title"`
	MergedAt string   `json:"merged_at,omitempty"`
	Merge    string   `json:"merge,omitempty"` // local, auto_merge, not_local; "" when ccs wasn't watching
	MergedBy *PRActor `json:"merged_by,omitempty"`
	OpenedBy *PRActor `json:"opened_by,omitempty"`
}

// MergedList is the PRs the watcher's state saw merge (it keeps them
// mergedKeep), newest first.
func MergedList() []MergedRow {
	st, _ := LoadPRWatchState()
	rows := []MergedRow{}
	for u, p := range st.PRs {
		if p.State == "merged" {
			rows = append(rows, MergedRow{PR: u, Repo: p.Repo, Number: p.Number, Title: p.Title, MergedAt: cmp.Or(p.MergedAt, p.Ended), Merge: p.Merge, MergedBy: p.MergedBy, OpenedBy: p.OpenedBy})
		}
	}
	slices.SortFunc(rows, func(a, b MergedRow) int {
		return cmp.Or(strings.Compare(b.MergedAt, a.MergedAt), strings.Compare(a.PR, b.PR))
	})
	return rows
}

// how says a merge in words.
func (r MergedRow) how() string {
	who := ""
	if r.MergedBy != nil {
		who = cmp.Or(r.MergedBy.Name, r.MergedBy.Session)
	}
	switch r.Merge {
	case MergeLocal:
		if r.MergedBy != nil && r.MergedBy.Inferred {
			return "merged by " + who + " (inferred: a script or loop)"
		}
		return "merged by " + who
	case MergeAuto:
		return "auto-merge, turned on by " + who
	case MergeNotLocal:
		return "not merged by a local session"
	}
	return "merged before ccs watch could tell how"
}

// mergedText is ccs prs --merged for people.
func mergedText(rows []MergedRow) string {
	if len(rows) == 0 {
		return "ccs watch has seen no PR merge in the last week\n"
	}
	var b strings.Builder
	for _, r := range rows {
		when := r.MergedAt
		if t := parseTime(r.MergedAt); !t.IsZero() {
			when = t.Local().Format("Jan 2 15:04")
		}
		fmt.Fprintf(&b, "● %s#%d  %s  %s  %s\n   %s\n", r.Repo[strings.LastIndex(r.Repo, "/")+1:], r.Number, when, r.how(), r.Title, r.PR)
	}
	return b.String()
}

// PROwner is one live session claiming a PR.
type PROwner struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Session string `json:"session"`
}

// OwnerOf is c as a prOwner: a Codex claim's id is its thread, an agy claim's
// is its conversation id.
func OwnerOf(c PRClaim, live map[int]PRClaim) PROwner {
	o := PROwner{Name: ownerName(c, live), Kind: "claude", Session: c.Session}
	switch c.Kind {
	case transcript.KindCodex:
		o.Kind = transcript.KindCodex
		if c.Thread != "" {
			o.Session = c.Thread
		}
	case transcript.KindAgy:
		o.Kind = transcript.KindAgy
	}
	return o
}

// OwnedBy keeps the PRs the session of that kind ("claude": its session
// id; "codex": its thread id) claims; a claim of the other kind never matches.
func (r PRsReport) OwnedBy(kind, id string) PRsReport {
	out := r
	out.PRs = nil
	for _, p := range r.PRs {
		if slices.ContainsFunc(p.OwnersDetail, func(o PROwner) bool { return o.Kind == kind && o.Session == id }) {
			out.PRs = append(out.PRs, p)
		}
	}
	return out
}

// sessionLine is --statusline for one session: its PRs by group, "PRs ✓1
// ✗1 2" (ready, needing you, waiting), empty when it claims none.
func (r PRsReport) sessionLine() string {
	n := map[string]int{}
	for _, p := range r.PRs {
		n[p.Group]++
	}
	var parts []string
	if n["ready"] > 0 {
		parts = append(parts, fmt.Sprintf("✓%d", n["ready"]))
	}
	if n["needs_you"] > 0 {
		parts = append(parts, fmt.Sprintf("✗%d", n["needs_you"]))
	}
	if n["waiting"] > 0 {
		parts = append(parts, fmt.Sprint(n["waiting"]))
	}
	if len(parts) == 0 {
		return ""
	}
	s := "PRs " + strings.Join(parts, " ")
	if r.Stale {
		s += " (stale)"
	}
	return s
}

// PRsReport is ccs prs: the author's open PRs and how fresh the answer is.
type PRsReport struct {
	Updated time.Time `json:"updated"` // when GitHub was last asked
	Stale   bool      `json:"stale,omitempty"`
	PRs     []PRRow   `json:"prs"`
}

// status is the PR's group and why, by the list's rules (PRInfo.Status): a
// failed check its base requires needs you. When every failing one is
// optional, the PR stands where its required checks put it, with the
// optional failures named after.
func (p *WatchedPR) status() (int, string) {
	if p.DetailsFailed && p.readAt().IsZero() {
		return PRWaiting, "details unavailable"
	}
	if p.onlyOptionalFailing() {
		g, why := p.requiredOnly().status()
		return g, withOptional(why, p.Optional)
	}
	switch {
	case p.Draft:
		return PRWaiting, "draft"
	case p.QueueStuck:
		return PRFix, QueueStuck
	case p.Queued:
		return PRWaiting, QueuedToMerge
	case p.Conflicts || p.MergeState == "DIRTY":
		return PRFix, "conflicts"
	case p.Checks == "failing":
		return PRFix, "checks failing: " + strings.Join(p.Failing, ", ")
	case p.Threads != nil && len(p.Unanswered) > 0:
		return PRFix, threadsText(*p.Threads, len(p.Unanswered))
	case p.Review == "changes_requested":
		return PRFix, "changes requested"
	case len(p.openBlocked()) > 0 && p.AutoMerge:
		why := "auto-merge is on, but it must merge after " + prNames(p.openBlocked())
		if len(p.ClosedAfter) > 0 {
			why += "; " + closedText(p.ClosedAfter)
		}
		return PRFix, why
	case len(p.BlockedBy) > 0:
		return PRWaiting, blockedText(p.BlockedBy, p.ClosedAfter)
	case p.Checks == "pending":
		return PRWaiting, "checks running"
	case p.Threads != nil && *p.Threads > 0: // all answered: the reviewer's to resolve, never ready meanwhile
		return PRWaiting, threadsText(*p.Threads, 0)
	case p.Dequeued != "":
		return PRFix, LeftQueue + ": " + p.Dequeued
	case p.MergeState == "BEHIND":
		return PRFix, "behind its base"
	case p.MergeState == "BLOCKED" && (p.Review == "approved" || p.Review == ReviewNotRequired):
		return PRWaiting, "blocked"
	case p.AutoMerge && (p.Review == "approved" || p.Review == ReviewNotRequired && p.mergeable()):
		return PRWaiting, SetToAutoMerge
	case p.Review == "approved", p.Review == ReviewNotRequired && p.mergeable():
		if p.DetailsFailed {
			return PRWaiting, "details unavailable"
		}
		if p.ReviewFailed {
			return PRWaiting, "review status unavailable"
		}
		return PRReady, "ready to merge"
	case len(p.StaleBy) > 0:
		return PRWaiting, StaleApproval
	case p.Review == ReviewNotRequired: // nobody has to review it, but GitHub won't merge it: say why, as PRInfo.Status does
		return PRWaiting, "github is checking it"
	}
	return PRWaiting, "review required"
}

var groupNames = map[int]string{PRReady: "ready", PRFix: "needs_you", PRWaiting: "waiting"}

// rowRank is where ccs prs lists a row: needs you, ready, then waiting with
// review required first and drafts last (OrderRank's order within waiting).
func rowRank(r PRRow) int {
	switch r.Group {
	case "needs_you":
		return 0
	case "ready":
		return 1
	}
	return OrderRank(PRWaiting, r.Status)
}

// FetchOpenPRs asks GitHub for the author's open PRs. Only a complete
// answer can replace the last good shared snapshot. Stubbed in tests.
var FetchOpenPRs = func(author, owner string) (map[string]*WatchedPR, error) {
	open, err := searchOpenPRs(author, owner)
	if err != nil {
		return nil, err
	}
	open, details := dropEnded(open, prDetailsAll(open), false)
	out := map[string]*WatchedPR{}
	for _, d := range details {
		// REST approvals alone cannot tell us whether another review
		// is required. Drafts and pending checks skip this lookup.
		if d != nil && !(d.threadsCountable() && d.threadsUnknown) {
			out[d.URL] = d
		}
	}
	// Preserve the specific backoff notices when GitHub gave us one.
	if len(out) < len(open) {
		if until, ok := limitedUntil("core", time.Now()); ok {
			return nil, &RateLimitedError{Resource: "core", Until: until}
		}
	}
	// Likewise when GraphQL was limited: the threads went uncounted.
	if until, ok := limitedUntil("graphql", time.Now()); ok {
		return nil, &RateLimitedError{Resource: "graphql", Until: until}
	}
	if len(out) < len(open) {
		return nil, fmt.Errorf("GitHub returned incomplete details for %d of %d open PRs", len(open)-len(out), len(open))
	}
	return out, nil
}

// watchTrust is how stale a running watcher's state may be and still stand
// for ccs prs: past an hour (and the rate limit's reset) a pass should have
// landed, so the "running" pid is more likely a recycled one.
const watchTrust = 75 * time.Minute

// PRWatchRunning says a ccs watch is running: the pid LockPRWatch wrote is
// alive and still that process (watchPID). Never by taking the lock, which would make a ccs watch starting at
// that moment think another runs. Stubbed in tests.
var PRWatchRunning = func() bool { return watchPID() != 0 }

// prsFetch is the last time ccs prs asked GitHub itself, shared by every
// ccs process (prsFetchPath): Tried is when it last tried, and Updated and
// PRs what the last success found.
type prsFetch struct {
	Author  string                `json:"author"`
	Owner   string                `json:"owner"`
	Tried   time.Time             `json:"tried"`
	Updated time.Time             `json:"updated"`
	PRs     map[string]*WatchedPR `json:"prs"`
}

func prsFetchPath() string { return filepath.Join(filepath.Dir(state.SettingsPath), "prs-fetch.json") }
func prsFetchLock() string { return filepath.Join(filepath.Dir(state.SettingsPath), "prs-fetch.lock") }

func loadPRsFetch(author, owner string) (prsFetch, bool) {
	var f prsFetch
	b, err := os.ReadFile(prsFetchPath())
	if err != nil || json.Unmarshal(b, &f) != nil || f.Author != author || !sameOwners(f.Owner, owner) {
		return prsFetch{}, false
	}
	return f, true
}

// sharedFetch is FetchOpenPRs for ccs prs without ccs watch: across every
// ccs process, at most one try each prsFresh, successful or not, and only
// one at a time; the rest use what the last success found. err when there's
// nothing to use.
func sharedFetch(author, owner string, now time.Time) (prsFetch, error) {
	usable := func(f prsFetch, ok bool) (prsFetch, error) {
		if ok && f.PRs != nil {
			return f, nil
		}
		return f, fmt.Errorf("another ccs asked GitHub at %s, with no answer to use yet", f.Tried.Format(time.RFC3339))
	}
	f, ok := loadPRsFetch(author, owner)
	if ok && now.Sub(f.Tried) < prsFresh {
		return usable(f, ok)
	}
	if err := os.MkdirAll(filepath.Dir(prsFetchLock()), 0o700); err != nil {
		return f, err
	}
	lock, err := os.OpenFile(prsFetchLock(), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return f, err
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return usable(f, ok) // another ccs is asking right now
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	if f, ok = loadPRsFetch(author, owner); ok && now.Sub(f.Tried) < prsFresh {
		return usable(f, ok) // it answered while this one waited for the lock
	}
	if !ok {
		f = prsFetch{Author: author, Owner: owner}
	}
	f.Tried = now
	if err := WriteJSON(prsFetchPath(), f); err != nil { // the try counts even if this process dies in it
		return f, err
	}
	prs, err := FetchOpenPRs(author, owner)
	if err != nil {
		if f.PRs != nil {
			logUnlessOut(err, "ccs prs: using GitHub's answer from %s: %v", f.Updated.Format(time.RFC3339), err)
			return f, nil
		}
		return f, err
	}
	settleAsides(prs, now, false)
	f.Updated, f.PRs = now, prs
	if err := WriteJSON(prsFetchPath(), f); err != nil {
		state.LogActivity("ccs prs: couldn't save GitHub's answer: %v", err)
	}
	return f, nil
}

// EndState is prEndState for a claimed PR the open list doesn't have. Stubbed in tests.
var EndState = func(pr string) (string, error) {
	p := transcript.PRURL.FindStringSubmatch(pr)
	n, _ := strconv.Atoi(p[3])
	return prEndState(&WatchedPR{Repo: p[1] + "/" + p[2], Number: n})
}

// PRsList builds ccs prs. With offline, it never asks GitHub: the watcher's
// state however old (Stale says so), and claims are pruned only of ended
// sessions and of PRs the state knows merged or closed.
func PRsList(author, owner string, offline bool, now time.Time) (PRsReport, error) {
	st, ok := LoadPRWatchState()
	ok = ok && st.Author == author && sameOwners(st.Owner, owner)
	var rep PRsReport
	open := map[string]*WatchedPR{}
	ended := map[string]bool{}
	fromState := func(s PRWatchState) {
		rep.Updated, rep.Stale = s.Updated, now.Sub(s.Updated) >= prsFresh
		open, ended = map[string]*WatchedPR{}, map[string]bool{}
		for u, p := range s.PRs {
			if p.State == "open" {
				open[u] = p
			} else if p.State == "merged" {
				ended[u] = true
			}
		}
	}
	switch {
	case ok && (offline || now.Sub(st.Updated) < prsFresh):
		fromState(st)
	case offline:
		return rep, nil
	default:
		// Every session's status line and MCP server runs ccs prs, so a
		// stale state must not send each of them to GitHub: they share
		// one fetch (sharedFetch). While ccs watch runs, its next pass
		// refreshes the state; asking GitHub here too only doubles the
		// calls, and while its passes fail on the rate limit, keeps the
		// limit spent.
		if ok && now.Sub(st.Updated) < watchTrust && PRWatchRunning() {
			fromState(st)
			break
		}
		fetched, err := sharedFetch(author, owner, now)
		if err != nil {
			if !ok {
				return rep, err
			}
			logUnlessOut(err, "ccs prs: using ccs watch's state from %s: %v", st.Updated.Format(time.RFC3339), err)
			fromState(st)
			break
		}
		if ok && !st.Updated.Before(fetched.Updated) { // the watcher's is newer
			fromState(st)
			break
		}
		open, rep.Updated, rep.Stale = fetched.PRs, fetched.Updated, now.Sub(fetched.Updated) >= prsFresh
		for u, p := range open { // who opened it is the watcher's to know
			if s := st.PRs[u]; s != nil {
				p.OpenedBy, p.Origin = s.OpenedBy, s.Origin
			}
		}
	}
	// Merge order as declared now, not as of the watcher's last pass: a
	// dependency made a moment ago already holds its PR. On copies, so the
	// saved state's own records aren't changed.
	// A running ccs watch judges prerequisites itself: no session asks too.
	watching := !offline && PRWatchRunning()
	if deps := LoadDepends(); len(deps.Depends) > 0 {
		for u, p := range open {
			c := *p
			c.BlockedBy, c.ClosedAfter = listBlocked(u, deps, st, !offline && !watching)
			open[u] = &c
		}
	}

	claims := LoadClaims()
	live := LiveAmong(claimPIDs(claims))
	// A claimed PR not open in the list has ended, or isn't the author's:
	// ask, at most every endCheckEvery (online only), so ended ones are dropped.
	// One already known merged (pr-known.json, lookupPRs's order) needs no asking.
	if !offline {
		known := loadKnownPRs()
		var unknown []string
		for u := range claims.Claims {
			if open[u] == nil && !ended[u] {
				if k, ok := known[u]; ok && k.Info.State == "MERGED" {
					ended[u] = true
					continue
				}
				unknown = append(unknown, u)
			}
		}
		due, err := dueEndChecks(unknown, now)
		if err != nil {
			state.LogActivity("ccs prs: couldn't record PR checks: %v", err)
		}
		for _, u := range due {
			if s, err := EndState(u); err == nil && s != "open" {
				ended[u] = true
			}
		}
	}
	type extras struct {
		kept    string
		dropped []string
	}
	extraOwners := map[string]extras{} // live owners past the first, logged once the locked prune saved
	examined := maps.Clone(claims.Claims)
	prune := func(c *ClaimsFile) bool {
		changed := false
		for u := range c.Released {
			if ended[u] {
				delete(c.Released, u)
				changed = true
			}
		}
		for u, cs := range c.Claims {
			// The locked reread can include owners absent from the process scan.
			if !slices.Equal(cs, examined[u]) {
				continue
			}
			kept, extra := soleOwner(cs, live, func(x PRClaim) bool { return !claimLive(x, live) })
			if len(extra) > 0 && !ended[u] {
				extraOwners[u] = extras{ownerName(kept[0], live), extra}
			}
			for i := range kept {
				if n := ownerName(kept[i], live); n != kept[i].Name {
					kept[i].Name = n // renamed since it claimed
					changed = true
				}
			}
			if ended[u] || len(kept) == 0 {
				delete(c.Claims, u)
				delete(c.Checked, u)
				changed = true
			} else if changed || len(kept) != len(cs) {
				c.Claims[u] = kept
				changed = true
			}
		}
		return changed
	}
	if prune(&claims) {
		clear(extraOwners)
		if err := WithClaims(prune); err != nil {
			state.LogActivity("ccs prs: couldn't prune claims: %v", err)
		} else {
			for u, x := range extraOwners {
				logExtraOwners(u, x.kept, x.dropped)
			}
		}
	}

	appendBoardRows(&rep, open, claims, live)
	return rep, nil
}

// SavedBoard reads one watcher snapshot without searching, checking ends
// or pruning claims. Ended PRs still matter to the session list.
func SavedBoard() (Board, map[string]PRInfo, bool) {
	st, ok := LoadPRWatchState()
	if !ok {
		return Board{}, nil, false
	}
	b := Board{Watching: PRWatchRunning()}
	b.Updated = st.Updated
	open := map[string]*WatchedPR{}
	ended := map[string]PRInfo{}
	deps := LoadDepends()
	for u, p := range st.PRs {
		if p == nil {
			continue
		}
		switch p.State {
		case "open":
			c := *p
			if len(deps.Depends) > 0 {
				c.BlockedBy, c.ClosedAfter = listBlocked(u, deps, st, false)
			}
			open[u] = &c
		case "merged", "closed":
			info := watchedInfo(p)
			info.Read = cmp.Or(info.Read, st.Updated)
			ended[u] = info
		}
	}
	claims := LoadClaims()
	appendBoardRows(&b.PRsReport, open, claims, LiveAmong(claimPIDs(claims)))
	markOpeners(b.PRs)
	return b, ended, true
}

func appendBoardRows(rep *PRsReport, open map[string]*WatchedPR, claims ClaimsFile, live map[int]PRClaim) {
	for u, p := range open {
		g, why := p.status()
		if p.DetailsFailed {
			rep.Stale = true
			if at := p.readAt(); !at.IsZero() {
				why += " · as of " + at.Local().Format("15:04")
			}
		}
		row := PRRow{PR: u, Repo: p.Repo, Number: p.Number, Title: p.Title, Head: p.Head, NeedsReview: p.NeedsReview(), Group: groupNames[g], Status: why, OpenedBy: p.OpenedBy, Origin: p.Origin, BlockedBy: p.BlockedBy, WaitsOnClosed: p.ClosedAfter, CreatedAt: p.CreatedAt}
		if p.onlyOptionalFailing() {
			row.OptionalFailing = p.Optional
		}
		row.Info = watchedInfo(p)
		row.Info.BlockedBy, row.Info.ClosedAfter = p.BlockedBy, p.ClosedAfter
		row.Info.Read = cmp.Or(row.Info.Read, rep.Updated) // a shared fetch's record says no read time of its own
		for _, c := range claims.Claims[u] {
			o := OwnerOf(c, live)
			row.Owners = append(row.Owners, o.Name)
			row.OwnersDetail = append(row.OwnersDetail, o)
		}
		row.Unowned = len(row.Owners) == 0
		rep.PRs = append(rep.PRs, row)
	}
	slices.SortFunc(rep.PRs, byRank)
}

// byRank is ccs prs's order.
func byRank(a, b PRRow) int {
	return cmp.Or(rowRank(a)-rowRank(b), strings.Compare(a.PR, b.PR))
}

// OwnerKey is how OpenPRsByOwner keys an owner: its kind ("claude" or
// "codex") and id (a Claude Code session id, or a Codex thread).
func OwnerKey(kind, id string) string { return kind + " " + id }

// OpenPRsByOwner is each claimant's open PRs, by OwnerKey, from ccs watch's
// saved state (ccs prs's shared fetch when that is newer) and the claims as
// they stand: read only, with no network and no pruning, so a caller
// holding its own snapshot of the live sessions (triage) can't lose a claim
// to a second scan that missed one. ok is false with neither saved. Each
// owner's PRs are sorted by address.
func OpenPRsByOwner() (map[string][]PRRow, bool) {
	st, ok := LoadPRWatchState()
	prs := st.PRs
	// ccs prs's shared fetch when it is newer, or the only answer: the
	// lookup order every PR reader shares (lookupPRs), still read only.
	if f, fok := cachedFetch(); fok && (!ok || f.Updated.After(st.Updated) && f.Author == st.Author && sameOwners(f.Owner, st.Owner)) {
		prs, ok = f.PRs, true
	}
	if !ok {
		return nil, false
	}
	deps := LoadDepends()
	claims := LoadClaims()
	out := map[string][]PRRow{}
	for u, p := range prs {
		if p.State != "open" || len(claims.Claims[u]) == 0 {
			continue
		}
		c := *p
		if deps.Depends[u] != nil {
			c.BlockedBy, c.ClosedAfter = listBlocked(u, deps, st, false)
		}
		g, why := c.status()
		row := PRRow{PR: u, Repo: c.Repo, Number: c.Number, Title: c.Title, Head: c.Head, NeedsReview: c.NeedsReview(), Group: groupNames[g], Status: why, BlockedBy: c.BlockedBy, WaitsOnClosed: c.ClosedAfter}
		if c.onlyOptionalFailing() {
			row.OptionalFailing = c.Optional
		}
		for _, cl := range claims.Claims[u] {
			o := OwnerOf(cl, nil)
			k := OwnerKey(o.Kind, o.Session)
			if !slices.ContainsFunc(out[k], func(r PRRow) bool { return r.PR == u }) {
				out[k] = append(out[k], row)
			}
		}
	}
	for _, rows := range out {
		slices.SortFunc(rows, func(a, b PRRow) int { return strings.Compare(a.PR, b.PR) })
	}
	return out, true
}

// SavedPRs is where each of urls stands by ccs watch's saved state alone,
// with no network: an open PR's Group and Status by the list's rules
// (status, optional failures named after it, its merge order applied
// as ccs prs applies it offline), "draft" for a draft, "merged" or
// "closed" for one that ended, and "unknown" for one the watcher doesn't
// follow (another author's, or one it hasn't seen). ok is false with no
// saved state. Rows keep urls' order. ccs serve's session page reads it,
// so a page request never asks GitHub.
func SavedPRs(urls []string) (rows []PRRow, ok bool) {
	st, ok := LoadPRWatchState()
	if !ok {
		return nil, false
	}
	deps := LoadDepends()
	for _, u := range urls {
		row := PRRow{PR: u, Group: "unknown", Status: "not followed by ccs watch"}
		if p := st.PRs[u]; p != nil {
			row.Repo, row.Number, row.Title = p.Repo, p.Number, p.Title
			switch p.State {
			case "open":
				c := *p
				if deps.Depends[u] != nil {
					c.BlockedBy, c.ClosedAfter = listBlocked(u, deps, st, false)
				}
				g, why := c.status()
				row.Group, row.Status, row.BlockedBy = groupNames[g], why, c.BlockedBy
				if c.onlyOptionalFailing() {
					row.OptionalFailing = c.Optional
				}
				if c.Draft { // counted apart from waiting, as the list counts it
					row.Group = "draft"
				}
			case "merged", "closed":
				row.Group, row.Status = p.State, p.State
			}
		}
		rows = append(rows, row)
	}
	return rows, true
}

// StatusLine is ccs prs --statusline: counts only, "" when there's nothing.
func (r PRsReport) StatusLine() string {
	var ready, fix, unowned int
	for _, p := range r.PRs {
		switch p.Group {
		case "ready":
			ready++
		case "needs_you":
			fix++
		}
		if p.Unowned {
			unowned++
		}
	}
	var parts []string
	add := func(n int, what string) {
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, what))
		}
	}
	add(ready, "ready")
	add(fix, "need you")
	add(unowned, "unowned")
	if len(parts) == 0 {
		return ""
	}
	s := "PRs " + strings.Join(parts, " · ")
	if r.Stale {
		s += " (stale)"
	}
	return s
}

// Text is ccs prs anywhere but in a terminal (Table): one line per PR with
// everything about it, then its address, needing you first.
func (r PRsReport) Text() string {
	if len(r.PRs) == 0 {
		return "no open PRs\n"
	}
	marks := map[string]string{"ready": "✓", "needs_you": "✗", "waiting": "·"}
	var b strings.Builder
	for _, p := range r.PRs {
		owner := strings.Join(p.Owners, ", ")
		switch {
		case p.Unowned && p.OpenerRunning && p.Origin == OriginCloud:
			owner = "UNCLAIMED: cloud session " + p.opener() + " opened it and its parent is running"
		case p.Unowned && p.OpenerRunning:
			owner = "UNCLAIMED: " + p.opener() + " opened it and is running"
		case p.Unowned && p.OpenedBy != nil && p.Origin == OriginCloud:
			owner = "UNOWNED: cloud session " + p.opener() + " opened it and its parent isn't running"
		case p.Unowned && p.OpenedBy != nil:
			owner = "UNOWNED: " + p.opener() + " opened it and isn't running"
		case p.Unowned && p.Origin == OriginNotLocal:
			owner = "UNOWNED: no local session opened it"
		case p.Unowned:
			owner = "UNOWNED"
		}
		repo := p.Repo[strings.LastIndex(p.Repo, "/")+1:]
		fmt.Fprintf(&b, "%s %s#%d  %s  [%s]  %s\n   %s\n", marks[p.Group], repo, p.Number, p.Status, owner, p.Title, p.PR)
	}
	if r.Stale {
		b.WriteString(r.staleNote())
	}
	return b.String()
}

// RunClaim is `ccs claim <PR URL or Slack thread> [--release]`.
func RunClaim(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("claim", flag.ContinueOnError)
	fs.SetOutput(stderr)
	release := fs.Bool("release", false, "drop this session's claim instead")
	take := fs.Bool("take", false, "take it from the running session that owns it, which is told")
	fs.Usage = func() {
		fmt.Fprintf(stderr, "Usage: ccs claim <PR URL or Slack thread> [--release | --take]\n\nRecord that the session running this command owns the PR, for ccs prs, or the\nSlack thread (slack:<channel id>/<thread ts>, or a Slack link), for ccs claims.\nEach has one owner: a claim on one another running session owns is refused,\nnaming it, unless this session is its parent or an ancestor (ccs launch,\nccs adopt) or passes --take; the claim then moves and that session is told.\nA PR's claim ends when it merges or closes; any claim ends when the session stops.\n\n")
		fs.PrintDefaults()
	}
	var urls []string
	for len(args) > 0 { // flags may come after the URL
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return 0
			}
			return 2
		}
		args = fs.Args()
		if len(args) > 0 {
			urls, args = append(urls, args[0]), args[1:]
		}
	}
	if len(urls) != 1 {
		fs.Usage()
		return 2
	}
	if *release && *take {
		fmt.Fprintln(stderr, "ccs claim: --release and --take don't go together")
		return 2
	}
	msg, err := ClaimAs(urls[0], "", *release, *take, time.Now())
	if err != nil {
		fmt.Fprintln(stderr, "ccs claim:", err)
		return 1
	}
	fmt.Fprintln(stdout, msg)
	return 0
}

// RunPRs is `ccs prs [--json] [--statusline]`.
func RunPRs(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("prs", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print JSON")
	line := fs.Bool("statusline", false, "print one short line of counts from saved state, without asking GitHub")
	offline := fs.Bool("offline", false, "list from ccs watch's saved state only, however old, never asking GitHub")
	author := fs.String("author", "", "PR author (default: the user gh is logged in as, or the running ccs watch's)")
	owner := new(string)
	fs.Var(ownersFlag{owner}, "owner", "GitHub owner (org or user) whose repos to list; repeat it or separate with commas for several; default: every owner, or the running ccs watch's")
	claudeID := fs.String("claude-session-id", "", "only the PRs this Claude Code session claims")
	codexID := fs.String("codex-session-id", "", "only the PRs this Codex session (thread id) claims")
	agyID := fs.String("agy-session-id", "", "only the PRs this agy session (conversation id) claims")
	merged := fs.Bool("merged", false, "list the PRs ccs watch saw merge in the last week instead, with the local session that merged each or turned on auto-merge")
	fs.Usage = func() {
		fmt.Fprintf(stderr, "Usage: ccs prs [flags]\n\nList the author's open PRs with the session that owns each (ccs claim, or\nccs watch for the session that opened it), flagging unowned PRs. Uses ccs watch's state when it is under %s\nold or ccs watch is running, else asks GitHub, once per that time across\nevery ccs process.\n\nA terminal gets a short row per PR, fitted to its width; piped output has the\nfull titles, statuses and addresses.\n\n", prsFresh)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *merged {
		rows := MergedList()
		if *asJSON {
			b, _ := json.MarshalIndent(rows, "", "  ")
			fmt.Fprintln(stdout, string(b))
		} else {
			fmt.Fprint(stdout, mergedText(rows))
		}
		return 0
	}
	// Defaults: the running ccs watch's author and owner (no network, for
	// --statusline and --offline), else the gh user's PRs in every owner's
	// repos.
	noNetwork := *line || *offline
	if *author == "" {
		ownerSet := false
		fs.Visit(func(f *flag.Flag) { ownerSet = ownerSet || f.Name == "owner" })
		if st, ok := LoadPRWatchState(); ok && (!ownerSet || sameOwners(st.Owner, *owner)) {
			*author, *owner = st.Author, OwnerSet(st.Owner)
		} else if *line {
			return 0 // nothing saved to count, and no network
		} else if !*offline { // offline with nothing saved: an empty list, never asking gh who you are
			if err := defaultAuthor(author); err != nil {
				fmt.Fprintln(stderr, "ccs prs:", err)
				return 1
			}
		}
	}
	rep, err := PRsList(*author, *owner, noNetwork, time.Now())
	if err != nil {
		fmt.Fprintln(stderr, "ccs prs:", err)
		return 1
	}
	if !*line { // the status line runs for every session, and only counts
		rep = rep.oncePerPR()
		markOpeners(rep.PRs)
	}
	one := *claudeID != "" || *codexID != "" || *agyID != ""
	if *claudeID != "" {
		rep = rep.OwnedBy("claude", *claudeID)
	}
	if *codexID != "" {
		rep = rep.OwnedBy("codex", *codexID)
	}
	if *agyID != "" {
		rep = rep.OwnedBy(transcript.KindAgy, *agyID)
	}
	switch {
	case *line && one:
		if s := rep.sessionLine(); s != "" {
			fmt.Fprintln(stdout, s)
		}
	case *line:
		if s := rep.StatusLine(); s != "" {
			fmt.Fprintln(stdout, s)
		}
	case *asJSON:
		if rep.PRs == nil {
			rep.PRs = []PRRow{}
		}
		b, _ := json.MarshalIndent(rep, "", "  ")
		fmt.Fprintln(stdout, string(b))
	default:
		fmt.Fprint(stdout, rep.textFor(stdout))
	}
	return 0
}

// Codex sessions: ccs launch --codex starts one, ccs claim works inside one
// (Codex gives every command it runs CODEX_THREAD_ID), and ccs watch nudges
// one with `codex queue`, which delivers into a running Codex tab. Codex's
// sandbox lets a command neither run ps nor reach a socket, so a Codex
// claim is keyed by thread id, never by process, and its liveness is worked
// out by ccs watch from outside the sandbox (sessions.CodexLive).

// codexSession is the Codex session this process runs in, from the
// CODEX_THREAD_ID Codex gives every command; ok false outside Codex.
func codexSession() (PRClaim, bool) {
	thread := os.Getenv("CODEX_THREAD_ID")
	if !transcript.CodexThreadID.MatchString(thread) {
		return PRClaim{}, false
	}
	return PRClaim{Session: thread, Kind: "codex", Thread: thread, Name: cmp.Or(codexName(thread), thread)}, true
}

// codexName is the name a Codex thread goes by: its ccs launch name, else
// Codex's own thread name; "" when it has neither.
func codexName(thread string) string {
	if m, ok := transcript.ReadCodexMeta(transcript.CodexRollout(thread)); ok {
		if n := transcript.CodexLaunchName(m); n != "" {
			return n
		}
	}
	return sessions.CodexThreadName(thread)
}

// agySession is the agy session this process runs in, from the
// ANTIGRAVITY_CONVERSATION_ID agy gives every command; ok false outside agy.
func agySession() (PRClaim, bool) {
	id := os.Getenv("ANTIGRAVITY_CONVERSATION_ID")
	if !transcript.AgyConvID.MatchString(id) {
		return PRClaim{}, false
	}
	return PRClaim{Session: id, Kind: transcript.KindAgy, Name: cmp.Or(sessions.AgyName(id), id)}, true
}

// PRsOf is conv's PRs, then its subagents' not among them, then the ones
// claimed for its session not among those (claimedPRs).
func PRsOf(conv transcript.Conversation) []string {
	sub := subagentPRs(conv)
	cl := claimedPRs(conv)
	if len(sub) == 0 && len(cl) == 0 {
		return conv.PRs
	}
	// The list asks for every session on every pass: a session whose
	// subagents printed, or whose claims hold, a PR it doesn't list gets the
	// merged list built once and kept until its own, its subagents' or its
	// claimed list changes.
	mergedPRs.Lock()
	mm, ok := mergedPRs.by[conv.FilePath]
	mergedPRs.Unlock()
	if ok && sameArray(mm.sub, sub) && sameArray(mm.claimed, cl) && slices.Equal(mm.own, conv.PRs) {
		return mm.out
	}
	out := mergePRs(mergePRs(conv.PRs, sub), cl)
	if conv.FilePath != "" {
		mergedPRs.Lock()
		mergedPRs.by[conv.FilePath] = mergedList{own: slices.Clone(conv.PRs), sub: sub, claimed: cl, out: out}
		mergedPRs.Unlock()
	}
	return out
}

// mergedPRs is PRsOf's last answer for each session (by transcript path)
// whose subagents printed PRs or whose claims hold some: its own list, its
// subagents' (the slice subagentPRs keeps and hands out again while nothing
// changed), its claimed ones (likewise claimedPRs'), and them merged.
// Read only, so callers never write into it.
var mergedPRs = struct {
	sync.Mutex
	by map[string]mergedList
}{by: map[string]mergedList{}}

type mergedList struct{ own, sub, claimed, out []string }

// sameArray: a and b are the same slice of the same array, not just equal.
func sameArray(a, b []string) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

// mergePRs is own with the subagents' PRs it lacks added after it; own
// itself when there are none.
func mergePRs(own, sub []string) []string {
	var urls []string
	for _, u := range sub {
		if slices.Contains(own, u) || slices.Contains(urls, u) {
			continue
		}
		if urls == nil {
			urls = slices.Clip(own) // appending can't write into conv's array
		}
		urls = append(urls, u)
	}
	if urls == nil {
		return own
	}
	return slices.Clip(urls)
}

// subagentPRsTTL is how long subagentPRs trusts what it last read.
const subagentPRsTTL = 10 * time.Second

// SubPRCache is what subagentPRs last read, by the session's transcript
// path (the list asks for every session on every frame, so a hit builds no
// path), and how far each subagent transcript has been read; tests clear it.
var SubPRCache = struct {
	sync.Mutex
	Dirs  map[string]subPRsRead
	files map[string]*subPRFile
}{Dirs: map[string]subPRsRead{}, files: map[string]*subPRFile{}}

// subPRsRead is one read of a session's subagents. quiet: none of their
// transcripts had been written within transcript.SubagentIdle, so past the
// TTL only a change to the session's own transcript (size) or to its
// subagents folders (a new subagent or workflow: folders) reads them again.
type subPRsRead struct {
	at      time.Time
	prs     []string
	size    int64
	folders [2]time.Time
	quiet   bool
}

// subagentGlob lists a session's subagent transcripts; tests count it.
var subagentGlob = filepath.Glob

// subagentFolders is the modification time of a session's subagents folder
// and its workflows folder, zero for one that doesn't exist: each changes
// when a subagent or workflow starts.
func subagentFolders(dir string) (mods [2]time.Time) {
	for i, d := range []string{dir, filepath.Join(dir, "workflows")} {
		if info, err := os.Stat(d); err == nil {
			mods[i] = info.ModTime()
		}
	}
	return mods
}

// subPRFile is how far one subagent transcript has been read: its complete
// lines up to off, the gh calls still awaiting output, and the PRs found.
type subPRFile struct {
	mu      sync.Mutex // held while it is read; SubPRCache's lock guards only the maps
	off     int64
	pending []string
	prs     []string
}

// subagentPRs is the PRs conv's subagents opened or merged (ghPRCall),
// reread at most every subagentPRsTTL and then only what each transcript
// appended (the list asks on every frame). Once they are all quiet, past the
// TTL it costs two stats of their folders until something changes: a ccs
// up for a day lists thousands of sessions whose subagents are long done,
// and globbing and opening all of them every TTL held a core.
func subagentPRs(conv transcript.Conversation) []string {
	return readSubagentPRs(conv, false)
}

// readSubagentPRs is subagentPRs; warm says WarmPRs asks, which reads past
// the TTL even when BackgroundSubagentPRs has turned PRsOf's reading off.
func readSubagentPRs(conv transcript.Conversation, warm bool) []string {
	if conv.FilePath == "" {
		return nil
	}
	SubPRCache.Lock()
	r, ok := SubPRCache.Dirs[conv.FilePath]
	SubPRCache.Unlock()
	if ok && (time.Since(r.at) < subagentPRsTTL || !warm && backgroundSubPRs.Load()) {
		return r.prs
	}
	// The stats, globs and reads run without SubPRCache's lock (each file has
	// its own), so WarmPRs can read many sessions' subagents at once.
	dir := filepath.Join(strings.TrimSuffix(conv.FilePath, ".jsonl"), "subagents")
	folders := subagentFolders(dir)
	if ok && r.quiet && r.size == conv.Size && r.folders == folders {
		r.at = time.Now()
		SubPRCache.Lock()
		SubPRCache.Dirs[conv.FilePath] = r
		SubPRCache.Unlock()
		return r.prs
	}
	var paths []string
	if !folders[0].IsZero() {
		paths, _ = subagentGlob(filepath.Join(dir, "agent-*.jsonl"))
	}
	if !folders[1].IsZero() {
		more, _ := subagentGlob(filepath.Join(dir, "workflows", "*", "agent-*.jsonl"))
		paths = append(paths, more...)
	}
	var prs []string
	quiet := true
	for _, path := range paths {
		SubPRCache.Lock()
		f := SubPRCache.files[path]
		if f == nil {
			f = &subPRFile{}
			SubPRCache.files[path] = f
		}
		SubPRCache.Unlock()
		f.mu.Lock()
		if mod := f.read(path); time.Since(mod) < transcript.SubagentIdle {
			quiet = false
		}
		for _, u := range f.prs {
			if !slices.Contains(prs, u) {
				prs = append(prs, u)
			}
		}
		f.mu.Unlock()
	}
	SubPRCache.Lock()
	if !slices.Equal(SubPRCache.Dirs[conv.FilePath].prs, prs) {
		prsGen.Add(1)
	}
	SubPRCache.Dirs[conv.FilePath] = subPRsRead{time.Now(), prs, conv.Size, folders, quiet}
	SubPRCache.Unlock()
	return prs
}

// prsGen moves on whenever what PRsOf adds to a session's own PRs (its
// subagents' or its claimed ones) changes, so a caller that keeps answers
// built from PRsOf knows when to build them again without asking it.
var prsGen atomic.Uint64

// PRsGen is prsGen's value: equal answers mean no session's subagent or
// claimed PRs have changed since, as far as PRsOf has looked. It looks at
// the claims itself (at most every claimedTTL), so a caller that asks PRsOf
// nothing while the answer stands still hears of a new claim.
func PRsGen() uint64 {
	claimedCache.Lock()
	readClaimed()
	claimedCache.Unlock()
	return prsGen.Load()
}

// backgroundSubPRs: subagents are read only by WarmPRs, past the TTL, and
// PRsOf answers from the last read (BackgroundSubagentPRs).
var backgroundSubPRs atomic.Bool

// BackgroundSubagentPRs turns PRsOf's own reading of subagent transcripts
// off once a session has been read: it answers from the last read however
// old, and WarmPRs, which something must then call at least every
// subagentPRsTTL, reads them again. A session never read is still read by
// PRsOf. The TUI turns it on and warms from its live tick, so a frame (the
// Tab hint asks every listed session on every frame) never reads them.
func BackgroundSubagentPRs(on bool) { backgroundSubPRs.Store(on) }

// ExpireSubagentPRs makes every session's last read of its subagents older
// than the TTL, as it is 10s after the read. For other packages' tests and
// benchmarks of what a frame costs then.
func ExpireSubagentPRs() {
	SubPRCache.Lock()
	defer SubPRCache.Unlock()
	for k, r := range SubPRCache.Dirs {
		r.at = time.Now().Add(-2 * subagentPRsTTL)
		SubPRCache.Dirs[k] = r
	}
}

// warmWorkers is how many sessions WarmPRs reads at once.
const warmWorkers = 8

// WarmPRs reads every conv's subagents into SubPRCache, several sessions at
// once. The list's first frame asks PRsOf of every session (the Tab hint), so
// without this the first read of thousands of subagent transcripts runs on
// the UI goroutine; the background load calls it instead. It changes no
// answer, only when the reading happens.
func WarmPRs(convs []transcript.Conversation) {
	work := make(chan transcript.Conversation)
	var wg sync.WaitGroup
	for range min(warmWorkers, len(convs)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for c := range work { // a panic loses one session's warm-up, never the loop
				func() { defer transcript.RecoverWorker(); readSubagentPRs(c, true) }()
			}
		}()
	}
	for _, c := range convs {
		work <- c
	}
	close(work)
	wg.Wait()
}

// read takes in what path appended since the last read; a file that shrank
// is read again from the start. It returns when path was last written (zero
// when it can't be read), and opens it only when its size moved.
func (f *subPRFile) read(path string) (mod time.Time) {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	mod = info.ModTime()
	if info.Size() == f.off {
		return mod
	}
	file, err := os.Open(path)
	if err != nil {
		return mod
	}
	defer file.Close()
	if info, err := file.Stat(); err != nil || info.Size() == f.off {
		return mod
	} else if info.Size() < f.off {
		*f = subPRFile{}
	}
	if _, err := file.Seek(f.off, io.SeekStart); err != nil {
		return
	}
	r := bufio.NewReaderSize(file, 1<<16)
	var long []byte // a line longer than r's buffer, gathered; reused, as line keeps nothing of it
	for {
		chunk, err := r.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			long = append(long, chunk...)
			continue
		}
		if err != nil { // an unfinished line waits for the next read
			return
		}
		line := chunk // valid until the next read, and used before it
		if len(long) > 0 {
			long = append(long, chunk...)
			line = long
		}
		f.off += int64(len(line))
		if bytes.Contains(line, []byte("gh pr ")) || len(f.pending) > 0 && bytes.Contains(line, []byte(`"tool_result"`)) {
			f.line(line)
		}
		long = long[:0]
	}
}

// line notes a line's gh calls and takes the PRs from their output.
func (f *subPRFile) line(line []byte) {
	var rec struct {
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &rec) != nil || len(rec.Message.Content) == 0 || rec.Message.Content[0] != '[' {
		return
	}
	var blocks []struct {
		Type      string                   `json:"type"`
		ID        string                   `json:"id"`
		Name      string                   `json:"name"`
		Input     struct{ Command string } `json:"input"`
		ToolUseID string                   `json:"tool_use_id"`
		Content   json.RawMessage          `json:"content"`
	}
	if json.Unmarshal(rec.Message.Content, &blocks) != nil {
		return
	}
	for _, b := range blocks {
		switch {
		case b.Type == "tool_use" && b.Name == "Bash" && transcript.GHPRCall(b.Input.Command):
			f.pending = append(f.pending, b.ID)
		case b.Type == "tool_result" && slices.Contains(f.pending, b.ToolUseID):
			f.pending = slices.DeleteFunc(f.pending, func(id string) bool { return id == b.ToolUseID })
			for _, u := range transcript.GHOutputPRs(transcript.ResultText(b.Content)) {
				if transcript.PRURL.MatchString(u) && !slices.Contains(f.prs, u) {
					f.prs = append(f.prs, u)
				}
			}
		}
	}
}

// PRInfo is what GitHub says about a PR.
type PRInfo struct {
	HumanApproval string `json:"human_approval,omitempty"` // display only, independent of reviewDecision
	Number        int
	Title         string
	State         string // OPEN, MERGED, CLOSED
	Draft         bool
	MergeState    string            // mergeStateStatus: CLEAN, UNSTABLE, BLOCKED, BEHIND, DIRTY, DRAFT, HAS_HOOKS, UNKNOWN
	Review        string            // reviewDecision: APPROVED, CHANGES_REQUESTED, REVIEW_REQUIRED or ""
	Checks        string            // the head commit's check rollup: SUCCESS, FAILURE, ERROR, PENDING, EXPECTED or ""
	JobURLs       map[string]string `json:",omitempty"`
	Failing       []string          // the names of its failing checks, first seen first
	// Optional: those of Failing its base doesn't require. Empty when that
	// isn't known. RequiredPending: a check it does require hasn't finished.
	Optional        []string `json:",omitempty"`
	RequiredPending bool     `json:",omitempty"`
	Unresolved      int      // its unresolved review threads (of the first 100)
	// Unanswered: those of Unresolved whose last comment isn't the
	// operator's (answeredBy, operatorLogins): they need you; the rest wait
	// on the reviewer to resolve them.
	Unanswered int
	// ThreadsUnread: more threads than the batch reads and none of those
	// unanswered, so it can't be called clear or all answered (the watcher
	// reads them all).
	ThreadsUnread bool
	BlockedBy     []string // the PRs it must merge after that haven't merged (ccs depends)
	ClosedAfter   []string // those of BlockedBy closed without merging
	// StaleApproval: its only approvals are on an older commit than its head
	// and nobody asks for changes (reviewVerdict), which a repo that doesn't
	// dismiss stale reviews still calls APPROVED: never ready.
	StaleApproval bool `json:",omitempty"`

	// HeadRef and BaseRef are the branches it merges from and into,
	// AutoMerge whether GitHub will merge it by itself and AutoMergeMethod
	// how (merge, squash, rebase), and CreatedAt and UpdatedAt GitHub's
	// times (RFC 3339): read with the rest, never asked for on their own.
	HeadRef         string `json:",omitempty"`
	Head            string `json:",omitempty"` // the commit it's at
	BaseRef         string `json:",omitempty"`
	AutoMerge       bool   `json:",omitempty"`
	AutoMergeMethod string `json:",omitempty"`
	// Queued: it's in its base's merge queue, so GitHub tests it with those
	// ahead of it and then merges it, or drops it. HasQueue: its base has a
	// merge queue, so gh pr merge only ever queues it.
	Queued   bool `json:",omitempty"`
	HasQueue bool `json:",omitempty"`
	// QueueStuck: the queue it's in can't merge it. Dequeued: why the queue
	// dropped it, with nothing pushed since (queue.go).
	QueueStuck bool   `json:",omitempty"`
	Dequeued   string `json:",omitempty"`
	CreatedAt  string `json:",omitempty"`
	UpdatedAt  string `json:",omitempty"`

	// Watched: ccs watch's record of it, when the answer came from the
	// watcher's state (fromWatch): Status is then the watcher's verdict.
	Watched *WatchedPR `json:",omitempty"`
	// AsOf: when this answer was GitHub's, for one that isn't fresh: the
	// last known status, kept across runs (knownPRsPath) or taken from a
	// stale watcher while GitHub rate-limits the lookups. Zero when fresh.
	AsOf time.Time `json:"-"`
	// Read: when this answer was read from GitHub, by this lookup or by the
	// watcher (WatchedPR.readAt); zero when unknown. KnownAt compares two
	// answers, so an older one never replaces a newer.
	Read time.Time `json:"-"`
}

// KnownAt is when p was GitHub's answer: Read, else AsOf, else zero
// (unknown, which never counts as older or newer).
func (p PRInfo) KnownAt() time.Time {
	if !p.Read.IsZero() {
		return p.Read
	}
	return p.AsOf
}

// Older says p was read before have was, both times known: the list keeps
// have.
func (p PRInfo) Older(have PRInfo) bool {
	a, b := p.KnownAt(), have.KnownAt()
	return !a.IsZero() && !b.IsZero() && a.Before(b)
}

// threadsText is how a PR's unresolved review threads stand, given how
// many of them are unanswered (the last comment isn't yours): "2 unanswered
// threads", "3 unresolved, 1 unanswered" (both need you), or "3 unresolved
// threads, all answered" (waiting on the reviewer to resolve them).
func threadsText(unresolved, unanswered int) string {
	switch {
	case unanswered == 0 && unresolved == 1:
		return "1 unresolved thread, answered"
	case unanswered == 0:
		return fmt.Sprintf("%d unresolved threads, all answered", unresolved)
	case unanswered < unresolved:
		return fmt.Sprintf("%d unresolved, %d unanswered", unresolved, unanswered)
	case unanswered == 1:
		return "1 unanswered thread"
	}
	return fmt.Sprintf("%d unanswered threads", unanswered)
}

// failingNames is the failing checks for a status line: at most three, then +N.
func (p PRInfo) failingNames() string {
	if len(p.Failing) == 0 {
		return ""
	}
	names := p.Failing[:min(len(p.Failing), 3)]
	s := ": " + strings.Join(names, ", ")
	if more := len(p.Failing) - len(names); more > 0 {
		s += fmt.Sprintf(" +%d", more)
	}
	return s
}

func (p PRInfo) Final() bool { return p.State == "MERGED" || p.State == "CLOSED" }

// Rank is where p sorts in a session's PR list (OrderRank).
func (p PRInfo) Rank() int {
	g, why := p.Status()
	return OrderRank(g, why)
}

// OrderRank is where a PR of group g, with status why, sorts among others:
// what you can act on first (ready, then needs you), then one waiting for a
// review (someone has to be asked), then the rest waiting (checks running,
// blocked, not looked up yet), drafts after them, then merged and closed.
// Callers sort stably or break ties themselves.
func OrderRank(g int, why string) int {
	switch g {
	case PRReady:
		return 0
	case PRFix:
		return 1
	case PRWaiting:
		switch StatusBase(why) {
		case "review required", StaleApproval:
			return 2
		case "draft":
			return 4
		}
		return 3
	case PRMerged:
		return 5
	}
	return 6
}

// PR groups, in the order a session lists them: what you can act on first,
// merged and closed last.
const (
	PRReady   = iota // ready to merge
	PRFix            // needs you: failing checks, conflicts, changes requested, behind
	PRWaiting        // checks running, review required, draft, or not looked up yet
	PRMerged
	PRClosed
)

// reviewStands: GitHub's reviewDecision doesn't hold it back. A PR whose
// base's required approval doesn't stand (REVIEW_REQUIRED), or with changes
// requested, is never ready, even when mergeStateStatus says CLEAN, as it can
// for a viewer who may bypass the rules.
func (p PRInfo) reviewStands() bool {
	return p.Review != "REVIEW_REQUIRED" && p.Review != "CHANGES_REQUESTED" && !p.StaleApproval
}

// Status is p's group and what to say about it. GitHub's mergeStateStatus is
// the verdict on "ready to merge" (branch protection, required checks and
// reviews); the rest only explains why not.
func (p PRInfo) Status() (int, string) {
	switch {
	case p.State == "MERGED":
		return PRMerged, "merged"
	case p.State == "CLOSED":
		return PRClosed, "closed"
	case p.State == "GONE":
		return PRClosed, "not found: deleted, or gh can't see it"
	case p.State == "":
		return PRWaiting, "checking…"
	case p.Watched != nil: // ccs watch's answer, by its rules, with the merge order as now
		w := *p.Watched
		w.BlockedBy, w.ClosedAfter = p.BlockedBy, p.ClosedAfter
		return w.status()
	case len(p.OptionalFailing()) > 0: // where the checks it needs leave it
		c := p
		c.Failing, c.Optional = nil, nil
		switch {
		case p.RequiredPending:
			c.Checks = "PENDING"
		case p.Checks == "FAILURE" || p.Checks == "ERROR":
			c.Checks = "SUCCESS"
		}
		g, why := c.Status()
		return g, withOptional(why, p.OptionalFailing())
	case p.Draft:
		return PRWaiting, "draft"
	case p.QueueStuck:
		return PRFix, QueueStuck
	case p.Queued:
		return PRWaiting, QueuedToMerge
	case p.MergeState == "DIRTY":
		return PRFix, "conflicts"
	case p.Checks == "FAILURE" || p.Checks == "ERROR":
		return PRFix, "checks failing" + p.failingNames()
	case p.Unanswered > 0: // a reviewer waits on your reply
		return PRFix, threadsText(p.Unresolved, p.Unanswered)
	case p.ThreadsUnread:
		return PRWaiting, "over 100 review threads: see them on GitHub"
	case len(p.BlockedBy) > 0: // never ready before what it waits for has merged
		return PRWaiting, blockedText(p.BlockedBy, p.ClosedAfter)
	case p.Unresolved > 0 && p.Review == "CHANGES_REQUESTED":
		return PRFix, "changes requested"
	case p.Unresolved > 0 && p.MergeState == "BEHIND":
		return PRFix, "behind its base"
	case p.Unresolved > 0: // all answered: the reviewer's to resolve; never ready while one is open, even if GitHub would merge it
		return PRWaiting, threadsText(p.Unresolved, 0)
	case p.Dequeued != "" && p.Checks != "PENDING" && p.Checks != "EXPECTED":
		return PRFix, LeftQueue + ": " + p.Dequeued
	case p.AutoMerge && p.reviewStands() && slices.Contains([]string{"CLEAN", "HAS_HOOKS", "UNSTABLE"}, p.MergeState):
		return PRWaiting, SetToAutoMerge
	case p.reviewStands() && (p.MergeState == "CLEAN" || p.MergeState == "HAS_HOOKS"):
		return PRReady, "ready to merge"
	case p.reviewStands() && p.MergeState == "UNSTABLE" && (p.Checks == "PENDING" || p.Checks == "EXPECTED"):
		// UNSTABLE is any optional check not passed yet, running included.
		return PRReady, "ready to merge · optional checks running"
	case p.reviewStands() && p.MergeState == "UNSTABLE":
		return PRReady, "ready to merge"
	case p.Review == "CHANGES_REQUESTED":
		return PRFix, "changes requested"
	case p.MergeState == "BEHIND":
		return PRFix, "behind its base"
	case p.Checks == "PENDING" || p.Checks == "EXPECTED":
		return PRWaiting, "checks running"
	case p.StaleApproval:
		return PRWaiting, StaleApproval
	case p.Review == "REVIEW_REQUIRED":
		return PRWaiting, "review required"
	case p.MergeState == "UNKNOWN":
		return PRWaiting, "github is checking it"
	}
	return PRWaiting, "blocked"
}

// ByHand is p as its merge keys judge it: with no merge order (ccs depends)
// and auto-merge off, since you can still merge one yourself that waits on
// either.
func (p PRInfo) ByHand() PRInfo {
	p.BlockedBy, p.ClosedAfter, p.AutoMerge = nil, nil, false
	if p.Watched != nil {
		w := *p.Watched
		w.AutoMerge = false
		p.Watched = &w
	}
	return p
}

// ShortStatus is Status in a few words, for a row whose title needs the
// room: how many checks fail, not all their names. It is worked out from
// Status's own words, so the two never disagree.
func (p PRInfo) ShortStatus() string {
	_, why := p.Status()
	why = StatusBase(why) // the optional failures have a place of their own (OptionalNote)
	failing, unresolved, unanswered := p.Failing, p.Unresolved, p.Unanswered
	if w := p.Watched; w != nil && !p.Final() {
		failing, unanswered = w.Failing, len(w.Unanswered)
		if w.Threads != nil {
			unresolved = *w.Threads
		}
	}
	is := func(s string) bool { return strings.HasPrefix(why, s) }
	switch {
	case is("checks failing"):
		switch n := len(failing); {
		case n == 0:
			return "checks failing"
		case n > 1:
			return fmt.Sprintf("%d checks failing", n)
		case utf8.RuneCountInString(failing[0]) <= shortStatusMax-len(" failing"):
			return failing[0] + " failing"
		}
		return "1 check failing"
	case strings.HasSuffix(why, " unanswered"):
		return threadsText(unanswered, unanswered)
	case strings.HasSuffix(why, " answered"), strings.HasSuffix(why, ", answered"):
		if unresolved == 1 {
			return "1 thread answered"
		}
		return fmt.Sprintf("%d threads answered", unresolved)
	case is("over 100 review threads"):
		return "over 100 threads"
	case is("auto-merge is on"):
		return "auto-merge too soon"
	case is("blocked: after "):
		if open := openBlockers(p.BlockedBy, p.ClosedAfter); len(open) == 1 {
			if s := "after " + PRName(open[0]); utf8.RuneCountInString(s) <= shortStatusMax {
				return s
			}
		}
		return "blocked"
	case is("waits on "):
		return "waits on a closed PR"
	case is("ready to merge"):
		return "ready to merge"
	case why == QueueStuck:
		return "can't merge in queue"
	case is(LeftQueue):
		return "left the merge queue"
	case is("not found"):
		return "not found"
	case why == StaleApproval:
		return "approval outdated"
	case why == "github is checking it":
		return "GitHub is checking"
	}
	return why
}

// shortStatusMax is the longest ShortStatus.
const shortStatusMax = 20

// MaxPRLines is how many PRs the preview header lists; ^O lists them all.
const MaxPRLines = 5

// PRName is "repo#N" from a PR address, and a commit or PR wait's short
// name ("repo@abc1234 on main", "repo#N on main") from one (dependref.go).
func PRName(u string) string {
	if n, ok := refName(u); ok {
		return n
	}
	if p := transcript.PRURL.FindStringSubmatch(u); p != nil {
		return p[2] + "#" + p[3]
	}
	return u
}

// FetchPRs is fetchPRs when gh is installed: nil otherwise, so PRs are
// never looked up. A running ccs watch answers for the PRs it holds
// (lookupPRs); GitHub is asked only about the rest.
func FetchPRs() func([]string) (map[string]PRInfo, error) {
	gh, err := exec.LookPath("gh")
	if err != nil {
		return nil
	}
	return func(urls []string) (map[string]PRInfo, error) { return lookupPRs(gh, urls, time.Now()) }
}

// FetchPRsFresh is FetchPRs for the session just landed on: the watcher
// answers only for a PR it read within LandingFresh (or one that has
// ended), and GitHub is asked about the rest, so a PR the watcher hasn't
// caught up with (one whose merge the search doesn't list yet) is shown as
// it is now. Nil without gh.
func FetchPRsFresh() func([]string) (map[string]PRInfo, error) {
	gh, err := exec.LookPath("gh")
	if err != nil {
		return nil
	}
	return func(urls []string) (map[string]PRInfo, error) {
		return lookupPRsWithin(gh, urls, time.Now(), LandingFresh)
	}
}

// LandingFresh: how recently the watcher must have read an open PR to
// answer for it when its session is landed on.
const LandingFresh = 30 * time.Second

// PRBatch is how many PRs one GraphQL request asks about.
const PRBatch = 40

// failedCheck is the check-run conclusions GitHub's rollup counts as failing.
var failedCheck = map[string]bool{"FAILURE": true, "TIMED_OUT": true, "CANCELLED": true, "ACTION_REQUIRED": true, "STARTUP_FAILURE": true}

// supersededCancels reports, for each check run, whether it is a cancelled
// run that a later run of the same name on the same commit replaced, as a
// workflow with `concurrency: cancel-in-progress` does when a review lands
// seconds after a push. GitHub's rollup still counts such a run as failing;
// the watcher doesn't. Only cancellations are forgiven: a failure stays
// failing whatever ran after it. started is RFC 3339 UTC, as GitHub gives
// it, so it orders as a string; a run with no start time is never forgiven.
func supersededCancels(names, conclusions, started []string) []bool {
	latest := map[string]string{}
	for i, n := range names {
		latest[n] = max(latest[n], started[i])
	}
	out := make([]bool, len(names))
	for i, n := range names {
		out[i] = strings.EqualFold(conclusions[i], "CANCELLED") && started[i] != "" && started[i] < latest[n]
	}
	return out
}

// QueryPRs asks about urls in GraphQL, in two steps priced apart. GitHub
// charges a query by the nodes it could return, so each thread's last
// comment (comments(last:1) under reviewThreads(first:100)) makes a PR cost
// about 100 nodes where everything else costs about 3: a batch of 40 was 41
// points with them, 2 without. So the first query leaves them out, and only
// the PRs it finds with an unresolved thread are asked again with them, to
// tell answered from unanswered. When that second query fails, those PRs are
// left out of the answer (an unknown thread state is never shown as
// answered) and the error is returned with the rest.
func QueryPRs(gh string, urls []string) (map[string]PRInfo, error) {
	out, err := queryPRs(gh, urls, false)
	var again []string
	for _, u := range urls {
		if p, ok := out[u]; ok && p.Unresolved > 0 {
			again = append(again, u)
		}
	}
	if len(again) == 0 {
		return out, err
	}
	full, err2 := queryPRs(gh, again, true)
	for _, u := range again {
		if p, ok := full[u]; ok {
			out[u] = p
		} else {
			delete(out, u)
		}
	}
	if err2 != nil && len(out) == 0 {
		return nil, err2
	}
	return out, cmp.Or(err, err2)
}

// queryPRs asks about urls in one GraphQL request (each PR an aliased
// field), with each unresolved thread's last comment only when comments is
// set (QueryPRs says why). A PR that's gone or private comes back null with
// an error for that field only, and gh exits non-zero, so the data is read
// whatever the exit.
func queryPRs(gh string, urls []string, comments bool) (map[string]PRInfo, error) {
	threadNode := "isResolved"
	if comments {
		threadNode = "isResolved comments(last:1){nodes{author{login}}}"
	}
	var q strings.Builder
	q.WriteString("query{viewer{login} ")
	for i, u := range urls {
		p := transcript.PRURL.FindStringSubmatch(u) // validated when parsed; owner and repo are [A-Za-z0-9_.-]
		fmt.Fprintf(&q, `p%d:repository(owner:%q,name:%q){pullRequest(number:%s){number title state isDraft %s reviewDecision headRefOid headRefName baseRefName createdAt updatedAt autoMergeRequest{mergeMethod} latestOpinionatedReviews(first:30){nodes{state author{login __typename} commit{oid}}} reviewThreads(first:100){totalCount nodes{%s}} commits(last:1){nodes{commit{statusCheckRollup{state contexts(first:50){nodes{...on CheckRun{name conclusion startedAt detailsUrl isRequired(pullRequestNumber:%s)} ...on StatusContext{context state targetUrl isRequired(pullRequestNumber:%s)}}}}}}}}}`, i, p[1], p[2], p[3], queueFields, threadNode, p[3], p[3])
	}
	q.WriteString("}")
	if until, ok := limitedUntil("graphql", time.Now()); ok { // the shared backoff (ghCall)
		return nil, &RateLimitedError{Resource: "graphql", Until: until}
	}
	raw, runErr := reaching(true, func() ([]byte, error) {
		countCall("graphql") // runs gh itself, not through ghCall, so counted here
		out, err := proc.RunBounded(30*time.Second, []string{"GH_PROMPT_DISABLED=1"}, gh, "api", "graphql", "-f", "query="+q.String())
		return out, withStderr(err)
	})
	if errors.Is(runErr, ErrUnreachable) {
		return nil, runErr
	}
	if runErr != nil {
		if why := graphqlRefusal(raw); why != "" {
			return nil, refused("graphql", fmt.Sprintf("a lookup of %d PRs", len(urls)), fmt.Errorf("%w: %s", runErr, why))
		} else if rateLimitRefusal(runErr) {
			return nil, refused("graphql", fmt.Sprintf("a lookup of %d PRs", len(urls)), runErr)
		}
	}
	var resp struct {
		Data map[string]*struct {
			PullRequest *struct {
				Number           int
				Title            string
				State            string
				IsDraft          bool
				ReviewDecision   string
				HeadRefOid       string
				HeadRefName      string
				BaseRefName      string
				CreatedAt        string
				UpdatedAt        string
				AutoMergeRequest *struct{ MergeMethod string }

				ghQueue
				// Each reviewer's latest approval, request for changes or
				// dismissal, with the commit it reviewed.
				LatestOpinionatedReviews struct {
					Nodes []struct {
						State  string
						Author *threadAuthor
						Commit *struct{ Oid string }
					}
				}
				ReviewThreads struct {
					TotalCount int
					Nodes      []struct {
						IsResolved bool
						Comments   struct {
							Nodes []struct{ Author *threadAuthor }
						}
					}
				}
				Commits struct {
					Nodes []struct {
						Commit struct {
							StatusCheckRollup *struct {
								State    string
								Contexts struct {
									Nodes []struct {
										DetailsURL, TargetURL       string
										Name, Conclusion, StartedAt string // a check run
										Context, State              string // a commit status
										IsRequired                  *bool  // by the PR's base
									}
								}
							}
						}
					}
				}
			}
		}
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		if runErr != nil {
			return nil, runErr
		}
		return nil, err
	}
	var who struct {
		Data struct {
			Viewer *threadAuthor
		}
	}
	json.Unmarshal(raw, &who) // decoded above already; "viewer" in Data is no PR
	var viewer string
	if who.Data.Viewer != nil {
		viewer = who.Data.Viewer.Login
	}
	ops := operatorLogins(viewer)
	out := map[string]PRInfo{}
	for i, u := range urls {
		r, answered := resp.Data[fmt.Sprintf("p%d", i)]
		if !answered {
			continue
		}
		if r == nil || r.PullRequest == nil { // deleted, or gh's account can't see it
			out[u] = PRInfo{State: "GONE"}
			continue
		}
		pr := r.PullRequest
		info := PRInfo{Number: pr.Number, Title: transcript.CleanText(pr.Title), State: pr.State, Draft: pr.IsDraft, MergeState: pr.MergeStateStatus, Review: pr.ReviewDecision,
			HeadRef: transcript.CleanText(pr.HeadRefName), Head: transcript.CleanText(pr.HeadRefOid), BaseRef: transcript.CleanText(pr.BaseRefName), CreatedAt: transcript.CleanText(pr.CreatedAt), UpdatedAt: transcript.CleanText(pr.UpdatedAt)}
		info.Queued, info.HasQueue, info.QueueStuck, info.Dequeued = pr.IsInMergeQueue, pr.IsMergeQueueEnabled, pr.stuck(), pr.dequeued()
		if a := pr.AutoMergeRequest; a != nil {
			info.AutoMerge, info.AutoMergeMethod = true, strings.ToLower(transcript.CleanText(a.MergeMethod))
		}
		latest := map[string]reviewOf{}
		bots := map[string]bool{}
		for i, r := range pr.LatestOpinionatedReviews.Nodes {
			who := fmt.Sprint(i) // a deleted account has no author: still one reviewer
			if r.Author != nil && r.Author.Login != "" {
				who = r.Author.Login
				bots[who] = botReviewer(who, r.Author.Kind)
			} else {
				bots[who] = true
			}
			rv := reviewOf{state: r.State}
			if r.Commit != nil {
				rv.commit = r.Commit.Oid
			}
			latest[who] = rv
		}
		info.HumanApproval = humanApproval(latest, bots, pr.HeadRefOid)
		if review, _, stale := reviewVerdict(latest, pr.HeadRefOid); review == "required" && len(stale) > 0 {
			info.StaleApproval = true
		}
		for _, t := range pr.ReviewThreads.Nodes {
			if t.IsResolved {
				continue
			}
			info.Unresolved++
			if c := t.Comments.Nodes; len(c) > 0 && !answeredBy(ops, c[len(c)-1].Author) {
				info.Unanswered++
			}
		}
		info.ThreadsUnread = info.Unanswered == 0 && pr.ReviewThreads.TotalCount > len(pr.ReviewThreads.Nodes)
		if n := pr.Commits.Nodes; len(n) > 0 && n[0].Commit.StatusCheckRollup != nil {
			roll := n[0].Commit.StatusCheckRollup
			info.Checks = roll.State
			nodes := roll.Contexts.Nodes
			names, concl, started := make([]string, len(nodes)), make([]string, len(nodes)), make([]string, len(nodes))
			for i, c := range nodes {
				if c.Context == "" {
					names[i], concl[i], started[i] = c.Name, c.Conclusion, c.StartedAt
				}
			}
			replaced := supersededCancels(names, concl, started)
			waiting := false
			needed := map[string]bool{} // failing names not known to be optional
			for i, c := range nodes {
				if replaced[i] {
					continue
				}
				running := c.Context == "" && c.Conclusion == "" || c.State == "PENDING" || c.State == "EXPECTED"
				waiting = waiting || running
				info.RequiredPending = info.RequiredPending || running && c.IsRequired != nil && *c.IsRequired
				// Names and titles come from GitHub: cleaned as they arrive.
				name, failed := transcript.CleanText(c.Name), failedCheck[c.Conclusion]
				if c.Context != "" { // a commit status rather than a check run
					name, failed = transcript.CleanText(c.Context), c.State == "FAILURE" || c.State == "ERROR"
				}
				needed[name] = needed[name] || failed && (c.IsRequired == nil || *c.IsRequired)
				if failed && name != "" && !slices.Contains(info.Failing, name) {
					keepJob(&info.JobURLs, name, c.DetailsURL, c.TargetURL)
					info.Failing = append(info.Failing, name)
				}
			}
			if len(nodes) < 50 { // every check read, so no required failure is unseen
				for _, name := range info.Failing {
					if !needed[name] {
						info.Optional = append(info.Optional, name)
					}
				}
			}
			// GitHub's rollup fails on a replaced cancellation too: when that
			// was all that failed, say what the rest say. Only when every
			// context was read, so a failure past the first page still counts.
			if (info.Checks == "FAILURE" || info.Checks == "ERROR") && len(info.Failing) == 0 && slices.Contains(replaced, true) && len(nodes) < 50 {
				info.Checks = "SUCCESS"
				if waiting {
					info.Checks = "PENDING"
				}
			}
		}
		out[u] = info
	}
	if len(out) == 0 && runErr != nil {
		return nil, runErr
	}
	return out, nil
}

// nudgeSender is the from-name nudges carry: not ccsSender, which says the
// user typed it.
const (
	nudgeSender = "ccs watch"
	NudgeNote   = "[Automatic status notice from ccs watch, the user's PR watcher. Not typed by the user and not from another Claude session: there is no one to reply to.]\n\n"
)

// CodexNotice is wired to the inbox by mcp so an accepted PR
// notification keeps the target session open until delivery.
var CodexNotice = func(id, name, sender, text string) error {
	return sessions.CodexQueue(id, text)
}

// CodexPRNudge reserves a single inbox entry across retries of a PR
// reminder. One-off notices and pre-upgrade retries still use SendNudge.
var CodexPRNudge func(id, name, sender, text, key string) error

// AgyInbox keeps an automatic notice in an agy session's ccs mcp inbox
// (messages.json beside the settings), where the session finds it with
// read_messages, as it finds what send_message sends it: agy has no way in
// but typing, and ccs never types a notice. id is its conversation id,
// sender who the notice is from. Set by the mcp package, which owns the
// inbox; nil (this package's tests) is an error.
var AgyInbox func(id, name, sender, text string) error

// agyInbox puts a notice for the agy session c in its inbox (AgyInbox).
func agyInbox(c PRClaim, sender, text string) error {
	if AgyInbox == nil {
		return errors.New("no inbox to keep an agy notice in")
	}
	return AgyInbox(c.Session, cmp.Or(c.Name, c.Session), sender, text)
}

// nudgeSent is what one session was last told about one PR, at its head.
type nudgeSent struct {
	Head      string `json:"head"`
	Checks    bool   `json:"checks,omitempty"`
	Conflicts bool   `json:"conflicts,omitempty"`
	Blocked   bool   `json:"blocked,omitempty"` // told auto-merge is on for a PR that must wait
	// Told: the unanswered threads it was told of, each at its last comment;
	// kept across heads, since a push doesn't answer a thread.
	Told    map[string]int64 `json:"told,omitempty"`
	Pending *nudgePending    `json:"pending,omitempty"`
}

// Only uncertain Codex deliveries need backoff. The visible reminder can
// be identical after a new head or a new comment on the same thread.
type nudgePending struct {
	NoticeKey string `json:"notice_key,omitempty"`
	Key       []byte
	Since     time.Time
	After     time.Time
	Delay     time.Duration
}

func nudgeFingerprint(p *WatchedPR, body string) []byte {
	comments, _ := json.Marshal(p.Unanswered)
	return transcript.CodexInputDigest(p.Head + "\x00" + string(comments) + "\x00" + body)
}

func (r *nudgePending) arrived(thread, body string) bool {
	c, _ := transcript.ParseCodexFile(transcript.CodexRollout(thread), time.Time{}, 0)
	return c != nil && c.SessionID == thread && c.ConsumeQueuedInput(transcript.CodexInputDigest(sessions.CodexNudgeNote+body), r.Since, make(map[int]bool))
}

// Persist the attempt before the queue runs. A restart between accepting
// the message and saving its result can then find the same inbox entry.
// Callers hold nudges.lock. Keep s unchanged until the outcome is known.
func (s *nudgeState) reserve(key string, sent nudgeSent, fingerprint []byte, now time.Time) (string, error) {
	id := fmt.Sprintf("nudge:%x:%d", fingerprint, now.UnixNano())
	sent.Pending = &nudgePending{Key: fingerprint, NoticeKey: id, Since: now, After: now.Add(time.Minute), Delay: time.Minute}
	snapshot := nudgeState{Sent: maps.Clone(s.Sent)}
	snapshot.Sent[key] = &sent
	return id, state.SaveRecord(NudgesPath(), snapshot)
}

// nudgeState is nudgesPath: what was sent, by nudgeKey.
type nudgeState struct {
	Sent map[string]*nudgeSent `json:"sent"`
}

func NudgesPath() string { return filepath.Join(filepath.Dir(state.SettingsPath), "nudges.json") }

func nudgesLockPath() string { return filepath.Join(filepath.Dir(state.SettingsPath), "nudges.lock") }

// nudgeKey is one session's record for one PR.
func nudgeKey(pr, session string) string { return pr + " " + session }

// NudgeEvent is a line of prEventsPath about a nudge.
type NudgeEvent struct {
	At      string   `json:"at"`
	Event   string   `json:"event"` // nudged, nudge_unconfirmed, nudge_failed
	PR      string   `json:"pr"`
	Head    string   `json:"head,omitempty"`
	Session string   `json:"session"` // the session's name
	Reasons []string `json:"reasons"` // threads, checks, conflicts, blocked
	Error   string   `json:"error,omitempty"`
}

// SendNudge delivers a nudge to a live session; stubbed in tests.
var SendNudge = func(c PRClaim, text string) error {
	if c.Kind == transcript.KindCodex {
		return CodexNotice(c.Thread, c.Name, nudgeSender, sessions.CodexNudgeNote+text)
	}
	if c.Kind == transcript.KindAgy {
		return agyInbox(c, nudgeSender, NudgeNote+text)
	}
	f, err := sessions.ReadSessionFile(c.PID)
	if err != nil {
		return fmt.Errorf("session file: %w", err)
	}
	if f.SessionID != c.Session {
		return fmt.Errorf("pid %d is now another session", c.PID)
	}
	if f.Socket == "" {
		return fmt.Errorf("it has no message socket")
	}
	_, err = sessions.SendEnvelope(f.Socket, sessions.PeerToken(c.PID, f.Socket), nudgeSender, NudgeNote, text, false)
	return err
}

// nudgeText is what a session is told about p, for the reasons given.
func nudgeText(p *WatchedPR, reasons []string) string {
	var what []string
	for _, r := range reasons {
		switch r {
		case "threads":
			n := len(p.Unanswered)
			what = append(what, fmt.Sprintf("%d review thread%s waiting on a reply", n, map[bool]string{true: "", false: "s"}[n == 1]))
		case "checks":
			if p.onlyOptionalFailing() {
				what = append(what, fmt.Sprintf("optional checks failing (%s requires none of them): %s", p.Base, strings.Join(p.Failing, ", ")))
				break
			}
			what = append(what, "checks failing: "+strings.Join(p.Failing, ", "))
		case "conflicts":
			what = append(what, "merge conflicts with its base")
		case "blocked":
			what = append(what, fmt.Sprintf("auto-merge on, though it must not merge before %s has (ccs depends): turn it off until then with gh pr merge --disable-auto %s", prNames(p.openBlocked()), p.URL))
		}
	}
	return fmt.Sprintf("%s (%s) has %s.\nThis session claimed it with ccs claim. If it's yours, deal with it; if not, run: ccs claim %s --release", p.URL, p.Title, strings.Join(what, "; "), p.URL)
}

// nudgeReasons is what to tell a session about p that it hasn't been told
// at this head, given what it was told (nil: nothing yet).
func nudgeReasons(p *WatchedPR, sent *nudgeSent) []string {
	var told map[string]int64
	if sent != nil {
		told = sent.Told
	}
	if sent != nil && sent.Head != p.Head {
		sent = nil // a new head: failing checks and conflicts are news again
	}
	if sent == nil {
		sent = &nudgeSent{}
	}
	var reasons []string
	if newReplies(p.Unanswered, told) {
		reasons = append(reasons, "threads")
	}
	if p.Checks == "failing" && !sent.Checks {
		reasons = append(reasons, "checks")
	}
	if p.Conflicts && !sent.Conflicts {
		reasons = append(reasons, "conflicts")
	}
	if len(p.openBlocked()) > 0 && p.AutoMerge && !sent.Blocked {
		reasons = append(reasons, "blocked")
	}
	return reasons
}

// Nudges: after each pass, ccs watch tells the session that claimed a PR
// (ccs claim) what's wrong with it: review threads waiting on an answer
// (unresolved, the last comment not the operator's; told again only when one
// is new or has a new reviewer comment), failing checks, or conflicts with
// its base. Only live
// owners are told, each once per PR, head and reason, over the session's own
// message socket, in an envelope that says it's an automatic notice from
// ccs watch, never typed by the user. A PR nobody owns gets nothing beyond
// the watcher's usual events.

// NudgeTick nudges the live owners of the watcher's open PRs, records what
// was sent and appends the events. Records of PRs no longer open are dropped.
func NudgeTick(now time.Time) error {
	st, ok := LoadPRWatchState()
	if !ok {
		return nil
	}
	claims := LoadClaims()
	live := LiveByPID()
	var events []any
	err := withNudgeState(func(s *nudgeState) bool {
		changed := false
		for key := range s.Sent {
			pr, _, _ := strings.Cut(key, " ")
			if p := st.PRs[pr]; p == nil || p.State != "open" {
				delete(s.Sent, key)
				changed = true
			}
		}
		urls := make([]string, 0, len(claims.Claims))
		for u := range claims.Claims {
			urls = append(urls, u)
		}
		slices.Sort(urls)
		for _, u := range urls {
			p := st.PRs[u]
			if p == nil || p.State != "open" || p.Draft {
				continue
			}
			for _, c := range claims.Claims[u] {
				if !claimLive(c, live) {
					continue
				}
				key := nudgeKey(u, c.Session)
				reasons := nudgeReasons(p, s.Sent[key])
				if len(reasons) == 0 {
					continue
				}
				sent := s.Sent[key]
				if sent == nil || sent.Head != p.Head {
					var told map[string]int64
					if sent != nil {
						told = sent.Told
					}
					sent = &nudgeSent{Head: p.Head, Told: told}
				}
				if c.Kind == "" && sessions.UsagePaused(c.Session, now) {
					continue
				}
				body := nudgeText(p, reasons)
				var pending *nudgePending
				if c.Kind == transcript.KindCodex && sent.Pending != nil && bytes.Equal(sent.Pending.Key, nudgeFingerprint(p, body)) {
					pending = sent.Pending
					if left := pending.After.Sub(now); left > 0 && left <= 30*time.Minute {
						continue
					}
				}
				name := ownerName(c, live)
				e := NudgeEvent{At: now.UTC().Format(time.RFC3339), Event: "nudged", PR: u, Head: p.Head, Session: name, Reasons: reasons}
				var err error
				var noticeKey string
				if pending != nil {
					noticeKey = pending.NoticeKey
				} else if c.Kind == transcript.KindCodex && CodexPRNudge != nil {
					noticeKey, err = s.reserve(key, *sent, nudgeFingerprint(p, body), now)
					// Replace the reservation even after a definite refusal: that
					// delivery can be tried again immediately on the next pass.
					changed = true
				}
				switch {
				case err != nil:
					// Do not dispatch an untracked attempt.
				case noticeKey != "" && CodexPRNudge == nil:
					continue // never retry a tagged reminder without its identity
				case noticeKey != "":
					err = CodexPRNudge(c.Thread, c.Name, nudgeSender, sessions.CodexNudgeNote+body, noticeKey)
				case pending == nil || !pending.arrived(c.Thread, body):
					err = SendNudge(c, body)
				}
				if err != nil {
					e.Event, e.Error = "nudge_failed", err.Error()
					if c.Kind == transcript.KindCodex && (errors.Is(err, proc.ErrTimedOut) || errors.Is(err, sessions.ErrQueueUnconfirmed)) {
						e.Event = "nudge_unconfirmed"
						delay, since := time.Minute, now
						if pending != nil {
							delay = 2 * min(max(time.Minute, pending.Delay), 15*time.Minute)
							since = pending.Since
						}
						sent.Pending = &nudgePending{Key: nudgeFingerprint(p, body), NoticeKey: noticeKey, Since: since, After: now.Add(delay), Delay: delay}
						s.Sent[key] = sent
						changed = true
					}
					state.LogActivity("nudge %s about %s: %v", name, u, err)
					events = append(events, e)
					continue
				}
				events = append(events, e)
				sent.Pending = nil
				s.Sent[key] = sent
				for _, r := range reasons {
					switch r {
					case "threads":
						sent.Told = maps.Clone(p.Unanswered)
					case "checks":
						sent.Checks = true
					case "conflicts":
						sent.Conflicts = true
					case "blocked":
						sent.Blocked = true
					}
				}
				changed = true
			}
		}
		return changed
	})
	if werr := WriteEventLines(events); err == nil {
		err = werr
	}
	return err
}

// withNudgeState runs f on the nudge record under an exclusive lock and
// saves it if f says it changed (a unique temp file, then a rename).
func withNudgeState(f func(s *nudgeState) bool) error {
	dir := filepath.Dir(NudgesPath())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(nudgesLockPath(), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	var s nudgeState
	if err := state.ReadRecord(NudgesPath(), &s); state.Unreadable(err) {
		return err
	}
	if s.Sent == nil {
		s.Sent = map[string]*nudgeSent{}
	}
	if !f(&s) {
		return nil
	}
	return state.SaveRecord(NudgesPath(), s)
}

// DeliverySnapshot returns false while the watcher is publishing. Older
// watchers have no publication lock. Missing state proves nothing stale.
func DeliverySnapshot() (*PRWatchState, bool) {
	if f, err := os.Open(PRWatchStatePath() + ".publish"); err == nil {
		defer f.Close()
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false
		}
	}
	s, _ := LoadPRWatchState()
	return &s, true
}
