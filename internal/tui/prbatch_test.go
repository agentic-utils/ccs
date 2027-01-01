package tui

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
)

const (
	batchTwo  = "https://github.com/o/r/pull/8"
	batchFix  = "https://github.com/o/r/pull/9"
	batchLong = "a made-up change whose title goes on for longer than a narrow popup is wide, to its very last word"
)

// batchModel is hubModel with a second ready PR and one with conflicts.
func batchModel(t *testing.T) model {
	t.Helper()
	m := hubModel(t)
	m.width, m.height = 120, 40
	m.prs[batchTwo] = github.PRInfo{State: "OPEN", MergeState: "CLEAN", Head: "abc123", Title: "another change"}
	m.prs[batchFix] = github.PRInfo{State: "OPEN", MergeState: "DIRTY", Title: "a clash"}
	for _, list := range [][]listItem{m.items, m.filtered} {
		for i := range list {
			if list[i].conv.SessionID == "o" {
				list[i].conv.PRs = []string{hubPR, batchTwo, batchFix}
			}
		}
	}
	return m
}

// stubPlan answers the plan with every PR asked about but those in left,
// and records what was asked.
func stubPlan(t *testing.T, left ...github.MergeLeft) *[]string {
	t.Helper()
	old := prPlanMerges
	asked := &[]string{}
	prPlanMerges = func(urls []string) github.MergePlan {
		*asked = urls
		p := github.MergePlan{Left: left}
		for _, u := range urls {
			if !slices.ContainsFunc(left, func(l github.MergeLeft) bool { return l.URL == u }) {
				p.PRs = append(p.PRs, github.MergeItem{URL: u, Title: batchLong, Base: "production", Head: "abc"})
			}
		}
		return p
	}
	t.Cleanup(func() { prPlanMerges = old })
	return asked
}

// stubMergeGH has GitHub merge whatever gh is asked to, but fail; it
// returns the commands run.
func stubMergeGH(t *testing.T, fail string) func() [][]string {
	t.Helper()
	oldGH, oldLook := github.PRActGH, github.MergeLookup
	var mu sync.Mutex
	var ran [][]string
	merged := map[string]bool{}
	github.PRActGH = func(args ...string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		ran = append(ran, args)
		if args[2] == fail {
			return nil, errorString("made-up refusal")
		}
		merged[args[2]] = true
		return nil, nil
	}
	github.MergeLookup = func(urls []string) (map[string]github.PRInfo, error) {
		mu.Lock()
		defer mu.Unlock()
		out := map[string]github.PRInfo{}
		for _, u := range urls {
			p := github.PRInfo{State: "OPEN", MergeState: "CLEAN", Head: "abc", BaseRef: "production"}
			if merged[u] {
				p.State = "MERGED"
			}
			out[u] = p
		}
		return out, nil
	}
	t.Cleanup(func() {
		if r := activeMerges.Swap(nil); r != nil {
			r.Stop()
			<-r.Done()
		}
		github.PRActGH, github.MergeLookup = oldGH, oldLook
	})
	return func() [][]string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(ran)
	}
}

var spaceKey = tea.KeyMsg{Type: tea.KeySpace, Runes: []rune(" ")}

// onRow highlights u in the PRs tab.
func onRow(t *testing.T, m model, u string) model {
	t.Helper()
	if m.prListed(u) {
		m.selectPR(u)
	}
	if m.prRow() != u {
		t.Fatalf("no row for %s", u)
	}
	return m
}

// settled is m with the popup's key grace over.
func settled(m model) model {
	m.prBatch.shown = time.Now().Add(-2 * updateKeyGrace)
	return m
}

