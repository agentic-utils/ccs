package github

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// prActEnv stubs gh, the lookup and the notice sender for ActOnPR: ran is
// each gh command, told each notice.
func prActEnv(t *testing.T, ghErr error) (live map[int]PRClaim, ran *[][]string, told *[]string) {
	t.Helper()
	live = claimEnv(t)
	oldGH, oldLookup, oldSend := PRActGH, PRActLookup, SendPRNotice
	ran, told = &[][]string{}, &[]string{}
	PRActGH = func(args ...string) ([]byte, error) {
		*ran = append(*ran, args)
		return nil, ghErr
	}
	PRActLookup = func(url string) (map[string]PRInfo, error) {
		return map[string]PRInfo{url: {State: "MERGED", Head: "abc123", Title: "made-up change"}}, nil
	}
	SendPRNotice = func(c PRClaim, text string) error {
		*told = append(*told, c.Name+": "+text)
		return nil
	}
	t.Cleanup(func() { PRActGH, PRActLookup, SendPRNotice = oldGH, oldLookup, oldSend })
	return live, ran, told
}

func TestPRActionArgsNeverSquash(t *testing.T) {
	u := "https://github.com/o/r/pull/3"
	want := map[PRAction]string{
		ActMerge:     "pr merge " + u + " --merge",
		ActAutoMerge: "pr merge " + u + " --auto --merge",
		ActAdmin:     "pr merge " + u + " --admin --merge",
		ActDraft:     "pr ready " + u + " --undo",
		ActReady:     "pr ready " + u,
		ActClose:     "pr close " + u,
		ActReopen:    "pr reopen " + u,
	}
	for a, w := range want {
		got := strings.Join(a.Args(u), " ")
		if got != w {
			t.Errorf("%s: %q, want %q", a, got, w)
		}
		if strings.Contains(got, "squash") || strings.Contains(got, "rebase") {
			t.Errorf("%s must never squash or rebase: %q", a, got)
		}
	}
}

func TestActOnPRRunsGHThenTellsLiveOwners(t *testing.T) {
	live, ran, told := prActEnv(t, nil)
	alpha := 0
	for pid := range live {
		alpha = pid
	}
	claimAs(t, live, alpha, claimA)
	gone := PRClaim{Session: "s-gone", Name: "gone", PID: 999999, ProcStart: "x"}
	if err := WithClaims(func(f *ClaimsFile) bool { f.Claims[claimA] = append(f.Claims[claimA], gone); return true }); err != nil {
		t.Fatal(err)
	}

	r := ActOnPR(ActMerge, claimA, "", "abc123")
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	if len(*ran) != 1 || !slices.Equal((*ran)[0], append(ActMerge.Args(claimA), "--match-head-commit", "abc123")) {
		t.Errorf("one gh merge with a merge commit: %v", *ran)
	}
	if !r.InfoOK || r.Info.State != "MERGED" {
		t.Errorf("the PR is asked about again straight after: %+v", r.Info)
	}
	if len(*told) != 1 || !strings.HasPrefix((*told)[0], "alpha: The user merged "+claimA+" from ccs.") {
		t.Errorf("the live owner is told once, the gone one not at all: %q", *told)
	}
	if !slices.Equal(r.Told, []string{"alpha"}) || len(r.TellErr) != 0 {
		t.Errorf("told %v, failed %v", r.Told, r.TellErr)
	}
}

func TestActOnPRFailureTellsNobody(t *testing.T) {
	live, _, told := prActEnv(t, errors.New("exit status 1: Pull request is not mergeable"))
	PRActLookup = func(u string) (map[string]PRInfo, error) {
		return map[string]PRInfo{u: {State: "OPEN", Head: "abc123"}}, nil
	}
	for pid := range live {
		claimAs(t, live, pid, claimA)
	}
	r := ActOnPR(ActAdmin, claimA, "", "abc123")
	if r.Err == nil || !strings.Contains(r.Err.Error(), "not mergeable") {
		t.Errorf("gh's failure comes back: %v", r.Err)
	}
	if len(*told) != 0 || r.InfoOK {
		t.Errorf("nobody told after a failure: %q", *told)
	}
}

