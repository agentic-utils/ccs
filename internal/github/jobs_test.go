package github

import "testing"

func TestJobLinks(t *testing.T) {
	var links map[string]string
	keepJob(&links, "lint", "javascript:alert(1)", "https://example.org/job")
	keepJob(&links, "unsafe", "https://example.org/\033]8;;bad", "file:///tmp/job")
	p := PRInfo{State: "OPEN", Watched: &WatchedPR{Failing: []string{"lint", "unsafe"}, Optional: []string{"lint"}, JobURLs: links}}
	got := p.FailedJobs()
	if len(got) != 2 || got[0].Name != "unsafe" || got[0].URL != "" || !got[1].Optional || got[1].URL != "https://example.org/job" {
		t.Fatal(got)
	}
}
