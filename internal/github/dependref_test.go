package github

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// stubCommits answers CommitOnBranch from on (repo@sha:branch → on it; a
// missing key is an error) and counts the questions per key.
func stubCommits(t *testing.T, on map[string]bool) map[string]int {
	t.Helper()
	asked := map[string]int{}
	old := CommitOnBranch
	t.Cleanup(func() { CommitOnBranch = old })
	CommitOnBranch = func(repo, sha, branch string) (bool, error) {
		k := repo + "@" + sha + ":" + branch
		asked[k]++
		in, ok := on[k]
		if !ok {
			return false, errors.New("404 No commit found")
		}
		return in, nil
	}
	return asked
}

func stubDefaultBranch(t *testing.T, branch string) {
	t.Helper()
	old := defaultBranch
	t.Cleanup(func() { defaultBranch = old })
	defaultBranch = func(string) (string, error) { return branch, nil }
}

// stubPRMerge answers prMerge with state, merge time and merge commit per PR.
func stubPRMerge(t *testing.T, prs map[string][3]string) {
	t.Helper()
	old := prMerge
	t.Cleanup(func() { prMerge = old })
	prMerge = func(u string) (string, string, string, error) {
		p, ok := prs[u]
		if !ok {
			return "", "", "", errors.New("unknown")
		}
		return p[0], p[1], p[2], nil
	}
}

func TestDependsAfterACommitOrAPROnABranch(t *testing.T) {
	watchWorld(t)
	claimEnv(t)
	stubDefaultBranch(t, "main")
	stubCommits(t, map[string]bool{
		"o/r@abcdef1:main":        false,
		"o/r@abcdef1:release/2.0": false,
		"o/r@abcdef1234:main":     false,
	})
	run := func(args ...string) (int, string) {
		var out, errs bytes.Buffer
		code := RunDepends(args, &out, &errs)
		return code, out.String() + errs.String()
	}
	a, b := "https://github.com/o/r/pull/1", "https://github.com/o/r/pull/2"
	// A commit, its branch the repo's default; upper case is the same commit.
	if code, out := run(b, "--after", "o/r@ABCDEF1"); code != 0 || !strings.Contains(out, "r#2 waits for r@abcdef1 on main") {
		t.Errorf("a commit on the default branch: %d %q", code, out)
	}
	// A branch named, a commit's address, a PR on a branch, and repo@sha
	// once ccs knows the repo.
	for _, c := range []struct{ typed, stored string }{
		{"o/r@abcdef1:release/2.0", "o/r@abcdef1:release/2.0"},
		{"https://github.com/o/r/commit/abcdef1234", "o/r@abcdef1234:main"},
		{"o/r#3@main", "https://github.com/o/r/pull/3@main"},
		{"r@abcdef1", "o/r@abcdef1:main"},
	} {
		if got, err := resolveAfter(c.typed); err != nil || got != c.stored {
			t.Errorf("%s: got %q %v, want %q", c.typed, got, err, c.stored)
		}
	}
	if code, out := run(b, "--after", "o/r#3@main"); code != 0 || !strings.Contains(out, "r#3 on main") {
		t.Errorf("a PR on a branch: %d %q", code, out)
	}
	if d := LoadDepends().Depends[b]; d == nil || !slices.Equal(d.After, []string{"o/r@abcdef1:main", "https://github.com/o/r/pull/3@main"}) {
		t.Errorf("stored in one spelling: %+v", d)
	}
	for _, bad := range [][]string{
		{a, "--after", "o/r@xyz1234"},          // not a sha
		{a, "--after", "o/r@abcdef1:bad name"}, // not a branch
		{a, "--after", "o/r@abcdef9"},          // GitHub can't compare it: a typo would hold it for ever
		{a, "--after", "nope@abcdef1"},         // a repo ccs doesn't know
		{a, "--after", "o/r#1@main"},           // itself, on another branch
		{"o/r#3", "--after", b},                // a circle: r#2 waits for r#3 on main
	} {
		if code, out := run(bad...); code == 0 {
			t.Errorf("%v should be refused: %q", bad, out)
		}
	}
	if code, out := run(); code != 0 || !strings.Contains(out, "r#2 after r@abcdef1 on main, r#3 on main") {
		t.Errorf("listed by short name: %d %q", code, out)
	}
}

func TestCommitOnBranchReadsGitHubsCompare(t *testing.T) {
	watchWorld(t)
	status, fail := "behind", false
	var paths []string
	RunGH = func(a ...string) ([]byte, error) {
		paths = append(paths, a[1])
		if fail {
			return nil, errors.New("HTTP 404")
		}
		return []byte(`{"status":"` + status + `","ahead_by":0}`), nil
	}
	for s, want := range map[string]bool{"behind": true, "identical": true, "ahead": false, "diverged": false} {
		status = s
		if got, err := CommitOnBranch("o/r", "abcdef1", "release/2.0"); err != nil || got != want {
			t.Errorf("%s: %v %v, want %v", s, got, err, want)
		}
	}
	if paths[0] != "repos/o/r/compare/release/2.0...abcdef1?per_page=1" {
		t.Errorf("compares branch...sha, one commit a page: %q", paths[0])
	}
	fail = true
	if _, err := CommitOnBranch("o/r", "abcdef1", "main"); err == nil {
		t.Error("an unknown commit is an error, never on the branch")
	}
}

