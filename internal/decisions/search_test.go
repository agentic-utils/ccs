package decisions

import (
	"strings"
	"testing"
	"time"
)

func found(t *testing.T, ds []Decision, query string) string {
	t.Helper()
	es, _ := Search(Index(ds), ParseQuery(query), at(20))
	ids := make([]string, len(es))
	for i, e := range es {
		ids[i] = e.ID
	}
	return strings.Join(ids, " ")
}

func TestSearch(t *testing.T) {
	ds := []Decision{
		{ID: "db", Title: "Database: Postgres", By: ByUser, At: at(19), Session: "shop-orchestrator", SessionID: "s-1", Agent: "claude", Cwd: "/x/shop",
			Question: "Which store holds the orders?", Options: []Option{{Label: "Postgres", Chosen: true}, {Label: "SQLite", Description: "Nothing to run"}}},
		{ID: "retry", Title: "Kept retries in the queue", By: ByAgent, At: at(10), Session: "checkout-worker", Agent: "codex", Cwd: "/x/shop/.claude/worktrees/w",
			Why: "It knows which attempts ran"},
		{ID: "go", Title: "Merge now", By: ByUser, At: at(18), Session: "web", Agent: "claude", Cwd: "/x/web",
			Options: []Option{{Label: "Merge now", Chosen: true}, {Label: "Wait"}}},
	}
	for query, want := range map[string]string{
		"":                       "db retry", // the go-ahead waits for a search
		"sqlite":                 "db",       // an option not taken
		"RUN nothing":            "db",       // any order, any case, a description
		"attempts":               "retry",    // the reason
		"orders":                 "db",       // the question
		"checkout":               "retry",    // the session
		"tempts":                 "",         // words by their start
		"merge":                  "go",       // a word finds a go-ahead
		"is:goahead":             "go",
		"-is:goahead":            "db retry",
		"by:you":                 "db",
		"by:agents":              "retry",
		"-by:you":                "retry",
		"in:shop":                "db retry", // a worktree counts as its repo
		"age:<5d":                "db",
		"age:>5d":                "retry",
		"kind:codex":             "retry",
		"session:worker":         "retry",
		"session:s-1":            "db",
		"-session:shop postgres": "",
		"by:":                    "db retry", // still being typed
		"by:nobody":              "",         // no such value: a word to look for
	} {
		if got := found(t, ds, query); got != want {
			t.Errorf("%q finds %q, want %q", query, got, want)
		}
	}
	if es, n := Search(Index(ds), ParseQuery("").By(ByUser), at(20)); len(es) != 1 || n != 1 {
		t.Errorf("the user's own: %d and %d go-aheads", len(es), n)
	}
}

func TestGoAhead(t *testing.T) {
	picked := func(label string) Decision {
		return Decision{By: ByUser, Options: []Option{{Label: label, Chosen: true}, {Label: "No"}}}
	}
	noted, both, agent := picked("Merge now"), picked("Merge now"), picked("Merge now")
	noted.Why = "it's late"
	both.Options[1].Chosen = true
	agent.By = ByAgent
	for _, c := range []struct {
		d    Decision
		want bool
	}{
		{picked("Merge now"), true}, {picked("Yes"), true}, {picked("Go ahead"), true},
		{picked("Merge queue for every repo from today"), false}, // too long to be only that
		{picked("Postgres"), false}, {picked("Mergers"), false},
		{noted, false}, {both, false}, {agent, false},
		{Decision{By: ByUser, Other: "yes"}, false},
	} {
		if got := c.d.GoAhead(); got != c.want {
			t.Errorf("%v: %v", c.d.Chosen(), got)
		}
	}
}

func BenchmarkSearch(b *testing.B) {
	ds := make([]Decision, 7000)
	for i := range ds {
		ds[i] = Decision{ID: NewID(string(rune(i))), Title: "Made up", By: ByUser, At: at(1), Question: strings.Repeat("some words of a question ", 40)}
	}
	es, q := Index(ds), ParseQuery("question zebra")
	for b.Loop() {
		Search(es, q, time.Time{})
	}
}
