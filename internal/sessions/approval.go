package sessions

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
)

// Codex and agy record nothing while a tool call waits for the user to
// approve it: the call is open (SessionStat.Pending) exactly as one that
// runs is. GuessApproval tells them apart by the agent's process: an
// approved command normally starts a child. For Codex, a missing child
// alone is insufficient: background work can run in an existing server.

// ApprovalGuessAfter is how long a call stays open, with nothing started
// under the agent, before GuessApproval calls it a wait.
const ApprovalGuessAfter = 60 * time.Second

// ApprovalProbably is SessionStat.WaitingFor for a guessed approval wait.
const ApprovalProbably = "an approval, probably"

// approvalSlack allows for ps start times' one-second precision.
const approvalSlack = 2 * time.Second

// longByDesign are calls that run long with no process of their own:
// Codex waiting on its subagents, or sleeping.
var longByDesign = map[string]bool{"wait": true, "sleep": true}

// GuessApproval is st, made waiting on ApprovalProbably when it is a busy
// Codex or agy session (process pid) whose open call has gone
// ApprovalGuessAfter with no process started under pid since it began. Any
// doubt (no pid, no listing, a start time unknown) leaves it busy. A Codex
// script needs no look at processes: Codex answers its call after handBack
// whether or not it has finished, so one open well past that is held up by a
// prompt in its tab (an approval, a connected app's sign-in).
func GuessApproval(st SessionStat, pid int, now time.Time) SessionStat {
	if st.Status == "busy" && st.handBack > 0 && pid > 0 && !st.PendingAt.IsZero() &&
		state.AwakeFor(st.PendingAt, now, st.handBack+ApprovalGuessAfter) {
		st.Status, st.WaitingFor, st.Since = "waiting", ApprovalProbably, st.PendingAt
		return st
	}
	if st.ambiguousCodexCall || st.Status != "busy" || st.Pending == "" || pid <= 0 || longByDesign[st.Pending] ||
		st.PendingAt.IsZero() || !state.AwakeFor(st.PendingAt, now, ApprovalGuessAfter) {
		return st
	}
	if StartedUnder(pid, st.PendingAt.Add(-approvalSlack)) {
		return st
	}
	st.Status, st.WaitingFor, st.Since = "waiting", ApprovalProbably, st.PendingAt
	return st
}

// StartedUnder is startedUnderPS, stubbed in tests.
var StartedUnder = startedUnderPS

// startedUnderPS: a process under pid (at any depth) started at or after
// after; true when it can't tell.
func startedUnderPS(pid int, after time.Time) bool {
	tree, err := proc.PsTree()
	if err != nil {
		return true
	}
	kids := map[int][]int{}
	for _, line := range strings.Split(tree, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		p, err1 := strconv.Atoi(f[0])
		pp, err2 := strconv.Atoi(f[1])
		if err1 == nil && err2 == nil {
			kids[pp] = append(kids[pp], p)
		}
	}
	under := map[string]int{}
	for queue := slices.Clone(kids[pid]); len(queue) > 0; queue = queue[1:] {
		p := queue[0]
		under[strconv.Itoa(p)] = p
		queue = append(queue, kids[p]...)
	}
	if len(under) == 0 {
		return false
	}
	starts := proc.ProcessStartTimes(under)
	for _, p := range under {
		t, ok := starts[p]
		if !ok || !t.Before(after) {
			return true
		}
	}
	return false
}

// codexYield is how long Codex lets a script run before it answers the call
// with what there is so far, unless the script's first line asks for longer.
const codexYield = 30 * time.Second

var yieldPragma = regexp.MustCompile(`^\s*//\s*@exec:\s*(\{[^\n]*\})`)

// codexHandBack is when Codex answers a script's call (exec, a custom tool)
// whatever the script is doing; 0 for any other call, which can take as long
// as it likes.
func codexHandBack(kind, name, code string) time.Duration {
	if kind != "custom_tool_call" || strings.TrimPrefix(name, "functions.") != "exec" {
		return 0
	}
	var opts struct {
		Yield float64 `json:"yield_time_ms"`
	}
	if m := yieldPragma.FindStringSubmatch(code); m != nil && json.Unmarshal([]byte(m[1]), &opts) != nil {
		return 0 // it asks for something ccs can't read
	}
	return max(codexYield, time.Duration(min(opts.Yield, 24*3600*1000))*time.Millisecond)
}

// Match awaited sleeps, not a timeout callback or an arbitrary long exec.
// An explicit escalation can still be waiting for permission inside the loop.
var awaitedSleep = regexp.MustCompile(`\bawait\s+(new\s+Promise\s*\(\s*(\([^)]*\)|\w+)\s*=>\s*\{?\s*setTimeout|sleep|tools\.clock__sleep)\s*\(`)

func codexTimedWait(name, code string) bool {
	switch strings.TrimPrefix(name, "functions.") {
	case "sleep", "wait", "clock.sleep", "clock__sleep":
		return true
	case "exec":
		return !strings.Contains(code, "require_escalated") && awaitedSleep.MatchString(code)
	}
	return false
}

// Wrapped exec calls carry JavaScript instead of JSON. Match a literal
// permission property, not just a mention of the value in a command.
var wrappedEscalation = regexp.MustCompile(`(?:^|[,{])\s*["']?sandbox_permissions["']?\s*:\s*["']require_escalated["']`)

func codexEscalation(name, input, args string) bool {
	switch strings.TrimPrefix(name, "functions.") {
	case "exec":
		return wrappedEscalation.MatchString(input) || wrappedEscalation.MatchString(args)
	case "exec_command", "shell", "shell_command":
		var opts struct {
			Permissions string `json:"sandbox_permissions"`
		}
		return json.Unmarshal([]byte(args), &opts) == nil && opts.Permissions == "require_escalated"
	}
	return false
}
