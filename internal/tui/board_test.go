package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/github"
)

const (
	boardReady = "https://github.com/acme/widgets/pull/11"
	boardFix   = "https://github.com/acme/widgets/pull/12"
	boardWait  = "https://github.com/acme/gadgets/pull/13"
	boardDraft = "https://github.com/acme/gadgets/pull/14"
)

// stubBoard has ^G's fetch answer with four made-up PRs, one in each group:
// the ready one claimed by session u ("a topic"), the one needing you
// unowned, the waiting one opened by session o, the draft unowned. It
// counts the fetches.
func stubBoard(t *testing.T, watching bool) *int {
	t.Helper()
	old := boardFetch
	asked := new(int)
	now := time.Now()
	created := now.Add(-50 * time.Hour).UTC().Format(time.RFC3339)
	boardFetch = func(time.Time) (github.Board, error) {
		*asked++
		return github.Board{Watching: watching, PRsReport: github.PRsReport{Updated: now.Add(-3 * time.Minute), PRs: []github.PRRow{
			{PR: boardFix, Group: "needs_you", Status: "conflicts", Unowned: true, CreatedAt: created,
				Info: github.PRInfo{Number: 12, Title: "fix the flaky widget", State: "OPEN", MergeState: "DIRTY", Read: now}},
			{PR: boardReady, Group: "ready", Status: "ready to merge", Owners: []string{"a topic"}, OwnersDetail: []github.PROwner{{Name: "a topic", Kind: "claude", Session: "u"}}, CreatedAt: created,
				Info: github.PRInfo{Number: 11, Title: "add the widget", State: "OPEN", MergeState: "CLEAN", Read: now}},
			{PR: boardWait, Group: "waiting", Status: "review required", OpenedBy: &github.PRActor{Name: "boss", Session: "o"}, CreatedAt: created,
				Info: github.PRInfo{Number: 13, Title: "tidy the gadget", State: "OPEN", MergeState: "BLOCKED", Review: "REVIEW_REQUIRED", Read: now}},
			{PR: boardDraft, Group: "waiting", Status: "draft", Unowned: true,
				Info: github.PRInfo{Number: 14, Title: "sketch a gadget", State: "OPEN", Draft: true, Read: now}},
		}}}, nil
	}
	t.Cleanup(func() { boardFetch = old })
	return asked
}

// openBoardKey presses ^G and feeds its fetch's answer back.
func openBoardKey(t *testing.T, m model) model {
	t.Helper()
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyCtrlG})
	if !m.boardOpen || !m.linksOpen {
		t.Fatal("^G opens the all-PRs popup")
	}
	return runCmd(t, m, cmd)
}

// ^G lists every open PR, grouped ready, needs you, waiting, draft, each
// with its owner and age, and says where the list came from.
func TestBoardGroupsEveryPRByReadiness(t *testing.T) {
	stubBoard(t, false)
	m := openBoardKey(t, listModel(t))
	v := strip2(m.View())
	order := []string{"─ ready ─", "widgets#11", "─ needs you ─", "widgets#12", "─ waiting ─", "gadgets#13", "─ draft ─", "gadgets#14"}
	at := 0
	for _, s := range order {
		i := strings.Index(v[at:], s)
		if i < 0 {
			t.Fatalf("%q missing or out of order:\n%s", s, v)
		}
		at += i
	}
	for _, s := range []string{"all your open PRs 4", "a topic · 2d ago", "unowned", "opened by boss", "as of 3m ago", "no ccs watch running", "enter details", "^O open", "^G/esc close"} {
		if !strings.Contains(v, s) {
			t.Errorf("%q missing:\n%s", s, v)
		}
	}
	if m.prs[boardReady].Title != "add the widget" {
		t.Errorf("each row's record is kept for drawing and actions: %+v", m.prs[boardReady])
	}
	if m.popLast == tabAllPRs {
		t.Error("^O still opens on its own last tab")
	}
}

// With ccs watch running, the popup says the list is its.
func TestBoardSaysWhenTheWatcherKeepsIt(t *testing.T) {
	stubBoard(t, true)
	m := openBoardKey(t, listModel(t))
	if v := strip2(m.View()); !strings.Contains(v, "from ccs watch") || strings.Contains(v, "no ccs watch running") {
		t.Errorf("the watcher named:\n%s", v)
	}
}

// Enter shows a PR's details in place and Enter again hides them, asking
// nothing of anyone: ^G's row already says who owns it.
func TestBoardEnterShowsAndHidesDetails(t *testing.T) {
	stubBoard(t, false)
	owners := stubPROwners(t, github.ClaimRow{})
	m := openBoardKey(t, listModel(t))
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter}) // the ready one, claimed by u
	if cmd != nil || !m.linksOpen || m.prOpen != boardReady {
		t.Fatalf("Enter shows its details, the popup open, nothing run: %q", m.prOpen)
	}
	v := strip2(m.View())
	for _, s := range []string{"title add the widget", "pr acme/widgets#11", "status ready to merge", "owned by a topic", "link https://github.com/acme/widgets/pull/11", "enter hide details"} {
		if !strings.Contains(v, s) {
			t.Errorf("%q missing:\n%s", s, v)
		}
	}
	if *owners != 0 {
		t.Error("the owners come from ^G's row, not the claims")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.prOpen != "" || strings.Contains(strip2(m.View()), "owned by") {
		t.Error("Enter again hides them")
	}
}

