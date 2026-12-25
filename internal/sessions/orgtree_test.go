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

// launch records a launch of name by parent and checks it.
func (c *capTree) launch(name, parent string) capCheck {
	c.under(parent, name)
	return checkCaps(c.f, "id-hub", "hub", c.live, capMove{child: name, arg: name, parent: parent, running: true})
}

func TestCapsAtAndOverTheSpan(t *testing.T) {
	c := newCapTree()
	c.run("hub", "/hub")
	c.kids("hub", "/w", SuggestedSpan-1)
	c.under("hub", "closed-1", "closed-2") // not running: not counted
	if got := c.launch("new", "hub"); got.over() {
		t.Fatalf("the sixth is what's suggested, not past it: %+v", got)
	}
	c.run("new", "/w")
	got := c.launch("newer", "hub")
	if got.direct != SuggestedSpan+1 || got.levels != 0 || got.to != "" {
		t.Fatalf("the seventh is past the suggestion: %+v", got)
	}
	want := "hint: hub now has 7 direct sessions, more than the suggested 6. That's fine when each is a separate job"
	if got.text() != want {
		t.Errorf("got  %s\nwant %s", got.text(), want)
	}
}

// The top orchestrator answers for running sessions with no parent, as in
// its scorecard.
func TestCapsCountParentlessSessionsForTheTop(t *testing.T) {
	c := newCapTree()
	c.run("hub", "/hub")
	c.kids("hub", "/w", SuggestedSpan-1)
	c.run("loner", "/x")
	if got := c.launch("new", "hub"); got.direct != SuggestedSpan+1 {
		t.Errorf("five under it, one with no parent, and the new one: %+v", got)
	}
}

// Past the suggested span nobody else is named, however much room another
// orchestrator has: that once sent a job into an unrelated session.
func TestSpanHintNamesNobodyElse(t *testing.T) {
	c := newCapTree()
	c.run("hub", "/hub")
	c.kids("hub", "/w", SuggestedSpan)
	c.under("hub", "sub-orchestrator")
	c.run("sub-orchestrator", "/b")
	c.kids("sub-orchestrator", "/b", 1)
	got := c.launch("new", "hub")
	if got.direct != SuggestedSpan+2 || got.to != "" {
		t.Errorf("%+v", got)
	}
	if s := got.text(); strings.Contains(s, "sub-orchestrator") || strings.Contains(s, "adopt") || strings.Contains(s, "warning") {
		t.Errorf("a hint, with nobody to hand it to: %s", s)
	}
}

