package mcp

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/usage"
)

var usageNoon = time.Date(2026, 11, 18, 12, 0, 0, 0, time.Local)

// useOf is a row of cost at a time before noon.
func useOf(session string, before time.Duration, cost float64) usage.Row {
	var r usage.Row
	r.Session, r.At, r.Model = session, usageNoon.Add(-before).Unix(), "claude-opus-5-6"
	r.Cost, r.Read, r.Replies, r.Turns, r.Context = cost, cost, 20, 1, 20*50_000
	return r
}

// shopUsage is an orchestrator with two workers, one of them closed, and a
// session of its own, with the weekly limit reset two days ago.
func shopUsage() UsageOpts {
	rec := usage.Record{ReadAt: usageNoon, Names: map[string]usage.Name{
		"o1": {Name: "shop-orchestrator", Custom: true, Cwd: "/work/shop"}, "o2": {Name: "shop-orchestrator", Custom: true, Cwd: "/work/shop"},
		"w1": {Name: "till-fixes", Custom: true, Cwd: "/work/till"}, "w2": {Name: "stock-count", Custom: true},
		"x": {Name: "Look at the logs"},
	}}
	rec.Rows = []usage.Row{
		useOf("w1", 60*time.Hour, 1000), // before the reset
		useOf("o1", 30*time.Hour, 10), useOf("o2", time.Hour, 10),
		useOf("w1", 20*time.Hour, 40), useOf("w2", 2*time.Hour, 20), useOf("x", 40*time.Minute, 20),
	}
	return UsageOpts{
		Now: usageNoon, Record: rec,
		Reading: usage.Reading{At: usageNoon, Account: "me", Week: usage.Limit{Percent: 50, Resets: usageNoon.Add(5 * 24 * time.Hour)},
			Session: usage.Limit{Percent: 20, Resets: usageNoon.Add(3 * time.Hour)}},
		Parents: sessions.ParentsFile{Parents: map[string]sessions.ParentRec{
			"till-fixes":  {Child: "till-fixes", Parent: "shop-orchestrator", ParentID: "o1"},
			"stock-count": {Child: "stock-count", Parent: "shop-orchestrator", ParentID: "o1"},
		}},
		Live: map[string]sessions.LiveSession{"o2": {PID: 1, Stat: sessions.SessionStat{Name: "shop-orchestrator", Status: "idle"}}},
	}
}

func TestUsageByPeriodAndTree(t *testing.T) {
	r := BuildUsage(shopUsage())
	if got := r.Total[UsageWeek].Cost; got != 100 {
		t.Fatalf("this week: %v, want 100, nothing from before the reset", got)
	}
	if got := r.Total[UsageWindow].Cost; got != 50 {
		t.Errorf("this 5-hour window (since 10:00): %v, want 50", got)
	}
	o := r.Find("shop-orchestrator")
	if o == nil || o.Own[UsageWeek].Cost != 20 || o.Tree[UsageWeek].Cost != 80 || len(o.IDs) != 2 {
		t.Fatalf("the orchestrator, both its conversations: %+v", o)
	}
	if n, running := o.Below(UsageWeek); n != 2 || running != 0 || !o.Running {
		t.Errorf("below it: %d, %d running", n, running)
	}
	if top := SortUsage(r.Top, UsageWeek, true); len(top) != 2 || top[0] != o || r.ShareText(UsageWeek, o.Tree[UsageWeek].Cost) != "80%" {
		t.Errorf("the top: %+v", top)
	}
	if by := SortUsage(r.All, UsageWeek, false); by[0].Name != "till-fixes" {
		t.Errorf("each by itself: %s first", by[0].Name)
	}
}

func TestUsageLeavesOutAnotherAccount(t *testing.T) {
	o := shopUsage()
	other, mine := useOf("x", time.Hour, 500), useOf("x", time.Hour, 100)
	other.Account, mine.Account = "them", "me"
	o.Record.Rows = append(o.Record.Rows, other, mine)
	r := BuildUsage(o)
	if r.Total[UsageWeek].Cost != 200 || r.Other[UsageWeek] != 500 || r.Unknown[UsageWeek] != 100 {
		t.Errorf("total %v, other %v, unknown %v", r.Total[UsageWeek].Cost, r.Other[UsageWeek], r.Unknown[UsageWeek])
	}
}

