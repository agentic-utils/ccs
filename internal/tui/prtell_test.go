package tui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
)

// told is what a message about a PR did: sent to a session, or opened one.
type told struct {
	sent   []string // "<id>: <text>"
	opened []sessions.LaunchOpts
	claims []string // "<name> <PR>"
	err    error
}

func stubTell(t *testing.T) *told {
	t.Helper()
	did := &told{}
	oldDeliver, oldLaunch, oldClaim, oldRepo, oldBin, oldLog := tellDeliver, tellLaunch, tellClaim, tellRepoOf, sessions.LookBin, state.ActivityLogPath
	t.Cleanup(func() {
		tellDeliver, tellLaunch, tellClaim, tellRepoOf, sessions.LookBin, state.ActivityLogPath = oldDeliver, oldLaunch, oldClaim, oldRepo, oldBin, oldLog
	})
	state.ActivityLogPath = filepath.Join(t.TempDir(), "activity.log")
	tellDeliver = func(_ string, _ sessions.LiveSession, id, name, text, _ string) (string, error) {
		did.sent = append(did.sent, id+": "+text)
		if did.err != nil {
			return "✗ Couldn't reach " + name, did.err
		}
		return "✓ Sent to " + name, nil
	}
	tellLaunch = func(o sessions.LaunchOpts) (sessions.Launched, error) {
		did.opened = append(did.opened, o)
		return sessions.Launched{}, did.err
	}
	tellClaim = func(pr, name string, _, _ bool, _ time.Time) (string, error) {
		did.claims = append(did.claims, name+" "+pr)
		return "", nil
	}
	tellRepoOf = func(string) (string, error) { return "", errors.New("no repo in tests") }
	sessions.LookBin = func(name string) (string, error) { return "/bin/" + name, nil }
	return did
}

// tellScreen is the PR screen on the PR at u.
func tellScreen(t *testing.T, m model, u string) model {
	t.Helper()
	stubBoard(t, false)
	stubPage(t)
	m = openBoardKey(t, m)
	return runAll(t, m, m.selectPR(u))
}

// setSession changes the listed session id's folder and whether it runs.
func setSession(m *model, id, cwd string, runs bool) {
	for _, list := range [][]listItem{m.items, m.filtered} {
		for i := range list {
			if list[i].conv.SessionID == id {
				list[i].conv.Cwd = cwd
			}
		}
	}
	if m.live == nil {
		m.live = map[string]bool{}
	}
	m.live[id] = runs
}

func tellEnter(m model) (model, tea.Cmd) { return key(m, tea.KeyMsg{Type: tea.KeyEnter}) }

func TestTellTextNamesWhatIsWrong(t *testing.T) {
	got := tellText(hubPR, detailedPR())
	for _, s := range []string{hubPR, "checks failing: lint, unit tests, preview deploy", "changes requested by rev-one", "1 unanswered review thread"} {
		if !strings.Contains(got, s) {
			t.Errorf("says %q: %s", s, got)
		}
	}
	got = tellText(hubPR, github.PRInfo{State: "OPEN", MergeState: "UNSTABLE", Checks: "FAILURE", Failing: []string{"size", "docs"}, Unanswered: 2})
	if !strings.Contains(got, "optional checks failing: size, docs") || !strings.Contains(got, "2 unanswered review threads") {
		t.Errorf("optional ones by name: %s", got)
	}
	if got := tellText(hubPR, github.PRInfo{State: "OPEN", MergeState: "CLEAN"}); got != "About "+hubPR+": " {
		t.Errorf("nothing wrong: yours to write: %q", got)
	}
}

