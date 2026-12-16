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

	boardUpdated = "2026-01-02T10:00:00Z"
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
				Info: github.PRInfo{Number: 11, Title: "add the widget", State: "OPEN", MergeState: "CLEAN", UpdatedAt: boardUpdated, Read: now}},
			{PR: boardWait, Group: "waiting", Status: "review required", OpenedBy: &github.PRActor{Name: "boss", Session: "o"}, CreatedAt: created,
				Info: github.PRInfo{Number: 13, Title: "tidy the gadget", State: "OPEN", MergeState: "BLOCKED", Review: "REVIEW_REQUIRED", Read: now}},
			{PR: boardDraft, Group: "waiting", Status: "draft", Unowned: true,
				Info: github.PRInfo{Number: 14, Title: "sketch a gadget", State: "OPEN", Draft: true, Read: now}},
		}}}, nil
	}
	t.Cleanup(func() { boardFetch = old })
	return asked
}

// pageCall is one read of a PR's page the screen asked for.
type pageCall struct {
	url, updated string
	force        bool
}

// stubPage answers the screen's page reads with a made-up page for the
// ready PR: a markdown description, a comment, an approval with a body, one
// open and one resolved review thread. It records each read.
func stubPage(t *testing.T) *[]pageCall {
	t.Helper()
	old := fetchPRPage
	var calls []pageCall
	fetchPRPage = func(u, updated string, force bool) (github.PRPage, error) {
		calls = append(calls, pageCall{u, updated, force})
		return github.PRPage{URL: u, Author: "alice", UpdatedAt: boardUpdated, Head: "abc123", Fetched: time.Now(),
			Body:     "Adds the **widget** so gadgets work.",
			Comments: []github.PRComment{{Author: "bob", Body: "Looks handy.", At: "2026-01-02T09:00:00Z"}},
			Reviews: []github.PRReview{
				{Author: "carol", State: "APPROVED", Body: "Ship it.", At: "2026-01-02T09:30:00Z"},
				{Author: "dave", State: "COMMENTED", At: "2026-01-02T09:10:00Z"}, // the shell of a thread's review
			},
			Threads: []github.PRThread{
				{Path: "widget.go", Line: 2, Side: "RIGHT", Comments: []github.PRComment{{Author: "dave", Body: "Name this better.", At: "2026-01-02T09:10:00Z"}}},
				{Path: "widget.go", Line: 1, Side: "LEFT", Resolved: true, Comments: []github.PRComment{{Author: "erin", Body: "Old nit, fixed.", At: "2026-01-02T08:00:00Z"}}},
			},
		}, nil
	}
	t.Cleanup(func() { fetchPRPage = old })
	return &calls
}

// stubFiles answers the screen's files reads: a modified file with two
// hunks and a binary one. It counts the reads.
func stubFiles(t *testing.T) *int {
	t.Helper()
	old := fetchPRFiles
	n := new(int)
	fetchPRFiles = func(string) ([]github.PRFile, error) {
		*n++
		return []github.PRFile{
			{Path: "widget.go", Status: "modified", Additions: 2, Deletions: 1,
				Patch: "@@ -1,3 +1,4 @@\n-old line\n+new line\n+another\n same\n@@ -20,2 +21,2 @@ func later()\n ctx\n-gone\n+here"},
			{Path: "logo.png", Status: "added", Additions: 0, Deletions: 0},
		}, nil
	}
	t.Cleanup(func() { fetchPRFiles = old })
	return n
}

// openBoardKey presses ^G and feeds its fetch's answer back.
func openBoardKey(t *testing.T, m model) model {
	t.Helper()
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyCtrlG})
	if m.prScr == nil || m.linksOpen {
		t.Fatal("^G opens the PR screen, not a popup")
	}
	return runCmd(t, m, cmd)
}

// runAll runs cmd and every command a batch holds, feeding each answer back.
func runAll(t *testing.T, m model, cmd tea.Cmd) model {
	t.Helper()
	if cmd == nil {
		return m
	}
	msg := cmd()
	if b, ok := msg.(tea.BatchMsg); ok {
		for _, c := range b {
			m = runAll(t, m, c)
		}
		return m
	}
	res, next := m.Update(msg)
	m = res.(model)
	if next != nil {
		m = runAll(t, m, next)
	}
	return m
}

func runes(s string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }

// ^G is a screen of its own: every open PR grouped ready, needs you,
// waiting, draft, each with its owner and age, saying where the list came
// from, with the selected PR's details beside it and nothing asked of
// GitHub for it.
func TestPRScreenListsEveryPRByReadiness(t *testing.T) {
	stubBoard(t, false)
	calls := stubPage(t)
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
	for _, s := range []string{"your open PRs 4", "a topic · 2d ago", "unowned", "opened by boss", "as of 3m ago", "no ccs watch running",
		"add the widget", "status ready to merge", "owned by a topic", "enter reads its description", "enter open", "f files", "/ filter", "esc back"} {
		if !strings.Contains(v, s) {
			t.Errorf("%q missing:\n%s", s, v)
		}
	}
	if strings.Contains(v, "type to search") {
		t.Errorf("the session list is gone while the screen is open:\n%s", v)
	}
	if len(*calls) != 0 {
		t.Errorf("selecting a PR asks GitHub nothing: %v", *calls)
	}
	if m.prs[boardReady].Title != "add the widget" {
		t.Errorf("each row's record is kept for drawing and actions: %+v", m.prs[boardReady])
	}
}

// With ccs watch running, the screen says the list is its.
func TestPRScreenSaysWhenTheWatcherKeepsIt(t *testing.T) {
	stubBoard(t, true)
	m := openBoardKey(t, listModel(t))
	if v := strip2(m.View()); !strings.Contains(v, "from ccs watch") || strings.Contains(v, "no ccs watch running") {
		t.Errorf("the watcher named:\n%s", v)
	}
}

