package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

const needsGH = "https://github.com/example/shop/pull/"

// needsModel is a list with one of everything, its clock at *at: a question
// ccs holds (held, 40m), one only in its tab (tab, 20m), two sessions that
// asked something (asked1 30m, asked2 10m), one busy and one finished, and a
// board of PRs.
func needsModel(t *testing.T, at *time.Time) (model, *[]heldCall) {
	t.Helper()
	oldFrame, oldHeld := frameNow, heldNow
	frameNow = func() time.Time { return *at }
	heldNow = frameNow
	t.Cleanup(func() { frameNow, heldNow = oldFrame, oldHeld })
	q := mcp.HeldPrompt{ID: "p1", Session: "held", Tool: "AskUserQuestion", At: at.Add(-40 * time.Minute),
		Questions: []mcp.HeldQuestion{{Question: "Which region?", Options: []string{"North", "South"}}}}
	calls := stubHeld(t, q)
	conv := func(id, last string) transcript.Conversation {
		return transcript.Conversation{SessionID: id, Title: id, IsCustomTitle: true, LastTimestamp: at.Add(-time.Hour).UTC().Format(time.RFC3339),
			Messages: []transcript.Message{{Role: "user", Text: "go"}, {Role: "assistant", Text: last}}}
	}
	m := initialModel(buildItems([]transcript.Conversation{
		conv("done", "All finished."), conv("busy", "Working on it."), conv("asked2", "Built it. Ship the parser now?"),
		conv("asked1", "Shall I open the PR?"), conv("tab", "Checking."), conv("held", "One thing first."),
	}), "", nil)
	m.width, m.height = 120, 40
	m.lastKeyAt, m.usedAt = *at, *at
	m.live, m.livePIDs = map[string]bool{}, map[string]int{}
	stats := map[string]sessions.SessionStat{}
	for id, st := range map[string]struct {
		status string
		ago    time.Duration
	}{"done": {"idle", 50}, "busy": {"busy", 5}, "asked2": {"idle", 10}, "asked1": {"idle", 30}, "tab": {"waiting", 20}, "held": {"waiting", 40}} {
		m.live[id], m.livePIDs[id] = true, 1
		stats[id] = sessions.SessionStat{Status: st.status, Since: at.Add(-st.ago * time.Minute)}
	}
	stats["tab"] = sessions.SessionStat{Status: "waiting", WaitingFor: "permission prompt", Since: stats["tab"].Since}
	m.applyStats(stats)
	m.heldPrompt = map[string]mcp.HeldPrompt{"held": q}

	open := github.PRInfo{State: "OPEN", Head: "abc123", MergeState: "CLEAN", Checks: "SUCCESS", UpdatedAt: at.Add(-time.Hour).UTC().Format(time.RFC3339)}
	m.prs = map[string]github.PRInfo{}
	add := func(n, title string, owners []string, change func(*github.PRInfo)) {
		p := open
		p.Title = title
		change(&p)
		m.prs[needsGH+n] = p
		m.board = append(m.board, github.PRRow{PR: needsGH + n, Owners: owners})
	}
	add("1", "feat: retry failed deliveries", nil, func(*github.PRInfo) {})
	add("2", "merges by itself", nil, func(p *github.PRInfo) { p.AutoMerge = true })
	add("3", "a draft", nil, func(p *github.PRInfo) { p.Draft = true })
	add("4", "chore: drop the old exporter", nil, func(p *github.PRInfo) { p.MergeState = "DIRTY" })
	add("5", "someone is on it", []string{"busy"}, func(p *github.PRInfo) { p.MergeState = "DIRTY" })
	m.boardWatching = true
	return m, calls
}

func openedNeeds(t *testing.T, at *time.Time) (model, *[]heldCall) {
	t.Helper()
	m, calls := needsModel(t, at)
	m, _ = chordT(m, "y")
	if m.needs == nil {
		t.Fatal("^T Y didn't open the needs-you screen")
	}
	*at = at.Add(2 * time.Second) // past menuFresh
	return m, calls
}

func needsKeys(m model) []string {
	var out []string
	for _, r := range m.needs.rows {
		out = append(out, strings.TrimPrefix(r.Key(), needsGH))
	}
	return out
}

