package github

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestActionsForHead(t *testing.T) {
	old := RunGH
	t.Cleanup(func() { RunGH = old })
	head := strings.Repeat("a", 40)
	RunGH = func(args ...string) ([]byte, error) {
		p := args[1]
		switch {
		case strings.Contains(p, "actions/runs?head_sha="+head):
			return []byte(`{"workflow_runs":[{"id":18,"name":"CI"}]}`), nil
		case strings.Contains(p, "/runs/18/jobs?"):
			return []byte(`{"jobs":[{"id":11,"name":"passed","conclusion":"success"},{"id":12,"name":"build","status":"in_progress"}]}`), nil
		case strings.Contains(p, head+"/check-runs?"):
			return []byte(`{"check_runs":[{"app":{"slug":"github-actions"}},{"name":"external","conclusion":"failure","details_url":"https://example.org/check"}]}`), nil
		case strings.Contains(p, head+"/status?"):
			return []byte(`{"statuses":[{"state":"pending","context":"third party","target_url":"javascript:alert(1)"}]}`), nil
		}
		t.Fatal(p)
		return nil, nil
	}
	jobs, err := ActionJobs(context.Background(), "https://github.com/o/r/pull/1", head)
	if err != nil || len(jobs) != 4 || jobs[0].Name != "external" || jobs[0].ID != 0 || jobs[1].Workflow != "CI" || jobs[2].URL != "" || jobs[3].ID != 11 {
		t.Fatal(jobs, err)
	}
}

func TestActionLog(t *testing.T) {
	old := RunGH
	t.Cleanup(func() { RunGH = old })
	const pr = "https://github.com/o/r/pull/1"
	for _, tc := range []struct {
		meta, note string
		fetch      bool
	}{
		{`{"status":"in_progress"}`, "when this job ends", false},
		{`{"status":"completed","conclusion":"skipped"}`, "Skipped", false},
		{`{"status":"completed","conclusion":"success"}`, "expired", true},
	} {
		RunGH = func(...string) ([]byte, error) { return []byte(tc.meta), nil }
		fetched := false
		_, log, err := readJob(context.Background(), pr, 17, func(args ...string) ([]byte, error) {
			fetched = true
			if !strings.Contains(strings.Join(args, " "), "Range: bytes=-2097152") {
				t.Fatal(args)
			}
			return []byte("HTTP/2 404 Not Found\r\n\r\nBlobNotFound"), errors.New("404")
		})
		if err != nil || fetched != tc.fetch || !strings.Contains(log.Note, tc.note) {
			t.Fatal(log, err)
		}
	}
}
func TestActionSplit(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	steps := []ActionStep{{Start: start, End: start.Add(time.Second)}, {Start: start.Add(3 * time.Second), End: start.Add(5 * time.Second)}}
	data := []byte("2026-01-01T00:00:00.124Z one\n2026-01-01T00:00:03.987Z \x1b[31mtwo\x1b[0m")
	got := splitJobLog(data, steps, false)
	if got.Whole || len(got.Blocks) != 2 || !strings.HasSuffix(got.Blocks[1][0], " two") {
		t.Fatal(got)
	}
	steps[0].End = steps[1].Start
	if !splitJobLog(data, steps, false).Whole {
		t.Error("ambiguous boundary")
	}
	tail := splitJobLog([]byte(strings.Repeat("x", logLimit)+"\nlast"), nil, false)
	if !tail.Whole || tail.Note == "" || tail.Blocks[0][0] != "last" {
		t.Error("missing suffix")
	}
}
