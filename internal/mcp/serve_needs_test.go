package mcp

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

const needsGH = "https://github.com/example/shop/pull/"

// needsServer has one of everything that can need the user, and a busy and
// a finished session that don't.
func needsServer(t *testing.T, write bool) *server {
	t.Helper()
	now := time.Now()
	ago := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	stamp := func(m int) string { return ago(m).UTC().Format(time.RFC3339) }
	conv := func(id, last string) transcript.Conversation {
		return transcript.Conversation{SessionID: id, Title: id, IsCustomTitle: true, LastTimestamp: stamp(60),
			Messages: []transcript.Message{{Role: "user", Text: "go"}, {Role: "assistant", Text: last}}}
	}
	halted, lapsed := conv("halted", "Working."), conv("lapsed", "Working.")
	halted.LastError, halted.LastErrorTs, halted.LastTimestamp = "529 overloaded", stamp(15), stamp(15)
	lapsed.LastError, lapsed.LastErrorTs, lapsed.LastTimestamp, lapsed.LoginLapsed = "401 authentication_error", stamp(12), stamp(12), true
	s, _ := testServer(t, write, []transcript.Conversation{conv("done", "All finished."), conv("busy", "On it."), halted, lapsed,
		conv("asked2", "Built it. Ship the parser now?"), conv("asked1", "Shall I open the PR?"), conv("tab", "Checking."), conv("elsewhere", "One thing first.")})

	oldLive, oldHeld, oldBoard, oldTabs := liveSessions, heldElsewhere, savedBoard, startingTabs
	t.Cleanup(func() { liveSessions, heldElsewhere, savedBoard, startingTabs = oldLive, oldHeld, oldBoard, oldTabs })
	liveSessions = func() map[string]sessions.LiveSession {
		out := map[string]sessions.LiveSession{}
		for id, st := range map[string]struct {
			status string
			ago    int
		}{"done": {"idle", 50}, "busy": {"busy", 5}, "halted": {"idle", 15}, "lapsed": {"idle", 12}, "asked2": {"idle", 10}, "asked1": {"idle", 30}, "tab": {"waiting", 20}, "elsewhere": {"waiting", 40}} {
			out[id] = sessions.LiveSession{PID: 1, Start: ago(600).UTC().Format(time.ANSIC), Stat: sessions.SessionStat{Status: st.status, Since: ago(st.ago)}}
		}
		tab := out["tab"]
		tab.Stat.WaitingFor = "permission prompt"
		out["tab"] = tab
		return out
	}
	heldElsewhere = func() ([]HeldPrompt, error) {
		return []HeldPrompt{{ID: "p1", Session: "elsewhere", Tool: "AskUserQuestion", At: ago(40), Questions: []HeldQuestion{{Question: "Which region?"}}}}, nil
	}
	startingTabs = func() []sessions.StartingTab {
		return []sessions.StartingTab{{Name: "untrusted", Kind: "claude", TTY: "/dev/ttys050", Since: ago(5)}}
	}
	pr := func(n, title string, owners []string, change func(*github.PRInfo)) github.PRRow {
		p := github.PRInfo{State: "OPEN", MergeState: "CLEAN", Checks: "SUCCESS", UpdatedAt: stamp(60), Title: title}
		change(&p)
		return github.PRRow{PR: needsGH + n, Owners: owners, Info: p}
	}
	savedBoard = func() (github.Board, map[string]github.PRInfo, bool) {
		b := github.Board{Watching: true}
		b.Updated = now
		b.PRs = []github.PRRow{
			pr("1", "feat: retry failed deliveries", nil, func(*github.PRInfo) {}),
			pr("2", "merges by itself", nil, func(p *github.PRInfo) { p.AutoMerge = true }),
			pr("3", "a draft", nil, func(p *github.PRInfo) { p.Draft = true }),
			pr("4", "chore: drop the old exporter", nil, func(p *github.PRInfo) { p.MergeState = "DIRTY" }),
			pr("5", "someone is on it", []string{"busy"}, func(p *github.PRInfo) { p.MergeState = "DIRTY" }),
		}
		return b, nil, true
	}
	return s
}

