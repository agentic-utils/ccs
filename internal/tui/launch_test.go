package tui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// sessionsFixture points ccs at a temporary sessions folder; write adds a
// live session file for pid called name.
func sessionsFixture(t *testing.T) (write func(file string, pid int, name string)) {
	t.Helper()
	dir := t.TempDir()
	old, oldStarts := sessions.GetSessionsDir, proc.ProcessStartTimes
	sessions.GetSessionsDir = func() string { return dir }
	proc.ProcessStartTimes = func(map[string]int) map[int]time.Time { return nil } // unknown: not checked
	t.Cleanup(func() { sessions.GetSessionsDir, proc.ProcessStartTimes = old, oldStarts })
	return func(file string, pid int, name string) {
		os.WriteFile(filepath.Join(dir, file), []byte(fmt.Sprintf(`{"pid":%d,"sessionId":"id-%s-%d","name":%q}`, pid, name, pid, name)), 0o600)
	}
}

func stubLaunch(t *testing.T) {
	t.Helper()
	t.Setenv("ITERM_SESSION_ID", "w0t0p0")
	oldBin, oldWait := sessions.LookBin, sessions.LaunchWait
	sessions.LookBin = func(name string) (string, error) { return "/bin/" + name, nil }
	sessions.LaunchWait = 300 * time.Millisecond
	oldTab, oldRetype, oldRetypeAt, oldRunning := sessions.OpenLaunchTab, sessions.RetypeLauncher, sessions.LaunchRetype, sessions.LauncherRunning
	t.Cleanup(func() {
		sessions.LookBin, sessions.LaunchWait, sessions.OpenLaunchTab, sessions.RetypeLauncher, sessions.LaunchRetype, sessions.LauncherRunning = oldBin, oldWait, oldTab, oldRetype, oldRetypeAt, oldRunning
	})
}

func TestLaunchAndCloseFromTheList(t *testing.T) {
	stubLaunch(t)
	sessionsFixture(t)
	var script string
	sessions.OpenLaunchTab = func(s string) (string, error) { script = s; return "", errors.New("no tab in tests") }
	cwd := t.TempDir()
	m := initialModel(buildItems([]transcript.Conversation{{SessionID: "s1", Cwd: cwd, Title: "one", LastTimestamp: "2026-11-03T10:00:00Z"}}), "", nil)
	m.width, m.height = 120, 30
	m, _ = chord(m, "n")
	if m.launchStep != 1 || m.launchCwd != cwd || !strings.Contains(strip2(m.View()), "Agent:") {
		t.Fatalf("^X N asks for the agent first, starting in the selected session's folder: step %d, cwd %q", m.launchStep, m.launchCwd)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.launchStep != 2 || !strings.Contains(strip2(m.View()), "New session name:") {
		t.Fatalf("then its name: step %d", m.launchStep)
	}
	for _, r := range "bad name" {
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.launchStep != 2 || m.errorMsg == "" {
		t.Fatalf("a name with a space is refused: %d %q", m.launchStep, m.errorMsg)
	}
	m.launchInput.SetValue("helper")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.launchStep != 3 || !strings.Contains(strip2(m.View()), "Brief:") {
		t.Fatalf("then its brief: %d", m.launchStep)
	}
	m.launchInput.SetValue("look into it")
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil || m.launchStep != 0 {
		t.Fatal("enter starts it")
	}
	res, _ := m.Update(cmd())
	m = res.(model)
	if !strings.Contains(m.errorMsg, "Couldn't start helper") || script != filepath.Join(state.LaunchDir(), "helper", "launch.sh") {
		t.Errorf("the launch ran and its failure shows: %q, %q", m.errorMsg, script)
	}

	// ^X K on a session in the middle of a turn asks, then y closes it after
	// its turn; open todos left after the turn ask again: m, l or esc.
	m.live = map[string]bool{"s1": true}
	m.livePIDs = map[string]int{"s1": 999999}
	m.chatStatus = map[string]sessions.SessionStat{"s1": {Status: "busy"}}
	m, cmd = chord(m, "k")
	if cmd != nil || m.confirmStop != "s1" || !strings.Contains(strip2(m.View()), "one is in the middle of a turn.  y close, after a turn to wrap up  f stop it now") {
		t.Fatalf("^X K asks first: %q", m.confirmStop)
	}
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if cmd != nil || m.confirmStop != "" {
		t.Fatal("esc cancels the stop")
	}
	var calls []sessions.CloseOpts
	oldGrace := closeGrace
	t.Cleanup(func() { closeGrace = oldGrace })
	closeGrace = func(name string, o sessions.CloseOpts) (string, error) {
		calls = append(calls, o)
		if o.Todos == "" {
			return "", &sessions.OpenTodosError{Name: name, Items: []sessions.Item{{ID: 1, Text: "docs"}}, Parent: "lead"}
		}
		return "closed " + name, nil
	}
	m, _ = chord(m, "k")
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
	if cmd == nil || m.confirmStop != "" {
		t.Fatal("y closes it")
	}
	res, _ = m.Update(cmd())
	m = res.(model)
	if len(calls) != 1 || calls[0].Force || calls[0].ID != "s1" || m.askTodos == nil || !strings.Contains(strip2(m.todosQuestion()), "still has an open todo") || !strings.Contains(strip2(m.View()), "m move") {
		t.Fatalf("y gives it a turn; open todos ask: %+v %q", calls, strip2(m.View()))
	}
	for _, k := range []string{"x", "y"} {
		if m, cmd = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}); cmd != nil || m.askTodos == nil {
			t.Errorf("%s neither answers nor cancels", k)
		}
	}
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("m")})
	if cmd == nil || m.askTodos != nil {
		t.Fatal("m answers")
	}
	res, _ = m.Update(cmd())
	m = res.(model)
	if o := calls[1]; o.Todos != sessions.TodosMove || !o.SkipTurn || o.Force {
		t.Errorf("m moves them and closes without a second turn: %+v", o)
	}
	// f forces; held by open todos it asks too, and esc keeps it running.
	m, _ = chord(m, "k")
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("f")})
	res, _ = m.Update(cmd())
	m = res.(model)
	if o := calls[2]; !o.Force || m.askTodos == nil || !m.askTodos.opts.Force {
		t.Fatalf("f forces, still asking about open todos: %+v %+v", o, m.askTodos)
	}
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("l")})
	cmd()
	if o := calls[3]; o.Todos != sessions.TodosLeave || !o.Force {
		t.Errorf("l after f: forced, leaving them: %+v", o)
	}
	m, _ = chord(m, "k")
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
	res, _ = m.Update(cmd())
	m = res.(model)
	if m, cmd = key(m, tea.KeyMsg{Type: tea.KeyEsc}); cmd != nil || m.askTodos != nil || len(calls) != 5 {
		t.Errorf("esc keeps it running: %d calls", len(calls))
	}
}

