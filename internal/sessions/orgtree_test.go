package sessions

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// capTree is a made-up tree: who is under whom, who runs, and where.
type capTree struct {
	f    ParentsFile
	live map[string]LiveSession
}

func newCapTree() *capTree {
	return &capTree{ParentsFile{Parents: map[string]ParentRec{}}, map[string]LiveSession{}}
}

func (c *capTree) run(name, cwd string) {
	c.live["id-"+name] = LiveSession{PID: 1, Stat: SessionStat{Name: name, Cwd: cwd}}
}

func (c *capTree) under(parent string, names ...string) {
	for _, n := range names {
		c.f.Parents[n] = ParentRec{Child: n, ChildID: "id-" + n, Parent: parent, ParentID: "id-" + parent}
	}
}

// kids puts n running sessions called <parent>-1... under parent.
func (c *capTree) kids(parent, cwd string, n int) {
	for i := 1; i <= n; i++ {
		name := fmt.Sprintf("%s-%d", parent, i)
		c.under(parent, name)
		c.run(name, cwd)
	}
}

// launch records a launch of name by parent, in cwd, and checks it.
func (c *capTree) launch(name, parent, cwd string) capCheck {
	c.under(parent, name)
	return checkCaps(c.f, "id-hub", "hub", c.live, capMove{child: name, arg: name, parent: parent, cwd: cwd, running: true})
}

func TestCapsAtAndOverTheSpan(t *testing.T) {
	c := newCapTree()
	c.run("hub", "/hub")
	c.kids("hub", "/w", MaxSpan-1)
	c.under("hub", "closed-1", "closed-2") // not running: not counted
	if got := c.launch("new", "hub", "/w"); got.over() {
		t.Fatalf("the sixth is at the cap, not over it: %+v", got)
	}
	c.run("new", "/w")
	got := c.launch("newer", "hub", "/w")
	if got.direct != MaxSpan+1 || got.levels != 0 || got.to != "" {
		t.Fatalf("the seventh is over, and nobody can take it: %+v", got)
	}
	want := "warning: hub now has 7 direct sessions, over the cap of 6. No running sub-orchestrator in its tree has room: start one under hub and move sessions to it with ccs adopt <name> --to <it>"
	if got.text() != want {
		t.Errorf("got  %s\nwant %s", got.text(), want)
	}
}

// The top orchestrator answers for running sessions with no parent, as in
// its scorecard.
func TestCapsCountParentlessSessionsForTheTop(t *testing.T) {
	c := newCapTree()
	c.run("hub", "/hub")
	c.kids("hub", "/w", MaxSpan-1)
	c.run("loner", "/x")
	if got := c.launch("new", "hub", "/w"); got.direct != MaxSpan+1 {
		t.Errorf("five under it, one with no parent, and the new one: %+v", got)
	}
}

func TestCapsSuggestASubOrchestrator(t *testing.T) {
	c := newCapTree()
	c.run("hub", "/hub")
	c.kids("hub", "/w", 2)
	for _, s := range []string{"few", "same-repo", "full", "closed", "idle-orchestrator", "helped-once"} {
		c.under("hub", s)
		if s != "closed" {
			c.run(s, "/subs/"+s)
		}
	}
	c.kids("few", "/a", 1)
	c.kids("same-repo", "/b/.claude/worktrees/one", 3)
	c.kids("full", "/b", MaxSpan)
	c.kids("closed", "/b", 1)
	c.under("helped-once", "helper") // closed: a worker, not an orchestrator
	c.run("other-top", "/b")
	c.kids("other-top", "/b", 1) // another tree

	got := c.launch("new", "hub", "/b/.claude/worktrees/two")
	if got.to != "same-repo" || got.toDirect != 3 || !got.sameFolder {
		t.Fatalf("one in the same repo beats one with fewer sessions: %+v", got)
	}
	if want := "same-repo (3 direct, same folder) could take it: ccs adopt new --to same-repo"; !strings.HasSuffix(got.text(), want) {
		t.Errorf("%s", got.text())
	}
	if got := c.launch("new", "hub", "/elsewhere"); got.to != "idle-orchestrator" || got.toDirect != 0 {
		t.Errorf("no folder in common: the fewest sessions: %+v", got)
	}
	delete(c.live, "id-idle-orchestrator")
	if got := c.launch("new", "hub", ""); got.to != "few" {
		t.Errorf("a worker that helped once is never named: %+v", got)
	}
}

