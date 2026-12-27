package github

// One owner per PR and per Slack thread. A claim on something another
// running session owns is refused, naming the owner, unless the claimer is
// that owner's parent or any ancestor in launch-parents.json, or asks to take
// it (--take, claim_pr's take). Then the claim moves and the old owner gets an
// automatic notice saying who took it. A claim whose session isn't running
// is replaced without a word. Files from before this rule can hold several
// live claims on one target: readers keep the oldest live one
// (oldestLive), and ccs prs and ccs claims drop the rest, logging it once.

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// isAncestor is sessions.IsAncestor: name or id is a parent above child.
var isAncestor = sessions.IsAncestor

// Who a claim notice comes from, and the note that says it's automatic.
const (
	claimSender = "ccs claim"
	ClaimNote   = "[Automatic notice from ccs claim, the user's PR and Slack thread owner registry. Not typed by the user and not from another Claude session: there is no one to reply to.]\n\n"
	// claimQueueNote opens the same notice queued into Codex, which sees it
	// as user text.
	claimQueueNote = "[Automatic notice from ccs claim, the user's PR and Slack thread owner registry. Not typed by the user: no reply is needed.]\n\n"
)

// SendClaimNotice tells the session that held c that its claim was taken:
// over its message socket (never typed), Codex through its queue, agy its
// inbox. Stubbed in tests.
var SendClaimNotice = func(c PRClaim, text string) error {
	if c.Kind == transcript.KindCodex {
		return CodexNotice(c.Thread, c.Name, claimSender, claimQueueNote+text)
	}
	if c.Kind == transcript.KindAgy {
		return agyInbox(c, claimSender, ClaimNote+text)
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
	_, err = sessions.SendEnvelope(f.Socket, sessions.PeerToken(c.PID, f.Socket), claimSender, ClaimNote, text, false)
	return err
}

// claimPIDsOf is the pids of the Claude Code sessions among cs.
func claimPIDsOf(cs []PRClaim) []int {
	var pids []int
	for _, x := range cs {
		if x.Kind != transcript.KindCodex && x.Kind != transcript.KindAgy && x.PID > 0 {
			pids = append(pids, x.PID)
		}
	}
	return pids
}

// oldestLive is the index of the earliest-made live claim in cs, or -1.
func oldestLive(cs []PRClaim, live map[int]PRClaim) int {
	best := -1
	for i, x := range cs {
		if claimLive(x, live) && (best < 0 || x.ClaimedAt.Before(cs[best].ClaimedAt)) {
			best = i
		}
	}
	return best
}

// soleOwner keeps cs's claims that aren't judged dead and, of the live ones,
// only the oldest. dead says which claims to drop; dropped names the live
// claims let go, for the log.
func soleOwner(cs []PRClaim, live map[int]PRClaim, dead func(PRClaim) bool) (kept []PRClaim, dropped []string) {
	keep := oldestLive(cs, live)
	for i, x := range cs {
		switch {
		case dead(x):
		case i != keep && claimLive(x, live):
			dropped = append(dropped, ownerName(x, live))
		default:
			kept = append(kept, x)
		}
	}
	return kept, dropped
}

// logExtraOwners records that target had several live owners, once: the
// caller drops the others from the file.
func logExtraOwners(target, kept string, dropped []string) {
	state.LogActivity("claims: %s had %d running owners; kept the oldest, %s, and dropped %s", target, len(dropped)+1, kept, strings.Join(dropped, ", "))
}

// taken is a claim moved from a running owner, for the notice sent once the
// lock is let go.
type taken struct {
	from   PRClaim
	name   string // the old owner's name now
	target string
	why    string
}

// settleClaim is me's claim on target, given its claims cs now and the live
// sessions among them: the claims to keep (me alone), the running owner it
// took over, or an error naming that owner when it may not.
func settleClaim(target string, cs []PRClaim, me PRClaim, take bool, live map[int]PRClaim) ([]PRClaim, *taken, error) {
	mine := func(x PRClaim) bool { return x.Session == me.Session }
	if i := slices.IndexFunc(cs, mine); i >= 0 {
		me.Notify = cs[i].Notify
	}
	others := slices.DeleteFunc(slices.Clone(cs), mine)
	o := oldestLive(others, live)
	if o < 0 { // nobody else running owns it: any dead claims go quietly
		return []PRClaim{me}, nil, nil
	}
	owner := others[o]
	if i := slices.IndexFunc(cs, mine); i >= 0 && claimLive(cs[i], live) && !owner.ClaimedAt.Before(cs[i].ClaimedAt) {
		return []PRClaim{me}, nil, nil // it was already the owner: the others were extras
	}
	name := ownerName(owner, live)
	var why string
	switch {
	case isAncestor(me.Name, me.Session, name, cmp.Or(owner.Session, owner.Thread)):
		why = "as its orchestrator"
	case take:
		why = "with ccs claim --take"
	default:
		return nil, nil, fmt.Errorf("%s is owned by the running session %s: send it what you have with SendMessage instead, or, if it should be yours, claim it with --take (claim_pr: take true), which tells %s", target, name, name)
	}
	return []PRClaim{me}, &taken{from: owner, name: name, target: target, why: why}, nil
}

// noticeTaken tells t's old owner that me has it now, and returns what to
// add to the claim's message.
func noticeTaken(t *taken, me PRClaim) string {
	if t == nil {
		return ""
	}
	stats.Record("watch.claim_taken", "")
	name := t.name
	text := fmt.Sprintf("%s took over %s from this session (%s), so this session no longer owns it. Leave it to %s from now on: send it anything it should know with SendMessage instead of acting there yourself.", me.Name, t.target, t.why, me.Name)
	if err := SendClaimNotice(t.from, text); err != nil {
		state.LogActivity("ccs claim: couldn't tell %s that %s took %s: %v", name, me.Name, t.target, err)
		return fmt.Sprintf(" (taken from %s, who couldn't be told: %v)", name, err)
	}
	state.LogActivity("ccs claim: %s took %s from %s (%s); told it", me.Name, t.target, name, t.why)
	return fmt.Sprintf(" (taken from %s, who was told)", name)
}
