package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// boxModel is chatModel with the live session selected, its message box
// focused and its folder dir; its session file says status.
func boxModel(t *testing.T, status, dir string) model {
	t.Helper()
	oldTick := runTick
	runTick = func(int) tea.Cmd { return nil }
	t.Cleanup(func() { runTick = oldTick })
	m := chatModel(t)
	m.selectSession("live")
	m.chatFocus = true
	m.chatTickOn = true // no fast refresh timer either
	for i := range m.filtered {
		if m.filtered[i].conv.SessionID == "live" {
			m.filtered[i].conv.Cwd = dir
		}
	}
	for i := range m.items {
		if m.items[i].conv.SessionID == "live" {
			m.items[i].conv.Cwd = dir
		}
	}
	m.chatStatus = map[string]sessions.SessionStat{"live": {Status: status}}
	pid := os.Getpid()
	os.WriteFile(filepath.Join(sessions.GetSessionsDir(), fmt.Sprintf("%d.json", pid)),
		[]byte(fmt.Sprintf(`{"sessionId":"live","status":%q,"messagingSocketPath":"/tmp/ccs-no-such.sock"}`, status)), 0o600)
	return m
}

// ccsModel is boxModel for a session ccs can't type into (its process
// couldn't be checked against its session), so a "!cmd" runs in ccs.
func ccsModel(t *testing.T, dir string) model {
	t.Helper()
	m := boxModel(t, "busy", dir)
	m.unverified = map[string]bool{"live": true}
	return m
}

// enter types text into the box and presses Enter.
func enter(m model, text string) (model, tea.Cmd) {
	m.chatInput.SetValue(text)
	return key(m, tea.KeyMsg{Type: tea.KeyEnter})
}

// work runs every command cmd holds at once and returns the run's or the
// typing's result. boxModel stubs out the timers, so nothing else waits.
func work(t *testing.T, cmd tea.Cmd) tea.Msg {
	t.Helper()
	if cmd == nil {
		t.Fatal("no command")
	}
	got := make(chan tea.Msg, 16)
	var start func(tea.Cmd)
	start = func(c tea.Cmd) {
		go func() {
			msg := c()
			if b, ok := msg.(tea.BatchMsg); ok {
				for _, c := range b {
					if c != nil {
						start(c)
					}
				}
				return
			}
			switch msg.(type) {
			case runDoneMsg, sendDoneMsg, bangFallbackMsg, bangRequeueMsg, renameTypedMsg:
				got <- msg
			}
		}()
	}
	start(cmd)
	select {
	case msg := <-got:
		return msg
	case <-time.After(20 * time.Second):
		t.Fatal("no result")
		return nil
	}
}

func update(m model, msg tea.Msg) model {
	res, _ := m.Update(msg)
	return res.(model)
}

func TestSlashIsTypedNotSent(t *testing.T) {
	m := boxModel(t, "idle", t.TempDir())
	log := fakeTerminal(t)
	m, cmd := enter(m, "/compact")
	if m.chatInput.Value() != "" || m.pending["live"] != "" {
		t.Fatalf("a slash command is typed, not sent as a message: box %q pending %q", m.chatInput.Value(), m.pending["live"])
	}
	m = update(m, work(t, cmd))
	got, _ := os.ReadFile(log)
	if calls := tmuxCalls(t, log); len(calls) != 3 || !isClear(calls[0]) || calls[1] != "send-keys|-t|main:0.1|-l|--|/compact|" || calls[2] != "send-keys|-t|main:0.1|Enter|" {
		t.Errorf("want the box cleared, then the command and Enter; tmux calls:\n%s", got)
	}
	if !strings.Contains(m.sendNote["live"], "Typed /compact into") {
		t.Errorf("note %q", m.sendNote["live"])
	}
}