func TestMarkingReadyPRs(t *testing.T) {
	m := openPop(batchModel(t))
	if len(m.prMarks) != 0 || strings.Contains(strip2(m.View()), "marked") {
		t.Fatal("nothing is marked to begin with")
	}
	m, _ = key(onRow(t, m, hubPR), spaceKey)
	v := strip2(m.View())
	if !m.prMarks[hubPR] || !strings.Contains(v, "* ✓") || !strings.Contains(v, "PRs 3 (1 marked)") || !strings.Contains(prChordView(m), "M merge 1 marked") {
		t.Fatalf("space marks it, shown without colour and counted:\n%s", v)
	}
	if m.prScr.filter.Value() != "" {
		t.Error("the space isn't typed in the filter")
	}
	m, _ = key(m, spaceKey)
	if len(m.prMarks) != 0 {
		t.Error("space again unmarks it")
	}
	m, _ = key(onRow(t, m, batchFix), spaceKey)
	if len(m.prMarks) != 0 || !strings.Contains(m.prActNote, "r#9 can't be marked: conflicts") {
		t.Errorf("one that isn't ready is refused, saying why: %v %q", m.prMarks, m.prActNote)
	}
	m, _ = chord(m, "a")
	if len(m.prMarks) != 2 || m.prMarks[batchFix] {
		t.Errorf("^X A marks every ready one: %v", m.prMarks)
	}
	m, _ = chord(m, "a")
	if len(m.prMarks) != 0 {
		t.Errorf("and again unmarks them: %v", m.prMarks)
	}

	// With text in the filter a space is text, and ^X space marks.
	m = listType(listType(m, "/"), "change")
	m, _ = key(m, spaceKey)
	if m.prScr.filter.Value() != "change " || len(m.prMarks) != 0 {
		t.Errorf("space types in a filter with text: %q %v", m.prScr.filter.Value(), m.prMarks)
	}
	m, _ = chord(m, " ")
	if len(m.prMarks) != 1 || m.prScr.filter.Value() != "change " {
		t.Errorf("^X space marks: %v %q", m.prMarks, m.prScr.filter.Value())
	}
	m.closePopup()
	if len(m.prMarks) != 0 {
		t.Error("marks go with the popup")
	}
}

func TestOverviewHintsWithAFilterTyped(t *testing.T) {
	m := openPop(batchModel(t))
	if v := strip2(m.View()); strings.Contains(v, "space mark") || strings.Contains(v, "^O close") || !strings.Contains(prChordView(m), "space mark") {
		t.Fatalf("mark keys only appear after ^X:\n%s", v)
	}
	m = listType(listType(m, "/"), "another")
	v := strip2(m.View())
	if !strings.Contains(prChordView(m), "space mark") || !strings.Contains(v, "esc done") {
		t.Fatalf("with a filter, the hints name the keys that work:\n%s", v)
	}
	m, _ = chord(m, " ")
	if v := strip2(m.View()); !m.prMarks[batchTwo] || !strings.Contains(prChordView(m), "space unmark") {
		t.Fatalf("and they do:\n%s", v)
	}
	mid, _ := key(m, tea.KeyMsg{Type: tea.KeyCtrlX})
	if v := strip2(mid.View()); !strings.Contains(v, "space unmark") || strings.Contains(v, "^X space") {
		t.Errorf("after ^X, the rest of the chord alone:\n%s", v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if !m.linksOpen || m.prScr.filter.Value() != "" || m.prRow() != batchTwo || !m.prMarks[batchTwo] {
		t.Fatalf("esc clears the filter, keeping the row and its mark: open %v, %q on %q", m.linksOpen, m.prScr.filter.Value(), m.prRow())
	}
	if m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc}); m.linksOpen {
		t.Error("esc again closes the popup")
	}
}

func TestEscClearsAListsFilterFirst(t *testing.T) {
	m := openPop(batchModel(t))
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyTab})
	if !isListTab(m.linksTab) {
		t.Fatalf("on %s, not a list", m.linksTab)
	}
	m = listType(m, "nothing like it")
	if m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc}); !m.linksOpen || m.linksInput.Value() != "" {
		t.Error("esc clears a list's filter too")
	}
	if m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc}); m.linksOpen {
		t.Error("then closes the popup")
	}
}

