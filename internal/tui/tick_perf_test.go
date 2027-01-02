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
	if n := testing.AllocsPerRun(3, func() { m.prListPane(50, 30) }); n > 2050 {
		t.Fatalf("pane allocations %.0f", n)
	}
}