func TestSlashRefusedUnlessIdleAndReachable(t *testing.T) {
	log := fakeTerminal(t)
	for _, c := range []struct {
		name, status, want string
		prep               func(*model)
	}{
		{"busy", "busy", "/compact needs Busy one idle; it's busy", nil},
		{"on a menu", "waiting", "it's waiting on a menu", nil},
		{"held by ccs", "idle", "ccs holds a question", func(m *model) { m.heldPrompt = map[string]mcp.HeldPrompt{"live": {ID: "p1"}} }},
		{"codex", "idle", "Codex session", func(m *model) {
			for i := range m.filtered {
				m.filtered[i].conv.Kind = transcript.KindCodex
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := boxModel(t, c.status, t.TempDir())
			if c.prep != nil {
				c.prep(&m)
			}
			text := "/compact"
			m.chatInput.SetValue(text)
			m.commandLine()
			if m.sending {
				t.Fatal("nothing is typed")
			}
			if m.chatInput.Value() != text || !strings.Contains(m.sendNote["live"], c.want) {
				t.Errorf("kept %q, note %q", m.chatInput.Value(), m.sendNote["live"])
			}
		})
	}
	if got, _ := os.ReadFile(log); len(got) != 0 {
		t.Errorf("typed: %s", got)
	}
}

// The box never holds a control character, but typeSlash refuses one anyway.
func TestSlashRefusesControlCharacters(t *testing.T) {
	m := boxModel(t, "idle", t.TempDir())
	if cmd := m.typeSlash(m.filtered[m.cursor].conv, "/compact\x1b[2J"); cmd != nil || m.sending || !strings.Contains(m.sendNote["live"], "control characters") {
		t.Errorf("note %q", m.sendNote["live"])
	}
}

// No terminal ccs can reach: nothing is typed and the text goes back to the box.
func TestSlashWithNoTerminalGivesTheTextBack(t *testing.T) {
	m := boxModel(t, "idle", t.TempDir())
	old := sessions.FindTerminal
	sessions.FindTerminal = func(int) sessions.Terminal { return sessions.Terminal{} }
	t.Cleanup(func() { sessions.FindTerminal = old })
	m, cmd := enter(m, "/model sonnet")
	m = update(m, work(t, cmd))
	if m.chatInput.Value() != "/model sonnet" || !strings.Contains(m.sendNote["live"], "isn't in iTerm or tmux") {
		t.Errorf("box %q note %q", m.chatInput.Value(), m.sendNote["live"])
	}
}

func TestDoubledPrefixSendsTheLine(t *testing.T) {
	for in, want := range map[string]string{"//x": "/x", "!!x": "!x"} {
		m := boxModel(t, "idle", t.TempDir())
		m, _ = enter(m, in)
		if m.pending["live"] != want || m.run != nil {
			t.Errorf("%s: sent %q, run %v", in, m.pending["live"], m.run)
		}
	}
}

func TestBangRunsInTheSessionFolder(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	m := ccsModel(t, dir)
	m, cmd := enter(m, "!echo hi; pwd")
	if m.run == nil || !m.run.running || m.chatInput.Value() != "" || m.pending["live"] != "" {
		t.Fatalf("run %+v box %q pending %q", m.run, m.chatInput.Value(), m.pending["live"])
	}
	if v := strip2(m.chatView()); !strings.Contains(v, "$ echo hi; pwd") || !strings.Contains(v, "running… 0s") {
		t.Errorf("while running:\n%s", v)
	}
	m = update(m, work(t, cmd))
	v := strip2(m.chatView())
	if out := string(m.run.res.Out); out != "hi\n"+dir+"\n" {
		t.Errorf("output %q, want it run in %s", out, dir)
	}
	for _, want := range []string{"$ echo hi; pwd", "hi", "exit 0 · ", "s · esc closes"} {
		if !strings.Contains(v, want) {
			t.Errorf("missing %q in:\n%s", want, v)
		}
	}
	if m.chatRows() <= 4 || !m.chatFocus {
		t.Errorf("the box sits above the message box, which keeps the keys: rows %d focus %v", m.chatRows(), m.chatFocus)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.run != nil || !m.chatFocus {
		t.Error("esc closes the box, keeping the message box")
	}
}

// "!cmd" is typed into the session's own tab whatever it's doing, busy or
// idle, where its CLI runs it in its own shell mode: nothing runs in ccs,
// nothing is sent, and nothing waits for the session to be idle.
func TestBangIsTypedWhateverTheSessionIsDoing(t *testing.T) {
	for _, kind := range []string{"", transcript.KindCodex, transcript.KindAgy} {
		for _, status := range []string{"idle", "busy"} {
			t.Run(cmpOr(kind, "claude")+" "+status, func(t *testing.T) {
				m := boxModel(t, status, t.TempDir())
				for i := range m.filtered {
					m.filtered[i].conv.Kind = kind
				}
				var asked []string
				old := bangStillTypable
				bangStillTypable = func(k string, pid int, id, name, path string, unverified bool) (string, bool) {
					asked = append(asked, k+"|"+id)
					return "", false
				}
				t.Cleanup(func() { bangStillTypable = old })
				log := fakeTerminal(t)
				m, cmd := enter(m, "! git status ")
				if m.run != nil || m.chatInput.Value() != "" || m.pending["live"] != "" || len(m.bangQueue) != 0 {
					t.Fatalf("typed at once, not run, sent or queued: run %+v box %q pending %q queue %v", m.run, m.chatInput.Value(), m.pending["live"], m.bangQueue)
				}
				m = update(m, work(t, cmd))
				got, _ := os.ReadFile(log)
				if calls := tmuxCalls(t, log); len(calls) != 3 || !isClear(calls[0]) || calls[1] != "send-keys|-t|main:0.1|-l|--|!git status|" || calls[2] != "send-keys|-t|main:0.1|Enter|" {
					t.Errorf("want the box cleared, then the command and Enter; tmux calls:\n%s", got)
				}
				if !strings.Contains(m.sendNote["live"], "Typed !git into") || m.run != nil {
					t.Errorf("note %q run %v", m.sendNote["live"], m.run)
				}
				if len(asked) != 2 { // before the clear and after it, just before the text
					t.Errorf("checked again twice: %v", asked)
				}
			})
		}
	}
}

// The last check before typing: the session's state never refuses it, only
// a menu (wait) or another session in the process (run it in ccs).
func TestBangStillTypable(t *testing.T) {
	for _, c := range []struct {
		name, file, want string
		held, menu       bool
	}{
		{"idle", `{"sessionId":"live","status":"idle"}`, "", false, false},
		{"busy", `{"sessionId":"live","status":"busy"}`, "", false, false},
		{"on a menu", `{"sessionId":"live","status":"waiting"}`, "is on a menu", false, true},
		{"a prompt held", `{"sessionId":"live","status":"idle"}`, "ccs holds a question", true, true},
		{"another session", `{"sessionId":"other","status":"idle"}`, "session has changed", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			boxModel(t, "idle", t.TempDir())
			file := filepath.Join(sessions.GetSessionsDir(), fmt.Sprintf("%d.json", os.Getpid()))
			os.WriteFile(file, []byte(c.file), 0o600)
			old := heldFor
			heldFor = func(string) bool { return c.held }
			t.Cleanup(func() { heldFor = old })
			why, menu := bangStillTypable("", os.Getpid(), "live", "Busy one", "", false)
			if (c.want == "") != (why == "") || !strings.Contains(why, c.want) || menu != c.menu {
				t.Errorf("why %q menu %v", why, menu)
			}
		})
	}
}

// With no terminal ccs can type into, the command runs in ccs at once, and
// the note says so and why.
func TestBangRunsInCCSWhenItCantBeTyped(t *testing.T) {
	log := fakeTerminal(t)
	for _, c := range []struct {
		name, want string
		prep       func(*model)
	}{
		{"background", "runs in the background", func(m *model) { m.bg = map[string]sessions.BgSession{"live": {}} }},
		{"unverified", "couldn't be checked", func(m *model) { m.unverified = map[string]bool{"live": true} }},
		{"subagent", "is a subagent", func(m *model) {
			for i := range m.filtered {
				m.filtered[i].conv.Kind = transcript.KindSubagent
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, _ := filepath.EvalSymlinks(t.TempDir())
			m := boxModel(t, "busy", dir)
			c.prep(&m)
			m, cmd := enter(m, "!pwd")
			if m.run == nil || m.sending || !strings.Contains(m.sendNote["live"], c.want) {
				t.Fatalf("run %+v note %q", m.run, m.sendNote["live"])
			}
			m = update(m, work(t, cmd))
			if string(m.run.res.Out) != dir+"\n" {
				t.Errorf("output %q", m.run.res.Out)
			}
		})
	}
	if got, _ := os.ReadFile(log); len(got) != 0 {
		t.Errorf("typed: %s", got)
	}
}

type nothingMsg struct{}

// A session on a menu (its own, or one ccs holds) would take the keys as an
// answer: "!cmd" waits in a queue, never refused, and is typed as soon as
// the menu clears.
func TestBangWaitsForAMenuToClear(t *testing.T) {
	for _, c := range []struct {
		name, status string
		held         bool
	}{
		{"its own menu", "waiting", false},
		{"held by ccs", "idle", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := boxModel(t, c.status, t.TempDir())
			if c.held {
				m.heldPrompt = map[string]mcp.HeldPrompt{"live": {ID: "p1"}}
			}
			old := bangStillTypable
			bangStillTypable = func(string, int, string, string, string, bool) (string, bool) { return "", false }
			t.Cleanup(func() { bangStillTypable = old })
			log := fakeTerminal(t)
			// Exercise the queue below Enter, which now keeps a waiting draft.
			m.chatInput.SetValue("!pkill x")
			cmd, _ := m.commandLine()
			if cmd != nil || m.run != nil || m.sending || m.chatInput.Value() != "" || len(m.bangQueue["live"]) != 1 {
				t.Fatalf("queued: run %+v sending %v box %q queue %v", m.run, m.sending, m.chatInput.Value(), m.bangQueue)
			}
			if note := strip2(m.sendNote["live"]); !strings.Contains(note, "!pkill queued") || strings.Contains(note, "needs") {
				t.Errorf("note %q", note)
			}
			// Still on the menu: nothing happens.
			res, cmd := m.Update(nothingMsg{})
			m = res.(model)
			if cmd != nil || len(m.bangQueue["live"]) != 1 {
				t.Fatalf("typed while the menu shows: queue %v", m.bangQueue)
			}
			// The menu clears, and it's typed, busy or not.
			m.chatStatus["live"] = sessions.SessionStat{Status: "busy"}
			m.heldPrompt = nil
			res, cmd = m.Update(nothingMsg{})
			m = res.(model)
			if cmd == nil || !m.sending || len(m.bangQueue) != 0 {
				t.Fatalf("not typed once the menu cleared: queue %v", m.bangQueue)
			}
			m = update(m, work(t, cmd))
			if calls := tmuxCalls(t, log); len(calls) != 3 || calls[1] != "send-keys|-t|main:0.1|-l|--|!pkill x|" {
				t.Errorf("tmux calls %v", calls)
			}
			if !strings.Contains(m.sendNote["live"], "Typed !pkill into") {
				t.Errorf("note %q", m.sendNote["live"])
			}
		})
	}
}

// A menu that comes up just before the keys puts it back in the queue.
func TestBangLateMenuQueuesItAgain(t *testing.T) {
	m := boxModel(t, "idle", t.TempDir())
	old := bangStillTypable
	bangStillTypable = func(string, int, string, string, string, bool) (string, bool) { return "Busy one is on a menu", true }
	t.Cleanup(func() { bangStillTypable = old })
	log := fakeTerminal(t)
	m, cmd := enter(m, "!ls")
	msg := work(t, cmd)
	if _, ok := msg.(bangRequeueMsg); !ok {
		t.Fatalf("got %#v", msg)
	}
	m.chatStatus["live"] = sessions.SessionStat{Status: "waiting"}
	m = update(m, msg)
	if m.sending || m.run != nil || len(m.bangQueue["live"]) != 1 || m.bangQueue["live"][0].text != "!ls" {
		t.Errorf("sending %v run %v queue %v", m.sending, m.run, m.bangQueue)
	}
	if got, _ := os.ReadFile(log); len(got) != 0 { // refused at the check before the clear
		t.Errorf("nothing typed: %s", got)
	}
}

func TestBangLateMenuCannotFollowRestart(t *testing.T) {
	m := boxModel(t, "idle", t.TempDir())
	old := bangStillTypable
	bangStillTypable = func(string, int, string, string, string, bool) (string, bool) { return "menu", true }
	t.Cleanup(func() { bangStillTypable = old })
	log := fakeTerminal(t)
	m, cmd := enter(m, "!ls")
	msg := work(t, cmd)
	if _, ok := msg.(bangRequeueMsg); !ok {
		t.Fatalf("got %T", msg)
	}
	m.livePIDs["live"]++
	m.chatStatus["live"] = sessions.SessionStat{Status: "waiting"}
	n, cmd := m.Update(msg)
	m = n.(model)
	if cmd != nil || m.sending || len(m.bangQueue["live"]) != 0 || !strings.Contains(m.sendNote["live"], "ended or changed") || !strings.Contains(m.chatInput.Value()+m.chatDrafts["live"], "!ls") {
		t.Errorf("queued for replacement: %v, note %q, box %q", m.bangQueue, m.sendNote["live"], m.chatInput.Value())
	}
	if got, _ := os.ReadFile(log); len(got) != 0 {
		t.Errorf("unexpected typing: %s", got)
	}
}

// A queued command whose session ends before its menu clears is never typed
// into anything else: it goes back to the box.
func TestBangQueueGivesBackWhenTheSessionEnds(t *testing.T) {
	m := boxModel(t, "waiting", t.TempDir())
	m.chatInput.SetValue("!ls")
	m.commandLine()
	m.livePIDs = map[string]int{"live": 1}
	res, cmd := m.Update(nothingMsg{})
	m = res.(model)
	if cmd != nil || len(m.bangQueue) != 0 || !strings.Contains(m.sendNote["live"], "ended or changed") || !strings.Contains(m.chatInput.Value()+m.chatDrafts["live"], "!ls") {
		t.Errorf("queue %v note %q box %q", m.bangQueue, m.sendNote["live"], m.chatInput.Value())
	}
}

// A refusal found only at the last check (no terminal, or another session
// in the process) types nothing, and then runs the command in ccs instead.
func TestBangLateRefusalRunsInCCS(t *testing.T) {
	for _, c := range []struct{ name, want string }{
		{"no terminal", "ran in ccs: Busy one isn't in iTerm or tmux"},
		{"another session", "ran in ccs: Busy one's session has changed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, _ := filepath.EvalSymlinks(t.TempDir())
			m := boxModel(t, "busy", dir)
			log := fakeTerminal(t)
			if c.name == "no terminal" {
				old := sessions.FindTerminal
				sessions.FindTerminal = func(int) sessions.Terminal { return sessions.Terminal{} }
				t.Cleanup(func() { sessions.FindTerminal = old })
			} else {
				os.WriteFile(filepath.Join(sessions.GetSessionsDir(), fmt.Sprintf("%d.json", os.Getpid())),
					[]byte(`{"sessionId":"other","status":"idle"}`), 0o600)
			}
			m, cmd := enter(m, "!pwd")
			msg := work(t, cmd)
			if _, ok := msg.(bangFallbackMsg); !ok {
				t.Fatalf("got %#v", msg)
			}
			res, cmd := m.Update(msg)
			m = res.(model)
			if m.run == nil || m.sending || !strings.Contains(strip2(m.sendNote["live"]), c.want) {
				t.Fatalf("run %+v note %q", m.run, strip2(m.sendNote["live"]))
			}
			m = update(m, work(t, cmd))
			if string(m.run.res.Out) != dir+"\n" {
				t.Errorf("output %q", m.run.res.Out)
			}
			if got, _ := os.ReadFile(log); len(got) != 0 {
				t.Errorf("typed: %s", got)
			}
		})
	}
}

