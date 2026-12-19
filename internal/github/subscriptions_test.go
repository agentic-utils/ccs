package github

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

func TestExplicitSubscriptions(t *testing.T) {
	const url = "https://github.com/example/sample/pull/42"
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	path := "repos/example/sample/issues/42/comments?since=2025-12-31T23:59:59Z&per_page=100&page="
	pull := "repos/example/sample/pulls/42"
	bodies := map[string]string{pull: `{"state":"closed","merged_at":"2026-01-01T00:00:00Z"}`, path + "2": `[]`}
	var rows []issueReply
	for i := 1; i <= 100; i++ {
		rows = append(rows, issueReply{int64(i), now})
	}
	page, _ := json.Marshal(rows)
	bodies[path+"1"] = string(page)
	server := etagEnv(t, bodies)
	file := func(i int) string {
		return filepath.Join(filepath.Dir(state.SettingsPath), fmt.Sprintf("events-00000000-0000-0000-0000-%012d.json", i))
	}
	for i := range 2 {
		if err := os.WriteFile(file(i), []byte(`{"Renewed":"2026-01-01T00:00:00Z","Subs":[{"Target":"`+url+`","Since":"2026-01-01T00:00:00Z"}]}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var st PRWatchState
	events := pollSubscriptions(&st, now)
	if len(events) != 100 || server.full != 3 || len(st.PRs) != 0 || st.Subscriptions[url].Last.State != "merged" {
		t.Fatalf("events %d calls %d state %+v", len(events), server.full, st)
	}
	if err := os.Remove(file(0)); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(st)
	var resumed PRWatchState
	if err := json.Unmarshal(data, &resumed); err != nil {
		t.Fatal(err)
	}
	resumed.PRs = map[string]*WatchedPR{url: {State: "merged"}}
	if got := pollSubscriptions(&resumed, now); len(got) != 0 || server.notMod != 2 || server.full != 3 {
		t.Fatalf("replayed %d calls %+v", len(got), server)
	}
	pollSubscriptions(&resumed, now.Add(73*time.Hour))
	if len(resumed.Subscriptions) != 0 || server.notMod != 2 {
		t.Fatal("expired subscription polled")
	}
}

func TestSubscriptionOutsideDiscovery(t *testing.T) {
	const url = "https://github.com/example/sample/pull/42"
	const pull = "repos/example/sample/pulls/42"
	bodies := map[string]string{
		pull: `{"state":"open","head":{"sha":"abc"},"draft":true}`,
		"repos/example/sample/commits/abc/check-runs?per_page=100&page=1": `{"check_runs":[]}`,
		"repos/example/sample/commits/abc/status?per_page=100&page=1":     `{"statuses":[{"state":"failure","context":"test"}]}`,
		pull + "/reviews?per_page=100&page=1":                             `[]`,
	}
	etagEnv(t, bodies)
	p, err := subscriptionRead(WatchedPR{URL: url, Repo: "example/sample", Number: 42, State: "open"}, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var events []string
	subscriptionChanges(&WatchedPR{State: "open", Checks: "pending"}, p, func(s string) { events = append(events, s) })
	if len(events) != 1 || events[0] != "checks_failing" {
		t.Fatal(events)
	}
}

func TestObsoleteSubscriptionEvent(t *testing.T) {
	const url = "https://github.com/example/project/pull/7"
	s := PRWatchState{Subscriptions: map[string]subscriptionSnapshot{url: {Last: &WatchedPR{State: "open", Head: "new", Checks: "success"}}}}
	if !s.Obsolete(url, "approved", "old") || s.Obsolete(url, "approved", "new") || !s.Obsolete(url, "checks_failing", "new") {
		t.Fatal("wrong explicit subscription decision")
	}
	s.PRs = map[string]*WatchedPR{"https://github.com/Example/Project/pull/7": {State: "merged"}}
	if !s.Obsolete(url, "checks_passed", "") || s.Obsolete(url, "merged", "old") {
		t.Fatal("quick pass must take precedence")
	}
	if (PRWatchState{}).Obsolete(url, "approved", "old") {
		t.Fatal("missing state suppressed event")
	}
}
