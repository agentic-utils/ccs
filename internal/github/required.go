package github

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// Required checks: the checks a PR's base branch requires before a merge,
// from its rulesets (rules/branches, readable with read access) and its
// classic branch protection (the branch's protection summary). A failing
// check outside them is optional: the list still shows it (a failed
// optional check often skipped the build or deploy after it), but triage
// doesn't call the PR's session stalled on it (OpenPRsByOwner,
// status).

// requiredTTL is how long one base branch's required checks are kept in a
// process: rules change rarely, and every open PR on a base asks.
const requiredTTL = 10 * time.Minute

type requiredEntry struct {
	at     time.Time
	checks []string
	err    error
}

var (
	requiredMu    sync.Mutex
	requiredCache = map[string]requiredEntry{}
)

// branchPath is a branch name for a REST path, each segment escaped.
func branchPath(branch string) string {
	parts := strings.Split(branch, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// requiredChecks is the check names repo's branch requires, sorted; an
// error when either source can't be read, since a protection left unread
// could require any check. Stubbed in tests.
var requiredChecks = func(repo, branch string) ([]string, error) {
	key := repo + "@" + branch
	now := time.Now()
	requiredMu.Lock()
	e, ok := requiredCache[key]
	requiredMu.Unlock()
	if ok && now.Sub(e.at) < requiredTTL {
		return e.checks, e.err
	}
	checks, err := fetchRequiredChecks(repo, branch)
	requiredMu.Lock()
	requiredCache[key] = requiredEntry{now, checks, err}
	requiredMu.Unlock()
	return checks, err
}

// fetchRequiredChecks asks GitHub for requiredChecks.
func fetchRequiredChecks(repo, branch string) ([]string, error) {
	if repo == "" || branch == "" {
		return nil, errors.New("no base branch")
	}
	var rules []struct {
		Type       string `json:"type"`
		Parameters struct {
			RequiredStatusChecks []struct {
				Context string `json:"context"`
			} `json:"required_status_checks"`
		} `json:"parameters"`
	}
	if err := ghJSON(&rules, fmt.Sprintf("repos/%s/rules/branches/%s", repo, branchPath(branch))); err != nil {
		return nil, fmt.Errorf("rulesets: %w", err)
	}
	var br struct {
		Protected  bool `json:"protected"`
		Protection *struct {
			Enabled              bool `json:"enabled"`
			RequiredStatusChecks *struct {
				Contexts []string `json:"contexts"`
				Checks   []struct {
					Context string `json:"context"`
				} `json:"checks"`
			} `json:"required_status_checks"`
		} `json:"protection"`
	}
	if err := ghJSON(&br, fmt.Sprintf("repos/%s/branches/%s", repo, branchPath(branch))); err != nil {
		return nil, fmt.Errorf("branch protection: %w", err)
	}
	var out []string
	for _, r := range rules {
		if r.Type != "required_status_checks" {
			continue
		}
		for _, c := range r.Parameters.RequiredStatusChecks {
			out = append(out, c.Context)
		}
	}
	if br.Protected {
		if br.Protection == nil {
			return nil, errors.New("branch protection: protected, but its rules weren't shown")
		}
		if rs := br.Protection.RequiredStatusChecks; rs != nil {
			out = append(out, rs.Contexts...)
			for _, c := range rs.Checks {
				out = append(out, c.Context)
			}
		}
	}
	out = slices.DeleteFunc(out, func(s string) bool { return s == "" })
	slices.Sort(out)
	return slices.Compact(out), nil
}

// checkState is one check's outcome for requiredState.
type checkState struct {
	name    string
	pending bool
	failed  bool
}

// requiredState is the checks' verdict over the required ones only
// (success, pending, failing, none), and the failing checks that aren't
// required. A required check that hasn't reported yet is pending, as
// GitHub shows it ("Expected"). A base that requires none is "none" too:
// nothing passed that it asked for.
func requiredState(all []checkState, required []string) (string, []string) {
	var optional []string
	seen := map[string]bool{}
	pending, failing := false, false
	for _, c := range all {
		if !slices.Contains(required, c.name) {
			if c.failed {
				optional = append(optional, c.name)
			}
			continue
		}
		seen[c.name] = true
		switch {
		case c.failed:
			failing = true
		case c.pending:
			pending = true
		}
	}
	for _, r := range required {
		if !seen[r] {
			pending = true
		}
	}
	slices.Sort(optional)
	optional = slices.Compact(optional)
	switch {
	case failing:
		return "failing", optional
	case pending:
		return "pending", optional
	case len(all) == 0 || len(required) == 0:
		return "none", optional
	}
	return "success", optional
}

// reviewChecks: its checks let it be asked for a review. Every check
// green; or only optional checks failing, with no conflicts, while the base
// requires at least one check and every required one passed. A base that
// requires none, or whose rules couldn't be read, stays strict: a red PR
// in an unprotected repo is never put to a reviewer.
func (p *WatchedPR) reviewChecks() bool {
	return p.Checks == "success" || p.onlyOptionalFailing() && p.RequiredChecks == "success" && !p.Conflicts
}

// reviewOptional is the optional checks failing on a PR that awaits review
// anyway (reviewChecks), for needs_review to name; nil otherwise.
func (p *WatchedPR) reviewOptional() []string {
	if p.Checks == "success" {
		return nil
	}
	return p.Optional
}

// onlyOptionalFailing: checks are failing, but none the base requires.
func (p *WatchedPR) onlyOptionalFailing() bool {
	return p.Checks == "failing" && p.RequiredChecks != "" && p.RequiredChecks != "failing" && len(p.Optional) > 0
}

// optionalSep comes between where a PR stands and the failing checks its
// base doesn't require, every one of them named.
const optionalSep = "; optional checks failing: "

// withOptional is a status with the optional checks failing named after it.
// A draft's says only that it is one.
func withOptional(why string, names []string) string {
	if len(names) == 0 || why == "draft" {
		return why
	}
	return why + optionalSep + strings.Join(names, ", ")
}

// StatusBase is a status without the optional failures named after it: what
// decides where it sorts and what its keys do.
func StatusBase(why string) string {
	base, _, _ := strings.Cut(why, optionalSep)
	return base
}

// requiredOnly is an open PR's record as its required checks alone leave
// it, for status, when every failing check is optional.
func (p *WatchedPR) requiredOnly() *WatchedPR {
	c := *p
	c.Checks = p.RequiredChecks
	if c.Checks == "none" {
		c.Checks = "success"
	}
	return &c
}

// OptionalFailing is every failing check of an open PR when its base
// requires none of them: they don't change where it stands, so they are
// named beside it. Nil when a required one fails too, or when which are
// required isn't known: the status then names them all as failing.
func (p PRInfo) OptionalFailing() []string {
	if p.State != "OPEN" {
		return nil
	}
	if w := p.Watched; w != nil {
		if w.onlyOptionalFailing() {
			return w.Optional
		}
		return nil
	}
	// GitHub would merge an UNSTABLE one, so nothing it requires failed.
	if p.MergeState == "UNSTABLE" || len(p.Optional) == len(p.Failing) {
		return p.Failing
	}
	return nil
}

// OptionalNote names those checks, "" with none.
func (p PRInfo) OptionalNote() string {
	names := p.OptionalFailing()
	if len(names) == 0 {
		return ""
	}
	return "optional failing: " + strings.Join(names, ", ")
}