func TestLaunchResumeNeedsATranscript(t *testing.T) {
	sessionsFixture(t)
	stubLaunch(t)
	opened := false
	sessions.OpenLaunchTab = func(string) (string, error) { opened = true; return "", errors.New("stop here") }
	projects := t.TempDir()
	old := transcript.GetProjectsDir
	transcript.GetProjectsDir = func() string { return projects }
	t.Cleanup(func() { transcript.GetProjectsDir = old })
	os.MkdirAll(filepath.Join(projects, "-w"), 0o755)
	os.WriteFile(filepath.Join(projects, "-w", "known-id.jsonl"), []byte("{}\n"), 0o644)
	day := filepath.Join(transcript.CodexHome(), "sessions", "2026", "11", "03")
	os.MkdirAll(day, 0o755)
	thread := "01a1a197-6287-7f32-8eb6-6cea70678f3f"
	os.WriteFile(filepath.Join(day, "rollout-2026-11-03T10-00-00-"+thread+".jsonl"), []byte("{}\n"), 0o644)

	for _, c := range []struct {
		id    string
		codex bool
	}{{"missing-id", false}, {"01a1a197-0000-0000-0000-000000000000", true}, {thread, false}, {"known-id", true}} {
		opened = false
		_, err := sessions.LaunchSession(sessions.LaunchOpts{Name: "r", Resume: c.id, Codex: c.codex, Cwd: t.TempDir()})
		if err == nil || !strings.Contains(err.Error(), "to resume") || opened {
			t.Errorf("%+v: refused before any tab opens: %v (opened %v)", c, err, opened)
		}
	}
	for _, c := range []struct {
		id    string
		codex bool
	}{{"known-id", false}, {thread, true}} {
		opened = false
		sessions.LaunchSession(sessions.LaunchOpts{Name: "r", Resume: c.id, Codex: c.codex, Cwd: t.TempDir()})
		if !opened {
			t.Errorf("%+v: a session that exists gets its tab", c)
		}
	}
}

