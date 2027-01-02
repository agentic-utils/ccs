package github

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// nudgeEnv is claimEnv plus a stubbed sendNudge recording what each session got.
func nudgeEnv(t *testing.T) (live map[int]PRClaim, sent *[]string) {
	t.Helper()
	live = claimEnv(t)
	old := SendNudge
	sent = &[]string{}
	SendNudge = func(c PRClaim, text string) error {
		*sent = append(*sent, c.Name+": "+text)
		return nil
	}
	t.Cleanup(func() { SendNudge = old })
	return live, sent
}

func intp(n int) *int { return &n }

// claimAs records a claim on pr by the live session at pid.
func claimAs(t *testing.T, live map[int]PRClaim, pid int, pr string) {
	t.Helper()
	c := live[pid]
	if err := WithClaims(func(f *ClaimsFile) bool { f.Claims[pr] = append(f.Claims[pr], c); return true }); err != nil {
		t.Fatal(err)
	}
}

func newEvents(t *testing.T, from int) []NudgeEvent {
	t.Helper()
	data, _ := os.ReadFile(PREventsPath())
	var out []NudgeEvent
	for _, l := range strings.Split(string(data[from:]), "\n") {
		var e NudgeEvent
		if json.Unmarshal([]byte(l), &e) == nil && strings.HasPrefix(e.Event, "nudge") {
			out = append(out, e)
		}
	}
	return out
}

func eventsLen() int {
	data, _ := os.ReadFile(PREventsPath())
	return len(data)
}

func TestNudgesOncePerHeadAndReason(t *testing.T) {
	live, sent := nudgeEnv(t)
	alpha := os.Getppid()
	claimAs(t, live, alpha, claimA)
	pr := &WatchedPR{URL: claimA, Repo: "o/r", Number: 1, Title: "fix it", State: "open", Head: "h1", Checks: "failing", Failing: []string{"setup", "lint"},
		Threads: intp(2), Unanswered: map[string]int64{"T1": 11, "T2": 21}}
	writeWatchState(t, time.Now(), pr)
	from := eventsLen()
	if err := NudgeTick(time.Now()); err != nil {
		t.Fatal(err)
	}
	want := "alpha: " + claimA + " (fix it) has 2 review threads waiting on a reply; checks failing: setup, lint.\nThis session claimed it with ccs claim. If it's yours, deal with it; if not, run: ccs claim " + claimA + " --release"
	if len(*sent) != 1 || (*sent)[0] != want {
		t.Fatalf("one nudge with every reason:\n got %q\nwant %q", *sent, want)
	}
	if ev := newEvents(t, from); len(ev) != 1 || ev[0].Event != "nudged" || ev[0].Session != "alpha" || strings.Join(ev[0].Reasons, ",") != "threads,checks" {
		t.Errorf("a nudged event: %+v", ev)
	}

	// The same again: nothing. A restart reads what was sent from disk.
	NudgeTick(time.Now())
	if len(*sent) != 1 {
		t.Errorf("the same state is never told twice: %q", *sent)
	}

	// Answered (one thread's last comment is now the operator's, so it left
	// the set) but unresolved: nothing. A new reviewer comment on the other,
	// and conflicts: those only.
	pr.Unanswered = map[string]int64{"T2": 21}
	writeWatchState(t, time.Now(), pr)
	NudgeTick(time.Now())
	if len(*sent) != 1 {
		t.Errorf("answered threads, still unresolved, never nudge: %q", *sent)
	}
	pr.Unanswered, pr.Conflicts = map[string]int64{"T2": 22}, true
	writeWatchState(t, time.Now(), pr)
	NudgeTick(time.Now())
	if len(*sent) != 2 || !strings.Contains((*sent)[1], "has 1 review thread waiting on a reply; merge conflicts with its base.") || strings.Contains((*sent)[1], "checks failing") {
		t.Errorf("a new reviewer comment and conflicts, only those: %q", *sent)
	}

	// A new head that still fails is told again; the same unanswered
	// threads are not (a push answers nothing, but it was told already).
	pr.Head, pr.Conflicts = "h2", false
	writeWatchState(t, time.Now(), pr)
	NudgeTick(time.Now())
	if len(*sent) != 3 || !strings.Contains((*sent)[2], "has checks failing: setup, lint.") || strings.Contains((*sent)[2], "thread") {
		t.Errorf("a new head failing again, threads not repeated: %q", *sent)
	}

	// Merged: its record goes.
	pr.State = "merged"
	writeWatchState(t, time.Now(), pr)
	NudgeTick(time.Now())
	if b, _ := os.ReadFile(NudgesPath()); strings.Contains(string(b), claimA) {
		t.Errorf("a merged PR's record is dropped: %s", b)
	}
}

