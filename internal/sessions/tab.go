package sessions

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
)

// Which terminal a tty belongs to. AppleScript that names iTerm makes macOS
// ask the user to let ccs control it, once per app that asks (and, as far as
// ccs's releases go, again after an update), so ccs asks iTerm only about a
// tty that may be iTerm's. $TMUX doesn't settle it: ccs watch runs under
// launchd with no $TMUX while the sessions it closes are in tmux, and a ccs
// in tmux inside iTerm has both. So tmux itself is asked first, then the
// process tree.

// Tab is the terminal tab on a tty, looked up (FindTab) while the session in
// it still runs: once it has gone, its tmux pane usually has too, and
// nothing says whose the tty was.
type Tab struct {
	TTY      string
	pane     *paneRef // its tmux pane, nil when it's in none ccs can reach
	notITerm bool     // another terminal's, or tmux's: never ask iTerm
}

// paneRef is a pane by its id, which its server never uses twice, with the
// server's pid, so a pane of a server started since is never taken for it.
type paneRef struct {
	server []string // tmux's options naming the server, none for the plain one
	id     string
	srvPID string
}

// TabClose is what came of closing a tab.
type TabClose int

const (
	TabNotFound TabClose = iota // no tab found, or it couldn't be closed
	TabClosed
	TabGone // it had already closed itself
)

// ttyGone: tty's device no longer exists. macOS removes it as soon as the
// terminal lets go of it, so its tab has closed. Stubbed in tests.
var ttyGone = func(tty string) bool {
	_, err := os.Stat(tty)
	return os.IsNotExist(err)
}

// ttyHost is the terminal app or tmux server tty belongs to: HostProcOf the
// first process on it (the one whose parent isn't on it, so an app's binary
// run inside the tab is never taken for its terminal). nil when unknown.
func ttyHost(tty string) *HostProc {
	all, err := proc.PsAll()
	if err != nil {
		return nil
	}
	tree, err := proc.PsTree()
	if err != nil {
		return nil
	}
	short := strings.TrimPrefix(tty, "/dev/")
	on := map[string]bool{}
	for _, line := range strings.Split(all, "\n") {
		if f := strings.Fields(line); len(f) >= 2 && f[1] == short {
			on[f[0]] = true
		}
	}
	for _, line := range strings.Split(tree, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || !on[f[0]] || on[f[1]] {
			continue
		}
		if pid, err := strconv.Atoi(f[0]); err == nil {
			if h := HostProcOf(pid); h != nil {
				return h
			}
		}
	}
	return nil
}

// notITerms: h is known, and isn't iTerm.
func notITerms(h *HostProc) bool { return h != nil && !strings.HasPrefix(h.Name, "iTerm") }

// mayBeITerm: tty is worth asking iTerm about: it still exists, and nothing
// says it's another terminal's.
func mayBeITerm(tty string) bool { return !ttyGone(tty) && !notITerms(ttyHost(tty)) }

// paneOn is the pane on tty in a tmux server (nil: the one plain tmux
// reaches, $TMUX's or the default), nil when it has none.
func paneOn(server []string, tty string) (*paneRef, error) {
	args := append(append([]string{}, server...), "list-panes", "-a", "-F", "#{pane_tty} #{pane_id} #{pid}")
	out, err := TmuxRun(args...)
	if err != nil {
		return nil, err
	}
	id, srv, _ := strings.Cut(TmuxPaneForTTY(out, tty), " ")
	if id == "" {
		return nil, nil
	}
	return &paneRef{server, id, srv}, nil
}

// serverArgs are tmux's options for a server by HostProc.Socket: a path, a
// name, or "" for the default one (said outright, since plain tmux means
// $TMUX's server).
func serverArgs(socket string) []string {
	switch {
	case socket == "":
		return []string{"-L", "default"}
	case filepath.IsAbs(socket):
		return []string{"-S", socket}
	}
	return []string{"-L", socket}
}

// FindTab says whose tab tty is: a pane of the tmux server plain tmux
// reaches, else of the one its processes run under, else what the process
// tree says. It never asks iTerm.
func FindTab(tty string) Tab {
	t := Tab{TTY: tty}
	if t.pane, _ = paneOn(nil, tty); t.pane != nil {
		t.notITerm = true
		return t
	}
	h := ttyHost(tty)
	t.notITerm = notITerms(h)
	if h != nil && h.Name == "tmux" {
		t.pane, _ = paneOn(serverArgs(h.Socket), tty)
	}
	return t
}

// CloseTab closes the tmux pane or iTerm session t names. Stubbed in tests.
var CloseTab = realCloseTab

func realCloseTab(t Tab) TabClose {
	switch {
	case t.pane != nil:
		return closePane(t)
	case ttyGone(t.TTY):
		return TabGone
	case t.notITerm:
		return TabNotFound
	case tabWentToo(t.TTY):
		return TabGone
	case !ITermRunning(): // naming it in AppleScript would start it
		return TabNotFound
	}
	as := fmt.Sprintf(`tell application "iTerm2"
	repeat with w in windows
		repeat with t in tabs of w
			repeat with s in sessions of t
				if tty of s is %q then
					tell s to close
					return "closed"
				end if
			end repeat
		end repeat
	end repeat
end tell`, t.TTY)
	out, err := proc.RunBounded(5*time.Second, nil, "osascript", "-e", as)
	if err == nil && strings.TrimSpace(string(out)) == "closed" {
		return TabClosed
	}
	return TabNotFound
}

// closePane kills t's pane by its id, only while it is still the pane it was
// when looked up: the same id and tty on the same server.
func closePane(t Tab) TabClose {
	still := func() (there, known bool) {
		p, err := paneOn(t.pane.server, t.TTY)
		if err != nil { // its last pane gone, the server goes too
			return false, ttyGone(t.TTY)
		}
		return p != nil && p.id == t.pane.id && p.srvPID == t.pane.srvPID, true
	}
	there, known := still()
	if there {
		if _, err := TmuxRun(append(append([]string{}, t.pane.server...), "kill-pane", "-t", t.pane.id)...); err == nil {
			return TabClosed
		}
		there, known = still() // it may have gone in between
	}
	if !there && known {
		return TabGone
	}
	return TabNotFound
}

// tabWentToo waits up to TabGoneWait for tty to go after the session that
// was in it: a claude exec'd in place of the tab's shell takes the tab with
// it, once its login has exited. A shell still there keeps the tab open, so
// there's no waiting then.
func tabWentToo(tty string) bool {
	deadline := time.Now().Add(TabGoneWait)
	for !ttyGone(tty) {
		if shellOn(tty) || time.Now().After(deadline) {
			return false
		}
		Sleep(100 * time.Millisecond)
	}
	return true
}

// shellOn: something other than login runs on tty (or ccs can't tell).
func shellOn(tty string) bool {
	proc.Fresh() // waiting for processes to go: each look is a new listing
	out, err := proc.PsAll()
	if err != nil {
		return true
	}
	short := strings.TrimPrefix(tty, "/dev/")
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) >= 3 && f[1] == short && filepath.Base(f[2]) != "login" {
			return true
		}
	}
	return false
}
