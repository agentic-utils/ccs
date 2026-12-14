package sessions

import (
	"path/filepath"
	"strconv"
	"strings"

	"github.com/agentic-utils/ccs/internal/proc"
)

// ResumeStart is a resume of a Claude Code session still starting in a
// terminal tab: a claude (or the cswap run in front of it) on TTY was started
// with --resume of that session, and nothing on that tab has registered a
// session file yet. Claude writes its <pid>.json only once any question it
// opens with is answered (folder trust under a cswap profile that never
// trusted the folder, say), so until then the session isn't live and Enter
// would open another copy. PID is one of its processes, for focusing the tab.
type ResumeStart struct {
	PID int
	TTY string // as ps names it, "ttys003"
}

// ResumesStarting is every Claude Code session being resumed in a terminal
// tab that is still starting (ResumeStart), by session id. Read from the
// process listing alone, so it holds across a ccs restart or a second ccs
// with nothing saved; every profile's session files are checked
// (SessionsDirs), since the resume may run under a cswap profile's
// CLAUDE_CONFIG_DIR. Once a session file appears on that tab, or the process
// goes, normal liveness takes over.
func ResumesStarting() map[string]ResumeStart {
	out, err := proc.PsAll()
	if err != nil {
		return nil
	}
	return resumesStartingIn(out, registeredPIDs())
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
// command" lines) and the pids that have a session file.
func resumesStartingIn(listing string, registered map[string]bool) map[string]ResumeStart {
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
