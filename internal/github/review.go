package github

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// ReviewKind is what a review post from the PR screen does.
type ReviewKind string

const (
	ReviewReply   ReviewKind = "reply"
	ReviewResolve ReviewKind = "resolve"
	ReviewReopen  ReviewKind = "reopen"
	ReviewApprove ReviewKind = "approve"         // approve the PR
	ReviewChanges ReviewKind = "request_changes" // request changes, with a body
	ReviewComment ReviewKind = "comment"         // a comment in the PR's conversation
	ReviewLine    ReviewKind = "line_comment"    // a review comment on one diff line
)

// ReviewPost is one review action, posted as the user: on URL, with Body
// (required but for an approval), and for a line comment the file, its
// line, the diff side it's on (RIGHT for an added or unchanged line, LEFT
// for a removed one) and the head commit the diff was read at. Approval
// and change requests also name the commit that was reviewed.
type ReviewPost struct {
	Thread      string // GraphQL node ID
	QuotePrefix string // already included in Body, stripped when restoring a draft
	ReplyTarget string // activity entry for draft recovery
	Kind        ReviewKind
	URL         string
	Body        string
	Path        string
	Line        int
	Side        string
	Commit      string
}

// Args is the gh command that posts p, the API path at args[1] as
// ghResource reads it; an error when p is missing anything it needs.
// Every value goes in its own -f argument (a raw string, never read as a
// file), so the body is never parsed by gh or a shell.
func (p ReviewPost) Args() ([]string, error) {
	m := transcript.PRURL.FindStringSubmatch(p.URL)
	if m == nil {
		return nil, fmt.Errorf("%s: not a PR address", p.URL)
	}
	repo, n := m[1]+"/"+m[2], m[3]
	body := strings.TrimSpace(p.Body)
	if p.Kind == ReviewReply || p.Kind == ReviewResolve || p.Kind == ReviewReopen {
		if p.Thread == "" {
			return nil, fmt.Errorf("missing review thread: refresh the PR")
		}
		args := []string{"api", "graphql", "-f", "id=" + p.Thread}
		if p.Kind == ReviewReply {
			if body == "" {
				return nil, fmt.Errorf("empty reply")
			}
			return append(args, "-f", "query=mutation($id:ID!,$body:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$id,body:$body}){comment{id}}}", "-f", "body="+body), nil
		}
		op := "resolveReviewThread"
		if p.Kind == ReviewReopen {
			op = "unresolveReviewThread"
		}
		return append(args, "-f", "query=mutation($id:ID!){"+op+"(input:{threadId:$id}){thread{id isResolved}}}"), nil
	}
	if body == "" && p.Kind != ReviewApprove {
		return nil, fmt.Errorf("nothing to post: the text is empty")
	}
	switch p.Kind {
	case ReviewApprove, ReviewChanges:
		if strings.TrimSpace(p.Commit) == "" {
			return nil, fmt.Errorf("missing reviewed commit")
		}
		event := "APPROVE"
		if p.Kind == ReviewChanges {
			event = "REQUEST_CHANGES"
		}
		args := []string{"api", "repos/" + repo + "/pulls/" + n + "/reviews", "-X", "POST", "-f", "event=" + event, "-f", "commit_id=" + p.Commit}
		if body != "" {
			args = append(args, "-f", "body="+body)
		}
		return args, nil
	case ReviewComment:
		return []string{"api", "repos/" + repo + "/issues/" + n + "/comments", "-X", "POST", "-f", "body=" + body}, nil
	case ReviewLine:
		if p.Path == "" || p.Line <= 0 || (p.Side != "LEFT" && p.Side != "RIGHT") {
			return nil, fmt.Errorf("a line comment needs a file, a line and a side")
		}
		if p.Commit == "" {
			return nil, fmt.Errorf("the PR's head commit isn't known yet")
		}
		return []string{"api", "repos/" + repo + "/pulls/" + n + "/comments", "-X", "POST",
			"-f", "body=" + body, "-f", "commit_id=" + p.Commit, "-f", "path=" + p.Path,
			"-F", "line=" + strconv.Itoa(p.Line), "-f", "side=" + p.Side}, nil
	}
	return nil, fmt.Errorf("unknown review action %q", p.Kind)
}

// PostReview posts p as the user through ghCall, so GitHub's back-off
// holds it like every other call. It blocks: call it off the UI goroutine.
// The error never carries the body.
func PostReview(p ReviewPost) error {
	args, err := p.Args()
	if err != nil {
		return err
	}
	if p.Kind == ReviewApprove || p.Kind == ReviewChanges || p.Kind == ReviewLine {
		// Reject a change already visible upstream. The write also names
		// the original commit in case a push races this final lookup.
		infos, lookupErr := PRActLookup(p.URL)
		current := infos[p.URL]
		if lookupErr != nil || current.MergeHead() == "" {
			return fmt.Errorf("could not verify the reviewed commit. Refresh the PR and try again")
		}
		if current.State != "OPEN" || current.MergeHead() != p.Commit {
			return fmt.Errorf("the PR changed. Refresh and review it again")
		}
	}
	if _, err := ghCall(args...); err != nil {
		return fmt.Errorf("GitHub refused it: %s", transcript.Truncate(strings.TrimSpace(transcript.CleanText(err.Error())), 200))
	}
	return nil
}
