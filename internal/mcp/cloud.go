package mcp

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Cloud sessions (ccs launch --cloud) in ccs sessions, list_sessions and
// session_triage: kind cloud, from cloud-sessions.json. Nothing on this
// machine says how one is doing, so each is listed for cloudShowFor after it
// started, with its address and the PRs ccs watch credits to it, and its
// status is only "cloud".

// cloudShowFor is how long after it started a cloud session is listed.
const cloudShowFor = 7 * 24 * time.Hour

// KindCloud is a cloud session's kind in every row.
const KindCloud = "cloud"

// cloudSessions is the cloud sessions to list at now, newest first.
func cloudSessions(now time.Time) []sessions.CloudSession {
	all := sessions.LoadCloud().Shown().Sessions
	out := slices.DeleteFunc(slices.Clone(all), func(s sessions.CloudSession) bool { return now.Sub(s.Started) > cloudShowFor })
	slices.SortFunc(out, func(a, b sessions.CloudSession) int { return b.Started.Compare(a.Started) })
	return out
}

// cloudPRs is the PRs ccs watch's state says each cloud session opened, by
// its id, and which of them are open. Empty with no state.
func cloudPRs() (all map[string][]string, open map[string]bool) {
	all, open = map[string][]string{}, map[string]bool{}
	st, ok := github.LoadPRWatchState()
	if !ok {
		return all, open
	}
	for u, p := range st.PRs {
		if p.Origin != github.OriginCloud || p.OpenedBy == nil {
			continue
		}
		all[p.OpenedBy.Session] = append(all[p.OpenedBy.Session], u)
		if p.State == "open" {
			open[u] = true
		}
	}
	for _, v := range all {
		slices.Sort(v)
	}
	return all, open
}

// cloudRows is a SessionRow for each cloud session to list, under parent
// when it's given.
func cloudRows(parent string, now time.Time) []SessionRow {
	list := cloudSessions(now)
	if len(list) == 0 {
		return nil
	}
	prs, open := cloudPRs()
	var rows []SessionRow
	for _, s := range list {
		if parent != "" && s.Parent != parent {
			continue
		}
		r := SessionRow{Name: s.Name, Session: s.ID, Kind: KindCloud, Cwd: s.Cwd, Parent: s.Parent, Status: KindCloud,
			Since: s.Started.UTC().Format(time.RFC3339), URL: s.URL, Repo: s.Repo, PRs: prs[s.ID],
			Account: sessions.Account{Agent: KindCloud, Name: "unknown"}}
		for _, u := range r.PRs {
			if open[u] {
				r.OpenPRs = append(r.OpenPRs, u)
			}
		}
		rows = append(rows, r)
	}
	return rows
}

// withCloudRows adds cloudRows to rows, in SessionRows' order (after the
// running sessions: a cloud session's state isn't known).
func withCloudRows(rows []SessionRow, now time.Time) []SessionRow {
	add := cloudRows("", now)
	if len(add) == 0 {
		return rows
	}
	rows = append(rows, add...)
	sortSessionRows(rows, now)
	return rows
}

// cloudState is a cloud row's state in words.
func (r SessionRow) cloudState(now time.Time) string {
	return "cloud, launched " + transcript.FormatAgo(r.Since, now) + " (its state isn't known on this machine)"
}

// cloudText is a cloud row as ccs sessions prints it.
func cloudText(r SessionRow, now time.Time) string {
	var b strings.Builder
	under := ""
	if r.Parent != "" {
		under = " · under " + r.Parent
	}
	fmt.Fprintf(&b, "%s · %s%s\n  %s\n", r.Name, r.cloudState(now), under, strings.Join(slices.DeleteFunc([]string{r.URL, r.Repo, r.Cwd}, func(x string) bool { return x == "" }), " · "))
	for _, d := range r.details(now) {
		b.WriteString("  " + d + "\n")
	}
	return b.String()
}

// cloudList is list_sessions' section for the cloud sessions (under parent
// when given), "" when there are none.
func cloudList(parent string, now time.Time) string {
	rows := cloudRows(parent, now)
	if len(rows) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Cloud sessions (kind cloud, on claude.ai; their state isn't known here, so follow their address or PRs):\n")
	for _, r := range rows {
		kind := "cloud"
		if r.Repo != "" {
			kind += ", " + r.Repo
		}
		fmt.Fprintf(&b, "- %s (%s): launched %s\n  %s\n", r.Name, kind, transcript.FormatAgo(r.Since, now), r.URL)
		if r.Parent != "" {
			fmt.Fprintf(&b, "  parent: %s\n", r.Parent)
		}
		for _, u := range r.PRs {
			fmt.Fprintf(&b, "  PR %s\n", github.PRName(u))
		}
	}
	return b.String() + "\n"
}

// withCloudTriage adds a row for each cloud session to the triage, as
// waiting_on_external: it runs on claude.ai, where only its address or its
// PRs say how it's doing.
func withCloudTriage(rows []TriageRow, now time.Time) []TriageRow {
	add := cloudRows("", now)
	if len(add) == 0 {
		return rows
	}
	for _, r := range add {
		started, _ := time.Parse(time.RFC3339, r.Since)
		d := max(now.Sub(started), 0)
		t := TriageRow{Name: r.Name, Session: r.Session, Kind: KindCloud, Parent: r.Parent, Cwd: r.Cwd, URL: r.URL, Status: KindCloud,
			Bucket: BucketWaitingOnExternal, Idle: shortAgo(d), IdleSeconds: int64(d.Seconds()), IdleSince: r.Since,
			Reason: "a cloud session on claude.ai (" + r.URL + "): its state isn't known on this machine; follow its PRs, which its parent owns"}
		rows = append(rows, t)
	}
	sort.SliceStable(rows, func(i, j int) bool { return bucketOrder[rows[i].Bucket] < bucketOrder[rows[j].Bucket] })
	return rows
}