func TestActOnPRNoticeFailureIsNamed(t *testing.T) {
	live, _, _ := prActEnv(t, nil)
	for pid := range live {
		claimAs(t, live, pid, claimA)
	}
	SendPRNotice = func(PRClaim, string) error { return errors.New("it has no message socket") }
	r := ActOnPR(ActClose, claimA, "", "abc123")
	if r.Err != nil || len(r.Told) != 0 || len(r.TellErr) != 1 || !strings.Contains(r.TellErr[0], "alpha: it has no message socket") {
		t.Errorf("a notice that can't be sent is named, the action still done: %+v", r)
	}
}

func TestActOnPRRefusesWhatIsntAPR(t *testing.T) {
	_, ran, _ := prActEnv(t, nil)
	if r := ActOnPR(ActMerge, "https://example.com/x", "", "abc123"); r.Err == nil || len(*ran) != 0 {
		t.Errorf("only a PR address reaches gh: %v %v", r.Err, *ran)
	}
}

func TestPRActionNoticeIsAutomatic(t *testing.T) {
	if prActSender == ccsSenderName || !strings.Contains(PRActionNote, "Not typed by the user") {
		t.Errorf("the notice says it's automatic, never the user's own message: %q %q", prActSender, PRActionNote)
	}
}

// ccsSenderName is the from-name a message the user typed in ccs carries.
const ccsSenderName = "the user, via ccs"

// repoMergesEnv empties the per-process cache of repos' merge settings and
// stubs gh with bodies, a repo's settings by path; calls counts each ask.
func repoMergesEnv(t *testing.T, bodies map[string]string) (calls *int) {
	t.Helper()
	oldRun, oldSettings := RunGH, state.SettingsPath
	repoMergesMu.Lock()
	oldCache := repoMerges
	repoMerges = map[string]RepoMerges{}
	repoMergesMu.Unlock()
	calls = new(int)
	state.SettingsPath = t.TempDir() + "/settings.json"
	RunGH = func(args ...string) ([]byte, error) {
		*calls++
		if len(args) > 1 {
			if b, ok := bodies[args[1]]; ok {
				return []byte(b), nil
			}
		}
		return nil, errors.New("exit status 1: gh: Not Found (HTTP 404)")
	}
	t.Cleanup(func() {
		RunGH, state.SettingsPath = oldRun, oldSettings
		repoMergesMu.Lock()
		repoMerges = oldCache
		repoMergesMu.Unlock()
	})
	return calls
}

func TestRepoMergesReadOncePerRepo(t *testing.T) {
	calls := repoMergesEnv(t, map[string]string{
		"repos/acme/widgets": `{"allow_merge_commit":false,"allow_squash_merge":true,"allow_rebase_merge":true}`,
		"repos/acme/gadgets": `{"allow_merge_commit":true,"allow_squash_merge":false,"allow_rebase_merge":false}`,
	})
	pr := "https://github.com/acme/widgets/pull/4"
	if _, ok := CachedRepoMerges(pr); ok {
		t.Fatal("nothing cached before the first ask")
	}
	r, err := LookupRepoMerges(pr)
	if err != nil || r.Merge || !slices.Equal(r.Others(), []MergeMethod{MethodSquash, MethodRebase}) {
		t.Fatalf("a repo with merge commits off: %+v %v", r, err)
	}
	asked := *calls
	if r2, err := LookupRepoMerges("https://github.com/acme/widgets/pull/9"); err != nil || r2 != r || *calls != asked {
		t.Errorf("a second PR in the same repo is answered from the cache: %+v %v, %d calls", r2, err, *calls)
	}
	if c, ok := CachedRepoMerges(pr); !ok || c != r {
		t.Errorf("the cache holds it: %+v %v", c, ok)
	}
	if g, err := LookupRepoMerges("https://github.com/acme/gadgets/pull/1"); err != nil || !g.Merge || len(g.Others()) != 0 || *calls == asked {
		t.Errorf("another repo is asked on its own: %+v %v", g, err)
	}
}

func TestRepoMergesFailureIsNotCached(t *testing.T) {
	calls := repoMergesEnv(t, map[string]string{"repos/acme/hidden": `{"name":"hidden"}`})
	for _, pr := range []string{"https://github.com/acme/missing/pull/1", "https://github.com/acme/hidden/pull/1"} {
		if _, err := LookupRepoMerges(pr); err == nil {
			t.Errorf("%s: a failed read, or settings GitHub left out, is an error", pr)
		}
		if _, ok := CachedRepoMerges(pr); ok {
			t.Errorf("%s: a failure isn't kept", pr)
		}
	}
	before := *calls
	LookupRepoMerges("https://github.com/acme/missing/pull/1")
	if *calls == before {
		t.Error("the next try asks again")
	}
}

