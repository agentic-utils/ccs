package github

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

const (
	threadA = "slack:C0TEST01/1700000000.000100"
	threadB = "slack:C0TEST02/1700000001.000200"
)

func TestParseThread(t *testing.T) {
	for in, want := range map[string]string{
		threadA:              threadA,
		"  " + threadA + " ": threadA,
		"https://example.slack.com/archives/C0TEST01/p1700000000000100":                                          threadA,
		"https://example.slack.com/archives/C0TEST01/p1700000009000900?thread_ts=1700000000.000100&cid=C0TEST01": threadA,
		"slack:C0TEST01/1700000000":                                    "",
		"slack:c0test01/1700000000.000100":                             "",
		"slack:C0TEST01":                                               "",
		"https://evil.example/archives/C0TEST01/p1700000000000100":     "",
		"http://example.slack.com/archives/C0TEST01/p1700000000000100": "",
		"https://example.slack.com/archives/C0TEST01":                  "",
	} {
		got, ok := ParseThread(in)
		if got != want || ok != (want != "") {
			t.Errorf("ParseThread(%q) = %q %v, want %q", in, got, ok, want)
		}
	}
}

func TestClaimThreadHasOneOwnerAndReleases(t *testing.T) {
	live := claimEnv(t)
	now := time.Now()
	msg, err := Claim(threadA, false, now)
	if err != nil || msg != "alpha owns "+threadA {
		t.Fatalf("claim: %q %v", msg, err)
	}
	if len(LoadClaims().Claims) != 0 {
		t.Error("a thread claim went into the PR claims")
	}
	// a Slack link names the same thread
	if msg, _ := Claim("https://example.slack.com/archives/C0TEST01/p1700000000000100", false, now); msg != "alpha owns "+threadA {
		t.Errorf("claim again by link: %q", msg)
	}
	if c := LoadClaims().Threads[threadA]; len(c) != 1 {
		t.Fatalf("claiming again added a claim: %+v", c)
	}
	oldNamed := LiveNamed
	t.Cleanup(func() { LiveNamed = oldNamed })
	live[777] = PRClaim{Session: "s-beta", Name: "beta", PID: 777, ProcStart: "x"}
	LiveNamed = func(name string) []PRClaim {
		if name == "beta" {
			return []PRClaim{live[777]}
		}
		return nil
	}
	told := noticesTo(t)
	if _, err := ClaimAs(threadA, "beta", false, false, now); err == nil || !strings.Contains(err.Error(), "owned by the running session alpha") {
		t.Fatalf("a second owner is refused: %v", err)
	}
	if msg, err := ClaimAs(threadA, "beta", false, true, now); err != nil || !strings.Contains(msg, "taken from alpha") {
		t.Fatalf("take: %q %v", msg, err)
	}
	if n := told["alpha"]; len(n) != 1 || !strings.Contains(n[0], "beta took over "+threadA) {
		t.Errorf("alpha told: %v", told)
	}
	r, err := OwnersOfTarget(threadA)
	if err != nil || strings.Join(r.Owners, ",") != "beta" || r.Kind != "slack_thread" {
		t.Errorf("owners: %+v %v", r, err)
	}
	if msg, _ := Claim(threadA, true, now); !strings.Contains(msg, "hadn't claimed") {
		t.Errorf("alpha's claim went: %q", msg)
	}
	if msg, _ := ClaimAs(threadA, "beta", true, false, now); msg != "beta released "+threadA {
		t.Errorf("release: %q", msg)
	}
	if r, _ := OwnersOfTarget(threadA); len(r.Owners) != 0 {
		t.Errorf("after release: %+v", r)
	}
	if _, err := Claim("slack:nope", false, now); err == nil {
		t.Error("a bad thread should be refused")
	}
}

func TestClaimsListsLiveOwnersAndDropsStoppedThreads(t *testing.T) {
	live := claimEnv(t)
	now := time.Now()
	for _, x := range []string{threadA, threadB, claimA} {
		if _, err := Claim(x, false, now); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := Claims(false)
	if err != nil || len(rows) != 3 || rows[0].Target != threadA || rows[1].Target != threadB || rows[2].Target != claimA || rows[2].Kind != "pr" {
		t.Fatalf("rows: %+v %v", rows, err)
	}
	if rows, _ := Claims(true); len(rows) != 2 {
		t.Errorf("threads only: %+v", rows)
	}
	delete(live, os.Getppid()) // alpha stopped
	if rows, _ := Claims(false); len(rows) != 0 {
		t.Errorf("a stopped session's claims listed: %+v", rows)
	}
	c := LoadClaims()
	if len(c.Threads) != 0 {
		t.Errorf("stopped session's thread claims kept: %+v", c.Threads)
	}
	if len(c.Claims) != 1 {
		t.Error("ccs claims dropped a PR claim: that is ccs prs's job")
	}
	if r, _ := OwnersOfTarget(claimA); len(r.Owners) != 0 || r.Owners == nil {
		t.Errorf("a PR whose owner stopped: %+v", r)
	}
	if _, err := OwnersOfTarget("o/r#1"); err == nil {
		t.Error("a short PR form should be refused")
	}
}

func TestPruneKeepsAClaimMadeAfterTheLook(t *testing.T) {
	claimEnv(t)
	if _, err := Claim(threadA, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := pruneThreads(map[int]PRClaim{}, nil); err != nil {
		t.Fatal(err)
	}
	if len(LoadClaims().Threads[threadA]) != 1 {
		t.Error("a claim whose pid wasn't asked about was dropped")
	}
}

func TestRunClaimsCLI(t *testing.T) {
	claimEnv(t)
	if _, err := Claim(threadA, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	var out, errs strings.Builder
	if RunClaims([]string{threadA, "--json"}, &out, &errs) != 0 {
		t.Fatal(errs.String())
	}
	var r ClaimRow
	if err := json.Unmarshal([]byte(out.String()), &r); err != nil || r.Owners[0] != "alpha" {
		t.Errorf("one: %v %s", err, out.String())
	}
	out.Reset()
	if RunClaims(nil, &out, &errs) != 0 || out.String() != threadA+"  [alpha]\n" {
		t.Errorf("text: %q", out.String())
	}
	out.Reset()
	if RunClaims([]string{threadB}, &out, &errs) != 0 || !strings.Contains(out.String(), "UNOWNED") {
		t.Errorf("unowned: %q", out.String())
	}
	if RunClaims([]string{threadA, threadB}, &out, &errs) != 2 {
		t.Error("two targets should be refused")
	}
}

func TestMoveClaimsMovesThreads(t *testing.T) {
	live := claimEnv(t)
	now := time.Now()
	if _, err := Claim(threadA, false, now); err != nil {
		t.Fatal(err)
	}
	oldNamed := LiveNamed
	t.Cleanup(func() { LiveNamed = oldNamed })
	live[888] = PRClaim{Session: "s-parent", Name: "parent", PID: 888, ProcStart: "x"}
	LiveNamed = func(name string) []PRClaim {
		if name == "parent" {
			return []PRClaim{live[888]}
		}
		return nil
	}
	delete(live, os.Getppid()) // a handover moves claims once the session has stopped
	moved, err := MoveClaims("s-alpha", "parent")
	if err != nil || len(moved) != 1 || moved[0] != threadA {
		t.Fatalf("moved: %v %v", moved, err)
	}
	if c := LoadClaims().Threads[threadA]; len(c) != 1 || c[0].Session != "s-parent" {
		t.Errorf("claims after the move: %+v", c)
	}
}
