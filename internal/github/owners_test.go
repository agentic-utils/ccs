package github

import (
	"bytes"
	"encoding/json"
	"flag"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// --owner given with commas and given more than once is the same set,
// whatever the order or case.
func TestOwnerFlagCommaAndRepeatedAgree(t *testing.T) {
	parse := func(args ...string) (string, error) {
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		set := new(string)
		fs.Var(ownersFlag{set}, "owner", "")
		err := fs.Parse(args)
		return *set, err
	}
	for _, args := range [][]string{
		{"--owner", "acme,beta-org,cedar"},
		{"--owner", "cedar", "--owner", "acme", "--owner", "beta-org"},
		{"--owner", "Cedar,acme", "--owner=beta-org,", "--owner", "acme"},
	} {
		got, err := parse(args...)
		if err != nil || got != "acme,beta-org,cedar" {
			t.Errorf("%v: %q, %v", args, got, err)
		}
	}
	if got, err := parse(); err != nil || got != "" {
		t.Errorf("no --owner is every owner: %q, %v", got, err)
	}
	if !sameOwners("b,A", "a,b") || sameOwners("a", "a,b") {
		t.Error("sameOwners compares sets")
	}
	if !ownersCover("", "any/repo") || !ownersCover("acme,beta", "Beta/x") || ownersCover("acme", "beta/x") {
		t.Error("ownersCover")
	}
}

// ownerEvents runs one pass for owner at now and returns its events.
func ownerEvents(t *testing.T, owner string, now time.Time) []PREvent {
	t.Helper()
	before, _ := os.ReadFile(PREventsPath())
	if err := WatchPass("me", owner, now); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(PREventsPath())
	var got []PREvent
	for _, line := range strings.Split(strings.TrimSpace(string(after[len(before):])), "\n") {
		if line == "" {
			continue
		}
		var e PREvent
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("not JSON: %q", line)
		}
		got = append(got, e)
	}
	return got
}

func eventNames(es []PREvent) []string {
	var out []string
	for _, e := range es {
		out = append(out, strings.TrimSpace(e.Event+" "+e.PR))
	}
	return out
}

// Several owners are one search a pass, the open and the merged alike,
// each owner passed as its own --owner.
func TestWatchSearchesEveryOwnerAtOnce(t *testing.T) {
	g := watchWorld(t)
	g.byOwner = true
	now := time.Now()
	a := &fakePR{repo: "acme/x", number: 1, state: "open", head: "h1", mergeable: "clean"}
	b := &fakePR{repo: "beta/y", number: 2, state: "open", head: "h2", mergeable: "clean"}
	c := &fakePR{repo: "cedar/z", number: 3, state: "open", head: "h3", mergeable: "clean"}
	for _, p := range []*fakePR{a, b, c} {
		pending(p)
	}
	g.prs = []*fakePR{a, b, c}
	ownerEvents(t, "beta,acme", now)
	if !slices.Equal(g.searchOwners, []string{"acme,beta", "acme,beta"}) {
		t.Errorf("one open and one merged search, each with every owner: %q", g.searchOwners)
	}
	s, _ := LoadPRWatchState()
	if s.Owner != "acme,beta" || s.PRs[a.url()] == nil || s.PRs[b.url()] == nil || s.PRs[c.url()] != nil {
		t.Errorf("the state holds the set and its owners' PRs: %q %v", s.Owner, s.PRs)
	}
}

