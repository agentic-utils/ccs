package tui

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
)

const hubPR = "https://github.com/o/r/pull/7"

// stubPRAct replaces prActRun, recording each action; the PR is in state
// after once it's done.
func stubPRAct(t *testing.T, after string, err error) *[]github.PRAction {
	t.Helper()
	old := prActRun
	ran := &[]github.PRAction{}
	prActRun = func(a github.PRAction, u string, method github.MergeMethod, head string) github.PRActResult {
		*ran = append(*ran, a)
		if err != nil {
			return github.PRActResult{Err: err}
		}
		return github.PRActResult{Info: github.PRInfo{State: after, Title: "made-up change"}, InfoOK: true, Told: []string{"worker"}}
	}
	t.Cleanup(func() { prActRun = old })
	return ran
}

// runCmd runs cmd and feeds what it says back to the model.
func runCmd(t *testing.T, m model, cmd tea.Cmd) model {
	t.Helper()
	if cmd == nil {
		t.Fatal("no command to run")
	}
	res, _ := m.Update(cmd())
	return res.(model)
}

func yes(m model) (model, tea.Cmd) {
	return key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
}

// heldPR is the made-up PR held back by branch protection: a review
// required.
var heldPR = github.PRInfo{State: "OPEN", MergeState: "BLOCKED", Head: "abc123", Review: "REVIEW_REQUIRED", Title: "made-up change"}

func TestPRMergeSaysQueuedNotMerged(t *testing.T) {
	old := prActRun
	t.Cleanup(func() { prActRun = old })
	info := github.PRInfo{State: "OPEN", MergeState: "CLEAN", Head: "abc123", Queued: true, HasQueue: true, Title: "made-up change"}
	prActRun = func(github.PRAction, string, github.MergeMethod, string) github.PRActResult {
		return github.PRActResult{Info: info, InfoOK: true, Landing: github.LandingQueued}
	}
	m, cmd := chord(openPop(hubModel(t)), "m")
	m = runCmd(t, m, cmd)
	if o := m.prDone[hubPR]; o.bad || !strings.Contains(o.note, "r#7 queued to merge") || strings.Contains(o.note, "merged") {
		t.Errorf("queued, not merged: %+v", o)
	}
	m, cmd = chord(m, "m")
	if cmd != nil || m.prAsk != nil || !strings.Contains(m.prActNote, "already queued to merge") {
		t.Errorf("a queued PR isn't merged again: %q %+v", m.prActNote, m.prAsk)
	}
}

func prChordView(m model) string {
	mid, _ := key(m, tea.KeyMsg{Type: tea.KeyCtrlX})
	return strip2(mid.View())
}

func TestPRMergeReadyRunsAtOnceAndRefreshes(t *testing.T) {
	ran := stubPRAct(t, "MERGED", nil)
	m := openPop(hubModel(t))
	v := prChordView(m)
	for _, s := range []string{"M merge", "C close", "O open", "S its session"} {
		if !strings.Contains(v, s) {
			t.Errorf("a ready PR's row offers %q:\n%s", s, v)
		}
	}
	if strings.Contains(v, "admin merge") {
		t.Errorf("no separate admin merge key:\n%s", v)
	}
	m, cmd := chord(m, "m")
	if m.prAsk != nil || cmd == nil || !acting(m, hubPR) {
		t.Fatalf("^X M on a ready PR merges it at once, asking nothing: %+v", m.prAsk)
	}
	m = runCmd(t, m, cmd)
	if len(*ran) != 1 || (*ran)[0] != github.ActMerge {
		t.Errorf("one merge ran: %v", *ran)
	}
	if len(m.prActing) != 0 || m.prs[hubPR].State != "MERGED" || !strings.Contains(m.prDone[hubPR].note, "r#7 merged; told worker") {
		t.Errorf("its outcome shows and its row is refreshed: %q %+v", m.prDone[hubPR].note, m.prs[hubPR])
	}
	if !m.linksOpen {
		t.Error("the popup stays open")
	}
}

func TestPRMergeWhileChecksRunTurnsOnAutoMergeAtOnce(t *testing.T) {
	ran := stubPRAct(t, "OPEN", nil)
	m := hubModel(t)
	m.prs[hubPR] = github.PRInfo{State: "OPEN", MergeState: "BLOCKED", Head: "abc123", Checks: "PENDING", Title: "made-up change"}
	m = openPop(m)
	if v := prChordView(m); !strings.Contains(v, "M auto-merge") {
		t.Errorf("a PR whose checks run offers auto-merge:\n%s", v)
	}
	m, cmd := chord(m, "m")
	if m.prAsk != nil || cmd == nil {
		t.Fatalf("^X M turns on auto-merge at once: %+v", m.prAsk)
	}
	runCmd(t, m, cmd)
	if len(*ran) != 1 || (*ran)[0] != github.ActAutoMerge {
		t.Errorf("auto-merge turned on: %v", *ran)
	}
}

// A merge before what ccs depends says it waits on still asks, naming it.
func TestPRMergeBeforeItsPrerequisiteAsks(t *testing.T) {
	ran := stubPRAct(t, "MERGED", nil)
	m := hubModel(t)
	p := m.prs[hubPR]
	p.BlockedBy = []string{"https://github.com/o/r/pull/6"}
	m.prs[hubPR] = p
	m = openPop(m)
	if v := prChordView(m); !strings.Contains(v, "M merge") {
		t.Errorf("judged as GitHub would, the wait set aside:\n%s", v)
	}
	m, cmd := chord(m, "m")
	if cmd != nil || m.prAsk == nil || m.prAsk.act != github.ActMerge || m.prAsk.red || !strings.Contains(m.prAsk.text, "must merge after r#6") {
		t.Fatalf("asks first, naming what it waits on: %+v", m.prAsk)
	}
	m, cmd = yes(m)
	runCmd(t, m, cmd)
	if len(*ran) != 1 || (*ran)[0] != github.ActMerge {
		t.Errorf("y merges: %v", *ran)
	}
}

