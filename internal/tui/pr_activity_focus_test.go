package tui

import (
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
)

func TestPRThreadSelectionSurvivesReflow(t *testing.T) {
	for _, mode := range []string{"description", "reply", "resize", "expand earlier", "fold selected", "reorder", "removed"} {
		t.Run(mode, func(t *testing.T) {
			p := longPage(boardReady, 90, 0)
			a, b := said("A", "api.go", 1, "one"), said("B", "api.go", 2, "two")
			for _, thread := range []*github.PRThread{&a, &b} {
				thread.CanResolve, thread.CanReply, thread.CanReopen = true, true, true
			}
			a.Resolved = mode == "expand earlier"
			b.Resolved = mode == "fold selected"
			p.Threads = []github.PRThread{a, b}
			m := openPage(t, p, 190, 53)
			posts := stubReview(t, nil)
			m = tap(t, m, keyRight)
			if b.Resolved {
				m = tap(t, m, runes("t"))
			}
			_ = m.View()
			for range 15 {
				if th, ok := m.selectedThread(); ok && th.ID == b.ID {
					break
				}
				m = tap(t, m, runes("j"))
			}
			if th, ok := m.selectedThread(); !ok || th.ID != b.ID {
				t.Fatal("fixture needs thread B")
			}
			switch mode {
			case "description":
				m = tap(t, m, runes("d"))
				if !m.showingDescription() {
					t.Fatal("description not expanded")
				}
				_ = m.View()
				m = tap(t, m, runes("d"))
			case "reply":
				m = tap(t, m, runes("c"))
				if r := m.prScr.review; r == nil || r.post.Thread != "B" {
					t.Fatal("wrong original thread")
				}
				_ = m.View()
				m = tap(t, m, keyEscape)
			case "resize":
				m.pageView(m.prPaneWidth(), 5)
			case "expand earlier":
				m = tap(t, m, runes("t"))
			case "fold selected":
				m = tap(t, m, runes("j"), runes("j"), runes("t"))
			case "removed":
				other := said("C", "api.go", 2, "replacement")
				other.CanResolve = true
				p.Threads = []github.PRThread{a, other}
				p.Fetched = p.Fetched.Add(time.Second)
				m.prPages[boardReady].page = p
				_ = m.View()
				m = tap(t, m, runes("R"))
				if len(*posts) != 0 {
					t.Fatal("resolved replacement thread")
				}
				return
			case "reorder":
				// Both started on the same path at the same instant.
				p.Threads = []github.PRThread{b, a}
				p.Fetched = p.Fetched.Add(time.Second)
				m.prPages[boardReady].page = p
			}
			_ = m.View()
			if th, ok := m.selectedThread(); !ok || th.ID != b.ID {
				t.Errorf("changed from B to %q at row %d", th.ID, m.prScr.actCur)
			}
			m = tap(t, m, runes("R"))
			if len(*posts) != 1 || (*posts)[0].Thread != "B" {
				t.Errorf("resolve/reopen sent to %+v", *posts)
			}
		})
	}
}

func TestPRActivityFollowsBrowserSelection(t *testing.T) {
	p := longPage(boardReady, 90, 0)
	a, b := said("A", "file.go", 1, "one"), said("B", "file.go", 2, "two")
	a.CanResolve, b.CanResolve = true, true
	p.Threads = []github.PRThread{a, b}
	m := openPage(t, p, 190, 53)
	posts := stubReview(t, nil)
	m = tap(t, m, keyRight)
	_ = m.View()
	frame := func() string {
		m.webSnapshot(webSnapReq{force: true, topCols: 170, listCols: 50, paneCols: 118, rows: 42})
		return m.webFocus()
	}
	press := func(k string) {
		cmd := reviewWebPress(t, &m, "reader", frame(), k, true)
		m = runAll(t, m, cmd)
	}
	for range 4 {
		press("j")
	}
	if th, ok := m.threadAt(m.prScr.web); !ok || th.ID != "B" {
		t.Fatal("browser did not reach B")
	}
	press("d")
	press("d")
	_ = frame()
	if th, ok := m.selectedThread(); !ok || th.ID != "A" {
		t.Fatal("moved the terminal reader")
	}
	press("R")
	if len(*posts) != 1 || (*posts)[0].Thread != "B" {
		t.Fatalf("resolve changed targets: %+v", *posts)
	}
}
