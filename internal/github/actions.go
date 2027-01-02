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
const logProbe = 64 << 10

// Stop a server ignoring Range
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
	Blocks      [][]string
	Note        string
	Whole       bool
	FailureLine int // one-based position in the retained log, zero if unknown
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
	// The Actions blob store ignores suffix ranges. Ask for a small prefix
	// first, then only the missing bytes or the last logLimit bytes.
	var prefix []byte
	offset, total := 0, 0
	for {
		if err := ctx.Err(); err != nil {
			return j, JobLog{}, err
		}
		span := fmt.Sprintf("0-%d", logProbe-1)
		if offset > 0 {
			span = fmt.Sprintf("%d-", offset)
		}
		data, err := ghWith(download, "api", path+"/logs", "-i", "-H", "Range: bytes="+span)
		status, _, body := splitHTTP(data)
		if status == 404 || status == 410 {
			return j, JobLog{Note: "Log expired or unavailable"}, nil
		}
		if err != nil {
			return j, JobLog{}, err
		}
		if status == 200 {
			return j, splitJobLog(body, j.Steps, false), nil
		}
		start, end, size := logRange(data[:len(data)-len(body)])
		if status != 206 || start != offset || end-start+1 != len(body) || size <= end || end < start || total != 0 && size != total {
			return j, JobLog{}, errors.New("unexpected job log range")
		}
		if end == size-1 {
			return j, splitJobLog(append(prefix, body...), j.Steps, size > logLimit), nil
		}
		if offset != 0 {
			return j, JobLog{}, errors.New("incomplete job log")
		}
		total = size
		if size > logLimit {
			offset = size - logLimit
		} else {
			prefix = body
			offset = end + 1
		}
	}
}

func logRange(header []byte) (int, int, int) {
	for _, line := range strings.Split(string(header), "\n") {
		key, value, _ := strings.Cut(line, ":")
		if strings.EqualFold(key, "Content-Range") {
			var start, end, size int
			if n, err := fmt.Sscanf(strings.TrimSpace(value), "bytes %d-%d/%d", &start, &end, &size); err == nil && n == 3 {
				return start, end, size
			}
		}
	}
	return -1, -1, -1
}

// Timestamps on steps have second precision. At shared boundaries keep
// the open step until the runner marks the next one. Nested Run groups
// inside a composite action must never advance past the time window.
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
	blocks := make([][]string, len(steps))
	var failed ActionStep
	for _, s := range steps {
		if s.Rank() == 0 {
			failed = s
		}
	}
	current, marker, last := 0, 0, 0
	whole := len(steps) == 0
	cleanup := false
	for n, line := range lines {
		if strings.Contains(line, "##[error]") {
			marker = n + 1
		}
		stamp, text, _ := strings.Cut(strings.TrimPrefix(line, "\ufeff"), " ")
		t, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			// A runner message can contain embedded newlines. Only
			// attach continuations after a timestamp has established a step.
			if current >= len(blocks) || len(blocks[current]) == 0 {
				whole = true
			}
			if !whole {
				blocks[current] = append(blocks[current], line)
			}
			continue
		}
		sec := t.Truncate(time.Second)
		if !sec.Before(failed.End) && (strings.HasPrefix(text, "Post job cleanup.") || strings.HasPrefix(text, "Cleaning up orphan processes")) {
			cleanup = true
		}
		if !cleanup && !failed.End.IsZero() && !sec.Before(failed.Start) && !sec.After(failed.End) {
			last = n + 1
		}
		if whole {
			continue
		}
		for current < len(steps) && (steps[current].Conclusion == "skipped" || sec.After(steps[current].End)) {
			current++
		}
		if current >= len(steps) || steps[current].Start.IsZero() {
			whole = true
			continue
		}
		next := current + 1
		for next < len(steps) && steps[next].Conclusion == "skipped" {
			next++
		}
		if next < len(steps) && sec.Equal(steps[next].Start) && stepBoundary(text, steps[next].Name) {
			current = next
		}
		if sec.Before(steps[current].Start) && steps[current].Start.Sub(sec) > time.Second {
			whole = true
			continue
		}
		blocks[current] = append(blocks[current], line)
	}
	if marker == 0 {
		marker = last
		if !whole && !failed.End.IsZero() {
			n := 0
			for i, b := range blocks {
				n += len(b)
				if steps[i].Rank() == 0 && len(b) > 0 {
					marker = n
				}
			}
		}
	}
	if whole {
		blocks = [][]string{lines}
	}
	return JobLog{Blocks: blocks, Note: note, Whole: whole, FailureLine: marker}
}

func stepBoundary(text, name string) bool {
	switch {
	case name == "Complete job":
		return strings.HasPrefix(text, "Cleaning up orphan processes")
	case strings.HasPrefix(name, "Post "):
		return strings.HasPrefix(text, "Post job cleanup.")
	default:
		return strings.HasPrefix(text, "##[group]Run ") || strings.HasPrefix(text, "##[group]"+name)
	}
}