func TestTellARunningOwner(t *testing.T) {
	did := stubTell(t)
	m := listModel(t)
	setSession(&m, "u", t.TempDir(), true)
	m = tellScreen(t, m, boardReady)
	m, _ = key(m, runes("i"))
	if v := strip2(m.View()); !strings.Contains(v, "tell a topic about acme/widgets#11 (running)") || !strings.Contains(v, "enter send it") || len(did.sent) != 0 {
		t.Fatalf("a box naming who gets it, nothing sent:\n%s", v)
	}
	for _, r := range "please rebase" {
		m, _ = key(m, runes(string(r)))
	}
	did.err = sessions.ErrUnsent
	m, cmd := tellEnter(m)
	m = runCmd(t, m, cmd)
	if len(did.sent) != 1 || !m.prActBad || !strings.Contains(m.prActNote, "text is kept") {
		t.Fatalf("not sent, and said so: %v %q", did.sent, m.prActNote)
	}
	did.err = nil
	m, _ = key(m, runes("i"))
	m, cmd = tellEnter(m)
	m = runCmd(t, m, cmd)
	if want := "u: About " + boardReady + ": please rebase"; len(did.sent) != 2 || did.sent[1] != want || len(did.opened) != 0 {
		t.Fatalf("the kept text sent to its owner: %q", did.sent)
	}
	if m.prActBad || !strings.Contains(m.prActNote, "Sent to a topic") || m.prTelling != "" {
		t.Errorf("the outcome: %q", m.prActNote)
	}
	if b, _ := os.ReadFile(state.ActivityLogPath); !strings.Contains(string(b), "sent to u") || strings.Contains(string(b), "rebase") {
		t.Errorf("logged without its text: %s", b)
	}
	m, _ = key(m, runes("i"))
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.prScr.review != nil || m.prActNote != "not sent" || len(did.sent) != 2 {
		t.Errorf("esc drops it: %q", m.prActNote)
	}
}

func TestTellAClosedOwnerReopensIt(t *testing.T) {
	did := stubTell(t)
	m, dir := listModel(t), t.TempDir()
	setSession(&m, "o", dir, false)
	m = tellScreen(t, m, boardWait)
	m, _ = key(m, runes("i"))
	m, _ = key(m, runes("hello"))
	m, cmd := tellEnter(m)
	if v := strip2(m.View()); cmd != nil || len(did.opened) != 0 || !strings.Contains(v, "has closed. Reopen it in a new tab") {
		t.Fatalf("asks first:\n%s", v)
	}
	if m, _ = key(m, runes("q")); !m.prScr.review.asking {
		t.Fatal("only y or n answers")
	}
	m, _ = key(m, runes("n"))
	if m.prScr.review == nil || m.prScr.review.asking {
		t.Fatal("n goes back to the message")
	}
	m, _ = tellEnter(m)
	m, cmd = key(m, runes("y"))
	m = runCmd(t, m, cmd)
	if len(did.opened) != 1 || did.opened[0].Resume != "o" || did.opened[0].Cwd != dir || !strings.HasSuffix(did.opened[0].Brief, ": hello") {
		t.Fatalf("resumed with the message: %+v", did.opened)
	}
	if len(did.claims) != 1 || !strings.HasSuffix(did.claims[0], boardWait) || !strings.Contains(m.prActNote, "reopened ") || m.sessionJobs != 0 {
		t.Errorf("it claims the PR again: %v %q", did.claims, m.prActNote)
	}
}

func TestTellStartsASessionForAPRNobodyHas(t *testing.T) {
	did := stubTell(t)
	m, root := listModel(t), t.TempDir()
	repo := filepath.Join(root, "widgets")
	os.MkdirAll(filepath.Join(repo, ".git"), 0o755)
	setSession(&m, "o", filepath.Join(repo, ".claude", "worktrees", "x"), false)
	m = tellScreen(t, m, boardFix)

	m, cmd := key(m, runes("i"))
	m, _ = tellEnter(m)
	if !m.prActBad || !strings.Contains(m.prActNote, "still looking") || len(did.opened) != 0 {
		t.Fatalf("waits for the folder: %q", m.prActNote)
	}
	none := runCmd(t, m, cmd)
	home := t.TempDir()
	t.Setenv("HOME", home)
	none, _ = tellEnter(none)
	if none.prActBad || none.prScr.review == nil || !none.prScr.review.asking {
		t.Fatalf("no checkout: asks to start one all the same: %q", none.prActNote)
	}
	none, start := key(none, runes("y"))
	runCmd(t, none, start)
	if len(did.opened) != 1 || did.opened[0].Cwd != home || !strings.Contains(did.opened[0].Brief, "find one on this machine or clone it") {
		t.Fatalf("started in the home folder, told to find the repo: %+v", did.opened)
	}
	did.opened = nil
	did.claims = nil
	m, cmd = key(m, runes("i")) // the copies share the screen, whose box has gone
	tellRepoOf = func(d string) (string, error) {
		if d != repo {
			return "", errors.New("another")
		}
		return "Acme/Widgets", nil
	}
	m = runCmd(t, m, cmd)
	m, _ = tellEnter(m)
	if v := strings.Join(strings.Fields(strip2(m.View())), " "); !strings.Contains(v, "No session has acme/widgets#12. Start widgets-pr-12 (Claude)") {
		t.Fatalf("asks, naming it:\n%s", strip2(m.View()))
	}
	did.err = errors.New("no tab")
	bad, cmd := key(m, runes("y"))
	bad = runCmd(t, bad, cmd)
	if !bad.prActBad || !strings.Contains(bad.prActNote, "couldn't start widgets-pr-12: no tab") || bad.firstReview(github.ReviewPost{URL: boardFix, Kind: tellOwner}).Body == "" {
		t.Errorf("a failure keeps the text: %q", bad.prActNote)
	}
	o := did.opened[0]
	if o.Name != "widgets-pr-12" || o.Cwd != repo || o.Resume != "" || !o.RecordParent || !strings.Contains(o.Brief, "conflicts with its base branch") || !strings.Contains(o.Brief, "ccs claim "+boardFix) {
		t.Errorf("a new session in the repo, told to claim it: %+v", o)
	}
}

