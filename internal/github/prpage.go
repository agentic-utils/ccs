package github

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// A PR's page for the TUI's PR screen (^G): its description and its
// conversation (issue comments, reviews with their bodies, review threads
// with their comments), read only when the screen opens the PR, never
// polled. One GraphQL query reads all of it (FetchPRPage), and the answer
// is saved in prPageDir keyed by the PR's updatedAt, so opening a PR whose
// updatedAt the shared state still gives makes no call at all. Its files
// and their patches (FetchPRFiles) are a REST list through ghGet, so
// reading them again unchanged is a free 304. Every string is cleaned with
// transcript.CleanText as it is read.

// prPageKeep is how long a saved page is kept unread.
const prPageKeep = 7 * 24 * time.Hour

// prPageMax is how many of each list one query reads; more are counted, not
// read, and the screen says so.
const prPageMax = 100

func prPageDir() string { return filepath.Join(filepath.Dir(state.SettingsPath), "pr-pages") }

func prPageFile(u string) string {
	sum := sha256.Sum256([]byte(u))
	return filepath.Join(prPageDir(), hex.EncodeToString(sum[:16])+".json")
}

// PRComment is one comment: an issue comment, or one in a review thread.
type PRComment struct {
	Author string `json:"author"`
	Body   string `json:"body"`
	At     string `json:"at"`
}

// PRReview is one review: who, its verdict (APPROVED, CHANGES_REQUESTED,
// COMMENTED, DISMISSED) and its body.
type PRReview struct {
	Author string `json:"author"`
	State  string `json:"state"`
	Body   string `json:"body"`
	At     string `json:"at"`
}

// PRThread is one review thread: the file and line it is on (Line on the
// diff's new side, or OriginalLine once outdated; Side LEFT for the old
// side), the line it starts on when it is about several, whether it is
// resolved or outdated, and its comments in order. Hunk is the end of the
// diff it was written on (tailHunk), for when the diff no longer shows it.
type PRThread struct {
	CanReply      bool        `json:"canReply,omitempty"`
	CanResolve    bool        `json:"canResolve,omitempty"`
	CanReopen     bool        `json:"canReopen,omitempty"`
	ID            string      `json:"id,omitempty"`
	Path          string      `json:"path"`
	Line          int         `json:"line,omitempty"`
	StartLine     int         `json:"start_line,omitempty"`
	OriginalLine  int         `json:"original_line,omitempty"`
	OriginalStart int         `json:"original_start,omitempty"`
	WholeFile     bool        `json:"whole_file,omitempty"` // about the file, not a line
	Hunk          string      `json:"hunk,omitempty"`
	Side          string      `json:"side,omitempty"`
	Resolved      bool        `json:"resolved,omitempty"`
	Outdated      bool        `json:"outdated,omitempty"`
	Comments      []PRComment `json:"comments"`
	More          int         `json:"more,omitempty"` // older comments not read
}

// Key tells the thread from the PR's others, from one read to the next.
func (t PRThread) Key() string {
	if t.ID != "" {
		return t.ID
	}
	return t.Path + " " + t.At()
}

// LatestAt is when the thread was last added to: its last comment's time.
func (t PRThread) LatestAt() string {
	if len(t.Comments) == 0 {
		return ""
	}
	return t.Comments[len(t.Comments)-1].At
}

// At is when the thread began: its first comment's time.
func (t PRThread) At() string {
	if len(t.Comments) == 0 {
		return ""
	}
	return t.Comments[0].At
}

// PRPage is what the PR screen shows of a PR beyond its record: its
// description and conversation, as of Fetched, for the PR at UpdatedAt and
// head Head. More* count what wasn't read (past prPageMax), all of it older;
// Newest says so, since an older ccs saved the oldest instead.
type PRPage struct {
	Human      int64 `json:",omitempty"`
	HumanKnown bool  `json:",omitempty"`

	AuthorName        string
	Approvals         []PageApproval
	OpinionsRead      bool
	ApprovalKindsRead bool // cached approvals distinguish people from bots
	Incomplete        bool
	Newest            bool
	HunksRead         bool        // its threads have Hunk and the rest an older ccs didn't read
	URL               string      `json:"url"`
	Author            string      `json:"author,omitempty"`
	Body              string      `json:"body"`
	UpdatedAt         string      `json:"updated_at"`
	Head              string      `json:"head,omitempty"`
	Fetched           time.Time   `json:"fetched"`
	Comments          []PRComment `json:"comments,omitempty"`
	Reviews           []PRReview  `json:"reviews,omitempty"`
	Threads           []PRThread  `json:"threads,omitempty"`
	MoreComments      int         `json:"more_comments,omitempty"`
	MoreReviews       int         `json:"more_reviews,omitempty"`
	MoreThreads       int         `json:"more_threads,omitempty"`
}

