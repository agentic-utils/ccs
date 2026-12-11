package sessions

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
)

// OpenRecord is what open-sessions.json holds: the sessions open on a boot,
// and for each the process it ran in and the terminal app or tmux server
// that process ran under. Procs is optional: an older ccs ignores it and
// writes records without it, which are offered after a restart only.
type OpenRecord struct {
	Boot     string              `json:"boot"`
	Sessions []string            `json:"sessions"`
	Procs    map[string]OpenProc `json:"procs,omitempty"`
}

// OpenProc is a recorded session's process: its pid and start (Unix seconds,
// 0 when unknown), and its host.
type OpenProc struct {
	PID   int       `json:"pid"`
	Start int64     `json:"start,omitempty"`
	Host  *HostProc `json:"host,omitempty"`
}

// HostProc is the process a session's terminal lives in: the first macOS app
// (iTerm, Terminal, an editor) or tmux server among its ancestors. For a tmux
// server, Socket is the -L name or -S path it was started with ("" for the
// default socket), and Mine says it's the server the recording ccs ran in.
type HostProc struct {
	PID    int    `json:"pid"`
	Start  int64  `json:"start"`
	Name   string `json:"name"`
	Socket string `json:"socket,omitempty"`
	Mine   bool   `json:"mine,omitempty"`
}

// privateTmux: h is a tmux server on a socket of its own (tmux -L or -S),
// not the default one, and not the server ccs itself runs in. A server
// stopped with kill-server and one that crashed look the same (both leave
// their socket file behind), and private servers are what scripts and test
// runs start and kill on purpose, so their sessions are never offered.
func (h *HostProc) privateTmux() bool {
	return h != nil && h.Name == "tmux" && h.Socket != "" && !h.Mine
}

// offerable says whether a recorded session whose process and host have both
// gone is offered for reopening, and why not when it isn't.
func offerable(p OpenProc) (bool, string) {
	if p.Host.privateTmux() {
		return false, fmt.Sprintf("its tmux server (%s) was a private one, which ccs can't tell stopped on purpose from crashed", p.Host.Socket)
	}
	return true, ""
}

// LastOpenRecord is the record as last written, so an unchanged set isn't
// written again every tick. Only the live tick touches it, one at a time.
var LastOpenRecord string

// lastOpen is the live tick's own memory of what it last recorded (id to
// process) and of sessions that went while their host still ran (gone), which
// are looked at again for GoneGrace in case the host goes just after them: a
// tmux server or terminal app closes its sessions before it exits. Only the
// live tick touches it, one at a time.
var lastOpen struct {
	procs map[string]OpenProc
	hosts map[string]*HostProc // by "pid start" of the session's process
	gone  map[string]goneProc
}

type goneProc struct {
	OpenProc
	at time.Time
}

// GoneGrace is how long a session that went while its host still ran is
// watched for its host going too: a little over the idle live tick (10s), so
// a host that goes a moment after its sessions is seen on the next tick. A
// session ended with /exit just before its terminal app is quit is offered
// too; that's the price.
var GoneGrace = 12 * time.Second

// Crashed is what RecordOpen saw go with its terminal: those sessions and
// the host that went (its name, as the reopen offer gives it).
type Crashed struct {
	IDs  []string
	Host string
}

// RecordOpen writes the live sessions (id to pid) with this boot's id when
// the set changes, less any ccs close set out to stop (openNow), each with
// its process and host. Atomic, so a restart mid-write leaves the previous
// record, not half of one.
//
// It returns the sessions recorded earlier that have gone with their host
// (the terminal app or tmux server exited or restarted), never one ccs close
// stopped, so a running ccs can offer them back. A session ended on its own
// (/exit, its tab closed) leaves its host running and isn't returned.
func RecordOpen(live map[string]int) Crashed {
	boot := BootID()
	if boot == "" {
		return Crashed{}
	}
	marks := readClosed() // before openNow drops the marks of processes now gone
	crashed := noteGone(live, marks)
	ids := openNow(live, marks)
	if LastOpenRecord != "" && sameProcs(ids, live, lastOpen.procs) {
		return crashed
	}
	procs := recordProcs(ids, live)
	rec := OpenRecord{Boot: boot, Sessions: ids, Procs: procs}
	data, _ := json.Marshal(rec)
	if string(data) == LastOpenRecord {
		lastOpen.procs = procs
		return crashed
	}
	if os.MkdirAll(filepath.Dir(OpenRecordPath), 0o700) != nil {
		return crashed
	}
	if writeAtomic(OpenRecordPath, data) == nil {
		LastOpenRecord = string(data)
		lastOpen.procs = procs
	}
	return crashed
}

