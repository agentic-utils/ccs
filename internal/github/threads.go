package github

import (
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// Slack thread claims: one owner per Slack thread, as for PRs. A thread is
// slack:<channel id>/<thread ts>, kept in ClaimsFile.Threads beside the PR
// claims, under the same lock and with the same rules: a second session's
// claim is kept beside the first, a claim ends when its session stops, and
// --release drops it. A thread never ends by itself, and ccs watch never
// claims one, so there is nothing to keep it from claiming back.

// ThreadPrefix starts a Slack thread's key.
const ThreadPrefix = "slack:"

var (
	slackChannel = regexp.MustCompile(`^[CDG][A-Z0-9]{2,}$`)
	slackTS      = regexp.MustCompile(`^\d{9,11}\.\d{6}$`)
	// a permalink's message id: p and the ts without its dot
	slackPermaTS = regexp.MustCompile(`^p(\d{9,11})(\d{6})$`)
)

// ParseThread reads a Slack thread as slack:<channel>/<ts> or a Slack
// permalink (https://<workspace>.slack.com/archives/<channel>/p<ts>, its
// thread_ts when it links a reply), and returns its key, slack:<channel>/<ts>.
func ParseThread(s string) (string, bool) {
	s = strings.TrimSpace(s)
	var ch, ts string
	if rest, ok := strings.CutPrefix(s, ThreadPrefix); ok {
		ch, ts, _ = strings.Cut(rest, "/")
	} else if u, err := url.Parse(s); err == nil && u.Scheme == "https" && (u.Host == "slack.com" || strings.HasSuffix(u.Host, ".slack.com")) {
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) != 3 || parts[0] != "archives" {
			return "", false
		}
		ch = parts[1]
		if t := u.Query().Get("thread_ts"); t != "" {
			ts = t
		} else if m := slackPermaTS.FindStringSubmatch(parts[2]); m != nil {
			ts = m[1] + "." + m[2]
		}
	}
	if !slackChannel.MatchString(ch) || !slackTS.MatchString(ts) {
		return "", false
	}
	return ThreadPrefix + ch + "/" + ts, true
}

// IsThreadRef: s names a Slack thread rather than a PR.
func IsThreadRef(s string) bool {
	s = strings.TrimSpace(s)
	return strings.HasPrefix(s, ThreadPrefix) || strings.Contains(s, "slack.com/")
}

