package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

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
				Info: github.PRInfo{Number: 11, Title: "add the widget", Head: "abc123", State: "OPEN", MergeState: "CLEAN", UpdatedAt: boardUpdated, Read: now}},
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
	return runAll(t, m, cmd) // the rows, then the first PR's page once it has rested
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
// from, with the selected PR's conversation beside it, read once with no
// Enter.
func TestPRScreenListsEveryPRByReadiness(t *testing.T) {
	stubBoard(t, false)
	calls := stubPage(t)
	m := openBoardKey(t, listModel(t))
	m.width = 189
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
	for _, s := range []string{"your open PRs 4", "widgets#11 · a topic", "conflicts · unowned", "gadgets#13 · review required", "as of 3m ago", "no ccs watch running",
		"add the widget", "status ready to merge", "owned by a topic", "conversation description diff"} {
		if !strings.Contains(v, s) {
			t.Errorf("%q missing:\n%s", s, v)
		}
	}
	if strings.Contains(v, "type to search") {
		t.Errorf("the session list is gone while the screen is open:\n%s", v)
	}
	if len(*calls) != 1 || (*calls)[0] != (pageCall{boardReady, boardUpdated, false}) {
		t.Errorf("the selected PR's page is read once, with the shared state's updatedAt: %v", *calls)
	}
	if m.prScr.pane {
		t.Error("the list has the keys at first")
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

// The selected PR's conversation shows with no Enter: its description
// rendered, then its activity, newest first, resolved threads folded
// until t. Enter into the pane asks nothing for a page held current; r
// there reads it again.
func TestPRScreenShowsTheConversation(t *testing.T) {
	stubBoard(t, false)
	calls := stubPage(t)
	m := listModel(t)
	m.height = 60 // the whole page in view
	m = openBoardKey(t, m)
	if len(*calls) != 1 || (*calls)[0] != (pageCall{boardReady, boardUpdated, false}) {
		t.Fatalf("one read, with the shared state's updatedAt: %v", *calls)
	}
	v := strip2(m.View())
	for _, s := range []string{"bob commented", "Looks handy.",
		"carol approved", "Ship it.", "thread on widget.go:2", "Name this better.", "▸ resolved thread on widget.go:1", "as of just now"} {
		if !strings.Contains(v, s) {
			t.Errorf("%q missing:\n%s", s, v)
		}
	}
	if strings.Contains(v, "**widget**") || strings.Contains(v, "Old nit") || strings.Contains(v, "dave reviewed") {
		t.Errorf("markdown rendered, the resolved thread folded, an empty review left out:\n%s", v)
	}
	if strings.Index(v, "erin") >= 0 || strings.Index(v, "Looks handy") < strings.Index(v, "Name this better") || strings.Index(v, "Name this better") < strings.Index(v, "Ship it") {
		t.Errorf("newest first, the folded thread naming no one:\n%s", v)
	}
	m, _ = key(m, runes("t"))
	if v := strip2(m.View()); !strings.Contains(v, "Old nit, fixed.") {
		t.Errorf("t shows resolved threads, from the list:\n%s", v)
	}
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if !m.prScr.pane || cmd != nil {
		t.Fatal("enter gives the pane the keys, asking nothing for a page held current")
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

// Two Shift+Tabs go back to the diff: every file in one stream with a
// header row each, coloured, review threads at their lines, the heading
// naming the file and hunk in view. ] and [ move by hunk, n and p by file,
// all from the list; Tab back keeps each view's place and reads nothing
// held at the same head.
func TestPRScreenTabFlipsToTheDiff(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	files := stubFiles(t)
	m := listModel(t)
	m.height = 60
	m = openBoardKey(t, m)
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyShiftTab})
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyShiftTab})
	m = runAll(t, m, cmd)
	if !m.showingDiff() || *files != 1 || m.prScr.pane {
		t.Fatalf("tab shows the diff, reading the files, the list keeping the keys: diff %v, %d reads, pane %v", m.showingDiff(), *files, m.prScr.pane)
	}
	raw := m.View()
	v := strip2(raw)
	for _, s := range []string{"2 files +2 −1 · 1 unresolved · file 1/2 widget.go · hunk", "M widget.go +2 −1 · 1 unresolved", "A logo.png +0 −0", "@@ -1,3 +1,4 @@",
		"-old line", "+new line", "dave", "Name this better.", "▸ resolved · erin: Old nit, fixed. · 1 comment", "no text diff from GitHub · ^X O open PR"} {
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
	if a, b := strings.Index(v, "+here"), strings.Index(v, "A logo.png"); a < 0 || b < a {
		t.Errorf("one stream, the second file after the first:\n%s", v)
	}
	_, hunks, starts := m.diffLines(m.prPaneWidth())
	if len(hunks) != 2 || len(starts) != 2 || starts[0] != 0 {
		t.Fatalf("two hunks, two files: %v %v", hunks, starts)
	}
	m, _ = key(m, runes("]"))
	if m.prScr.diffScroll != hunks[0] {
		t.Errorf("] from the top goes to the first hunk: %d, %v", m.prScr.diffScroll, hunks)
	}
	m, _ = key(m, runes("]"))
	if m.prScr.diffScroll != hunks[1] || !strings.Contains(strip2(m.View()), "hunk 2/2") {
		t.Errorf("] the next hunk at the top: %d, %v", m.prScr.diffScroll, hunks)
	}
	m, _ = key(m, runes("["))
	if m.prScr.diffScroll != hunks[0] {
		t.Errorf("[ back a hunk: %d", m.prScr.diffScroll)
	}
	m, _ = key(m, runes("n"))
	if v := strip2(m.View()); m.prScr.diffScroll != starts[1] || !strings.Contains(v, "file 2/2 logo.png") {
		t.Errorf("n goes to the next file, its name in the heading: %d\n%s", m.prScr.diffScroll, v)
	}
	m, _ = key(m, runes("p"))
	if m.prScr.diffScroll != 0 {
		t.Errorf("p back to the first file: %d", m.prScr.diffScroll)
	}
	m, _ = key(m, runes("n"))
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyTab})
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyTab})
	if m.showingDiff() || cmd != nil {
		t.Fatalf("tab wraps back, reading nothing held current: diff %v", m.showingDiff())
	}
	if v := strip2(m.View()); !strings.Contains(v, "activity ·") {
		t.Errorf("the conversation again:\n%s", v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyShiftTab})
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyShiftTab})
	if cmd != nil || *files != 1 || m.prScr.diffScroll != starts[1] {
		t.Errorf("files held at the same head aren't read again, and the diff keeps its place: %d reads, scroll %d", *files, m.prScr.diffScroll)
	}
	m, cmd = key(m, runes("j"))
	m = runAll(t, m, cmd)
	if m.prScr.sel != boardFix || !m.showingDiff() || *files != 2 || m.prScr.diffScroll != 0 {
		t.Errorf("moving keeps the diff, reading the next PR's files from its top: %q %v %d %d", m.prScr.sel, m.showingDiff(), *files, m.prScr.diffScroll)
	}
}

