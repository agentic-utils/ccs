package github

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// PRAction is something the user does to a PR from ccs (the ^O popup's PR
// rows): each is one gh command, run as the user.
type PRAction string

const (
	ActMerge     PRAction = "merge"       // gh pr merge --merge: a merge commit, never squash
	ActAutoMerge PRAction = "auto_merge"  // gh pr merge --auto --merge: GitHub merges it once it may
	ActAdmin     PRAction = "admin_merge" // gh pr merge --admin --merge: past checks and reviews
	ActDraft     PRAction = "draft"       // gh pr ready --undo
	ActReady     PRAction = "ready"       // gh pr ready
	ActClose     PRAction = "close"       // gh pr close
	ActReopen    PRAction = "reopen"      // gh pr reopen
)

// Args is the gh command for a on the PR at url.
func (a PRAction) Args(url string) []string {
	switch a {
	case ActMerge:
		return []string{"pr", "merge", url, "--merge"}
	case ActAutoMerge:
		return []string{"pr", "merge", url, "--auto", "--merge"}
	case ActAdmin:
		return []string{"pr", "merge", url, "--admin", "--merge"}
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
// TellErr the notices that couldn't be sent.
type PRActResult struct {
	Err     error
	Info    PRInfo
	InfoOK  bool
	Told    []string
	TellErr []string
}

// ActOnPR runs a on the PR at url with gh, asks GitHub for the PR's state
// again (not the watcher, whose record is now behind), and tells each live
// session that claims it (PRActionNotice). Nothing is told when gh failed.
// It blocks: call it off the UI goroutine.
func ActOnPR(a PRAction, url string) PRActResult {
	var r PRActResult
	if !transcript.PRURL.MatchString(url) {
		r.Err = fmt.Errorf("not a PR address: %s", url)
		return r
	}
	args := a.Args(url)
	if args == nil {
		r.Err = fmt.Errorf("unknown PR action %q", a)
		return r
	}
	if _, err := PRActGH(args...); err != nil {
		r.Err = err
		return r
	}
	if infos, err := PRActLookup(url); err == nil {
		r.Info, r.InfoOK = infos[url]
	}
	r.Told, r.TellErr = tellOwners(a, url)
	return r
}

// PRActGH runs one PR action's gh command, with a deadline; stubbed in tests.
var PRActGH = func(args ...string) ([]byte, error) { return RunGH(args...) }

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

// PRActionText is what an owning session is told.
func PRActionText(a PRAction, url string) string {
	s := fmt.Sprintf("The user %s %s from ccs.", map[PRAction]string{
		ActMerge:     "merged",
		ActAutoMerge: "turned on auto-merge (merge commit) for",
		ActAdmin:     "merged, as admin past checks and reviews,",
		ActDraft:     "turned back to a draft",
		ActReady:     "marked ready for review",
		ActClose:     "closed",
		ActReopen:    "reopened",
	}[a], url)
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
		return sessions.CodexQueue(c.Thread, sessions.CodexNudgeNote+text)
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
func tellOwners(a PRAction, url string) (told, failed []string) {
	claims := LoadClaims().Claims[url]
	if len(claims) == 0 {
		return nil, nil
	}
	live := LiveByPID()
	seen := map[string]bool{}
	text := PRActionText(a, url)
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