func TestMergeArgsTakeTheMethod(t *testing.T) {
	u := "https://github.com/acme/widgets/pull/4"
	want := map[PRAction]string{
		ActMerge:     "pr merge " + u + " --squash",
		ActAutoMerge: "pr merge " + u + " --auto --squash",
		ActAdmin:     "pr merge " + u + " --admin --squash",
		ActClose:     "pr close " + u,
	}
	for a, w := range want {
		if got := strings.Join(a.ArgsWith(u, MethodSquash), " "); got != w {
			t.Errorf("%s: %q, want %q", a, got, w)
		}
	}
	if got := strings.Join(ActAdmin.ArgsWith(u, MethodRebase), " "); got != "pr merge "+u+" --admin --rebase" {
		t.Errorf("rebase: %q", got)
	}
	if got := strings.Join(ActMerge.ArgsWith(u, ""), " "); got != "pr merge "+u+" --merge" {
		t.Errorf("no method is a merge commit: %q", got)
	}
}

func TestActOnPRPassesTheMethodAndSaysSo(t *testing.T) {
	live, ran, told := prActEnv(t, nil)
	for pid := range live {
		claimAs(t, live, pid, claimA)
	}
	if r := ActOnPR(ActAdmin, claimA, MethodRebase, "abc123"); r.Err != nil {
		t.Fatal(r.Err)
	}
	if len(*ran) != 1 || !slices.Contains((*ran)[0], "--rebase") || slices.Contains((*ran)[0], "--merge") {
		t.Errorf("gh gets the method picked: %v", *ran)
	}
	if len(*told) != 1 || !strings.Contains((*told)[0], "(rebase, since the repo allows no merge commits)") {
		t.Errorf("the owner is told how it merged: %q", *told)
	}
}

func TestMergeCommitsRefused(t *testing.T) {
	if !MergeCommitsRefused(errors.New("exit status 1: GraphQL: Merge commits are not allowed on this repository. (mergePullRequest)")) {
		t.Error("GitHub's refusal is recognised")
	}
	if MergeCommitsRefused(errors.New("exit status 1: Pull request is not mergeable")) || MergeCommitsRefused(nil) {
		t.Error("anything else isn't")
	}
}

// On a repo with a merge queue gh pr merge says yes and only queues the PR:
// ccs says so, and never tells the owner to clean up before it has merged.
func TestActOnPRIsOnlyMergedWhenGitHubSaysSo(t *testing.T) {
	live, _, told := prActEnv(t, nil)
	for pid := range live {
		claimAs(t, live, pid, claimA)
	}
	oldEvery, oldFor := mergeCheckEvery, mergeCheckFor
	mergeCheckEvery, mergeCheckFor = time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { mergeCheckEvery, mergeCheckFor = oldEvery, oldFor })
	open := PRInfo{State: "OPEN", Head: "abc123", MergeState: "CLEAN"}
	inQueue, joining := open, open
	inQueue.Queued, inQueue.HasQueue = true, true
	joining.HasQueue = true
	for _, c := range []struct {
		name string
		act  PRAction
		info PRInfo
		err  error
		want Landing
		says string
	}{
		{"queued", ActMerge, inQueue, nil, LandingQueued, "hasn't merged yet"},
		{"joining the queue", ActMerge, joining, nil, LandingQueued, "hasn't merged yet"},
		{"auto-merge that queued it", ActAutoMerge, inQueue, nil, LandingQueued, "hasn't merged yet"},
		{"auto-merge waiting on checks", ActAutoMerge, joining, nil, Landed, "turned on auto-merge"},
		{"still open, no queue", ActMerge, open, nil, LandingUnseen, "Check that it has"},
		{"admin, still open", ActAdmin, joining, nil, LandingUnseen, "Check that it has"},
		{"GitHub couldn't be asked", ActMerge, PRInfo{}, errors.New("timed out"), LandingUnseen, "Check that it has"},
		{"merged", ActMerge, PRInfo{State: "MERGED", Head: "abc123"}, nil, Landed, "Clean up"},
	} {
		*told = nil
		PRActLookup = func(u string) (map[string]PRInfo, error) {
			if c.err != nil {
				return nil, c.err
			}
			return map[string]PRInfo{u: c.info}, nil
		}
		r := ActOnPR(c.act, claimA, "", "abc123")
		if r.Err != nil || r.Landing != c.want {
			t.Errorf("%s: %+v, want landing %d", c.name, r, c.want)
		}
		if len(*told) != 1 || !strings.Contains((*told)[0], c.says) {
			t.Errorf("%s: the owner is told %q, want %q", c.name, *told, c.says)
		}
	}
	if g, why := inQueue.Status(); g != PRWaiting || why != QueuedToMerge {
		t.Errorf("a queued PR isn't ready any more: %d %q", g, why)
	}
}