// From the conversation, n (or ]) opens the diff.
func TestPRScreenNOpensTheDiff(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	files := stubFiles(t)
	m := openBoardKey(t, listModel(t))
	m, cmd := key(m, runes("n"))
	m = runAll(t, m, cmd)
	if !m.showingDiff() || *files != 1 || m.prScr.diffScroll != 0 {
		t.Errorf("n shows the diff from its top: %v %d %d", m.showingDiff(), *files, m.prScr.diffScroll)
	}
}

// Enter gives the right pane the keys: ↑↓ scroll it, ^P/^N move to the next
// PR in the same view, Esc gives the list the keys back. ^D scrolls the
// pane from the list too; Space only once the pane has the keys.
func TestPRScreenPaneKeys(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	stubFiles(t)
	m := listModel(t)
	m.height = 12 // the page longer than the pane
	m = openBoardKey(t, m)
	m, _ = key(m, runes(" "))
	if m.prScr.pane || m.prScr.pageScroll != 0 || !m.prMarks[boardReady] {
		t.Fatalf("space on the list marks, never scrolls: pane %v scroll %d marks %v", m.prScr.pane, m.prScr.pageScroll, m.prMarks)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m, _ = key(m, runes(" ")); !m.prScr.pane || m.prScr.pageScroll == 0 {
		t.Fatalf("space in the pane reads a page on: pane %v scroll %d", m.prScr.pane, m.prScr.pageScroll)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc}) // the list has the keys again
	m, _ = key(m, runes("b"))
	if m.prScr.pageScroll != 0 {
		t.Errorf("b back up: %d", m.prScr.pageScroll)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlD})
	if m.prScr.pageScroll == 0 {
		t.Error("^D half a page down from the list")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlU})
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m = runAll(t, m, cmd)
	if !m.prScr.pane || !strings.Contains(m.View(), "\033[1;7m conversation ") {
		t.Fatal("enter gives the pane the keys, its tab reversed")
	}
	m, _ = key(m, runes("j"))
	if m.prScr.pageScroll != 1 || m.prScr.sel != boardReady {
		t.Errorf("j scrolls the pane, not the list: %d %q", m.prScr.pageScroll, m.prScr.sel)
	}
	m, _ = key(m, runes("G"))
	if m.prScr.pageScroll < 2 {
		t.Errorf("G to the bottom: %d", m.prScr.pageScroll)
	}
	m, _ = key(m, runes("g"))
	if m.prScr.pageScroll != 0 {
		t.Errorf("g to the top: %d", m.prScr.pageScroll)
	}
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyCtrlN})
	m = runAll(t, m, cmd)
	if m.prScr.sel != boardFix || !m.prScr.pane {
		t.Errorf("^N the next PR, the pane keeping the keys: %q %v", m.prScr.sel, m.prScr.pane)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.prScr == nil || m.prScr.pane {
		t.Fatal("esc gives the list the keys back, the screen open")
	}
}