// Failing checks the base doesn't require leave a PR ready, but merging it
// asks first, naming every one, and its page names them too.
func TestPRMergeNamesOptionalFailures(t *testing.T) {
	ran := stubPRAct(t, "MERGED", nil)
	m := hubModel(t)
	names := []string{"DeepSource: Python", "DeepSource: Test coverage", "preview deploy"}
	m.prs[hubPR] = github.PRInfo{State: "OPEN", MergeState: "UNSTABLE", Head: "abc123", Checks: "FAILURE", Failing: names, Optional: names, Title: "made-up change"}
	m = openPop(m)
	page := m.pageParts(100)
	shown := strip2(strings.Join(append(page.title, page.facts...), "\n"))
	for _, n := range names {
		if !strings.Contains(shown, "optional failing "+n) {
			t.Errorf("the page names %q:\n%s", n, shown)
		}
	}
	if !strings.Contains(shown, "ready to merge") {
		t.Errorf("and says where it stands:\n%s", shown)
	}
	m, cmd := chord(m, "m")
	if cmd != nil || m.prAsk == nil || m.prAsk.act != github.ActMerge || m.prAsk.red || !strings.Contains(m.prAsk.text, "Optional checks failing: "+strings.Join(names, ", ")) {
		t.Fatalf("asks first, naming them: %+v", m.prAsk)
	}
	m, cmd = yes(m)
	runCmd(t, m, cmd)
	if len(*ran) != 1 || (*ran)[0] != github.ActMerge {
		t.Errorf("y merges: %v", *ran)
	}
}

// Conflicts: no merge gets past them, admin or not.
func TestPRMergeRefusesConflicts(t *testing.T) {
	ran := stubPRAct(t, "MERGED", nil)
	m := hubModel(t)
	m.prs[hubPR] = github.PRInfo{State: "OPEN", MergeState: "DIRTY", Title: "made-up change"}
	m = openPop(m)
	m, cmd := chord(m, "m")
	if cmd != nil || m.prAsk != nil || len(*ran) != 0 || !strings.Contains(m.prActNote, "conflicts") {
		t.Errorf("refused, saying why: %q %+v", m.prActNote, m.prAsk)
	}
}

func TestPRDraftToggleRunsAtOnce(t *testing.T) {
	ran := stubPRAct(t, "OPEN", nil)
	m := openPop(hubModel(t))
	m, cmd := chord(m, "d")
	if m.prAsk != nil || cmd == nil {
		t.Fatal("^X D doesn't ask")
	}
	m = runCmd(t, m, cmd)
	if (*ran)[0] != github.ActDraft {
		t.Errorf("an open PR goes back to a draft: %v", *ran)
	}

	m.prs[hubPR] = github.PRInfo{State: "OPEN", Draft: true}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown}) // any key clears the last outcome
	m, cmd = chord(m, "d")
	m = runCmd(t, m, cmd)
	if (*ran)[1] != github.ActReady {
		t.Errorf("a draft is marked ready: %v", *ran)
	}
	m.prs[hubPR] = github.PRInfo{State: "OPEN", Draft: true} // the stub's answer made it ready
	m, cmd = chord(m, "m")
	if cmd != nil || m.prAsk != nil || !strings.Contains(m.prActNote, "a draft") {
		t.Errorf("a draft isn't merged: %q", m.prActNote)
	}
}