func TestMarkingOnThePRScreen(t *testing.T) {
	stubBoard(t, true)
	stubPage(t)
	asked := stubPlan(t)
	m := openBoardKey(t, listModel(t))
	m, _ = key(m, spaceKey)
	if v := strip2(m.View()); !m.prMarks[boardReady] || !strings.Contains(v, "4 (1 marked)") || !strings.Contains(v, "› * ✓") || strings.Contains(v, "space unmark") {
		t.Fatalf("space marks the selected PR, as in ^O:\n%s", v)
	}
	if m, _ = key(m, spaceKey); len(m.prMarks) != 0 {
		t.Error("space again unmarks it")
	}
	if m, _ = key(m, runes("m")); !m.prMarks[boardReady] {
		t.Error("m still marks too")
	}
	in, _ := key(m, tea.KeyMsg{Type: tea.KeyEnter}) // into the right pane
	if in, _ = key(in, spaceKey); !in.prScr.pane || !in.prMarks[boardReady] {
		t.Error("in the right pane space reads on, marking nothing")
	}
	m, _ = key(m, runes("M"))
	if len(m.prMarks) != 0 {
		t.Error("M with every ready one marked unmarks them")
	}
	m, _ = key(m, runes("M"))
	m, cmd := chord(m, "m")
	m = runCmd(t, m, cmd)
	if !slices.Equal(*asked, []string{boardReady}) || m.prBatch == nil || m.prBatch.phase != batchAsking {
		t.Errorf("^X M asks about the ready section's: %v", *asked)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlG})
	if m.prScr != nil || len(m.prMarks) != 0 {
		t.Error("closing the screen drops the marks")
	}
}

// With every marked PR hidden, ^X A marks the ones shown, so the note can't
// offer it as the way to unmark.
func TestHiddenMarksNoteIsTrue(t *testing.T) {
	stubPlan(t)
	m, _ := key(onRow(t, openPop(batchModel(t)), hubPR), spaceKey)
	m = listType(listType(m, "/"), "another") // hides it, showing one that is ready and unmarked
	m, _ = chord(m, "m")
	if m.prBatch != nil || !strings.Contains(m.prActNote, "the filter hides 1 marked PR (r#7)") {
		t.Fatalf("nothing shown is marked, so nothing merges: %q", m.prActNote)
	}
	if strings.Contains(m.prActNote, "^X A") || !strings.Contains(m.prActNote, "Clear the filter to merge or unmark it") {
		t.Errorf("the way out it names has to work: %q", m.prActNote)
	}
	m.prScr.filter.SetValue("")
	m, _ = chord(m, "m")
	if m.prBatch == nil {
		t.Error("and with the filter cleared, ^X M asks about it")
	}
}