// ^X R restarts the session by its name at once, with no y/n; one
// mid-turn is forced, stopping its turn where it is.
func TestRestartFromTheList(t *testing.T) {
	old := restartSession
	t.Cleanup(func() { restartSession = old })
	var got []sessions.RestartOpts
	restartSession = func(o sessions.RestartOpts) (string, error) {
		got = append(got, o)
		return "restarted " + o.Name + "; 1 background task stopped", nil
	}
	m := initialModel(buildItems([]transcript.Conversation{{SessionID: "s1", Title: "one", LastTimestamp: "2026-11-03T10:00:00Z"}}), "", nil)
	m.width, m.height = 120, 30
	m, cmd := chord(m, "r")
	if cmd != nil || !strings.Contains(m.errorMsg, "^X R restarts") {
		t.Fatalf("a session that isn't running can't be restarted: %q", m.errorMsg)
	}
	m.errorMsg = ""
	m.live = map[string]bool{"s1": true}
	m.livePIDs = map[string]int{"s1": 999999}
	m, cmd = chord(m, "r")
	if cmd == nil || m.prompting() || !strings.Contains(m.errorMsg, "Restarting one") {
		t.Fatalf("^X R restarts at once, asking nothing: %q", m.errorMsg)
	}
	if m.updateBlocker() == "" {
		t.Error("update could interrupt restart")
	}
	res, _ := m.Update(cmd())
	m = res.(model)
	if why := m.updateBlocker(); why != "" {
		t.Errorf("finished restart still blocks update: %s", why)
	}
	if len(got) != 1 || got[0].Name != "one" || got[0].ID != "s1" || got[0].Force || !strings.Contains(m.errorMsg, "restarted one; 1 background task stopped") {
		t.Errorf("restarted by name, not forced: %+v, %q", got, m.errorMsg)
	}

	m.chatStatus = map[string]sessions.SessionStat{"s1": {Status: "busy"}}
	m, cmd = chord(m, "r")
	if cmd == nil || m.prompting() || !strings.Contains(m.errorMsg, "stopping its turn") {
		t.Fatalf("mid-turn: at once, saying it stops the turn: %q", m.errorMsg)
	}
	cmd()
	if len(got) != 2 || got[1].ID != "s1" || !got[1].Force {
		t.Errorf("mid-turn is forced: %+v", got)
	}
}

// ^X N's agent row: only the agents on PATH, ←/→ and Tab move the choice,
// the launch runs the chosen one and the choice is saved for next time.
func TestLaunchAgentChoice(t *testing.T) {
	stubLaunch(t)
	sessionsFixture(t)
	settingsPath := filepath.Join(t.TempDir(), "settings.json")
	oldSettings := state.SettingsPath
	state.SettingsPath = settingsPath
	t.Cleanup(func() { state.SettingsPath = oldSettings })
	var script string
	sessions.OpenLaunchTab = func(s string) (string, error) {
		b, _ := os.ReadFile(s)
		script = string(b)
		return "", errors.New("no tab in tests")
	}
	cwd := t.TempDir()
	m := initialModel(buildItems([]transcript.Conversation{{SessionID: "s1", Cwd: cwd, Title: "one", LastTimestamp: "2026-11-03T10:00:00Z"}}), "", nil)
	m.width, m.height = 160, 30

	m, _ = chord(m, "n")
	view := strip2(m.View())
	if !strings.Contains(view, "Agent: ✻ Claude ?   ⬡ Codex ?   ✦ Gemini ?") || m.launchAgentNow().id != "claude" {
		t.Fatalf("the first default is Claude, all three offered: %q", m.launchAgentNow().id)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRight})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRight})
	if m.launchAgentNow().id != "agy" {
		t.Fatalf("→ twice is Gemini: %q", m.launchAgentNow().id)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyTab})
	if m.launchAgentNow().id != "claude" {
		t.Fatalf("tab wraps round to Claude: %q", m.launchAgentNow().id)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyLeft})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyLeft})
	if m.launchAgentNow().id != "codex" {
		t.Fatalf("← twice from Claude is Codex: %q", m.launchAgentNow().id)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if m.launchInput.Value() != "" {
		t.Fatal("the agent row takes no text")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	for _, r := range "helper" {
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyLeft}) // the name box keeps its arrows
	if m.launchAgentNow().id != "codex" || !strings.Contains(strip2(m.View()), "⬡ Codex") {
		t.Fatalf("← in the name box moves the cursor, not the agent: %q", m.launchAgentNow().id)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m.launchInput.SetValue("look into it")
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("enter starts it")
	}
	cmd()
	if !strings.Contains(script, "/bin/codex") || strings.Contains(script, "/bin/claude") {
		t.Errorf("the launcher runs codex: %q", script)
	}
	if s := loadSettings(); s.LaunchAgent != "codex" {
		t.Errorf("the choice is saved: %q", s.LaunchAgent)
	}

	m2 := initialModel(buildItems([]transcript.Conversation{{SessionID: "s1", Cwd: cwd, Title: "one", LastTimestamp: "2026-11-03T10:00:00Z"}}), "", nil)
	m2.width, m2.height = 160, 30
	m2.launchAgent = loadSettings().LaunchAgent
	m2, _ = chord(m2, "n")
	if m2.launchAgentNow().id != "codex" {
		t.Errorf("the next ^X N starts on the last choice: %q", m2.launchAgentNow().id)
	}

	// Only the agents on PATH; with one, nothing to choose.
	sessions.LookBin = func(name string) (string, error) {
		if name == "agy" || name == "claude" {
			return "/bin/" + name, nil
		}
		return "", errors.New("not found")
	}
	m2, _ = key(m2, tea.KeyMsg{Type: tea.KeyEsc})
	m2, _ = chord(m2, "n")
	if v := strip2(m2.View()); strings.Contains(v, "Codex") || !strings.Contains(v, "✦ Gemini") || m2.launchAgentNow().id != "claude" {
		t.Errorf("codex isn't offered, and a saved codex falls back to the first: %q", m2.launchAgentNow().id)
	}
	sessions.LookBin = func(name string) (string, error) {
		if name == "agy" {
			return "/bin/agy", nil
		}
		return "", errors.New("not found")
	}
	m2, _ = key(m2, tea.KeyMsg{Type: tea.KeyEsc})
	m2, _ = chord(m2, "n")
	if m2.launchStep != 2 || m2.launchAgentNow().id != "agy" {
		t.Errorf("one agent on PATH skips the row: step %d, %q", m2.launchStep, m2.launchAgentNow().id)
	}
	sessions.LookBin = func(string) (string, error) { return "", errors.New("not found") }
	m2, _ = key(m2, tea.KeyMsg{Type: tea.KeyEsc})
	m2, _ = chord(m2, "n")
	if m2.launchStep != 0 || !strings.Contains(m2.errorMsg, "none is on PATH") {
		t.Errorf("none on PATH says so: %d %q", m2.launchStep, m2.errorMsg)
	}
}

