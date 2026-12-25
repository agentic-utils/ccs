package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
)

// awayWorld is a folder of its own for away.json and the events file, a ccs
// watch that runs, and a model started in it.
func awayWorld(t *testing.T) model {
	t.Helper()
	dir := t.TempDir()
	settings, log, running := state.SettingsPath, state.UpdateLogPath, github.PRWatchRunning
	state.SettingsPath, state.UpdateLogPath = filepath.Join(dir, "settings.json"), filepath.Join(dir, "update.log")
	github.PRWatchRunning = func() bool { return true }
	t.Cleanup(func() { state.SettingsPath, state.UpdateLogPath, github.PRWatchRunning = settings, log, running })
	m := chatModel(t)
	m.lastScan = map[string]sessions.LiveSession{}
	m.startAway(false, false)
	return m
}

// lastUsed sets when any ccs was last used.
func lastUsed(t *testing.T, ago time.Duration, version string) time.Time {
	t.Helper()
	at := time.Now().Add(-ago).Round(0)
	if err := mcp.WithAway(func(a *mcp.AwayFile) bool { a.Used, a.Version = at, version; return true }); err != nil {
		t.Fatal(err)
	}
	return at
}

func writeEvents(t *testing.T, at time.Time, events ...string) {
	t.Helper()
	f, err := os.OpenFile(github.PREventsPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, e := range events {
		stamp := at.UTC().Format(time.RFC3339)
		fmt.Fprintf(f, `{"at":"%s",%s,"logged_at":"%s"}`+"\n", stamp, e, stamp)
	}
}

func mergedEvent(n int, title string) string {
	return fmt.Sprintf(`"event":"merged","pr":"https://github.com/acme/app/pull/%d","title":"%s"`, n, title)
}

func sessionEvent(kind, name, reason string) string {
	return fmt.Sprintf(`"event":"%s","session":"%s","session_id":"id-%s","reason":"%s"`, kind, name, name, reason)
}

// comeBack gives m the message that ends the spell and runs what it starts.
func comeBack(t *testing.T, m model, msg tea.Msg) model {
	t.Helper()
	m.away.savedAt = time.Time{}
	cmd := m.noteAwayUse(msg)
	if cmd == nil {
		t.Fatalf("%T is no use", msg)
	}
	res, _ := m.Update(cmd())
	return res.(model)
}

func TestAwaySaysWhatHappened(t *testing.T) {
	m := awayWorld(t)
	m.live["id-stuck"], m.live["id-auth"], m.live["id-back"] = true, true, true
	from := lastUsed(t, 3*time.Hour, state.Version)
	writeEvents(t, from.Add(-time.Hour), mergedEvent(1, "feat: before you left"))
	writeEvents(t, from.Add(time.Hour),
		mergedEvent(12, "feat(ui): show the total"), mergedEvent(12, "feat(ui): show the total"), mergedEvent(9, "fix: a crash"),
		`"event":"checks_passed","pr":"https://github.com/acme/app/pull/30","title":"routine"`,
		sessionEvent("session_started", "routine", ""),
		sessionEvent("session_stalled", "stuck", "idle 20m, nothing pending; idle with 2 open todos, so it won't be closed automatically"),
		sessionEvent("session_stalled", "auth", "its last turn ended on an API error (401 authentication_error) 20m ago: stuck, not finished; message it to carry on"),
		sessionEvent("session_stalled", "back", "idle 20m, nothing pending"), sessionEvent("session_active", "back", ""),
		sessionEvent("session_done", "finisher", "says it's finished: The export works and is released."), sessionEvent("session_ended", "finisher", ""))
	m = comeBack(t, m, tea.FocusMsg{})
	if !m.away.open {
		t.Fatal("it didn't open")
	}
	got := strip2(strings.Join(m.awayLines(100), "\n"))
	for _, want := range []string{"stuck  2", "stopped with open todos", "login expired", "done  2 · 2 PRs merged", "Merged in app  2 PRs", "→ A crash; Show the total", "finisher", "→ The export works and is released."} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	for _, not := range []string{"before you left", "outine", " back", "ccs watch", "updated"} {
		if strings.Contains(got, not) {
			t.Errorf("%q has no place in\n%s", not, got)
		}
	}
}

func TestAwayNothingToSay(t *testing.T) {
	m := awayWorld(t)
	from := lastUsed(t, 3*time.Hour, "0.0.1")
	writeEvents(t, from.Add(time.Hour), sessionEvent("session_started", "a", ""), `"event":"claimed","pr":"https://github.com/acme/app/pull/3"`)
	m.updatedOpen, m.updatedFrom = true, "0.0.1"
	m = comeBack(t, m, tea.FocusMsg{})
	if m.away.open || m.away.ready != nil || !m.updatedOpen || mcp.LoadAway().Last != nil {
		t.Errorf("nothing of note: no popup, and the update's own note stays: %+v", m.away)
	}
}

// One spell is shown once: by the first ccs used, whatever else is used after.
func TestAwayOneSpellOnce(t *testing.T) {
	m := awayWorld(t)
	other := m
	lastUsed(t, 2*time.Hour, state.Version)
	writeEvents(t, time.Now().Add(-time.Hour), mergedEvent(4, "feat: x"))
	m = comeBack(t, m, tea.FocusMsg{})
	if other = comeBack(t, other, tea.FocusMsg{}); !m.away.open || other.away.open || other.away.ready != nil {
		t.Errorf("first %v, other %v", m.away.open, other.away.open)
	}
	m.away.open = false
	if m = comeBack(t, m, tea.KeyMsg{Type: tea.KeyDown}); m.away.open || m.away.ready != nil {
		t.Error("shown twice")
	}
	// ccs closed and started again within the hour: nothing. After it: a spell.
	if s, _ := mcp.ClaimAway(time.Now().Add(59 * time.Minute)); s != nil {
		t.Error("59 minutes is no spell")
	}
	if s, _ := mcp.ClaimAway(time.Now().Add(3 * time.Hour)); s == nil {
		t.Error("two hours later is one, whichever ccs it is")
	}
}

func TestAwayFirstRunEver(t *testing.T) {
	awayWorld(t)
	if s, err := mcp.ClaimAway(time.Now()); s != nil || err != nil {
		t.Errorf("a first use ends no spell: %+v %v", s, err)
	}
}

func TestAwayWaitsForAMoment(t *testing.T) {
	for name, busy := range map[string]func(*model){
		"typing":        func(m *model) { m.lastKeyAt = time.Now() },
		"a draft":       func(m *model) { m.chatInput.SetValue("half a thought") },
		"a search":      func(m *model) { m.textInput.SetValue("logs") },
		"another popup": func(m *model) { m.helpOpen = true },
		"a prompt":      func(m *model) { m.renaming = true },
		"a chord":       func(m *model) { m.chordX = true },
		"the PR screen": func(m *model) { m.prScr = &prScreen{} },
	} {
		m := awayWorld(t)
		m.away.ready, m.away.readyAt = &awaySummary{Merged: []awayRow{{Name: "app#1", Text: "x"}}}, time.Now()
		busy(&m)
		if m.awayStep(); m.away.open || m.away.ready == nil {
			t.Errorf("%s: opened over it", name)
		}
	}
	m := awayWorld(t)
	m.away.ready, m.away.readyAt = &awaySummary{Merged: []awayRow{{Name: "app#1", Text: "x"}}}, time.Now()
	m.updatedOpen = true
	if m.awayStep(); !m.away.open {
		t.Error("nothing in the way but the update's note, which it replaces")
	}
	m.away.open, m.away.ready, m.away.readyAt, m.helpOpen = false, m.away.shown, time.Now().Add(-awayGiveUp-time.Second), true
	if m.awayStep(); m.away.ready != nil || !strings.Contains(m.errorMsg, "^T H") {
		t.Errorf("it gives up and says where it is: %q", m.errorMsg)
	}
}

func TestAwayHalfAnsweredQuestion(t *testing.T) {
	m, _, _ := menuPane(t, colour())
	m.away.ready, m.away.readyAt = &awaySummary{Merged: []awayRow{{Name: "app#1", Text: "x"}}}, time.Now()
	h, _, ok := m.selectedHeld()
	if !ok {
		t.Fatal("no held question")
	}
	m.lastKeyAt = time.Time{}
	m.menus[h.ID].picks = map[int][]int{0: {1}}
	if m.awayStep(); m.away.open {
		t.Error("opened over a question being answered")
	}
}

func TestAwayKeys(t *testing.T) {
	m := awayWorld(t)
	var rows []awayRow
	for i := range 20 {
		rows = append(rows, awayRow{Name: fmt.Sprintf("app#%d", i), Text: "text"})
	}
	m.height = 20
	m.showAway(&awaySummary{Merged: rows})
	if m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc}); !m.away.open {
		t.Error("a key meant for something else closed it as it came up")
	}
	m.away.shownAt = time.Time{}
	n := len(m.awayLines(m.awayWidth()))
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	if len(m.awayLines(m.awayWidth())) <= n || m.textInput.Value() != "" {
		t.Error("a shows every row, and types nothing")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyPgDown})
	if m.away.scroll == 0 {
		t.Error("pgdn scrolls")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")})
	if !m.away.off || !loadSettings().NoAwaySummary {
		t.Error("s turns it off, and that is saved")
	}
	if m, _ = chordT(m, "h"); m.away.open {
		t.Error("^T H closes it")
	}
	mcp.WithAway(func(a *mcp.AwayFile) bool { a.Last = &awaySummary{Merged: rows}; return true })
	if m, _ = chordT(m, "h"); !m.away.open {
		t.Error("^T H opens the last one, off or not")
	}
	if m, _ = chordT(m, "y"); m.away.open || m.needs == nil {
		t.Error("^T Y goes from it to what needs you")
	}
}