// sameProcs: ids in their live pids are what procs records.
func sameProcs(ids []string, live map[string]int, procs map[string]OpenProc) bool {
	if len(ids) != len(procs) {
		return false
	}
	for _, id := range ids {
		if p, ok := procs[id]; !ok || p.PID != live[id] {
			return false
		}
	}
	return true
}

// ForgetOpenRecord forgets what RecordOpen last wrote and watched, as a new
// process starts. For tests.
func ForgetOpenRecord() {
	LastOpenRecord = ""
	lastOpen.procs, lastOpen.hosts, lastOpen.gone = nil, nil, nil
}

// noteGone moves sessions recorded last time and not live now into
// lastOpen.gone, then returns those whose process and host have both gone
// (none ccs close stopped), dropping the rest once GoneGrace has passed.
func noteGone(live map[string]int, marks map[string]closedMark) Crashed {
	now := time.Now()
	for id, p := range lastOpen.procs {
		if _, ok := live[id]; !ok && p.Host != nil {
			if lastOpen.gone == nil {
				lastOpen.gone = map[string]goneProc{}
			}
			lastOpen.gone[id] = goneProc{p, now}
		}
	}
	var c Crashed
	for _, id := range slices.Sorted(maps.Keys(lastOpen.gone)) {
		g := lastOpen.gone[id]
		_, back := live[id]
		switch {
		case back || closedBy(marks, id, g.PID):
			delete(lastOpen.gone, id)
		case procGone(g.PID, g.Start) && procGone(g.Host.PID, g.Host.Start):
			delete(lastOpen.gone, id)
			if ok, why := offerable(g.OpenProc); !ok {
				logReopen("reopen: not offering %s (pid %d): %s", id, g.PID, why)
				continue
			}
			logReopen("reopen: offering %s (pid %d): it went with %s", id, g.PID, hostLabel(g.Host))
			c.IDs = append(c.IDs, id)
			c.Host = g.Host.Name
		case now.Sub(g.at) > GoneGrace:
			delete(lastOpen.gone, id)
		}
	}
	return c
}

// recordProcs is each id's process start and host. Hosts are looked up once
// per process.
func recordProcs(ids []string, live map[string]int) map[string]OpenProc {
	pids := make(map[string]int, len(ids))
	for _, id := range ids {
		pids[id] = live[id]
	}
	starts := proc.ProcessStartTimes(pids)
	hosts := make(map[string]*HostProc, len(ids))
	procs := make(map[string]OpenProc, len(ids))
	for _, id := range ids {
		p := OpenProc{PID: live[id]}
		if t, ok := starts[p.PID]; ok {
			p.Start = t.Unix()
		}
		k := fmt.Sprint(p.PID, " ", p.Start)
		h, seen := lastOpen.hosts[k]
		if !seen {
			h = HostProcOf(p.PID)
		}
		hosts[k], p.Host = h, h
		procs[id] = p
	}
	lastOpen.hosts = hosts
	return procs
}

// logReopen is state.LogActivity, stubbed in tests.
var logReopen = state.LogActivity

// hostLabel names h for the log: the app, or tmux and its socket.
func hostLabel(h *HostProc) string {
	switch {
	case h.Name != "tmux":
		return h.Name
	case h.Socket == "":
		return "the default tmux server"
	case h.Mine:
		return fmt.Sprintf("the tmux server ccs ran in (%s)", h.Socket)
	}
	return fmt.Sprintf("tmux server %s", h.Socket)
}

// pidAlive is proc.PIDAlive, stubbed in tests.
var pidAlive = proc.PIDAlive

// closedBy: ccs close set out to stop id in pid.
func closedBy(marks map[string]closedMark, id string, pid int) bool {
	m, ok := marks[id]
	return ok && m.PID == pid
}

// procGone: pid isn't running, or runs a process that started at another
// time (start 0: not known, so only whether the pid runs counts).
func procGone(pid int, start int64) bool {
	if pid <= 0 || !pidAlive(pid) {
		return true
	}
	if start == 0 {
		return false
	}
	t, ok := proc.ProcessStartTimes(map[string]int{"p": pid})[pid]
	return ok && t.Unix() != start
}