func TestPRMergeHeldBackAsksInRedForAnAdminMerge(t *testing.T) {
	ran := stubPRAct(t, "MERGED", nil)
	m := hubModel(t)
	m.prs[hubPR] = heldPR
	m = openPop(m)
	if v := prChordView(m); !strings.Contains(v, "M admin merge") {
		t.Errorf("a PR branch protection holds offers an admin merge on ^X M:\n%s", v)
	}
	m, cmd := chord(m, "m")
	if cmd != nil || m.prAsk == nil || m.prAsk.act != github.ActAdmin || !m.prAsk.red || !strings.Contains(m.prAsk.text, "review required") || !strings.Contains(m.prAsk.text, "bypasses") {
		t.Fatalf("^X M asks in red, saying why it's held and that it bypasses the rules: %+v", m.prAsk)
	}
	if !strings.Contains(m.prActLine(90), "\033[1;31mr#7 is held back") {
		t.Error("the admin question is drawn red")
	}
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if cmd != nil || m.prAsk == nil || m.linksInput.Value() != "" {
		t.Fatal("a key that isn't y or n is ignored while it asks")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.prAsk != nil || !m.linksOpen || len(*ran) != 0 {
		t.Error("esc cancels the question and leaves the popup open")
	}
	m, _ = chord(m, "m")
	m, cmd = yes(m)
	runCmd(t, m, cmd)
	if len(*ran) != 1 || (*ran)[0] != github.ActAdmin {
		t.Errorf("y merges as admin: %v", *ran)
	}
	m.prActNote = ""
	if m, cmd = chord(m, "a"); cmd != nil || m.prAsk != nil || len(*ran) != 1 {
		t.Error("^X A, once the admin merge, only marks PRs now")
	}
}

func TestPRCloseAtOnceAndUndoReopensIt(t *testing.T) {
	ran := stubPRAct(t, "CLOSED", nil)
	m := openPop(hubModel(t))
	m, cmd := chord(m, "c")
	if m.prAsk != nil || cmd == nil || len(m.prActing) != 1 {
		t.Fatalf("^X C closes it without asking: %+v", m.prAsk)
	}
	m = runCmd(t, m, cmd)
	if v := strip2(m.View()); !strings.Contains(v, "r#7 closed; told worker · ^Z undo") {
		t.Errorf("it says what it did, and what ^Z would undo:\n%s", v)
	}
	other := m
	other.didUndoable("closed r#99", nil)
	if v := strip2(other.View()); !strings.Contains(v, "r#7 closed; told worker · ^Z undo: closed r#99") {
		t.Errorf("with a later change, it names that one:\n%s", v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown}) // the undo is about r#7, whatever is highlighted
	stub := stubPRAct(t, "OPEN", nil)
	m, cmd = ctrlZ(m)
	if len(m.prActing) != 1 || m.prActing[hubPR].act != github.ActReopen || !strings.Contains(m.prActNote, "reopening r#7") {
		t.Fatalf("^Z reopens it: %+v %q", m.prActing, m.prActNote)
	}
	m = runCmd(t, m, cmd)
	if len(*ran) != 1 || len(*stub) != 1 || m.prs[hubPR].State != "OPEN" || len(m.undos) != 0 {
		t.Errorf("reopened once, with nothing left to undo: %v %v %+v", *ran, *stub, m.undos)
	}
}

// With the popup closed meanwhile, the outcome and ^Z are the list's.
func TestPRCloseUndoneFromTheList(t *testing.T) {
	stubPRAct(t, "CLOSED", nil)
	m := openPop(hubModel(t))
	m, cmd := chord(m, "c")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	m = runCmd(t, m, cmd)
	if m.linksOpen || !strings.Contains(m.noteMsg, "r#7 closed") || !strings.Contains(m.noteMsg, "^Z undo") {
		t.Fatalf("the list says it: %q", m.noteMsg)
	}
	stubPRAct(t, "", errorString("exit status 1: the branch is gone"))
	m, cmd = ctrlZ(m)
	m = runCmd(t, m, cmd)
	if m.errorMsg == m.noteMsg || !strings.Contains(m.errorMsg, "couldn't reopen r#7: exit status 1: the branch is gone") {
		t.Errorf("an undo that fails says so, as an error: %q", m.errorMsg)
	}
}

func TestAFailedPRCloseLeavesNothingToUndo(t *testing.T) {
	stubPRAct(t, "", errorString("exit status 1: no"))
	m, cmd := chord(openPop(hubModel(t)), "c")
	if m = runCmd(t, m, cmd); len(m.undos) != 0 || !m.prDone[hubPR].bad {
		t.Errorf("%+v %+v", m.undos, m.prDone)
	}
}

// y held down since before a question came up doesn't answer it.
func TestPRQuestionIgnoresAHeldKey(t *testing.T) {
	old := answerPause
	t.Cleanup(func() { answerPause = old })
	ran := stubPRAct(t, "MERGED", nil)
	m := openPop(hubModel(t))
	m, _ = yes(m) // typed into the filter
	answerPause = time.Minute
	m.prAsk = &prAsk{url: hubPR, act: github.ActAdmin, text: "as admin?", red: true}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	m, _ = yes(m)
	if m.prAsk != nil {
		t.Error("a fresh y answers")
	}
	m.prAsk, m.prActing = &prAsk{url: hubPR, act: github.ActAdmin, text: "as admin?", red: true}, nil
	if m, cmd := yes(m); m.prAsk == nil || cmd != nil || len(*ran) != 0 {
		t.Error("a repeated one doesn't")
	}
}

func TestPRActionFailureShowsRed(t *testing.T) {
	stubPRAct(t, "", errorString("exit status 1: Pull request is not mergeable"))
	m := openPop(hubModel(t))
	m, cmd := chord(m, "m")
	m = runCmd(t, m, cmd)
	if !m.prDone[hubPR].bad || !strings.Contains(m.prDone[hubPR].note, "couldn't merge r#7: exit status 1") || m.prs[hubPR].State != "OPEN" {
		t.Errorf("a failure says so and changes nothing: %q %+v", m.prDone[hubPR].note, m.prs[hubPR])
	}
}

func TestPRActionOneAtATime(t *testing.T) {
	stubPRAct(t, "MERGED", nil)
	m := openPop(hubModel(t))
	m, _ = chord(m, "m")
	m, cmd := chord(m, "d")
	if cmd != nil || !strings.Contains(m.prActNote, "still being acted on") {
		t.Errorf("a second action waits for the first: %q", m.prActNote)
	}
}

func TestPRKeysIgnoreOtherRows(t *testing.T) {
	ran := stubPRAct(t, "MERGED", nil)
	m := openPop(hubModel(t))
	for range m.popTabs() {
		if m.linksTab == tabLinks {
			break
		}
		m, _ = key(m, keyTabbed)
	}
	if m.linksTab != tabLinks {
		t.Fatal("tab not reached")
	}
	m, cmd := chord(m, "m")
	if cmd != nil || m.prAsk != nil || m.prActNote != "" || len(*ran) != 0 || m.linksInput.Value() != "" {
		t.Errorf("^X M on a link that isn't a PR does nothing: %+v %q", m.prAsk, m.linksInput.Value())
	}
}

func TestPRActKeepsItsAnswerOverAnOlderWatcherRecord(t *testing.T) {
	m := hubModel(t)
	m.applyPRAct(prActDoneMsg{url: hubPR, act: github.ActMerge, res: github.PRActResult{Info: github.PRInfo{State: "MERGED"}, InfoOK: true}})
	old := github.PRInfo{State: "OPEN", Watched: &github.WatchedPR{FullAt: time.Now().Add(-time.Minute)}}
	m.applyPRs(prDoneMsg{infos: map[string]github.PRInfo{hubPR: old}})
	if m.prs[hubPR].State != "MERGED" {
		t.Error("a watcher record from before the action doesn't put the PR back")
	}
	newer := github.PRInfo{State: "MERGED", Title: "newer", Watched: &github.WatchedPR{FullAt: time.Now().Add(time.Minute)}}
	m.applyPRs(prDoneMsg{infos: map[string]github.PRInfo{hubPR: newer}})
	if m.prs[hubPR].Title != "newer" {
		t.Error("a newer record is taken")
	}
}

type errorString string

func (e errorString) Error() string { return string(e) }

// stubMerges makes the PR's repo allow r, known from the start (cached) or
// only once looked up; lookups counts the lookups. err fails every lookup.
func stubMerges(t *testing.T, r github.RepoMerges, cached bool, err error) (lookups *int) {
	t.Helper()
	oldCached, oldLookup := prMergesCached, prMergesLookup
	lookups = new(int)
	known := cached
	prMergesCached = func(string) (github.RepoMerges, bool) {
		if !known {
			return github.RepoMerges{}, false
		}
		return r, true
	}
	prMergesLookup = func(string) (github.RepoMerges, error) {
		*lookups++
		if err != nil {
			return github.RepoMerges{}, err
		}
		known = true
		return r, nil
	}
	t.Cleanup(func() { prMergesCached, prMergesLookup = oldCached, oldLookup })
	return lookups
}

// stubPRActMethods replaces prActRun, recording each method; fail is gh's
// error for a merge commit.
func stubPRActMethods(t *testing.T, fail error) *[]github.MergeMethod {
	t.Helper()
	old := prActRun
	got := &[]github.MergeMethod{}
	prActRun = func(a github.PRAction, u string, method github.MergeMethod, head string) github.PRActResult {
		*got = append(*got, method)
		if fail != nil && (method == "" || method == github.MethodMerge) {
			return github.PRActResult{Err: fail}
		}
		return github.PRActResult{Info: github.PRInfo{State: "MERGED"}, InfoOK: true}
	}
	t.Cleanup(func() { prActRun = old })
	return got
}

func TestPRMergeAllowedRepoMergesWithAMergeCommit(t *testing.T) {
	lookups := stubMerges(t, github.RepoMerges{Merge: true, Squash: true, Rebase: true}, false, nil)
	got := stubPRActMethods(t, nil)
	m := openPop(hubModel(t))
	m, cmd := chord(m, "m")
	if len(m.prMergeWaits) == 0 || m.prAsk != nil || !strings.Contains(strip2(m.View()), "checking which merge methods o/r allows") {
		t.Fatalf("the repo's settings are read first, saying so: %+v", m.prAsk)
	}
	res, cmd := m.Update(cmd())
	m = res.(model)
	if *lookups != 1 || m.prAsk != nil || cmd == nil || !acting(m, hubPR) {
		t.Fatalf("a repo that allows merge commits merges at once once they're read: %+v", m.prAsk)
	}
	m = runCmd(t, m, cmd)
	if len(*got) != 1 || (*got)[0] != "" {
		t.Errorf("a merge commit: %v", *got)
	}
	m.prActNote = ""
	m.prs[hubPR] = github.PRInfo{State: "OPEN", MergeState: "CLEAN", Head: "abc123"}
	if m, cmd = chord(m, "m"); cmd == nil || !acting(m, hubPR) || *lookups != 1 {
		t.Errorf("known settings merge at once, never read again: %v %d", cmd != nil, *lookups)
	}
}

func TestPRMergeOffOffersOnlyAllowedMethods(t *testing.T) {
	stubMerges(t, github.RepoMerges{Squash: true, Rebase: true}, true, nil)
	got := stubPRActMethods(t, nil)
	m := openPop(hubModel(t))
	m, cmd := chord(m, "m")
	if cmd != nil || m.prAsk == nil || len(m.prAsk.methods) != 2 || m.prAsk.red {
		t.Fatalf("merge commits off: a choice of the repo's methods: %+v", m.prAsk)
	}
	v := strip2(m.View())
	if !strings.Contains(v, "Merge commits are off in o/r") || !strings.Contains(v, "s squash") || !strings.Contains(v, "r rebase") || !strings.Contains(v, "n cancel") || strings.Contains(v, "y yes") {
		t.Errorf("the question says merge commits are off and offers squash, rebase and cancel:\n%s", v)
	}
	m, cmd = yes(m)
	if cmd != nil || m.prAsk == nil {
		t.Fatal("y isn't an answer to the choice")
	}
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")})
	runCmd(t, m, cmd)
	if len(*got) != 1 || (*got)[0] != github.MethodSquash {
		t.Errorf("s squashes: %v", *got)
	}
}

func TestPRAdminMergeOffOffersRebaseOnlyInRed(t *testing.T) {
	stubMerges(t, github.RepoMerges{Rebase: true}, true, nil)
	got := stubPRActMethods(t, nil)
	m := hubModel(t)
	m.prs[hubPR] = heldPR
	m = openPop(m)
	m, _ = chord(m, "m")
	if m.prAsk == nil || m.prAsk.act != github.ActAdmin || !m.prAsk.red || len(m.prAsk.methods) != 1 || m.prAsk.methods[0] != github.MethodRebase {
		t.Fatalf("admin merge, merge commits off, only rebase allowed: a red choice of rebase: %+v", m.prAsk)
	}
	if v := strip2(m.View()); strings.Contains(v, "s squash") || !strings.Contains(v, "r rebase") {
		t.Errorf("only the methods the repo allows:\n%s", v)
	}
	if !strings.Contains(m.prActLine(90), "\033[1;31m") {
		t.Error("the admin question stays red")
	}
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")})
	if cmd != nil || m.prAsk == nil {
		t.Fatal("a method the repo doesn't allow isn't a key")
	}
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	runCmd(t, m, cmd)
	if len(*got) != 1 || (*got)[0] != github.MethodRebase {
		t.Errorf("r rebases: %v", *got)
	}
}

func TestPRAutoMergeOffCancels(t *testing.T) {
	stubMerges(t, github.RepoMerges{Squash: true}, true, nil)
	got := stubPRActMethods(t, nil)
	m := hubModel(t)
	m.prs[hubPR] = github.PRInfo{State: "OPEN", MergeState: "BLOCKED", Head: "abc123", Checks: "PENDING"}
	m = openPop(m)
	m, _ = chord(m, "m")
	if m.prAsk == nil || m.prAsk.act != github.ActAutoMerge || len(m.prAsk.methods) != 1 {
		t.Fatalf("auto-merge with merge commits off asks for a method: %+v", m.prAsk)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.prAsk != nil || len(*got) != 0 || !m.linksOpen {
		t.Error("esc cancels, nothing run")
	}
}

func TestPRMergeUnreadSettingsTriesAMergeCommitThenAsks(t *testing.T) {
	lookups := stubMerges(t, github.RepoMerges{}, false, errorString("HTTP 403"))
	got := stubPRActMethods(t, errorString("exit status 1: GraphQL: Merge commits are not allowed on this repository. (mergePullRequest)"))
	m := hubModel(t)
	m.prs[hubPR] = heldPR
	m = openPop(m)
	m, cmd := chord(m, "m")
	m = runCmd(t, m, cmd)
	if *lookups != 1 || m.prAsk == nil || len(m.prAsk.methods) != 0 || !strings.Contains(m.prAsk.text, "as admin anyway?") {
		t.Fatalf("settings that can't be read ask as before: %+v", m.prAsk)
	}
	m, cmd = yes(m)
	m = runCmd(t, m, cmd)
	if len(*got) != 1 || (*got)[0] != "" {
		t.Fatalf("a merge commit is tried first: %v", *got)
	}
	if m.prAsk == nil || !m.prAsk.red || len(m.prAsk.methods) != 2 || !strings.Contains(m.prAsk.text, "refused a merge commit") {
		t.Fatalf("GitHub's refusal offers the choice then: %+v %q", m.prAsk, m.prActNote)
	}
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")})
	runCmd(t, m, cmd)
	if len(*got) != 2 || (*got)[1] != github.MethodSquash {
		t.Errorf("then the method picked: %v", *got)
	}
}

func TestPRActionLongFailureWrapsInFull(t *testing.T) {
	long := "exit status 1: GraphQL: Pull request is not mergeable because the base branch requires every conversation to be resolved and two approving reviews from code owners (mergePullRequest)"
	stubPRAct(t, "", errorString(long))
	m := openPop(hubModel(t))
	m, cmd := chord(m, "m")
	m = runCmd(t, m, cmd)
	width := m.linksView().width
	lines := m.prActLines(width)
	if len(lines) < 2 {
		t.Fatalf("a long failure wraps onto more lines: %q", lines)
	}
	joined := ""
	for _, l := range lines {
		if w := ansi.StringWidth(l); w > width {
			t.Errorf("a line wider than the popup (%d > %d): %q", w, width, l)
		}
		joined += " " + strings.TrimSpace(ansi.Strip(l))
	}
	if !strings.Contains(strings.Join(strings.Fields(joined), " "), "couldn't merge r#7: "+long) || strings.Contains(joined, "…") {
		t.Errorf("the whole failure is shown, nothing cut: %q", joined)
	}
	if v := strip2(m.View()); strings.Contains(v, "↑↓ move") || !strings.Contains(v, "(mergePullRequest)") {
		t.Errorf("the failure's end stays visible without idle hints:\n%s", v)
	}
}

func TestPRActionHugeFailureIsCapped(t *testing.T) {
	stubPRAct(t, "", errorString(strings.Repeat("a very long gh failure ", 80)))
	m := openPop(hubModel(t))
	m, cmd := chord(m, "m")
	m = runCmd(t, m, cmd)
	lines := m.prActLines(m.linksView().width)
	if len(lines) != prNoteMaxLines || !strings.Contains(ansi.Strip(lines[len(lines)-1]), "activity log") {
		t.Errorf("at most %d lines, the last pointing at the activity log: %q", prNoteMaxLines, lines)
	}
}

// twoPRModel is hubModel with a second ready PR in the same session,
// highlighted after the first in ^O.
func twoPRModel(t *testing.T) (model, string) {
	t.Helper()
	m := hubModel(t)
	other := "https://github.com/o/r/pull/8"
	m.prs[other] = github.PRInfo{State: "OPEN", MergeState: "CLEAN", Head: "abc123", Title: "another made-up change"}
	for _, list := range [][]listItem{m.items, m.filtered} {
		for i := range list {
			if list[i].conv.SessionID == "o" {
				list[i].conv.PRs = append(list[i].conv.PRs, other)
			}
		}
	}
	return openPop(m), other
}

// rowSays: the line of v that has row also has status, in its column.
func rowSays(v, row, status string) bool {
	return slices.ContainsFunc(strings.Split(v, "\n"), func(l string) bool {
		_, after, ok := strings.Cut(l, row)
		return ok && strings.Contains(after, status)
	})
}

// rowTo moves ^O's highlight onto u.
func rowTo(t *testing.T, m model, u string) model {
	t.Helper()
	for range 5 {
		if m.prRow() == u {
			return m
		}
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	}
	for range 5 {
		if m.prRow() == u {
			return m
		}
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyUp})
	}
	t.Fatalf("no row for %s", u)
	return m
}

