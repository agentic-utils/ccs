package github

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Keep explicit reads out of discovery, opener claims, nudges and streams.
type subscriptionSnapshot struct {
	Last  *WatchedPR
	Since time.Time
	Seen  map[int64]bool
}

var subscribedURL = regexp.MustCompile(`^https://github\.com/([a-z0-9-]+/[a-z0-9_.-]+)/pull/([1-9][0-9]{0,9})$`)

func subscribedTargets(dir string, now time.Time) map[string]time.Time {
	targets := map[string]time.Time{}
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		name := f.Name()
		if !strings.HasPrefix(name, "events-") || !strings.HasSuffix(name, ".json") || !transcript.CodexThreadID.MatchString(strings.TrimSuffix(strings.TrimPrefix(name, "events-"), ".json")) || !f.Type().IsRegular() {
			continue
		}
		var book struct {
			Renewed time.Time
			Subs    []struct {
				Target string
				Since  time.Time
			}
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || json.Unmarshal(data, &book) != nil || now.Sub(book.Renewed) > 72*time.Hour {
			continue
		}
		for _, s := range book.Subs {
			if !subscribedURL.MatchString(s.Target) || strings.Contains(s.Target, "/../") || strings.Contains(s.Target, "/./") || s.Since.IsZero() {
				continue
			}
			if old, ok := targets[s.Target]; !ok || s.Since.Before(old) {
				targets[s.Target] = s.Since
			}
		}
	}
	return targets
}

type issueReply struct {
	ID      int64
	Created time.Time `json:"created_at"`
}

func pollSubscriptions(next *PRWatchState, now time.Time) []any {
	targets := subscribedTargets(filepath.Dir(state.SettingsPath), now)
	known := map[string]*WatchedPR{}
	for url, p := range next.PRs {
		known[strings.ToLower(url)] = p
	}
	fresh := map[string]subscriptionSnapshot{}
	var events []any
	for url, start := range targets {
		m := subscribedURL.FindStringSubmatch(url)
		number, err := strconv.Atoi(m[2])
		if err != nil {
			continue
		}
		prev := next.Subscriptions[url]
		if prev.Since.IsZero() {
			prev.Since = start.Truncate(time.Second)
			prev.Seen = map[int64]bool{}
		}
		if p := known[url]; p != nil {
			prev.Last = p
		} else {
			p, err := subscriptionRead(WatchedPR{URL: url, Repo: m[1], Number: number, State: "open"}, prev.Last, now)
			if err != nil {
				state.LogActivity("subscription %s: %v", url, err)
			} else {

				if prev.Last != nil {
					if p.threadsUnknown {
						p.Threads, p.Unanswered = prev.Last.Threads, prev.Last.Unanswered
					}
					if p.conflictsUnknown {
						p.Conflicts = prev.Last.Conflicts
					}
					subscriptionChanges(prev.Last, p, func(kind string) {
						events = append(events, map[string]any{"event": kind, "pr": url, "at": now.UTC(), "head": p.Head})
					})
				}
				prev.Last = p
			}
		}
		replies, err := ghPaged[issueReply](fmt.Sprintf("repos/%s/issues/%d/comments?since=%s", m[1], number, prev.Since.Add(-time.Second).UTC().Format(time.RFC3339)), "")
		if err != nil {
			state.LogActivity("subscription comments %s: %v", url, err)
		} else {
			// Keep a stable conditional URL until a new comment advances it.
			latest := prev.Since
			if prev.Seen == nil {
				prev.Seen = map[int64]bool{}
			}
			for _, r := range replies {
				if r.ID <= 0 || r.Created.Before(prev.Since) || prev.Seen[r.ID] {
					continue
				}
				events = append(events, map[string]any{"event": "issue_comment", "pr": url, "comment_id": r.ID, "at": r.Created})
				prev.Seen[r.ID] = true
				if r.Created.After(latest) {
					latest = r.Created
				}
			}
			if latest.After(prev.Since) {
				prev.Since = latest
				prev.Seen = map[int64]bool{}
				for _, r := range replies {
					if r.Created.Equal(latest) {
						prev.Seen[r.ID] = true
					}
				}
			}
		}
		fresh[url] = prev
	}
	next.Subscriptions = fresh
	return events
}

func subscriptionChanges(old, p *WatchedPR, emit func(string)) {
	if old.State != p.State && p.State != "open" {
		emit(p.State)
	}
	if p.State != "open" {
		return
	}
	if old.Head != p.Head || old.Checks != p.Checks {
		switch p.Checks {
		case "success":
			emit("checks_passed")
		case "failing":
			emit("checks_failing")
		}
	}
	if old.Review != p.Review && (p.Review == "approved" || p.Review == "changes_requested") {
		emit(p.Review)
	}
	if !old.Conflicts && p.Conflicts {
		emit("conflicts")
	}
	if p.Threads != nil && (old.Threads == nil || *old.Threads != *p.Threads) {
		if *p.Threads > 0 {
			emit("threads_unresolved")
		} else if old.Threads != nil {
			emit("threads_resolved")
		}
	}
	if len(p.Unanswered) > 0 && !maps.Equal(old.Unanswered, p.Unanswered) {
		emit("threads_unanswered")
	}
}

func subscriptionRead(p WatchedPR, old *WatchedPR, now time.Time) (*WatchedPR, error) {
	if err := readPull(&p); err != nil {
		return nil, err
	}
	if p.pullState == "closed" {
		p.State = "closed"
		if p.MergedAt != "" {
			p.State = "merged"
		}
		return &p, nil
	}
	p.UpdatedAt = p.pullUpdatedAt
	if old != nil && old.Head == p.Head && prSettled(old, p, now, false) {
		return old, nil
	}
	p.FullAt = now
	p.ListedDraft = p.Draft
	if err := readChecks(&p); err != nil {
		return nil, err
	}
	p.threadsUnknown = true
	if err := readReviews(&p); err != nil {
		return nil, err
	}
	return &p, nil
}

// Obsolete requires positive evidence. Quick passes refresh PRs but retain
// the preceding full pass's subscription snapshots.
func (s PRWatchState) Obsolete(url, event, head string) bool {
	p := s.Subscriptions[strings.ToLower(url)].Last
	for key, current := range s.PRs {
		if current != nil && strings.EqualFold(key, url) {
			p = current
			break
		}
	}
	if p == nil {
		return false
	}
	if event == "merged" || event == "closed" {
		return p.State != "" && p.State != event
	}
	if p.State == "merged" || p.State == "closed" || (head != "" && p.Head != "" && head != p.Head) {
		return true
	}
	switch event {
	case "checks_passed":
		return p.Checks != "" && p.Checks != "success"
	case "checks_failing":
		return p.Checks != "" && p.Checks != "failing"
	}
	return false
}
