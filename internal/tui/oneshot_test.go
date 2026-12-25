package tui

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// oneShotEnv is a made-up process table: tree is `pid ppid tty command` lines,
// locks the presence lock each agy pid holds. Both can be changed as a test
// goes; look starts the next tick.
type oneShotEnv struct {
	tree     []string
	argv     map[int][]string
	locks    map[int]string
	start    time.Time
	lockAsks int
}

func forgetExecParents(alsoSaved bool) {
	sessions.ExecParents.Lock()
	sessions.ExecParents.Loaded = false
	sessions.ExecParents.Unlock()
	transcript.ResetAgyPrints()
	if alsoSaved {
		os.Remove(sessions.ExecParentsPath())
		os.Remove(transcript.AgyPrintsPath())
	}
}

func newOneShotEnv(t *testing.T) *oneShotEnv {
	t.Helper()
	agyEnv(t, nil) // a running agy conversation has no summary row yet
	forgetExecParents(true)
	e := &oneShotEnv{argv: map[int][]string{}, locks: map[int]string{}, start: time.Now().Add(-10 * time.Second).Truncate(time.Second)}
	oldAll, oldTree, oldStarts, oldArgv, oldLocks, oldLive := proc.PsAll, proc.PsTree, proc.ProcessStartTimes, proc.Argv, transcript.AgyOpenLocks, sessions.LiveAgySessions
	t.Cleanup(func() {
		proc.PsAll, proc.PsTree, proc.ProcessStartTimes, proc.Argv, transcript.AgyOpenLocks, sessions.LiveAgySessions = oldAll, oldTree, oldStarts, oldArgv, oldLocks, oldLive
		forgetExecParents(true)
	})
	list := func(ppid bool) string {
		var b strings.Builder
		for _, l := range e.tree {
			f := strings.SplitN(l, " ", 4)
			if ppid {
				fmt.Fprintf(&b, "%s %s %s\n", f[0], f[1], f[3])
			} else {
				fmt.Fprintf(&b, "%s %s %s\n", f[0], f[2], f[3])
			}
		}
		return b.String()
	}
	proc.PsAll = func() (string, error) { return list(false), nil }
	proc.PsTree = func() (string, error) { return list(true), nil }
	proc.ProcessStartTimes = func(pids map[string]int) map[int]time.Time {
		out := map[int]time.Time{}
		for _, p := range pids {
			out[p] = e.start
		}
		return out
	}
	proc.Argv = func(pid int) ([]string, error) {
		if a := e.argv[pid]; a != nil {
			return a, nil
		}
		return nil, errors.New("unreadable")
	}
	transcript.AgyOpenLocks = func(pids ...int) map[int]string {
		e.lockAsks++
		return e.locks
	}
	sessions.LiveAgySessions = sessions.AgyLiveSessions
	return e
}

// look is a live tick's scan: the live sessions with claude's added, noted.
func (e *oneShotEnv) look(claude map[string]sessions.LiveSession) map[string]sessions.LiveSession {
	sessions.AgyLiveCache.Lock()
	sessions.AgyLiveCache.Out = nil
	sessions.AgyLiveCache.Unlock()
	transcript.ExpireAgyPrints()
	live := map[string]sessions.LiveSession{}
	for id, s := range sessions.LiveAgySessions() {
		live[id] = s
	}
	for id, s := range claude {
		live[id] = s
	}
	sessions.NoteExecs(live)
	return live
}

func sixRunID(i int) string { return fmt.Sprintf("0f1e2d3c-2222-4aaa-8bbb-00000000000%d", i) }

const sixPrompt = "You are trying out the flux app - use -i and report what is hard"

// sixRuns is six agy -p runs started in the same second by a script a script
// ran, under claude 100: claude -> zsh -> run.sh -> timeout -> agy. All share
// one log, which names only the third.
func sixRuns(t *testing.T) (*oneShotEnv, []string) {
	t.Helper()
	e := newOneShotEnv(t)
	e.tree = []string{"100 1 ttys001 claude --name flux-lead", "90 1 ttys000 claude --name top", "200 100 ?? /bin/zsh -c for g in 1 2 3 4 5 6; do ./run.sh $g & done; wait"}
	var paths []string
	for i := 1; i <= 6; i++ {
		agy := fmt.Sprintf("agy --settings /w/g%d/settings.json -p=%s", i, sixPrompt)
		e.tree = append(e.tree,
			fmt.Sprintf("%d 200 ?? /bin/zsh ./run.sh g%d", 300+i, i),
			fmt.Sprintf("%d %d ?? timeout -k 10 2700 %s", 400+i, 300+i, agy),
			fmt.Sprintf("%d %d ?? %s", 500+i, 400+i, agy))
		e.argv[500+i] = []string{"agy", "--settings", fmt.Sprintf("/w/g%d/settings.json", i), "-p=" + sixPrompt}
		e.locks[500+i] = sixRunID(i)
		paths = append(paths, writeAgyTranscript(t, sixRunID(i),
			`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"`+e.start.Add(5*time.Second).UTC().Format(time.RFC3339)+`","content":"<USER_REQUEST>\n`+sixPrompt+`\n</USER_REQUEST>"}`))
	}
	writeAgyLog(t, "cli-20261122_023900.log", `I1122 02:39:40.000000       1 session.go:221] Print mode: conversation=`+sixRunID(3)+`, sending message`)
	return e, paths
}