func TestNeedsOrder(t *testing.T) {
	at := time.Now()
	m, _ := openedNeeds(t, &at)
	if got, want := needsKeys(m), []string{"held", "tab", "asked1", "asked2", "1", "4"}; !slices.Equal(got, want) {
		t.Fatalf("rows %v, want %v", got, want)
	}
	if m.needs.sel != "held" || m.selectedSession() != "held" {
		t.Errorf("opened on %q, session %q", m.needs.sel, m.selectedSession())
	}
	v := strip2(m.View())
	for _, want := range []string{"2 waiting", "2 asked", "1 PR to merge", "1 PR with no session",
		"Which region?", "Ship the parser now?", "✓ Retry failed deliveries", "✗ Drop the old exporter", "─ waiting ─", "─ PRs with no session ─", "waiting 40m", "1. North"} {
		if !strings.Contains(v, want) {
			t.Errorf("no %q in\n%s", want, v)
		}
	}
	if strings.Contains(v, "Built it. Ship") {
		t.Error("an asked row shows the sentence that asks, not its whole line")
	}
}

// Every row but the PRs' is one of Tab's stops, by Tab's own rule.
func TestNeedsAgreesWithTab(t *testing.T) {
	at := time.Now()
	m, _ := openedNeeds(t, &at)
	for _, it := range m.items {
		id := it.conv.SessionID
		a := m.liveAttention(it.conv)
		if want := a >= attentionWaits && a <= attentionStuck; slices.Contains(needsKeys(m), id) != want {
			t.Errorf("%s: tier %d, on the screen %v", id, a, !want)
		}
	}
}

// A PR GitHub will merge by itself is no more a stop for Tab than it is a row
// on the needs-you screen, and can still be merged by hand.
func TestTabSkipsPRsMergingThemselves(t *testing.T) {
	m := hubModel(t)
	const u = "https://github.com/o/r/pull/7"
	i := slices.IndexFunc(m.items, func(it listItem) bool { return it.conv.SessionID == "o" })
	if a := m.prAttention(m.items[i].conv); a != attentionReady {
		t.Fatalf("a ready PR: tier %d", a)
	}
	p := m.prs[u]
	p.AutoMerge = true
	m.prs[u] = p
	if a := m.prAttention(m.items[i].conv); a != attentionOpenPR {
		t.Errorf("one set to auto-merge: tier %d", a)
	}
	if kind, _ := mergeKind(p); kind != "merge" {
		t.Errorf("^X M on it: %q", kind)
	}
}

func TestNeedsAnswerMovesOn(t *testing.T) {
	at := time.Now()
	m, calls := openedNeeds(t, &at)
	m = goIn(t, m, &at)
	res, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = res.(model)
	if cmd == nil {
		t.Fatal("Enter on the held menu did nothing")
	}
	// Run the answer Enter already dispatched. A second answer to the
	// same prompt must be ignored while the first is on its way.
	m = run(m, cmd)
	if len(*calls) != 1 || (*calls)[0].id != "p1" || !slices.Equal((*calls)[0].labels[0], []string{"North"}) {
		t.Fatalf("answers %v", *calls)
	}
	if m.needs.sel != "tab" || m.selectedSession() != "tab" || slices.Contains(needsKeys(m), "held") {
		t.Fatalf("after the answer: on %q (session %q), rows %v", m.needs.sel, m.selectedSession(), needsKeys(m))
	}
	if m.prScr.pane || m.heldKeysActive() || m.chatFocus {
		t.Error("the next one has the keys, not the list")
	}
	if !strings.Contains(m.needs.note, "✓") {
		t.Errorf("the outcome isn't said: %q", m.needs.note)
	}
	// A second Enter, already on its way, was meant for the question before.
	res, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m = res.(model); m.resuming || !strings.Contains(m.needs.note, "paused") {
		t.Errorf("a key straight after the move wasn't dropped: note %q", m.needs.note)
	}
	_ = cmd
}

// The outcome is said once, also when the next row is a PR's, whose pane
// isn't the answered session's.
func TestNeedsSaysTheOutcomeOnce(t *testing.T) {
	at := time.Now()
	m, _ := needsModel(t, &at)
	busy := sessions.SessionStat{Status: "busy", Since: at}
	m.applyStats(map[string]sessions.SessionStat{"tab": busy, "asked1": busy, "asked2": busy})
	m, _ = chordT(m, "y")
	at = at.Add(2 * time.Second)
	m = run(m, m.answerHeldCmd(m.heldPrompt["held"], "held", "answer", map[int][]string{0: {"North"}}, nil, nil))
	if m.needs.sel != needsGH+"1" {
		t.Fatalf("on %q, want the PR", m.needs.sel)
	}
	const receipt = "✓ 1 answer sent · held"
	if v := strip2(m.View()); strings.Count(v, receipt) != 1 {
		t.Errorf("the outcome is said %d times:\n%s", strings.Count(v, receipt), v)
	}
}