func TestAwayOffOnlyKeepsIt(t *testing.T) {
	m := awayWorld(t)
	m.away.off = true
	lastUsed(t, 2*time.Hour, state.Version)
	writeEvents(t, time.Now().Add(-time.Hour), mergedEvent(4, "feat: x"))
	if m = comeBack(t, m, tea.FocusMsg{}); m.away.open || m.away.ready != nil {
		t.Error("it's off")
	}
}

// An update's restart: no use of its own, and an unread summary survives it.
func TestAwayAcrossAnUpdate(t *testing.T) {
	m := awayWorld(t)
	m.startAway(false, true)
	lastUsed(t, 2*time.Hour, "0.0.1")
	if m.noteAwayUse(tea.FocusMsg{}) != nil {
		t.Error("the terminal's focus report at a restart isn't you")
	}
	if m.noteAwayUse(tea.KeyMsg{Type: tea.KeyDown}) == nil {
		t.Error("a key is")
	}
	s := awaySummary{AwaySpell: awaySpell{From: time.Now().Add(-2 * time.Hour), To: time.Now(), Version: "0.0.1"}, Merged: []awayRow{{Name: "app#1", Text: "x"}}}
	saveAwayCmd(s)()
	m.showAway(&s)
	if m.waitReason() == "a popup open" {
		t.Error("left open, it must not hold up an update")
	}
	saved := m.uiState()
	after := awayWorldAgain(t, m)
	after.updatedOpen, after.updatedFrom = true, "0.0.1"
	after.restore(saved)
	if !after.away.open || after.updatedOpen || !strings.Contains(strip2(after.awayPopup()), "ccs updated from v0.0.1") {
		t.Errorf("open %v, the update's own note %v", after.away.open, after.updatedOpen)
	}
}