// CrashedSince is the sessions rec holds that went with their host: not
// live now, their process and their host both gone, and not stopped by ccs
// close. For a record from this boot, read when ccs starts: a ccs that ran in
// the same terminal went with it and never saw them go. Sessions recorded
// without a host (by an older ccs, or with none found) are never offered.
func CrashedSince(rec OpenRecord, live map[string]int) Crashed {
	marks := readClosed()
	var c Crashed
	for _, id := range rec.Sessions {
		p, ok := rec.Procs[id]
		if _, now := live[id]; now || !ok || p.Host == nil || closedBy(marks, id, p.PID) {
			continue
		}
		if procGone(p.PID, p.Start) && procGone(p.Host.PID, p.Host.Start) {
			if ok, why := offerable(p); !ok {
				logReopen("reopen: not offering %s (pid %d): %s", id, p.PID, why)
				continue
			}
			logReopen("reopen: offering %s (pid %d): it went with %s", id, p.PID, hostLabel(p.Host))
			c.IDs = append(c.IDs, id)
			c.Host = p.Host.Name
		}
	}
	return c
}

// HostProcOf is the terminal app or tmux server pid runs under: the first
// ancestor that is a macOS app's executable or tmux, nil when there's none
// (launchd reached, or the listing failed). Stubbed in tests.
var HostProcOf = func(pid int) *HostProc {
	tree, err := proc.PsTree()
	if err != nil {
		return nil
	}
	h := hostIn(tree, pid)
	if h == nil {
		return nil
	}
	t, ok := proc.ProcessStartTimes(map[string]int{"h": h.PID})[h.PID]
	if !ok {
		return nil
	}
	h.Start = t.Unix()
	h.Mine = h.Name == "tmux" && h.PID == OwnTmuxPID()
	return h
}

// OwnTmuxPID is the pid of the tmux server ccs runs in, from $TMUX
// ("socket,pid,session"); 0 outside tmux. Stubbed in tests.
var OwnTmuxPID = func() int {
	f := strings.Split(os.Getenv("TMUX"), ",")
	if len(f) < 2 {
		return 0
	}
	pid, _ := strconv.Atoi(f[1])
	return pid
}

// hostIn finds pid's host in a PsTree listing (pid, parent pid, command a
// line), without its start time.
func hostIn(tree string, pid int) *HostProc {
	type row struct {
		ppid int
		cmd  string
	}
	rows := map[int]row{}
	for _, line := range strings.Split(tree, "\n") {
		f := strings.SplitN(strings.TrimSpace(line), " ", 3)
		if len(f) < 3 {
			continue
		}
		p, err1 := strconv.Atoi(f[0])
		pp, err2 := strconv.Atoi(f[1])
		if err1 == nil && err2 == nil {
			rows[p] = row{pp, f[2]}
		}
	}
	cur := rows[pid].ppid
	for range 32 {
		if cur <= 1 {
			return nil
		}
		r, ok := rows[cur]
		if !ok {
			return nil
		}
		if name := hostName(r.cmd); name != "" {
			h := &HostProc{PID: cur, Name: name}
			if name == "tmux" {
				h.Socket = tmuxSocket(r.cmd)
			}
			return h
		}
		cur = r.ppid
	}
	return nil
}

// hostName names a host's command line: an app's executable inside its
// bundle (/Applications/iTerm.app/Contents/MacOS/iTerm2 is iTerm), or tmux;
// "" for anything else.
func hostName(cmd string) string {
	if strings.HasPrefix(cmd, "/") {
		if i := strings.Index(cmd, ".app/Contents/"); i > 0 {
			return AppName(filepath.Base(cmd[:i]))
		}
	}
	exe, _, _ := strings.Cut(cmd, " ")
	if b := filepath.Base(exe); b == "tmux" || strings.HasPrefix(b, "tmux:") {
		return "tmux"
	}
	return ""
}

// tmuxSocket is the socket a tmux server's command line names: -L's name or
// -S's path, "" for the default socket (no -L or -S, -L default, or -S at
// the default path). tmux on macOS keeps the command line that started the
// server; a server showing only "tmux: server" (Linux's title) can't be told
// and counts as the default. Options come before tmux's command, and a
// value may be joined to its flag (-Lname).
func tmuxSocket(cmd string) string {
	f := strings.Fields(cmd)
	for i := 1; i < len(f); i++ {
		a := f[i]
		if !strings.HasPrefix(a, "-") || a == "-" {
			break // tmux's command: no options after it
		}
		if a == "--" {
			break
		}
		flag, val := a[:2], a[2:]
		switch flag {
		case "-L", "-S":
			if val == "" && i+1 < len(f) {
				i++
				val = f[i]
			}
			if flag == "-L" && val == "default" || flag == "-S" && defaultTmuxPath(val) {
				return ""
			}
			return val
		case "-c", "-f", "-T":
			if val == "" {
				i++ // its value
			}
		}
	}
	return ""
}

// defaultTmuxPath: path is the default socket, <dir>/tmux-<uid>/default.
func defaultTmuxPath(path string) bool {
	return filepath.Base(path) == "default" && filepath.Base(filepath.Dir(path)) == fmt.Sprintf("tmux-%d", os.Getuid())
}