func TestCapsTooDeep(t *testing.T) {
	c := newCapTree()
	c.run("hub", "/hub")
	c.run("sub", "/s")
	c.run("worker", "/s")
	c.under("hub", "sub")
	if got := c.launch("worker", "sub", "/s"); got.over() {
		t.Fatalf("two levels is within the cap: %+v", got)
	}
	got := c.launch("deep", "worker", "/s")
	want := "warning: deep is 3 levels below hub, over the cap of 2. sub (1 direct) could take it: ccs adopt deep --to sub"
	if got.text() != want {
		t.Errorf("the nearest above that fits\ngot  %s\nwant %s", got.text(), want)
	}
	// sub is full: another sub-orchestrator, else the top one.
	c.kids("sub", "/s", MaxSpan-1)
	if got := c.launch("deep", "worker", "/s"); got.to != "hub" {
		t.Errorf("the next one up: %+v", got)
	}
	// Not running: nobody to adopt it.
	delete(c.live, "id-hub")
	if got := c.launch("deep", "worker", "/s"); got.to != "" || !strings.Contains(got.text(), "start one under hub") {
		t.Errorf("nobody fits: %+v %s", got, got.text())
	}
	// A session with a tree of its own fits only under the top one, and one
	// with two levels nowhere.
	c.run("hub", "/hub")
	c.under("mover", "m1")
	if got := c.launch("mover", "sub", "/s"); got.levels != 0 {
		t.Errorf("a closed session of its own adds no depth: %+v", got)
	}
	c.run("m1", "/s")
	if got := c.launch("mover", "sub", "/s"); got.levels != 3 || got.to != "hub" || !strings.Contains(got.text(), "the sessions under mover go 3 levels below hub") {
		t.Errorf("its own session counts: %+v %s", got, got.text())
	}
	c.under("m1", "m2")
	c.run("m2", "/s")
	if got := c.launch("mover", "sub", "/s"); got.to != "" || !strings.Contains(got.text(), "No parent brings it within the cap") {
		t.Errorf("%+v %s", got, got.text())
	}
}

// Depth is of running sessions: closed ones add none, unless something still
// runs under them, which the list draws there too.
func TestCapsDepthCountsRunningSessions(t *testing.T) {
	c := newCapTree()
	c.run("hub", "/hub")
	c.under("hub", "sub")
	c.under("sub", "deep")
	adopt := func(name string, running bool) capCheck {
		c.under("deep", name)
		return checkCaps(c.f, "id-hub", "hub", c.live, capMove{child: name, id: "id-" + name, arg: name, parent: "deep", running: running})
	}
	if got := adopt("closed", false); got.over() {
		t.Errorf("a closed session three levels down: %+v", got)
	}
	c.run("live", "/w")
	if got := adopt("live", true); got.levels != 3 || got.top != "hub" {
		t.Errorf("a running one under two closed parents is where the records put it: %+v", got)
	}
	c.under("closed", "kid")
	c.run("kid", "/w")
	if got := adopt("closed", false); got.levels != 4 {
		t.Errorf("a closed one with a running session under it: %+v", got)
	}
}

// capFixture is a hub with n running sessions under it, for real launches and
// adoptions, called from hub.
func capFixture(t *testing.T, n int) (write func(string, int, string)) {
	t.Helper()
	write = sessionsFixture(t)
	stubLaunch(t)
	hub := fmt.Sprintf("id-hub-%d", os.Getpid())
	callAs(t, Caller{ID: hub, Name: "hub"}, true)
	oldLog := state.ActivityLogPath
	state.ActivityLogPath = filepath.Join(t.TempDir(), "activity.log")
	t.Cleanup(func() { state.ActivityLogPath = oldLog })
	write("hub.json", os.Getpid(), "hub")
	var recs []ParentRec
	for i := range n {
		name := fmt.Sprintf("w%d", i)
		write(name+".json", ownPID(t), name)
		recs = append(recs, ParentRec{Child: name, Parent: "hub", ParentID: hub})
	}
	if err := SetParents(recs); err != nil {
		t.Fatal(err)
	}
	return write
}

func activity(t *testing.T) string {
	t.Helper()
	b, _ := os.ReadFile(state.ActivityLogPath)
	return string(b)
}

// ownPID is a process of a session's own: a launch finds its child's id by
// its pid, so no two may share one.
func ownPID(t *testing.T) int {
	t.Helper()
	c := exec.Command("sleep", "60")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Process.Kill(); c.Wait() })
	return c.Process.Pid
}

// startsAs makes the next launch's tab register a session called name.
func startsAs(t *testing.T, write func(string, int, string), name string) {
	pid := ownPID(t)
	OpenLaunchTab = func(string) (string, error) {
		write(name+".json", pid, name)
		return "/dev/ttys061", nil
	}
}