func TestNudgesOnlyLiveOwners(t *testing.T) {
	live, sent := nudgeEnv(t)
	alpha := os.Getppid()
	live[4242] = PRClaim{Session: "s-beta", Name: "beta", PID: 4242, ProcStart: "Tue Nov  3 08:00:00 2026"}
	claimAs(t, live, alpha, claimA)
	claimAs(t, live, 4242, claimA)
	claimAs(t, live, 4242, claimB)
	gone := live[4242]
	gone.Session, gone.Name = "s-gamma", "gamma"
	if err := WithClaims(func(f *ClaimsFile) bool { f.Claims[claimB] = append(f.Claims[claimB], gone); return true }); err != nil {
		t.Fatal(err)
	}
	writeWatchState(t, time.Now(),
		&WatchedPR{URL: claimA, Title: "a", State: "open", Head: "h", Conflicts: true},
		&WatchedPR{URL: claimB, Title: "b", State: "open", Head: "h", Conflicts: true},
		&WatchedPR{URL: claimC, Title: "unclaimed", State: "open", Head: "h", Conflicts: true},
	)
	NudgeTick(time.Now())
	got := strings.Join(*sent, "\n")
	if strings.Count(got, "alpha: ") != 1 || strings.Count(got, "beta: ") != 2 || strings.Contains(got, "gamma") || strings.Contains(got, "unclaimed") {
		t.Errorf("each live owner of each claimed PR, nobody else:\n%s", got)
	}

	// The owner's process restarted: not live, not told (its claim no longer matches).
	*sent = nil
	delete(live, 4242)
	writeWatchState(t, time.Now(), &WatchedPR{URL: claimB, Title: "b", State: "open", Head: "h2", Conflicts: true})
	NudgeTick(time.Now())
	if len(*sent) != 0 {
		t.Errorf("a session no longer running isn't nudged: %q", *sent)
	}
}

func TestNudgeFailureIsRetried(t *testing.T) {
	live, _ := nudgeEnv(t)
	claimAs(t, live, os.Getppid(), claimA)
	writeWatchState(t, time.Now(), &WatchedPR{URL: claimA, Title: "a", State: "open", Head: "h", Conflicts: true})
	tries := 0
	SendNudge = func(PRClaim, string) error {
		tries++
		if tries == 1 {
			return errors.New("not connected")
		}
		return nil
	}
	from := eventsLen()
	NudgeTick(time.Now())
	NudgeTick(time.Now())
	ev := newEvents(t, from)
	if tries != 2 || len(ev) != 2 || ev[0].Event != "nudge_failed" || ev[0].Error != "not connected" || ev[1].Event != "nudged" {
		t.Errorf("a failed nudge is reported and tried next pass: tries=%d %+v", tries, ev)
	}
}

