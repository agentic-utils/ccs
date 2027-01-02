package github

import (
	"context"
	"errors"
	"fmt"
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
			if !strings.Contains(strings.Join(args, " "), "Range: bytes=0-65535") {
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
	if splitJobLog(data, steps, false).Whole {
		t.Error("shared second should stay with current step")
	}
	tail := splitJobLog([]byte(strings.Repeat("x", logLimit)+"\nlast"), nil, false)
	if !tail.Whole || tail.Note == "" || tail.Blocks[0][0] != "last" {
		t.Error("missing suffix")
	}
}

func TestActionsSharedSeconds(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	step := func(name, result string, from, to time.Duration) ActionStep {
		return ActionStep{Name: name, Conclusion: result, Start: start.Add(from * time.Second), End: start.Add(to * time.Second)}
	}
	steps := []ActionStep{step("Setup", "success", 0, 3), step("Tests", "failure", 3, 7), step("Post Run setup", "success", 7, 7), step("Complete job", "success", 7, 7)}
	log := "2026-01-01T00:00:00.1Z ##[group]Run setup\n" +
		"2026-01-01T00:00:01.1Z ##[group]Run nested\nsecond cache directory\n" +
		"2026-01-01T00:00:03.2Z finishing setup\n" +
		"2026-01-01T00:00:03.3Z ##[group]Run test\n" +
		"2026-01-01T00:00:07.3Z ##[error]bad\n" +
		"2026-01-01T00:00:07.4Z test result\n" +
		"2026-01-01T00:00:07.5Z Post job cleanup.\n" +
		"2026-01-01T00:00:07.6Z cleaning\n" +
		"2026-01-01T00:00:07.7Z Cleaning up orphan processes"
	for _, fallback := range []bool{false, true} {
		for _, marked := range []bool{false, true} {
			raw, want := log, 6
			if fallback {
				raw = "no timestamp\n" + raw
				want++
			}
			if !marked {
				raw = strings.ReplaceAll(raw, "##[error]", "")
				want++
			}
			got := splitJobLog([]byte(raw), steps, false)
			if got.FailureLine != want || got.Whole != fallback || !fallback && (len(got.Blocks[0]) != 4 || len(got.Blocks[1]) != 3 || len(got.Blocks[2]) != 2) {
				t.Fatal(got)
			}
		}
	}
}

func TestActionsBoundedRanges(t *testing.T) {
	old := RunGH
	t.Cleanup(func() { RunGH = old })
	RunGH = func(...string) ([]byte, error) { return []byte(`{"status":"completed","conclusion":"failure"}`), nil }
	for _, size := range []int{1200, logProbe + 100, logLimit * 3} {
		calls := 0
		_, l, err := readJob(context.Background(), "https://github.com/o/r/pull/1", 17, func(args ...string) ([]byte, error) {
			start, end := 0, min(logProbe, size)
			want := "Range: bytes=0-65535"
			if calls > 0 {
				start, end = logProbe, size
				if size > logLimit {
					start = size - logLimit
				}
				want = fmt.Sprintf("Range: bytes=%d-", start)
			}
			calls++
			if calls > 2 || args[len(args)-1] != want {
				t.Fatal(args)
			}
			body := strings.Repeat("sample\n", (end-start)/7) + strings.Repeat("x", (end-start)%7)
			if end == size {
				body = body[:len(body)-5] + "final"
			}
			return []byte(fmt.Sprintf("HTTP/1.1 206 Partial Content\r\nContent-Range: bytes %d-%d/%d\r\n\r\n%s", start, end-1, size, body)), nil
		})
		if err != nil || !strings.HasSuffix(strings.Join(l.Blocks[0], "\n"), "final") || (size > logLimit) != (l.Note != "") {
			t.Fatal(err, size, l.Note)
		}
	}
}
