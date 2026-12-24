package sessions

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/agentic-utils/ccs/internal/proc"
)

// tabFixture is a machine with one session (pid 20) on /dev/ttys051 under a
// host process (pid 10), a stand-in osascript, and tmux servers by their
// options ("" is the one plain tmux reaches) with their list-panes output.
type tabFixture struct {
	t       *testing.T
	servers map[string]string
	kills   []string // kill-pane calls
	gone    bool     // the tty's device has gone
	on      string   // what runs on the tty, "" for nothing
	log     string
}

func newTabFixture(t *testing.T, host *HostProc, osascript string) *tabFixture {
	t.Helper()
	for _, k := range []string{"TMUX", "TERM_PROGRAM", "LC_TERMINAL", "ITERM_SESSION_ID"} {
		t.Setenv(k, "")
	}
	dir := t.TempDir()
	f := &tabFixture{t: t, servers: map[string]string{}, on: "claude", log: filepath.Join(dir, "log")}
	os.WriteFile(filepath.Join(dir, "osascript"), []byte("#!/bin/sh\necho called >> "+f.log+"\necho '"+osascript+"'\n"), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))

	oldRun, oldGone, oldAll, oldTree, oldHost, oldITerm, oldWait := TmuxRun, ttyGone, proc.PsAll, proc.PsTree, HostProcOf, ITermRunning, TabGoneWait
	t.Cleanup(func() {
		TmuxRun, ttyGone, proc.PsAll, proc.PsTree, HostProcOf, ITermRunning, TabGoneWait = oldRun, oldGone, oldAll, oldTree, oldHost, oldITerm, oldWait
	})
	TabGoneWait = 0
	TmuxRun = func(args ...string) (string, error) {
		srv := ""
		if len(args) > 2 && (args[0] == "-L" || args[0] == "-S") {
			srv, args = args[0]+" "+args[1], args[2:]
		}
		panes, ok := f.servers[srv]
		if !ok {
			return "", errors.New("no server running")
		}
		switch args[0] {
		case "list-panes":
			return panes, nil
		case "kill-pane":
			f.kills = append(f.kills, strings.TrimSpace(srv+" "+strings.Join(args, " ")))
		}
		return "", nil
	}
	ttyGone = func(string) bool { return f.gone }
	proc.PsAll = func() (string, error) {
		if f.on == "" {
			return "10 ?? host\n", nil
		}
		return "10 ?? host\n20 ttys051 " + f.on + "\n21 ttys051 child\n", nil
	}
	proc.PsTree = func() (string, error) { return "10 1 host\n21 20 child\n20 10 " + f.on + "\n", nil }
	HostProcOf = func(pid int) *HostProc {
		if pid != 20 {
			t.Errorf("asked for the host of pid %d, not the first process on the tty", pid)
		}
		return host
	}
	ITermRunning = func() bool { return true }
	return f
}

func (f *tabFixture) asked() bool {
	_, err := os.Stat(f.log)
	return err == nil
}

// want checks a close's outcome, the panes it killed, and whether it ran
// AppleScript.
func (f *tabFixture) want(got, want TabClose, asked bool, kills ...string) {
	f.t.Helper()
	if got != want {
		f.t.Errorf("close: got %v, want %v", got, want)
	}
	if !slices.Equal(f.kills, kills) {
		f.t.Errorf("killed %q, want %q", f.kills, kills)
	}
	if f.asked() != asked {
		f.t.Errorf("osascript ran: %v, want %v", f.asked(), asked)
	}
}

const tabTTY = "/dev/ttys051"

// ccs watch has no $TMUX: the pane is found through tmux and closed by id.
func TestCloseTabInTmuxWithoutTMUX(t *testing.T) {
	f := newTabFixture(t, &HostProc{PID: 10, Name: "tmux"}, "closed")
	f.servers[""] = "/dev/ttys050 %1 10\n/dev/ttys051 %7 10\n"
	f.want(realCloseTab(FindTab(tabTTY)), TabClosed, false, "kill-pane -t %7")
}

func TestCloseTabFindsAnotherTmuxServer(t *testing.T) {
	for _, c := range []struct{ socket, server string }{
		{"mine", "-L mine"}, {"/s/sock", "-S /s/sock"}, {"", "-L default"},
	} {
		f := newTabFixture(t, &HostProc{PID: 10, Name: "tmux", Socket: c.socket}, "closed")
		f.servers[""] = "/dev/ttys050 %1 9\n"
		f.servers[c.server] = "/dev/ttys051 %7 10\n"
		f.want(realCloseTab(FindTab(tabTTY)), TabClosed, false, c.server+" kill-pane -t %7")
	}
}

// The pane was looked up before the signal: gone with its session, or its
// tty now another pane's or another server's, nothing is killed or asked.
func TestCloseTabPaneGoneOrReused(t *testing.T) {
	for name, after := range map[string]string{
		"gone":           "/dev/ttys050 %1 10\n",
		"tty reused":     "/dev/ttys051 %8 10\n",
		"another server": "/dev/ttys051 %7 11\n",
	} {
		t.Run(name, func(t *testing.T) {
			f := newTabFixture(t, &HostProc{PID: 10, Name: "tmux"}, "closed")
			f.servers[""] = "/dev/ttys051 %7 10\n"
			tab := FindTab(tabTTY)
			f.servers[""] = after
			f.want(realCloseTab(tab), TabGone, false)
		})
	}
	t.Run("server gone with its last pane", func(t *testing.T) {
		f := newTabFixture(t, &HostProc{PID: 10, Name: "tmux"}, "closed")
		f.servers[""] = "/dev/ttys051 %7 10\n"
		tab := FindTab(tabTTY)
		delete(f.servers, "")
		f.gone = true
		f.want(realCloseTab(tab), TabGone, false)
	})
}

