package github

import (
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// FailedJob is a failed check run or commit status, with a web link when available.
type FailedJob struct {
	Name, URL string
	Optional  bool
}

func jobURL(raw string) string {
	if raw == "" || transcript.CleanText(raw) != raw || strings.IndexFunc(raw, unicode.IsSpace) >= 0 {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	return raw
}

func keepJob(dst *map[string]string, name string, addresses ...string) {
	name = transcript.CleanText(name)
	for _, raw := range addresses {
		if u := jobURL(raw); u != "" {
			if *dst == nil {
				*dst = map[string]string{}
			}
			(*dst)[name] = u
			return
		}
	}
}

// FailedJobs uses one snapshot for names and addresses, including after a head change.
func (p PRInfo) FailedJobs() []FailedJob {
	if p.State != "OPEN" {
		return nil
	}
	names, links := p.Failing, p.JobURLs
	var optional []string
	if w := p.Watched; w != nil {
		names, links, optional = w.Failing, w.JobURLs, w.Optional
	} else if p.MergeState == "UNSTABLE" {
		optional = names
	}
	var jobs []FailedJob
	for _, name := range names {
		jobs = append(jobs, FailedJob{transcript.CleanText(name), jobURL(links[name]), slices.Contains(optional, name)})
	}
	slices.SortStableFunc(jobs, func(a, b FailedJob) int {
		if a.Optional == b.Optional {
			return 0
		}
		if a.Optional {
			return 1
		}
		return -1
	})
	return jobs
}
