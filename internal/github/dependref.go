package github

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// Waits on a commit reaching a branch, beside waits on a PR merging: a repo
// that merges into a staging branch and promotes to its release branch
// later needs "after commit X is on main", not "after PR B merged", since B
// merging into staging leaves main without the change.
//
//   owner/repo@<sha>[:<branch>]  the commit is on branch (default: the repo's
//                                default branch, looked up when declared)
//   <PR>@<branch>                the PR has merged and its merge commit is on
//                                branch
//
// Both are stored in one spelling, owner/repo@<sha>:<branch> and
// https://github.com/owner/repo/pull/N@<branch>, in PRDepend.After beside PR
// addresses, and go everywhere a prerequisite PR goes: a commit on its
// branch counts as merged (for good), one not there yet as open, and a PR
// closed without merging as closed. When it got there isn't known, so
// merged_early never faults a PR for one found on its branch.

var (
	commitRef  = regexp.MustCompile(`^([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)@([0-9a-f]{7,40}):(.+)$`)
	prOnBranch = regexp.MustCompile(`^(https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[0-9]+)@(.+)$`)
	commitURL  = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/commit/([0-9A-Fa-f]{7,40})$`)
	shaText    = regexp.MustCompile(`^[0-9A-Fa-f]{7,40}$`)
	// branchText is what a branch name may be here: git refuses spaces, ':'
	// and these in a ref name anyway.
	branchText = regexp.MustCompile(`^[^\s:~^?*\[\\]+$`)
)

// isRef: u is a wait on a commit or on a PR reaching a branch, not a PR.
func isRef(u string) bool { return commitRef.MatchString(u) || prOnBranch.MatchString(u) }

// refPR is the PR a <PR>@<branch> wait names, else "".
func refPR(u string) string {
	if m := prOnBranch.FindStringSubmatch(u); m != nil {
		return m[1]
	}
	return ""
}

// basePR is the PR a prerequisite stands for in a chain: the PR itself, or
// the one a <PR>@<branch> wait names; a commit stands for nothing.
func basePR(u string) string {
	if p := refPR(u); p != "" {
		return p
	}
	return u
}

// refName is a wait's short name, "repo@abc1234 on main" or "repo#N on
// main", when u is one.
func refName(u string) (string, bool) {
	if m := commitRef.FindStringSubmatch(u); m != nil {
		return fmt.Sprintf("%s@%s on %s", m[2], m[3][:min(7, len(m[3]))], m[4]), true
	}
	if m := prOnBranch.FindStringSubmatch(u); m != nil {
		return PRName(m[1]) + " on " + m[2], true
	}
	return "", false
}

// refRepo is the owner and repo a stored wait names, for resolving a short
// repo name.
func refRepo(u string) (owner, repo string, ok bool) {
	if m := commitRef.FindStringSubmatch(u); m != nil {
		return m[1], m[2], true
	}
	if p := transcript.PRURL.FindStringSubmatch(basePR(u)); p != nil {
		return p[1], p[2], true
	}
	return "", "", false
}

// CommitOnBranch: sha is reachable from branch in repo, by GitHub's compare
// of branch...sha ("behind" or "identical": nothing on sha that branch
// lacks). Through ghGet, so an unchanged answer costs nothing. Stubbed in
// tests.
var CommitOnBranch = func(repo, sha, branch string) (bool, error) {
	var c struct {
		Status string `json:"status"`
	}
	// per_page=1: only the status is read, never the commits it lists.
	if err := ghJSON(&c, fmt.Sprintf("repos/%s/compare/%s...%s?per_page=1", repo, branchPath(branch), sha)); err != nil {
		return false, err
	}
	switch c.Status {
	case "behind", "identical":
		return true, nil
	case "ahead", "diverged":
		return false, nil
	}
	return false, fmt.Errorf("compare %s...%s in %s: status %q", branch, sha, repo, c.Status)
}

// prMerge is a PR's state ("merged", "closed" or "open"), when it merged
// and its merge commit. Stubbed in tests.
var prMerge = func(pr string) (ended, mergedAt, sha string, err error) {
	p := transcript.PRURL.FindStringSubmatch(pr)
	if p == nil {
		return "", "", "", fmt.Errorf("not a PR: %s", pr)
	}
	var r struct {
		State          string `json:"state"`
		MergedAt       string `json:"merged_at"`
		MergeCommitSHA string `json:"merge_commit_sha"`
	}
	if err := ghJSON(&r, fmt.Sprintf("repos/%s/%s/pulls/%s", p[1], p[2], p[3])); err != nil {
		return "", "", "", err
	}
	switch {
	case r.MergedAt != "":
		return "merged", r.MergedAt, r.MergeCommitSHA, nil
	case r.State == "closed":
		return "closed", "", "", nil
	}
	return "open", "", "", nil
}

// defaultBranch is repo's default branch, for a commit wait that names
// none. Stubbed in tests.
var defaultBranch = func(repo string) (string, error) {
	var r struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := ghJSON(&r, "repos/"+repo); err != nil {
		return "", err
	}
	if r.DefaultBranch == "" {
		return "", fmt.Errorf("GitHub named no default branch for %s", repo)
	}
	return r.DefaultBranch, nil
}

// RefEnd is a commit or <PR>@<branch> wait as a PR's end state: "merged"
// once on its branch, "open" until then, "closed" for a PR closed without
// merging. When it reached the branch isn't known, so mergedAt is empty.
func RefEnd(u string) (ended, mergedAt string, err error) {
	if m := commitRef.FindStringSubmatch(u); m != nil {
		in, err := CommitOnBranch(m[1]+"/"+m[2], m[3], m[4])
		if err != nil {
			return "", "", err
		}
		if in {
			return "merged", "", nil
		}
		return "open", "", nil
	}
	m := prOnBranch.FindStringSubmatch(u)
	if m == nil {
		return "", "", fmt.Errorf("not a commit or PR on a branch: %s", u)
	}
	ended, _, sha, err := prMerge(m[1])
	if err != nil || ended != "merged" {
		return ended, "", err
	}
	if sha == "" {
		return "", "", fmt.Errorf("%s merged, but GitHub gave no merge commit", PRName(m[1]))
	}
	p := transcript.PRURL.FindStringSubmatch(m[1])
	in, err := CommitOnBranch(p[1]+"/"+p[2], sha, m[2])
	if err != nil {
		return "", "", err
	}
	if in {
		return "merged", "", nil
	}
	return "open", "", nil
}

// prereqEnd is what GitHub says now of a prerequisite, a PR (PREnd) or a
// commit or PR reaching a branch (RefEnd).
func prereqEnd(u string) (ended, mergedAt string, err error) {
	if isRef(u) {
		return RefEnd(u)
	}
	return PREnd(u)
}

// knownOwners is the owners of the repos called repo among the PRs ccs
// knows: the watcher's state, the claims and the dependencies.
func knownOwners(repo string) []string {
	owners := map[string]bool{}
	note := func(u string) {
		if o, r, ok := refRepo(u); ok && r == repo {
			owners[o] = true
		}
	}
	st, _ := LoadPRWatchState()
	for u := range st.PRs {
		note(u)
	}
	for u := range LoadClaims().Claims {
		note(u)
	}
	for u, d := range LoadDepends().Depends {
		note(u)
		for _, a := range d.After {
			note(a)
		}
	}
	out := make([]string, 0, len(owners))
	for o := range owners {
		out = append(out, o)
	}
	slices.Sort(out)
	return out
}

// resolveAfter turns what was typed after --after into a prerequisite: a PR
// (resolvePR), <PR>@<branch>, or a commit: owner/repo@<sha>[:<branch>],
// repo@<sha>[:<branch>] when ccs knows one repo of that name, or the
// commit's address with an optional :<branch>. A commit with no branch
// waits for the repo's default branch, asked of GitHub now; a commit
// GitHub can't compare with its branch is refused, since a typo would
// otherwise hold the PR for ever.
func resolveAfter(ref string) (string, error) {
	if strings.HasPrefix(ref, "https://github.com/") && strings.Contains(ref, "/commit/") {
		addr, branch := ref, ""
		if i := strings.LastIndex(ref, ":"); i >= len("https://") {
			addr, branch = ref[:i], ref[i+1:]
		}
		m := commitURL.FindStringSubmatch(addr)
		if m == nil {
			return "", fmt.Errorf("not a commit: %s", ref)
		}
		return commitWait(m[1], m[2], m[3], branch, ref)
	}
	left, right, found := strings.Cut(ref, "@")
	if !found {
		return resolvePR(ref)
	}
	if transcript.PRURL.MatchString(left) || prShort.MatchString(left) {
		pr, err := resolvePR(left)
		if err != nil {
			return "", err
		}
		if !branchText.MatchString(right) {
			return "", fmt.Errorf("not a branch: %q (give <PR>@<branch>)", right)
		}
		return pr + "@" + right, nil
	}
	sha, branch, _ := strings.Cut(right, ":")
	owner, repo, hasOwner := strings.Cut(left, "/")
	if !hasOwner {
		repo = left
		switch owners := knownOwners(repo); len(owners) {
		case 1:
			owner = owners[0]
		case 0:
			return "", fmt.Errorf("ccs knows no repo called %s: give owner/%s@%s", repo, repo, right)
		default:
			return "", fmt.Errorf("more than one owner has a repo called %s: give owner/%s@%s", repo, repo, right)
		}
	}
	return commitWait(owner, repo, sha, branch, ref)
}

var repoPart = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// commitWait is a commit wait's stored spelling, its branch the repo's
// default when none is given, once GitHub has compared the commit with it.
func commitWait(owner, repo, sha, branch, typed string) (string, error) {
	if !repoPart.MatchString(owner) || !repoPart.MatchString(repo) || !shaText.MatchString(sha) {
		return "", fmt.Errorf("not a PR or commit: %s (give a PR, <PR>@<branch>, or owner/repo@<sha>[:<branch>])", typed)
	}
	sha = strings.ToLower(sha)
	full := owner + "/" + repo
	if branch == "" {
		b, err := defaultBranch(full)
		if err != nil {
			return "", fmt.Errorf("couldn't find %s's default branch: %w (name one: %s@%s:<branch>)", full, err, full, sha)
		}
		branch = b
	}
	if !branchText.MatchString(branch) {
		return "", fmt.Errorf("not a branch: %q", branch)
	}
	if _, err := CommitOnBranch(full, sha, branch); err != nil {
		return "", fmt.Errorf("couldn't compare %s with %s in %s: %w", sha, branch, full, err)
	}
	return fmt.Sprintf("%s@%s:%s", full, sha, branch), nil
}