// claimThread is ClaimAs for a Slack thread.
func claimThread(raw, name string, release bool, now time.Time) (string, error) {
	key, ok := ParseThread(raw)
	if !ok {
		return "", fmt.Errorf("not a Slack thread: %s (want slack:<channel id>/<thread ts> or a Slack link)", raw)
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
	err = WithClaims(func(c *ClaimsFile) bool {
		mine := func(x PRClaim) bool { return x.Session == me.Session }
		has := slices.ContainsFunc(c.Threads[key], mine)
		if release {
			if !has {
				msg = fmt.Sprintf("%s hadn't claimed %s", me.Name, key)
				return false
			}
			c.Threads[key] = slices.DeleteFunc(slices.Clone(c.Threads[key]), mine)
			if len(c.Threads[key]) == 0 {
				delete(c.Threads, key)
			}
			msg = fmt.Sprintf("%s released %s", me.Name, key)
			return true
		}
		if c.Threads == nil {
			c.Threads = map[string][]PRClaim{}
		}
		me.ClaimedAt = now
		if i := slices.IndexFunc(c.Threads[key], mine); i >= 0 { // the same session again: refresh its process and name
			c.Threads[key][i] = me
		} else {
			c.Threads[key] = append(c.Threads[key], me)
		}
		msg = fmt.Sprintf("%s owns %s", me.Name, key)
		if others := len(c.Threads[key]) - 1; others > 0 {
			msg += fmt.Sprintf(" (also claimed by %d other session(s): see ccs claims)", others)
		}
		return true
	})
	return msg, err
}

// ClaimRow is one claimed PR or Slack thread, with its live owners.
type ClaimRow struct {
	Target    string    `json:"target"` // the PR's address or slack:<channel>/<ts>
	Kind      string    `json:"kind"`   // pr or slack_thread
	Owners    []string  `json:"owners"`
	Detail    []PROwner `json:"owners_detail"`
	Contested bool      `json:"contested,omitempty"`
}

// threadPIDs is the pids of the Claude Code sessions holding thread claims.
func threadPIDs(c ClaimsFile) []int {
	var pids []int
	for _, cs := range c.Threads {
		for _, x := range cs {
			if x.Kind != transcript.KindCodex && x.Kind != transcript.KindAgy && x.PID > 0 {
				pids = append(pids, x.PID)
			}
		}
	}
	return pids
}

// ownersOf is the live owners among cs, in claim order.
func ownersOf(cs []PRClaim, live map[int]PRClaim) []PROwner {
	out := []PROwner{}
	for _, x := range cs {
		if claimLive(x, live) {
			out = append(out, OwnerOf(x, live))
		}
	}
	return out
}

func claimRow(target, kind string, owners []PROwner) ClaimRow {
	r := ClaimRow{Target: target, Kind: kind, Owners: []string{}, Detail: owners, Contested: len(owners) > 1}
	for _, o := range owners {
		r.Owners = append(r.Owners, o.Name)
	}
	return r
}

// Claims lists every claim with a live owner, threads and (unless
// threadsOnly) PRs, from claims.json alone: it never asks GitHub, so a PR
// that merged since its last check may still show. Thread claims whose
// session stopped are dropped from the file as they're found.
func Claims(threadsOnly bool) ([]ClaimRow, error) {
	c := LoadClaims()
	asked := threadPIDs(c)
	live := LiveAmong(append(claimPIDs(c), asked...))
	rows := []ClaimRow{}
	for key, cs := range c.Threads {
		if o := ownersOf(cs, live); len(o) > 0 {
			rows = append(rows, claimRow(key, "slack_thread", o))
		}
	}
	if !threadsOnly {
		for pr, cs := range c.Claims {
			if o := ownersOf(cs, live); len(o) > 0 {
				rows = append(rows, claimRow(pr, "pr", o))
			}
		}
	}
	slices.SortFunc(rows, func(a, b ClaimRow) int {
		return cmp.Or(strings.Compare(b.Kind, a.Kind), strings.Compare(a.Target, b.Target))
	})
	return rows, pruneThreads(live, asked)
}

// pruneThreads drops thread claims whose session no longer runs in the
// same process, judging only the pids asked about (live's answer): a claim
// made since then is kept. A PR's are pruned by ccs prs, which also knows
// when it ended.
func pruneThreads(live map[int]PRClaim, asked []int) error {
	if len(LoadClaims().Threads) == 0 {
		return nil
	}
	return WithClaims(func(c *ClaimsFile) bool {
		changed := false
		for key, cs := range c.Threads {
			kept := slices.DeleteFunc(slices.Clone(cs), func(x PRClaim) bool {
				codexOrAgy := x.Kind == transcript.KindCodex || x.Kind == transcript.KindAgy
				return (codexOrAgy || slices.Contains(asked, x.PID)) && !claimLive(x, live)
			})
			if len(kept) == len(cs) {
				continue
			}
			changed = true
			if len(kept) == 0 {
				delete(c.Threads, key)
			} else {
				c.Threads[key] = kept
			}
		}
		return changed
	})
}

// OwnersOfTarget is the live sessions that claim a PR or a Slack thread.
func OwnersOfTarget(target string) (ClaimRow, error) {
	c := LoadClaims()
	if IsThreadRef(target) {
		key, ok := ParseThread(target)
		if !ok {
			return ClaimRow{}, fmt.Errorf("not a Slack thread: %s (want slack:<channel id>/<thread ts> or a Slack link)", target)
		}
		live := LiveAmong(threadPIDs(c))
		return claimRow(key, "slack_thread", ownersOf(c.Threads[key], live)), nil
	}
	pr := strings.TrimSpace(target)
	if !transcript.PRURL.MatchString(pr) {
		return ClaimRow{}, fmt.Errorf("not a GitHub PR address or a Slack thread: %s", target)
	}
	live := LiveAmong(claimPIDs(c))
	return claimRow(pr, "pr", ownersOf(c.Claims[pr], live)), nil
}

// moveThreads gives every thread the session from claimed to the running
// session called to, and drops from's claims: a handover close.
func moveThreads(from, to string) ([]string, error) {
	var keys []string
	for key, cs := range LoadClaims().Threads {
		if slices.ContainsFunc(cs, func(c PRClaim) bool { return c.Session == from || c.Thread == from }) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	now := time.Now()
	var moved []string
	var errs []error
	for _, key := range keys {
		if _, err := claimThread(key, to, false, now); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", key, err))
			continue
		}
		moved = append(moved, key)
	}
	err := WithClaims(func(c *ClaimsFile) bool {
		changed := false
		for _, key := range moved {
			kept := slices.DeleteFunc(slices.Clone(c.Threads[key]), func(x PRClaim) bool { return x.Session == from || x.Thread == from })
			if len(kept) != len(c.Threads[key]) {
				c.Threads[key], changed = kept, true
			}
		}
		return changed
	})
	return moved, errors.Join(append(errs, err)...)
}

// claimsText is ccs claims and ccs claims <target> for people.
func claimsText(rows []ClaimRow) string {
	if len(rows) == 0 {
		return "no running session claims anything\n"
	}
	var b strings.Builder
	for _, r := range rows {
		owner := strings.Join(r.Owners, ", ")
		switch {
		case len(r.Owners) == 0:
			owner = "UNOWNED"
		case r.Contested:
			owner = "CONTESTED: " + owner
		}
		fmt.Fprintf(&b, "%s  [%s]\n", r.Target, owner)
	}
	return b.String()
}

// RunClaims is `ccs claims [--json] [--threads] [<PR or thread>]`.
func RunClaims(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("claims", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print JSON")
	threads := fs.Bool("threads", false, "only Slack thread claims")
	fs.Usage = func() {
		fmt.Fprintf(stderr, "Usage: ccs claims [--json] [--threads] [<PR URL or Slack thread>]\n\nList what running sessions claim (ccs claim): Slack threads, then PRs, each\nwith its owners, flagging two or more as contested. With a PR or a thread\n(slack:<channel id>/<thread ts>, or a Slack link), say who owns that one.\nReads claims.json only, never GitHub (ccs prs has each PR's status).\n\n")
		fs.PrintDefaults()
	}
	var targets []string
	for len(args) > 0 { // flags may come after the target
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return 0
			}
			return 2
		}
		args = fs.Args()
		if len(args) > 0 {
			targets, args = append(targets, args[0]), args[1:]
		}
	}
	if len(targets) > 1 {
		fs.Usage()
		return 2
	}
	var rows []ClaimRow
	if len(targets) == 1 {
		r, err := OwnersOfTarget(targets[0])
		if err != nil {
			fmt.Fprintln(stderr, "ccs claims:", err)
			return 1
		}
		rows = []ClaimRow{r}
	} else {
		var err error
		if rows, err = Claims(*threads); err != nil {
			fmt.Fprintln(stderr, "ccs claims: couldn't drop ended claims:", err) // the list is still right
		}
	}
	if *asJSON {
		var b []byte
		if len(targets) == 1 {
			b, _ = json.MarshalIndent(rows[0], "", "  ")
		} else {
			b, _ = json.MarshalIndent(rows, "", "  ")
		}
		fmt.Fprintln(stdout, string(b))
		return 0
	}
	fmt.Fprint(stdout, claimsText(rows))
	return 0
}
