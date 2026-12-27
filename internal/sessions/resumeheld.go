package sessions

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Holder is a live process that already has a conversation open: resuming
// it again would put two agents on one transcript, each writing over the
// other's turns.
type Holder struct {
	PID  int
	TTY  string // "" when it has none, or it couldn't be read
	Name string // its session name, when a session file gives one
	How  string // what showed it: its session file, or its command line
}

// errText says who holds id, for a refused resume.
func (h Holder) errText(id string, forceHint bool) string {
	where := ""
	if h.TTY != "" && h.TTY != "??" {
		where = " on " + h.TTY
	}
	name := ""
	if h.Name != "" {
		name = " (" + h.Name + ")"
	}
	msg := fmt.Sprintf("conversation %s is already open in pid %d%s%s, by %s: resuming it again would put two processes on one transcript. Switch to that tab, or close it first", id, h.PID, name, where, h.How)
	if forceHint {
		msg += "; pass --force (force on the tool) only if you're sure"
	}
	return msg
}

// ResumeHolder is the live process, other than any in skip, that holds the
// conversation id of kind ("" Claude Code, transcript.KindCodex,
// transcript.KindAgy): a running session whose session file (or Codex
// thread, or agy conversation) is id, or a process whose command line
// resumes it, which covers a claude still at a folder-trust prompt with no
// session file yet. A fork (--fork-session) starts a conversation of its
// own, so it holds nothing. Stubbed in tests.
var ResumeHolder = func(id, kind string, skip ...int) (Holder, bool) {
	skipped := func(pid int) bool {
		if pid == os.Getpid() {
			return true
		}
		for _, s := range skip {
			if s == pid {
				return true
			}
		}
		return false
	}
	for sid, s := range ScanSessions(nil) {
		if sid != id || skipped(s.PID) {
			continue
		}
		return Holder{PID: s.PID, TTY: proc.TTYOf(s.PID), Name: s.Stat.Name, How: "its session file"}, true
	}
	proc.Fresh() // a resume opened moments ago must show
	out, err := proc.PsAll()
	if err != nil {
		return Holder{}, false
	}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		pid, err := strconv.Atoi(f[0])
		if err != nil || skipped(pid) || !resumesID(f[2:], id, kind) {
			continue
		}
		return Holder{PID: pid, TTY: f[1], How: "its command line (" + filepath.Base(f[2]) + " resuming it)"}, true
	}
	return Holder{}, false
}

// resumesID: a process with command line args is an agent of kind resuming
// (or starting under) conversation id.
func resumesID(args []string, id, kind string) bool {
	bin := filepath.Base(args[0])
	var flags []string
	switch kind {
	case transcript.KindCodex:
		if !strings.Contains(bin, "codex") {
			return false
		}
		// codex resume <id>; codex fork <id> starts a thread of its own.
		for i := 1; i+1 < len(args); i++ {
			if args[i] == "resume" && args[i+1] == id {
				return true
			}
		}
		return false
	case transcript.KindAgy:
		if !strings.Contains(bin, "agy") {
			return false
		}
		flags = []string{"--conversation"}
	default:
		if !strings.Contains(bin, "claude") && !strings.Contains(bin, "cswap") && bin != "node" && bin != "bun" {
			return false
		}
		flags = []string{"--resume", "-r", "--session-id"}
	}
	held := false
	for i, a := range args[1:] {
		if a == "--fork-session" {
			return false
		}
		for _, fl := range flags {
			if a == fl+"="+id || (a == fl && i+2 < len(args) && args[i+2] == id) {
				held = true
			}
		}
	}
	return held
}

// CheckTranscriptClosed checks for Claude writers just before a file is
// replaced. An idle writer can keep using the old inode after a rename,
// even though the file size and modification time have not changed.
func CheckTranscriptClosed(id string) error {
	if id == "" {
		return fmt.Errorf("cannot identify the conversation")
	}
	proc.Fresh()
	listing, err := proc.PsAll()
	if err != nil {
		return fmt.Errorf("cannot check whether the conversation is open: %w", err)
	}
	self := strconv.Itoa(os.Getpid())
	for _, line := range strings.Split(listing, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || f[0] == self {
			continue
		}
		if resumesID(f[2:], id, "") || resumedID(f[2:]) == id {
			return fmt.Errorf("it is open or starting in Claude Code. Close it first")
		}
	}
	if ClaudeRunning()[id] {
		return fmt.Errorf("it is open in Claude Code. Close it first")
	}
	return nil
}