func TestBangFallbackKeepsNewDraft(t *testing.T) {
	for _, target := range []string{"live", "idle"} {
		t.Run(target, func(t *testing.T) {
			dir := t.TempDir()
			m := boxModel(t, "busy", dir)
			fakeTerminal(t)
			old := sessions.FindTerminal
			sessions.FindTerminal = func(int) sessions.Terminal { return sessions.Terminal{} }
			t.Cleanup(func() { sessions.FindTerminal = old })
			m, cmd := enter(m, "!pwd")
			late := work(t, cmd)
			if _, ok := late.(bangFallbackMsg); !ok || m.chatInput.Value() != "" {
				t.Fatalf("submission: %T, %q", late, m.chatInput.Value())
			}
			m.live[target] = true
			if m.selectedSession() != target {
				m = moveTo(t, m, target)
			}
			if m.chatFor != target {
				t.Fatalf("wrong initial draft owner %s", m.chatFor)
			}
			m.chatFocus = true
			m.chatInput.SetValue("keep this")
			m.attachImage(filepath.Join(dir, "example.png"))
			want := m.chatInput.Value()
			if !strings.Contains(want, "[Image #1]") {
				t.Fatalf("missing attachment: %q", want)
			}
			n, cmd := m.Update(late)
			m = n.(model)
			if m.run == nil || m.run.id != "live" || m.run.dir != dir {
				t.Fatalf("wrong command: %+v", m.run)
			}
			m = update(m, work(t, cmd))
			if m.selectedSession() != target || m.chatInput.Value() != want || m.pasted[target] == nil || len(m.pasted[target].images) != 1 {
				t.Errorf("draft after fallback: %q in %s, want %q in %s", m.chatInput.Value(), m.selectedSession(), want, target)
			}
		})
	}
}

