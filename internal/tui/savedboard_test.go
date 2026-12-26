package tui

import (
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestSavedBoardStartupAndLiveTick(t *testing.T) {
	settings, gh, links := state.SettingsPath, github.RunGH, prsOf
	t.Cleanup(func() { state.SettingsPath, github.RunGH, prsOf = settings, gh, links })
	state.SettingsPath = t.TempDir() + "/settings.json"
	github.RunGH = func(args ...string) ([]byte, error) { t.Fatalf("unexpected gh %v", args); return nil, nil }
	prsOf = func(transcript.Conversation) []string { return []string{boardDraft} }
	asked, pages := stubBoard(t, true), stubPage(t)
	m := initialModel(nil, "", nil)
	m.reload = func() ([]listItem, error) { return nil, nil }
	now := time.Now().Add(-2 * time.Hour)
	save := func(status string) {
		now = now.Add(time.Minute)
		if err := github.SavePRWatchState(github.PRWatchState{Updated: now, Author: "example", Owner: "acme", PRs: map[string]*github.WatchedPR{
			boardDraft: {URL: boardDraft, State: status, Draft: true},
			boardReady: {URL: boardReady, State: "open", Title: "widget", UpdatedAt: boardUpdated},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	// Run only the first command of each batch, leaving timers and session scans alone.
	apply := func(batch tea.Cmd) {
		t.Helper()
		msg := batch().(tea.BatchMsg)[0]()
		if _, ok := msg.(savedBoardMsg); !ok {
			t.Fatalf("expected saved board, got %T", msg)
		}
		res, _ := m.Update(msg)
		m = res.(model)
	}
	save("open")
	apply(m.Init())
	if m.prScr != nil || len(m.board) != 2 || m.prCounts(transcript.Conversation{})[prDraft] != 1 {
		t.Fatal("startup missed draft")
	}
	if m.savedBoardCmd()() != nil {
		t.Fatal("unchanged file updated board")
	}
	m.prScr = &prScreen{sel: boardReady, prPlace: prPlace{pageScroll: 3}}
	m.prPages = map[string]*prPageState{boardReady: {page: github.PRPage{URL: boardReady, UpdatedAt: "old"}}}
	m.boardBusy = true
	m.board = append(m.board, github.PRRow{PR: boardWait, Outside: true})
	m.prs[boardReady] = github.PRInfo{State: "OPEN", Title: "newer", Read: time.Now(), UpdatedAt: "new"}
	save("merged")
	_, cmd := m.update(liveTickMsg{gen: m.liveGen})
	apply(cmd)
	if m.prCounts(transcript.Conversation{})[github.PRMerged] != 1 || len(m.board) != 2 || !m.board[1].Outside {
		t.Fatal("live tick missed merge or lost outside row")
	}
	if !m.boardBusy || m.prScr.sel != boardReady || m.prScr.pageScroll != 3 || m.prs[boardReady].Title != "newer" {
		t.Fatal("lost selection, fetch or newer status")
	}
	if *asked != 0 || len(*pages) != 0 || m.prPages[boardReady].busy {
		t.Fatal("scheduled a network fetch")
	}
}
