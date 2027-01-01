package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/github"
)

func boardSurfaces(m model) map[string]string {
	snap := m.webSnapshot(webSnapReq{force: true, topCols: 80, listCols: 30, paneCols: 48, rows: 24})
	lines := append([]string{}, snap.top...)
	for _, row := range snap.rows {
		lines = append(lines, row.header)
	}
	return map[string]string{"terminal": strip2(m.View()), "browser": strip2(strings.Join(lines, "\n"))}
}

func TestPRListUnavailable(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	live := boardFetch
	fail := func(time.Time) (github.Board, error) {
		return github.Board{}, errors.New("offline\n\x1b[2Jretry later")
	}
	retry := func(m model) model {
		t.Helper()
		next, cmd := key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
		if cmd == nil {
			t.Fatal("no refresh from list")
		}
		return runAll(t, next, cmd)
	}
	m := listModel(t)
	m.width, m.height = 80, 24
	boardFetch = fail
	m = openBoardKey(t, m)
	for surface, s := range boardSurfaces(m) {
		if strings.Contains(s, "nothing to show") || !strings.Contains(s, "PRs unavailable") || !strings.Contains(s, "r retry") || !strings.Contains(s, "offline") {
			t.Errorf("%s does not explain first failure: %.155q", surface, s)
		}
	}
	if strings.ContainsAny(m.boardErr, "\x1b\n") {
		t.Errorf("unsafe error %q", m.boardErr)
	}
	boardFetch = live
	m = retry(m)
	if m.prScr.sel != boardReady || len(m.board) != 4 || m.boardErr != "" {
		t.Fatal("failed to recover")
	}
	m = pressKey(m, tea.KeyDown)
	if m.prScr.sel != boardFix {
		t.Fatalf("initial selection %s", m.prScr.sel)
	}
	boardFetch = fail
	m = retry(m)
	if m.prScr.sel != boardFix || len(m.board) != 4 {
		t.Fatal("lost selection")
	}
	for surface, s := range boardSurfaces(m) {
		if !strings.Contains(s, "refresh failed") || !strings.Contains(s, "r retry") {
			t.Errorf("%s hid refresh failure: %.100q", surface, s)
		}
	}
	boardFetch = func(now time.Time) (github.Board, error) {
		return github.Board{PRsReport: github.PRsReport{Updated: now}}, nil
	}
	m = retry(m)
	for surface, s := range boardSurfaces(m) {
		if !strings.Contains(s, "nothing to show") || strings.Contains(s, "refresh failed") || m.prScr.sel != "" {
			t.Errorf("%s missing genuine empty result: %.155q", surface, s)
		}
	}
}

func TestPRListOldSnapshot(t *testing.T) {
	stubBoard(t, true)
	stubPage(t)
	live := boardFetch
	for _, empty := range []bool{false, true} {
		boardFetch = func(now time.Time) (github.Board, error) {
			b, err := live(now)
			b.Stale = true
			b.Updated = now.Add(-30 * time.Minute)
			if empty {
				b.PRs = nil
			}
			return b, err
		}
		m := listModel(t)
		m.width, m.height = 80, 24
		m = openBoardKey(t, m)
		for surface, s := range boardSurfaces(m) {
			if !strings.Contains(s, "out of date") || strings.Contains(s, "nothing to show") {
				t.Errorf("%s empty=%t mislabelled saved list: %.111q", surface, empty, s)
			}
		}
	}
}

func TestPRListAgesWhileOpen(t *testing.T) {
	stubBoard(t, true)
	stubPage(t)
	m := openBoardKey(t, listModel(t))
	if m.boardWarning(m.boardAt.Add(time.Minute)) != "" {
		t.Fatal("fresh board marked stale")
	}
	now := m.boardAt.Add(30 * time.Minute)
	if !strings.Contains(m.boardWarning(now), "out of date") {
		t.Fatal("stale board marked fresh")
	}
	m.prScr.pane = true
	if strings.Contains(m.boardWarning(now), "r retry") {
		t.Fatal("r in the pane refreshes the page only")
	}
	m.prScr.pane = false
	m.prScr.filtering = true
	if strings.Contains(m.boardWarning(now), "r retry") {
		t.Fatal("r in the filter types")
	}
}