func TestCapsTooDeep(t *testing.T) {
	c := newCapTree()
	c.run("hub", "/hub")
	c.run("sub", "/s")
	c.run("worker", "/s")
	c.under("hub", "sub")
	if got := c.launch("worker", "sub"); got.over() {
		t.Fatalf("two levels is within the cap: %+v", got)
	}
	got := c.launch("deep", "worker")
	want := "warning: deep makes the tree 4 levels, over the limit of 3 (counting hub). To put it right: ccs adopt deep --to sub"
	if got.text() != want {
		t.Errorf("the nearest above that fits\ngot  %s\nwant %s", got.text(), want)
	}
	// The span is only a suggestion: it moves nobody further from its work.
	c.kids("sub", "/s", SuggestedSpan)
	if got := c.launch("deep", "worker"); got.to != "sub" {
		t.Errorf("still the nearest: %+v", got)
	}
	// It isn't running: the next one up, and then nobody.
	delete(c.live, "id-sub")
	if got := c.launch("deep", "worker"); got.to != "hub" {
		t.Errorf("the next one up: %+v", got)
	}
	delete(c.live, "id-hub")
	if got := c.launch("deep", "worker"); got.to != "" || !strings.Contains(got.text(), "None of the sessions above it") {
		t.Errorf("nobody fits: %+v %s", got, got.text())
	}
	// A session with a tree of its own fits only under the top one, and one
	// with two levels nowhere.
	c.run("hub", "/hub")
	c.run("sub", "/s")
	c.under("mover", "m1")
	if got := c.launch("mover", "sub"); got.levels != 0 {
		t.Errorf("a closed session of its own adds no depth: %+v", got)
	}
	c.run("m1", "/s")
	if got := c.launch("mover", "sub"); got.levels != 3 || got.to != "hub" || !strings.Contains(got.text(), "the sessions under mover make the tree 4 levels") {
		t.Errorf("its own session counts: %+v %s", got, got.text())
	}
	c.under("m1", "m2")
	c.run("m2", "/s")
	if got := c.launch("mover", "sub"); got.to != "" || !strings.Contains(got.text(), "No parent brings it within the limit") {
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

func TestLaunchHintsPastTheSuggestedSpan(t *testing.T) {
	write := capFixture(t, SuggestedSpan-1)
	startsAs(t, write, "sixth")
	l, err := LaunchSession(LaunchOpts{Name: "sixth", Brief: "x", Cwd: t.TempDir(), RecordParent: true})
	if err != nil || l.Warning != "" || strings.Contains(l.Text("sixth"), "hint") {
		t.Fatalf("at six: %+v %v", l, err)
	}
	startsAs(t, write, "seventh")
	told := ""
	l, err = LaunchSession(LaunchOpts{Name: "seventh", Brief: "x", Cwd: t.TempDir(), RecordParent: true, OnWarning: func(w string) { told = w }})
	if err != nil || l.PID == 0 {
		t.Fatalf("past it, it still starts: %+v %v", l, err)
	}
	if !strings.HasPrefix(l.Warning, "hint: hub now has 7 direct sessions, more than the suggested 6. ") || told != l.Warning || !strings.HasSuffix(l.Text("seventh"), "\n"+l.Warning) {
		t.Errorf("hinted: %q, told %q, text %q", l.Warning, told, l.Text("seventh"))
	}
	if !strings.Contains(activity(t), "launch seventh: "+l.Warning) {
		t.Errorf("in the activity log: %s", activity(t))
	}
}

func TestResumeUnderTheSameParentDoesNotWarn(t *testing.T) {
	write := capFixture(t, SuggestedSpan)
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

func TestAdoptHintsPastTheSuggestedSpan(t *testing.T) {
	write := capFixture(t, SuggestedSpan)
	write("sub.json", os.Getpid(), "sub")
	write("sub-1.json", os.Getpid(), "sub-1")
	write("stray.json", os.Getpid(), "stray")
	setParent("sub", "", Caller{ID: "x", Name: "w0"})
	setParent("sub-1", "", Caller{ID: fmt.Sprintf("id-sub-%d", os.Getpid()), Name: "sub"})
	setParent("sub", "", Caller{ID: fmt.Sprintf("id-hub-%d", os.Getpid()), Name: "hub"})

	msg, err := Adopt("stray", "")
	want := "stray is under hub now\nhint: hub now has 8 direct sessions, more than the suggested 6. That's fine when each is a separate job"
	if err != nil || msg != want {
		t.Fatalf("%v\ngot  %s\nwant %s", err, msg, want)
	}
	if !strings.Contains(activity(t), "adopt stray: hint: hub now has 8") {
		t.Errorf("logged: %s", activity(t))
	}
	if msg, err := Adopt("stray", ""); err != nil || msg != "stray is under hub now" {
		t.Errorf("adopted again, it adds nobody: %q %v", msg, err)
	}
	if msg, err := Adopt("stray", "sub"); err != nil || msg != "stray is under sub now" {
		t.Errorf("under sub it says nothing: %q %v", msg, err)
	}
	if msg, err := Adopt("not-running", ""); err != nil || strings.Contains(msg, "hint") {
		t.Errorf("a closed session isn't a running direct one: %q %v", msg, err)
	}
}

func TestUnreadableParentsDoNotFailTheLaunch(t *testing.T) {
	write := capFixture(t, SuggestedSpan)
	os.WriteFile(ParentsPath(), []byte("{not json"), 0o600)
	startsAs(t, write, "seventh")
	l, err := LaunchSession(LaunchOpts{Name: "seventh", Brief: "x", Cwd: t.TempDir(), RecordParent: true})
	if err != nil || l.PID == 0 || l.Warning != "" {
		t.Fatalf("it starts and says nothing: %+v %v", l, err)
	}
	if !strings.Contains(activity(t), "can't check the tree's size") {
		t.Errorf("the log says why: %s", activity(t))
	}
}