var fluxLead = map[string]sessions.LiveSession{"flux-lead": {PID: 100}, "top": {PID: 90}}

func TestSixAgyRunsInOneSecondNestUnderTheirStarter(t *testing.T) {
	e, paths := sixRuns(t)
	live := e.look(fluxLead)
	check := func(when string) {
		t.Helper()
		m := model{}
		for i, p := range paths {
			c := parseAgy(t, p)
			if !c.AgyPrint || !c.Spawned || !c.Headless() {
				t.Errorf("%s, run %d: AgyPrint %v Spawned %v Headless %v, want a one-shot run", when, i+1, c.AgyPrint, c.Spawned, c.Headless())
			}
			if got := m.spawnParent(*c); got != "flux-lead" {
				t.Errorf("%s, run %d: parent %q, want flux-lead", when, i+1, got)
			}
		}
	}
	for i := 1; i <= 6; i++ {
		s, ok := live[sixRunID(i)]
		if !ok || s.PID != 500+i || !s.Agy || !s.Print || s.Stat.Status != "busy" {
			t.Errorf("run %d while it runs: %+v (live %v), want pid %d busy", i, s, ok, 500+i)
		}
	}
	check("running")
	asks := e.lockAsks
	e.look(fluxLead)
	if e.lockAsks != asks {
		t.Errorf("every run's conversation is known: lsof ran again (%d, was %d)", e.lockAsks, asks)
	}

	e.tree = e.tree[:2] // they end, and ccs restarts
	if live := e.look(fluxLead); len(live) != 2 {
		t.Errorf("ended runs still live: %v", live)
	}
	check("ended")
	forgetExecParents(false)
	check("after a restart")
}

// The list shows none of them, running or not; --all nests all six under
// their starter, open while they run.
func TestSixAgyRunsInTheList(t *testing.T) {
	e, paths := sixRuns(t)
	live := e.look(fluxLead)
	convs := []transcript.Conversation{
		{SessionID: "flux-lead", Title: "flux-lead", LastTimestamp: time.Now().UTC().Format(time.RFC3339)},
		{SessionID: "top", Title: "top", LastTimestamp: time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)},
	}
	for _, p := range paths {
		convs = append(convs, *parseAgy(t, p))
	}
	show := func(all bool) model {
		old := showHeadless
		showHeadless = all
		t.Cleanup(func() { showHeadless = old })
		m := initialModel(buildItems(convs), "", nil)
		m.live = map[string]bool{}
		for id := range live {
			m.live[id] = true
		}
		m.orchID = "top"
		m.updateFilter()
		return m
	}
	if m := show(false); len(m.filtered) != 2 {
		t.Errorf("%d rows without --all, want the two sessions", len(m.filtered))
	}
	m := show(true)
	parent := ""
	nested := 0
	for _, it := range m.filtered {
		if it.depth == 1 {
			parent = it.conv.SessionID
		}
		if it.conv.Kind == transcript.KindAgy {
			if nested++; parent != "flux-lead" || it.depth != 2 || it.cooling {
				t.Errorf("run %s: under %q at depth %d, cooling %v", it.conv.SessionID, parent, it.depth, it.cooling)
			}
		}
	}
	if nested != 6 {
		t.Errorf("%d runs listed with --all, want 6", nested)
	}
}

// A run is parsed before ccs knows what it is: the cached copy is corrected.
func TestAgyRunParsedBeforeItWasSeen(t *testing.T) {
	e, paths := sixRuns(t)
	locks := e.locks
	e.locks = nil
	c, err := transcript.ParseAgyFile(paths[0], time.Time{}, 0)
	if err != nil || c.AgyPrint {
		t.Fatalf("nothing says it's one-shot yet: %+v %v", c, err)
	}
	e.locks = locks
	e.look(fluxLead)
	if c, _ := transcript.ParseAgyFile(paths[0], time.Time{}, 0); !c.AgyPrint || !c.Spawned {
		t.Error("the same file, once the run was seen: still not one-shot")
	}
}