// Moving through the list waits for the selection to rest before asking
// GitHub, as the session preview does: the page saved on disk shows at
// once, a rest for a PR passed on the way asks nothing, and the one the
// selection rests on is read.
func TestPRScreenWaitsForTheSelectionToRest(t *testing.T) {
	stubBoard(t, false)
	calls := stubPage(t)
	m := openBoardKey(t, listModel(t))
	if len(*calls) != 1 {
		t.Fatalf("the first PR read on opening: %v", *calls)
	}
	oldC := cachedPRPage
	cachedPRPage = func(u string) (github.PRPage, bool) {
		if u != boardWait {
			return github.PRPage{}, false
		}
		return github.PRPage{URL: u, Body: "Saved description of the gadget.", Fetched: time.Now().Add(-time.Hour)}, true
	}
	defer func(d time.Duration) { previewDebounce, cachedPRPage = d, oldC }(previewDebounce)
	previewDebounce = time.Hour // the waits are fed back by hand
	m.prTab = partDesc
	m, first := key(m, runes("j"))
	m, second := key(m, runes("j"))
	if first == nil || second == nil || len(*calls) != 1 {
		t.Fatalf("each move starts a wait and reads nothing yet: %v", *calls)
	}
	if v := strip2(m.View()); m.prScr.sel != boardWait || !strings.Contains(v, "Saved description of the gadget.") {
		t.Errorf("the saved page shows at once:\n%s", v)
	}
	res, cmd := m.Update(prSettledMsg{boardFix})
	m = res.(model)
	if cmd != nil {
		t.Error("a wait for a PR passed on the way reads nothing")
	}
	res, cmd = m.Update(prSettledMsg{boardWait})
	m = res.(model)
	m = runAll(t, m, cmd)
	if len(*calls) != 2 || (*calls)[1].url != boardWait {
		t.Errorf("the PR the selection rests on is read: %v", *calls)
	}
}

