package github

import (
	"fmt"
	"sync"
)

// ghCounts counts the gh calls this process made by rate-limit resource
// (ghCall), the REST GETs GitHub answered 304 Not Modified (which GitHub
// documents as free), and the Event Streams opened (one core point each, as
// measured against x-ratelimit-used), so ccs watch can log what it spent.
// A 304 with no saved body (ghGet's error case) counts as spent.
var ghCounts = struct {
	sync.Mutex
	calls       map[string]int
	notModified int
	streamOpens int
}{calls: map[string]int{}}

func countCall(resource string) {
	ghCounts.Lock()
	ghCounts.calls[resource]++
	ghCounts.Unlock()
}

func countNotModified() {
	ghCounts.Lock()
	ghCounts.notModified++
	ghCounts.Unlock()
}

func countStreamOpen() {
	ghCounts.Lock()
	ghCounts.streamOpens++
	ghCounts.Unlock()
}

// callSpend is what ghCounts held, as takeCallCounts returns it.
type callSpend struct {
	Core, Search, GraphQL, NotModified, StreamOpens int
}

// Charged is the rate-limit points spent: every call but the 304s, plus a
// core point per stream opened.
func (c callSpend) Charged() int {
	return c.Core - c.NotModified + c.Search + c.GraphQL + c.StreamOpens
}

func (c callSpend) String() string {
	return fmt.Sprintf("gh calls: core %d (%d answered 304), search %d, graphql %d, streams opened %d; %d charged", c.Core, c.NotModified, c.Search, c.GraphQL, c.StreamOpens, c.Charged())
}

// takeCallCounts returns the counts since the last take and starts again.
func takeCallCounts() callSpend {
	ghCounts.Lock()
	defer ghCounts.Unlock()
	c := callSpend{Core: ghCounts.calls["core"], Search: ghCounts.calls["search"], GraphQL: ghCounts.calls["graphql"], NotModified: ghCounts.notModified, StreamOpens: ghCounts.streamOpens}
	ghCounts.calls, ghCounts.notModified, ghCounts.streamOpens = map[string]int{}, 0, 0
	return c
}