// The script that started a run exits before the run opens its conversation:
// its starter was noted when it was first seen.
func TestAgyRunOutlivesItsScript(t *testing.T) {
	e, _ := sixRuns(t)
	locks := e.locks
	e.locks = nil
	if live := e.look(fluxLead); len(live) != 2 {
		t.Errorf("a run with no conversation yet isn't live: %v", live)
	}
	e.tree = append(e.tree[:2:2], "501 1 ?? agy -p=x")
	e.locks = locks
	e.look(fluxLead)
	if got := sessions.ExecParentOf(sixRunID(1)); got != "flux-lead" {
		t.Errorf("parent %q, want flux-lead", got)
	}
}

// Runs whose conversations can't be told apart are left alone, not guessed.
func TestAgyRunsWithoutLocksAreNotGuessed(t *testing.T) {
	e, _ := sixRuns(t)
	e.locks = nil
	e.look(fluxLead)
	for i := 1; i <= 6; i++ {
		if got := sessions.ExecParentOf(sixRunID(i)); got != "" {
			t.Errorf("run %d: guessed %q", i, got)
		}
	}
}

// claude -p from a script: its prompt is in no command, but its process
// descends from its starter's. The nearest session above it is the starter.
func TestScriptedClaudeRunNestsUnderItsStarter(t *testing.T) {
	e := newOneShotEnv(t)
	e.tree = []string{
		"100 1 ttys001 claude --name flux-lead",
		"200 100 ?? /bin/zsh -c ./outer.sh", "300 200 ?? /bin/zsh ./inner.sh", "400 300 ?? claude -p",
		"410 400 ?? /bin/zsh -c ./more.sh", "420 410 ?? claude -p",
		"500 1 ?? claude -p",
	}
	e.look(map[string]sessions.LiveSession{
		"flux-lead": {PID: 100, Entrypoint: "cli"},
		"run-1":     {PID: 400, Entrypoint: "sdk-cli"},
		"run-2":     {PID: 420, Entrypoint: "sdk-cli"},
		"run-3":     {PID: 500, Entrypoint: "sdk-cli"},
	})
	e.tree = nil
	forgetExecParents(false)
	m := model{}
	for id, want := range map[string]string{"run-1": "flux-lead", "run-2": "run-1", "run-3": "", "flux-lead": ""} {
		if got := m.spawnParent(transcript.Conversation{SessionID: id, Spawned: true}); got != want {
			t.Errorf("%s: parent %q, want %q", id, got, want)
		}
	}
}

// An agy TUI whose prompt mentions -p is a session, not a one-shot run.
func TestAgyTUIWithPrintInItsPromptIsNoRun(t *testing.T) {
	e := newOneShotEnv(t)
	e.tree = []string{"600 1 ttys004 agy -i try agy -p too"}
	e.argv[600] = []string{"agy", "-i", "try agy -p too"}
	e.locks[600] = agyConvA
	sessions.AgyPresenceLocks = func() map[int]string { return e.locks }
	writeAgyTranscript(t, agyConvA, `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-22T02:39:41Z","content":"<USER_REQUEST>\ntry agy -p too\n</USER_REQUEST>"}`)
	if s, ok := e.look(nil)[agyConvA]; !ok || s.Print {
		t.Errorf("live %v, %+v", ok, s)
	}
}

// Nothing is typed into a one-shot run, and none is offered for reopening.
func TestAgyRunTakesNoMessages(t *testing.T) {
	e, paths := sixRuns(t)
	e.look(fluxLead)
	if note, err := sessions.DeliverAgy(501, sixRunID(1), "run", "hello", true); !errors.Is(err, sessions.ErrUnsent) || !strings.Contains(note, "one-shot") {
		t.Errorf("%q %v", note, err)
	}
	m := initialModel(buildItems([]transcript.Conversation{*parseAgy(t, paths[0])}), "", nil)
	m.offerReopen([]string{sixRunID(1)})
	if len(m.reopen) != 0 {
		t.Error("offered for reopening")
	}
}

// The live tick itself marks the runs running, so the list shows them open,
// not closed.
func TestLiveTickShowsAgyRunsRunning(t *testing.T) {
	_, paths := sixRuns(t)
	var convs []transcript.Conversation
	for _, p := range paths {
		convs = append(convs, *parseAgy(t, p))
	}
	m := initialModel(buildItems(convs), "", nil)
	msg := m.liveCmd(false)().(liveMsg)
	next, _ := m.Update(msg)
	m = next.(model)
	for i := 1; i <= 6; i++ {
		c := m.items[m.byIDIndex(t, sixRunID(i))].conv
		if id := c.SessionID; !m.live[id] || !m.running(c) || m.chatStatus[id].Status != "busy" {
			t.Errorf("run %d: live %v running %v status %q", i, m.live[id], m.running(c), m.chatStatus[id].Status)
		}
	}
}

func (m model) byIDIndex(t *testing.T, id string) int {
	t.Helper()
	for i, it := range m.items {
		if it.conv.SessionID == id {
			return i
		}
	}
	t.Fatalf("%s isn't listed", id)
	return -1
}