// A late refusal that can't run in ccs either (another command running)
// gives the line back to the box.
func TestBangLateRefusalGivesTheLineBack(t *testing.T) {
	m := boxModel(t, "idle", t.TempDir())
	m.sending = true
	m.run = &shellRun{id: "live", running: true, cancel: func() {}}
	m = update(m, bangFallbackMsg{id: "live", text: "!ls", why: "Busy one isn't in iTerm or tmux"})
	if m.sending || m.chatInput.Value() != "!ls" || !strings.Contains(m.sendNote["live"], "still running") {
		t.Errorf("box %q note %q", m.chatInput.Value(), m.sendNote["live"])
	}
}

func TestBangNonZeroExitIsRed(t *testing.T) {
	m := ccsModel(t, t.TempDir())
	m, cmd := enter(m, "!echo oops >&2; exit 3")
	m = update(m, work(t, cmd))
	v := m.chatView()
	if !strings.Contains(v, "\033[31mexit 3\033[0m") || !strings.Contains(strip2(v), "oops") {
		t.Errorf("non-zero exit:\n%q", v)
	}
}

// pidIn reads the pid a command wrote, and whether it still runs.
// readPID is the pid a shell wrote to file with `echo $! > file`, or 0 while
// it hasn't finished writing it (`>` creates the file before echo writes).
func readPID(file string) int {
	b, err := os.ReadFile(file)
	if err != nil || !strings.HasSuffix(string(b), "\n") {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return max(pid, 0)
}

// waitPID waits until the shell has written its child's pid to file. A login
// shell under -race on a busy runner can take seconds to get there.
func waitPID(t *testing.T, file string) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); readPID(file) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the shell never wrote its child's pid to %s", file)
		}
	}
}