// awayWorldAgain is a new model in m's folder, as after a restart.
func awayWorldAgain(t *testing.T, m model) model {
	t.Helper()
	n := chatModel(t)
	n.lastScan = m.lastScan
	n.startAway(false, true)
	return n
}

// One left unread through another spell comes back covering both.
func TestAwayUnreadCarriesOver(t *testing.T) {
	m := awayWorld(t)
	first := time.Now().Add(-9 * time.Hour).Round(0)
	m.showAway(&awaySummary{AwaySpell: awaySpell{From: first, To: first.Add(2 * time.Hour)}, Merged: []awayRow{{Name: "app#1", Text: "x"}}})
	writeEvents(t, first.Add(time.Hour), mergedEvent(1, "feat: x"))
	lastUsed(t, 7*time.Hour, state.Version)
	writeEvents(t, time.Now().Add(-time.Hour), mergedEvent(2, "feat: y"))
	m = comeBack(t, m, tea.FocusMsg{})
	if !m.away.shown.From.Equal(first) || len(m.away.shown.Merged) != 2 {
		t.Errorf("%+v", m.away.shown)
	}
}

func TestAwayWatchGap(t *testing.T) {
	m := awayWorld(t)
	now := time.Now()
	s := awaySpell{From: now.Add(-4 * time.Hour), To: now}
	got := m.summariseAway(s, awayRaw{Gap: 2 * time.Hour, Stopped: true, Watched: true})
	if !m.worthTelling(got, awayRaw{Watched: true}) {
		t.Error("someone who runs ccs watch hears that it stopped")
	}
	if m.worthTelling(got, awayRaw{}) {
		t.Error("someone who doesn't run it isn't told each time")
	}
	m.showAway(&got)
	if txt := strip2(strings.Join(m.awayLines(200), " ")); !strings.Contains(txt, "ccs watch wasn't running for 2h of this") || !strings.Contains(txt, "stopped when you came back") {
		t.Error(txt)
	}
}

