package mcp

import (
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
)

// Whether what a second message asks is new, given what the first one did.
func TestSameNeed(t *testing.T) {
	const pr = "https://github.com/o/app/pull/12"
	for _, c := range []struct {
		first, then string
		ready       []string // the second turn's PRs only the user's go holds
		news        bool
	}{
		// The same need, said again.
		{"Should I bump the timeout in the login test?", "Tests are green. Should I bump the timeout in the login test?", nil, false},
		{"Should I bump the timeout in the login test?", "Still open from before: do you want me to bump the timeout in the login test?", nil, false},
		{"I'm still waiting on your answer about the sandbox buckets.", "Nothing changed. Still waiting on your call about the sandbox buckets.", nil, false},
		{"The search needs `! make login`.", "Run `! make login` and I'll check the export too.", nil, false},
		{"app#12 needs your go to merge.", "[app#12](" + pr + ") is still waiting for your go.", nil, false},
		{"app#12 needs your go to merge.", "Quiet since then.", []string{pr}, false},
		{"Shall I go ahead?", "Shall I go ahead?", nil, false},
		{"Waiting on you:\n- the name of the export bucket\n- a yes to the new rota", "Waiting on you:\n- a yes to the new rota", nil, false},
		// Another need, however alike.
		{"Should I bump the timeout in the login test?", "Should I bump the timeout in the export test?", nil, true},
		{"Should I delete the staging copy of the orders table?", "Should I delete the production copy of the orders table?", nil, true},
		{"Should I delete the backups of the old search index?", "Should I delete the backups?", nil, true},
		{"The rename is ready. Shall I go ahead?", "The old bucket can go now. Shall I go ahead?", nil, true},
		{"The search needs `! make login`.", "The deploy needs `! make login-prod`.", nil, true},
		{"app#12 needs your go to merge.", "app#13 needs your go to merge.", nil, true},
		{"app#12 needs your go to merge.", "app#12 needs your decision on the rollback.", nil, true},
		{"The staging cutover needs your go.", "The production cutover needs your go.", nil, true},
		{"Waiting on you:\n- a yes to the new rota", "Waiting on you:\n- a yes to the new rota\n- the name of the export bucket", nil, true},
		{"Should I bump the timeout in the login test?", "Should I bump the timeout in the login test?", []string{pr}, true},
	} {
		now := time.Now()
		var rec toldRec
		first := needsOf(c.first, nil)
		if len(first) == 0 {
			t.Errorf("no need read in %q", c.first)
		}
		rec.told(first, nil, now)
		if got := rec.newNeeds(needsOf(c.then, c.ready)); (len(got) > 0) != c.news {
			t.Errorf("after %q\n  %q %v\n  new: %+v, want new %v", c.first, c.then, c.ready, got, c.news)
		}
	}
}

