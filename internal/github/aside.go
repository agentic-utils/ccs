package github

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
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

// Compare with the current baseline under the lock. Another process may
// have established it since this window last read the same mark.
type asideObservation struct {
	head                      string
	ended, ready, statusKnown bool
	activity                  activityRead
}

func observeAside(u string, old Aside, o asideObservation) (Asides, error) {
	if old.Set == 0 || o.activity.failed || (!o.ended && o.head == "") {
		return nil, nil
	}
	var marks Asides
	changed := false
	err := state.UpdateRecord(AsidePath(), &marks, func() bool {
		a := marks[u]
		if a.Set != old.Set {
			return false
		}
		wake := o.ended || a.Head != "" && a.Head != o.head
		a.Head = o.head
		if o.statusKnown {
			wake = wake || o.ready && !a.Ready
			a.Ready = o.ready
		}
		if o.activity.complete {
			human := o.activity.latest
			if !a.Known {
				// GitHub timestamps can be second-precision. A later second is
				// evidence of new activity even on our first read.
				wake = wake || time.Unix(0, human).Unix() > time.Unix(0, a.Set).Unix()
				a.Human, a.Known = human, true
			}
			wake = wake || human > a.Human
		}
		if wake {
			delete(marks, u)
		} else if a != marks[u] {
			marks[u] = a
		} else {
			return false
		}
		changed = true
		return true
	})
	if !changed {
		return nil, err
	}
	return marks, err
}

func applyAside(u string, old Aside, o asideObservation) {
	if _, err := observeAside(u, old, o); err != nil {
		state.LogActivity("put aside: %v", err)
	}
}

// The watcher's reviews, decisions and events are already saved before
// this separate read. A shared fetch uses only the status it already has.
func settleAsides(prs map[string]*WatchedPR, now time.Time, watch bool) {
	for u, a := range LoadAsides() {
		p := prs[u]
		if p == nil || a.Set > now.UnixNano() {
			continue
		}
		if p.State == "merged" || p.State == "closed" {
			applyAside(u, a, asideObservation{ended: true})
			continue
		}
		if p.State != "open" || p.Head == "" || watch && !p.FullAt.Equal(now) || p.threadsCountable() && p.threadsUnknown {
			continue
		}
		copyPR := *p
		if !watch {
			copyPR.BlockedBy, copyPR.ClosedAfter = BlockedNow(u)
		}
		group, _ := copyPR.status()
		o := asideObservation{head: p.Head, statusKnown: !p.conflictsUnknown, ready: group == PRReady}
		if watch {
			owner, name, _ := strings.Cut(p.Repo, "/")
			data, err := ghCall("api", "graphql", "-f", "query="+asideQuery, "-F", "owner="+owner, "-F", "name="+name, "-F", "number="+strconv.Itoa(p.Number))
			if err != nil {
				continue
			}
			o.activity.complete = true
			o.activity.observe(data, p.Head, threadSelves)
			if !o.activity.complete {
				continue
			}
		}
		applyAside(u, a, o)
	}
}

// Reuse fresh lookups, including PRs outside the watched owners. Never
// infer readiness from a search row or a cached fallback.
func observeAsideLookups(infos map[string]PRInfo, now time.Time) {
	for u, a := range LoadAsides() {
		p, ok := infos[u]
		if !ok || a.Set > now.UnixNano() {
			continue
		}
		if p.State == "MERGED" || p.State == "CLOSED" {
			applyAside(u, a, asideObservation{ended: true})
			continue
		}
		if p.State != "OPEN" || p.ThreadsUnread || p.MergeState == "" || p.MergeState == "UNKNOWN" {
			continue
		}
		p.BlockedBy, p.ClosedAfter = BlockedNow(u)
		group, _ := p.Status()
		applyAside(u, a, asideObservation{head: p.MergeHead(), statusKnown: true, ready: group == PRReady})
	}
}

const asideQuery = `query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name){pullRequest(number:$number){
 headRefOid comments(last:100){totalCount nodes{createdAt author{login __typename}}}
 reviews(last:100){totalCount nodes{state submittedAt author{login __typename}}}
 reviewThreads(last:100){totalCount nodes{comments(last:20){totalCount nodes{createdAt author{login __typename}}}}}
}}}`

// Activity uses only author identity and time. Never infer a human from a
// missing author type, or use an edited comment's updatedAt.
type activityAuthor struct {
	Login string
	Type  string `json:"__typename"`
}
type activityNode struct {
	Author                        *activityAuthor
	CreatedAt, SubmittedAt, State string
}
type activityList struct {
	TotalCount *int
	Nodes      []activityNode
}
type activityRead struct {
	failed   bool
	latest   int64
	complete bool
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
					HeadRefOID        string
					Comments, Reviews activityList
					ReviewThreads     struct {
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
	if ts.Nodes == nil || ts.TotalCount == nil || min(prPageMax, *ts.TotalCount) != len(ts.Nodes) {
		a.complete = false
	}
	a.add(p.Comments, ops, false, prPageMax)
	a.add(p.Reviews, ops, true, prPageMax)
	replyLimit := 20
	if r.Data.Viewer.Login != "" { // the PR page reads a larger window
		replyLimit = 50
	}
	for _, t := range ts.Nodes {
		a.add(t.Comments, ops, false, replyLimit)
	}
}

// ObserveAsidePage handles an explicit read between watcher passes. A page
// knows its head and activity, but cannot decide merge readiness.
func ObserveAsidePage(p PRPage, old Aside) (Asides, error) {
	if p.Incomplete || !p.HumanKnown || old.Set == 0 || p.Fetched.UnixNano() < old.Set || p.Head == "" {
		return nil, nil
	}
	return observeAside(p.URL, old, asideObservation{head: p.Head, activity: activityRead{complete: true, latest: p.Human}})
}