// A question arriving while a message is being written moves neither the
// row, its line on screen, nor the keys.
func TestNeedsArrivalWhileTyping(t *testing.T) {
	at := time.Now()
	m, _ := openedNeeds(t, &at)
	m = goIn(t, keyType(keyType(m, tea.KeyCtrlN), tea.KeyCtrlN), &at)
	if m.needs.sel != "asked1" || !m.chatFocus {
		t.Fatalf("on %q, box focused %v", m.needs.sel, m.chatFocus)
	}
	for _, r := range "wai" {
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	line := needsLineOf(m)
	m.applyStats(map[string]sessions.SessionStat{"busy": {Status: "waiting", Since: at}})
	prompts := []mcp.HeldPrompt{m.heldPrompt["held"], {ID: "p2", Session: "busy", Tool: "Bash", Summary: strings.Repeat("make deploy ", 20), At: at}}
	res, _ := m.Update(heldMsg{prompts: prompts})
	m = res.(model)
	if got, want := needsKeys(m)[:4], []string{"held", "tab", "busy", "asked1"}; !slices.Equal(got, want) {
		t.Fatalf("rows %v, want %v first", got, want)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("t")})
	if m.needs.sel != "asked1" || m.selectedSession() != "asked1" || !m.chatFocus || m.chatInput.Value() != "wait" {
		t.Errorf("on %q (session %q), box %v %q", m.needs.sel, m.selectedSession(), m.chatFocus, m.chatInput.Value())
	}
	items := m.prList().layout(m.prListWidth()).items
	if first := sideRowOf(items, 2); first < 0 || items[first+2] != 2 {
		t.Fatal("expected a wrapped session above the selection", items)
	}
	if got := needsLineOf(m); got != line {
		t.Errorf("the row moved from line %d to %d", line, got)
	}
}

// With a question's menu half chosen, an arrival leaves the menu alone.
func TestNeedsArrivalWhileChoosing(t *testing.T) {
	at := time.Now()
	m, calls := openedNeeds(t, &at)
	m, _ = key(goIn(t, m, &at), tea.KeyMsg{Type: tea.KeyDown})
	m.applyStats(map[string]sessions.SessionStat{"busy": {Status: "waiting", Since: at}})
	older := mcp.HeldPrompt{ID: "p0", Session: "busy", Tool: "Bash", Summary: "make deploy", At: at.Add(-2 * time.Hour)}
	res, _ := m.Update(heldMsg{prompts: []mcp.HeldPrompt{older, m.heldPrompt["held"]}})
	m = res.(model)
	if h, ok := m.heldShown(); !ok || h.ID != "p1" || m.menus["p1"].cursor != 1 || m.needs.sel != "held" || len(*calls) != 0 {
		t.Errorf("shown %v %v, on %q, answers %v", h.ID, ok, m.needs.sel, *calls)
	}
	if needsKeys(m)[0] != "busy" {
		t.Errorf("rows %v: the longest waiting is first", needsKeys(m))
	}
}

// A row that is dealt with elsewhere stays while its message is unsent,
// then goes when you move.
func TestNeedsKeepsRowWithUnsentText(t *testing.T) {
	at := time.Now()
	m, _ := openedNeeds(t, &at)
	m = goIn(t, keyType(keyType(m, tea.KeyCtrlN), tea.KeyCtrlN), &at)
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	stats := map[string]string{}
	for id := range m.live {
		stats[id] = "idle"
	}
	msg := m.liveFor(stats, nil)
	for id := range stats { // as they were, but one: answered in its tab
		msg.stats[id] = m.chatStatus[id]
	}
	msg.stats["asked1"] = sessions.SessionStat{Status: "busy", Since: at}
	for id, st := range msg.stats {
		msg.scan[id] = sessions.LiveSession{PID: msg.pids[id], Stat: st}
	}
	res, _ := m.Update(msg)
	m = res.(model)
	if r, ok := m.needsSel(); !ok || r.ID != "asked1" || !r.done || m.chatInput.Value() != "x" {
		t.Fatalf("row %+v %v, box %q", r, ok, m.chatInput.Value())
	}
	m = keyType(m, tea.KeyCtrlN)
	if m.needs.sel != "asked2" || slices.Contains(needsKeys(m), "asked1") {
		t.Errorf("after moving: on %q, rows %v", m.needs.sel, needsKeys(m))
	}
}