// Enter opens the PR's page: its description rendered, then the
// conversation in time order, resolved threads folded until t. Opening it
// again unchanged asks nothing; r reads it again.
func TestPRScreenOpensAPage(t *testing.T) {
	stubBoard(t, false)
	calls := stubPage(t)
	m := listModel(t)
	m.height = 60 // the whole page in view
	m = openBoardKey(t, m)
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.prScr.focus != focusPage || cmd == nil {
		t.Fatal("enter opens the page and reads it")
	}
	m = runAll(t, m, cmd)
	if len(*calls) != 1 || (*calls)[0] != (pageCall{boardReady, boardUpdated, false}) {
		t.Fatalf("one read, with the shared state's updatedAt: %v", *calls)
	}
	v := strip2(m.View())
	for _, s := range []string{"description · by alice", "Adds the widget so gadgets work.", "bob commented", "Looks handy.",
		"carol approved", "Ship it.", "thread on widget.go:2", "Name this better.", "▸ resolved thread on widget.go:1", "as of just now"} {
		if !strings.Contains(v, s) {
			t.Errorf("%q missing:\n%s", s, v)
		}
	}
	if strings.Contains(v, "**widget**") || strings.Contains(v, "Old nit") || strings.Contains(v, "dave reviewed") {
		t.Errorf("markdown rendered, the resolved thread folded, an empty review left out:\n%s", v)
	}
	if strings.Index(v, "erin") >= 0 || strings.Index(v, "Looks handy") > strings.Index(v, "Name this better") || strings.Index(v, "Name this better") > strings.Index(v, "Ship it") {
		t.Errorf("in time order, the folded thread naming no one:\n%s", v)
	}
	m, _ = key(m, runes("t"))
	if v := strip2(m.View()); !strings.Contains(v, "Old nit, fixed.") {
		t.Errorf("t shows resolved threads:\n%s", v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.prScr == nil || m.prScr.focus != focusList {
		t.Fatal("esc goes back to the list")
	}
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil {
		t.Error("opening it again unchanged asks nothing")
	}
	_, cmd = key(m, runes("r"))
	m = runAll(t, m, cmd)
	if len(*calls) != 2 || !(*calls)[1].force {
		t.Errorf("r reads it again: %v", *calls)
	}
}

// The page is read again when the shared state says the PR changed, and
// only then.
func TestPRScreenFollowsTheSharedState(t *testing.T) {
	stubBoard(t, false)
	calls := stubPage(t)
	m := openBoardKey(t, listModel(t))
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m = runAll(t, m, cmd)
	b, _ := boardFetch(time.Now())
	res, cmd := m.Update(boardMsg{b: b})
	m = res.(model)
	if cmd != nil {
		t.Fatal("an unchanged updatedAt reads nothing")
	}
	for i := range b.PRs {
		if b.PRs[i].PR == boardReady {
			b.PRs[i].Info.UpdatedAt = "2026-01-03T10:00:00Z"
			b.PRs[i].Info.Read = time.Now().Add(time.Minute)
		}
	}
	res, cmd = m.Update(boardMsg{b: b})
	m = res.(model)
	m = runAll(t, m, cmd)
	if len(*calls) != 2 || (*calls)[1].updated != "2026-01-03T10:00:00Z" || (*calls)[1].force {
		t.Errorf("a moved updatedAt reads it again: %v", *calls)
	}
}

// f shows the files with their counts; enter a file's diff, coloured, with
// its review threads at their lines; ] and [ move by hunk, n and p by
// file, and a file with no patch is summarised.
func TestPRScreenFilesAndDiff(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	files := stubFiles(t)
	m := openBoardKey(t, listModel(t))
	m, cmd := key(m, runes("f"))
	m = runAll(t, m, cmd)
	if m.prScr.focus != focusFiles || *files != 1 {
		t.Fatalf("f reads and shows the files: focus %d, %d reads", m.prScr.focus, *files)
	}
	v := strip2(m.View())
	for _, s := range []string{"files changed 2 · +2 −1", "M widget.go", "A logo.png", "+2 −1"} {
		if !strings.Contains(v, s) {
			t.Errorf("%q missing:\n%s", s, v)
		}
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	raw := m.View()
	v = strip2(raw)
	for _, s := range []string{"widget.go +2 −1 · file 1/2 · hunk 1/2", "@@ -1,3 +1,4 @@", "-old line", "+new line", "dave", "Name this better.", "resolved thread"} {
		if !strings.Contains(v, s) {
			t.Errorf("%q missing:\n%s", s, v)
		}
	}
	if !strings.Contains(raw, "\033[32m+new line") || !strings.Contains(raw, "\033[31m-old line") || !strings.Contains(raw, "\033[36m@@ -1,3") {
		t.Error("added lines green, removed red, hunk headers cyan")
	}
	if a, b := strings.Index(v, "+another"), strings.Index(v, "Name this better."); a < 0 || b < a {
		t.Errorf("the thread on new line 2 sits under it:\n%s", v)
	}
	m, _ = key(m, runes("]"))
	if _, hunks := m.diffLines(m.prPaneWidth()); len(hunks) != 2 || m.prScr.diffScroll != hunks[1] || !strings.Contains(strip2(m.View()), "hunk 2/2") {
		t.Errorf("] puts the next hunk at the top: scroll %d, hunks %v", m.prScr.diffScroll, hunks)
	}
	m, _ = key(m, runes("["))
	if m.prScr.diffScroll != 0 {
		t.Errorf("[ back to the first: %d", m.prScr.diffScroll)
	}
	m, _ = key(m, runes("n"))
	if v := strip2(m.View()); !strings.Contains(v, "logo.png") || !strings.Contains(v, "file 2/2") || !strings.Contains(v, "no lines changed") {
		t.Errorf("n goes to the next file, a file with no patch summarised:\n%s", v)
	}
	m, _ = key(m, runes("p"))
	if m.prScr.fileCur != 0 {
		t.Error("p back to the first file")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.prScr.focus != focusPage {
		t.Errorf("esc steps back: diff, files, page: %d", m.prScr.focus)
	}
	m, cmd = key(m, runes("f"))
	if cmd != nil {
		t.Error("files held at the same head aren't read again")
	}
}

// A file over diffMaxLines is summarised, not drawn.
func TestPRScreenSummarisesALargeDiff(t *testing.T) {
	m := listModel(t)
	m.openPRScreen()
	m.prScr.sel, m.prScr.focus = boardReady, focusDiff
	m.prFiles = map[string]*prFilesState{boardReady: {at: time.Now(), files: []github.PRFile{
		{Path: "big.txt", Additions: diffMaxLines + 1, Patch: "@@ -0,0 +1 @@\n" + strings.Repeat("+x\n", diffMaxLines+1)}}}}
	lines, _ := m.diffLines(80)
	if len(lines) != 1 || !strings.Contains(lines[0], "too large to draw here") {
		t.Errorf("summarised: %q", lines)
	}
}

// / opens the filter box (typing alone never filters, since letters are
// the screen's keys); esc leaves it, clears it, then closes the screen.
func TestPRScreenFiltersAndCloses(t *testing.T) {
	stubBoard(t, false)
	m := openBoardKey(t, listModel(t))
	m, _ = key(m, runes("j"))
	if m.prScr.sel != boardFix {
		t.Fatalf("j moves down: %q", m.prScr.sel)
	}
	m, _ = key(m, runes("/"))
	m = listType(m, "boss")
	if rows := m.prScreenRows(); len(rows) != 1 || rows[0].url != boardWait || m.prScr.sel != boardWait {
		t.Errorf("filtered by owner, the selection on what's shown: %v %q", rows, m.prScr.sel)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.prScr.filtering || m.prScr.filter.Value() != "boss" {
		t.Error("esc leaves the box, keeping the filter")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.prScr == nil || m.prScr.filter.Value() != "" {
		t.Fatal("esc then clears the filter")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.prScr != nil {
		t.Fatal("esc on the list closes the screen")
	}
	m = openBoardKey(t, m)
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlG})
	if m.prScr != nil {
		t.Fatal("^G closes it from anywhere in it")
	}
	m = openPop(m)
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlG})
	if m.linksOpen || m.prScr == nil {
		t.Fatal("^G in ^O's popup switches to the screen")
	}
}

// ^X S selects the session that owns the PR and closes the screen; ^X O
// and ^O open it in the browser, the screen staying open.
func TestPRScreenChordsGoToTheOwnerAndOpen(t *testing.T) {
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
	if cmd == nil || m.prScr == nil {
		t.Fatal("^X O opens the selected PR, the screen staying open")
	}
	cmd()
	_, cmd = key(m, tea.KeyMsg{Type: tea.KeyCtrlO})
	if cmd == nil {
		t.Fatal("^O opens the selected PR")
	}
	cmd()
	if len(opened) != 2 || opened[0] != boardReady || opened[1] != boardReady {
		t.Errorf("opened %v", opened)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown}) // the one needing you, unowned
	m, _ = chord(m, "s")
	if m.prScr == nil || !strings.Contains(m.prActNote, "no session in the list owns it") {
		t.Errorf("^X S on an unowned PR says so, the screen open: %q", m.prActNote)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyUp}) // the ready one, claimed by u
	m, cmd = chord(m, "s")
	if cmd != nil || m.prScr != nil {
		t.Fatal("^X S on an owned PR closes the screen, opening nothing")
	}
	if id := m.filtered[m.cursor].conv.SessionID; id != "u" {
		t.Errorf("its owner selected: %q", id)
	}
}

// The PR actions work on the selected PR as on ^O's PRs tab.
func TestPRScreenTakesThePRActions(t *testing.T) {
	ran := stubPRAct(t, "MERGED", nil)
	stubBoard(t, false)
	m := openBoardKey(t, listModel(t))
	if v := strip2(m.View()); !strings.Contains(v, "^X M merge") {
		t.Fatalf("the ready PR offers merge:\n%s", v)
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

// ? on the screen lists the screen's keys, not the session list's.
func TestPRScreenHelp(t *testing.T) {
	stubBoard(t, false)
	m := openBoardKey(t, listModel(t))
	m, _ = key(m, runes("?"))
	v := strip2(m.View())
	if !m.helpOpen || !strings.Contains(v, "the PR screen") || !strings.Contains(v, "the files it changes") {
		t.Errorf("the screen's keys:\n%s", v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.helpOpen || m.prScr == nil {
		t.Error("esc closes help, the screen staying")
	}
}

// GitHub refusing calls shows in the title row.
func TestPRScreenShowsTheBackoff(t *testing.T) {
	stubBoard(t, false)
	old := ghBackoff
	ghBackoff = func(time.Time) []string { return []string{"graphql until 15:04"} }
	t.Cleanup(func() { ghBackoff = old })
	m := openBoardKey(t, listModel(t))
	if v := strip2(m.View()); !strings.Contains(v, "GitHub refusing: graphql until 15:04") {
		t.Errorf("the back-off named:\n%s", v)
	}
}

// A PR outside the watcher's owner shows its title and says its status
// wasn't looked up, rather than a bare "checking".
func TestPRScreenSaysWhenARowIsOutsideTheWatcher(t *testing.T) {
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
	for _, s := range []string{"tool#7 outside change", "outside ccs watch's", "status outside ccs watch's --owner: checks not looked up"} {
		if !strings.Contains(v, s) {
			t.Errorf("%q missing:\n%s", s, v)
		}
	}
}