func TestPRActionsOnTwoPRsRunAtOnceAndFinishInEitherOrder(t *testing.T) {
	ran := stubPRAct(t, "MERGED", nil)
	m, other := twoPRModel(t)
	m = rowTo(t, m, hubPR)
	m, first := chord(m, "m")
	m = rowTo(t, m, other)
	m, second := chord(m, "m")
	if first == nil || second == nil || !acting(m, hubPR) || !acting(m, other) {
		t.Fatalf("a merge on another PR starts while the first runs: %v %v %q", first != nil, second != nil, m.prActNote)
	}
	v := strip2(m.View())
	if !rowSays(v, "r#7", "merging…") || !rowSays(v, "r#8", "merging…") {
		t.Errorf("each PR's row says it's merging:\n%s", v)
	}
	if !strings.Contains(v, "r#8: merging…") {
		t.Errorf("the highlighted PR's line says so too:\n%s", v)
	}
	// The second finishes first: the first is still running, its row unchanged.
	res, _ := m.Update(second())
	m = rowTo(t, res.(model), other) // its row may have moved, merged
	if !acting(m, hubPR) || acting(m, other) || m.prs[other].State != "MERGED" || m.prs[hubPR].State != "OPEN" {
		t.Fatalf("only the second is done: %+v", m.prActing)
	}
	if v := strip2(m.View()); !strings.Contains(v, "r#8 merged; told worker") || !rowSays(v, "r#7", "merging…") {
		t.Errorf("the second's outcome shows on its row's line, the first still merging:\n%s", v)
	}
	res, _ = m.Update(first())
	m = res.(model)
	if len(m.prActing) != 0 || m.prs[hubPR].State != "MERGED" || len(*ran) != 2 {
		t.Fatalf("both done: %+v %v", m.prActing, *ran)
	}
	if !strings.Contains(m.prDone[hubPR].note, "r#7 merged") || !strings.Contains(m.prDone[other].note, "r#8 merged") {
		t.Errorf("each outcome is its own PR's, the later never wiping the earlier: %+v", m.prDone)
	}
	// A key pressed while one outcome shows clears that one only.
	shown := m.prRow()
	rest := map[string]string{hubPR: other, other: hubPR}[shown]
	if rest == "" {
		t.Fatalf("a PR row is highlighted: %q", shown)
	}
	m.keySeen()
	if _, ok := m.prDone[shown]; ok {
		t.Error("the outcome on show goes with the next key")
	}
	if _, ok := m.prDone[rest]; !ok {
		t.Error("the other PR's outcome waits for its row")
	}
}

