package github

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func stubStack(t *testing.T, lower *string, submit func([]string) ([]byte, error)) {
	old := stackGH
	t.Cleanup(func() { stackGH = old })
	stackGH = func(args ...string) ([]byte, error) {
		switch args[1] {
		case "repos/o/r/pulls/2":
			return []byte(`{"number":2,"stack":{"number":3,"size":2}}`), nil
		case "repos/o/r/stacks?pull_request=2":
			return []byte(fmt.Sprintf(`[{"number":3,"pull_requests":[%s,{"number":2,"state":"open","head":{"sha":"bbb"}}]}]`, *lower)), nil
		default:
			return submit(args)
		}
	}
}

func TestStackConfirmation(t *testing.T) {
	live, ran, told := prActEnv(t, nil)
	for pid := range live {
		claimAs(t, live, pid, mergeA)
		claimAs(t, live, pid, mergeB)
		break
	}
	PRActLookup = func(u string) (map[string]PRInfo, error) {
		head := "aaa"
		if u == mergeB {
			head = "bbb"
		}
		return map[string]PRInfo{u: {State: "MERGED", Head: head}}, nil
	}
	lower := `{"number":1,"state":"open","head":{"sha":"aaa"}}`
	puts := 0
	stubStack(t, &lower, func(args []string) ([]byte, error) {
		puts++
		s := strings.Join(args, " ")
		if !strings.Contains(s, "sha=bbb") || !strings.Contains(s, "merge_method=squash") || !strings.Contains(s, "bypass_rules=true") {
			t.Fatal(s)
		}
		return []byte(`{"status":"merged"}`), nil
	})
	ask := ActOnPR(ActAdmin, mergeB, MethodSquash, "bbb")
	if len(ask.Below) != 1 || ask.Below[0].URL != mergeA || puts != 0 {
		t.Fatal(ask)
	}
	run := func() PRActResult { return ActWithStack(ActAdmin, mergeB, MethodSquash, "bbb", ask.Below) }
	original := lower
	for _, changed := range []string{strings.Replace(original, "aaa", "new", 1), `{"number":1,"state":"closed"}`, `{}`} {
		lower = changed
		if run().Err == nil || puts != 0 {
			t.Fatal("merged changed stack")
		}
	}
	lower = original
	if r := run(); r.Err != nil || puts != 1 || len(*ran) != 0 || len(*told) != 2 {
		t.Fatal(r, puts, *ran, *told)
	}
}

func TestStackAsync(t *testing.T) {
	for _, status := range []string{"merged", "failed", "enqueued", "conflict"} {
		t.Run(status, func(t *testing.T) {
			_, ran, _ := prActEnv(t, nil)
			old := mergeCheckEvery
			mergeCheckEvery = time.Millisecond
			t.Cleanup(func() { mergeCheckEvery = old })
			PRActLookup = func(u string) (map[string]PRInfo, error) {
				p := ready("bbb")
				if status == "enqueued" {
					p.Queued = true
				} else if status != "failed" {
					p.State = "MERGED"
				}
				return map[string]PRInfo{u: p}, nil
			}
			lower := `{"number":1,"state":"closed","merged_at":"yesterday"}`
			calls := 0
			stubStack(t, &lower, func(args []string) ([]byte, error) {
				calls++
				if strings.Contains(strings.Join(args, " "), "bypass_rules") {
					t.Fatal(args)
				}
				if calls == 1 {
					pending := `{"status":"pending","details":{"uuid":"job"}}`
					if status == "conflict" {
						return []byte("HTTP/2.0 409 Conflict\r\n\r\n" + pending), errors.New("409")
					}
					return []byte("HTTP/2.0 202 Accepted\r\n\r\n" + pending), nil
				}
				if args[1] != "repos/o/r/pulls/2/merge-async/job" {
					t.Fatal(args)
				}
				if status == "conflict" {
					return []byte(`{"status":"merged"}`), nil
				}
				return []byte(fmt.Sprintf(`{"status":%q,"details":{"message":"blocked"}}`, status)), nil
			})
			r := ActOnPR(ActMerge, mergeB, "", "bbb")
			if calls != 2 || len(*ran) != 0 || (r.Err != nil) != (status == "failed") || (r.Landing == LandingQueued) != (status == "enqueued") {
				t.Fatal(r, calls)
			}
		})
	}
}

func TestStackBatchOutsidePlan(t *testing.T) {
	newFakeHub(t)
	lower := `{"number":1,"state":"open","head":{"sha":"aaa"}}`
	stubStack(t, &lower, func(args []string) ([]byte, error) { t.Fatal(args); return nil, nil })
	plan := PlanMerges([]string{mergeB})
	if len(plan.PRs) != 0 || len(plan.Left) != 1 || !strings.Contains(plan.Left[0].Why, "r#1") {
		t.Fatal(plan)
	}
}

func TestStackAutoRefused(t *testing.T) {
	_, ran, _ := prActEnv(t, errors.New("GraphQL: part of a stack"))
	PRActLookup = func(u string) (map[string]PRInfo, error) { return map[string]PRInfo{u: ready("bbb")}, nil }
	r := ActOnPR(ActAutoMerge, mergeB, "", "bbb")
	if r.Err == nil || strings.Contains(r.Err.Error(), "GraphQL") || len(*ran) != 1 {
		t.Fatal(r, *ran)
	}
}

func TestStackBatchRechecksBeforeSending(t *testing.T) {
	h := newFakeHub(t)
	lower := `{"number":1,"state":"closed"}`
	stubStack(t, &lower, func(args []string) ([]byte, error) {
		if args[1] != "repos/o/r/pulls/2/merge-async" {
			t.Errorf("unexpected request %v", args)
		}
		h.Lock()
		p := h.prs[mergeB]
		p.State = "MERGED"
		h.prs[mergeB] = p
		h.Unlock()
		return []byte(`{"status":"merged"}`), nil
	})
	plan := PlanMerges([]string{mergeB})
	lower = `{"number":1,"state":"open","head":{"sha":"aaa"}}`
	if got := finish(t, StartMerges(plan, 1)); got[mergeB].State != MergeSkipped {
		t.Fatal(got)
	}
	lower = `{"number":1,"state":"closed"}`
	if got := finish(t, StartMerges(plan, 1)); got[mergeB].State != MergeMerged || len(h.ran) != 0 {
		t.Fatal(got)
	}
}
