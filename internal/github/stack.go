package github

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// StackGH runs stack API requests. Both GitHub and TUI tests stub it.
var StackGH = ghCall

func stackAPI(path string, args ...string) ([]byte, error) {
	return StackGH(append([]string{"api", path, "-H", "X-GitHub-Api-Version: 2026-03-10"}, args...)...)
}

type StackMember struct{ URL, Head string }

func pullPath(u string) string {
	return "repos/" + RepoOf(u) + "/pulls/" + u[strings.LastIndexByte(u, '/')+1:]
}

// A non-nil empty slice means a stack with nothing open below.
func readStack(u, head string) ([]StackMember, error) {
	var pr struct {
		Number int
		Stack  *struct{ Number, Size int }
	}
	b, err := stackAPI(pullPath(u))
	if err != nil {
		return nil, fmt.Errorf("couldn't check stack: %w", err)
	}
	prefix := u[:strings.LastIndexByte(u, '/')+1]
	if json.Unmarshal(b, &pr) != nil || prefix+strconv.Itoa(pr.Number) != u {
		return nil, fmt.Errorf("invalid PR response while checking stack")
	}
	if pr.Stack == nil {
		return nil, nil
	}
	var stacks []struct {
		Number  int
		Members []struct {
			Number int
			State  string
			Merged *string `json:"merged_at"`
			Head   struct{ SHA string }
		} `json:"pull_requests"`
	}
	b, err = stackAPI(fmt.Sprintf("repos/%s/stacks?pull_request=%d", RepoOf(u), pr.Number))
	if err != nil {
		return nil, fmt.Errorf("couldn't read stack: %w", err)
	}
	if json.Unmarshal(b, &stacks) != nil || len(stacks) != 1 || stacks[0].Number != pr.Stack.Number || len(stacks[0].Members) != pr.Stack.Size {
		return nil, fmt.Errorf("stack incomplete or changed, refresh before merging")
	}
	below := []StackMember{}
	seen := map[int]bool{}
	for _, p := range stacks[0].Members {
		if seen[p.Number] || p.Number <= 0 {
			return nil, fmt.Errorf("invalid stack member")
		}
		seen[p.Number] = true
		if p.Number == pr.Number {
			if p.State != "open" || p.Head.SHA != head {
				return nil, fmt.Errorf("selected PR changed in stack")
			}
			return below, nil
		}
		if p.State == "closed" || p.Merged != nil {
			continue
		}
		if p.State != "open" || p.Head.SHA == "" {
			return nil, fmt.Errorf("unknown state or head for stack PR #%d", p.Number)
		}
		below = append(below, StackMember{prefix + strconv.Itoa(p.Number), p.Head.SHA})
	}
	return nil, fmt.Errorf("selected PR missing from stack")
}

func asyncMerge(a PRAction, u string, m MergeMethod, head string) (bool, error) {
	if m == "" {
		m = MethodMerge
	}
	path := pullPath(u) + "/merge-async"
	args := []string{"-i", "-X", "PUT", "-f", "sha=" + head, "-f", "merge_method=" + string(m)}
	if a == ActAdmin {
		args = append(args, "-F", "bypass_rules=true")
	}
	b, err := stackAPI(path, args...)
	code, _, body := splitHTTP(b)
	end := time.Now().Add(mergeCheckFor)
	for {
		var reply struct {
			Status  string
			Details struct {
				Message, UUID string
				Expected      string `json:"expected_head_sha"`
			}
		}
		parse := json.Unmarshal(body, &reply)
		if err != nil && (code != 409 || reply.Details.UUID == "") {
			return false, err
		}
		if parse != nil {
			return false, fmt.Errorf("invalid merge response: %w", parse)
		}
		if reply.Details.Expected != "" && reply.Details.Expected != head {
			return false, fmt.Errorf("merge in progress for a different head")
		}
		if code != 409 {
			switch reply.Status {
			case "merged", "enqueued":
				return reply.Status == "enqueued", nil
			case "failed":
				return false, fmt.Errorf("stack merge failed: %s", reply.Details.Message)
			case "pending":
			default:
				return false, fmt.Errorf("unknown merge status %q", reply.Status)
			}
		}
		if reply.Details.UUID == "" || !time.Now().Before(end) {
			return false, fmt.Errorf("stack merge still pending, check GitHub")
		}
		time.Sleep(mergeCheckEvery)
		body, err = stackAPI(path + "/" + url.PathEscape(reply.Details.UUID))
		code = 0
	}
}

func notifyStackOwner(r *PRActResult, p StackMember, a PRAction, m MergeMethod) {
	infos, err := PRActLookup(p.URL)
	if err != nil || infos[p.URL].State != "MERGED" || infos[p.URL].MergeHead() != p.Head {
		return
	}
	told, failed := tellOwners(a, p.URL, m, Landed)
	r.Told = append(r.Told, told...)
	r.TellErr = append(r.TellErr, failed...)
}