func TestUnconfirmedCodexNudge(t *testing.T) {
	for _, outcome := range []string{"arrived", "stale", "changed", "thread", "head", "timeout", "refused"} {
		t.Run(outcome, func(t *testing.T) {
			live, sent := nudgeEnv(t)
			const id = "12345678-1234-4234-8234-123456789abc"
			home := t.TempDir()
			oldLive, oldHome := sessions.CodexLive, transcript.CodexHome
			t.Cleanup(func() { sessions.CodexLive, transcript.CodexHome = oldLive, oldHome })
			sessions.CodexLive = func(s string) bool { return s == id }
			transcript.CodexHome = func() string { return home }
			live[1] = PRClaim{Session: id, Thread: id, Kind: transcript.KindCodex, Name: "alpha"}
			claimAs(t, live, 1, claimA)
			pr := &WatchedPR{URL: claimA, Repo: "o/r", Number: 1, Title: "fix it", State: "open", Head: "h1", Checks: "failing", Failing: []string{"lint"}, Unanswered: map[string]int64{"A": 10}}
			now := time.Now().UTC()
			writeWatchState(t, now, pr)
			from := eventsLen()
			SendNudge = func(c PRClaim, text string) error {
				*sent = append(*sent, sessions.CodexNudgeNote+text)
				if outcome == "refused" {
					return errors.New("refused")
				}
				if outcome == "timeout" {
					return fmt.Errorf("queue: %w", proc.ErrTimedOut)
				}
				return sessions.ErrQueueUnconfirmed
			}
			check := func(at time.Duration, want int) {
				t.Helper()
				if err := NudgeTick(now.Add(at)); err != nil {
					t.Fatal(err)
				}
				if len(*sent) != want {
					t.Fatalf("after %v got %d sends, want %d", at, len(*sent), want)
				}
			}
			check(0, 1)
			if outcome == "refused" {
				check(time.Second, 2)
				return
			}
			check(time.Second, 1)
			if ev := newEvents(t, from); len(ev) != 1 || ev[0].Event != "nudge_unconfirmed" {
				t.Fatalf("unconfirmed: %+v", ev)
			}
			switch outcome {
			case "changed", "thread", "head":
				if outcome == "changed" {
					pr.Conflicts = true
				} else if outcome == "thread" {
					pr.Unanswered["A"]++
				} else {
					pr.Head = "h2"
				}
				writeWatchState(t, now, pr)
				check(2*time.Second, 2)
				check(10*time.Second, 2)
				return
			case "arrived", "stale":
				path := filepath.Join(home, "sessions", "2026", "01", "01", "rollout-2026-01-01-"+id+".jsonl")
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				at := now.Add(20 * time.Second)
				if outcome == "stale" {
					at = now.Add(-time.Minute)
				}
				record := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":%q}}
{"timestamp":%q,"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Start work"}]}}
{"timestamp":%q,"type":"event_msg","payload":{"type":"user_message","message":%q}}
`, id, home, now.Add(-time.Hour).Format(time.RFC3339Nano), at.Format(time.RFC3339Nano), (*sent)[0])
				if err := os.WriteFile(path, []byte(record), 0600); err != nil {
					t.Fatal(err)
				}
				if outcome == "arrived" {
					check(time.Minute, 1)
					check(time.Hour, 1)
					if ev := newEvents(t, from); len(ev) != 2 || ev[1].Event != "nudged" {
						t.Fatalf("receipt: %+v", ev)
					}
					return
				}
			}
			check(59*time.Second, 1)
			check(time.Minute, 2)
			check(2*time.Minute, 2)
			check(3*time.Minute, 3)
		})
	}
}

func TestUsagePauseDefersPRNudge(t *testing.T) {
	live, sent := nudgeEnv(t)
	pid := os.Getppid()
	claimAs(t, live, pid, claimA)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	writeWatchState(t, now, &WatchedPR{URL: claimA, State: "open", Head: "abc", Checks: "failing", Failing: []string{"build"}})
	old := transcript.GetProjectsDir
	dir := t.TempDir()
	transcript.GetProjectsDir = func() string { return dir }
	t.Cleanup(func() { transcript.GetProjectsDir = old })
	if err := os.Mkdir(filepath.Join(dir, "project"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "project", live[pid].Session+".jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"assistant","timestamp":"2027-01-01T11:59:00Z","isApiErrorMessage":true,"error":"rate_limit","message":{"content":"You hit your limit · resets 12:20pm (UTC)"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := NudgeTick(now); err != nil || len(*sent) != 0 {
		t.Fatal(err, *sent)
	}
	if err := NudgeTick(now.Add(26 * time.Minute)); err != nil || len(*sent) != 1 {
		t.Fatal(err, *sent)
	}
}
