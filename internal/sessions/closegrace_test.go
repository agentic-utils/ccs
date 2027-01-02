package sessions

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// addTodo puts an open item on name's todos list, as name itself.
func addTodo(t *testing.T, name, text string) Item {
	t.Helper()
	it, err := AddItem(ListActor{Name: name}, ListOwner{Name: name}, text, "", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return it
}

// tick ticks item id on name's todos, as name.
func tick(t *testing.T, name string, id int) {
	t.Helper()
	if _, err := TickItem(ListActor{Name: name}, ListOwner{Name: name}, id, false, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// A plain close (no flags) now hands over: the notice asks it to evaluate
// its own todos and hand them to lead, and once it's idle with none open
// it's stopped and its claims and children move to lead.
func TestPlainCloseHandsOver(t *testing.T) {
	h := newHandoverFixture(t)
	it := addTodo(t, "worker", "update the runbook")
	h.stubNotices(t, func() {
		h.sendMessage(t, "lead")
		tick(t, "worker", it.ID) // handed over, then ticked
	})
	msg, err := Close("worker", CloseOpts{Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	notice := strings.Join(h.notices[h.pid], "")
	for _, want := range []string{"handed to its parent, lead", "Step 1, required, before anything else", "list_items", "list_done", "list_cancel", "send_message", "keeps this session running until the user decides"} {
		if !strings.Contains(notice, want) {
			t.Errorf("the notice lacks %q: %s", want, notice)
		}
	}
	if h.signalled != 1 || len(h.moves) != 1 || LoadParents().Parents["helper"].Parent != "lead" {
		t.Errorf("stopped, claims and children moved: %d %v", h.signalled, h.moves)
	}
	if !strings.Contains(msg, "handed over to lead (its handover message: seen)") || !strings.Contains(msg, "0 todo(s)") {
		t.Errorf("result: %s", msg)
	}
}

func TestCodexParentUnconfirmedAfterIndependentExit(t *testing.T) {
	codexHomeFor(t)
	codexRollout(t, "06-48-00", map[string]any{"id": cxMain}, time.Now())
	h := newHandoverFixture(t)
	h.stubNotices(t, h.exit)
	oldLive, oldPs, oldQueue := LiveCodexSessions, proc.PsAll, CodexQueue
	t.Cleanup(func() { LiveCodexSessions, proc.PsAll, CodexQueue = oldLive, oldPs, oldQueue })
	LiveCodexSessions = func() map[string]LiveSession {
		return map[string]LiveSession{cxMain: {PID: 987654, Codex: true, Start: "first"}}
	}
	proc.PsAll = func() (string, error) {
		ps, _ := oldPs()
		return ps + fmt.Sprintf("\n987654 ttys002 /bin/codex --add-dir %s do it\n", filepath.Join(state.LaunchDir(), "guide")), nil
	}
	queued := 0
	CodexQueue = func(thread, body string) error { queued++; return nil }
	if err := SetParents([]ParentRec{{Child: "worker", ChildID: h.id, Parent: "guide", ParentID: cxMain, ParentKind: "codex"}}); err != nil {
		t.Fatal(err)
	}
	addTodo(t, "worker", "finish parser")
	msg, err := Close("worker", CloseOpts{ID: h.id, Timeout: time.Second, Todos: TodosMove})
	if err == nil || !strings.Contains(err.Error(), "exited") || !strings.Contains(err.Error(), "unconfirmed") || strings.Contains(msg, "recorded in parent rollout") {
		t.Errorf("missing unconfirmed handover: %q, %v", msg, err)
	}
	if queued != 0 || h.signalled != 0 || len(h.moves) != 0 || LoadParents().Parents["helper"].ParentID != h.id || len(openTodos("worker", h.id)) != 1 || len(openTodos("guide", cxMain)) != 0 {
		t.Errorf("independent exit moved work: queued %d, signals %d, claims %v, child parent %q, open items %d", queued, h.signalled, h.moves, LoadParents().Parents["helper"].ParentID, len(openTodos("worker", h.id)))
	}
}

// Todos still open when the turn ends keep it running; the parent is told
// to ask the user, and nothing moves. The user's move answer then closes it
// and puts them on lead's todos, with where they came from.
func TestOpenTodosKeepItRunningUntilTheUserAnswers(t *testing.T) {
	h := newHandoverFixture(t)
	addTodo(t, "worker", "write the docs")
	h.stubNotices(t, nil)
	_, err := Close("worker", CloseOpts{Timeout: time.Minute})
	var held *OpenTodosError
	if !errors.As(err, &held) || held.Parent != "lead" || len(held.Items) != 1 {
		t.Fatalf("held by its open todo: %v", err)
	}
	for _, want := range []string{"not closed: worker still has 1 open todo(s) that it didn't tick, cancel, drop or hand over in its wrap-up turn", "#1 write the docs", "Ask the user", `"move"`, `"leave"`, "still running"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error lacks %q: %v", want, err)
		}
	}
	if h.signalled != 0 || len(h.moves) != 0 || LoadParents().Parents["helper"].Parent != "worker" {
		t.Errorf("nothing stopped or moved: %d %v", h.signalled, h.moves)
	}
	if told := strings.Join(h.notices[h.leadPID], ""); !strings.Contains(told, "Ask the user") || !strings.Contains(told, "write the docs") || !strings.Contains(told, "didn't tick, cancel, drop or hand over in its wrap-up turn") {
		t.Errorf("lead is told to ask the user: %s", told)
	}

	msg, err := Close("worker", CloseOpts{Timeout: time.Minute, Todos: TodosMove, SkipTurn: true})
	if err != nil {
		t.Fatal(err)
	}
	if h.signalled != 1 || !strings.Contains(msg, "1 todo(s)") {
		t.Errorf("closed, its todo moved: %d %s", h.signalled, msg)
	}
	if got := openTodos("lead", "id-lead"); len(got) != 1 || got[0].Text != "write the docs (from worker)" {
		t.Errorf("on lead's todos: %+v", got)
	}
	if left := openTodos("worker", ""); len(left) != 0 {
		t.Errorf("ticked on worker's: %+v", left)
	}
	if told := strings.Join(h.notices[h.leadPID], ""); !strings.Contains(told, "moved to your todos") {
		t.Errorf("lead hears they moved: %s", told)
	}
}

// The turn running out with todos open holds it too: nothing moves on its own.
func TestTimeoutWithOpenTodosMovesNothing(t *testing.T) {
	h := newHandoverFixture(t)
	addTodo(t, "worker", "chase the review")
	SendCloseNotice = func(pid int, f SessionFile, text string) error {
		h.notices[pid] = append(h.notices[pid], text)
		return nil // it never reads it
	}
	_, err := Close("worker", CloseOpts{Timeout: 60 * time.Millisecond})
	var held *OpenTodosError
	if !errors.As(err, &held) || !strings.Contains(held.How, "never showed") {
		t.Fatalf("held at the timeout: %v", err)
	}
	if h.signalled != 0 || len(openTodos("lead", "id-lead")) != 0 || len(openTodos("worker", "")) != 1 {
		t.Error("nothing stopped and its todo stays put")
	}
}

// leave closes it and leaves the todos on its own list, said in the result.
func TestLeaveClosesKeepingTodos(t *testing.T) {
	h := newHandoverFixture(t)
	addTodo(t, "worker", "rotate the key")
	h.stubNotices(t, nil)
	msg, err := Close("worker", CloseOpts{Timeout: time.Minute, Todos: TodosLeave})
	if err != nil {
		t.Fatal(err)
	}
	if h.signalled != 1 || len(openTodos("worker", "")) != 1 || len(openTodos("lead", "id-lead")) != 0 || !strings.Contains(msg, "left on its list, as asked") {
		t.Errorf("closed, todo left: %d %s", h.signalled, msg)
	}
	if len(h.notices[h.pid]) != 1 {
		t.Error("an answer given up front still gives it its turn")
	}
}

// Force stops at once with no notice and no handover; with open todos it
// needs the answer first.
func TestForceStopsAtOnce(t *testing.T) {
	h := newHandoverFixture(t)
	h.stubNotices(t, nil)
	it := addTodo(t, "worker", "half done")
	if _, err := Close("worker", CloseOpts{Force: true}); !errors.As(err, new(*OpenTodosError)) || h.signalled != 0 {
		t.Fatalf("force with open todos and no answer is refused: %v", err)
	}
	tick(t, "worker", it.ID)
	start := time.Now()
	if _, err := Close("worker", CloseOpts{Force: true}); err != nil {
		t.Fatal(err)
	}
	if h.signalled != 1 || len(h.notices[h.pid]) != 0 || len(h.moves) != 0 || time.Since(start) > 3*time.Second {
		t.Errorf("stopped at once, nothing sent or moved: %d %v %v", h.signalled, h.notices, h.moves)
	}
}

// A todos answer of move with no running parent is refused before anything.
func TestMoveNeedsAParent(t *testing.T) {
	g := newGracefulFixture(t)
	if _, err := Close("worker", CloseOpts{Todos: TodosMove}); err == nil || !strings.Contains(err.Error(), "no running parent") || g.signalled != 0 {
		t.Errorf("refused: %v", err)
	}
	if _, err := Close("worker", CloseOpts{Todos: "burn"}); err == nil {
		t.Error("an unknown answer is refused")
	}
}

// No parent: it still gets its turn, with the wording for no parent.
func TestCloseWithoutAParentStillGivesATurn(t *testing.T) {
	g := newGracefulFixture(t)
	var notice string
	SendCloseNotice = func(pid int, f SessionFile, text string) error {
		notice = text
		g.say("user", "<cross-session-message from-name=\"ccs close\">\n"+CloseNote+text+"\n</cross-session-message>")
		g.say("assistant", "Nothing left.")
		g.setStatus("idle", time.Now().Add(time.Second))
		return nil
	}
	if _, err := Close("worker", CloseOpts{Timeout: time.Minute}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(notice, "no running parent to hand todo items to") || !strings.Contains(notice, "list_items") || g.signalled != 1 {
		t.Errorf("a turn, then stopped: %d %s", g.signalled, notice)
	}
}

// codexChild is a Codex session "cx" (a sleep ccs launched) under lead.
func codexChild(t *testing.T, h *handoverFixture) (pid int, signalled *int) {
	t.Helper()
	child := exec.Command("sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { child.Wait(); close(exited) }()
	t.Cleanup(func() { child.Process.Kill() })
	pid = child.Process.Pid
	oldPs, oldLive, oldSig := proc.PsAll, LiveCodexSessions, proc.SignalPID
	t.Cleanup(func() { proc.PsAll, LiveCodexSessions, proc.SignalPID = oldPs, oldLive, oldSig })
	proc.PsAll = func() (string, error) {
		return fmt.Sprintf("  %d ttys001 /bin/codex --add-dir %s do it\n", pid, filepath.Join(state.LaunchDir(), "cx")), nil
	}
	LiveCodexSessions = func() map[string]LiveSession {
		return map[string]LiveSession{cxGuard: {PID: pid, Codex: true}}
	}
	n := 0
	signalled = &n
	proc.SignalPID = func(p int, sig syscall.Signal) error {
		if p != pid {
			return errors.New("not the Codex session")
		}
		n++
		err := syscall.Kill(p, sig)
		<-exited
		return err
	}
	if err := SetParents([]ParentRec{{Child: "cx", ChildID: cxGuard, Parent: "lead", ParentID: "id-lead"}}); err != nil {
		t.Fatal(err)
	}
	return pid, signalled
}

// A Codex session gets no notice: with open todos it's held until the user
// answers; with move its todos and claims go to lead, which is told.
func TestCodexGetsNoNoticeButItsTodosMove(t *testing.T) {
	h := newHandoverFixture(t)
	h.stubNotices(t, nil)
	_, signalled := codexChild(t, h)
	addTodo(t, "cx", "port the parser")
	if _, err := Close("cx", CloseOpts{Timeout: time.Second}); !errors.As(err, new(*OpenTodosError)) || *signalled != 0 {
		t.Fatalf("held by its open todo: %v", err)
	}
	msg, err := Close("cx", CloseOpts{Timeout: time.Second, Todos: TodosMove})
	if err != nil {
		t.Fatal(err)
	}
	if *signalled != 1 || len(h.notices[h.pid]) != 0 {
		t.Errorf("stopped, never sent a notice: %d %v", *signalled, h.notices)
	}
	if got := openTodos("lead", "id-lead"); len(got) != 1 || got[0].Text != "port the parser (from cx)" {
		t.Errorf("its todo moved to lead: %+v (%s)", got, msg)
	}
	if len(h.moves) != 1 || h.moves[0] != [2]string{cxGuard, "lead"} {
		t.Errorf("its claims moved: %v", h.moves)
	}
	if told := strings.Join(h.notices[h.leadPID], ""); !strings.Contains(told, "cx was closed") || !strings.Contains(told, "port the parser") {
		t.Errorf("lead is told: %s", told)
	}
}

// ccs close takes --force and --todos.
func TestRunCloseForceAndTodos(t *testing.T) {
	h := newHandoverFixture(t)
	h.stubNotices(t, nil)
	addTodo(t, "worker", "x")
	var out, errOut strings.Builder
	if code := RunClose([]string{"worker", "--force"}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "open todo") {
		t.Errorf("force with open todos: exit %d %s", code, errOut.String())
	}
	errOut.Reset()
	if code := RunClose([]string{"--force", "--todos", "leave", "worker"}, &out, &errOut); code != 0 || h.signalled != 1 {
		t.Errorf("force, leaving them: exit %d %s", code, errOut.String())
	}
}

func TestManualCodexQueue(t *testing.T) {
	for _, mode := range []string{"ok", "tab still open", "tab unknown", "long report", "user item", "failed", "changed", "force", "claude", "claude todos", "claude stale busy", "claude todos changed", "claude missing notice", "claude missing answer", "claude wrong envelope", "claude later request", "claude at signal", "claude busy at signal", "claude inbox at signal", "accepted", "wrong", "echo", "partial", "wrong marker", "stale marker", "missing", "missing required", "new child rollout", "child start", "second copy", "at signal"} {
		t.Run(mode, func(t *testing.T) {
			codexHomeFor(t)
			codexRollout(t, "06-48-00", map[string]any{"id": cxMain}, time.Now())
			codexRollout(t, "06-49-00", map[string]any{"id": cxSub}, time.Now())
			h := newHandoverFixture(t)
			h.stubNotices(t, nil)
			switch mode {
			case "claude stale busy":
				send := SendCloseNotice
				SendCloseNotice = func(pid int, f SessionFile, text string) error {
					if err := send(pid, f, text); err != nil {
						return err
					}
					h.setStatus("busy", time.Now().Add(-time.Minute))
					h.endTurn(t, time.Now().Add(time.Second))
					return nil
				}
			case "claude missing notice", "claude missing answer", "claude wrong envelope", "claude later request":
				SendCloseNotice = func(pid int, f SessionFile, text string) error {
					if mode == "claude missing notice" {
						return nil
					}
					if mode == "claude wrong envelope" {
						h.say("user", text)
					} else {
						h.say("user", "<cross-session-message from-name=\"ccs close\">\n"+CloseNote+text+"\n</cross-session-message>")
					}
					if mode != "claude missing answer" {
						h.say("assistant", "No more work.")
					}
					if mode == "claude later request" {
						h.say("user", "Please check this too.")
					}
					h.setStatus("idle", time.Now().Add(time.Second))
					return nil
				}
			}
			name, id, signals := "worker", h.id, &h.signalled
			if !strings.HasPrefix(mode, "claude") {
				name, id = "cx", cxGuard
				_, signals = codexChild(t, h)
				codexRollout(t, "06-50-00", map[string]any{"id": id, "source": "cli", "timestamp": "2026-12-17T06:50:00Z"}, time.Now())
				if !strings.HasPrefix(mode, "missing") && mode != "force" {
					f, err := os.OpenFile(transcript.CodexRollout(id), os.O_APPEND|os.O_WRONLY, 0600)
					if err != nil {
						t.Fatal(err)
					}
					report := "Parser reviewed."
					if mode == "long report" {
						report += strings.Repeat("長", 1501) + " Outstanding work at the end."
					}
					_, err = fmt.Fprintln(f, `{"timestamp":"2026-12-17T06:50:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Review parser"}]}}
{"timestamp":"2026-12-17T06:50:02Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"`+report+`"}]}}`)
					f.Close()
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			oldLive, oldPs, oldQueue := LiveCodexSessions, proc.PsAll, CodexQueue
			t.Cleanup(func() { LiveCodexSessions, proc.PsAll, CodexQueue = oldLive, oldPs, oldQueue })
			start, childStart := "first", "original"
			var copies []int
			LiveCodexSessions = func() map[string]LiveSession {
				live := map[string]LiveSession{}
				for k, v := range oldLive() {
					if k == cxGuard {
						v.Start, v.Copies = childStart, copies
					}
					live[k] = v
				}
				live[cxMain] = LiveSession{PID: 987654, Codex: true, Start: start}
				return live
			}
			proc.PsAll = func() (string, error) {
				ps, _ := oldPs()
				return ps + fmt.Sprintf("\n987654 ttys002 /bin/codex --add-dir %s do it\n", filepath.Join(state.LaunchDir(), "guide")), nil
			}
			if err := SetParents([]ParentRec{{Child: name, ChildID: id, Parent: "guide", ParentID: cxMain, ParentKind: "codex"}}); err != nil {
				t.Fatal(err)
			}
			var sent []string
			var stale string
			CodexQueue = func(thread, body string) error {
				if thread != cxMain || !strings.Contains(body, "Agent data") || len(sent) == 0 && *signals != 0 {
					t.Fatalf("unexpected queue %s %s", thread, body)
				}
				sent = append(sent, body)
				if mode == "stale marker" {
					if stale == "" {
						stale = body
						return errors.New("queue outcome unknown")
					}
					if stale == body {
						t.Fatal("retry reused the previous receipt marker")
					}
					return nil
				}
				if mode == "failed" {
					return errors.New("offline")
				}
				resume := func() {
					codexRollout(t, "06-52-00", map[string]any{"id": id, "source": "cli", "timestamp": "2026-12-17T06:52:00Z"}, time.Now())
					appendReceipt(t, id, "user_message", "new work")
				}
				switch mode {
				case "changed":
					start = "second"
				case "new child rollout":
					resume()
				case "child start":
					childStart = "resumed"
				case "second copy":
					copies = []int{9876543}
				case "claude at signal", "claude busy at signal", "claude inbox at signal":
					oldTTY, oldInbox := proc.TTYOf, CheckInbox
					t.Cleanup(func() { proc.TTYOf, CheckInbox = oldTTY, oldInbox })
					proc.TTYOf = func(pid int) string {
						if pid == h.pid {
							switch mode {
							case "claude at signal":
								h.say("user", "Keep going")
							case "claude busy at signal":
								h.setStatus("busy", time.Now().Add(2*time.Second))
							case "claude inbox at signal":
								CheckInbox = func(string) error { return errors.New("new work") }
							}
						}
						return oldTTY(pid)
					}
				case "at signal":
					oldTTY := proc.TTYOf
					t.Cleanup(func() { proc.TTYOf = oldTTY })
					proc.TTYOf = func(pid int) string {
						if pid != 987654 {
							resume()
						}
						return oldTTY(pid)
					}
				}
				if mode != "accepted" {
					kind := "user_message"
					if mode == "echo" {
						kind = "agent_message"
					}
					if mode == "wrong" {
						thread = cxSub
					}
					if mode == "wrong marker" {
						prefix, rest, ok := strings.Cut(body, "\nReceipt ")
						_, payload, found := strings.Cut(rest, "\n")
						if !ok || !found {
							t.Fatal("missing receipt marker")
						}
						body = prefix + "\nReceipt unrelated\n" + payload
					}
					if mode == "partial" {
						body += " extra"
					}
					if mode == "user item" {
						kind = "response_item"
					}
					appendReceipt(t, thread, kind, body)
				}
				return nil
			}
			addTodo(t, name, "finish parser")
			if err := SetParents([]ParentRec{{Child: "helper", Parent: name, ParentID: id}}); err != nil {
				t.Fatal(err)
			}
			if mode == "stale marker" {
				// The first delivery arrives late, before the retry takes its snapshot.
				if _, err := Close(name, CloseOpts{ID: id, Timeout: time.Second, Todos: TodosMove}); err == nil || stale == "" || *signals != 0 {
					t.Fatal("expected uncertain first delivery")
				}
				appendReceipt(t, cxMain, "user_message", stale)
				sent = nil
			}
			uncertainTab := mode == "tab still open" || mode == "tab unknown"
			if uncertainTab {
				oldWait, oldClose := TabGoneWait, CloseTab
				t.Cleanup(func() { TabGoneWait, CloseTab = oldWait, oldClose })
				TabGoneWait = 0
				CloseTab = func(tab Tab) TabClose {
					previous := proc.PsAll
					proc.PsAll = func() (string, error) {
						proc.PsAll = previous // allow the parent check after tab cleanup
						if mode == "tab unknown" {
							return "", errors.New("listing failed")
						}
						return " 98 " + strings.TrimPrefix(tab.TTY, "/dev/") + " -zsh\n", nil
					}
					return TabNotFound
				}
			}
			if mode == "claude todos" || mode == "claude todos changed" {
				o := CloseOpts{ID: id, Timeout: time.Minute, RequireParent: true}
				_, err := Close(name, o)
				var held *OpenTodosError
				if !errors.As(err, &held) {
					t.Fatal(err)
				}
				sent = nil
				o = o.WithOpenTodos(held)
				o.SkipTurn, o.Todos = true, TodosMove
				if mode == "claude todos changed" {
					h.say("user", "One more task")
					if _, err := Close(name, o); err == nil || *signals != 0 || len(sent) != 0 || len(h.moves) != 0 || len(openTodos(name, id)) != 1 {
						t.Fatalf("closed after fresh input while answering todos: %v", err)
					}
					return
				}
				changed := *held
				changed.parentID = "different"
				if _, err := Close(name, o.WithOpenTodos(&changed)); err == nil || *signals != 0 || len(sent) != 0 {
					t.Fatal("accepted changed parent")
				}
				if _, err := Close(name, o); err != nil || *signals != 1 || len(sent) != 2 || !strings.Contains(sent[0], "Handed over to lead.") {
					t.Fatalf("resume: %v %v", err, sent)
				}
				return
			}
			oldLog := state.ActivityLogPath
			state.ActivityLogPath = filepath.Join(t.TempDir(), "activity.log")
			t.Cleanup(func() { state.ActivityLogPath = oldLog })
			msg, err := Close(name, CloseOpts{ID: id, Timeout: time.Second, RequireParent: mode == "ok" || mode == "missing required" || uncertainTab, Force: mode == "force", Todos: TodosMove})
			if mode == "ok" || mode == "accepted" {
				log, _ := os.ReadFile(state.ActivityLogPath)
				if strings.Contains(string(log), "stopping it at once") || strings.Contains(string(log), "handover message seen: false") || (mode == "ok") != strings.Contains(string(log), "recorded in parent rollout") {
					t.Errorf("misleading handover status: %s", log)
				}
				if len(sent) == 0 || !strings.Contains(sent[0], "Receipt deadline") || !strings.Contains(sent[0], "may still be running") {
					t.Errorf("late handover missing deadline and outcome: %v", sent)
				}
				if mode == "ok" && (len(sent) != 2 || !strings.Contains(sent[1], "recorded in your session") || strings.Contains(sent[1], "(notice )")) {
					t.Errorf("missing confirmed receipt or empty notice: %v", sent)
				}
			}
			if uncertainTab && (!strings.Contains(msg, "could not confirm") || !strings.Contains(msg, "/dev/ttys050") || LoadParents().Parents["helper"].ParentID != cxMain || len(openTodos(name, id)) != 0) {
				t.Errorf("missing warning or handover: %q %v", msg, err)
			}
			switch mode {
			case "claude missing notice", "claude missing answer", "claude wrong envelope", "claude later request", "claude at signal", "claude busy at signal", "claude inbox at signal":
				queued := 0
				if strings.HasSuffix(mode, "at signal") {
					queued = 1
				}
				if err == nil || *signals != 0 || len(sent) != queued || len(h.moves) != 0 || len(openTodos(name, id)) != 1 || LoadParents().Parents["helper"].ParentID != id {
					t.Fatalf("unsafe Claude close: %v signals=%d queued=%d transferred=%v", err, *signals, len(sent), h.moves)
				}
			case "missing", "missing required":
				if err == nil || !strings.Contains(err.Error(), "missing assistant report") || *signals != 0 || len(sent) != 0 || len(h.moves) != 0 || len(openTodos(name, id)) != 1 || len(openTodos("guide", cxMain)) != 0 || LoadParents().Parents["helper"].ParentID != id {
					t.Fatalf("unsafe close without report: %v %v", err, sent)
				}
			case "failed", "changed", "accepted", "wrong", "echo", "partial", "wrong marker", "stale marker", "new child rollout", "child start", "second copy", "at signal":
				if err == nil || *signals != 0 || len(h.moves) != 0 || len(openTodos(name, id)) != 1 || len(sent) != 1 || LoadParents().Parents["helper"].ParentID != id || len(openTodos("guide", cxMain)) != 0 {
					t.Fatalf("unsafe close: %v %v", err, sent)
				}
			case "force":
				if err != nil || *signals != 1 || len(sent) != 0 || len(h.moves) != 0 {
					t.Fatalf("force: %v %v", err, sent)
				}
			default:
				if err != nil || *signals != 1 || len(sent) != 2 || len(h.moves) != 1 || len(openTodos("guide", cxMain)) != 1 {
					t.Fatalf("handover: %v %v", err, sent)
				}
				if mode == "long report" && !strings.HasSuffix(sent[0], " Outstanding work at the end.") {
					t.Fatal("the queued report omitted remaining work after 1500 characters")
				}
				if mode == "ok" && !strings.Contains(sent[0], "Parser reviewed.") {
					t.Fatal(sent)
				}
				if mode == "claude" && (!strings.Contains(sent[0], "Handed over to lead.") || LoadParents().Parents["helper"].ParentKind != "codex") {
					t.Fatal(sent)
				}
			}
		})
	}
}

func appendReceipt(t *testing.T, id, kind, body string) {
	t.Helper()
	f, err := os.OpenFile(transcript.CodexRollout(id), os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if kind == "response_item" {
		// Current Codex CLI records incoming queue messages this way,
		// without a separate user_message event.
		if err := json.NewEncoder(f).Encode(map[string]any{
			"type": "response_item", "payload": map[string]any{
				"type": "message", "role": "user", "content": []map[string]string{{"type": "input_text", "text": body}},
			},
		}); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := json.NewEncoder(f).Encode(map[string]any{"type": "event_msg", "payload": map[string]string{"type": kind, "message": body}}); err != nil {
		t.Fatal(err)
	}
}

func TestCloseHoldsUnreadInbox(t *testing.T) {
	h := newHandoverFixture(t)
	h.stubNotices(t, nil)
	_, signals := codexChild(t, h)
	old := CheckInbox
	t.Cleanup(func() { CheckInbox = old })
	unread := errors.New("unread message")
	CheckInbox = func(id string) error {
		if id == cxGuard {
			return unread
		}
		return nil
	}
	if _, err := Close("cx", CloseOpts{Todos: TodosLeave}); !errors.Is(err, unread) || *signals != 0 {
		t.Fatalf("close: %v signals %d", err, *signals)
	}
}

func TestHandoverReceiptRequiresExactUserInput(t *testing.T) {
	const message = "Receipt unique\nreport"
	const item = `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Receipt unique\nreport"}]}}`
	if !handoverReceipt([]byte(item), message) {
		t.Fatal("missing the exact incoming item")
	}
	for name, line := range map[string]string{
		"assistant":      strings.Replace(item, `"user"`, `"assistant"`, 1),
		"developer":      strings.Replace(item, `"user"`, `"developer"`, 1),
		"output":         strings.Replace(item, "input_text", "output_text", 1),
		"tool":           strings.Replace(item, `"message"`, `"function_call_output"`, 1),
		"wrong envelope": strings.Replace(item, "response_item", "event_msg", 1),
		"other receipt":  strings.Replace(item, "unique", "other", 1),
		"quote":          strings.Replace(item, "Receipt", "> Receipt", 1),
		"extra text":     strings.Replace(item, "report", "report ", 1),
		"another part":   strings.Replace(item, "]", `,{"type":"input_text","text":"more"}]`, 1),
		"incomplete":     item[:len(item)-1],
	} {
		if handoverReceipt([]byte(line), message) {
			t.Errorf("%s counted as a receipt", name)
		}
	}
}

func TestCloseReportsTransferFailures(t *testing.T) {
	for _, mode := range []string{"partial", "full", "claim", "children"} {
		t.Run(mode, func(t *testing.T) {
			h := newHandoverFixture(t)
			h.stubNotices(t, nil)
			addTodo(t, "worker", "check the tests")
			addTodo(t, "worker", "check the release")
			wantMoved := 2
			warning := "claim store busy"
			if mode == "children" {
				warning = "could not move child sessions"
				oldPath := ParentsPath
				t.Cleanup(func() { ParentsPath = oldPath })
				bad := t.TempDir()
				MoveClaims = func(string, string) ([]string, error) {
					ParentsPath = func() string { return bad }
					return nil, nil
				}
			} else if mode == "claim" {
				MoveClaims = func(string, string) ([]string, error) { return nil, errors.New(warning) }
			} else {
				wantMoved = 0
				if mode == "partial" {
					wantMoved = 1
				}
				warning = "todos list is full"
				addTodo(t, "lead", "read the summary")
				if err := WithLists(func(lf *ListsFile) bool {
					l := lf.Sessions["lead"].List(DefaultList)
					for len(l.Items) < listItemsMax-wantMoved {
						l.Items = append(l.Items, Item{ID: l.Next, Created: time.Now(), Text: "existing work"})
						l.Next++
					}
					return true
				}); err != nil {
					t.Fatal(err)
				}
			}
			msg, err := Close("worker", CloseOpts{Timeout: time.Minute, Todos: TodosMove, SkipTurn: true})
			if err != nil || h.signalled != 1 {
				t.Fatalf("expected one successful stop: %v %d", err, h.signalled)
			}
			left := openTodos("worker", h.id)
			if len(left) != 2-wantMoved {
				t.Fatalf("wrong remaining todos: %+v", left)
			}
			if wantMoved < 2 && len(openTodos("lead", "id-lead")) != listItemsMax {
				t.Error("lost parent items")
			}
			for _, out := range []string{msg, strings.Join(h.notices[h.leadPID], " ")} {
				if !strings.Contains(out, warning) || strings.Contains(out, "left on its list, as asked") || strings.Contains(out, "left open on its own list, as the user asked") {
					t.Errorf("incorrect summary: %s", out)
				}
				for _, item := range left {
					if !strings.Contains(out, item.Text) {
						t.Errorf("missing remaining todo %q in %s", item.Text, out)
					}
				}
			}
		})
	}
}

// A failed write after building the copies must not report them as moved.
func TestTodoMoveSaveFailure(t *testing.T) {
	h := newHandoverFixture(t)
	addTodo(t, "worker", "check release")
	old := ListsPath
	t.Cleanup(func() { ListsPath = old })
	target := t.TempDir()
	first := true
	ListsPath = func() string {
		if first {
			first = false
			return target
		} // the write path is a directory
		return old()
	}
	got, err := MoveOpenTodos("worker", h.id, HandoverParent{Name: "lead", ID: "id-lead"})
	if err == nil || len(got) != 0 || len(openTodos("worker", h.id)) != 1 || len(openTodos("lead", "id-lead")) != 0 {
		t.Errorf("uncommitted transfer: %v %v", got, err)
	}
}

func TestLossCloseUnreadable(t *testing.T) {
	h := newHandoverFixture(t)
	h.stubNotices(t, nil)
	addTodo(t, "worker", "finish")
	if err := os.WriteFile(ListsPath(), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Close("worker", CloseOpts{Force: true}); err == nil || !strings.Contains(err.Error(), TodosLeave) || h.signalled != 0 {
		t.Fatal("unsafe close", err)
	}
	if _, err := Close("worker", CloseOpts{Force: true, Todos: TodosLeave}); err != nil || h.signalled != 1 {
		t.Fatal("cannot leave", err)
	}
}