func TestPRActionSecondOnTheSamePRRefused(t *testing.T) {
	ran := stubPRAct(t, "MERGED", nil)
	m, other := twoPRModel(t)
	m = rowTo(t, m, other)
	m, cmd := chord(m, "m")
	if cmd == nil {
		t.Fatal("the merge starts")
	}
	m, again := chord(m, "c")
	if again != nil || m.prAsk != nil || !strings.Contains(m.prActNote, "r#8 is still being acted on") {
		t.Errorf("a second action on the same PR is refused: %q %+v", m.prActNote, m.prAsk)
	}
	runCmd(t, m, cmd)
	if len(*ran) != 1 {
		t.Errorf("one action ran: %v", *ran)
	}
}

func TestPRActionsCappedAtOnce(t *testing.T) {
	ran := stubPRAct(t, "MERGED", nil)
	m := openPop(hubModel(t))
	m.prActing = map[string]prRun{}
	for i := range prActMax {
		m.prActing["https://github.com/o/r/pull/"+strconv.Itoa(100+i)] = prRun{act: github.ActMerge}
	}
	m, cmd := chord(m, "m")
	if cmd != nil || acting(m, hubPR) || len(*ran) != 0 || !strings.Contains(m.prActNote, "the most at once") {
		t.Errorf("past the cap a merge is refused, saying so, nothing queued: %q", m.prActNote)
	}
	delete(m.prActing, "https://github.com/o/r/pull/100")
	if m, cmd = chord(m, "m"); cmd == nil || !acting(m, hubPR) {
		t.Errorf("one finishing makes room: %q", m.prActNote)
	}
}

