package github

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/state"
)

// Each review action is one gh api POST with the path at args[1] and every
// value its own raw -f field; anything missing is refused before gh runs.
func TestReviewPostArgs(t *testing.T) {
	u := "https://github.com/acme/widgets/pull/9"
	cases := []struct {
		p    ReviewPost
		want []string
	}{
		{ReviewPost{Kind: ReviewApprove, URL: u, Commit: "abc"},
			[]string{"api", "repos/acme/widgets/pulls/9/reviews", "-X", "POST", "-f", "event=APPROVE", "-f", "commit_id=abc"}},
		{ReviewPost{Kind: ReviewChanges, URL: u, Commit: "abc", Body: " fix the name "},
			[]string{"api", "repos/acme/widgets/pulls/9/reviews", "-X", "POST", "-f", "event=REQUEST_CHANGES", "-f", "commit_id=abc", "-f", "body=fix the name"}},
		{ReviewPost{Kind: ReviewComment, URL: u, Body: "@file looks good"},
			[]string{"api", "repos/acme/widgets/issues/9/comments", "-X", "POST", "-f", "body=@file looks good"}},
		{ReviewPost{Kind: ReviewLine, URL: u, Body: "rename", Path: "a.go", Line: 12, Side: "LEFT", Commit: "abc"},
			[]string{"api", "repos/acme/widgets/pulls/9/comments", "-X", "POST", "-f", "body=rename", "-f", "commit_id=abc", "-f", "path=a.go", "-F", "line=12", "-f", "side=LEFT"}},
	}
	for _, c := range cases {
		got, err := c.p.Args()
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %v %v, want %v", c.p.Kind, got, err, c.want)
		}
		if ghResource(got) != "core" {
			t.Errorf("%s: counted against core", c.p.Kind)
		}
	}
	for _, bad := range []ReviewPost{
		{Kind: ReviewChanges, URL: u, Body: "  "},
		{Kind: ReviewComment, URL: u},
		{Kind: ReviewLine, URL: u, Body: "x", Path: "a.go", Line: 3, Side: "RIGHT"}, // no commit
		{Kind: ReviewLine, URL: u, Body: "x", Path: "a.go", Side: "RIGHT", Commit: "abc"},
		{Kind: ReviewApprove, URL: "https://example.com/not/a/pr"},
		{Kind: "merge", URL: u, Body: "x"},
	} {
		if args, err := bad.Args(); err == nil {
			t.Errorf("%+v accepted: %v", bad, args)
		}
	}
}

// PostReview goes through ghCall and never puts the body in its error.
func TestPostReviewRunsGHAndHidesTheBody(t *testing.T) {
	old, oldRun := state.SettingsPath, RunGH
	state.SettingsPath = t.TempDir() + "/settings.json"
	t.Cleanup(func() { state.SettingsPath, RunGH = old, oldRun })
	var ran [][]string
	RunGH = func(args ...string) ([]byte, error) {
		ran = append(ran, args)
		return nil, nil
	}
	oldLookup := PRActLookup
	t.Cleanup(func() { PRActLookup = oldLookup })
	PRActLookup = func(url string) (map[string]PRInfo, error) {
		return map[string]PRInfo{url: {State: "OPEN", Head: "abc"}}, nil
	}
	if err := PostReview(ReviewPost{Kind: ReviewApprove, Commit: "abc", URL: "https://github.com/acme/widgets/pull/9"}); err != nil || len(ran) != 1 {
		t.Fatalf("posted once: %v %v", err, ran)
	}
	RunGH = func(args ...string) ([]byte, error) {
		return nil, errors.New("HTTP 422: Can not approve your own pull request")
	}
	err := PostReview(ReviewPost{Kind: ReviewComment, URL: "https://github.com/acme/widgets/pull/9", Body: "secret words"})
	if err == nil || !strings.Contains(err.Error(), "Can not approve") || strings.Contains(err.Error(), "secret words") {
		t.Errorf("GitHub's refusal, without the body: %v", err)
	}
}

func TestThreadActions(t *testing.T) {
	for kind, op := range map[ReviewKind]string{ReviewReply: "addPullRequestReviewThreadReply", ReviewResolve: "resolveReviewThread", ReviewReopen: "unresolveReviewThread"} {
		p := ReviewPost{URL: "https://github.com/example/demo/pull/42", Kind: kind, Thread: "T1"}
		if kind == ReviewReply {
			p.Body = "@text"
		}
		a, err := p.Args()
		if err != nil || a[1] != "graphql" || !strings.Contains(strings.Join(a, " "), op+"(") || !strings.Contains(strings.Join(a, " "), "id=T1") {
			t.Fatalf("%v %v", a, err)
		}
		p.Thread = ""
		if _, err = p.Args(); err == nil {
			t.Fatal("missing thread accepted")
		}
	}
}

func TestReviewVerdictCommit(t *testing.T) {
	const u = "https://github.com/acme/widgets/pull/9"
	old, lookup, settings := RunGH, PRActLookup, state.SettingsPath
	t.Cleanup(func() { RunGH, PRActLookup, state.SettingsPath = old, lookup, settings })
	state.SettingsPath = t.TempDir() + "/settings.json"
	for _, kind := range []ReviewKind{ReviewApprove, ReviewChanges, ReviewLine} {
		p := ReviewPost{Kind: kind, URL: u, Body: "A note"}
		if kind == ReviewLine {
			p.Path, p.Line, p.Side = "widget.go", 1, "LEFT"
		}
		if args, err := p.Args(); err == nil {
			t.Errorf("accepted missing commit %v", args)
		}
		p.Commit = "first"
		calls := 0
		RunGH = func(args ...string) ([]byte, error) {
			calls++
			if !slices.Contains(args, "commit_id=first") {
				t.Errorf("missing reviewed commit: %v", args)
			}
			return nil, nil
		}
		for _, mode := range []string{"changed", "closed", "missing", "offline", "same"} {
			PRActLookup = func(url string) (map[string]PRInfo, error) {
				if url != u {
					t.Errorf("looked up %q", url)
				}
				head, status := "first", "OPEN"
				switch mode {
				case "changed":
					head = "second"
				case "closed":
					status = "CLOSED"
				case "missing":
					return nil, nil
				case "offline":
					return nil, errors.New("offline")
				}
				return map[string]PRInfo{u: {Head: head, State: status}}, nil
			}
			err := PostReview(p)
			if mode == "same" {
				if err != nil || calls != 1 {
					t.Errorf("valid %s review: %d writes %v", kind, calls, err)
				}
			} else if err == nil || calls != 0 {
				t.Errorf("published %s with %s commit", kind, mode)
			}
		}
	}
}
