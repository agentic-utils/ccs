package mcp

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestStuckWords(t *testing.T) {
	for in, want := range map[string]string{
		"mid-turn for 3h with nothing written for 2h: hung, or stuck in a foreground command": stuckSilent,
		"idle 20m, nothing pending": stuckQuiet,
		"idle 20m, app#3 checks failing; won't be closed automatically: open PR":                        "stopped with app#3 checks failing",
		"its last turn ended on an API error (500 server_error computer_slept) 5m ago: stuck":           "cut off when the Mac slept",
		"its last turn ended on an API error (529 overloaded (try later)) just now ago: stuck":          "Claude was overloaded",
		"idle 20m, nothing pending; idle with 1 open todo, so it won't be closed automatically for now": stuckTodos,
	} {
		if got := StuckWords(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestOutcomeOf(t *testing.T) {
	said := func(texts ...string) transcript.Conversation {
		c := transcript.Conversation{Title: "worker"}
		for _, s := range texts {
			c.Messages = append(c.Messages, transcript.Message{Role: "assistant", Text: s})
		}
		return c
	}
	for want, c := range map[string]transcript.Conversation{
		"The new export is merged and released.": said("**The new export is merged and released.** Nothing is left.", "I've handed over to the parent and can be closed now.", "Done."),
		"Fix the login":                          {Title: "Fix the login"},
	} {
		if got := outcomeOf(c, "worker"); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
	if got := outcomeOf(said("Done."), "worker"); got != "" {
		t.Errorf("only its name is no outcome: %q", got)
	}
}

func said(name string, texts ...string) transcript.Conversation {
	c := transcript.Conversation{Title: name, IsCustomTitle: true, Cwd: "/work/shop"}
	for _, s := range texts {
		c.Messages = append(c.Messages, transcript.Message{Role: "assistant", Text: s})
	}
	return c
}

// summaryOf is a three hour spell's summary from events (each the inside of
// a JSON object) and the listed sessions, by id.
func summaryOf(t *testing.T, listed map[string]AwaySession, events ...string) AwaySummary {
	t.Helper()
	to := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
	var raw AwayRaw
	for i, e := range events {
		at := to.Add(-2 * time.Hour).Add(time.Duration(i) * time.Second).Format(time.RFC3339)
		raw.Events = append(raw.Events, []byte(`{"at":"`+at+`",`+e+`}`))
	}
	look := AwayLook{PR: func(string) github.PRInfo { return github.PRInfo{} }, Session: func(id string) (AwaySession, bool) {
		x, ok := listed[id]
		if !ok {
			x.Name = id
		}
		return x, ok
	}}
	for id, x := range listed {
		if x.Live {
			look.Live = append(look.Live, id)
		}
	}
	return SummariseAway(AwaySpell{From: to.Add(-3 * time.Hour), To: to}, raw, look)
}

func mergedBy(repo string, n int, title, by, id string) string {
	e := fmt.Sprintf(`"event":"merged","pr":"https://github.com/acme/%s/pull/%d","title":"%s"`, repo, n, title)
	if id != "" {
		e += fmt.Sprintf(`,"merged_by":{"name":"%s","session":"%s"}`, by, id)
	}
	return e
}

func ended(name, id string) string {
	return fmt.Sprintf(`"event":"session_ended","session":"%s","session_id":"%s"`, name, id)
}

// Dozens of one-shot claude -p runs, which no list has and which left no
// words, are left out whole: not a row, not a count.
func TestAwayLeavesOutHelperRuns(t *testing.T) {
	var events []string
	for i := range 48 {
		name, id := fmt.Sprintf("run-%02d", i), fmt.Sprintf("helper-%d", i)
		events = append(events, `"event":"session_done","session":"`+name+`","session_id":"`+id+`","reason":""`, ended(name, id))
	}
	if s := summaryOf(t, nil, events...); len(s.Works()) != 0 || len(s.Finished) != 0 || s.Quiet != 0 {
		t.Errorf("helper runs alone are nothing to tell: %+v", s)
	}
	listed := map[string]AwaySession{"w": {Name: "tidy-basket", Conv: said("tidy-basket", "The basket now keeps its items after a reload.")}}
	s := summaryOf(t, listed, append(events, ended("tidy-basket", "w"))...)
	if w := s.Works(); len(w) != 1 || w[0].Name != "tidy-basket" || w[0].Project != "shop" || !w[0].Done {
		t.Errorf("only the real session: %+v", w)
	}
}

// A session and the PRs it did are one entry, whoever's clock said so first.
func TestAwayOneEntryAPieceOfWork(t *testing.T) {
	listed := map[string]AwaySession{
		"w": {Name: "tidy-basket", Conv: said("tidy-basket", "The basket keeps its items after a reload, and is released.", "I've handed over to the parent.")},
		"b": {Name: "still-going", Live: true, Status: "busy", Conv: said("still-going", "I'm looking at the next part now.")},
	}
	s := summaryOf(t, listed,
		mergedBy("shop", 1, "feat: keep the basket", "tidy-basket", "w"), mergedBy("shop", 2, "fix: empty basket", "tidy-basket", "w"),
		ended("tidy-basket", "w"),
		mergedBy("site", 3, "feat: a darker footer", "still-going", "b"),
		`"event":"claimed","pr":"https://github.com/acme/site/pull/4","session":"still-going","session_id":"b"`,
		mergedBy("site", 4, "fix: footer links", "", ""),
		mergedBy("bank", 5, "chore: bump a library", "", ""), mergedBy("api", 6, "fix: a slow query", "", ""))
	by := map[string]AwayWork{}
	for _, w := range s.Works() {
		by[w.Name] = w
	}
	if len(by) != 3 || len(s.Works()) != 3 {
		t.Fatalf("three entries: %+v", s.Works())
	}
	if w := by["tidy-basket"]; w.ID != "w" || len(w.PRs) != 2 || !w.Done || w.Text != "The basket keeps its items after a reload, and is released." {
		t.Errorf("%+v", w)
	}
	if w := by["still-going"]; w.Done || len(w.PRs) != 2 || w.Text != "A darker footer; Footer links" || w.PRs[0].URL != "https://github.com/acme/site/pull/3" {
		t.Errorf("a running one says what it merged, not its last words: %+v", w)
	}
	if w := by[""]; len(w.PRs) != 2 || w.Project != "bank, api" && w.Project != "api, bank" {
		t.Errorf("PRs no session here did share one: %+v", w)
	}
	if len(s.Merged) != 6 || len(s.Finished) != 1 {
		t.Errorf("an older ccs still reads its lists: %d merged, %d finished", len(s.Merged), len(s.Finished))
	}
}

// What a row says is an outcome or it isn't there.
func TestAwayOutcomes(t *testing.T) {
	const weak = "It started a minute ago and is being used now, so another session is running it."
	listed := map[string]AwaySession{
		"a": {Name: "weak", Conv: said("weak", weak)},
		"b": {Name: "weak-with-pr", Conv: said("weak-with-pr", weak)},
		"c": {Name: "short-with-pr", Conv: said("short-with-pr", "The fix is merged and on main.")},
		"d": {Name: "earlier", Conv: said("earlier", "The export now copes with empty months.", weak, "I'll wait for the release, then clean up.", "Handed over.")},
	}
	s := summaryOf(t, listed, mergedBy("shop", 1, "fix: round totals", "weak-with-pr", "b"), mergedBy("shop", 2, "feat: show tax", "short-with-pr", "c"),
		ended("weak", "a"), ended("weak-with-pr", "b"), ended("short-with-pr", "c"), ended("earlier", "d"))
	got := map[string]string{}
	for _, w := range s.Works() {
		got[w.Name] = w.Text
	}
	want := map[string]string{"weak-with-pr": "Round totals", "short-with-pr": "Show tax", "earlier": "The export now copes with empty months."}
	if !maps.Equal(got, want) || s.Quiet != 1 {
		t.Errorf("%v, %d quiet", got, s.Quiet)
	}
}

// One busy project doesn't push the others out of a short list.
func TestAwayPick(t *testing.T) {
	var works []AwayWork
	for i := range 9 {
		works = append(works, AwayWork{Name: fmt.Sprintf("big-%d", i), Project: "big"})
	}
	works = append(works, AwayWork{Name: "x", Project: "small"}, AwayWork{Project: "elsewhere"})
	shown, rest := AwayPick(works, 5)
	var names []string
	for _, w := range shown {
		names = append(names, w.Name)
	}
	if !slices.Equal(names, []string{"big-0", "big-1", "big-2", "x", ""}) || len(rest) != 6 {
		t.Errorf("%q, %d left", names, len(rest))
	}
	if shown, rest = AwayPick(works, 50); len(shown) != 11 || len(rest) != 0 {
		t.Error("room for all")
	}
}

// A summary an older ccs kept has only its two flat lists.
func TestAwayOldSummary(t *testing.T) {
	s := AwaySummary{Merged: []AwayRow{{Name: "shop#1", Text: "One"}, {Name: "shop#2", Text: "Two"}, {Name: "bank#3", Text: "Three"}},
		Finished: []AwayRow{{Name: "worker", Text: "The export works."}, {Name: "run-01"}, {Name: "run-02"}}}
	w := s.Works()
	if len(w) != 3 || w[0].Name != "worker" || w[1].Project != "shop" || w[1].Text != "One; Two" || len(w[2].PRs) != 1 {
		t.Errorf("%+v", w)
	}
}