// A session whose loaded transcript ends on an error counts without ccs
// watch, once, with others stopped by the same.
func TestAwayStuckFromLoadedSessions(t *testing.T) {
	m := awayWorld(t)
	now := time.Now()
	i, _ := m.itemAt("live")
	m.items[i].conv.LastError, m.items[i].conv.LastErrorTs = "429 rate_limit", now.Add(-time.Hour).UTC().Format(time.RFC3339)
	s := m.summariseAway(awaySpell{From: now.Add(-2 * time.Hour), To: now}, awayRaw{})
	if len(s.Stuck) != 1 || s.Stuck[0].Why != "hit the usage limit" || !slices.Equal(s.Stuck[0].Names, []string{"Busy one"}) {
		t.Errorf("%+v", s.Stuck)
	}
	if s = m.summariseAway(awaySpell{From: now.Add(-time.Minute), To: now}, awayRaw{}); len(s.Stuck) != 0 {
		t.Errorf("from before you left: %+v", s.Stuck)
	}
}

func TestAwayUses(t *testing.T) {
	for _, msg := range []tea.Msg{tea.KeyMsg{}, tea.MouseMsg{}, tea.FocusMsg{}, webSelectMsg{}, webSendMsg{}} {
		if !awayUse(msg) {
			t.Errorf("%T is a use", msg)
		}
	}
	for _, msg := range []tea.Msg{tea.BlurMsg{}, liveTickMsg{}, webSnapReq{}, tea.WindowSizeMsg{}} {
		if awayUse(msg) {
			t.Errorf("%T isn't", msg)
		}
	}
	if m := chatModel(t); m.noteAwayUse(tea.KeyMsg{}) != nil {
		t.Error("only a ccs Main started keeps the file")
	}
}

func TestAwayFitsEveryWidth(t *testing.T) {
	m := awayWorld(t)
	long := strings.Repeat("a long sentence about what it did ", 8)
	s := awaySummary{AwaySpell: awaySpell{From: time.Now().Add(-50 * time.Hour), To: time.Now(), Version: "0.0.1"}, Unwatched: time.Hour, Stopped: true, Cut: true}
	for i := range 12 {
		s.Merged = append(s.Merged, awayRow{Name: fmt.Sprintf("a-rather-long-repo-name#%d", i), Text: long})
		s.Finished = append(s.Finished, awayRow{Name: fmt.Sprintf("session-with-a-long-name-%d", i), Text: long})
		s.Stuck = append(s.Stuck, mcp.AwayStuck{Why: "stopped by an error nobody has seen", Names: []string{"one", "two", "three", "four"}})
	}
	for _, w := range []int{50, 80, 120, 200} {
		for _, h := range []int{16, 30, 60} {
			for _, all := range []bool{false, true} {
				m.width, m.height = w, h
				m.showAway(&s)
				m.away.all = all
				box := strings.Split(m.awayPopup(), "\n")
				if len(box) > h-1 {
					t.Errorf("%dx%d all %v: %d rows", w, h, all, len(box))
				}
				for _, l := range box {
					if ansi.StringWidth(l) != ansi.StringWidth(box[0]) || ansi.StringWidth(l) > w {
						t.Errorf("%dx%d all %v: a row %d wide: %q", w, h, all, ansi.StringWidth(l), strip2(l))
						break
					}
				}
				m.scrollAway(1000)
				if !strings.Contains(strip2(m.awayPopup()), "left out") {
					t.Errorf("%dx%d all %v: the last line can't be reached", w, h, all)
				}
			}
		}
	}
}

