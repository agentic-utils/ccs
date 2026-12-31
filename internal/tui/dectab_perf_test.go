package tui

import (
	"fmt"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/decisions"
)

// bigDecisionTab is an orchestrator's ^O popup on its decisions tab, holding
// n of them, most a worker's.
func bigDecisionTab(tb testing.TB, n int) model {
	tb.Helper()
	ds := make([]decisions.Decision, n)
	now := time.Now()
	for i := range ds {
		d := decisions.Decision{
			ID: fmt.Sprintf("d%05d", i), Title: fmt.Sprintf("Keep queue %d in one place", i), By: decisions.ByUser, Via: decisions.ViaLogged,
			Question: fmt.Sprintf("Service %d reads its queue in two places, and only one retries. Which should the change keep?", i),
			At:       now.Add(-time.Duration(i) * 13 * time.Minute), Session: "worker", SessionID: "w",
			Options: []decisions.Option{
				{Label: fmt.Sprintf("The worker for queue %d", i), Description: "It already retries, and nothing else calls it.", Chosen: true},
				{Label: "The caller", Description: "Fewer moving parts, but a failure there is lost."},
			},
		}
		if i%40 == 0 {
			d.Session, d.SessionID = "boss", "boss"
		}
		if i%4 == 1 {
			d.Options[0].Label = "Merge now" // a go-ahead, left out until searched for
		}
		ds[i] = d
	}
	m := decModel(tb)
	all := decisions.Index(ds)
	byID := make(map[string]int, n)
	for i := range all {
		byID[all[i].ID] = i
	}
	m.popLast = tabDecisions
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlO})
	m.applyDecisions(decisionsMsg{&decRecord{all: all, byID: byID, drawn: warmDecisions(all, m.width)}})
	m.switchTab(tabDecisions)
	if got := len(m.linksShown()); got < n/2 {
		tb.Fatalf("the tab lists %d of %d", got, n)
	}
	return m
}

// One row down and the frame it draws: what each notch of the wheel costs.
func BenchmarkDecisionTabScroll(b *testing.B) {
	for _, n := range []int{100, 7000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			m := bigDecisionTab(b, n)
			m.View()
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				nm, _ := m.Update(tea.KeyMsg{Type: tea.KeyDown})
				m = nm.(model)
				m.View()
			}
		})
	}
}

// A scroll step reuses the last search; a new filter or record searches again.
func TestDecisionTabSearchesOnce(t *testing.T) {
	m := bigDecisionTab(t, 200)
	was := &m.linksShown()[0]
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	m.View()
	if &m.linksShown()[0] != was {
		t.Error("a scroll step searched every decision again")
	}
	m = listType(m, "7")
	n := len(m.linksShown())
	if n == 0 || n >= 200 {
		t.Fatalf("a filter still filters: %d", n)
	}
	if m.fillDecisionTab(); len(m.linksShown()) != n {
		t.Errorf("filled again it lists %d, not %d", len(m.linksShown()), n)
	}
}

// Only the rows in view are drawn, and wherever the view is, all of them are.
func TestDecisionTabDrawsWhatIsInView(t *testing.T) {
	m := bigDecisionTab(t, 200)
	for step := range 60 {
		l := m.linksView()
		for r := l.start; r < l.end; r++ {
			if i := l.disp[r]; i >= 0 && i != l.cur {
				d := l.shown[i].dec.Decision
				want := decisionRows(d, m.decRec.rows(d, l.width), nil)
				if got := l.full[i]; len(got) != len(want) || got[r-l.first[i]] != want[r-l.first[i]] {
					t.Fatalf("step %d, row %d: %q, want %q", step, r, got, want)
				}
			}
		}
		m, _ = key(m, tea.KeyMsg{Type: map[bool]tea.KeyType{true: tea.KeyDown, false: tea.KeyPgDown}[step%5 != 0]})
	}
	if m.linksCursor == 0 {
		t.Fatal("it never moved")
	}
}