// The page lists what ^T Y does, in its order and words (the list's own test
// is TestNeedsOrder in internal/tui), and shows each once.
func TestServeListsWhatNeedsYou(t *testing.T) {
	s := needsServer(t, true)
	k, err := s.look(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, n := range k.needs {
		got = append(got, strings.TrimPrefix(n.Key(), needsGH))
	}
	if want := []string{"elsewhere", "tab", "launch:untrusted", "asked1", "asked2", "lapsed", "halted", "1", "4"}; !slices.Equal(got, want) {
		t.Fatalf("needs %v, want %v", got, want)
	}
	home := request(s, "GET", "/", signJWT(t, testKey, "RS256", goodClaims()), nil, nil).Body.String()
	start := strings.Index(home, "<h2>Needs you")
	end := strings.Index(home[start+1:], "<h2>") // the first of the other sessions
	if start < 0 || end < 0 {
		t.Fatalf("no list, or no other sessions under it:\n%s", home)
	}
	needs, rest := home[:start+1+end], home[start+1+end:]
	at := -1
	for _, want := range []string{"9 need you", "Which region?", "permission prompt", "Waiting on folder trust?", "Shall I open the PR?", ">Ship the parser now?",
		"Login lapsed: run /login in its tab", "Claude was overloaded: send it a message", "Ready to merge: Retry failed deliveries", "no session on it: Drop the old exporter"} {
		i := strings.Index(needs, want)
		if i <= at {
			t.Errorf("%q missing or out of order (%d after %d)", want, i, at)
		}
		at = i
	}
	for _, not := range []string{`id=tab"`, `id=asked1"`, `id=halted"`, "untrusted"} {
		if strings.Contains(rest, not) {
			t.Errorf("%s is listed again below", not)
		}
	}
	for _, want := range []string{`id=busy"`, `id=done"`} {
		if !strings.Contains(rest, want) {
			t.Errorf("%s isn't listed below", want)
		}
	}
	if strings.Contains(needs, `id=launch`) {
		t.Error("a tab still starting has no page to link to")
	}
	if !strings.Contains(needs, `href="`+needsGH+`1" rel="noopener noreferrer" target="_blank"`) {
		t.Error("a PR opens on GitHub")
	}
	if n := strings.Count(needs, "Send it a message"); n != 3 {
		t.Errorf("%d sessions offer a message, want the two that asked and the halted one", n)
	}
	if strings.Contains(needs, "Answer it here") {
		t.Error("a prompt this page doesn't hold can't be answered on it")
	}
}

// Read-only, no card offers anything the page would refuse.
func TestServeReadOnlyNeedsOfferNothing(t *testing.T) {
	home := request(needsServer(t, false), "GET", "/", signJWT(t, testKey, "RS256", goodClaims()), nil, nil).Body.String()
	if !strings.Contains(home, "Codex not known") || !strings.Contains(home, "Gemini not known") {
		t.Error("missing agent readings")
	}
	if strings.Contains(home, "Send it a message") || strings.Contains(home, "Answer it here") || !strings.Contains(home, "Answer it at the Mac") {
		t.Error("a read-only page says where to answer, and offers no write")
	}
}

func TestServeNeedsAnswered(t *testing.T) {
	s := needsServer(t, true)
	s.noteAnswered("tab", "first", liveSessions()["tab"].Stat.Since)
	k, _ := s.look(t.Context())
	if slices.ContainsFunc(k.needs, func(n Need) bool { return n.ID == "tab" }) {
		t.Error("just answered, its status yet to say so: it's off the list")
	}
}

func TestServeSaysHowOldPRsAre(t *testing.T) {
	s := needsServer(t, false)
	for want, b := range map[string]struct {
		board github.Board
		saved bool
	}{
		"hasn&#39;t run":       {},
		"it isn&#39;t running": {board: github.Board{PRsReport: github.PRsReport{Updated: time.Now().Add(-time.Hour)}}, saved: true},
		"last saw them, at":    {board: github.Board{PRsReport: github.PRsReport{Updated: time.Now().Add(-time.Hour)}, Watching: true}, saved: true},
	} {
		savedBoard = func() (github.Board, map[string]github.PRInfo, bool) { return b.board, nil, b.saved }
		if home := request(s, "GET", "/", signJWT(t, testKey, "RS256", goodClaims()), nil, nil).Body.String(); !strings.Contains(home, want) {
			t.Errorf("the page doesn't say %q", want)
		}
	}
}

// While ccs on the Mac is unused the page says what happened since; reading
// it isn't a use, so the Mac still gets its own summary.
func TestServeAway(t *testing.T) {
	s := needsServer(t, false)
	dir := t.TempDir()
	oldSettings, oldLog := state.SettingsPath, state.UpdateLogPath
	state.SettingsPath, state.UpdateLogPath = filepath.Join(dir, "settings.json"), filepath.Join(dir, "update.log")
	t.Cleanup(func() { state.SettingsPath, state.UpdateLogPath = oldSettings, oldLog })
	tok := signJWT(t, testKey, "RS256", goodClaims())
	get := func(path string) string { return request(s, "GET", path, tok, nil, nil).Body.String() }
	if !strings.Contains(get("/away"), "Nothing to show yet") {
		t.Error("with nothing kept it says so")
	}
	used := time.Now().Add(-3 * time.Hour).Round(0)
	last := AwaySummary{AwaySpell: AwaySpell{From: used.Add(-5 * time.Hour), To: used.Add(-time.Hour)}, Merged: []AwayRow{{Name: "shop#9", Text: "An older one"}}}
	if err := WithAway(func(a *AwayFile) bool { a.Used, a.Last = used, &last; return true }); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	event := `{"at":"` + at + `","event":"merged","pr":"` + needsGH + `7","title":"fix: <b>round</b> totals","logged_at":"` + at + `"}` + "\n"
	if err := os.WriteFile(github.PREventsPath(), []byte(event), 0o600); err != nil {
		t.Fatal(err)
	}
	page := get("/away")
	for _, want := range []string{"While you've been away", "3h", "shop#7", "Round&lt;/b&gt; totals", "Needs you", "Done · 1", "more on the sessions page", needsGH + "7"} {
		if !strings.Contains(strings.ReplaceAll(page, "&lt;b&gt;round", "Round"), want) {
			t.Errorf("the away page lacks %q", want)
		}
	}
	if strings.Index(page, "Needs you") > strings.Index(page, "Done · 1") {
		t.Error("what needs the user comes first")
	}
	if home := get("/"); !strings.Contains(home, "1 done · 1 PR merged") || !strings.Contains(home, `href="/away"`) {
		t.Error("the sessions page counts what happened and links to it")
	}
	if a := LoadAway(); !a.Used.Equal(used) || a.Last.Merged[0].Name != "shop#9" {
		t.Errorf("a page view changed away.json: %+v", a)
	}
	// ccs used again: the last summary it kept.
	WithAway(func(a *AwayFile) bool { a.Used = time.Now(); return true })
	if page := get("/away"); !strings.Contains(page, "While you were away") || !strings.Contains(page, "An older one") {
		t.Error("back at the Mac, it shows the last summary")
	}
}

func TestPhoneAnswerNeverHidesAnotherQuestion(t *testing.T) {
	s := needsServer(t, true)
	now := time.Now()
	s.now = func() time.Time { return now }
	s.noteAnswered("tab", "first", liveSessions()["tab"].Stat.Since)
	check := func(visible bool) {
		t.Helper()
		k, err := s.look(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.ContainsFunc(k.needs, func(n Need) bool { return n.ID == "tab" }); got != visible {
			t.Errorf("question visible=%t, want %t", got, visible)
		}
	}
	check(false)
	old := heldElsewhere
	heldElsewhere = func() ([]HeldPrompt, error) {
		return []HeldPrompt{{ID: "next", Session: "tab", Tool: "Bash", At: now}}, nil
	}
	check(true)
	heldElsewhere = old
	now = now.Add(time.Minute)
	check(true)
}

func TestAsideServeNeeds(t *testing.T) {
	s := needsServer(t, true)
	old := state.SettingsPath
	state.SettingsPath = filepath.Join(t.TempDir(), "settings.json")
	t.Cleanup(func() { state.SettingsPath = old })
	if _, err := github.ChangeAside(needsGH+"4", 0, github.Aside{Set: 1}); err != nil {
		t.Fatal(err)
	}
	k, err := s.look(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	for _, n := range k.needs {
		seen = append(seen, n.Key())
	}
	if slices.Contains(seen, needsGH+"4") || !slices.Contains(seen, needsGH+"1") || !slices.Contains(seen, "tab") {
		t.Fatal(seen)
	}
}