// acting: an action is running on u.
func acting(m model, u string) bool {
	_, ok := m.prActing[u]
	return ok
}

// While GitHub is asked for the repo's merge settings, each screen with PRs
// says so from the key press on; moving to another row doesn't end the merge.
func TestMergeWaitSaysSoOnEveryScreen(t *testing.T) {
	at := time.Now()
	for name, open := range map[string]func(t *testing.T) model{
		"^O": func(t *testing.T) model {
			m := hubModel(t)
			m.width, m.height = 120, 40
			m.prs["https://github.com/o/r/pull/8"] = github.PRInfo{State: "OPEN", MergeState: "CLEAN", Head: "abc123"}
			for _, list := range [][]listItem{m.items, m.filtered} {
				for i := range list {
					if list[i].conv.SessionID == "o" {
						list[i].conv.PRs = append(list[i].conv.PRs, "https://github.com/o/r/pull/8")
					}
				}
			}
			return openPop(m)
		},
		"^G": func(t *testing.T) model {
			stubBoard(t, false)
			stubPage(t)
			m := openBoardKey(t, listModel(t))
			m.width, m.height = 120, 40
			return m
		},
		"^Y": func(t *testing.T) model {
			m, _ := needsModel(t, &at)
			m, _ = chordT(m, "y")
			for range 20 {
				if m.prRow() != "" {
					return m
				}
				m.moveScreen(1)
			}
			t.Fatal("no PR's row")
			return m
		},
	} {
		t.Run(strings.ReplaceAll(name, " ", ""), func(t *testing.T) {
			stubMerges(t, github.RepoMerges{Merge: true}, false, nil)
			ran := stubPRActMethods(t, nil)
			m := open(t)
			u := m.prRow()
			m.prs[u] = github.PRInfo{State: "OPEN", MergeState: "CLEAN", Head: "abc123"}
			m, cmd := chord(m, "m")
			if v := strip2(m.View()); len(m.prMergeWaits) == 0 || !strings.Contains(v, github.PRName(u)+": checking which merge methods") {
				t.Fatalf("says it is checking at once:\n%s", v)
			}
			for _, k := range []tea.KeyType{tea.KeyDown, tea.KeyDown, tea.KeyUp} { // ^O's first Down only leaves its filter box
				if m.prRow() == u {
					m, _ = key(m, tea.KeyMsg{Type: k})
				}
			}
			if m.prRow() == u {
				t.Fatal("it moved")
			}
			if v := strip2(m.View()); m.prMergeWaits[u] == nil || strings.Contains(v, "wasn't merged") {
				t.Errorf("the merge still waits:\n%s", v)
			}
			res, next := m.Update(cmd())
			if m = res.(model); !acting(m, u) {
				t.Fatal("it merges though you moved off it")
			}
			runCmd(t, m, next)
			if len(*ran) != 1 {
				t.Errorf("merged once: %v", *ran)
			}
		})
	}
}