// Two records can put sessions above each other, and a parent may have used
// nothing.
func TestUsageTreesHold(t *testing.T) {
	o := shopUsage()
	o.Parents.Parents["shop-orchestrator"] = sessions.ParentRec{Child: "shop-orchestrator", Parent: "till-fixes", ParentID: "w1"}
	o.Parents.Parents["x"] = sessions.ParentRec{Child: "x", ChildID: "x", Parent: "night-orchestrator", ParentID: "n"}
	r := BuildUsage(o)
	sum := 0.0
	for _, s := range r.Top {
		sum += s.Tree[UsageWeek].Cost
	}
	if sum != 100 {
		t.Errorf("the trees add up to %v, want 100", sum)
	}
	if n := r.Find("night-orchestrator"); n == nil || n.Tree[UsageWeek].Cost != 20 || n.Own[UsageWeek].Cost != 0 {
		t.Errorf("a parent with no use of its own: %+v", n)
	}
}

func TestUsageConflictingParentDestinations(t *testing.T) {
	parent := &UsageSession{}
	for _, id := range []string{"first", "second"} {
		c := &UsageSession{parentID: id}
		c.Tree[UsageWeek].Cost = 4
		parent.Children = append(parent.Children, c)
	}
	if ids := parent.ConversationIDs(UsageWeek, map[string]bool{"second": true}); len(ids) != 0 {
		t.Errorf("ambiguous parent selected: %v", ids)
	}
	parent.Children[1].Tree[UsageWeek].Cost = 0
	if ids := parent.ConversationIDs(UsageWeek, nil); len(ids) != 1 || ids[0] != "first" {
		t.Errorf("expected only contributing parent: %v", ids)
	}
}

func TestUsageForecast(t *testing.T) {
	limit := func(o UsageOpts, i int) (string, string) { return BuildUsage(o).Limits[i].Text(o.Now) }
	// 90% of the week's use came in the last 24 hours: 45 points a day.
	used, ahead := limit(shopUsage(), 0)
	if used != "Week: 50% used, resets Mon 12:00" || !strings.Contains(ahead, "the last 24 hours it runs out about Thu 15:00, 4 days before") {
		t.Errorf("from the shares: %q, %q", used, ahead)
	}
	// Claude's own figures, once kept, are better than the shares.
	o := shopUsage()
	o.History = []usage.Reading{{At: usageNoon.Add(-24 * time.Hour), Week: usage.Limit{Percent: 48, Resets: o.Reading.Week.Resets}}, o.Reading}
	if _, ahead := limit(o, 0); !strings.Contains(ahead, "it lasts, reaching about 60%") {
		t.Errorf("from the figures kept: %q", ahead)
	}
	o.Reading.Week.Percent = 100
	if _, ahead := limit(o, 0); ahead != "Used up until then." {
		t.Errorf("used up: %q", ahead)
	}
	o.Reading.Session.Resets = usageNoon.Add(-time.Hour)
	if used, _ := limit(o, 1); used != "5 hours: reset 11:00; no figure since" {
		t.Errorf("reset since: %q", used)
	}
	o.Reading.Session.Resets = usageNoon.Add(5*time.Hour - time.Minute)
	if _, ahead := limit(o, 1); ahead != "Too soon to say whether it lasts." {
		t.Errorf("just begun: %q", ahead)
	}
}

func TestUsageWhy(t *testing.T) {
	o := shopUsage()
	long := useOf("x", time.Hour, 100)
	long.Context, long.Read, long.Resent, long.Resends = 20*400_000, 60, 30, 3
	woken := useOf("x", time.Hour, 100)
	woken.Read, woken.Notice, woken.Turns = 0, true, 9
	o.Record.Rows = []usage.Row{long, woken}
	var shorts []string
	for _, w := range BuildUsage(o).Find("x").Why(UsageWeek) {
		shorts = append(shorts, w.Short)
		if w.Do == "" || strings.Contains(w.Text, "allowance") {
			t.Errorf("a reason says what to do, and nothing of the allowance: %+v", w)
		}
	}
	if got := strings.Join(shorts, "; "); got != "mostly woken by notices; sent again after idling 3 times" {
		t.Errorf("reasons: %s", got)
	}
}