// ^X R restarts a running Codex or agy session too, by its whole name, while
// ^X W also accepts a Codex child.
func TestRestartCodexAndAgyFromTheList(t *testing.T) {
	oldParent := handoverParent
	t.Cleanup(func() { handoverParent = oldParent })
	handoverParent = func(name string) (string, error) { return "lead", nil }
	old := restartSession
	t.Cleanup(func() { restartSession = old })
	var got []sessions.RestartOpts
	restartSession = func(o sessions.RestartOpts) (string, error) {
		got = append(got, o)
		return "restarted " + o.Name, nil
	}
	long := "codex-worker-with-a-name-longer-than-thirty-characters"
	m := initialModel(buildItems([]transcript.Conversation{
		{SessionID: "cx", Kind: transcript.KindCodex, Title: long, LastTimestamp: "2026-11-03T10:00:00Z"},
		{SessionID: "ag", Kind: transcript.KindAgy, Title: "gem-worker", LastTimestamp: "2026-11-03T09:00:00Z"},
	}), "", nil)
	m.width, m.height = 160, 30
	m.live = map[string]bool{"cx": true, "ag": true}
	m.livePIDs = map[string]int{"cx": 999998, "ag": 999997}
	for _, id := range []string{"cx", "ag"} {
		m.cursor = slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == id })
		m.errorMsg = ""
		m, _ = chord(m, "w")
		if id == "cx" {
			if !strings.Contains(m.noteMsg, "hand over to lead") {
				t.Fatal(m.errorMsg)
			}
		} else if m.confirmHandover != "" || !strings.Contains(m.errorMsg, "^X W hands a live Claude Code session") {
			t.Fatalf("%s: ^X W refuses: %q", id, m.errorMsg)
		}
		m.errorMsg = ""
		var cmd tea.Cmd
		m, cmd = chord(m, "r")
		if cmd == nil {
			t.Fatalf("%s: ^X R restarts it: %q", id, m.errorMsg)
		}
		cmd()
	}
	if len(got) != 2 || got[0].Name != long || got[0].ID != "cx" || got[1].Name != "gem-worker" || got[1].ID != "ag" {
		t.Errorf("restarted by their whole names: %+v", got)
	}
}