func TestSingleMergeTarget(t *testing.T) {
	for _, mode := range []string{"head", "unknown", "state", "base", "dependencies", "page", "files", "retry", "method", "question", "web", "marked", "unchanged"} {
		t.Run(mode, func(t *testing.T) {
			stubMerges(t, github.RepoMerges{Merge: mode != "method", Squash: true}, mode == "method" || mode == "question", nil)
			ran := stubPRActMethods(t, nil)
			m := openPop(hubModel(t))
			p := m.prs[hubPR]
			p.Head, p.BaseRef = "abc123", "main"
			if mode == "question" {
				p.BlockedBy = []string{batchTwo}
			}
			if mode == "unknown" {
				p.Head = ""
			}
			if mode == "page" {
				m.prPages = map[string]*prPageState{hubPR: {page: github.PRPage{Head: "old"}}}
			}
			if mode == "files" {
				m.prFiles = map[string]*prFilesState{hubPR: {head: "old", at: time.Now()}}
			}
			m.prs[hubPR] = p
			if mode == "web" {
				seen := m.webFocus()
				p.Head = "changed"
				m.prs[hubPR] = p
				if m.webKeyMatches(webKeyMsg{key: tea.KeyMsg{Type: tea.KeyCtrlX}, focus: seen}) {
					t.Fatal("stale browser chord")
				}
				return
			}
			m, cmd := chord(m, "m")
			switch mode {
			case "unknown", "page", "files":
				if len(m.prMergeWaits) > 0 || m.prAsk != nil || acting(m, hubPR) || m.prActNote == "" {
					t.Fatal("did not decline unverified head")
				}
				return
			case "retry":
				m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
				m, _ = chord(m, "m")
				wait := m.prMergeWaits[hubPR]
				n, _ := m.Update(cmd())
				if wait == nil || n.(model).prMergeWaits[hubPR] != wait || acting(n.(model), hubPR) {
					t.Fatal("old reply consumed the new wait")
				}
				return
			case "state":
				p.Checks = "PENDING"
				p.MergeState = "BLOCKED"
			case "base":
				p.BaseRef = "other"
			case "dependencies":
				p.BlockedBy = []string{batchTwo}
			case "marked":
				m, _ = key(m, runes(" "))
				if !m.prMarks[hubPR] {
					t.Fatal("did not mark")
				}
			case "unchanged":
				p.Title = "retitled"
			default:
				p.Head = "def456"
			}
			m.prs[hubPR] = p
			switch mode {
			case "method", "question":
				if m.prAsk == nil {
					t.Fatal("missing question")
				}
				k := "s"
				if mode == "question" {
					k = "y"
				}
				m, cmd = key(m, runes(k))
			default:
				if cmd == nil {
					t.Fatal("missing lookup")
				}
				n, next := m.Update(cmd())
				m, cmd = n.(model), next
			}
			if mode == "unchanged" {
				if cmd == nil || !acting(m, hubPR) {
					t.Fatal("blocked unchanged target")
				}
				m = runCmd(t, m, cmd)
				if len(*ran) != 1 {
					t.Fatal("did not dispatch")
				}
				return
			}
			if acting(m, hubPR) || m.prAsk != nil || len(*ran) > 0 || m.prActNote == "" {
				t.Fatal("allowed a changed target")
			}
		})
	}
}

func TestSingleMergeRefusalAfterChange(t *testing.T) {
	stubMerges(t, github.RepoMerges{Merge: true}, true, nil)
	before := prActRun
	t.Cleanup(func() { prActRun = before })
	prActRun = func(_ github.PRAction, _ string, _ github.MergeMethod, head string) github.PRActResult {
		if head != "abc123" {
			t.Errorf("lost original commit %q", head)
		}
		return github.PRActResult{Err: errorString("GraphQL: Merge commits are not allowed on this repository. (mergePullRequest)")}
	}
	m := openPop(hubModel(t))
	p := m.prs[hubPR]
	p.Head = ""
	p.Watched = &github.WatchedPR{Head: "abc123", Review: "approved", MergeState: "CLEAN"}
	m.prs[hubPR] = p
	m, cmd := chord(m, "m")
	p.Head = "def456"
	m.prs[hubPR] = p
	m = runCmd(t, m, cmd)
	if m.prAsk != nil || !m.prDone[hubPR].bad {
		t.Fatal("offered another method for a replacement commit")
	}
}

func TestPRMethodReplyWhileEditing(t *testing.T) {
	for _, mode := range []string{"filter", "settings", "review", "same", "removed", "removed settings", "from filter", "edited filter"} {
		t.Run(mode, func(t *testing.T) {
			stubBoard(t, true)
			stubPage(t)
			settings := mode == "settings" || mode == "removed settings" || mode == "from filter" || mode == "edited filter"
			stubMerges(t, github.RepoMerges{Squash: settings, Merge: !settings}, !settings, nil)
			attempts := stubPRActMethods(t, errorString("GraphQL: Merge commits are not allowed on this repository. (mergePullRequest)"))
			m := openBoardKey(t, listModel(t))
			if mode == "from filter" || mode == "edited filter" {
				m, _ = key(m, runes("/"))
			}
			m, cmd := chord(m, "m")
			if cmd == nil {
				t.Fatal("no initial action")
			}
			switch mode {
			case "edited filter":
				m, _ = key(m, runes("a"))
			case "filter", "settings":
				m, _ = key(m, runes("/"))
			case "review":
				m, _ = key(m, runes("c"))
			case "removed", "removed settings":
				b, _ := boardFetch(time.Now())
				b.PRs = b.PRs[:1]
				b.Updated = m.boardAt.Add(time.Minute)
				res, _ := m.Update(boardMsg{b: b})
				m = res.(model)
			}
			m = runCmd(t, m, cmd)
			if mode == "same" || mode == "from filter" {
				if m.prAsk == nil || len(m.prAsk.methods) == 0 {
					t.Fatal("lost requested method choice")
				}
				return
			}
			if m.prAsk != nil {
				t.Error("a late method question took the keys")
			}
			if !settings && !m.prDone[boardReady].bad {
				t.Error("lost failed outcome")
			}
			if mode == "filter" || mode == "settings" {
				m, _ = key(m, runes("s"))
				if m.prScr.filter.Value() != "s" || acting(m, boardReady) {
					t.Fatal("filter text selected a merge method")
				}
			}
			if len(*attempts) > 1 {
				t.Error("unexpected retry")
			}
		})
	}
}

