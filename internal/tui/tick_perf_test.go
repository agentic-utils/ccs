package tui

import (
	"fmt"
	"github.com/agentic-utils/ccs/internal/github"
	"testing"
)

func TestTickSetup(t *testing.T) {
	m := history()
	if n := testing.AllocsPerRun(3, func() { m.liveCmd(false) }); n > 100 {
		t.Fatalf("tick setup allocations %.0f", n)
	}
}
func BenchmarkTickSetup(b *testing.B) {
	m := history()
	for b.Loop() {
		m.liveCmd(false)
	}
}
func syntheticBoard() model {
	m := model{prScr: &prScreen{}}
	for i := range 100 {
		m.board = append(m.board, github.PRRow{PR: fmt.Sprintf("https://github.com/example/demo/pull/%d", i)})
	}
	return m
}
func BenchmarkBoardPane(b *testing.B) {
	m := syntheticBoard()
	for b.Loop() {
		m.prListPane(50, 30)
	}
}
func TestBoardPaneAllocations(t *testing.T) {
	m := syntheticBoard()
	// Compare with the former two listings under the same instrumentation.
	twice := testing.AllocsPerRun(3, func() {
		head := m.prListHead(50)
		l := m.prList()
		layout := l.layout(50)
		avail := max(30-len(head), 1)
		top := sideTop(layout.items, l.cur, m.prScr.top, avail)
		_ = append(head, l.draw(layout, top, 50, avail)...)
	})
	if n := testing.AllocsPerRun(3, func() { m.prListPane(50, 30) }); n >= twice {
		t.Fatalf("pane allocations %.0f vs two listings %.0f", n, twice)
	}
}
