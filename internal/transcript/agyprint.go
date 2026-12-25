package transcript

import (
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
)

// One-shot agy runs (agy -p) seen running. agy's log names a run's
// conversation, but agy names its logs by the second, so runs started
// together share one file that keeps only one of their lines, and agy writes
// no summary row until a run ends. The process itself is exact: it holds its
// conversation's presence lock open.

// AgyPrintProc is a running agy -p: Conv is "" until it has opened its
// conversation, a few seconds after it starts.
type AgyPrintProc struct {
	PID   int
	Start time.Time
	Conv  string
}

// IsAgyPrint: agy's arguments (without its own name) ask for print mode. args
// is best the process's own (proc.Argv): a prompt split on spaces can hold
// any word.
func IsAgyPrint(args []string) bool {
	for i, a := range args {
		if i > 0 && (args[i-1] == "-i" || args[i-1] == "--prompt-interactive") {
			continue // the prompt itself
		}
		name, _, _ := strings.Cut(a, "=")
		if name == "-p" || name == "--print" || name == "--prompt" {
			return true
		}
	}
	return false
}

// AgyArgs is running agy process pid's arguments without its own name, each
// whole when they can be read, else fields, its listed command line's.
func AgyArgs(pid int, fields []string) []string {
	if argv, err := proc.Argv(pid); err == nil && len(argv) > 0 {
		return argv[1:]
	}
	return fields
}

// AgyOpenLocks maps agy pids to the conversation whose presence lock
// (<AgyHome>/presence/<id>.lock) each holds open: only those among pids, or
// every process's with none given. Stubbed in tests.
var AgyOpenLocks = func(pids ...int) map[int]string {
	locks, _ := filepath.Glob(filepath.Join(AgyHome(), "presence", "*.lock"))
	if len(locks) == 0 {
		return nil
	}
	args := []string{"-Fpn"}
	if len(pids) > 0 { // these processes only: a fraction of the cost
		list := make([]string, len(pids))
		for i, p := range pids {
			list[i] = strconv.Itoa(p)
		}
		args = append(args, "-a", "-p", strings.Join(list, ","))
	}
	out, err := proc.RunBounded(2*time.Second, nil, "lsof", append(args, locks...)...)
	if err != nil && len(out) == 0 {
		return nil
	}
	res := map[int]string{}
	pid := 0
	for _, line := range strings.Split(string(out), "\n") {
		if p, ok := strings.CutPrefix(line, "p"); ok {
			pid, _ = strconv.Atoi(p)
		} else if n, ok := strings.CutPrefix(line, "n"); ok && pid > 0 {
			if id := strings.TrimSuffix(filepath.Base(n), ".lock"); AgyConvID.MatchString(id) {
				res[pid] = id
			}
		}
	}
	return res
}

// agyLockRetry is how often a run that still has no conversation
// agyLockEager after it started is looked at again.
const (
	agyLockEager = 2 * time.Minute
	agyLockRetry = 30 * time.Second
)

var agyPrints struct {
	sync.Mutex
	at     time.Time // the last look, good for AgyLiveTTL
	procs  []AgyPrintProc
	convs  map[string]string // process (procKey) to its conversation, which never changes
	lookAt time.Time         // the last look at the locks

	home string               // whose record seen is
	seen map[string]time.Time // conversations of runs seen running, and when each started
}

// ResetAgyPrints forgets every run seen, as a new process starts. For tests.
func ResetAgyPrints() {
	agyPrints.Lock()
	defer agyPrints.Unlock()
	agyPrints.at, agyPrints.lookAt = time.Time{}, time.Time{}
	agyPrints.procs, agyPrints.convs, agyPrints.home, agyPrints.seen = nil, nil, "", nil
}

func procKey(pid int, start time.Time) string {
	return strconv.Itoa(pid) + " " + start.UTC().Format(time.RFC3339Nano)
}

