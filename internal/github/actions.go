package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/transcript"
)

type ActionStep struct {
	Name, Status, Conclusion string
	Start                    time.Time `json:"started_at"`
	End                      time.Time `json:"completed_at"`
}

func (s ActionStep) State() string {
	if s.Conclusion != "" {
		return s.Conclusion
	}
	return s.Status
}
func (s ActionStep) Rank() int {
	switch s.State() {
	case "failure", "failed", "error", "timed_out", "action_required":
		return 0
	case "pending", "queued", "waiting", "in_progress", "requested":
		return 1
	}
	return 2
}

type ActionJob struct {
	ActionStep
	ID       int64
	URL      string `json:"html_url"`
	Workflow string `json:"workflow_name"`
	Steps    []ActionStep
}

func actionName(s string) string { return strings.Join(strings.Fields(transcript.CleanText(s)), " ") }
func (j *ActionJob) clean() {
	j.URL = jobURL(j.URL)
	j.Status = actionName(j.Status)
	j.Conclusion = actionName(j.Conclusion)
	j.Name = actionName(j.Name)
	j.Workflow = actionName(j.Workflow)
	for i := range j.Steps {
		s := &j.Steps[i]
		s.Name = actionName(s.Name)
		s.Status = actionName(s.Status)
		s.Conclusion = actionName(s.Conclusion)
	}
}

// Metadata alone goes through the shared ETag cache.
func ActionJobs(ctx context.Context, pr, head string) ([]ActionJob, error) {
	repo := "repos/" + RepoOf(pr)
	if repo == "repos/" || len(head) != 40 || strings.Trim(head, "0123456789abcdefABCDEF") != "" {
		return nil, errors.New("missing PR head")
	}
	read := func(v any, path string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return ghJSON(v, path)
	}
	var jobs []ActionJob
	for page := 1; ; page++ {
		var runs struct {
			Runs []struct {
				ID                       int64
				Name, Status, Conclusion string
				URL                      string `json:"html_url"`
			} `json:"workflow_runs"`
		}
		if err := read(&runs, fmt.Sprintf("%s/actions/runs?head_sha=%s&per_page=100&page=%d", repo, head, page)); err != nil {
			return nil, err
		}
		for _, r := range runs.Runs {
			for n := 1; ; n++ {
				var list struct{ Jobs []ActionJob }
				if err := read(&list, fmt.Sprintf("%s/actions/runs/%d/jobs?per_page=100&page=%d", repo, r.ID, n)); err != nil {
					return nil, err
				}
				if n == 1 && len(list.Jobs) == 0 {
					jobs = append(jobs, ActionJob{ActionStep: ActionStep{Name: r.Name, Status: r.Status, Conclusion: r.Conclusion}, URL: r.URL})
				}
				for _, j := range list.Jobs {
					j.Workflow = r.Name
					jobs = append(jobs, j)
				}
				if len(list.Jobs) < 100 {
					break
				}
			}
		}
		if len(runs.Runs) < 100 {
			break
		}
	}
	for n := 1; ; n++ {
		var checks struct {
			Checks []struct {
				ActionStep
				Details string `json:"details_url"`
				App     struct{ Slug string }
			} `json:"check_runs"`
		}
		if err := read(&checks, fmt.Sprintf("%s/commits/%s/check-runs?per_page=100&page=%d", repo, head, n)); err != nil {
			return nil, err
		}
		for _, c := range checks.Checks {
			if c.App.Slug != "github-actions" {
				jobs = append(jobs, ActionJob{ActionStep: c.ActionStep, URL: c.Details})
			}
		}
		if len(checks.Checks) < 100 {
			break
		}
	}
	for n := 1; ; n++ {
		var states struct {
			Statuses []struct {
				Context, State string
				Target         string `json:"target_url"`
			}
		}
		if err := read(&states, fmt.Sprintf("%s/commits/%s/status?per_page=100&page=%d", repo, head, n)); err != nil {
			return nil, err
		}
		for _, c := range states.Statuses {
			jobs = append(jobs, ActionJob{ActionStep: ActionStep{Name: c.Context, Status: c.State}, URL: c.Target})
		}
		if len(states.Statuses) < 100 {
			break
		}
	}
	for i := range jobs {
		jobs[i].clean()
	}
	slices.SortStableFunc(jobs, func(a, b ActionJob) int { return a.Rank() - b.Rank() })
	return jobs, nil
}

