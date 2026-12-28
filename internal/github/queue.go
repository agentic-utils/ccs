package github

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// Whether GitHub would merge a PR now, and where it stands in its base's
// merge queue. Only GraphQL says, so both PR readers ask for queueFields in
// a query they make anyway: the watcher with the review threads
// (unresolvedThreads), the list in its batch lookup (queryPRs).

// ReviewNotRequired is WatchedPR.Review when nobody has reviewed it and
// GitHub says its base requires no review: nothing waits on a reviewer.
const ReviewNotRequired = "not_required"

const (
	// QueuedToMerge is the status of a PR in a merge queue: GitHub merges it
	// by itself, or drops it from the queue.
	QueuedToMerge = "queued to merge"
	// SetToAutoMerge is the status of a PR that is ready with auto-merge on:
	// GitHub merges it by itself, so nobody's go is needed.
	SetToAutoMerge = "set to auto-merge"
	// QueueStuck is the status of one the queue holds but can't merge, as
	// when it conflicts with a PR ahead of it.
	QueueStuck = "the merge queue can't merge it"
	// LeftQueue starts the status of one the queue dropped, with nothing
	// pushed since; the reason follows.
	LeftQueue = "removed from the merge queue"
)

// queueFields is what ghQueue reads of a pull request. The timeline's last
// item among these is a removal only while nothing was pushed, and it wasn't
// queued again, since.
const queueFields = "mergeStateStatus isInMergeQueue isMergeQueueEnabled mergeQueueEntry{state} timelineItems(last:1,itemTypes:[ADDED_TO_MERGE_QUEUE_EVENT,REMOVED_FROM_MERGE_QUEUE_EVENT,PULL_REQUEST_COMMIT,HEAD_REF_FORCE_PUSHED_EVENT]){nodes{__typename ...on RemovedFromMergeQueueEvent{reason}}}"

// ghQueue is GitHub's answer to queueFields.
type ghQueue struct {
	MergeStateStatus                    string
	IsInMergeQueue, IsMergeQueueEnabled bool
	MergeQueueEntry                     *struct{ State string }
	TimelineItems                       struct {
		Nodes []struct {
			Typename string `json:"__typename"`
			Reason   string
		}
	}
}

// stuck: it's in the queue, which can't merge it.
func (q ghQueue) stuck() bool {
	return q.IsInMergeQueue && q.MergeQueueEntry != nil && q.MergeQueueEntry.State == "UNMERGEABLE"
}

// dequeued is why the queue dropped it, "" when it didn't: also when it was
// merged, or someone took it out, which is no fault of the PR's.
func (q ghQueue) dequeued() string {
	n := q.TimelineItems.Nodes
	if q.IsInMergeQueue || len(n) == 0 || n[len(n)-1].Typename != "RemovedFromMergeQueueEvent" {
		return ""
	}
	why := strings.ToLower(transcript.CleanText(n[len(n)-1].Reason))
	switch why {
	case "":
		return "no reason given"
	case "merged", "merge", "already_merged", "manual", "queue_cleared":
		return ""
	}
	return strings.ReplaceAll(why, "_", " ")
}

// takeQueue keeps GitHub's answer on p.
func (p *WatchedPR) takeQueue(q ghQueue) {
	p.MergeState = transcript.CleanText(q.MergeStateStatus)
	p.HasQueue, p.Queued, p.QueueStuck, p.Dequeued = q.IsMergeQueueEnabled, q.IsInMergeQueue, q.stuck(), q.dequeued()
	p.queueUnknown = false
}

// keepQueue is takeQueue when GitHub wasn't asked this pass: what o, the
// last record, says, while it is still about the same green commit. A push
// takes a PR out of its queue.
func (p *WatchedPR) keepQueue(o *WatchedPR) {
	p.HasQueue = o.HasQueue
	if p.Head == o.Head && p.threadsCountable() {
		p.MergeState, p.Queued, p.QueueStuck, p.Dequeued = o.MergeState, o.Queued, o.QueueStuck, o.Dequeued
		return
	}
	p.MergeState, p.Queued, p.QueueStuck, p.Dequeued = "", false, false, ""
}

// mergeable: GitHub would merge it now.
func (p *WatchedPR) mergeable() bool {
	return p.MergeState == "CLEAN" || p.MergeState == "HAS_HOOKS" || p.MergeState == "UNSTABLE"
}

