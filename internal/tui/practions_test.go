package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/github"
)

const hubPR = "https://github.com/o/r/pull/7"

// stubPRAct replaces prActRun, recording each action; the PR is in state
// after once it's done.
func stubPRAct(t *testing.T, after string, err error) *[]github.PRAction {
	t.Helper()
	old := prActRun
	ran := &[]github.PRAction{}
	prActRun = func(a github.PRAction, u string) github.PRActResult {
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

func TestPRMergeAsksThenMergesAndRefreshes(t *testing.T) {
	ran := stubPRAct(t, "MERGED", nil)
	m := openPop(hubModel(t))
	if v := strip2(m.View()); !strings.Contains(v, "^X M merge") || !strings.Contains(v, "^X A admin merge") || !strings.Contains(v, "^X C close") {
		t.Fatalf("a ready PR's row offers merge, admin merge and close:\n%s", v)
	}
	m, cmd := chord(m, "m")
	if cmd != nil || m.prAsk == nil || m.prAsk.act != github.ActMerge || m.prAsk.red {
		t.Fatalf("^X M on a ready PR asks to merge it: %+v", m.prAsk)
	}
	if v := strip2(m.View()); !strings.Contains(v, "Merge r#7 with a merge commit?") {
		t.Errorf("the question says what it will do:\n%s", v)
	}
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if cmd != nil || m.prAsk == nil || m.linksInput.Value() != "" {
		t.Fatal("a key that isn't y or n is ignored while it asks")
	}
	m, cmd = yes(m)
	if m.prActing != hubPR {
		t.Fatal("y starts it")
	}
	m = runCmd(t, m, cmd)
	if len(*ran) != 1 || (*ran)[0] != github.ActMerge {
		t.Errorf("one merge ran: %v", *ran)
	}
	if m.prActing != "" || m.prs[hubPR].State != "MERGED" || !strings.Contains(m.prActNote, "r#7 merged; told worker") {
		t.Errorf("its outcome shows and its row is refreshed: %q %+v", m.prActNote, m.prs[hubPR])
	}
	if !m.linksOpen {
		t.Error("the popup stays open")
	}
}

func TestPRMergeNotReadyTurnsOnAutoMerge(t *testing.T) {
	stubPRAct(t, "OPEN", nil)
	m := hubModel(t)
	m.prs[hubPR] = github.PRInfo{State: "OPEN", MergeState: "BLOCKED", Checks: "PENDING", Title: "made-up change"}
	m = openPop(m)
	if v := strip2(m.View()); !strings.Contains(v, "^X M auto-merge") {
		t.Errorf("a PR not ready offers auto-merge:\n%s", v)
	}
	m, _ = chord(m, "m")
	if m.prAsk == nil || m.prAsk.act != github.ActAutoMerge || !strings.Contains(m.prAsk.text, "auto-merge") {
		t.Fatalf("^X M on a PR not ready asks to turn on auto-merge: %+v", m.prAsk)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")})
	if m.prAsk != nil || !m.linksOpen || m.prActing != "" {
		t.Error("n cancels, the popup open")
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

func TestPRAdminMergeAsksInRed(t *testing.T) {
	ran := stubPRAct(t, "MERGED", nil)
	m := openPop(hubModel(t))
	m, _ = chord(m, "a")
	if m.prAsk == nil || m.prAsk.act != github.ActAdmin || !m.prAsk.red || !strings.Contains(m.prAsk.text, "bypasses") {
		t.Fatalf("^X A asks in red, saying it bypasses the rules: %+v", m.prAsk)
	}
	if !strings.Contains(m.prActLine(90), "\033[1;31mMerge r#7 as admin?") {
		t.Error("the admin question is drawn red")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.prAsk != nil || !m.linksOpen || len(*ran) != 0 {
		t.Error("esc cancels the question and leaves the popup open")
	}
}

func TestPRCloseAndReopen(t *testing.T) {
	ran := stubPRAct(t, "CLOSED", nil)
	m := openPop(hubModel(t))
	m, _ = chord(m, "c")
	if m.prAsk == nil || m.prAsk.act != github.ActClose {
		t.Fatalf("^X C asks to close it: %+v", m.prAsk)
	}
	m, cmd := yes(m)
	m = runCmd(t, m, cmd)
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	if v := strip2(m.View()); !strings.Contains(v, "^X C reopen") || strings.Contains(v, "^X M") {
		t.Errorf("a closed PR offers only reopen:\n%s", v)
	}
	m, _ = chord(m, "c")
	if m.prAsk == nil || m.prAsk.act != github.ActReopen {
		t.Fatalf("^X C on a closed PR asks to reopen it: %+v", m.prAsk)
	}
	m, cmd = yes(m)
	runCmd(t, m, cmd)
	if len(*ran) != 2 || (*ran)[1] != github.ActReopen {
		t.Errorf("closed then reopened: %v", *ran)
	}
}

func TestPRActionFailureShowsRed(t *testing.T) {
	stubPRAct(t, "", errorString("exit status 1: Pull request is not mergeable"))
	m := openPop(hubModel(t))
	m, _ = chord(m, "m")
	m, cmd := yes(m)
	m = runCmd(t, m, cmd)
	if !m.prActBad || !strings.Contains(m.prActNote, "couldn't merge r#7: exit status 1") || m.prs[hubPR].State != "OPEN" {
		t.Errorf("a failure says so and changes nothing: %q %+v", m.prActNote, m.prs[hubPR])
	}
}

func TestPRActionOneAtATime(t *testing.T) {
	stubPRAct(t, "MERGED", nil)
	m := openPop(hubModel(t))
	m, _ = chord(m, "m")
	m, _ = yes(m)
	m, cmd := chord(m, "d")
	if cmd != nil || !strings.Contains(m.prActNote, "still being acted on") {
		t.Errorf("a second action waits for the first: %q", m.prActNote)
	}
}

func TestPRKeysIgnoreOtherRows(t *testing.T) {
	ran := stubPRAct(t, "MERGED", nil)
	m := openPop(hubModel(t))
	for m.linksTab != tabLinks {
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyTab})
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