// gh can fail after GitHub did what it was asked: the PR's own state decides.
func TestActOnPRBelievesGitHubNotGh(t *testing.T) {
	oldErr, oldEvery := mergeErrFor, mergeCheckEvery
	mergeErrFor, mergeCheckEvery = 20*time.Millisecond, time.Millisecond
	t.Cleanup(func() { mergeErrFor, mergeCheckEvery = oldErr, oldEvery })
	for _, c := range []struct {
		act  PRAction
		err  string
		now  PRInfo
		fine bool
	}{
		{ActMerge, "timed out", PRInfo{State: "MERGED", Head: "abc123"}, true},
		{ActMerge, "timed out", PRInfo{State: "OPEN", Head: "abc123"}, false},
		{ActClose, "HTTP 502", PRInfo{State: "CLOSED"}, true},
		{ActReopen, "exit status 1: the branch is gone", PRInfo{State: "CLOSED"}, false},
		{ActReady, "unexpected EOF", PRInfo{State: "OPEN", Head: "abc123"}, true},
	} {
		prActEnv(t, errors.New(c.err))
		PRActLookup = func(u string) (map[string]PRInfo, error) { return map[string]PRInfo{u: c.now}, nil }
		if r := ActOnPR(c.act, claimA, "", "abc123"); (r.Err == nil) != c.fine {
			t.Errorf("%s, gh saying %q, now %s: %+v", c.act, c.err, c.now.State, r)
		}
	}
}

func TestActOnPRPinsHead(t *testing.T) {
	live, ran, told := prActEnv(t, nil)
	for pid := range live {
		claimAs(t, live, pid, claimA)
	}
	if r := ActOnPR(ActMerge, claimA, "", ""); r.Err == nil || len(*ran) != 0 {
		t.Fatal("no known head must not reach gh")
	}
	for _, act := range []PRAction{ActMerge, ActAutoMerge} {
		for _, method := range []MergeMethod{MethodMerge, MethodRebase, MethodSquash} {
			*ran = nil
			r := ActOnPR(act, claimA, method, "abc123")
			want := append(act.ArgsWith(claimA, method), "--match-head-commit", "abc123")
			if r.Err != nil || len(*ran) != 1 || !slices.Equal((*ran)[0], want) {
				t.Fatalf("wanted %v, got %v %v", want, *ran, r.Err)
			}
		}
	}
	*told = nil
	PRActLookup = func(u string) (map[string]PRInfo, error) {
		return map[string]PRInfo{u: {State: "MERGED", Head: "def456"}}, nil
	}
	if r := ActOnPR(ActMerge, claimA, "", "abc123"); r.Landing != LandingUnseen || len(*told) != 0 {
		t.Fatalf("credited a replacement commit: %+v", r)
	}
	PRActGH = func(...string) ([]byte, error) { return nil, errors.New("head does not match") }
	if r := ActOnPR(ActMerge, claimA, "", "abc123"); r.Err == nil || len(*told) != 0 {
		t.Fatalf("a replacement merge masked rejection: %+v", r)
	}
	PRActLookup = func(u string) (map[string]PRInfo, error) {
		return map[string]PRInfo{u: {State: "OPEN", Queued: true, Head: "def456"}}, nil
	}
	if r := ActOnPR(ActAutoMerge, claimA, "", "abc123"); r.Err == nil || len(*told) != 0 {
		t.Fatalf("a replacement queue masked rejection: %+v", r)
	}
}