func TestNeedsLabelNamesEachNeed(t *testing.T) {
	got := needsLabel(needsOf("Still waiting on you:\n- the bucket's name\n- a yes to the rota", []string{"https://github.com/o/app/pull/1", "https://github.com/o/app/pull/2"}))
	want := "needs the user (waits on you: the bucket's name; waits on you: a yes to the rota; app#1, app#2 ready to merge: needs your go)"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// oneTurn writes one turn of the child, started by prompt, and gives what the
// hook did with it.
func oneTurn(t *testing.T, path, prompt, said string, now time.Time, last ...map[string]any) ChildTurnEvent {
	t.Helper()
	turn(t, path, now.Add(-80*time.Second), prompt, say(said), last...)
	e, ok := childTurn(stop(path), now)
	if !ok {
		t.Fatal("no child_turn decision")
	}
	return e
}

const event = "<task-notification><summary>an event</summary></task-notification>"

func TestChildTurnTellsEachNeedOnce(t *testing.T) {
	path, sent := childTurnFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	at := func(n int) time.Time { return now.Add(time.Duration(n) * time.Minute) }
	const q = "Should I bump the timeout in the login test?"

	if e := oneTurn(t, path, event, "Fixed the flake. "+q, at(0)); !e.Delivered {
		t.Fatalf("the first time: %+v", e)
	}
	if e := oneTurn(t, path, event, "Nothing new. "+q, at(5)); e.Skipped != "already told" {
		t.Errorf("an event later it still asks: %+v", e)
	}
	// Another question a moment after the last notice is never debounced.
	if e := oneTurn(t, path, event, "Should I delete the old export bucket?", at(6)); !e.Delivered || !strings.Contains(e.Why[0], "export bucket") {
		t.Errorf("another question: %+v", e)
	}
	if e := oneTurn(t, path, event, "Should I rename the search index?", at(6).Add(5*time.Second)); !e.Delivered {
		t.Errorf("another question within the debounce: %+v", e)
	}
	// The user spoke to it: asked again, it's news.
	if e := oneTurn(t, path, "not yet, try a retry first", "The retry didn't help. "+q, at(10)); !e.Delivered {
		t.Errorf("asked again after the user's answer: %+v", e)
	}
	// So is one asked again after a question menu the user answered.
	menu := map[string]any{"type": "tool_use", "id": "a1", "name": "AskUserQuestion", "input": map[string]any{}}
	writeLines(t, path, userLine(at(11), event, false), assistantLine(at(11), menu), toolResultLine(at(12), "a1", "later", false), assistantLine(at(12), say(q)))
	if e, _ := childTurn(stop(path), at(12)); !e.Delivered {
		t.Errorf("asked again after an answered menu: %+v", e)
	}
	// A new parent hasn't been told.
	data, _ := json.Marshal(sessions.ParentsFile{Parents: map[string]sessions.ParentRec{"kid": {Child: "kid", ChildID: "k1", Parent: "other", ParentID: "o1"}}})
	os.WriteFile(sessions.ParentsPath(), data, 0o600)
	old := hookSessions
	hookSessions = func() map[string]sessions.LiveSession {
		m := old()
		m["o1"] = sessions.LiveSession{PID: 12, Stat: sessions.SessionStat{Status: "idle", Name: "other"}}
		return m
	}
	if e := oneTurn(t, path, event, q, at(20)); !e.Delivered || (*sent)[len(*sent)-1].parentID != "o1" {
		t.Errorf("a new parent: %+v", e)
	}
}

func TestChildTurnUndeliveredIsToldAgain(t *testing.T) {
	path, _ := childTurnFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	ok := sendChildTurn
	sendChildTurn = func(int, string, string) error { return errors.New("socket gone") }
	const q = "Should I bump the timeout in the login test?"
	if e := oneTurn(t, path, event, q, now); e.Delivered || e.Error == "" {
		t.Fatalf("not delivered: %+v", e)
	}
	sendChildTurn = ok
	if e := oneTurn(t, path, event, q, now.Add(time.Minute)); !e.Delivered {
		t.Errorf("told once it can be: %+v", e)
	}
}

func TestChildTurnTellsEachPRStepOnce(t *testing.T) {
	path, _ := childTurnFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	step := func(n int, cmd, out string) ChildTurnEvent {
		at := now.Add(time.Duration(n) * time.Minute)
		writeLines(t, path, userLine(at, event, false), assistantLine(at, bashCall("c1", cmd)), toolResultLine(at, "c1", out, false), assistantLine(at, say("Pushed a fix.")))
		e, _ := childTurn(stop(path), at)
		return e
	}
	const pr = "https://github.com/o/app/pull/12"
	auto := "gh pr merge " + pr + " --auto --merge"
	if e := step(0, auto, ""); !e.Delivered || e.Why[0] != "set auto-merge on app#12" {
		t.Fatalf("auto-merge set: %+v", e)
	}
	if e := step(5, auto, ""); e.Skipped != "already told" {
		t.Errorf("set again after a push: %+v", e)
	}
	if e := step(10, "gh pr merge "+pr+" --merge", ""); !e.Delivered || e.Why[0] != "merged app#12" {
		t.Errorf("another step: %+v", e)
	}
	if e := step(15, "gh pr merge --auto --merge", ""); !e.Delivered {
		t.Errorf("one that can't be named is always told: %+v", e)
	}
	if e := step(20, "gh pr merge --auto --merge", ""); !e.Delivered {
		t.Errorf("and told again: %+v", e)
	}
}

// A PR that stops being ready and is ready again is news, even when the turn
// that saw it unready was a routine one.
func TestChildTurnReadyAgain(t *testing.T) {
	path, _ := childTurnFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	turnWith := func(n int, group, status string) ChildTurnEvent {
		defer stubOwned(map[string][]github.PRRow{ownerKey("claude", "k1"): {{PR: "https://github.com/o/app/pull/12", Group: group, Status: status}}})()
		return oneTurn(t, path, event, "Looked at the logs.", now.Add(time.Duration(n)*time.Minute))
	}
	if e := turnWith(0, "ready", "ready to merge"); !e.Delivered {
		t.Fatalf("ready: %+v", e)
	}
	if e := turnWith(5, "ready", "ready to merge"); e.Skipped != "already told" {
		t.Errorf("still ready: %+v", e)
	}
	turnWith(10, "waiting", "checks running")
	if e := turnWith(15, "ready", "ready to merge"); !e.Delivered {
		t.Errorf("ready again: %+v", e)
	}
}

// A PR the turn queued or set to auto-merge needs nobody's go, though the
// saved state still calls it ready: GitHub's answer says so, and without one
// the turn's own commands do. Once GitHub says it is back to only being
// open, it needs a go again.
func TestChildTurnQueuedNeedsNoGo(t *testing.T) {
	const pr = "https://github.com/o/app/pull/12"
	const auto = "gh pr merge " + pr + " --auto --merge"
	for name, c := range map[string]struct {
		cmds  []string
		now   string // GitHub's answer
		needs bool
	}{
		"auto-merge, no answer":              {[]string{auto}, "error", false},
		"by number, no answer":               {[]string{"gh pr merge 12 --auto --merge"}, "error", false},
		"merged at once, no answer":          {[]string{"gh pr merge " + pr + " --merge"}, "error", false},
		"queued":                             {[]string{auto}, github.QueuedToMerge, false},
		"auto-merge on, by someone else":     {[]string{"gh pr view 12"}, github.SetToAutoMerge, false},
		"the queue dropped it":               {[]string{auto}, "open", true},
		"turned off again, no answer":        {[]string{auto, "gh pr merge 12 --disable-auto"}, "error", true},
		"another PR's auto-merge, no answer": {[]string{"gh pr merge 13 --auto --merge"}, "error", true},
	} {
		t.Run(name, func(t *testing.T) {
			path, _ := childTurnFixture(t)
			defer stubNow(map[string]string{pr: c.now}, map[string]int{})()
			defer stubOwned(map[string][]github.PRRow{ownerKey("claude", "k1"): {{PR: pr, Group: "ready", Status: "ready to merge"}}})()
			now := time.Now().UTC().Truncate(time.Second)
			lines := []any{userLine(now, event, false)}
			for i, cmd := range c.cmds {
				id := "c" + strconv.Itoa(i)
				lines = append(lines, assistantLine(now, bashCall(id, cmd)), toolResultLine(now, id, "", false))
			}
			writeLines(t, path, append(lines, assistantLine(now, say("Pushed a fix.")))...)
			e, _ := childTurn(stop(path), now)
			if got := strings.Contains(strings.Join(e.Why, "; "), "needs your go"); got != c.needs || (e.Bucket == BucketWaitingOnUser) != c.needs {
				t.Errorf("needs a go: %v, bucket %s, want %v: %q", got, e.Bucket, c.needs, e.Why)
			}
		})
	}
}
