package github

import (
	"errors"
	"slices"
	"strings"
	"testing"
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
		return map[string]PRInfo{url: {State: "MERGED", Title: "made-up change"}}, nil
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

	r := ActOnPR(ActMerge, claimA)
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	if len(*ran) != 1 || !slices.Equal((*ran)[0], ActMerge.Args(claimA)) {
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
	for pid := range live {
		claimAs(t, live, pid, claimA)
	}
	r := ActOnPR(ActAdmin, claimA)
	if r.Err == nil || !strings.Contains(r.Err.Error(), "not mergeable") {
		t.Errorf("gh's failure comes back: %v", r.Err)
	}
	if len(*told) != 0 || r.InfoOK {
		t.Errorf("nothing told or looked up after a failure: %q", *told)
	}
}

func TestActOnPRNoticeFailureIsNamed(t *testing.T) {
	live, _, _ := prActEnv(t, nil)
	for pid := range live {
		claimAs(t, live, pid, claimA)
	}
	SendPRNotice = func(PRClaim, string) error { return errors.New("it has no message socket") }
	r := ActOnPR(ActClose, claimA)
	if r.Err != nil || len(r.Told) != 0 || len(r.TellErr) != 1 || !strings.Contains(r.TellErr[0], "alpha: it has no message socket") {
		t.Errorf("a notice that can't be sent is named, the action still done: %+v", r)
	}
}

func TestActOnPRRefusesWhatIsntAPR(t *testing.T) {
	_, ran, _ := prActEnv(t, nil)
	if r := ActOnPR(ActMerge, "https://example.com/x"); r.Err == nil || len(*ran) != 0 {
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