// A state written when --owner took one owner, as a plain string in any
// case, still reads as that owner's watch: no fresh start.
func TestWatchReadsASingleOwnerState(t *testing.T) {
	g := watchWorld(t)
	now := time.Now()
	a := &fakePR{repo: "acme/x", number: 1, state: "open", head: "h1", mergeable: "clean"}
	pending(a)
	g.prs = []*fakePR{a}
	old := `{"author":"me","owner":"Acme","started":"` + now.Add(-time.Hour).UTC().Format(time.RFC3339) +
		`","updated":"` + now.Add(-3*time.Minute).UTC().Format(time.RFC3339) +
		`","version":2,"prs":{"` + a.url() + `":{"url":"` + a.url() + `","repo":"acme/x","number":1,"state":"open","head":"h1","checks":"pending"}}}`
	if err := os.WriteFile(PRWatchStatePath(), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	b := &fakePR{repo: "acme/w", number: 9, state: "open", head: "b1", mergeable: "clean"}
	pending(b)
	g.prs = append(g.prs, b)
	if got := eventNames(ownerEvents(t, "acme", now)); !slices.Equal(got, []string{"new " + b.url()}) {
		t.Errorf("the old state carries on: only the new PR is news: %v", got)
	}
	var out bytes.Buffer
	if code := RunPRs([]string{"--offline", "--json", "--owner", "ACME"}, &out, io.Discard); code != 0 || !strings.Contains(out.String(), a.url()) {
		t.Errorf("ccs prs --owner reads it as the same owner: %d %s", code, out.String())
	}
}

// Adding an owner records its PRs quietly (its merges too), the watched
// owner's PRs carry on, and dropping an owner forgets its PRs without
// saying they ended.
func TestWatchOwnerChangeSeedsOnlyTheNewOwner(t *testing.T) {
	g := watchWorld(t)
	g.byOwner = true
	now := time.Now()
	a := &fakePR{repo: "acme/x", number: 1, state: "open", head: "h1", mergeable: "clean"}
	green(a) // awaiting review
	g.prs = []*fakePR{a}
	if got := eventNames(ownerEvents(t, "acme", now)); !slices.Equal(got, []string{"watch_started", "needs_review " + a.url()}) {
		t.Fatalf("first pass: %v", got)
	}

	b := &fakePR{repo: "beta/y", number: 2, state: "open", head: "h2", mergeable: "clean"}
	pending(b)
	c := &fakePR{repo: "beta/y", number: 3, state: "merged", head: "h3", mergedAt: now.Add(time.Minute)}
	r := &fakePR{repo: "beta/y", number: 4, state: "open", head: "h4", mergeable: "clean"}
	green(r) // awaiting review already: said once, as a first pass would
	d := &fakePR{repo: "acme/x", number: 5, state: "open", head: "h5", mergeable: "clean"}
	pending(d)
	g.prs = append(g.prs, b, c, r, d)
	now = now.Add(3 * time.Minute)
	es := ownerEvents(t, "beta,acme", now)
	got := eventNames(es)
	slices.Sort(got)
	want := []string{"needs_review " + r.url(), "new " + d.url(), "watch_started"}
	if !slices.Equal(got, want) {
		t.Errorf("adding an owner: got %v, want %v", got, want)
	}
	if len(es) == 0 || es[0].Event != "watch_started" || !strings.Contains(es[0].Review, "acme, beta") || !strings.Contains(es[0].Review, "was acme") {
		t.Errorf("watch_started names the new owners and the old: %+v", es)
	}
	s, _ := LoadPRWatchState()
	if s.Owner != "acme,beta" || s.PRs[b.url()] == nil || s.PRs[c.url()] == nil || s.PRs[c.url()].State != "merged" {
		t.Errorf("the new owner's PRs are recorded: %q %v", s.Owner, s.PRs)
	}
	if !s.Started.Before(now.Add(-time.Minute)) {
		t.Errorf("the watch's start stays: %v", s.Started)
	}

	now = now.Add(3 * time.Minute)
	if got := eventNames(ownerEvents(t, "acme,beta", now)); len(got) != 0 {
		t.Errorf("the same set in another order is the same watch: %v", got)
	}

	now = now.Add(3 * time.Minute)
	if got := eventNames(ownerEvents(t, "beta", now)); !slices.Equal(got, []string{"watch_started"}) {
		t.Errorf("dropping an owner: no merged or closed for its PRs: %v", got)
	}
	s, _ = LoadPRWatchState()
	if s.PRs[a.url()] != nil || s.PRs[d.url()] != nil || s.PRs[b.url()] == nil {
		t.Errorf("the dropped owner's PRs are forgotten, the rest kept: %v", s.PRs)
	}
}