// While ^G's filter box has the keys, every hint under it works there.
func TestPRFilterBoxHintsAreTrue(t *testing.T) {
	stubBoard(t, true)
	stubPage(t)
	m := openBoardKey(t, listModel(t))
	m, _ = key(m, runes("/"))
	foot := func(m model) string { return strip2(strings.Join(m.prFootLines(), "\n")) }
	if v := foot(m); strings.Contains(v, "^X space mark") || !strings.Contains(v, "^G close  ? help") {
		t.Fatalf("an empty filter box:\n%s", v)
	}
	if h, _ := key(m, runes("?")); !h.helpOpen || h.prScr.filter.Value() != "" {
		t.Error("? is help on an empty box, as in the search")
	}
	m = typeIn(m, "widget")
	if v := foot(m); strings.Contains(v, "? help") || !strings.Contains(v, "^G close") {
		t.Errorf("with text in it ? is typed, so it isn't offered:\n%s", v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	m, _ = chord(m, " ")
	if len(m.prMarks) != 1 || m.prScr.filter.Value() != "widget" {
		t.Errorf("^X space marks: %v, filter %q", m.prMarks, m.prScr.filter.Value())
	}
	if out, _ := key(m, tea.KeyMsg{Type: tea.KeyCtrlG}); out.prScr != nil {
		t.Error("^G closes the screen from the filter box")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc}) // leaves the box, its text kept
	if v := foot(m); !strings.Contains(v, "esc clear filter") || strings.Contains(v, "esc back") {
		t.Errorf("esc clears the filter next, and the hint says so:\n%s", v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if v := foot(m); m.prScr == nil || m.prScr.filter.Value() != "" || strings.Contains(v, "esc back") {
		t.Errorf("and then goes back:\n%s", v)
	}
}

func TestMergeKeyWithoutMarksIsAsBefore(t *testing.T) {
	ran := stubPRAct(t, "MERGED", nil)
	m := onRow(t, openPop(batchModel(t)), hubPR)
	m, cmd := chord(m, "m")
	m = runCmd(t, m, cmd)
	if m.prBatch != nil || !slices.Equal(*ran, []github.PRAction{github.ActMerge}) {
		t.Errorf("one PR, merged as ever: %v", *ran)
	}
}

func TestMergeMarkedAsksOnceThenMerges(t *testing.T) {
	stubPlan(t, github.MergeLeft{URL: batchTwo, Why: "a made-up reason"})
	ran := stubMergeGH(t, "")
	m, _ := chord(openPop(batchModel(t)), "a")
	m, cmd := chord(m, "m")
	if m.prBatch == nil || !strings.Contains(strip2(m.View()), "asking GitHub about them") {
		t.Fatal("the popup says it's asking")
	}
	m = runCmd(t, m, cmd)
	v := strip2(m.View())
	for _, want := range []string{"Merge 1 PR, each with a merge commit?", "r#7 into production", "to its very last ", "│    word ", "Left out:", "r#8: a made-up reason", "y merge them"} {
		if !strings.Contains(v, want) {
			t.Errorf("the question lacks %q:\n%s", want, v)
		}
	}
	m, cmd = key(m, runes("y"))
	if cmd != nil || m.prBatch.phase != batchAsking {
		t.Fatal("a y already on its way when the question appeared doesn't answer it")
	}
	m, cmd = key(settled(m), tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil || m.prBatch.phase != batchAsking || len(ran()) != 0 {
		t.Fatal("only y answers it")
	}
	if m.updateBlocker() == "" {
		t.Error("an update waits for the popup")
	}
	m, cmd = key(settled(m), runes("y"))
	m = runAll(t, m, cmd)
	if v := strip2(m.View()); m.prBatch.phase != batchDone || !strings.Contains(v, "1 PR merged, 1 skipped") || !strings.Contains(v, "r#8 left out: a made-up reason") {
		t.Fatalf("the results, naming what was left out:\n%s", v)
	}
	if got := ran(); len(got) != 1 || !slices.Equal(got[0], []string{"pr", "merge", hubPR, "--merge", "--match-head-commit", "abc"}) {
		t.Errorf("ran %v", got)
	}
	if m.prs[hubPR].State != "MERGED" || len(m.prMarks) != 0 || activeMerges.Load() != nil {
		t.Errorf("the list has it merged, unmarked: %+v %v", m.prs[hubPR], m.prMarks)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.prBatch == nil {
		t.Fatal("an esc meant to stop the run doesn't close its results")
	}
	m, _ = key(settled(m), tea.KeyMsg{Type: tea.KeyEsc})
	if m.prBatch != nil || !m.linksOpen || m.updateBlocker() != "" {
		t.Error("esc closes the results, back to the popup")
	}
}

// A merge can end before the run is first read: the list still hears of it.
func TestMergeEndedBeforeTheFirstReadIsKept(t *testing.T) {
	stubMergeGH(t, "")
	m := batchModel(t)
	b := &prBatch{run: github.StartMerges(github.MergePlan{PRs: []github.MergeItem{{URL: hubPR, Base: "production", Head: "abc"}}}, 1)}
	<-b.run.Done()
	m.readBatch(b)
	if got := m.prs[hubPR].State; got != "MERGED" {
		t.Errorf("the list has it %s", got)
	}
}

func TestMergeMarkedCancelled(t *testing.T) {
	stubPlan(t)
	ran := stubMergeGH(t, "")
	m, _ := chord(openPop(batchModel(t)), "a")
	m, cmd := chord(m, "m")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc}) // while GitHub is being asked
	m = runCmd(t, m, cmd)
	if m.prBatch != nil {
		t.Fatal("a plan that lands after esc asks nothing")
	}
	m, cmd = chord(m, "m")
	m = runCmd(t, m, cmd)
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.prBatch != nil || len(ran()) != 0 || len(m.prMarks) != 2 {
		t.Errorf("esc merges nothing and keeps the marks: %v %v", ran(), m.prMarks)
	}
}

func TestMergeMarkedFailureIsListed(t *testing.T) {
	stubPlan(t)
	stubMergeGH(t, hubPR)
	m, _ := chord(openPop(batchModel(t)), "a")
	m, cmd := chord(m, "m")
	m = runCmd(t, m, cmd)
	m, cmd = key(settled(m), runes("y"))
	m = runAll(t, m, cmd)
	if v := strip2(m.View()); !strings.Contains(v, "1 PR merged, 1 failed") || !strings.Contains(v, "r#7 failed: made-up refusal") || !strings.Contains(v, "r#8 merged") {
		t.Errorf("each outcome with its reason:\n%s", v)
	}
}

// A list taller or wider than the screen is scrolled, never cut, and y
// shows the rest before it answers.
func TestMergeQuestionIsReadWhole(t *testing.T) {
	for _, w := range []int{50, 80, 120, 200} {
		m := batchModel(t)
		m.width, m.height = w, 20
		b := &prBatch{phase: batchAsking, shown: time.Now().Add(-time.Hour)}
		for i := range 30 {
			b.plan.PRs = append(b.plan.PRs, github.MergeItem{URL: fmt.Sprintf("https://github.com/o/r/pull/%d", 100+i), Title: batchLong, Base: "main"})
		}
		m.prBatch = b
		seen := ""
		for range 200 {
			v := m.View()
			for _, l := range strings.Split(v, "\n") {
				if ansi.StringWidth(l) > w {
					t.Fatalf("%d columns: a row is %d wide", w, ansi.StringWidth(l))
				}
			}
			if !strings.Contains(strip2(v), "n/esc cancel") {
				t.Fatalf("%d columns: the keys are off screen:\n%s", w, strip2(v))
			}
			seen += strip2(v)
			if m.batchView().atEnd() {
				break
			}
			if !strings.Contains(strip2(v), "y show the rest") {
				t.Fatalf("%d columns: y says it shows the rest:\n%s", w, strip2(v))
			}
			m, _ = key(m, runes("y"))
			if m.prBatch.phase != batchAsking {
				t.Fatalf("%d columns: y answered before the end was shown", w)
			}
		}
		if strings.Contains(seen, "…") {
			t.Errorf("%d columns: something is cut", w)
		}
		for i := range 30 {
			if !strings.Contains(seen, fmt.Sprintf("r#%d into main", 100+i)) {
				t.Errorf("%d columns: r#%d never shown", w, 100+i)
			}
		}
	}
}

// y held down shows the rest of the list and stops there: only a y pressed
// again merges.
func TestHoldingYNeverMerges(t *testing.T) {
	old := answerPause
	t.Cleanup(func() { answerPause = old })
	answerPause = time.Minute
	m := batchModel(t)
	m.width, m.height = 80, 20
	b := &prBatch{phase: batchAsking, shown: time.Now().Add(-time.Hour)}
	for i := range 30 {
		b.plan.PRs = append(b.plan.PRs, github.MergeItem{URL: fmt.Sprintf("https://github.com/o/r/pull/%d", 100+i), Title: batchLong, Base: "main"})
	}
	m.prBatch = b
	for range 200 {
		m, _ = key(m, runes("y"))
	}
	if m.prBatch.phase != batchAsking || m.prBatch.run != nil {
		t.Fatal("held down, y merged them")
	}
	top := m.batchView().top
	for range 200 { // the arrows may be held
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	}
	if !m.batchView().atEnd() || m.batchView().top == top {
		t.Error("↓ held down scrolls to the end")
	}
}

func TestQuittingWaitsForTheMergeUnderWay(t *testing.T) {
	stubPlan(t)
	ran := stubMergeGH(t, "")
	gh, hold, started := github.PRActGH, make(chan struct{}), make(chan struct{}, 2)
	github.PRActGH = func(args ...string) ([]byte, error) {
		started <- struct{}{}
		<-hold
		return gh(args...)
	}
	m, _ := chord(openPop(batchModel(t)), "a")
	m, cmd := chord(m, "m")
	m = runCmd(t, m, cmd)
	m, _ = key(settled(m), runes("y"))
	<-started
	run := m.prBatch.run
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlC})
	if !m.quitting {
		t.Fatal("^C quits")
	}
	run.Stop() // as finishMerges does first; here, before the merge is let go
	close(hold)
	finishMerges()
	p := run.Progress()
	if len(ran()) != 1 || p[0].State != github.MergeMerged || p[1].State != github.MergeSkipped {
		t.Errorf("the one under way is seen through, the other left alone: %v %+v", ran(), p)
	}
}

func TestMergeResultsNameTheQueued(t *testing.T) {
	m := batchModel(t)
	m.prBatch = &prBatch{phase: batchDone, prs: []github.MergeProgress{
		{MergeItem: github.MergeItem{URL: hubPR}, State: github.MergeInQueue},
		{MergeItem: github.MergeItem{URL: batchTwo}, State: github.MergeMerged},
	}}
	v := strip2(m.batchPopup())
	for _, s := range []string{"1 PR merged, 1 queued to merge", "r#7 queued to merge: GitHub merges it"} {
		if !strings.Contains(v, s) {
			t.Errorf("the results say %q:\n%s", s, v)
		}
	}
}

// A filter over marked PRs: a mark it hides is counted, never merged, and
// the mark-all key clears it too, always saying what it did.
func TestMarksTheFilterHides(t *testing.T) {
	stubBoard(t, true)
	stubPage(t)
	asked := stubPlan(t)
	m := openBoardKey(t, listModel(t))
	wait := m.prs[boardWait] // a second ready one
	wait.MergeState, wait.Review = "CLEAN", ""
	m.prs[boardWait] = wait
	filter := func(m model, s string) model {
		m.prScr.filter.SetValue(s)
		m.screenFilterChanged() // as when typing, move to the matching row before invoking the chord
		return m
	}

	m, _ = chord(m, "a")
	mid, _ := key(m, tea.KeyMsg{Type: tea.KeyCtrlX})
	if len(m.prMarks) != 2 || !strings.Contains(strip2(mid.View()), "M merge 2 marked") {
		t.Fatalf("^X A marks as in ^O, and says so: %v\n%s", m.prMarks, strip2(m.View()))
	}
	m = filter(m, "gadget")
	if v := strip2(m.View()); !strings.Contains(v, "2 of 4 (2 marked, 1 hidden)") {
		t.Errorf("the title counts what the filter shows and hides:\n%s", v)
	}
	m, cmd := chord(m, "m")
	m = runCmd(t, m, cmd)
	if !slices.Equal(*asked, []string{boardWait}) {
		t.Errorf("only the mark on screen is asked about: %v", *asked)
	}
	if v := strip2(m.View()); !strings.Contains(v, "Left out:") || !strings.Contains(v, "the filter hides it") {
		t.Errorf("the question names the hidden one as left out:\n%s", v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})

	m = filter(m, "sketch")
	*asked = nil
	m, cmd = chord(m, "m")
	if cmd != nil || m.prBatch != nil || !strings.Contains(m.prActNote, "nothing merged: the filter hides 2 marked PRs") {
		t.Errorf("with every mark hidden it says so: %q", m.prActNote)
	}
	m, _ = chord(m, "a")
	if len(m.prMarks) != 0 || m.prActNote != "2 PRs unmarked, 2 of them hidden by the filter" {
		t.Errorf("unmark all unmarks all: %v %q", m.prMarks, m.prActNote)
	}
}

func TestPastedPRFilterTargetsOnlyVisibleRow(t *testing.T) {
	for _, query := range []string{"another", "missing-xyz"} {
		t.Run(query, func(t *testing.T) {
			stubMerges(t, github.RepoMerges{Merge: true}, true, nil)
			stubPRActMethods(t, nil)
			m := onRow(t, openPop(batchModel(t)), hubPR)
			m = listType(m, "/")
			if m.prScr == nil || !m.prScr.filtering {
				t.Fatal("not filtering")
			}
			m = pasteText(t, m, query)
			m = keyType(m, tea.KeyEnter)
			want := batchTwo
			if query != "another" {
				want = ""
			}
			if got := m.prRow(); got != want {
				t.Errorf("pasted %q, selected %q, want %q", query, got, want)
			}
			// Inspect the selected action without executing a command.
			m, _ = chord(m, "m")
			if _, ok := m.prActing[hubPR]; ok {
				t.Error("merge started for hidden PR")
			}
			if want != "" {
				if _, ok := m.prActing[want]; !ok {
					t.Error("visible result was not the target")
				}
			}
		})
	}
}

func TestScreenFilterKeepsOnlyVisibleTargets(t *testing.T) {
	for _, query := range []string{"another", "missing-xyz", "change"} {
		m := onRow(t, openPop(batchModel(t)), hubPR)
		m.prScr.navigating = true
		m.prScr.top = 20
		m.prScr.filter.SetValue(query)
		m.screenFilterChanged()
		want := ""
		if rows := m.screenRows(); len(rows) > 0 {
			want = rows[m.screenCursor(rows)].url
		}
		if m.prRow() != want || m.prScr.navigating || m.prScr.top != 0 {
			t.Errorf("%q: selected %q instead of %q, navigating %v, top %d", query, m.prRow(), want, m.prScr.navigating, m.prScr.top)
		}
	}
}

func TestWebBatchConfirmation(t *testing.T) {
	for _, screen := range []string{"board", "session", "list"} {
		for _, mode := range []string{"replaced", "planned", "moved", "resized", "short page", "current", "missing"} {
			t.Run(screen+"/"+mode, func(t *testing.T) {
				stubMergeGH(t, "")
				m := batchModel(t)
				switch screen {
				case "board":
					stubBoard(t, false)
					stubPage(t)
					m = openBoardKey(t, m)
				case "session":
					m = openPop(m)
				}
				show := func(url string) {
					m.prMarks = map[string]bool{url: true}
					m.prBatch = &prBatch{phase: batchAsking, urls: []string{url}, plan: github.MergePlan{PRs: []github.MergeItem{{URL: url, Title: batchLong, Base: "production", Head: "abc"}}}}
					m = settled(m)
				}
				show(hubPR)
				size := webSize{140, 45, 94, 40}
				switch mode {
				case "planned":
					m.prBatch.phase = batchPlanning
				case "short page", "moved", "resized":
					size = webSize{68, 24, 43, 12}
					m.prBatch.plan.PRs = append(m.prBatch.plan.PRs, github.MergeItem{URL: batchTwo, Title: batchLong, Base: "production", Head: "abc"})
				}
				s := m.webSnapshot(webSnapReq{force: true, topCols: size.width, listCols: size.list, paneCols: size.pane, rows: size.rows})
				seen := s.focus
				if s.screen != nil {
					seen = s.screen.focus
				}
				if seen == "" {
					t.Fatal("no focus for merge popup")
				}
				if mode == "short page" && !strings.Contains(strip2(strings.Join(s.modal, " ")), "show the rest") {
					t.Fatalf("expected a short page: %v", s.modal)
				}
				switch mode {
				case "replaced":
					m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
					show(batchTwo)
				case "planned":
					m.prBatch.phase = batchAsking
					m = settled(m)
				case "moved":
					m.prBatch.top = 100
				case "resized":
					size = webSize{140, 45, 94, 40}
				case "missing":
					seen = ""
				}
				done := make(chan bool, 1)
				n, _ := m.Update(webKeyMsg{key: runes("y"), size: size, focus: seen, reader: "one", done: done})
				after := n.(model)
				ok := <-done
				if after.width != m.width || after.height != m.height {
					t.Error("changed terminal size")
				}
				switch mode {
				case "current":
					if !ok || after.prBatch.phase != batchRunning {
						t.Fatal("fresh confirmation rejected")
					}
				case "short page":
					if !ok || after.prBatch.phase != batchAsking || after.prBatch.top == 0 {
						t.Error("show the rest did not just page")
					}
				default:
					if ok || after.prBatch.phase != batchAsking || after.prBatch.run != nil {
						t.Error("old frame allowed to confirm")
					}
				}
			})
		}
	}
}