// On a PR's row the PR keys act on that PR, and no key reaches the session
// selected underneath.
func TestNeedsPRRow(t *testing.T) {
	at := time.Now()
	m, _ := openedNeeds(t, &at)
	var acted []string
	old := prActRun
	prActRun = func(a github.PRAction, u string, _ github.MergeMethod, _ string) github.PRActResult {
		acted = append(acted, string(a)+" "+strings.TrimPrefix(u, needsGH))
		return github.PRActResult{Info: github.PRInfo{State: "MERGED"}, InfoOK: true}
	}
	t.Cleanup(func() { prActRun = old })
	for range 4 {
		m = keyType(m, tea.KeyCtrlN)
	}
	if m.prRow() != needsGH+"1" || !m.needsNoSession() || m.selectedLive() || m.chatRows() != 0 {
		t.Fatalf("on %q, live %v, pane rows %d", m.needs.sel, m.selectedLive(), m.chatRows())
	}
	for _, letter := range []string{"k", "r", "p", "x"} {
		if m, _ = chord(m, letter); m.confirmStop != "" || len(m.shrinking) != 0 || m.needs == nil {
			t.Errorf("^X %s acted on the session underneath", letter)
		}
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("q")})
	if m.textInput.Value() != "" || m.chatInput.Value() != "" {
		t.Error("typing on a PR's row went to a box")
	}
	m, cmd := chord(m, "m")
	if cmd == nil || len(m.prActing) != 1 {
		t.Fatalf("^X M started nothing: note %q", m.prActNote)
	}
	res, _ := m.Update(prActDoneMsg{url: needsGH + "1", act: github.ActMerge, res: prActRun(github.ActMerge, needsGH+"1", "", "abc123")})
	m = res.(model)
	if len(acted) == 0 || m.needs.sel != needsGH+"4" || !strings.Contains(m.needs.note, "shop#1") {
		t.Errorf("after the merge: acted %v, on %q, note %q", acted, m.needs.sel, m.needs.note)
	}
}

func TestNeedsLeaving(t *testing.T) {
	at := time.Now()
	m, _ := needsModel(t, &at)
	m.selectSession("busy")
	m.textInput.SetValue("busy")
	m.updateFilter()
	m, _ = chordT(m, "y")
	if m.textInput.Value() != "" || len(m.needs.rows) != 6 {
		t.Fatalf("search %q, rows %v", m.textInput.Value(), needsKeys(m))
	}
	at = at.Add(2 * time.Second)
	esc, _ := key(goIn(t, m, &at), tea.KeyMsg{Type: tea.KeyEsc}) // leaves the menu
	if esc.needs == nil {
		t.Fatal("the first Esc leaves the menu, not the screen")
	}
	esc, _ = key(esc, tea.KeyMsg{Type: tea.KeyEsc})
	if esc.needs != nil || esc.selectedSession() != "busy" {
		t.Errorf("Esc: open %v, on %q", esc.needs != nil, esc.selectedSession())
	}
	m, _ = needsModel(t, &at)
	m.selectSession("busy")
	m, _ = chordT(m, "y")
	m, _ = chordT(m, "y")
	if m.needs != nil || m.selectedSession() != "held" {
		t.Errorf("^T Y again: open %v, on %q", m.needs != nil, m.selectedSession())
	}
}