// PRsNow is where each of urls stands on GitHub now: "merged", "closed",
// QueuedToMerge, SetToAutoMerge, or "open" for one GitHub won't merge by
// itself, in one query for every PRBatch of them. Only GraphQL says a PR is
// queued: joining a queue turns its auto-merge off. One GitHub doesn't
// answer for is left out.
func PRsNow(urls []string) map[string]string {
	urls = slices.DeleteFunc(slices.Clone(urls), func(u string) bool { return !transcript.PRURL.MatchString(u) })
	now := map[string]string{}
	for batch := range slices.Chunk(urls, PRBatch) {
		var q strings.Builder
		q.WriteString("query{")
		for i, u := range batch {
			m := transcript.PRURL.FindStringSubmatch(u)
			fmt.Fprintf(&q, "p%d:repository(owner:%q,name:%q){pullRequest(number:%s){state isInMergeQueue mergeQueueEntry{state} autoMergeRequest{enabledAt}}} ", i, m[1], m[2], m[3])
		}
		q.WriteString("}")
		out, err := ghCall("api", "graphql", "-f", "query="+q.String()) // gh fails over one PR it can't find, with the rest answered
		var resp struct {
			Data map[string]*struct {
				PullRequest *struct {
					ghQueue
					State            string
					AutoMergeRequest *struct{ EnabledAt string }
				}
			}
		}
		if jsonErr := json.Unmarshal(out, &resp); jsonErr != nil {
			logUnlessOut(cmp.Or(err, jsonErr), "where %d PRs stand now: %v", len(batch), cmp.Or(err, jsonErr))
			continue
		}
		for i, u := range batch {
			r := resp.Data[fmt.Sprintf("p%d", i)]
			if r == nil || r.PullRequest == nil {
				continue
			}
			switch p := r.PullRequest; {
			case p.State == "MERGED":
				now[u] = "merged"
			case p.State == "CLOSED":
				now[u] = "closed"
			case p.IsInMergeQueue && !p.stuck():
				now[u] = QueuedToMerge
			case p.AutoMergeRequest != nil:
				now[u] = SetToAutoMerge
			case p.State == "OPEN":
				now[u] = "open"
			}
		}
	}
	return now
}

// queueChanges: how it stands with GitHub can change without its updatedAt
// moving, so a settled PR (prSettled) is asked about too: joining or leaving
// a merge queue doesn't move it, nor does GitHub finishing its sums.
func (p *WatchedPR) queueChanges() bool {
	held := p.Review == "approved" && slices.Contains([]string{"BLOCKED", "BEHIND", "DIRTY"}, p.MergeState)
	return p.State == "open" && p.threadsCountable() && (p.HasQueue || held || p.Review == ReviewNotRequired && !p.mergeable())
}

// refreshQueues asks GitHub how the PRs that queueChanges says could have
// moved stand now: one query for every PRBatch of them, none when there are
// none. One it doesn't answer for keeps what was known.
func refreshQueues(prs []*WatchedPR) {
	var ask []*WatchedPR
	for _, p := range prs {
		if p.queueChanges() && transcript.PRURL.MatchString(p.URL) {
			ask = append(ask, p)
		}
	}
	for len(ask) > 0 {
		batch := ask[:min(len(ask), PRBatch)]
		ask = ask[len(batch):]
		var q strings.Builder
		q.WriteString("query{")
		for i, p := range batch {
			m := transcript.PRURL.FindStringSubmatch(p.URL)
			fmt.Fprintf(&q, "p%d:repository(owner:%q,name:%q){pullRequest(number:%s){%s}} ", i, m[1], m[2], m[3], queueFields)
		}
		q.WriteString("}")
		out, err := ghCall("api", "graphql", "-f", "query="+q.String())
		var resp struct {
			Data map[string]*struct{ PullRequest *ghQueue }
		}
		if err == nil {
			err = json.Unmarshal(out, &resp)
		}
		if err != nil {
			logUnlessOut(err, "pr watch: merge queues of %d PRs: %v", len(batch), err)
			return
		}
		for i, p := range batch {
			if r := resp.Data[fmt.Sprintf("p%d", i)]; r != nil && r.PullRequest != nil {
				p.takeQueue(*r.PullRequest)
			}
		}
	}
}