// saveUsage points ccs's files at o and stubs what's running.
func saveUsage(t *testing.T, o UsageOpts) {
	t.Helper()
	dir := t.TempDir()
	oldDir, oldRead, oldLive, oldParents := usage.Dir, readUsage, liveSessions, sessions.ParentsPath
	usage.Dir = func() string { return dir }
	readUsage = func(func() map[string]string, func() bool) (usage.ReadResult, error) { return usage.ReadResult{}, nil }
	liveSessions = func() map[string]sessions.LiveSession { return o.Live }
	sessions.ParentsPath = func() string { return filepath.Join(dir, "launch-parents.json") }
	t.Cleanup(func() {
		usage.Dir, readUsage, liveSessions, sessions.ParentsPath = oldDir, oldRead, oldLive, oldParents
	})
	o.Record.Version = 1
	for name, v := range map[string]any{"usage.json": o.Record, "launch-parents.json": o.Parents} {
		b, _ := json.Marshal(v)
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestUsageCommandAndTool(t *testing.T) {
	o := shopUsage()
	now := time.Now()
	for i := range o.Record.Rows {
		o.Record.Rows[i].At = now.Add(-time.Hour).Unix()
	}
	o.Record.Rows = o.Record.Rows[1:]
	saveUsage(t, o)
	var out, errs bytes.Buffer
	if code := RunUsage([]string{"--trees"}, nil, &out, &errs); code != 0 {
		t.Fatalf("exit %d: %s", code, errs.String())
	}
	for _, want := range []string{"80%  shop-orchestrator (running; 20% its own, the rest 2 sessions below it)", "not of the allowance", UsageUnseen} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out.String())
		}
	}
	out.Reset()
	RunUsage([]string{"--json", "--session", "till-fixes"}, nil, &out, &errs)
	var j usageJSON
	if err := json.Unmarshal(out.Bytes(), &j); err != nil || len(j.Sessions) != 1 || j.Sessions[0].OwnPercent["week"] != 40 || j.Sessions[0].Parent != "shop-orchestrator" {
		t.Errorf("json: %v\n%s", err, out.String())
	}
	if code := RunUsage([]string{"--period", "month"}, nil, &out, &errs); code != 2 {
		t.Errorf("an unknown period: exit %d", code)
	}

	oldCaller := sessions.CallingSession
	t.Cleanup(func() { sessions.CallingSession = oldCaller })
	sessions.CallingSession = func() (sessions.Caller, bool) { return sessions.Caller{ID: "o2", Name: "shop-orchestrator"}, true }
	text, err := usageCall(nil)
	if err != nil || !strings.HasPrefix(text, "shop-orchestrator and the sessions below it: about 80%") || strings.Contains(text, "Look at the logs") {
		t.Errorf("the caller's tree: %v\n%s", err, text)
	}
	if text, err = usageCall(json.RawMessage(`{"all":true}`)); err != nil || !strings.Contains(text, "Look at the logs") {
		t.Errorf("all: %v\n%s", err, text)
	}
}

func TestUsageOnlyReportsObservedWindows(t *testing.T) {
	for _, p := range []UsagePeriod{UsageWeek, UsageWindow} {
		t.Run(p.key(), func(t *testing.T) {
			o := shopUsage()
			if p == UsageWeek {
				o.Reading.Session = usage.Limit{}
				o.Reading.Week.Percent = 0
			} else {
				o.Reading.Week = usage.Limit{}
				o.Reading.Session.Percent = 0
			}
			r := BuildUsage(o)
			if len(r.Limits) != 1 || r.Limits[0].Period != p || r.Limits[0].Percent != 0 {
				t.Errorf("limits: %+v", r.Limits)
			}
			if text := r.text(nil, p, false, 1); strings.Count(text, "0% used") != 1 {
				t.Errorf("wrong zero readings: %s", text)
			}
			var out usageJSON
			if err := json.Unmarshal([]byte(r.json(nil, p)), &out); err != nil || len(out.Limits) != 1 || out.Limits[0].Limit != p.key() {
				t.Errorf("JSON: %+v %v", out.Limits, err)
			}
		})
	}
}
