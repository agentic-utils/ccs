package tui

import (
	"fmt"
	"github.com/agentic-utils/ccs/internal/github"
	tea "github.com/charmbracelet/bubbletea"
	"strings"
	"testing"
)

func actionFixture(t *testing.T) *int {
	t.Helper()
	oldList, oldRead := fetchActions, fetchActionJob
	t.Cleanup(func() { fetchActions, fetchActionJob = oldList, oldRead })
	job := github.ActionJob{ID: 7, URL: "https://github.com/o/r/actions/runs/1/job/7", Workflow: "CI", ActionStep: github.ActionStep{Name: "Unit tests", Conclusion: "failure", Status: "completed"}, Steps: []github.ActionStep{{Name: "Prepare", Conclusion: "success"}, {Name: "Run suite", Conclusion: "failure"}}}
	fetchActions = func(string, string) ([]github.ActionJob, error) { return []github.ActionJob{job}, nil }
	calls := 0
	fetchActionJob = func(string, int64) (github.ActionJob, github.JobLog, error) {
		calls++
		lines := make([]string, 4000)
		for i := range lines {
			lines[i] = fmt.Sprintf(" output %04d", i)
		}
		return job, github.JobLog{Blocks: [][]string{{" prepared"}, lines}}, nil
	}
	return &calls
}

func TestActionReaders(t *testing.T) {
	for _, width := range []int{190, 100} {
		m := openPage(t, longPage(boardReady, 0, 1), width, 54)
		calls := actionFixture(t)
		m = tap(t, m, tea.KeyMsg{Type: tea.KeyShiftTab}, tea.KeyMsg{Type: tea.KeyEnter}, tea.KeyMsg{Type: tea.KeyEnter})
		if pageRow(m, "output 3999") < 0 || *calls != 1 {
			t.Fatalf("job not at failure end: %s", strip2(m.View()))
		}
		size := webSize{width, 30, width - 32, 45}
		draw := func() webPart {
			snap := m.webSnapshot(webSnapReq{force: true, topCols: width, listCols: size.list, paneCols: size.pane, rows: size.rows})
			return snap.screen.page(webPartsSent{}).Parts[1]
		}
		p := draw()
		if p.Total != 4002 || p.From == 0 || len(p.Lines) > 500 {
			t.Fatal("unbounded browser log", p.Total, p.From, len(p.Lines))
		}
		res, _ := m.webScreenUpdate(webScrollMsg{part: partActions, focus: m.webFocus(), size: size, at: 0})
		m = res.(model)
		if p = draw(); p.From != 0 || pageRow(m, "output 3999") < 0 {
			t.Fatal("independent scroll")
		}
		res, _ = m.webScreenUpdate(webClickMsg{part: partActions, focus: m.webFocus(), size: size, i: 1, line: 0})
		m = res.(model)
		if !strings.Contains(strings.Join(draw().Lines, " "), "prepared") || *calls != 1 {
			t.Fatal("fold or redundant fetch")
		}
		m = tap(t, m, tea.KeyMsg{Type: tea.KeyEsc})
		if m.prScr.actions.id != 0 || pageRow(m, "Unit tests") < 0 {
			t.Fatal("back")
		}
	}
}

func TestActionPolling(t *testing.T) {
	m := openPage(t, longPage(boardReady, 0, 1), 100, 40)
	m.prTab = partActions
	a := &actionView{head: m.pageHead(m.prScr.sel), id: 7}
	m.prScr.actions = a
	r := actionResult{owner: a, job: github.ActionJob{ID: 7, ActionStep: github.ActionStep{Status: "in_progress"}}}
	if m.applyActions(r) == nil {
		t.Fatal("no refresh")
	}
	tick := actionTick{a, a.generation}
	m.showPRView(partAct)
	if _, cmd := m.Update(tick); cmd != nil {
		t.Fatal("poll after leaving")
	}
}