func TestPRMergeApprovedBlocked(t *testing.T) {
	for _, threads := range []int{0, 1} {
		m := hubModel(t)
		p := github.PRInfo{State: "OPEN", Head: "abc123", Watched: &github.WatchedPR{State: "open", Review: "approved", Checks: "success", MergeState: "BLOCKED", Threads: &threads}}
		if ok, _ := github.MergeReady(p); ok {
			t.Error("blocked PR eligible for batch")
		}
		m.prs[hubPR] = p
		m, cmd := chord(openPop(m), "m")
		if cmd != nil || m.prAsk == nil || !m.prAsk.red || m.prAsk.act != github.ActAdmin {
			t.Errorf("%d threads: %+v", threads, m.prAsk)
		}
	}
}

func TestStackQuestion(t *testing.T) {
	old := prActRun
	t.Cleanup(func() { prActRun = old })
	prActRun = func(github.PRAction, string, github.MergeMethod, string) github.PRActResult {
		return github.PRActResult{Below: []github.StackMember{{URL: "https://github.com/o/r/pull/6", Head: "six"}}, Err: strconv.ErrSyntax}
	}
	for _, answer := range []string{"n", "y"} {
		m, cmd := chord(openPop(hubModel(t)), "m")
		m = runCmd(t, m, cmd)
		if m.prAsk == nil || !strings.Contains(m.prAsk.text, "r#6") {
			t.Fatal(m.prAsk)
		}
		m, cmd = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(answer)})
		if m.prAsk != nil || acting(m, hubPR) != (answer == "y") {
			t.Fatal(answer)
		}
		if answer == "y" && len(m.prActing[hubPR].below) != 1 {
			t.Fatal("lost confirmation")
		}
	}
}

// A merge still waiting for its repo's settings isn't lost to whatever you do
// next: a second merge, closing the screen or another question. It starts only
// if its PR is unchanged and nothing needs asking, and never takes the keys.
func TestMergeCarriesOnWithoutYou(t *testing.T) {
	const other = "https://github.com/o/r/pull/8"
	for _, mode := range []string{"second merge", "closed", "esc elsewhere", "question elsewhere", "changed", "changed, closed", "method", "admin", "failed read"} {
		t.Run(mode, func(t *testing.T) {
			var failed error
			if mode == "failed read" {
				failed = errorString("no answer")
			}
			stubMerges(t, github.RepoMerges{Merge: mode != "method", Squash: true}, false, failed)
			ran := stubPRActMethods(t, nil)
			m := hubModel(t)
			m.width, m.height = 120, 40
			m.prs[other] = github.PRInfo{State: "OPEN", MergeState: "CLEAN", Head: "abc123"}
			if mode == "admin" {
				m.prs[hubPR], m.prs[other] = heldPR, heldPR
			}
			for _, list := range [][]listItem{m.items, m.filtered} {
				for i := range list {
					if list[i].conv.SessionID == "o" {
						list[i].conv.PRs = append(list[i].conv.PRs, other)
					}
				}
			}
			m = openPop(m)
			m, first := chord(m, "m")
			u := m.prRow()
			if first == nil || m.prMergeWaits[u] == nil {
				t.Fatal("no wait")
			}
			if n, again := chord(m, "m"); again != nil || !strings.Contains(n.prActNote, "wait for it") {
				t.Error("a second press on the same PR starts nothing")
			}
			marked := m
			if marked.startBatch(); marked.prBatch != nil {
				t.Error("the marked ones wait for it")
			}
			if m.prActionBlocker() == "" {
				t.Error("an update's restart waits for it")
			}
			for range 3 {
				if m.prRow() == u {
					m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
				}
			}
			next := m.prRow()
			if next == u {
				t.Fatal("it moved")
			}
			p := m.prs[u]
			var second tea.Cmd
			switch mode {
			case "second merge":
				if m, second = chord(m, "m"); second == nil || len(m.prMergeWaits) != 2 {
					t.Fatalf("both wait: %v", m.prMergeWaits)
				}
			case "closed":
				m.closePopup()
			case "esc elsewhere":
				m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
			case "question elsewhere":
				m.prAsk = &prAsk{url: next, act: github.ActAdmin, text: "sure?"}
			case "changed", "changed, closed":
				p.Head = "def456"
				m.prs[u] = p
				if mode == "changed, closed" {
					m.closePopup()
				}
			}
			ask := m.prAsk
			res, run := m.Update(first())
			m = res.(model)
			if m.prMergeWaits[u] != nil || m.prAsk != ask {
				t.Fatalf("settled, and the keys are left alone: %+v", m.prAsk)
			}
			switch mode {
			case "changed", "changed, closed", "method", "admin":
				want := "it changed while ccs was checking"
				if mode == "method" || mode == "admin" {
					want = "it needs your answer, press ^X M on it again"
				}
				if o := m.prDone[u]; !o.bad || !strings.Contains(o.note, want) || acting(m, u) || len(*ran) > 0 {
					t.Errorf("not merged, and its row says why: %+v", o)
				}
				if mode == "changed, closed" && !strings.Contains(m.errorMsg, want) {
					t.Errorf("the list says so with the screen closed: %q", m.errorMsg)
				}
				return
			}
			if !acting(m, u) {
				t.Fatalf("it merges: %+v", m.prDone[u])
			}
			m = runCmd(t, m, run)
			if mode == "second merge" {
				res, run = m.Update(second())
				if m = res.(model); !acting(m, next) {
					t.Fatal("so does the second")
				}
				runCmd(t, m, run)
				if len(*ran) != 2 {
					t.Errorf("each merged once: %v", *ran)
				}
			}
		})
	}
}