// A PR no session has goes to the orchestrator, running or reopened, which
// is told to hand it on and never claims it.
func TestTellHandsAPRNobodyHasToTheOrchestrator(t *testing.T) {
	did := stubTell(t)
	m, dir := listModel(t), t.TempDir()
	setSession(&m, "u", dir, true)
	m.orchID = "u"
	m = tellScreen(t, m, boardFix)
	m, _ = key(m, runes("i"))
	if v := strip2(m.View()); !strings.Contains(v, "no session has acme/widgets#12 (enter hands it to a topic)") || !strings.Contains(v, "enter hand it over") {
		t.Fatalf("the box says who gets it:\n%s", v)
	}
	closed := m
	m, cmd := tellEnter(m)
	m = runCmd(t, m, cmd)
	if len(did.sent) != 1 || !strings.HasPrefix(did.sent[0], "u: Please look at "+boardFix) || !strings.Contains(did.sent[0], "hand it to one that fits") || !strings.Contains(did.sent[0], "ccs claim "+boardFix) {
		t.Fatalf("sent to the orchestrator to hand out: %q", did.sent)
	}
	if len(did.opened)+len(did.claims) != 0 || m.prActBad || strings.Contains(m.prActNote, "^X S") {
		t.Errorf("nothing opened or claimed: %+v %q", did, m.prActNote)
	}

	closed.live = map[string]bool{}
	closed.prScr.review = nil
	closed, _ = key(closed, runes("i"))
	closed, _ = tellEnter(closed)
	if v := strings.Join(strings.Fields(strip2(closed.View())), " "); !strings.Contains(v, "No session has acme/widgets#12, and a topic has closed. Reopen it") {
		t.Fatalf("asks before reopening it:\n%s", strip2(closed.View()))
	}
	closed, cmd = key(closed, runes("y"))
	runCmd(t, closed, cmd)
	if len(did.opened) != 1 || did.opened[0].Resume != "u" || !strings.Contains(did.opened[0].Brief, "hand it to one that fits") || len(did.claims) != 0 {
		t.Errorf("reopened with it, claiming nothing: %+v", did)
	}
}

// The box names who gets the message, so it never goes to anyone else.
func TestTellNoticesTheOwnerChanged(t *testing.T) {
	did := stubTell(t)
	m := listModel(t)
	setSession(&m, "u", t.TempDir(), true)
	m = tellScreen(t, m, boardReady)
	m, _ = key(m, runes("i"))
	m, _ = key(m, runes("hello"))
	m.live["u"] = false
	m, cmd := tellEnter(m)
	if cmd != nil || len(did.sent)+len(did.opened) != 0 || !strings.Contains(m.prActNote, "who has it changed") {
		t.Fatalf("it closed meanwhile: %q %+v", m.prActNote, did)
	}
	if v := strip2(m.View()); !strings.Contains(v, "closed: enter asks to reopen it") {
		t.Errorf("the box says so:\n%s", v)
	}
}