// In tmux or another app, but not reachable: iTerm still isn't asked.
func TestCloseTabNotITerms(t *testing.T) {
	for _, h := range []string{"tmux", "Terminal"} {
		f := newTabFixture(t, &HostProc{PID: 10, Name: h}, "closed")
		f.want(realCloseTab(FindTab(tabTTY)), TabNotFound, false)
	}
}

func TestCloseTabGoneAsksNothing(t *testing.T) {
	f := newTabFixture(t, &HostProc{PID: 10, Name: "iTerm"}, "closed")
	tab := FindTab(tabTTY)
	f.gone = true
	f.want(realCloseTab(tab), TabGone, false)
}

// An iTerm tab is closed as ever, also when its host can't be told, and one
// iTerm keeps open with nothing left in it.
func TestCloseTabInITerm(t *testing.T) {
	for _, h := range []*HostProc{{PID: 10, Name: "iTerm"}, nil} {
		for _, on := range []string{"-zsh", "login", ""} {
			f := newTabFixture(t, h, "closed")
			tab := FindTab(tabTTY)
			f.on = on
			f.want(realCloseTab(tab), TabClosed, true)
		}
	}
	f := newTabFixture(t, nil, "")
	f.want(realCloseTab(FindTab(tabTTY)), TabNotFound, true)
	f = newTabFixture(t, nil, "closed")
	ITermRunning = func() bool { return false } // naming it would start it
	f.want(realCloseTab(FindTab(tabTTY)), TabNotFound, false)
}

// CloseSession looks the tab up before the signal: the pane goes with the
// session, and nothing is asked of iTerm.
func TestCloseSessionLooksUpItsTabFirst(t *testing.T) {
	pid, id, sent, _ := stuckClose(t, nil)
	f := newTabFixture(t, &HostProc{PID: 10, Name: "tmux"}, "closed")
	f.servers[""] = fmt.Sprintf("%s %%7 10\n", tabTTY)
	signal := proc.SignalPID
	proc.SignalPID = func(p int, sig syscall.Signal) error {
		err := signal(p, sig)
		if sig == syscall.SIGKILL {
			f.servers[""] = "/dev/ttys050 %1 10\n"
		}
		return err
	}
	CloseTab = realCloseTab
	msg, err := CloseSession("stuck", pid, id)
	if err != nil || !strings.Contains(msg, "closed itself") || len(*sent) != 2 {
		t.Errorf("%q, %v, signals %v", msg, err, *sent)
	}
	if f.asked() || len(f.kills) > 0 {
		t.Errorf("osascript %v, killed %q", f.asked(), f.kills)
	}
}

// From an iTerm tab, or tmux inside iTerm, a session in tmux is never
// looked for in iTerm; one in an iTerm tab still is.
func TestOtherITermCallsSkipTmux(t *testing.T) {
	tmux := &HostProc{PID: 10, Name: "tmux", Socket: "other"}
	f := newTabFixture(t, tmux, "found")
	t.Setenv("LC_TERMINAL", "iTerm2")
	if realFocusTTY(tabTTY, false) {
		t.Error("focused a pane it can't reach")
	}
	if got := terminalOn(tabTTY); got != (Terminal{}) {
		t.Errorf("terminal: %+v", got)
	}
	if err := retypeLauncher(tabTTY, "/l/launch.sh"); err == nil || errors.Is(err, ErrTabGone) {
		t.Errorf("retype: %v", err)
	}
	ITermAPI = func() (iTermAPI, error) { t.Error("asked iTerm to order tmux's tabs"); return nil, errITermAPIOff }
	t.Cleanup(func() { ITermAPI = func() (iTermAPI, error) { return nil, errors.New("tests talk to no iTerm") } })
	if _, err := OrderTabs([]string{tabTTY}); err == nil {
		t.Error("nothing to order: want an error saying so")
	}
	f.servers[""] = "/dev/ttys051 %7 10\n"
	if got := terminalOn(tabTTY); got != (Terminal{"tmux pane", "%7"}) {
		t.Errorf("terminal in tmux: %+v", got)
	}
	f.gone = true
	if err := retypeLauncher(tabTTY, "/l/launch.sh"); !errors.Is(err, ErrTabGone) {
		t.Errorf("retype into a closed tab: %v", err)
	}
	if f.asked() {
		t.Error("osascript ran for a tty that isn't iTerm's")
	}

	f = newTabFixture(t, &HostProc{PID: 10, Name: "iTerm"}, "found")
	t.Setenv("LC_TERMINAL", "iTerm2")
	if !realFocusTTY(tabTTY, false) || !f.asked() {
		t.Error("an iTerm tab isn't focused any more")
	}
	if got := terminalOn(tabTTY); got != (Terminal{"iTerm tab", tabTTY}) {
		t.Errorf("terminal in iTerm: %+v", got)
	}
}