func pidAlive(t *testing.T, file string) bool {
	t.Helper()
	pid := readPID(file)
	if pid == 0 { // kill(0, 0) would ask about this test's own process group
		t.Fatalf("no pid in %s", file)
	}
	for range 50 {
		if syscall.Kill(pid, 0) != nil {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
	return true
}

func TestBangTimeoutKillsIt(t *testing.T) {
	old := runTimeout
	t.Cleanup(func() { runTimeout = old })
	// A slow shell can hit a short deadline before it starts its child, which
	// leaves nothing to outlive it: then try again with a longer one.
	for _, runTimeout = range []time.Duration{300 * time.Millisecond, 2 * time.Second, 15 * time.Second} {
		dir := t.TempDir()
		m := ccsModel(t, dir)
		m, cmd := enter(m, "!sleep 60 & echo $! > child; wait")
		start := time.Now()
		m = update(m, work(t, cmd))
		if time.Since(start) > runTimeout+5*time.Second || !errors.Is(m.run.err, proc.ErrTimedOut) {
			t.Fatalf("took %s err %v", time.Since(start), m.run.err)
		}
		if !strings.Contains(strip2(m.chatView()), "timed out after") {
			t.Errorf("view:\n%s", strip2(m.chatView()))
		}
		if readPID(filepath.Join(dir, "child")) == 0 {
			continue
		}
		if pidAlive(t, filepath.Join(dir, "child")) {
			t.Error("what it started is killed with it")
		}
		return
	}
	t.Fatal("the shell never started its child")
}

func TestBangEscStopsIt(t *testing.T) {
	dir := t.TempDir()
	m := ccsModel(t, dir)
	m, cmd := enter(m, "!sleep 30 & echo $! > child; wait")
	done := make(chan tea.Msg, 1)
	go func() { done <- work(t, cmd) }()
	waitPID(t, filepath.Join(dir, "child")) // until it has started its child
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlC})
	if m.quitting {
		t.Fatal("ctrl+c stops the command, not ccs")
	}
	var msg tea.Msg
	select {
	case msg = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("still running after ctrl+c")
	}
	m = update(m, msg)
	if !errors.Is(m.run.err, context.Canceled) || !strings.Contains(strip2(m.chatView()), "stopped") {
		t.Errorf("err %v view:\n%s", m.run.err, strip2(m.chatView()))
	}
	if pidAlive(t, filepath.Join(dir, "child")) {
		t.Error("what it started is killed with it")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.run != nil {
		t.Error("esc then closes it")
	}
}

func TestBangOneAtATime(t *testing.T) {
	m := ccsModel(t, t.TempDir())
	m.run = &shellRun{id: "live", running: true, cancel: func() {}}
	m, _ = enter(m, "!ls")
	if !m.run.running || m.run.line != "" || m.chatInput.Value() != "!ls" || !strings.Contains(m.sendNote["live"], "still running") {
		t.Errorf("second run: box %q note %q", m.chatInput.Value(), m.sendNote["live"])
	}
}

func TestRunOutputCappedAndCleaned(t *testing.T) {
	res, err := proc.RunShell(context.Background(), t.TempDir(), "/bin/sh", "head -c 5000 /dev/zero | tr '\\0' x", time.Minute, 1000)
	if err != nil || len(res.Out) != 1000 || !res.Cut || res.Code != 0 {
		t.Fatalf("len %d cut %v code %d err %v", len(res.Out), res.Cut, res.Code, err)
	}
	m := boxModel(t, "idle", t.TempDir())
	m.run = &shellRun{id: "live", line: "x", res: proc.ShellResult{Out: []byte("a\x1b[2Jb\x1b]8;;http://x\x07c\n"), Cut: true}}
	v := m.chatView()
	if strings.Contains(v, "\x1b[2J") || strings.Contains(v, "\x1b]8") || !strings.Contains(strip2(v), "… cut at 64KB") {
		t.Errorf("view:\n%q", v)
	}
}

func TestRunScrollsWithPageKeys(t *testing.T) {
	m := boxModel(t, "idle", t.TempDir())
	var lines []string
	for i := range 100 {
		lines = append(lines, fmt.Sprintf("line %d", i))
	}
	m.run = &shellRun{id: "live", line: "seq", res: proc.ShellResult{Out: []byte(strings.Join(lines, "\n"))}}
	if rows := len(m.runLines()); rows > m.runLimit() {
		t.Errorf("capped at %d rows: %d", m.runLimit(), rows)
	}
	if v := strip2(m.chatView()); !strings.Contains(v, "line 0") || strings.Contains(v, "line 99") || !strings.Contains(v, "of 100") {
		t.Errorf("first page:\n%s", v)
	}
	scroll := m.previewScroll
	for range 20 {
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyPgDown})
	}
	if v := strip2(m.chatView()); !strings.Contains(v, "line 99") || m.previewScroll != scroll {
		t.Errorf("pgdown scrolls the output, not the preview:\n%s", v)
	}
}

