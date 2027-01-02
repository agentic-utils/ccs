package github

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// Aside is local display state. Never feed it into PR status or events.
type Aside struct {
	Set   int64
	Head  string
	Ready bool
	Known bool
	Human int64 // newest other human's comment or submitted review, Unix nanoseconds
}
type Asides map[string]Aside

func AsidePath() string { return filepath.Join(filepath.Dir(state.SettingsPath), "pr-aside.json") }

func LoadAsides() Asides {
	var a Asides
	if state.ReadRecord(AsidePath(), &a) != nil {
		return nil
	}
	return a
}

// ChangeAside compares the identity of the mark under the lock. A stale
// window (or undo) must not toggle a newer mark made in another process.
func ChangeAside(u string, expected int64, next Aside) (Asides, error) {
	var a Asides
	var stale bool
	err := state.UpdateRecord(AsidePath(), &a, func() bool {
		if a[u].Set != expected {
			stale = true
			return false
		}
		if next.Set == 0 {
			delete(a, u)
		} else {
			if a == nil {
				a = Asides{}
			}
			a[u] = next
		}
		return true
	})
	if stale {
		err = errors.New("PR mark changed elsewhere, try again")
	}
	return a, err
}

func (a *Aside) changed(head string, human int64) bool {
	if a.Head != "" && a.Head != head {
		return true
	}
	a.Head = head
	if !a.Known {
		a.Human, a.Known = human, true
	}
	return human > a.Human
}

// Only a completed full poll can establish a baseline or wake a PR.
// In particular, a stream delta or the search's updatedAt isn't evidence.
func settleAsides(prs map[string]*WatchedPR, now time.Time) error {
	if len(LoadAsides()) == 0 {
		return nil
	}
	var marks Asides
	return state.UpdateRecord(AsidePath(), &marks, func() bool {
		dirty := false
		for u, a := range marks {
			p := prs[u]
			if p == nil || a.Set > now.UnixNano() {
				continue
			}
			if p.State == "merged" || p.State == "closed" {
				delete(marks, u)
				dirty = true
				continue
			}
			if p.State != "open" || !p.FullAt.Equal(now) || p.activity == nil || p.activity.failed || p.Head == "" {
				continue
			}
			group, _ := watchedInfo(p).Status()
			headChanged := a.Head != "" && a.Head != p.Head
			ready := !a.Ready && !p.conflictsUnknown && !p.threadsUnknown && group == PRReady
			if headChanged || ready || p.activity.complete && a.changed(p.Head, p.activity.latest) {
				delete(marks, u)
				dirty = true
			} else if marks[u] != a {
				marks[u] = a
				dirty = true
			}
		}
		return dirty
	})
}

// Activity uses only author identity and time. Never infer a human from a
// missing author type, or use an edited comment's updatedAt.
type activityAuthor struct {
	Login string
	Type  string `json:"__typename"`
}
type activityNode struct {
	Author                        *activityAuthor
	CreatedAt, SubmittedAt, State string
	Commit                        struct{ OID string }
}
type activityList struct {
	TotalCount *int
	Nodes      []activityNode
}
type activityRead struct {
	failed      bool // sticky across pages, unlike a bounded activity window
	latest      int64
	complete    bool
	reviews     []prReview
	moreReviews bool
}

func (a *activityRead) add(list activityList, ops map[string]bool, review bool, limit int) {
	if list.TotalCount == nil || list.Nodes == nil || len(list.Nodes) != min(limit, *list.TotalCount) {
		a.complete = false
		return
	}
	for _, n := range list.Nodes {
		if n.Author == nil {
			continue
		}
		if n.Author.Type == "" || n.Author.Login == "" {
			a.complete = false
			continue
		}
		if n.Author.Type != "User" || ops[strings.ToLower(n.Author.Login)] {
			continue
		}
		stamp := n.CreatedAt
		if review {
			if n.State == "PENDING" {
				continue
			}
			stamp = n.SubmittedAt
		}
		t, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			a.complete = false
			continue
		}
		a.latest = max(a.latest, t.UnixNano())
	}
}

// Read only the metadata shared with the PR page. Missing connections,
// GraphQL errors and truncated replies cannot change a mark.
func (a *activityRead) observe(data []byte, head string, ops map[string]bool) {
	var r struct {
		Errors []json.RawMessage
		Data   struct {
			Viewer     struct{ Login string }
			Repository struct {
				PullRequest struct {
					HeadRefOID                      string
					Comments, Reviews, FirstReviews activityList
					ReviewThreads                   struct {
						PageInfo   *struct{ HasNextPage bool }
						TotalCount *int
						Nodes      []struct{ Comments activityList }
					}
				}
			}
		}
	}
	if json.Unmarshal(data, &r) != nil || len(r.Errors) != 0 {
		a.failed, a.complete = true, false
		return
	}
	p := r.Data.Repository.PullRequest
	if p.HeadRefOID != head || head == "" {
		a.failed, a.complete = true, false
		return
	}
	if ops == nil {
		if r.Data.Viewer.Login == "" {
			a.complete = false
			return
		}
		ops = operatorLogins(r.Data.Viewer.Login)
	}
	ts := p.ReviewThreads
	if ts.Nodes == nil || ts.PageInfo == nil && (ts.TotalCount == nil || min(prPageMax, *ts.TotalCount) != len(ts.Nodes)) {
		a.complete = false
	}
	a.add(p.Comments, ops, false, prPageMax)
	a.add(p.Reviews, ops, true, prPageMax)
	replyLimit := 20
	if ts.PageInfo == nil { // the PR page reads a larger window
		replyLimit = 50
	}
	for _, t := range ts.Nodes {
		a.add(t.Comments, ops, false, replyLimit)
	}
	// The verdict needs the oldest page before REST continues with page two.
	if p.Reviews.TotalCount != nil && *p.Reviews.TotalCount > 100 {
		if p.FirstReviews.TotalCount == nil || *p.FirstReviews.TotalCount != *p.Reviews.TotalCount {
			return
		}
		p.Reviews = p.FirstReviews
	}
	if p.Reviews.TotalCount != nil && len(p.Reviews.Nodes) == min(100, *p.Reviews.TotalCount) && p.Reviews.Nodes != nil {
		a.moreReviews = *p.Reviews.TotalCount > 100
		a.reviews = make([]prReview, 0, len(p.Reviews.Nodes))
		for _, r := range p.Reviews.Nodes {
			v := prReview{State: r.State, CommitID: r.Commit.OID}
			if r.Author != nil {
				v.User.Login = r.Author.Login
			}
			a.reviews = append(a.reviews, v)
		}
	}
}

// ObserveAsidePage handles an explicit read between watcher passes. A page
// knows its head and activity, but cannot decide merge readiness.
func ObserveAsidePage(p PRPage, old Aside) (Asides, error) {
	if p.Incomplete || !p.HumanKnown || old.Set == 0 || p.Fetched.UnixNano() < old.Set || p.Head == "" {
		return nil, nil
	}
	next := old
	if next.changed(p.Head, p.Human) {
		next = Aside{}
	}
	if next == old {
		return nil, nil
	}
	return ChangeAside(p.URL, old.Set, next)
}
