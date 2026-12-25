package sessions

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// ResumeStart is a resume of a Claude Code session still starting in a
// terminal tab: a claude (or the cswap run in front of it) on TTY was started
// with --resume of that session, and nothing on that tab has registered a
// session file yet. Claude writes its <pid>.json only once any question it
// opens with is answered (folder trust under a cswap profile that never
// trusted the folder, say), so until then the session isn't live and Enter
// would open another copy. PID is one of its processes, for focusing the tab.
type ResumeStart struct {
	PID   int
	TTY   string    // as ps names it, "ttys003"
	Since time.Time // when that process started, zero if ps can't say
}

// Stuck: it has been starting past StartingGrace, as a launch's tab is
// (StartingTab.Stuck); never with no start time.
func (r ResumeStart) Stuck(now time.Time) bool {
	return !r.Since.IsZero() && state.AwakeFor(r.Since, now, StartingGrace)
}

// ResumesStarting is every Claude Code session being resumed in a terminal
// tab that is still starting (ResumeStart), by session id. Read from the
// process listing alone, so it holds across a ccs restart or a second ccs
// with nothing saved; every profile's session files are checked
// (SessionsDirs), since the resume may run under a cswap profile's
// CLAUDE_CONFIG_DIR. Once a session file appears on that tab, or the process
// goes, normal liveness takes over. Only yours: one of a session with no
// transcript here, or on a tab whose claude runs under a home or config
// folder ccs doesn't read (otherHome), as a test's throwaway home does, is
// left out.
func ResumesStarting() map[string]ResumeStart {
	out, err := proc.PsAll()
	if err != nil {
		return nil
	}
	starting := resumesStartingIn(out, registeredPIDs(), func(pid int, id string) bool {
		return transcript.TranscriptPath(id) != "" && !otherHome(pid)
	})
	if len(starting) == 0 {
		return starting
	}
	pids := make(map[string]int, len(starting))
	for _, r := range starting {
		pids[strconv.Itoa(r.PID)] = r.PID
	}
	at := proc.ProcessStartTimes(pids)
	for id, r := range starting {
		r.Since = at[r.PID]
		starting[id] = r
	}
	return starting
}

// otherHome: pid is a claude whose config folder, CLAUDE_CONFIG_DIR or
// .claude in its HOME, is none of those ccs reads (SessionsDirs). False when
// its environment can't be read, or isn't a claude's.
func otherHome(pid int) bool {
	env, ok := ClaudeEnv(pid)
	if !ok {
		return false
	}
	dir, under := env["CLAUDE_CONFIG_DIR"], ""
	if dir == "" {
		dir, under = env["HOME"], ".claude"
	}
	if dir == "" {
		return false
	}
	for _, s := range SessionsDirs() {
		ours := filepath.Dir(s)
		if followed(filepath.Join(dir, under)) == followed(ours) || strings.HasPrefix(ours, dir+" ") { // ps cuts a value at its first space
			return false
		}
	}
	return true
}