// ^X S selects the session that owns the PR and closes the popup; ^X O and
// ^O open it in the browser, the popup staying open.
func TestBoardChordsGoToTheOwnerAndOpen(t *testing.T) {
	stubBoard(t, false)
	var opened []string
	oldOpen := openURL
	openURL = func(u string) error { opened = append(opened, u); return nil }
	t.Cleanup(func() { openURL = oldOpen })
	m := listModel(t)
	if m.filtered[m.cursor].conv.SessionID != "o" {
		t.Fatalf("starts on %q", m.filtered[m.cursor].conv.SessionID)
	}
	m = openBoardKey(t, m)
	m, cmd := chord(m, "o")
	if cmd == nil || !m.linksOpen {
		t.Fatal("^X O opens the highlighted PR, the popup staying open")
	}
	cmd()
	_, cmd = key(m, tea.KeyMsg{Type: tea.KeyCtrlO})
	if cmd == nil {
		t.Fatal("^O opens the highlighted PR")
	}
	cmd()
	if len(opened) != 2 || opened[0] != boardReady || opened[1] != boardReady {
		t.Errorf("opened %v", opened)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown}) // the one needing you, unowned
	m, _ = chord(m, "s")
	if !m.linksOpen || !strings.Contains(m.prActNote, "no session in the list owns it") {
		t.Errorf("^X S on an unowned PR says so, the popup open: %q", m.prActNote)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyUp}) // the ready one, claimed by u
	m, cmd = chord(m, "s")
	if cmd != nil || m.linksOpen || m.boardOpen {
		t.Fatal("^X S on an owned PR closes the popup, opening nothing")
	}
	if id := m.filtered[m.cursor].conv.SessionID; id != "u" {
		t.Errorf("its owner selected: %q", id)
	}
}

// ^G or Esc closes it; ^G from ^O's popup goes straight to it.
func TestBoardClosesAndOpensFromTheSessionPopup(t *testing.T) {
	stubBoard(t, false)
	m := openBoardKey(t, listModel(t))
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlG})
	if m.linksOpen || m.boardOpen {
		t.Fatal("^G closes it")
	}
	m = openBoardKey(t, m)
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.linksOpen || m.boardOpen {
		t.Fatal("esc closes it")
	}
	m = openPop(m)
	if m.boardOpen {
		t.Fatal("^O is the session's popup")
	}
	m = openBoardKey(t, m)
	if got := m.popTabs(); len(got) != 1 || got[0] != tabAllPRs {
		t.Errorf("one tab: %v", got)
	}
}

// Typing filters the rows, by owner as well as title.
func TestBoardFilters(t *testing.T) {
	stubBoard(t, false)
	m := openBoardKey(t, listModel(t))
	m = listType(m, "boss")
	shown := m.linksShown()
	if len(shown) != 1 || shown[0].url != boardWait {
		t.Errorf("filtered by owner: %v", shown)
	}
}

// The PR actions work on its rows as on ^O's PRs tab.
func TestBoardTakesThePRActions(t *testing.T) {
	ran := stubPRAct(t, "MERGED", nil)
	stubBoard(t, false)
	m := openBoardKey(t, listModel(t))
	if v := strip2(m.View()); !strings.Contains(v, "^X M merge") {
		t.Fatalf("the ready row offers merge:\n%s", v)
	}
	m, cmd := chord(m, "m")
	if m.prAsk != nil || m.prActing != boardReady {
		t.Fatalf("^X M merges it at once: %+v", m.prAsk)
	}
	m = runCmd(t, m, cmd)
	if len(*ran) != 1 || m.prs[boardReady].State != "MERGED" {
		t.Errorf("merged: %v %+v", *ran, m.prs[boardReady])
	}
}

// A PR outside the watcher's owner shows its title and says its status
// wasn't looked up, rather than a bare "checking".
func TestBoardSaysWhenARowIsOutsideTheWatcher(t *testing.T) {
	old := boardFetch
	boardFetch = func(time.Time) (github.Board, error) {
		return github.Board{PRsReport: github.PRsReport{Updated: time.Now(), PRs: []github.PRRow{
			{PR: "https://github.com/elsewhere/tool/pull/7", Title: "outside change", Group: "waiting", Status: github.OutsideStatus, Outside: true, Unowned: true,
				Info: github.PRInfo{Number: 7, Title: "outside change"}},
		}}}, nil
	}
	t.Cleanup(func() { boardFetch = old })
	m := openBoardKey(t, listModel(t))
	v := strip2(m.View())
	for _, s := range []string{"tool#7", "checks not looked up"} {
		if !strings.Contains(v, s) {
			t.Errorf("%q missing:\n%s", s, v)
		}
	}
}