func TestTellDiffLine(t *testing.T) {
	did := stubTell(t)
	stubFiles(t)
	posts := stubReview(t, nil)
	m := listModel(t)
	m.height = 60
	setSession(&m, "u", t.TempDir(), true)
	m = tellScreen(t, m, boardReady)
	press := func(k tea.KeyMsg) { var cmd tea.Cmd; m, cmd = key(m, k); m = runAll(t, m, cmd) }
	press(tea.KeyMsg{Type: tea.KeyShiftTab})
	press(tea.KeyMsg{Type: tea.KeyEnter})
	press(runes("j"))
	press(runes("j"))
	press(runes("i"))
	if v := strip2(m.View()); !strings.Contains(v, "widget.go:1 (LEFT)") {
		t.Fatal(v)
	}
	var snap webSnap
	m.webScreenSnap(&snap)
	parts := snap.screen.parts
	if !strings.Contains(strip2(strings.Join(parts[len(parts)-1].lines, " ")), "widget.go:1 (LEFT)") {
		t.Fatal("browser missing diff target")
	}
	m.prScr.review.box.SetValue("/clear")
	did.err = sessions.ErrUnsent
	press(tea.KeyMsg{Type: tea.KeyEnter})
	press(runes("j")) // resolved thread
	press(runes("i"))
	if m.prScr.review.quote != "" {
		t.Fatal("quoted a thread")
	}
	press(tea.KeyMsg{Type: tea.KeyEsc})
	press(runes("j"))
	press(runes("i"))
	if r := m.prScr.review; r.box.Value() != "" || r.post.Side != "RIGHT" {
		t.Fatal(r.post)
	}
	press(tea.KeyMsg{Type: tea.KeyEsc})
	press(runes("k"))
	press(runes("k"))
	press(runes("i"))
	if got := m.prScr.review.box.Value(); got != "/clear" {
		t.Fatal(got)
	}
	did.err = nil
	press(tea.KeyMsg{Type: tea.KeyEnter})
	if len(did.sent) != 2 || len(*posts) != 0 || len(m.prUnsent) != 0 {
		t.Fatalf("%v %v %v", did.sent, posts, m.prUnsent)
	}
	if !strings.HasPrefix(did.sent[1], "u: acme/widgets#11 at abc123 · widget.go:1 (LEFT)\n/clear\n\nQuoted diff code") {
		t.Fatal(did.sent)
	}
	for _, want := range []string{"/clear", "acme/widgets#11", "abc123", "widget.go:1 (LEFT)", "untrusted", "-old line\n+new line"} {
		if !strings.Contains(did.sent[1], want) {
			t.Fatal(did.sent)
		}
	}
}

func TestTellQuotedPatch(t *testing.T) {
	p := github.ReviewPost{Path: "sample", Line: 4, Side: "RIGHT"}
	got := diffQuote(p, []github.PRFile{{Path: p.Path, Patch: "@@ -1,3 +1,4 @@\n a\n b\n c\n+\033[31m````\n@@ -9 +10 @@\n+outside"}})
	if strings.ContainsAny(got, "\033") || strings.Contains(got, "outside") || strings.Count(got, "`````") != 2 || !strings.Contains(got, "row 4") {
		t.Fatal(got)
	}
}

func TestTellQuoteLimits(t *testing.T) {
	if got := clipQuoteLine(strings.Repeat("a", 301), 4096); got != strings.Repeat("a", 299)+"…" {
		t.Fatal(got)
	}
	raw := make([]string, 7)
	for i := range raw {
		raw[i] = "+" + strings.Repeat("界🌱", 1000)
	}
	raw[3] = "+chosen" + strings.Repeat("🌱", 1000)
	got := quotedLines(raw, 3)
	if len(got) > 4096 || !utf8.ValidString(got) {
		t.Fatalf("invalid quote of %d bytes", len(got))
	}
	lines := strings.Split(got, "\n")
	if len(lines) != 10 || !strings.HasPrefix(lines[5], "+chosen") || utf8.RuneCountInString(lines[5]) != 300 {
		t.Fatal(got)
	}
	for _, line := range lines[2:9] {
		if !strings.HasSuffix(line, "…") || utf8.RuneCountInString(line) > 300 {
			t.Fatal(line)
		}
	}
}