func TestNeedsEmpty(t *testing.T) {
	at := time.Now()
	m, calls := needsModel(t, &at)
	m.board, m.heldPrompt = nil, nil
	m.boardStale = true
	m.applyStats(map[string]sessions.SessionStat{"held": {Status: "busy", Since: at}, "tab": {Status: "busy", Since: at},
		"asked1": {Status: "busy", Since: at}, "asked2": {Status: "busy", Since: at}})
	m, _ = chordT(m, "y")
	if v := strip2(m.View()); len(m.needs.rows) != 0 || !strings.Contains(v, "nothing needs you") || strings.Contains(v, "needs you nothing") || strings.Contains(v, "no PR selected") {
		t.Fatalf("rows %v\n%s", needsKeys(m), v)
	}
	for _, k := range []tea.KeyMsg{{Type: tea.KeyEnter}, {Type: tea.KeyCtrlN}, {Type: tea.KeyUp}, {Type: tea.KeyRunes, Runes: []rune("d")}} {
		if m, _ = key(m, k); m.quitting || m.needs == nil || m.textInput.Value() != "" {
			t.Fatalf("%s on an empty screen: quitting %v, search %q", k, m.quitting, m.textInput.Value())
		}
	}
	// Still empty after a change that brings nothing.
	m.applyStats(map[string]sessions.SessionStat{"busy": {Status: "busy", Since: at.Add(time.Second)}})
	res, _ := m.Update(heldMsg{})
	m = res.(model)
	// The first to arrive is selected, behind the guard.
	m.applyStats(map[string]sessions.SessionStat{"busy": {Status: "waiting", Since: at}})
	res, _ = m.Update(heldMsg{prompts: []mcp.HeldPrompt{{ID: "p2", Session: "busy", Tool: "Bash", Summary: "make deploy", At: at}}})
	if m = res.(model); m.needs.sel != "busy" || m.needs.movedAt.IsZero() {
		t.Errorf("on %q, guarded %v", m.needs.sel, !m.needs.movedAt.IsZero())
	}
	at = at.Add(700 * time.Millisecond) // past menuFresh, within heldGuard: the held menu's own guard drops it
	m = press(m, "a")
	if len(*calls) != 0 || !strings.Contains(m.needs.note, "paused") {
		t.Errorf("a key typed as it arrived answered it: %v, note %q", *calls, m.needs.note)
	}
}

// The screen fits every size: no row wider or frame taller than the
// terminal, and the row under the cursor always on it.
func TestNeedsFits(t *testing.T) {
	at := time.Now()
	m, _ := openedNeeds(t, &at)
	for _, w := range []int{50, 80, 120, 200} {
		for _, h := range []int{12, 24, 40, 60} {
			for i := range m.needs.rows {
				c := m
				s, sc := *m.needs, *m.prScr
				c.needs, c.prScr, c.width, c.height = &s, &sc, w, h
				c.selectRow(c.screenRows()[i])
				lines := strings.Split(c.viewScreen(), "\n")
				if len(lines) > h {
					t.Errorf("%dx%d row %d: %d lines", w, h, i, len(lines))
				}
				_, lh, _ := c.listLayout()
				if at := needsLineOf(c); at < 0 || at >= lh {
					t.Errorf("%dx%d row %d: on line %d of %d", w, h, i, at, lh)
				}
				for _, l := range lines {
					if n := ansi.StringWidth(l); n > w {
						t.Errorf("%dx%d row %d: %d wide: %q", w, h, i, n, strip2(l))
					}
				}
			}
		}
	}
}

// The web page says it doesn't have the screen, and its keys act on nothing
// behind it.
func TestNeedsOnTheWebPage(t *testing.T) {
	at := time.Now()
	m, calls := openedNeeds(t, &at)
	snap := m.webSnapshot(webSnapReq{force: true})
	if snap == nil || !strings.Contains(strip2(strings.Join(snap.modal, "\n")), "this page doesn't have it") || len(snap.rows) == 0 {
		t.Fatalf("the page doesn't say so: %+v", snap)
	}
	res, _ := m.Update(webKeyMsg{key: tea.KeyMsg{Type: tea.KeyEnter}})
	if m = res.(model); m.needs == nil || len(*calls) != 0 {
		t.Error("a key from the page reached the screen it can't see")
	}
	res, _ = m.Update(webKeyMsg{key: tea.KeyMsg{Type: tea.KeyEsc}})
	if m = res.(model); m.needs != nil {
		t.Error("Esc on the page didn't close it")
	}
}

// Text typed at a box as ccs moves the cursor off it (its session went back to
// work, nothing unsent yet) goes nowhere: not into the next one's box.
func TestNeedsGuardKeepsTextOut(t *testing.T) {
	at := time.Now()
	m, _ := openedNeeds(t, &at)
	m = goIn(t, keyType(keyType(m, tea.KeyCtrlN), tea.KeyCtrlN), &at) // asked1
	m.applyStats(map[string]sessions.SessionStat{"asked1": {Status: "busy", Since: at}})
	res, _ := m.Update(heldMsg{prompts: []mcp.HeldPrompt{m.heldPrompt["held"], {ID: "p2", Session: "busy", Tool: "Bash", Summary: "make deploy", At: at}}})
	m = res.(model)
	if m.needs.sel != "asked2" || m.needs.movedAt.IsZero() || m.chatFocus || m.prScr.pane {
		t.Fatalf("on %q, guarded %v, box %v", m.needs.sel, !m.needs.movedAt.IsZero(), m.chatFocus)
	}
	m = keyType(press(m, "y"), tea.KeyEnter)
	if m.chatInput.Value() != "" || m.chatFocus || !strings.Contains(m.needs.note, "paused") {
		t.Errorf("box %q focused %v, note %q", m.chatInput.Value(), m.chatFocus, m.needs.note)
	}
}

