package tui

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/transcript"
	tea "github.com/charmbracelet/bubbletea"
)

const partActions = "actions"

var fetchActions = github.ActionJobs
var fetchActionJob = github.ReadJob

// One read for both panes and every connected browser. A new selection
// replaces the owner, invalidating outstanding timers and responses.
type actionView struct {
	cancel                  context.CancelFunc
	layout                  int
	head                    string
	id                      int64
	jobs                    []github.ActionJob
	job                     github.ActionJob
	log                     github.JobLog
	expanded                map[int]bool
	headers                 map[int]int
	lines                   []string
	busy, loaded, suspended bool
	running                 bool
	problem                 string
	generation              int
}
type actionResult struct {
	owner      *actionView
	generation int
	jobs       []github.ActionJob
	job        github.ActionJob
	log        github.JobLog
	err        error
}
type actionTick struct {
	owner      *actionView
	generation int
}

func (m model) actionsVisible() bool {
	return m.prScr != nil && m.prView() == partActions && m.prScr.sel != "" && !m.needsSession()
}

// Stop a multi-request read between calls if the user moves off the
// PR. A suspended session tab can then start a fresh read on return.
func (m model) actionOwner() *actionView {
	if !m.actionsVisible() {
		return nil
	}
	return m.prScr.actions
}
func (m *model) actionsFetch() tea.Cmd {
	if !m.actionsVisible() {
		return nil
	}
	sc := m.prScr
	u := sc.sel
	head := m.pageHead(u)
	if head == "" {
		return nil
	}
	if sc.actions == nil || sc.actions.head != head {
		sc.actions = &actionView{head: head}
		sc.actionTop(0)
	}
	a := sc.actions
	if a.busy {
		return nil
	}
	a.suspended = false
	a.busy = true
	a.generation++
	result := actionResult{owner: a, generation: a.generation}
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	id := a.id
	return func() tea.Msg {
		defer cancel()
		if id == 0 {
			result.jobs, result.err = fetchActions(ctx, u, head)
		} else {
			result.job, result.log, result.err = fetchActionJob(ctx, u, id)
		}
		return result
	}
}
func (sc *prScreen) actionTop(n int) {
	for _, p := range sc.places() {
		p.actionCur = n
		p.actionAt = max(n-4, 0)
	}
}
func (m *model) applyActions(r actionResult) tea.Cmd {
	a := r.owner
	if !m.actionsVisible() || m.prScr.actions != a || a.generation != r.generation {
		return nil
	}
	a.busy = false
	if m.pageHead(m.prScr.sel) != a.head {
		return m.actionsFetch()
	}
	running := false
	if r.err != nil {
		a.problem = "Could not read Actions · r retry"
		var limit *github.RateLimitedError
		delay := 15 * time.Second
		if errors.As(r.err, &limit) {
			a.problem = "GitHub rate-limited until " + limit.Until.Local().Format("15:04")
			delay = max(delay, time.Until(limit.Until))
		}
		if a.id != 0 && a.job.Status != "completed" || a.id == 0 && a.running {
			tick := actionTick{a, a.generation}
			return tea.Tick(delay, func(time.Time) tea.Msg { return tick })
		}
		return nil
	}
	a.problem = ""
	if a.id == 0 {
		for _, p := range m.prScr.places() {
			if p.actionCur < len(a.jobs) {
				old := a.jobs[p.actionCur]
				for i, j := range r.jobs {
					if j.ID == old.ID && j.URL == old.URL {
						p.actionCur = i
						break
					}
				}
			}
			p.actionCur = min(p.actionCur, max(len(r.jobs)-1, 0))
		}
		a.jobs = r.jobs
		for _, j := range a.jobs {
			running = running || j.Rank() == 1
		}
	} else {
		a.job, a.log = r.job, r.log
		running = a.job.Status != "completed"
		if !running {
			a.expanded = map[int]bool{}
			for i, s := range a.job.Steps {
				if s.Rank() == 0 {
					a.expanded[i] = true
				}
			}
			if a.job.Rank() == 0 {
				if a.log.Whole {
					a.expanded[0] = true
				}
				line := a.log.FailureLine
				for i, b := range a.log.Blocks {
					if line > 0 && line <= len(b) {
						a.expanded[i] = true
						break
					}
					line -= len(b)
				}
			}
		}
	}
	a.loaded = true
	a.running = running
	end := a.build()
	for _, p := range m.prScr.places() {
		p.actionCur = min(p.actionCur, max(0, len(a.lines)-1))
		p.actionAt = min(p.actionAt, p.actionCur)
	}
	if end >= 0 && !running {
		m.prScr.actionTop(end)
	}
	if !running {
		return nil
	}
	delay := 5 * time.Second
	if m.blurred || time.Since(m.lastKeyAt) > time.Minute {
		delay = 15 * time.Second
	}
	tick := actionTick{a, a.generation}
	return tea.Tick(delay, func(time.Time) tea.Msg { return tick })
}

