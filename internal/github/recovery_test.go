package github

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

// A watcher that fell behind (its searches refused) still answers for the
// PRs it holds, marked as of its last read, so the list doesn't ask GitHub
// about all of them the moment the allowance comes back.
func TestABehindWatcherStillAnswersAsOf(t *testing.T) {
	now := time.Now()
	read := now.Add(-26 * time.Minute)
	watchServing(t, true, now.Add(-20*time.Minute), map[string]*WatchedPR{prA: {URL: prA, Number: 1, State: "open", FullAt: read}})
	have, rest := fromWatch([]string{prA, prB}, now)
	if len(rest) != 1 || rest[0] != prB {
		t.Errorf("only the PR the watcher lacks is asked: %v", rest)
	}
	if p := have[prA]; p.State != "OPEN" || !p.AsOf.Equal(read) {
		t.Errorf("the watcher's record, as of its last read: %+v", p)
	}
	watchServing(t, true, now.Add(-time.Minute), map[string]*WatchedPR{prA: {URL: prA, Number: 1, State: "open", FullAt: read}})
	if have, _ := fromWatch([]string{prA}, now); !have[prA].AsOf.IsZero() {
		t.Errorf("a fresh watcher's answer isn't old news: %+v", have[prA])
	}
}

// graphqlCounters answers the GraphQL probe from two counters in turn, as
// GitHub does: the first reading from counter b, then a, then b...
func graphqlCounters(t *testing.T, a, b allowance) *int {
	t.Helper()
	limitEnv(t, nil, `{"resources":{}}`)
	n := new(int)
	RunGH = func(args ...string) ([]byte, error) {
		if fmt.Sprint(args) != fmt.Sprint(graphqlProbe) {
			return nil, errors.New("unexpected " + fmt.Sprint(args))
		}
		c := b
		if *n%2 == 1 {
			c = a
		}
		*n++
		return fmt.Appendf(nil, "HTTP/2.0 200 OK\r\nX-Ratelimit-Limit: %d\r\nX-Ratelimit-Remaining: %d\r\nX-Ratelimit-Reset: %d\r\n\r\n{}", c.Limit, c.Remaining, c.Reset), nil
	}
	return n
}

// A refusal probed while the other counter answers still finds the spent
// one, and backs off until its reset, not a minute.
func TestRefusalFindsTheSpentCounter(t *testing.T) {
	now := time.Now()
	resetA := now.Add(5 * time.Minute).Truncate(time.Second)
	graphqlCounters(t,
		allowance{Limit: 5000, Remaining: 0, Reset: resetA.Unix()},
		allowance{Limit: 5000, Remaining: 2976, Reset: now.Add(40 * time.Minute).Unix()})
	if until, why := limitReset("graphql", now); !until.Equal(resetA) {
		t.Errorf("until %v (%s), want the spent counter's reset %v", until, why, resetA)
	}
}

// The other counter having points never drops the backoff; the counter
// that set it showing points does.
func TestOtherCounterKeepsTheBackoff(t *testing.T) {
	now := time.Now()
	resetA := now.Add(30 * time.Minute).Truncate(time.Second)
	graphqlCounters(t,
		allowance{Limit: 5000, Remaining: 4000, Reset: resetA.Unix()},
		allowance{Limit: 5000, Remaining: 2976, Reset: now.Add(40 * time.Minute).Unix()})
	WriteJSON(ghLimitPath(), map[string]time.Time{"graphql": resetA})
	if _, ok := limitedUntil("graphql", now); !ok {
		t.Fatal("the other counter's points dropped the backoff")
	}
	resetChecked()
	if _, ok := limitedUntil("graphql", now); ok {
		t.Error("the counter that set it has points: the backoff stands")
	}
}