func TestNarrowTodoClose(t *testing.T) {
	for _, parent := range []string{"", "lead"} {
		m := model{width: 80, askTodos: &todosAsk{name: "coordinator", open: 5, parent: parent}}
		line := strip2(m.todosQuestion())
		if !strings.Contains(line, "5 open todos") || !strings.Contains(line, "l close") || !strings.Contains(line, "esc keep") || (parent != "") != strings.Contains(line, "m move and close") {
			t.Errorf("parent %q: %s", parent, line)
		}
	}
}

func TestLaunchKeepsAgentVisible(t *testing.T) {
	m := chatModel(t)
	m.launchAgents = launchAgents
	m.launchAgentIdx = 1
	m.launchCwd = "/work/demo"
	now := time.Now()
	p := 0.0
	m.readings.codex = &transcript.CodexLimits{At: now, Windows: []transcript.CodexWindow{{Used: &p, Minutes: 10080, Reset: now.Unix() + 3600}}}
	for _, w := range []int{80, 60, 40, 32, 112, 190} {
		m.width = w
		m.launchStep = 1
		m.launchAgentIdx = 2
		if line := ansi.Truncate(strip2(m.launchLine()), w, ""); !strings.Contains(line, "Gemini") {
			t.Errorf("hidden agent at %d: %q", w, line)
		}
		m.launchAgentIdx = 1
		for step, prompt := range map[int]string{2: "New session name: ", 3: "Brief: "} {
			m.launchStep = step
			m.launchInput = sessions.LaunchPrompt(prompt, "")
			for _, used := range []float64{0, 100} {
				p = used
				for _, s := range []string{strings.Repeat("n", 33), strings.Repeat("🌱", 128) + "end"} {
					m.launchInput.SetValue(s)
					m.launchInput.CursorEnd()
					line := strip2(m.launchLine())
					if w >= 60 && !strings.Contains(line, "esc cancel") {
						t.Errorf("missing cancel at %d: %q", w, line)
					}
					if ansi.StringWidth(line) > w || !strings.Contains(line, "Codex") || used == 100 && !strings.Contains(line, "used up") && !strings.Contains(line, "100%") || strings.HasSuffix(s, "end") && !strings.Contains(line, "end") {
						t.Errorf("width %d step %d, %v%%: %q", w, step, used, line)
					}
				}
			}
		}
	}
}

func TestWebLaunchEnterKeepsAgent(t *testing.T) {
	m := chatModel(t)
	m.launchAgents = launchAgents
	m.launchStep = 3
	m.launchName = "demo"
	m.launchInput = sessions.LaunchPrompt("Brief: ", "read this")
	seen := m.webListFocus()
	m = keyType(m, tea.KeyTab)
	if m.launchAgentNow().id != transcript.KindCodex {
		t.Fatal("Tab did not select Codex")
	}
	m.launchAgent = transcript.KindCodex // no settings write
	enter := func(focus string) int {
		n, _ := m.Update(webKeyMsg{reader: "page", key: tea.KeyMsg{Type: tea.KeyEnter}, focus: focus})
		return n.(model).launchStep // never run the launch command
	}
	if enter(seen) != 3 {
		t.Error("started the unseen agent")
	}
	if enter(m.webListFocus()) != 0 {
		t.Error("current choice was blocked")
	}
}

func TestRestartKeepsChatAcrossRegistrationGap(t *testing.T) {
	m := boxModel(t, "idle", t.TempDir())
	m.filtered[m.cursor].conv.Title = "worker"
	m.syncChatDraft()
	m.livePIDs = map[string]int{"live": 999999}
	m.chatInput.SetValue("unfinished")
	m, cmd := chord(m, "r")
	if cmd == nil {
		t.Fatal(m.errorMsg)
	}
	m = moveTo(t, m, "idle")
	delete(m.live, "live")
	m.applyStats(map[string]sessions.SessionStat{})
	m.live["live"] = true
	m.livePIDs["live"] = 999998
	m.applyStats(map[string]sessions.SessionStat{"live": {Status: "idle"}})
	m = moveTo(t, m, "live")
	if m.chatInput.Value() != "unfinished" {
		t.Fatal("lost draft", m.errorMsg)
	}
}

func TestEmptyHistoryLaunch(t *testing.T) {
	stubLaunch(t)
	sessionsFixture(t)
	sessions.LookBin = func(name string) (string, error) {
		if name == "codex" {
			return "/bin/codex", nil
		}
		return "", os.ErrNotExist
	}
	m := startupModel(nil, "", nil)
	m.width, m.height = 160, 30
	m, _ = chord(m, "n")
	if view := strip2(m.View()); m.launchStep == 0 || m.launchAgentNow().id != "codex" {
		t.Fatalf("missing Codex launch: %s", view)
	}
}