// CachedPRPage is the page saved for u, if any.
func CachedPRPage(u string) (PRPage, bool) {
	var p PRPage
	b, err := os.ReadFile(prPageFile(u))
	if err != nil || json.Unmarshal(b, &p) != nil || p.URL != u || !p.OpinionsRead {
		return PRPage{}, false
	}
	if len(p.Approvals) > 0 && !p.ApprovalKindsRead {
		return PRPage{}, false
	}
	if len(p.Threads) > 0 && !p.HunksRead {
		return PRPage{}, false
	}
	if !p.Newest && (p.MoreComments+p.MoreReviews+p.MoreThreads > 0 || slices.ContainsFunc(p.Threads, func(t PRThread) bool { return t.More > 0 })) {
		return PRPage{}, false
	}
	return p, true
}

// FetchPRPage is u's page: the saved one when updatedAt (the shared state's
// for it) is the one it was read at and force is false, else one GraphQL
// query, saved. A failed query returns the saved page, if any, with the
// error, so the screen can show it as of when it was read.
func FetchPRPage(u, updatedAt string, force bool) (PRPage, error) {
	saved, have := CachedPRPage(u)
	if have && !force && updatedAt != "" && saved.UpdatedAt == updatedAt {
		return saved, nil
	}
	p, err := queryPRPage(u)
	if err != nil {
		if have {
			return saved, err
		}
		return PRPage{}, err
	}
	if err := WriteJSON(prPageFile(u), p); err != nil {
		state.LogActivity("pr page: couldn't save %s: %v", u, err)
	}
	prunePRPages(time.Now())
	return p, nil
}

// prPageQuery reads a PR's description and conversation in one query, the
// newest of each list: the screen shows those first.
const prPageQuery = `query($owner:String!,$name:String!,$number:Int!){viewer{login} repository(owner:$owner,name:$name){pullRequest(number:$number){` +
	`body updatedAt headRefOid baseRefName baseRef{target{... on Commit{history(first:50){nodes{oid}}}}} author{login ... on User{name}} latestOpinionatedReviews(first:100){totalCount nodes{author{login __typename} state commit{oid}}} commits(last:50){nodes{commit{oid parents(first:2){totalCount nodes{oid}}}}} ` +
	`comments(last:100){totalCount nodes{author{login __typename} body createdAt}} ` +
	`reviews(last:100){totalCount nodes{author{login __typename} state body submittedAt}} ` +
	`reviewThreads(last:100){totalCount nodes{id viewerCanReply viewerCanResolve viewerCanUnresolve isResolved isOutdated path line startLine originalLine originalStartLine diffSide subjectType first:comments(first:1){nodes{diffHunk}} comments(last:50){totalCount nodes{author{login __typename} body createdAt}}}}` +
	`}}}`

type pageAuthor struct {
	Kind  string `json:"__typename"`
	Name  string
	Login string `json:"login"`
}

func (a *pageAuthor) name() string {
	if a == nil || a.Login == "" {
		return "ghost"
	}
	return transcript.CleanText(a.Login)
}

type pageComment struct {
	Author    *pageAuthor `json:"author"`
	Body      string      `json:"body"`
	CreatedAt string      `json:"createdAt"`
}

func (c pageComment) clean() PRComment {
	return PRComment{Author: c.Author.name(), Body: transcript.CleanText(c.Body), At: transcript.CleanText(c.CreatedAt)}
}