// followed is p with its links resolved, p itself when it can't be.
func followed(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// devTTY is a tty as ps names it ("ttys003") as a launch records it
// ("/dev/ttys003").
func devTTY(tty string) string {
	if tty == "" || strings.HasPrefix(tty, "/dev/") {
		return tty
	}
	return "/dev/" + tty
}

// WithResumes is tabs (launches still starting) and resumes (ResumesStarting)
// as one list: a launch whose tab runs one of the resumes (ccs restart,
// which resumes through a launch) gets that session's id and pid, and every other
// resume is a StartingTab of its own, by its session id with no name (the
// caller names it from its conversation), kind claude, its tab and its
// process's start. A resume ps gives no start for takes now as its start,
// so it is never called stuck.
func WithResumes(tabs []StartingTab, resumes map[string]ResumeStart) []StartingTab {
	if len(resumes) == 0 {
		return tabs
	}
	onTTY := make(map[string]int, len(tabs))
	for i, t := range tabs {
		onTTY[t.TTY] = i
	}
	ids := make([]string, 0, len(resumes))
	for id := range resumes {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	out := slices.Clone(tabs)
	for _, id := range ids {
		r := resumes[id]
		tty := devTTY(r.TTY)
		if i, ok := onTTY[tty]; ok {
			out[i].SessionID, out[i].PID = id, r.PID
			continue
		}
		since := r.Since
		if since.IsZero() {
			since = time.Now()
		}
		out = append(out, StartingTab{SessionID: id, PID: r.PID, Kind: "claude", TTY: tty, Since: since})
	}
	return out
}

// WithoutResumed is tabs less the launches whose tab runs one of resumes:
// the list shows those on the resumed session's own row (ccs restart).
func WithoutResumed(tabs []StartingTab, resumes map[string]ResumeStart) []StartingTab {
	if len(resumes) == 0 || len(tabs) == 0 {
		return tabs
	}
	resumed := make(map[string]bool, len(resumes))
	for _, r := range resumes {
		resumed[devTTY(r.TTY)] = true
	}
	return slices.DeleteFunc(slices.Clone(tabs), func(t StartingTab) bool { return resumed[t.TTY] })
}

// registeredPIDs is every pid with a session file in any profile, alive or
// not: a leftover file of a dead pid can't belong to a process in the
// listing unless the pid was recycled, and then the worst case is a starting
// resume shown as not starting, which is what ccs did before.
func registeredPIDs() map[string]bool {
	pids := map[string]bool{}
	for _, f := range SessionFiles() {
		pid := strings.TrimSuffix(filepath.Base(f), ".json")
		if _, err := strconv.Atoi(pid); err == nil {
			pids[pid] = true
		}
	}
	return pids
}

// resumesStartingIn reads ResumesStarting from a PsAll listing ("pid tty
// command" lines), the pids that have a session file and which processes
// resume a session of yours: one that doesn't takes its whole tab with it.
func resumesStartingIn(listing string, registered map[string]bool, yours func(pid int, id string) bool) map[string]ResumeStart {
	type row struct {
		pid int
		tty string
		id  string
	}
	var rows []row
	done := map[string]bool{} // ttys with a registered session on them
	for _, line := range strings.Split(listing, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		tty := f[1]
		if tty == "??" || tty == "-" {
			continue // no terminal: an app's session, nothing to focus
		}
		if registered[f[0]] {
			done[tty] = true
			continue
		}
		pid, err := strconv.Atoi(f[0])
		if err != nil {
			continue
		}
		if id := resumedID(f[2:]); id != "" {
			rows = append(rows, row{pid, tty, id})
		}
	}
	starting := map[string]ResumeStart{}
	for _, r := range rows {
		if !done[r.tty] && !yours(r.pid, r.id) {
			done[r.tty] = true
		}
	}
	for _, r := range rows {
		if done[r.tty] {
			continue
		}
		if s, ok := starting[r.id]; !ok || r.pid < s.PID { // the first started: cswap before its claude
			starting[r.id] = ResumeStart{PID: r.pid, TTY: r.tty}
		}
	}
	return starting
}

// resumedID is the session a command line resumes: --resume <id>,
// --resume=<id> or -r <id> after a claude or cswap program word (a login
// shell's -c line counts, its words split the same way). "" for anything
// else, ccs itself included, for a fork, which is a new session, and for a
// claude -p, which never registers.
func resumedID(args []string) string {
	if len(args) == 0 || filepath.Base(args[0]) == "ccs" {
		return ""
	}
	prog, id := false, ""
	for i, a := range args {
		switch base := filepath.Base(a); {
		case base == "claude" || base == "cswap":
			prog = true
		case !prog:
		case a == "--fork-session", a == "-p", a == "--print": // a new session, or a headless run with no session file to wait for
			return ""
		case (a == "--resume" || a == "-r") && i+1 < len(args) && id == "":
			id = args[i+1]
		case strings.HasPrefix(a, "--resume=") && id == "":
			id = strings.TrimPrefix(a, "--resume=")
		}
	}
	id = strings.Trim(id, `'"`)
	if strings.HasPrefix(id, "-") || strings.ContainsAny(id, "/ ") {
		return ""
	}
	return id
}