// "/x needs it idle; it's busy" goes with what it's about: once the line is
// edited or cleared, or once the session could take it.
func TestSlashRefusalGoesWhenItNoLongerHolds(t *testing.T) {
	refused := func() model {
		m, _ := enter(boxModel(t, "busy", t.TempDir()), "/compact")
		if !strings.Contains(m.sendNote["live"], "it's busy") {
			t.Fatalf("not refused: %q", m.sendNote["live"])
		}
		return m
	}
	m, _ := key(refused(), tea.KeyMsg{Type: tea.KeyCtrlU})
	if n := m.sendNote["live"]; n != "" {
		t.Errorf("the box is cleared and it still says %q", n)
	}
	m = refused()
	m.setStat("live", sessions.SessionStat{Status: "idle", Since: time.Now()})
	if m = update(m, noopMsg{}); m.sendNote["live"] != "" || m.chatInput.Value() != "/compact" {
		t.Errorf("it's idle now: note %q, box %q", m.sendNote["live"], m.chatInput.Value())
	}
	m = refused()
	if m = update(m, noopMsg{}); m.sendNote["live"] == "" {
		t.Error("still busy with the line still there: the note stays")
	}
}

func TestCommandWithAttachedImage(t *testing.T) {
	for _, line := range []string{"!echo [Image #1]", "/help [Image #1]"} {
		m := boxModel(t, "idle", t.TempDir())
		m.pasted = map[string]*sessionImages{"live": {images: []pastedImage{{n: 1, path: "sample.png"}}}}
		n, _ := enter(m, line)
		if n.chatInput.Value() != line || !strings.Contains(n.errorMsg, "image") {
			t.Errorf("terminal lost %q: %q, %q", line, n.chatInput.Value(), n.errorMsg)
		}
		ch := make(chan webSendReply, 1)
		res, _ := m.Update(webSendMsg{id: "live", text: line, done: ch})
		if why := (<-ch).Error; !strings.Contains(why, "image") || res.(model).chatInput.Value() != line {
			t.Errorf("browser accepted %q: %q", line, why)
		}
	}
}