const logLimit = 2 << 20

// Request a suffix even on the redirect. Stop a server ignoring Range
// before it can stream an unlimited log into gh's output.
func logGH(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ghContext(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", args...)
	r, e := cmd.StdoutPipe()
	if e != nil {
		return nil, e
	}
	if e = cmd.Start(); e != nil {
		return nil, e
	}
	data, e := io.ReadAll(io.LimitReader(r, logLimit+65537))
	if len(data) > logLimit+65536 {
		cancel()
		cmd.Wait()
		return nil, errors.New("range unsupported")
	}
	err := cmd.Wait()
	if e != nil {
		return nil, e
	}
	return data, err
}

type JobLog struct {
	Blocks [][]string
	Note   string
	Whole  bool
}

func ReadJob(ctx context.Context, pr string, id int64) (ActionJob, JobLog, error) {
	return readJob(ctx, pr, id, logGH)
}
func readJob(ctx context.Context, pr string, id int64, download func(...string) ([]byte, error)) (ActionJob, JobLog, error) {
	var j ActionJob
	path := fmt.Sprintf("repos/%s/actions/jobs/%d", RepoOf(pr), id)
	if ctx.Err() != nil {
		return j, JobLog{}, ctx.Err()
	}
	if err := ghJSON(&j, path); err != nil {
		return j, JobLog{}, err
	}
	j.clean()
	if j.Status != "completed" {
		return j, JobLog{Note: "the log appears when this job ends"}, nil
	}
	if j.Conclusion == "skipped" {
		return j, JobLog{Note: "Skipped · no log"}, nil
	}
	if ctx.Err() != nil {
		return j, JobLog{}, ctx.Err()
	}
	data, err := ghWith(download, "api", path+"/logs", "-i", "-H", fmt.Sprintf("Range: bytes=-%d", logLimit))
	status, _, body := splitHTTP(data)
	if status == 404 || status == 410 {
		return j, JobLog{Note: "Log expired or unavailable"}, nil
	}
	if err != nil {
		return j, JobLog{}, err
	}
	return j, splitJobLog(body, j.Steps, status == 206 && !strings.Contains(strings.ToLower(string(data[:len(data)-len(body)])), "content-range: bytes 0-")), nil
}

// Only use non-overlapping, unambiguous time intervals. GitHub often
// reports whole seconds, so adjacent steps can share a boundary.
func splitJobLog(body []byte, steps []ActionStep, cut bool) JobLog {
	if len(body) > logLimit {
		cut = true
		body = body[len(body)-logLimit:]
	}
	var note string
	if cut {
		note = "Log cut · showing the end"
	}
	raw := strings.TrimSuffix(transcript.CleanText(string(body)), "\n")
	if cut && strings.Contains(raw, "\n") {
		_, raw, _ = strings.Cut(raw, "\n")
	}
	// Bound individual rows too, so one generated line cannot dominate a browser frame.
	lines := strings.Split(raw, "\n")
	if len(lines) > 50000 {
		lines = lines[len(lines)-50000:]
		note = "Log cut · showing the end"
	}
	for i, line := range lines {
		if len(line) > 4096 {
			lines[i] = "…" + strings.ToValidUTF8(line[len(line)-4096:], "�")
			note = "Log cut · showing the end"
		}
	}
	whole := JobLog{[][]string{lines}, note, true}
	blocks := make([][]string, len(steps))
	i := 0
	for n, line := range lines {
		if line == "" {
			continue
		}
		stamp, _, _ := strings.Cut(strings.TrimPrefix(line, "\ufeff"), " ")
		t, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			return whole
		}
		for i < len(steps) && (steps[i].Conclusion == "skipped" || !t.Before(steps[i].End.Add(time.Second))) {
			i++
		}
		if i >= len(steps) || t.Before(steps[i].Start) || steps[i].Start.IsZero() {
			return whole
		}
		if i+1 < len(steps) && !steps[i+1].Start.IsZero() && !t.Before(steps[i+1].Start) {
			return whole
		}
		blocks[i] = append(blocks[i], lines[n])
	}
	return JobLog{blocks, note, false}
}