func TestRefEnd(t *testing.T) {
	stubCommits(t, map[string]bool{"o/r@abcdef1:main": true, "o/r@m1:main": false, "o/r@m2:main": true})
	stubPRMerge(t, map[string][3]string{
		"https://github.com/o/r/pull/1": {"merged", "2026-01-01T00:00:00Z", "m1"},
		"https://github.com/o/r/pull/2": {"merged", "2026-01-01T00:00:00Z", "m2"},
		"https://github.com/o/r/pull/3": {"open", "", ""},
		"https://github.com/o/r/pull/4": {"closed", "", ""},
	})
	for u, want := range map[string]string{
		"o/r@abcdef1:main":                   "merged",
		"https://github.com/o/r/pull/1@main": "open", // merged into staging, not on main yet
		"https://github.com/o/r/pull/2@main": "merged",
		"https://github.com/o/r/pull/3@main": "open",
		"https://github.com/o/r/pull/4@main": "closed",
	} {
		got, at, err := prereqEnd(u)
		if err != nil || got != want || at != "" {
			t.Errorf("%s: %q %q %v, want %q with no time", u, got, at, err, want)
		}
	}
	if _, _, err := prereqEnd("o/r@fedcba9:main"); err == nil {
		t.Error("a commit GitHub can't compare: an error, never merged")
	}
}

// A PR waiting for a commit to reach main is held until GitHub's compare
// says it's there, asked once a pass while it isn't, never again once it is;
// a PR waiting for another's merge commit on main stays blocked while that
// PR has merged only into staging.
func TestWatchHoldsAPRUntilACommitIsOnItsBranch(t *testing.T) {
	g := watchWorld(t)
	claimEnv(t)
	localWorld(t)
	now := time.Now().Truncate(time.Second)
	mine := &fakePR{repo: "o/app", number: 5, state: "open", head: "h5", mergeable: "clean"}
	other := &fakePR{repo: "o/app", number: 6, state: "open", head: "h6", mergeable: "clean"}
	pending(mine)
	pending(other)
	g.prs = []*fakePR{mine, other}
	passEvents(t, now)
	commit := "o/lib@abcdef1:main"
	staged := "https://github.com/o/lib/pull/9@main"
	on := map[string]bool{"o/lib@abcdef1:main": false, "o/lib@m9:main": false}
	asked := stubCommits(t, on)
	stubPRMerge(t, map[string][3]string{"https://github.com/o/lib/pull/9": {"merged", "2026-01-01T00:00:00Z", "m9"}})
	if _, err := Depend(mine.url(), []string{commit}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := Depend(other.url(), []string{staged}, now); err != nil {
		t.Fatal(err)
	}
	step := func(want ...string) []PREvent {
		t.Helper()
		now = now.Add(3 * time.Minute)
		got := eventsSince(t, now)
		if !slices.Equal(names(got), want) {
			t.Errorf("got %v, want %v", names(got), want)
		}
		return got
	}
	if got := step("blocked app#5", "blocked app#6"); len(got) == 2 && (!slices.Equal(got[0].After, []string{commit}) || !slices.Equal(got[1].After, []string{staged})) {
		t.Errorf("blocked says what it waits for: %+v", got)
	}
	rep, err := PRsList("me", "o", true, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rep.PRs {
		want := map[string]string{mine.url(): "blocked: after lib@abcdef1 on main", other.url(): "blocked: after lib#9 on main"}[r.PR]
		if r.Status != want {
			t.Errorf("ccs prs: %s says %q, want %q", r.PR, r.Status, want)
		}
	}
	before := asked["o/lib@abcdef1:main"]
	step()
	if n := asked["o/lib@abcdef1:main"] - before; n != 1 {
		t.Errorf("asked once a pass while it isn't on main: %d", n)
	}
	on["o/lib@abcdef1:main"] = true
	if got := step("unblocked app#5"); len(got) == 1 && !slices.Equal(got[0].After, []string{commit}) {
		t.Errorf("unblocked says what it waited for: %+v", got[0])
	}
	before = asked["o/lib@abcdef1:main"]
	step()
	if asked["o/lib@abcdef1:main"] != before {
		t.Error("a commit on its branch is there for good: never asked again")
	}
	on["o/lib@m9:main"] = true // promoted from staging to main
	step("unblocked app#6")
	if d := LoadDepends().Depends; len(d) != 0 {
		t.Errorf("met waits are forgotten: %+v", d)
	}
}