func TestLaunchWarnsOverTheCap(t *testing.T) {
	write := capFixture(t, MaxSpan-1)
	startsAs(t, write, "sixth")
	l, err := LaunchSession(LaunchOpts{Name: "sixth", Brief: "x", Cwd: t.TempDir(), RecordParent: true})
	if err != nil || l.Warning != "" || strings.Contains(l.Text("sixth"), "warning") {
		t.Fatalf("at the cap: %+v %v", l, err)
	}
	startsAs(t, write, "seventh")
	told := ""
	l, err = LaunchSession(LaunchOpts{Name: "seventh", Brief: "x", Cwd: t.TempDir(), RecordParent: true, OnWarning: func(w string) { told = w }})
	if err != nil || l.PID == 0 {
		t.Fatalf("over the cap it still starts: %+v %v", l, err)
	}
	if !strings.HasPrefix(l.Warning, "warning: hub now has 7 direct sessions, over the cap of 6. ") || told != l.Warning || !strings.HasSuffix(l.Text("seventh"), "\n"+l.Warning) {
		t.Errorf("warned: %q, told %q, text %q", l.Warning, told, l.Text("seventh"))
	}
	if !strings.Contains(activity(t), "launch seventh: "+l.Warning) {
		t.Errorf("in the activity log: %s", activity(t))
	}
}

func TestResumeUnderTheSameParentDoesNotWarn(t *testing.T) {
	write := capFixture(t, MaxSpan)
	projects := t.TempDir()
	os.MkdirAll(filepath.Join(projects, "-w"), 0o700)
	old := transcript.GetProjectsDir
	transcript.GetProjectsDir = func() string { return projects }
	t.Cleanup(func() { transcript.GetProjectsDir = old })
	os.WriteFile(filepath.Join(projects, "-w", kidID+".jsonl"), []byte("{}\n"), 0o600)
	hub, _ := CallingSession()
	setParent("back", kidID, hub)

	startsAs(t, write, "back")
	o := LaunchOpts{Name: "back", Resume: kidID, Cwd: t.TempDir(), RecordParent: true}
	if l, err := LaunchSession(o); err != nil || l.Warning != "" {
		t.Fatalf("already under hub: adds nobody: %+v %v", l, err)
	}
	// ccs restart launches with no RecordParent.
	os.Remove(filepath.Join(GetSessionsDir(), "back.json"))
	o.RecordParent = false
	if l, err := LaunchSession(o); err != nil || l.Warning != "" {
		t.Fatalf("a restart: %+v %v", l, err)
	}
	// Resumed from another parent, it does add one.
	os.Remove(filepath.Join(GetSessionsDir(), "back.json"))
	setParent("back", kidID, Caller{ID: "id-else", Name: "else"})
	o.RecordParent = true
	if l, err := LaunchSession(o); err != nil || l.Warning == "" {
		t.Fatalf("moved here: %+v %v", l, err)
	}
}

func TestAdoptWarnsOverTheCap(t *testing.T) {
	write := capFixture(t, MaxSpan)
	write("sub.json", os.Getpid(), "sub")
	write("sub-1.json", os.Getpid(), "sub-1")
	write("stray.json", os.Getpid(), "stray")
	setParent("sub", "", Caller{ID: "x", Name: "w0"})
	setParent("sub-1", "", Caller{ID: fmt.Sprintf("id-sub-%d", os.Getpid()), Name: "sub"})
	setParent("sub", "", Caller{ID: fmt.Sprintf("id-hub-%d", os.Getpid()), Name: "hub"})

	msg, err := Adopt("stray", "")
	want := "stray is under hub now\nwarning: hub now has 8 direct sessions, over the cap of 6. sub (1 direct) could take it: ccs adopt stray --to sub"
	if err != nil || msg != want {
		t.Fatalf("%v\ngot  %s\nwant %s", err, msg, want)
	}
	if !strings.Contains(activity(t), "adopt stray: warning: hub now has 8") {
		t.Errorf("logged: %s", activity(t))
	}
	if msg, err := Adopt("stray", ""); err != nil || msg != "stray is under hub now" {
		t.Errorf("adopted again, it adds nobody: %q %v", msg, err)
	}
	if msg, err := Adopt("stray", "sub"); err != nil || msg != "stray is under sub now" {
		t.Errorf("following the advice ends within the caps: %q %v", msg, err)
	}
	if msg, err := Adopt("not-running", ""); err != nil || strings.Contains(msg, "warning") {
		t.Errorf("a closed session isn't a running direct one: %q %v", msg, err)
	}
}

func TestUnreadableParentsDoNotFailTheLaunch(t *testing.T) {
	write := capFixture(t, MaxSpan)
	os.WriteFile(ParentsPath(), []byte("{not json"), 0o600)
	startsAs(t, write, "seventh")
	l, err := LaunchSession(LaunchOpts{Name: "seventh", Brief: "x", Cwd: t.TempDir(), RecordParent: true})
	if err != nil || l.PID == 0 || l.Warning != "" {
		t.Fatalf("it starts and says nothing: %+v %v", l, err)
	}
	if !strings.Contains(activity(t), "can't check the tree's caps") {
		t.Errorf("the log says why: %s", activity(t))
	}
}