// At 80x24 a permission prompt shows its command and every answer.
func TestNeedsShortScreenShowsThePrompt(t *testing.T) {
	at := time.Now()
	m, _ := openedNeeds(t, &at)
	m.width, m.height = 80, 24
	h := mcp.HeldPrompt{ID: "p1", Session: "held", Tool: "Bash", Summary: "terraform plan -out plan.bin", At: at.Add(-40 * time.Minute)}
	res, _ := m.Update(heldMsg{prompts: []mcp.HeldPrompt{h}})
	m = res.(model)
	v := strip2(m.View())
	for _, want := range []string{"terraform plan -out plan.bin", "1. Yes", "No"} {
		if !strings.Contains(v, want) {
			t.Errorf("no %q in\n%s", want, v)
		}
	}
	if strings.Contains(v, "↑ more") {
		t.Errorf("part of the prompt is out of view:\n%s", v)
	}
}

// needsLineOf is the row of the list the selected item is drawn on.
func needsLineOf(m model) int {
	rows := m.screenRows()
	return sideRowOf(m.prList().layout(m.prListWidth()).items, m.screenCursor(rows)) - m.prScr.top
}

// goIn gives the selected row's right side the keys, past what guards them.
func goIn(t *testing.T, m model, at *time.Time) model {
	t.Helper()
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if !m.prScr.pane {
		t.Fatalf("Enter on %q didn't give its right side the keys: %q %q", m.needs.sel, m.needs.note, m.errorMsg)
	}
	*at = at.Add(2 * time.Second)
	return m
}

func TestWebNeedsSessionPane(t *testing.T) {
	at := time.Now()
	m, calls := openedNeeds(t, &at)
	req := webSnapReq{force: true, topCols: 165, listCols: 48, paneCols: 115, rows: 40}
	s := m.webSnapshot(req)
	if s.screen == nil || s.conv == nil || s.sel != "held" || len(s.bottom) == 0 || s.box {
		t.Fatalf("missing held pane for %q", s.sel)
	}
	k, _ := parseWebKey("down")
	next, _ := m.Update(webKeyMsg{key: k, size: webSize{165, 48, 115, 40}, focus: s.screen.focus})
	n := next.(model)
	if n.screenSel() == s.sel || len(*calls) != 0 {
		t.Fatal("navigation should move without answering")
	}
}

func TestNeedsNoteHints(t *testing.T) {
	at := time.Now()
	m, _ := openedNeeds(t, &at)
	m = goIn(t, m, &at)
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")})
	s := m.webSnapshot(webSnapReq{force: true, topCols: 165, listCols: 48, paneCols: 115, rows: 40})
	for _, hints := range []string{m.prScreenHints(), strings.Join(s.screen.foot, " ")} {
		line := strings.Join(strings.Fields(strip2(hints)), " ")
		if !strings.Contains(line, "enter save note") || !strings.Contains(line, "esc cancel") {
			t.Errorf("note editor footer: %q", line)
		}
	}
}