// queryPRPage asks GitHub for u's page.
func queryPRPage(u string) (PRPage, error) {
	m := transcript.PRURL.FindStringSubmatch(u)
	if m == nil {
		return PRPage{}, fmt.Errorf("%s: not a PR address", u)
	}
	out, err := ghCall("api", "graphql", "-f", "query="+prPageQuery,
		"-F", "owner="+m[1], "-F", "name="+m[2], "-F", "number="+m[3])
	if err != nil {
		return PRPage{}, err
	}
	p, err := parsePRPage(u, out, time.Now())
	if err == nil && !p.Incomplete {
		a := activityRead{complete: true}
		a.observe(out, p.Head, nil)
		p.Human, p.HumanKnown = a.latest, a.complete
	}
	return p, err
}

// parsePRPage reads the query's answer into a page, cleaned.
func parsePRPage(u string, out []byte, now time.Time) (PRPage, error) {
	var resp struct {
		Data struct {
			Repository *struct {
				PullRequest *struct {
					Body        string      `json:"body"`
					UpdatedAt   string      `json:"updatedAt"`
					HeadRefOid  string      `json:"headRefOid"`
					Author      *pageAuthor `json:"author"`
					BaseRefName string
					BaseRef     struct {
						Target struct {
							History struct{ Nodes []struct{ Oid string } }
						}
					}
					LatestOpinionatedReviews *struct {
						TotalCount int
						Nodes      []struct {
							Author *pageAuthor
							State  string
							Commit *struct{ Oid string }
						}
					}
					Commits struct {
						Nodes []struct {
							Commit struct {
								Oid     string
								Parents struct {
									TotalCount int
									Nodes      []struct{ Oid string }
								}
							}
						}
					}
					Comments struct {
						TotalCount int           `json:"totalCount"`
						Nodes      []pageComment `json:"nodes"`
					} `json:"comments"`
					Reviews struct {
						TotalCount int `json:"totalCount"`
						Nodes      []struct {
							Author      *pageAuthor `json:"author"`
							State       string      `json:"state"`
							Body        string      `json:"body"`
							SubmittedAt string      `json:"submittedAt"`
						} `json:"nodes"`
					} `json:"reviews"`
					ReviewThreads struct {
						TotalCount int `json:"totalCount"`
						Nodes      []struct {
							ID                                                   string `json:"id"`
							ViewerCanReply, ViewerCanResolve, ViewerCanUnresolve bool
							IsResolved                                           bool   `json:"isResolved"`
							IsOutdated                                           bool   `json:"isOutdated"`
							Path                                                 string `json:"path"`
							Line                                                 int    `json:"line"`
							StartLine                                            int    `json:"startLine"`
							OriginalLine                                         int    `json:"originalLine"`
							OriginalStartLine                                    int    `json:"originalStartLine"`
							DiffSide                                             string `json:"diffSide"`
							SubjectType                                          string `json:"subjectType"`
							First                                                struct {
								Nodes []struct {
									DiffHunk string `json:"diffHunk"`
								} `json:"nodes"`
							} `json:"first"`
							Comments struct {
								TotalCount int           `json:"totalCount"`
								Nodes      []pageComment `json:"nodes"`
							} `json:"comments"`
						} `json:"nodes"`
					} `json:"reviewThreads"`
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return PRPage{}, fmt.Errorf("%s: reading GitHub's answer: %w", PRName(u), err)
	}
	if resp.Data.Repository == nil || resp.Data.Repository.PullRequest == nil {
		if len(resp.Errors) > 0 {
			return PRPage{}, errors.New(transcript.CleanText(resp.Errors[0].Message))
		}
		return PRPage{}, fmt.Errorf("%s: not found", PRName(u))
	}
	pr := resp.Data.Repository.PullRequest
	p := PRPage{
		URL:       u,
		Author:    pr.Author.name(),
		Body:      transcript.CleanText(pr.Body),
		UpdatedAt: transcript.CleanText(pr.UpdatedAt),
		Head:      transcript.CleanText(pr.HeadRefOid),
		Fetched:   now,
		Newest:    true,
		HunksRead: true,
	}
	if pr.Author != nil {
		p.AuthorName = transcript.CleanText(pr.Author.Name)
	}
	// Follow first parents from this exact head. Only a two-parent merge
	// whose other parent is in the base history proves a base update.
	base := map[string]bool{}
	for _, c := range pr.BaseRef.Target.History.Nodes {
		base[c.Oid] = true
	}
	parents := map[string]string{}
	merged := map[string]bool{}
	for _, node := range pr.Commits.Nodes {
		c := node.Commit
		if len(c.Parents.Nodes) > 0 {
			parents[c.Oid] = c.Parents.Nodes[0].Oid
		}
		merged[c.Oid] = c.Parents.TotalCount == 2 && len(c.Parents.Nodes) == 2 && base[c.Parents.Nodes[1].Oid]
	}
	distance := map[string]int{}
	onlyBase := map[string]bool{}
	merges := true
	for sha := p.Head; sha != ""; sha = parents[sha] {
		if _, seen := distance[sha]; seen {
			break
		}
		distance[sha] = len(distance)
		onlyBase[sha] = merges && sha != p.Head
		merges = merges && merged[sha]
	}
	p.OpinionsRead = true
	p.ApprovalKindsRead = true
	opinions := pr.LatestOpinionatedReviews
	p.Incomplete = opinions == nil || len(resp.Errors) > 0
	if opinions != nil {
		p.Incomplete = p.Incomplete || opinions.TotalCount > len(opinions.Nodes)
		for _, r := range opinions.Nodes {
			if r.State != "APPROVED" {
				continue
			}
			a := PageApproval{Deleted: r.Author == nil || r.Author.Login == "", Bot: r.Author != nil && botReviewer(r.Author.Login, r.Author.Kind), Login: r.Author.name(), Behind: -1}
			if r.Commit != nil {
				a.Commit = transcript.CleanText(r.Commit.Oid)
			}
			if d, ok := distance[a.Commit]; ok {
				a.Behind = d
				if onlyBase[a.Commit] {
					a.OnlyBase = transcript.CleanText(pr.BaseRefName)
				}
			}
			p.Approvals = append(p.Approvals, a)
		}
		sort.Slice(p.Approvals, func(i, j int) bool { return p.Approvals[i].Login < p.Approvals[j].Login })
	}
	for _, c := range pr.Comments.Nodes {
		p.Comments = append(p.Comments, c.clean())
	}
	p.MoreComments = max(pr.Comments.TotalCount-len(pr.Comments.Nodes), 0)
	for _, r := range pr.Reviews.Nodes {
		if r.State == "PENDING" { // a draft review nobody else sees
			continue
		}
		p.Reviews = append(p.Reviews, PRReview{Author: r.Author.name(), State: transcript.CleanText(r.State), Body: transcript.CleanText(r.Body), At: transcript.CleanText(r.SubmittedAt)})
	}
	p.MoreReviews = max(pr.Reviews.TotalCount-len(pr.Reviews.Nodes), 0)
	for _, t := range pr.ReviewThreads.Nodes {
		th := PRThread{CanReply: t.ViewerCanReply, CanResolve: t.ViewerCanResolve, CanReopen: t.ViewerCanUnresolve, ID: transcript.CleanText(t.ID), Path: transcript.CleanText(t.Path), Line: t.Line, StartLine: t.StartLine,
			OriginalLine: t.OriginalLine, OriginalStart: t.OriginalStartLine, Side: transcript.CleanText(t.DiffSide), WholeFile: t.SubjectType == "FILE",
			Resolved: t.IsResolved, Outdated: t.IsOutdated, More: max(t.Comments.TotalCount-len(t.Comments.Nodes), 0)}
		if len(t.First.Nodes) > 0 && !th.WholeFile {
			keep := hunkTailMin
			if t.OriginalStartLine > 0 {
				keep = min(max(keep, t.OriginalLine-t.OriginalStartLine+1), hunkTailMax)
			}
			th.Hunk = tailHunk(transcript.CleanText(t.First.Nodes[0].DiffHunk), keep)
		}
		for _, c := range t.Comments.Nodes {
			th.Comments = append(th.Comments, c.clean())
		}
		p.Threads = append(p.Threads, th)
	}
	p.MoreThreads = max(pr.ReviewThreads.TotalCount-len(pr.ReviewThreads.Nodes), 0)
	return p, nil
}

// A thread's hunk is kept to its last lines, those it is about: at least
// hunkTailMin, as GitHub shows, and at most hunkTailMax for one on a range.
const hunkTailMin, hunkTailMax = 4, 12

// tailHunk is the last keep lines of a diff hunk, its header rewritten to
// start where they do.
func tailHunk(h string, keep int) string {
	lines := strings.Split(strings.TrimRight(h, "\n"), "\n")
	var oldN, newN int
	if _, err := fmt.Sscanf(lines[0], "@@ -%d", &oldN); err != nil {
		return ""
	}
	if _, after, ok := strings.Cut(lines[0], "+"); ok {
		fmt.Sscanf(after, "%d", &newN)
	}
	body := lines[1:]
	for ; len(body) > keep; body = body[1:] {
		switch {
		case strings.HasPrefix(body[0], "+"):
			newN++
		case strings.HasPrefix(body[0], "-"):
			oldN++
		case strings.HasPrefix(body[0], `\`):
		default:
			oldN++
			newN++
		}
	}
	return fmt.Sprintf("@@ -%d +%d @@\n%s", oldN, newN, strings.Join(body, "\n"))
}

// prunePRPages drops saved pages unread for prPageKeep, at most once per
// etagPruneEvery per process.
var (
	pagePruneMu   sync.Mutex
	lastPagePrune time.Time
)

func prunePRPages(now time.Time) {
	pagePruneMu.Lock()
	if now.Sub(lastPagePrune) < etagPruneEvery {
		pagePruneMu.Unlock()
		return
	}
	lastPagePrune = now
	pagePruneMu.Unlock()
	entries, err := os.ReadDir(prPageDir())
	if err != nil {
		return
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > prPageKeep {
			os.Remove(filepath.Join(prPageDir(), e.Name()))
		}
	}
}

// PRFile is one file a PR changes: its path (and the one it was renamed
// from), how (added, removed, modified, renamed...), its line counts and
// its patch, empty when GitHub gives none (a binary file, or one too large).
type PRFile struct {
	reviewID  string
	Path      string `json:"path"`
	Previous  string `json:"previous,omitempty"`
	Status    string `json:"status"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Patch     string `json:"patch,omitempty"`
}

// FetchPRFiles is the files u changes with their patches: GitHub's files
// list through ghGet (ETag-cached, so an unchanged PR answers 304 for
// free), every page (GitHub lists at most 3000 files).
func FetchPRFiles(u string) ([]PRFile, error) {
	m := transcript.PRURL.FindStringSubmatch(u)
	if m == nil {
		return nil, fmt.Errorf("%s: not a PR address", u)
	}
	type fileJSON struct {
		SHA              string `json:"sha"`
		Filename         string `json:"filename"`
		PreviousFilename string `json:"previous_filename"`
		Status           string `json:"status"`
		Additions        int    `json:"additions"`
		Deletions        int    `json:"deletions"`
		Patch            string `json:"patch"`
	}
	raw, err := ghPaged[fileJSON]("repos/"+m[1]+"/"+m[2]+"/pulls/"+m[3]+"/files", "")
	if err != nil {
		return nil, err
	}
	out := make([]PRFile, 0, len(raw))
	for _, f := range raw {
		out = append(out, PRFile{
			reviewID:  patchID(f.Status, f.PreviousFilename, f.Patch, f.SHA),
			Path:      transcript.CleanText(f.Filename),
			Previous:  transcript.CleanText(f.PreviousFilename),
			Status:    transcript.CleanText(f.Status),
			Additions: f.Additions,
			Deletions: f.Deletions,
			Patch:     transcript.CleanText(f.Patch),
		})
	}
	return out, nil
}

// Backoff is GitHub's refusals as ccs has recorded them, read from the
// shared file only (never asking GitHub): each resource ccs isn't asking
// until a time after now, "core until 15:04", sorted; empty when none.
func Backoff(now time.Time) []string {
	var out []string
	for r, until := range loadGHLimits() {
		if until.After(now) && !until.After(now.Add(limitMax)) {
			out = append(out, r+" until "+until.Local().Format("15:04"))
		}
	}
	sort.Strings(out)
	return out
}

// PageApproval comes from GitHub's latest opinion per reviewer, independent
// of the paginated conversation and any subsequent non-opinionated comments.
type PageApproval struct {
	Login, Commit string
	Bot, Deleted  bool
	OnlyBase      string // the base branch when only its merges followed
	Behind        int    // -1 if ancestry is unknown
}
