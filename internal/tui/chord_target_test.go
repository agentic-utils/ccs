package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	tea "github.com/charmbracelet/bubbletea"
)

func TestChordCannotMergeTheReplacementPR(t *testing.T) {
	stubBoard(t, true)
	stubPage(t)
	stubMerges(t, github.RepoMerges{Merge: true}, true, nil)
	stubPRActMethods(t, nil)
	m := openBoardKey(t, listModel(t))
	m.selectPR(boardFix)
	m = keyType(m, tea.KeyCtrlX)
	if !m.chordX || m.prRow() != boardFix {
		t.Fatal("expected a pending chord on the PR in trouble")
	}
	b, err := boardFetch(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	b.Updated = time.Now()
	b.PRs = b.PRs[1:]
	n, _ := m.Update(savedBoardMsg{prev: m.watchFile, b: b})
	m = n.(model)
	if m.prRow() != boardReady {
		t.Fatalf("wanted the other PR after refresh, have %s", m.prRow())
	}
	m = listType(m, "m") // Never run a resulting command.
	if m.chordX || m.prAsk != nil || len(m.prActing) > 0 {
		t.Fatalf("a chord followed the replacement PR: %v", m.prActing)
	}
	if !strings.Contains(m.errorMsg, "changed") {
		t.Errorf("no reason given: %q", m.errorMsg)
	}
	m, _ = chord(m, "m")
	if _, ok := m.prActing[boardReady]; !ok {
		t.Error("fresh chord did not work")
	}
}

func TestChordCannotRestartAnotherSession(t *testing.T) {
	for _, mode := range []string{"auto select", "changed process", "changed selection"} {
		t.Run(mode, func(t *testing.T) {
			m := readingModel(t)
			m.livePIDs = map[string]int{"live": 101, "menu": 102}
			m.chatStatus = map[string]sessions.SessionStat{"live": {Name: "live", Status: "idle"}, "menu": {Name: "menu", Status: "waiting", Since: time.Now()}}
			m = keyType(m, tea.KeyCtrlX)
			if !m.chordX || m.selectedSession() != "live" {
				t.Fatal("expected a chord on live")
			}
			switch mode {
			case "auto select":
				m.lastKeyAt = time.Now().Add(-3 * time.Second)
				m = tick(m)
				if m.selectedSession() != "live" {
					t.Error("auto-select took focus mid-chord")
				}
			case "changed process":
				m.livePIDs["live"] = 301
			case "changed selection":
				m.landOn("menu")
			}
			m = listType(m, "r") // Inspect the model without executing the restart.
			restart := strings.Contains(m.noteMsg, "Restarting")
			if mode == "auto select" && m.selectedSession() == "live" {
				if !restart {
					t.Errorf("chord on the same live session failed: %q", m.noteMsg)
				}
			} else if restart || m.chordX || !strings.Contains(m.errorMsg, "changed") {
				t.Errorf("chord followed a different target: %q", m.errorMsg)
			}
		})
	}
}

func TestChordCancelsOnAChangedCommit(t *testing.T) {
	stubBoard(t, true)
	stubPage(t)
	stubPRActMethods(t, nil)
	m := openBoardKey(t, listModel(t))
	m.selectPR(boardReady)
	m = keyType(m, tea.KeyCtrlX)
	p := m.prs[boardReady]
	p.Head = "new-commit"
	m.prs[boardReady] = p
	m = listType(m, "d")
	if m.chordX || m.prAsk != nil || len(m.prActing) > 0 || !strings.Contains(m.errorMsg, "changed") {
		t.Fatalf("continued onto new commit: %q, %v", m.errorMsg, m.prActing)
	}
}