func TestNeedsEmptyFilterPane(t *testing.T) {
	at := time.Now()
	m, _ := openedNeeds(t, &at)
	for _, r := range "/zzzz" {
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	if v := strip2(m.View()); !strings.Contains(v, "nothing matches") || strings.Contains(v, "no PR selected") {
		t.Error("an unmatched session filter should only say nothing matches")
	}
	s := m.webSnapshot(webSnapReq{force: true, topCols: 165, listCols: 48, paneCols: 115, rows: 40})
	for _, part := range s.screen.parts {
		if strings.Contains(strings.Join(part.lines, ""), "no PR selected") {
			t.Error("browser asks for a PR on an empty needs-you screen")
		}
	}
	// Leaving filter edit mode with no results must not arm a fresh
	// movement guard on every refresh. Esc clears the filter.
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	for range 3 {
		at = at.Add(3 * time.Second)
		m.syncNeeds()
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.needs == nil || m.prScr.filter.Value() != "" || m.needs.sel == "" {
		t.Fatalf("Esc did not recover the list: %s", strip2(m.View()))
	}
}

func TestWebNeedsCloseFocus(t *testing.T) {
	for _, mode := range []string{"filter", "todo", "stop", "handover", "switch", "switch choice", "switch force"} {
		t.Run(mode, func(t *testing.T) {
			now := time.Now()
			m, _ := openedNeeds(t, &now)
			for _, r := range "/asked1" {
				m, _ = key(m, runes(string(r)))
			}
			if mode != "filter" {
				m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
			}
			if !m.needsSession() || m.screenSel() != "asked1" {
				t.Fatal("expected the asked session")
			}
			sw := &switchPrompt{id: "asked1", name: "asked1", agents: []sessions.Agent{{ID: "codex", Label: "Codex"}, {ID: "agy", Label: "agy"}}}
			if strings.HasPrefix(mode, "switch ") {
				m.confirmSwitch = sw
			}
			req := webSnapReq{force: true, topCols: 165, listCols: 48, paneCols: 115, rows: 40}
			frame := m.webSnapshot(req)
			stale := webKeyMsg{key: runes("l"), size: webSize{165, 48, 115, 40}, focus: frame.screen.focus}
			if !m.webKeyMatches(stale) {
				t.Fatal("fresh frame rejected")
			}
			switch mode {
			case "filter", "todo":
				m.applyClosed(graceDoneMsg{name: "other", err: &sessions.OpenTodosError{Name: "other", Parent: "lead", Items: []sessions.Item{{ID: 1, Text: "docs"}}}})
				if mode == "filter" {
					if m.askTodos != nil {
						t.Fatal("close question interrupted filtering")
					}
					if !strings.Contains(m.prActNote, "keeps running") {
						t.Fatal("missing explanation")
					}
					return
				}
				if m.askTodos == nil {
					t.Fatal("expected visible question")
				}
				m.askTodos.shown = time.Time{}
			case "stop":
				m.confirmStop = "asked1"
			case "handover":
				m.confirmHandover = "asked1"
			case "switch":
				m.confirmSwitch = sw
			case "switch choice":
				m.confirmSwitch.idx++
			case "switch force":
				m.confirmSwitch.force = true
			}
			m.lastKeyAt = time.Time{}
			if m.webKeyMatches(stale) {
				t.Error("a key from before this close prompt still applies")
			}
			if mode == "todo" {
				next, _ := m.Update(stale)
				if next.(model).askTodos == nil {
					t.Error("stale key answered the prompt")
				}
			}
			fresh := m.webSnapshot(req)
			if !m.webKeyMatches(webKeyMsg{key: stale.key, focus: fresh.screen.focus}) {
				t.Fatal("fresh prompt rejected")
			}
		})
	}
}

func TestNeedsCloseHelpMatchesSession(t *testing.T) {
	for _, kind := range []string{"", transcript.KindCodex, transcript.KindAgy} {
		t.Run(kind, func(t *testing.T) {
			at := time.Now()
			m, _ := openedNeeds(t, &at)
			m.selectNeed(screenRow{key: "asked1"})
			if m.selectedSession() != "asked1" {
				t.Fatal("no session selected")
			}
			m.filtered[m.cursor].conv.Kind = kind
			for _, size := range [][2]int{{80, 24}, {190, 54}} {
				m.width, m.height = size[0], size[1]
				for _, pane := range []bool{false, true} {
					m.prScr.pane = pane
					what := ""
					for _, s := range m.shortcuts() {
						if s[0] == "^X K" {
							what = s[1]
						}
					}
					if kind == "" && !strings.Contains(what, "turn to hand over") || kind != "" && (!strings.Contains(what, "no final turn") || strings.Contains(what, "turn to hand over")) {
						t.Errorf("%v pane %v close help %q", size, pane, what)
					}
				}
			}
			delete(m.livePIDs, "asked1")
			for _, s := range m.shortcuts() {
				if s[0] == "^X K" {
					t.Errorf("no live tab: %s", s[1])
				}
			}
		})
	}
}

// A dropped prefix still owns its second key. Ctrl+C on its own
// keeps the normal quit behaviour once the interrupted chord is gone.
func TestInterruptedChordAfterMove(t *testing.T) {
	for _, screen := range []string{"needs", "board"} {
		t.Run(screen, func(t *testing.T) {
			var m model
			if screen == "needs" {
				at := time.Now()
				m, _ = openedNeeds(t, &at)
				m = goIn(t, keyType(keyType(m, tea.KeyCtrlN), tea.KeyCtrlN), &at)
				m.applyStats(map[string]sessions.SessionStat{"asked1": {Status: "busy", Since: at}})
				res, _ := m.Update(heldMsg{prompts: []mcp.HeldPrompt{m.heldPrompt["held"], {ID: "p2", Session: "busy", Tool: "Bash", Summary: "check", At: at}}})
				m = res.(model)
				if m.needs.sel != "asked2" || m.needs.movedAt.IsZero() {
					t.Fatal("expected automatic move")
				}
			} else {
				stubBoard(t, true)
				stubPage(t)
				m = openBoardKey(t, listModel(t))
				m.prScr.filter.SetValue("pull/12")
			}
			m, _ = interruptChord(m)
			if screen == "board" && m.prRow() != boardFix {
				t.Fatalf("moved to %s", m.prRow())
			}
			if m.quitting || m.chordX || m.chordOff {
				t.Errorf("dropped interrupt became quit or remained active: quit %t", m.quitting)
			}
			m = keyType(m, tea.KeyCtrlC)
			if !m.quitting {
				t.Error("bare Ctrl+C stopped working")
			}
		})
	}
}

func TestUsagePauseGrouped(t *testing.T) {
	now := time.Now().Truncate(time.Minute)
	m, _ := needsModel(t, &now)
	for _, id := range []string{"asked1", "asked2"} {
		i, _ := m.itemAt(id)
		c := &m.items[i].conv
		c.UsageReset = now.Add(10 * time.Minute)
		c.LastError, c.LastErrorTs = "429", now.Format(time.RFC3339)
		if m.isStuck(*c) || !strings.Contains(strip2(m.headerSummary(*c, "", "")), "paused by the usage limit") {
			t.Fatal(m.headerSummary(*c, "", ""))
		}
	}
	m, _ = chordT(m, "y")
	if v := strip2(m.View()); strings.Count(v, "paused by the usage limit") != 1 || !strings.Contains(v, "2 sessions paused") {
		t.Fatal(v)
	}
	now = now.Add(15 * time.Minute)
	m.syncNeeds()
	if m.needs.usagePause != "" {
		t.Fatal(m.needs.usagePause)
	}
}

func TestCompactUsagePause(t *testing.T) {
	now := time.Date(2027, 1, 3, 12, 0, 0, 0, time.Local)
	m, _ := needsModel(t, &now)
	i, _ := m.itemAt("done")
	c := &m.items[i].conv
	c.ContextTokens = 43000
	c.UsageReset = now.Add(20 * time.Minute)
	m.paneCols = 190
	if s := strip2(m.headerSummary(*c, "", "")); !strings.Contains(s, "paused by the usage limit") {
		t.Fatal(s)
	}
	for _, want := range []string{"paused · 12:20", "paused · Mon 14:00"} {
		if row := strip2(m.sidebarRow(m.items[i], false, 120)[1]); !strings.Contains(row, want) || strings.Contains(row, "usage limit") {
			t.Fatal(row)
		}
		m.paneCols = 60
		s := strip2(m.headerSummary(*c, "", ""))
		if !strings.Contains(s, want) || !strings.Contains(s, "done") || !strings.Contains(s, "ctx") {
			t.Fatal(s)
		}
		c.UsageReset = now.Add(26 * time.Hour)
	}
}

func TestClosedSessionKeepsUsageError(t *testing.T) {
	now := time.Now()
	m, _ := needsModel(t, &now)
	i, _ := m.itemAt("done")
	c := &m.items[i].conv
	c.UsageReset = now.Add(time.Hour)
	c.LastError, c.LastErrorTs = "429", now.Format(time.RFC3339)
	delete(m.live, c.SessionID)
	row := m.sidebarRow(m.items[i], false, 120)
	if !strings.Contains(strip2(row[0]), "!") || strings.Contains(strip2(row[1]), "paused") {
		t.Fatal(row)
	}
	m.paneCols = 120
	for _, s := range []string{m.headerSummary(*c, "", ""), strings.Join(m.sessionStats(*c), "\n")} {
		if !strings.Contains(s, "429") || strings.Contains(s, "paused") {
			t.Fatal(s)
		}
	}
}