func actionLabel(s github.ActionStep) string {
	elapsed := ""
	if !s.Start.IsZero() {
		end := s.End
		if end.IsZero() {
			end = time.Now()
		}
		elapsed = " · " + max(time.Duration(0), end.Sub(s.Start)).Round(time.Second).String()
	}
	return fmt.Sprintf("%s%s  %s", transcript.CleanText(s.State()), elapsed, s.Name)
}

// Build immutable row slices only on data or fold changes. Scrolling
// indexes them directly without laying out offscreen log text.
func (a *actionView) build() int {
	a.layout++
	a.lines = nil
	a.headers = map[int]int{}
	end := -1
	if a.id == 0 {
		for _, j := range a.jobs {
			s := j.ActionStep
			if j.Workflow != "" {
				s.Name = j.Workflow + " / " + s.Name
			}
			if j.ID == 0 {
				s.Name += " ↗"
			}
			a.lines = append(a.lines, " "+actionLabel(s))
		}
		if len(a.lines) == 0 {
			a.lines = []string{" No checks on this head"}
		}
		return end
	}
	if a.log.Note != "" {
		a.lines = append(a.lines, " "+a.log.Note)
	}
	steps := a.job.Steps
	if a.log.Whole {
		steps = []github.ActionStep{{Name: "Whole job log", Conclusion: a.job.Conclusion}}
	}
	marker := a.log.FailureLine
	focus := -1
	for i, s := range steps {
		arrow := "  "
		if i < len(a.log.Blocks) && len(a.log.Blocks[i]) > 0 {
			a.headers[len(a.lines)] = i
			arrow = "▸ "
			if a.expanded[i] {
				arrow = "▾ "
			}
		}
		a.lines = append(a.lines, " "+arrow+actionLabel(s))
		if a.expanded[i] && i < len(a.log.Blocks) {
			if a.job.Rank() == 0 && marker > 0 && marker <= len(a.log.Blocks[i]) {
				focus = len(a.lines) + marker - 1
			}
			a.lines = append(a.lines, a.log.Blocks[i]...)
			if s.Rank() == 0 {
				end = len(a.lines) - 1
			}
		}
		if i < len(a.log.Blocks) {
			marker -= len(a.log.Blocks[i])
		}
	}
	if focus >= 0 {
		return focus
	}
	return end
}
func (sc *prScreen) actionPart(rows int) prPart {
	p := prPart{name: partActions, rows: rows, cur: -1, lines: []string{" Loading Actions…"}}
	a := sc.actions
	if a == nil {
		return p
	}
	if a.problem != "" {
		p.lines = []string{" " + a.problem}
		return p
	}
	if a.loaded {
		p.lines = a.lines
	}
	if sc.pane {
		p.cur = sc.actionCur
	}
	p.at = min(max(sc.actionAt, sc.actionCur-rows+1, 0), sc.actionCur, max(0, len(p.lines)-rows))
	return p
}
func (m *model) actionMove(n int) {
	sc := m.prScr
	p := sc.actionPart(m.prBodyRows())
	sc.actionCur = min(max(0, sc.actionCur+n), max(len(p.lines)-1, 0))
	sc.actionAt = sc.actionPart(p.rows).at
}
func (m *model) actionChoose(open bool) tea.Cmd {
	sc := m.prScr
	a := sc.actions
	if a == nil || a.problem != "" || !a.loaded {
		return nil
	}
	if a.id != 0 {
		if open {
			if a.job.URL == "" {
				return nil
			}
			return openLinkCmd(a.job.URL)
		}
		if i, ok := a.headers[sc.actionCur]; ok {
			a.expanded[i] = !a.expanded[i]
			a.build()
			for _, p := range sc.places() {
				p.actionCur = min(p.actionCur, max(0, len(a.lines)-1))
				p.actionAt = min(p.actionAt, p.actionCur)
			}
		}
		return nil
	}
	if sc.actionCur >= len(a.jobs) {
		return nil
	}
	j := a.jobs[sc.actionCur]
	if open || j.ID == 0 {
		if j.URL != "" {
			return openLinkCmd(j.URL)
		}
		return nil
	}
	sc.actions = &actionView{head: a.head, id: j.ID, job: j, jobs: a.jobs}
	sc.actionTop(0)
	return m.actionsFetch()
}