// a is offered only while it would show something more: a hidden row, a name
// left out or a text cut short.
func TestAwayOffersAllOnlyWhenThereIsMore(t *testing.T) {
	m := awayWorld(t)
	m.width, m.height = 170, 45
	var many []awayRow
	for i := range 20 {
		many = append(many, awayRow{Name: fmt.Sprintf("app#%d", i), Text: "text"})
	}
	for name, tc := range map[string]struct {
		s    awaySummary
		more bool
	}{
		"all shown":   {awaySummary{Merged: []awayRow{{Name: "app#1", Text: "Tidy the menu"}}}, false},
		"hidden rows": {awaySummary{Merged: many}, true},
		"a cut text":  {awaySummary{Finished: []awayRow{{Name: "worker", Text: strings.Repeat("a long sentence ", 30)}}}, true},
		"more names":  {awaySummary{Stuck: []mcp.AwayStuck{{Why: "hit the usage limit", Names: []string{"one", "two", "three", "four"}}}}, true},
	} {
		m.showAway(&tc.s)
		m.away.shownAt = time.Time{}
		if got := strings.Contains(strip2(m.awayPopup()), "a show all"); got != tc.more {
			t.Errorf("%s: offered %v:\n%s", name, got, strip2(m.awayPopup()))
		}
		m2, _ := key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
		if got := strings.Contains(strip2(m2.awayPopup()), "a show less"); got != tc.more {
			t.Errorf("%s: after a, show less offered %v", name, got)
		}
	}
}

// awayBusy is 12 pieces of work, nine of them one project's.
func awayBusy() awaySummary {
	s := awaySummary{AwaySpell: awaySpell{From: time.Now().Add(-3 * time.Hour), To: time.Now(), Version: state.Version}}
	for i := range 9 {
		s.Work = append(s.Work, mcp.AwayWork{Name: fmt.Sprintf("shop-part-%d", i), Project: "shop", Done: true, Text: "The basket keeps its items after a reload, and is released.",
			PRs: []awayRow{{Name: fmt.Sprintf("shop#%d", i), Text: "Keep the basket"}, {Name: fmt.Sprintf("shop#%d", 20+i), Text: "Empty basket"}}})
	}
	return awaySummary{AwaySpell: s.AwaySpell, Work: append(s.Work,
		mcp.AwayWork{Name: "Busy one", ID: "live", Project: "bank", Text: "Statements now load in a second instead of ten."},
		mcp.AwayWork{Name: "gone", ID: "gone", Project: "api", Text: "A slow query", PRs: []awayRow{{Name: "api#4", Text: "A slow query", URL: "https://github.com/acme/api/pull/4"}}},
		mcp.AwayWork{Project: "site, docs", Text: "One; Two", PRs: []awayRow{{Name: "site#1", Text: "One"}, {Name: "docs#2", Text: "Two"}}})}
}