// A popup can open before the cached idle status catches up. Returning
// a command from the requeue itself would make every retry start another.
func TestBangLateMenuWaitsForFreshStatus(t *testing.T) {
	m := boxModel(t, "idle", t.TempDir())
	old := bangStillTypable
	t.Cleanup(func() { bangStillTypable = old })
	blocked := true
	checks := 0
	bangStillTypable = func(string, int, string, string, string, bool) (string, bool) {
		checks++
		if blocked {
			return "menu", true
		}
		return "", false
	}
	log := fakeTerminal(t)
	m, cmd := enter(m, "!ls")
	for round := 1; round <= 2; round++ {
		if cmd == nil {
			t.Fatal("missing attempt")
		}
		msg := work(t, cmd)
		if _, ok := msg.(bangRequeueMsg); !ok {
			t.Fatalf("got %T", msg)
		}
		out, again := m.Update(msg)
		m = out.(model)
		if again != nil || m.sending || len(m.bangQueue["live"]) != 1 {
			t.Fatalf("immediate retry on cached idle status, queue %v sending %v", m.bangQueue, m.sending)
		}
		m.setStat("other", sessions.SessionStat{Status: "busy"})
		for range 20 {
			out, again = m.Update(nothingMsg{})
			m = out.(model)
			if again != nil || m.sending {
				t.Fatal("unrelated update retried keys")
			}
		}
		m.setStat("live", sessions.SessionStat{Status: "waiting"})
		if m.drainBangs() != nil || len(m.bangQueue["live"]) != 1 || checks != round {
			t.Fatalf("still on menu: %d attempts", checks)
		}
		m.setStat("live", sessions.SessionStat{Status: "idle"})
		cmd = m.drainBangs()
	}
	blocked = false
	if cmd == nil {
		t.Fatal("command stuck after fresh status")
	}
	m = update(m, work(t, cmd))
	if calls := tmuxCalls(t, log); len(calls) != 3 || !strings.Contains(calls[1], "!ls") || m.sending || len(m.bangQueue) != 0 {
		t.Fatalf("command not typed once: %v", calls)
	}
}

func TestLossOfflineReturn(t *testing.T) {
	m := boxModel(t, "waiting", t.TempDir())
	m.giveBack("gone", "!ls")
	m.dropDrafts()
	if m.chatDrafts["gone"] != "!ls" {
		t.Fatal("lost returned command")
	}
}