// AgyPrintProcs is the agy -p runs running now, from the shared process
// listing, looked at again at most every AgyLiveTTL. Each conversation found
// is remembered as a one-shot run's (agyPrintSeen).
func AgyPrintProcs() []AgyPrintProc {
	agyPrints.Lock()
	defer agyPrints.Unlock()
	if !agyPrints.at.IsZero() && time.Since(agyPrints.at) < AgyLiveTTL {
		return agyPrints.procs
	}
	agyPrints.at, agyPrints.procs = time.Now(), nil
	if !proc.MayRun("agy") {
		agyPrints.convs = nil
		return nil
	}
	ps, err := proc.PsAll()
	if err != nil {
		return nil
	}
	pids := map[string]int{}
	given := map[int]string{} // --conversation's
	for _, line := range strings.Split(ps, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || filepath.Base(f[2]) != "agy" {
			continue
		}
		pid, err := strconv.Atoi(f[0])
		if err != nil {
			continue
		}
		if args := AgyArgs(pid, f[3:]); IsAgyPrint(args) {
			pids[f[0]], given[pid] = pid, agyConvArg(args)
		}
	}
	if len(pids) == 0 {
		agyPrints.convs = nil
		return nil
	}
	starts := proc.ProcessStartTimes(pids)
	convs := map[string]string{}
	var unknown []int
	eager := false
	var procs []AgyPrintProc
	for _, pid := range pids {
		start := starts[pid]
		if start.IsZero() {
			continue // gone meanwhile, or a recycled pid can't be ruled out
		}
		p := AgyPrintProc{PID: pid, Start: start, Conv: given[pid]}
		if p.Conv == "" {
			p.Conv = agyPrints.convs[procKey(pid, start)]
		}
		if p.Conv == "" {
			unknown = append(unknown, pid)
			eager = eager || time.Since(start) < agyLockEager
		}
		procs = append(procs, p)
	}
	if len(unknown) > 0 && (eager || time.Since(agyPrints.lookAt) >= agyLockRetry) {
		agyPrints.lookAt = time.Now()
		locks := AgyOpenLocks(unknown...)
		for i, p := range procs {
			if p.Conv == "" {
				procs[i].Conv = locks[p.PID]
			}
		}
	}
	found := map[string]time.Time{}
	for _, p := range procs {
		if p.Conv != "" {
			convs[procKey(p.PID, p.Start)] = p.Conv
			found[p.Conv] = p.Start
		}
	}
	agyPrints.convs, agyPrints.procs = convs, procs
	noteAgyPrints(found)
	return procs
}

// agyConvArg is the conversation --conversation names, "" for none.
func agyConvArg(args []string) string {
	for i, a := range args {
		v, ok := strings.CutPrefix(a, "--conversation=")
		if a == "--conversation" && i+1 < len(args) {
			v, ok = args[i+1], true
		}
		if ok && AgyConvID.MatchString(v) {
			return v
		}
	}
	return ""
}

// AgyPrintsPath is the record of the agy -p conversations seen running: a run
// that was killed, or whose log named another, says nowhere that it was one.
func AgyPrintsPath() string {
	return filepath.Join(filepath.Dir(state.MarksPath), "agy-print-runs.json")
}

// agyPrintKeep is how long a run stays in the record: past the list's
// default window.
const agyPrintKeep = 90 * 24 * time.Hour

// loadAgyPrints reads the record once per process. Called with agyPrints held.
func loadAgyPrints() {
	if path := AgyPrintsPath(); agyPrints.seen == nil || agyPrints.home != path {
		agyPrints.home, agyPrints.seen = path, map[string]time.Time{}
		state.ReadRecord(path, &agyPrints.seen)
		if agyPrints.seen == nil {
			agyPrints.seen = map[string]time.Time{}
		}
	}
}

// noteAgyPrints adds runs, a conversation to its start, to the record. Called
// with agyPrints held.
func noteAgyPrints(runs map[string]time.Time) {
	loadAgyPrints()
	fresh := false
	for id, at := range runs {
		if _, ok := agyPrints.seen[id]; !ok {
			agyPrints.seen[id], fresh = at, true
		}
	}
	if !fresh {
		return
	}
	saved := map[string]time.Time{}
	err := state.UpdateRecord(AgyPrintsPath(), &saved, func() bool { // another ccs may have added its own
		if saved == nil {
			saved = map[string]time.Time{}
		}
		for id, at := range agyPrints.seen {
			saved[id] = at
		}
		for id, at := range saved {
			if time.Since(at) > agyPrintKeep {
				delete(saved, id)
			}
		}
		return true
	})
	if err != nil {
		state.LogActivity("agy -p runs: couldn't record: %v", err)
	}
}

// AgyPrintRunning is the running agy -p with conversation id.
func AgyPrintRunning(id string) (AgyPrintProc, bool) {
	for _, p := range AgyPrintProcs() {
		if id != "" && p.Conv == id {
			return p, true
		}
	}
	return AgyPrintProc{}, false
}

// agyPrintSeen: conversation id was seen running as agy -p, now or before.
func agyPrintSeen(id string) bool {
	AgyPrintProcs() // a command's first look may be this one
	agyPrints.Lock()
	defer agyPrints.Unlock()
	loadAgyPrints()
	_, ok := agyPrints.seen[id]
	return ok
}

// ExpireAgyPrints makes the next AgyPrintProcs look again. For tests.
func ExpireAgyPrints() {
	agyPrints.Lock()
	agyPrints.at = time.Time{}
	agyPrints.Unlock()
}