func TestAwayFitsOneScreen(t *testing.T) {
	m := awayWorld(t)
	m.width, m.height = 120, 40
	s := awayBusy()
	m.showAway(&s)
	got := strip2(m.awayPopup())
	if n := len(m.awayLines(m.awayWidth())); n > m.awayRoom() {
		t.Errorf("%d lines in room for %d", n, m.awayRoom())
	}
	for _, want := range []string{"Busy one  bank", "gone  api#4", "Merged in site, docs  2 PRs", "shop-part-0  shop · 2 PRs", "more: shop-part-", "a show all"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	if m.away.all = true; !strings.Contains(strip2(strings.Join(m.awayLines(m.awayWidth()), "\n")), "· shop#28  Empty basket") {
		t.Error("a lists every entry with its PRs")
	}
}

// Enter goes to the row under the cursor.
func TestAwayGoes(t *testing.T) {
	var opened []string
	old := openURL
	openURL = func(u string) error { opened = append(opened, u); return nil }
	t.Cleanup(func() { openURL = old })
	on := func(m model, name string) model {
		t.Helper()
		m.width, m.height = 120, 60
		s := awayBusy()
		m.showAway(&s)
		m.away.shownAt = time.Time{}
		for range 30 {
			if at, ok := m.awayAt(); ok && (at.work.Name == name || at.need != "" && strings.Contains(at.need, name)) {
				return m
			}
			m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
		}
		t.Fatalf("↓ never got to %q", name)
		return m
	}
	m, _ := key(on(awayWorld(t), "Busy one"), tea.KeyMsg{Type: tea.KeyEnter})
	if m.away.open || m.selectedSession() != "live" {
		t.Errorf("a session: open %v, on %q", m.away.open, m.selectedSession())
	}
	m, cmd := key(on(awayWorld(t), "gone"), tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil || m.away.open {
		t.Fatal("one PR and no session: its page")
	}
	cmd()
	if !slices.Equal(opened, []string{"https://github.com/acme/api/pull/4"}) {
		t.Errorf("opened %q", opened)
	}
	m = on(awayWorld(t), "Busy one")
	m.away.sel = awayTarget{work: mcp.AwayWork{Project: "site, docs"}}.key()
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if at, _ := m.awayAt(); !m.away.open || !m.away.all || at.work.Project != "site, docs" {
		t.Errorf("several PRs and no session: shown in place, the cursor staying: %+v", at)
	}

	n := stuckModel(t)
	n.lastKeyAt = time.Time{}
	need := n.needsRows()[1].Key()
	n = on(n, need)
	if n, _ = key(n, tea.KeyMsg{Type: tea.KeyEnter}); n.away.open || n.needs == nil || n.needs.sel != need {
		t.Error("what needs you: its row on the ^T Y screen")
	}
}

// A click puts the cursor on the row under the pointer, as it is drawn, and
// one outside the rows leaves it.
func TestAwayClick(t *testing.T) {
	m := awayWorld(t)
	for _, size := range [][2]int{{120, 60}, {120, 24}, {80, 24}} {
		m.width, m.height = size[0], size[1]
		s := awayBusy()
		m.showAway(&s)
		m.scrollAway(4)
		screen := strings.Split(strip2(m.View()), "\n")
		clicked := 0
		for _, w := range s.Work {
			y := slices.IndexFunc(screen, func(l string) bool { return strings.Contains(l, " "+w.Subject()+"  "+w.Facts()) })
			if y < 0 {
				continue // scrolled out, or left for a
			}
			clicked++
			for _, at := range []int{y, y + 1} { // the subject, and the outcome under it
				m.away.sel = "nothing"
				if at == y+1 && !strings.Contains(screen[at], "→") {
					continue // the outcome is below the edge
				}
				res, _ := m.Update(tea.MouseMsg{X: 30, Y: at, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
				n := res.(model)
				if got, _ := n.awayAt(); !n.away.open || got.work.Subject() != w.Subject() || n.away.sel == "nothing" {
					t.Errorf("%v: clicked %q, the cursor is on %q", size, w.Subject(), got.work.Subject())
				}
				m.away.sel = ""
			}
		}
		if clicked == 0 {
			t.Errorf("%v: no row on screen", size)
		}
		m.away.sel = "kept"
		for _, p := range [][2]int{{0, size[1] / 2}, {30, 0}, {30, size[1] - 1}} {
			res, _ := m.Update(tea.MouseMsg{X: p[0], Y: p[1], Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
			if n := res.(model); n.away.sel != "kept" {
				t.Errorf("%v: a click at %v moved the cursor", size, p)
			}
		}
	}
}