// A click on the right pane gives it the keys; the wheel over the list
// moves the selection and starts its rest.
func TestPRScreenMouse(t *testing.T) {
	stubBoard(t, false)
	calls := stubPage(t)
	m := openBoardKey(t, listModel(t))
	res, cmd := m.Update(tea.MouseMsg{X: m.prListWidth() + 10, Y: 6, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	m = res.(model)
	res, cmd = m.Update(tea.MouseMsg{X: m.prListWidth() + 10, Y: 6, Button: tea.MouseButtonLeft, Action: tea.MouseActionRelease})
	m = res.(model)
	if !m.prScr.pane {
		t.Fatal("a click on the right pane gives it the keys")
	}
	res, cmd = m.Update(tea.MouseMsg{X: 2, Y: 6, Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
	m = res.(model)
	m = runAll(t, m, cmd)
	if m.prScr.sel != boardFix || len(*calls) != 2 || (*calls)[1].url != boardFix {
		t.Errorf("the wheel over the list moves and reads the next PR: %q %v", m.prScr.sel, *calls)
	}
}

// dividerColumn is each pane row's cell at the divider, with its colours,
// checking that no other bar is drawn beside it.
func dividerColumn(t *testing.T, m model) []string {
	t.Helper()
	lines := strings.Split(m.prScreenView(), "\n")
	lw := m.prListWidth()
	if got := ansi.Strip(ansi.Cut(lines[1], lw, lw+1)); got != "┬" {
		t.Fatalf("the divider joins the rule above it, got %q", got)
	}
	var out []string
	for i, l := range lines[2 : len(lines)-len(m.prFootLines())] {
		if beside := ansi.Strip(ansi.Cut(l, lw-1, lw)); strings.ContainsAny(beside, "│┃") {
			t.Errorf("row %d: a second bar beside the divider: %q", i, ansi.Strip(l))
		}
		out = append(out, ansi.Cut(l, lw, lw+1))
	}
	return out
}

// The list's scrollbar is the divider: one line the panes' full height, with
// the thumb on it only when the list doesn't fit, below the filter box.
func TestPRScreenScrollbarIsTheDivider(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	m := openBoardKey(t, listModel(t))
	thumbs := func(m model) (first, n int) {
		t.Helper()
		first = -1
		for i, c := range dividerColumn(t, m) {
			switch ansi.Strip(c) {
			case "┃":
				if first < 0 {
					first = i
				}
				n++
				if !strings.Contains(c, "\033[37m┃") {
					t.Errorf("row %d: the thumb is the main list's colour: %q", i, c)
				}
			case "│":
				if !strings.Contains(c, "\033[90m│") {
					t.Errorf("row %d: the divider is the main list's colour: %q", i, c)
				}
			default:
				t.Errorf("row %d: no divider: %q", i, c)
			}
		}
		return first, n
	}
	for _, w := range []int{80, 120, 200} {
		m.width, m.height = w, 40
		if _, n := thumbs(m); n != 0 {
			t.Errorf("%d columns: a list that fits has no thumb, got %d rows of it", w, n)
		}
		m.height = 14
		m.prScr.sel, m.prScr.top = boardReady, 0
		if first, n := thumbs(m); first != 0 || n == 0 {
			t.Errorf("%d columns: at the top the thumb starts the divider: row %d, %d rows", w, first, n)
		}
		m.prScr.sel, m.prScr.top = boardDraft, 99 // as far down as it goes
		rows := len(dividerColumn(t, m))
		if first, n := thumbs(m); n == 0 || first+n != rows {
			t.Errorf("%d columns: at the end the thumb ends the divider: row %d, %d of %d rows", w, first, n, rows)
		}
	}
	m.height = 14
	m.prScr.sel, m.prScr.top = boardReady, 0
	m.prScr.filter.SetValue("the") // three of the four
	if first, n := thumbs(m); first != 2 || n == 0 {
		t.Errorf("the thumb starts under the filter box: row %d, %d rows", first, n)
	}
}

// Moving the selection brings both of its rows into view, and its section's
// heading when it's the first under it, with the filter box open too; at the
// last PR the thumb reaches the bottom.
func TestPRScreenSelectionShowsWhole(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	m := openBoardKey(t, listModel(t))
	m.width, m.height = 189, 14
	for _, filter := range []string{"", "the"} { // "the" leaves out the draft
		m.prScr.filter.SetValue(filter)
		m.prScr.sel, m.prScr.top = boardReady, 0
		want := []struct{ url, name, second, heading string }{
			{boardReady, "add the widget", "#11 · a topic", "─ ready ─"},
			{boardFix, "fix the flaky widget", "#12 · conflicts", "─ needs you ─"},
			{boardWait, "tidy the gadget", "#13 · review required", "─ waiting ─"},
		}
		if filter == "" {
			want = append(want, struct{ url, name, second, heading string }{boardDraft, "sketch a gadget", "gadgets#14", "─ draft ─"})
		}
		check := func(i int) {
			t.Helper()
			w := want[i]
			if m.prScr.sel != w.url {
				t.Fatalf("filter %q: selected %q, want %q", filter, m.prScr.sel, w.url)
			}
			lines := strings.Split(ansi.Strip(m.prScreenView()), "\n")
			lines = lines[2 : len(lines)-len(m.prFootLines())]
			at := -1
			for j, l := range lines {
				lines[j] = ansi.Cut(l, 0, m.prListWidth())
				if strings.Contains(lines[j], w.name) {
					at = j
				}
			}
			if at < 1 || at+1 >= len(lines) || !strings.Contains(lines[at+1], w.second) || !strings.Contains(lines[at-1], w.heading) {
				t.Errorf("filter %q: %s isn't shown whole under its heading:\n%s", filter, w.name, strings.Join(lines, "\n"))
			}
		}
		check(0)
		for i := 1; i < len(want); i++ {
			m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
			check(i)
		}
		if col := dividerColumn(t, m); ansi.Strip(col[len(col)-1]) != "┃" {
			t.Errorf("filter %q: at the last PR the thumb reaches the bottom", filter)
		}
		for i := len(want) - 2; i >= 0; i-- {
			m, _ = key(m, tea.KeyMsg{Type: tea.KeyUp})
			check(i)
		}
	}
}

// A row's title has the column the scrollbar had.
func TestPRScreenListTextReachesTheDivider(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	m := openBoardKey(t, listModel(t))
	p := m.prs[boardReady]
	p.Title = strings.Repeat("w", 100)
	m.prs[boardReady] = p
	lw := m.prListWidth()
	for _, l := range strings.Split(ansi.Strip(m.prScreenView()), "\n") {
		if strings.Contains(l, "✓ www") && strings.Contains(l, "│") {
			if got := ansi.Cut(l, lw-1, lw+1); got != "w│" {
				t.Errorf("the title runs up to the divider, got %q", got)
			}
			return
		}
	}
	t.Error("no row for the PR")
}

// Either side of the divider belongs to its pane; the divider itself is the
// list's to the wheel and starts a drag on a press.
func TestPRScreenMouseBesideTheDivider(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	m := openBoardKey(t, listModel(t))
	lw := m.prListWidth()
	at := func(x, y int, b tea.MouseButton) {
		res, _ := m.Update(tea.MouseMsg{X: x, Y: y, Button: b, Action: tea.MouseActionPress})
		m = res.(model)
		if b == tea.MouseButtonLeft {
			res, _ = m.Update(tea.MouseMsg{X: x, Y: y, Button: b, Action: tea.MouseActionRelease})
			m = res.(model)
		}
	}
	y := 0 // the second PR's row
	for i, l := range strings.Split(ansi.Strip(m.prScreenView()), "\n") {
		if strings.Contains(ansi.Cut(l, 0, lw), "#12") {
			y = i
		}
	}
	at(lw, y, tea.MouseButtonLeft)
	if m.prScr.sel != boardReady || m.prScr.pane {
		t.Errorf("a click on the divider does nothing: %q, pane %v", m.prScr.sel, m.prScr.pane)
	}
	at(lw+1, y, tea.MouseButtonLeft)
	if m.prScr.sel != boardReady || !m.prScr.pane {
		t.Errorf("a click right of it gives the pane the keys: %q, pane %v", m.prScr.sel, m.prScr.pane)
	}
	at(lw, y, tea.MouseButtonLeft)
	if !m.prScr.pane {
		t.Error("a click on the divider leaves the keys with the pane")
	}
	at(lw-1, y, tea.MouseButtonLeft)
	if m.prScr.sel != boardFix || m.prScr.pane {
		t.Errorf("a click left of it selects the row: %q, pane %v", m.prScr.sel, m.prScr.pane)
	}
	at(lw, y, tea.MouseButtonWheelUp)
	if m.prScr.sel != boardReady {
		t.Errorf("the wheel over the divider moves the list: %q", m.prScr.sel)
	}
}

// A file over diffMaxLines is summarised, not drawn.
func TestPRScreenSummarisesALargeDiff(t *testing.T) {
	m := listModel(t)
	m.openPRScreen()
	m.prScr.sel, m.prTab = boardReady, partDiff
	m.prFiles = map[string]*prFilesState{boardReady: {at: time.Now(), files: []github.PRFile{
		{Path: "big.txt", Additions: diffMaxLines + 1, Patch: "@@ -0,0 +1 @@\n" + strings.Repeat("+x\n", diffMaxLines+1)}}}}
	lines, _, _ := m.diffLines(80)
	if len(lines) != 2 || !strings.Contains(lines[0], "big.txt") || !strings.Contains(lines[1], "too large to draw here") {
		t.Errorf("its header, then a summary: %q", lines)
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
	_, cmd = key(m, runes("o"))
	if cmd == nil {
		t.Fatal("o opens the selected PR")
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
	if v := strip2(m.View()); strings.Contains(v, "^X M merge") {
		t.Fatalf("idle board lists merge:\n%s", v)
	}
	m, cmd := chord(m, "m")
	if m.prAsk != nil || !acting(m, boardReady) {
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
	if !m.helpOpen || !strings.Contains(v, "PR list and pane") || !strings.Contains(v, "cycle conversation, description, diff and actions") {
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
	for _, s := range []string{"◷ outside change", "tool#7 · outside", "outside ccs watch's", "status outside ccs watch's --owner: checks not looked up"} {
		if !strings.Contains(v, s) {
			t.Errorf("%q missing:\n%s", s, v)
		}
	}
}

// A diff line longer than the pane wraps, so all of it can be read, and any
// of its rows takes a comment on that line.
func TestDiffWrapsLongLines(t *testing.T) {
	long := "\tconst sorted = [...items].sort((a, b) => a.sku.localeCompare(b.sku, \"en\", { numeric: true })) // 日本語"
	f := github.PRFile{Path: "app.ts", Patch: "@@ -4,1 +4,2 @@\n same\n+" + long + "\n" + `\ No newline at end of file`}
	const w = 50
	b := &diffBuild{prDiffCache: &prDiffCache{targets: map[int]diffTarget{}, threads: map[int]string{}}, w: w}
	b.file(f, nil)
	lines, targets := b.lines, b.targets
	var text string
	rows := 0
	for i, l := range lines {
		l = cleanLine(l)
		if ansi.StringWidth(l) > w {
			t.Errorf("row %d is over %d columns: %q", i, w, strip2(l))
		}
		if targets[i].line != 5 {
			continue
		}
		s := strip2(l)
		if rows > 0 && !strings.HasPrefix(s, strings.Repeat(" ", 13)) {
			t.Errorf("a wrapped row has no line number: %q", s)
		}
		text += s[13:]
		rows++
	}
	if want := expandTabs("+" + long)[1:]; rows < 3 || text != want {
		t.Errorf("%d rows hold the whole line:\n%q\n%q", rows, text, want)
	}
	if n := len(wrapCode("+"+strings.Repeat("x", 9000), 40)); n != diffWrapMax {
		t.Errorf("a minified line takes %d rows", n)
	}
	for _, narrow := range []int{1, 2, 4} { // never stuck
		wrapCode("+日本語 abc", narrow)
	}
}

// ^G in ^O opens the screen on the highlighted PR: at once when the list
// holds it, else once GitHub's answer does, unless you've moved on.
func TestPRScreenOpensOnTheHighlightedPR(t *testing.T) {
	stubBoard(t, true)
	stubPage(t)
	popup := func(pr string) model {
		m := listModel(t)
		for _, list := range [][]listItem{m.items, m.filtered} {
			for i := range list {
				list[i].conv.PRs = []string{pr}
			}
		}
		m = openPop(m)
		m.switchTab(tabPRs)
		if m.prRow() != pr {
			t.Fatalf("the popup is on %q", m.prRow())
		}
		return m
	}
	ctrlG := tea.KeyMsg{Type: tea.KeyCtrlG}

	m, cmd := key(popup(boardFix), ctrlG)
	if m = runAll(t, m, cmd); m.prScr.sel != boardFix {
		t.Errorf("from an empty list: on %s", m.prScr.sel)
	}
	board, prs := m.board, m.prs
	m = popup(boardWait)
	m.board, m.prs = board, prs
	if m, _ = key(m, ctrlG); m.prScr.sel != boardWait {
		t.Errorf("listed already: on %s", m.prScr.sel)
	}

	const other = "https://github.com/acme/widgets/pull/99"
	m = popup(other)
	m.board, m.prs = board, prs
	moved, cmd := key(m, ctrlG)
	if m = runAll(t, moved, cmd); m.prScr.sel != boardReady || !strings.Contains(m.prActNote, "widgets#99 isn't in this list") {
		t.Errorf("not one of yours: on %s, %q", m.prScr.sel, m.prActNote)
	}
	m = popup(boardFix)
	m.board, m.prs = board[:1:1], prs // the ready one alone, for now
	m.board[0], _ = moved.boardRow(boardReady)
	m, _ = key(m, ctrlG)
	m.prScr.want = boardFix
	m.selectPR(boardWait)
	if m.prScr.want != "" {
		t.Error("selecting another PR drops the wait for the first")
	}
}

// How long a PR has been open is at the right edge of its row whatever the
// width, and s puts the longest open first in each group.
func TestPRScreenAgesAndOldestFirst(t *testing.T) {
	stubBoard(t, true)
	stubPage(t)
	m := openBoardKey(t, listModel(t))
	now := time.Now()
	r, _ := m.boardRow(boardWait)
	r.Owners = []string{"a-session-with-a-name-far-too-long-for-its-row"}
	for _, w := range []int{27, 40, 57} {
		_, second := m.boardLines(r, "", now, w)
		if s := strip2(second); !strings.HasSuffix(s, " 2d") || ansi.StringWidth(s) != w {
			t.Errorf("%d columns: %q", w, s)
		}
	}

	const older = "https://github.com/acme/widgets/pull/20"
	m.board = append(m.board, github.PRRow{PR: older, Group: "waiting", CreatedAt: now.Add(-90 * time.Hour).UTC().Format(time.RFC3339)},
		github.PRRow{PR: "https://github.com/acme/widgets/pull/21", Group: "waiting"})
	order := func() string {
		var s []string
		for _, it := range m.boardItems() {
			s = append(s, github.PRName(it.url))
		}
		return strings.Join(s, " ")
	}
	usual := "widgets#11 widgets#12 gadgets#13 widgets#20 widgets#21 gadgets#14"
	if order() != usual {
		t.Fatalf("usual order: %s", order())
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	sel := m.prScr.sel
	m, _ = key(m, runes("s"))
	if order() != "widgets#11 widgets#12 widgets#20 gadgets#13 widgets#21 gadgets#14" {
		t.Errorf("oldest first in each group, one of unknown age last: %s", order())
	}
	if m.prScr.sel != sel || !strings.Contains(strip2(m.View()), "oldest first") {
		t.Errorf("the selection stays (%s) and the title says the order", m.prScr.sel)
	}
	if m, _ = key(m, runes("s")); order() != usual {
		t.Errorf("s again: %s", order())
	}
}

func TestPRReviewHintsExplainChanges(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	m := openBoardKey(t, listModel(t))
	for _, w := range []int{190, 80} {
		m.width = w
		h := strip2(m.prScreenHints())
		if !strings.Contains(h, "x request changes") || ansi.StringWidth(h) >= w || w == 190 && !strings.Contains(h, "n show diff") {
			t.Errorf("%d: %s", w, h)
		}
	}
}

func TestPRScreenQuietBoard(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	m := openBoardKey(t, listModel(t))
	for _, w := range []int{48, 80, 170} {
		m.width = w
		if len(m.prFootLines()) != 1 || m.sideRows() != m.height-sideHead-1 {
			t.Fatal("idle shortcuts took pane rows")
		}
		mid, _ := key(m, tea.KeyMsg{Type: tea.KeyCtrlX})
		rows := mid.boardChordRows()
		if len(rows) == 0 || mid.sideRows() != m.sideRows() {
			t.Fatal("missing chord or moved panes")
		}
		lines := strings.Split(mid.prScreenView(), "\n")
		for i, row := range rows {
			if lines[i] != row || ansi.StringWidth(row) > w {
				t.Fatalf("header at %d: %q", w, row)
			}
		}
		if h := strings.Join(strings.Fields(strip2(strings.Join(rows, " "))), " "); !strings.Contains(h, "M merge") || !strings.Contains(h, "O open") {
			t.Fatal(h)
		}
	}
}
