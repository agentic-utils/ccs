package github

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestWatchEmptyReviewCalls(t *testing.T) {
	g := watchWorld(t)
	for i := 1; i <= 30; i++ {
		p := &fakePR{repo: "o/demo", number: i, state: "open", head: fmt.Sprint("head", i), mergeable: "clean"}
		green(p)
		g.prs = append(g.prs, p)
	}
	var mu sync.Mutex
	calls := map[string]int{}
	RunGH = func(args ...string) ([]byte, error) {
		kind := args[0]
		if kind == "api" {
			kind = "pull"
			for _, k := range []string{"graphql", "check-runs", "status", "reviews"} {
				if strings.Contains(args[1], k) {
					kind = k
				}
			}
		}
		mu.Lock()
		calls[kind]++
		mu.Unlock()
		out, err := g.run(args...)
		if kind == "graphql" && strings.Contains(strings.Join(args, " "), "reviews(first:1){totalCount}") {
			out = []byte(strings.Replace(string(out), `"pullRequest":{`, `"pullRequest":{"reviews":{"totalCount":0},`, 1))
		}
		return out, err
	}
	events := passEvents(t, time.Now())
	t.Log(calls)
	if len(events) != 31 || calls["reviews"] != 0 || calls["graphql"] != 60 {
		t.Errorf("got %d events and %v", len(events), calls)
	}
}
