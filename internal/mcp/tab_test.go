package mcp

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
)

// waitingAt is a scan with session s-1 in the given status since at.
func waitingAt(status string, at time.Time) map[string]sessions.LiveSession {
	return map[string]sessions.LiveSession{"s-1": {PID: 42, Stat: sessions.SessionStat{Status: status, Since: at}}}
}

// Claude Code shows the menu in its tab too and doesn't stop the hook when
// it's answered there: ccs drops its copy on the next scan that shows the
// session no longer waiting on it, with no decision, and logs why.
func TestHeldPromptAnsweredInItsTab(t *testing.T) {
	since := time.Now() // the prompt's own wait, stamped as it arrives
	for _, c := range []struct {
		name  string
		after map[string]sessions.LiveSession
		scans int
	}{
		{"busy", waitingAt("busy", time.Now()), 1},
		{"idle", waitingAt("idle", time.Now()), 1},
		{"a new wait", waitingAt("waiting", since.Add(time.Second)), 1},
		{"the session gone", map[string]sessions.LiveSession{}, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			stubPID(t, c.name != "the session gone") // its claude exited
			h := tuiHolder(t, focusedNow(), time.Minute)
			out := runHook(t, askHook)
			p := waitList(t, h)[0]
			h.Reconcile(waitingAt("waiting", since)) // first seen waiting
			if len(h.List()) != 1 {
				t.Fatal("still waiting: kept")
			}
			for range c.scans {
				h.Reconcile(c.after)
			}
			if len(h.List()) != 0 {
				t.Fatal("dropped from ccs at once")
			}
			if got := hookOutput(t, out); got != "" {
				t.Errorf("the hook prints nothing: %q", got)
			}
			if _, err := h.Answer(p.ID, "answer", map[int][]string{0: {"Red"}}, nil, nil); err == nil {
				t.Error("an answer after that is refused")
			}
			if !strings.Contains(activityLog(t), "answered in its tab") && c.name != "the session gone" {
				t.Error("logged as answered in its tab")
			}
		})
	}
}

// A session that hasn't shown waiting yet (its status is written a moment
// after the hook starts) isn't taken as answered within tabGrace.
func TestHeldPromptBeforeItsSessionWaits(t *testing.T) {
	h := tuiHolder(t, focusedNow(), time.Minute)
	runHook(t, askHook)
	waitList(t, h)
	h.Reconcile(waitingAt("busy", time.Now()))
	if len(h.List()) != 1 {
		t.Error("busy before it was ever seen waiting, within the grace: kept")
	}
	h.Reconcile(waitingAt("", time.Time{}))
	if len(h.List()) != 1 {
		t.Error("an unread status changes nothing")
	}
}

// Just before an answer is sent, the session is checked again: one its tab
// settled since is refused, and nothing reaches the hook.
func TestAnswerAfterTheTabAnswered(t *testing.T) {
	h := tuiHolder(t, focusedNow(), time.Minute)
	out := runHook(t, askHook)
	p := waitList(t, h)[0]
	since := time.Now() // the prompt's own wait, stamped as it arrives
	h.Reconcile(waitingAt("waiting", since))
	old := liveSessions
	liveSessions = func() map[string]sessions.LiveSession { return waitingAt("busy", time.Now()) }
	t.Cleanup(func() { liveSessions = old })
	if _, err := h.Answer(p.ID, "answer", map[int][]string{0: {"Red"}}, nil, nil); err == nil || !strings.Contains(err.Error(), "answered in its tab already") {
		t.Fatalf("refused: %v", err)
	}
	if got := hookOutput(t, out); got != "" {
		t.Errorf("the hook prints nothing: %q", got)
	}
}

// An answer already taken from the book (being delivered) isn't dropped by
// a scan that comes in between: it reaches the hook.
func TestReconcileSparesAnAnswerOnItsWay(t *testing.T) {
	h := tuiHolder(t, focusedNow(), time.Minute)
	out := runHook(t, askHook)
	p := waitList(t, h)[0]
	since := time.Now() // the prompt's own wait, stamped as it arrives
	h.Reconcile(waitingAt("waiting", since))
	hp := h.book.take(p.ID) // what an answer does before it's sent
	h.Reconcile(waitingAt("busy", time.Now()))
	hp.reply <- hookReply{Behavior: "allow", Answers: map[string]string{"Which colour?": "Red"}}
	if d := decisionOf(t, hookOutput(t, out)); d["behavior"] != "allow" {
		t.Errorf("the answer went through: %v", d)
	}
}

// ccs serve's holder does the same: its loop drops a prompt answered in its
// tab, and the page refuses an answer to it.
func TestServeDropsAPromptAnsweredInItsTab(t *testing.T) {
	old := reconcilePeriod
	reconcilePeriod = 10 * time.Millisecond
	t.Cleanup(func() { reconcilePeriod = old })
	s := hookServer(t, time.Minute) // liveSessions: s-1 waiting
	out := runHook(t, askHook)
	p := waitHeld(t, s)
	for deadline := time.Now().Add(3 * time.Second); p.waitAt.Load() == 0; {
		if time.Now().After(deadline) {
			t.Fatal("no scan saw the session waiting")
		}
		time.Sleep(time.Millisecond)
	}
	hookLive.Store(liveFn(func() map[string]sessions.LiveSession { return waitingAt("idle", time.Now()) }))
	for range 200 {
		if len(s.hold.List()) == 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(s.hold.List()) != 0 {
		t.Fatal("ccs serve dropped it")
	}
	if got := hookOutput(t, out); got != "" {
		t.Errorf("the hook prints nothing: %q", got)
	}
	w := postAct(t, s, url.Values{"action": {"prompt"}, "choice": {"answer"}, "prompt": {p.id}, "id": {"s-1"}, "name": {"worker"}, "q0": {"Red"}, "confirm": {"yes"}})
	if w.Code != http.StatusConflict {
		t.Errorf("an answer after that: %d", w.Code)
	}
}

// stubPID makes every recorded claude pid alive or exited.
func stubPID(t *testing.T, alive bool) {
	t.Helper()
	old := pidAlive
	pidAlive = func(int) bool { return alive }
	t.Cleanup(func() { pidAlive = old })
}

// The measured sequence (Claude Code 2.1.328, two tool calls made together):
// prompt 1 waits; answered in its tab, the status goes busy for about a
// second, then prompt 2 waits with a newer statusUpdatedAt and its own hook.
// Prompt 1's copy goes on the newer wait, even if the scan never caught
// the busy in between; prompt 2's copy, arriving while the file still
// shows prompt 1's older wait, isn't bound to it and so isn't dropped.
func TestParallelPromptsAreAskedOneAtATime(t *testing.T) {
	stubPID(t, true)
	h := tuiHolder(t, focusedNow(), time.Minute)
	runHook(t, askHook)
	p1 := waitList(t, h)[0]
	w1 := time.Now()
	h.Reconcile(waitingAt("waiting", w1))
	if len(h.List()) != 1 {
		t.Fatal("prompt 1 is held while its session waits on it")
	}
	time.Sleep(3 * time.Second) // so prompt 2 arrives well after prompt 1's wait
	out2 := runHook(t, askHook)
	var p2 HeldPrompt
	for range 500 {
		for _, q := range h.List() {
			if q.ID != p1.ID {
				p2 = q
			}
		}
		if p2.ID != "" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if p2.ID == "" {
		t.Fatal("prompt 2 is held")
	}
	// The file hasn't caught up: it still shows prompt 1's wait.
	h.Reconcile(waitingAt("waiting", w1))
	if len(h.List()) != 2 {
		t.Fatalf("an older wait on show drops nothing: %v", h.List())
	}
	// Then prompt 2's own, newer wait: prompt 1 was answered in its tab.
	w2 := time.Now()
	h.Reconcile(waitingAt("waiting", w2))
	if l := h.List(); len(l) != 1 || l[0].ID != p2.ID {
		t.Fatalf("prompt 1 dropped, prompt 2 kept: %v", l)
	}
	h.Reconcile(waitingAt("waiting", w2))
	if len(h.List()) != 1 {
		t.Fatal("its own wait, seen again, keeps prompt 2")
	}
	h.Reconcile(waitingAt("busy", time.Now()))
	if len(h.List()) != 0 {
		t.Fatal("prompt 2 answered in its tab: dropped")
	}
	if got := hookOutput(t, out2); got != "" {
		t.Errorf("the hook prints nothing: %q", got)
	}
}

// A missing or unreadable session file is unknown: the copy stays as long
// as the session's claude process lives, however many scans miss it.
func TestAMissingSessionFileKeepsTheCopy(t *testing.T) {
	stubPID(t, true)
	h := tuiHolder(t, focusedNow(), time.Minute)
	runHook(t, askHook)
	waitList(t, h)
	h.Reconcile(waitingAt("waiting", time.Now()))
	for range 5 {
		h.Reconcile(map[string]sessions.LiveSession{})
	}
	if len(h.List()) != 1 {
		t.Fatal("unreadable while its claude lives: kept")
	}
	stubPID(t, false)
	h.Reconcile(map[string]sessions.LiveSession{})
	if len(h.List()) != 0 {
		t.Fatal("its claude exited: dropped")
	}
}

// A prompt never seen in a scan (no pid known) is kept: nothing says it ended.
func TestAPromptNeverSeenIsKept(t *testing.T) {
	stubPID(t, false)
	h := tuiHolder(t, focusedNow(), time.Minute)
	runHook(t, askHook)
	waitList(t, h)
	for range 3 {
		h.Reconcile(map[string]sessions.LiveSession{})
	}
	if len(h.List()) != 1 {
		t.Fatal("no pid known: kept")
	}
}

// A drop and a release (or the wait running out) at once: the handler
// wakes on the drop rather than waiting for ever for a reply, and the hook
// gets no decision at once. Run under -race.
func TestDropRacesRelease(t *testing.T) {
	stubPID(t, true)
	for range 20 {
		h := tuiHolder(t, focusedNow(), time.Minute)
		out := runHook(t, askHook)
		waitList(t, h)
		h.Reconcile(waitingAt("waiting", time.Now()))
		done := make(chan struct{})
		go func() { h.Reconcile(waitingAt("busy", time.Now())); close(done) }()
		h.ReleaseAll("racing")
		<-done
		select {
		case got := <-out:
			if got != "" {
				t.Fatalf("no decision: %q", got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the handler hung after a drop raced a release")
		}
		h.Close("done")
	}
}

// A tab answer between the first check and the send: the check made just
// after the prompt is taken refuses it, and the hook gets no decision.
func TestTabAnswerAtTheSameMoment(t *testing.T) {
	stubPID(t, true)
	h := tuiHolder(t, focusedNow(), time.Minute)
	out := runHook(t, askHook)
	p := waitList(t, h)[0]
	h.Reconcile(waitingAt("waiting", time.Now()))
	calls := 0
	old := liveSessions
	liveSessions = func() map[string]sessions.LiveSession {
		calls++
		if calls == 1 {
			return waitingAt("waiting", time.Now().Add(-time.Second)) // the first check: still waiting
		}
		return waitingAt("busy", time.Now()) // the tab answered in between
	}
	t.Cleanup(func() { liveSessions = old })
	if _, err := h.Answer(p.ID, "answer", map[int][]string{0: {"Red"}}, nil, nil); err == nil || !strings.Contains(err.Error(), "answered in its tab already") {
		t.Fatalf("refused at the last check: %v", err)
	}
	if got := hookOutput(t, out); got != "" {
		t.Errorf("the hook prints nothing: %q", got)
	}
}

// A session missing from a scan keeps its copy while its claude process
// runs, but a pid now running another process (a different start time:
// recycled) counts as the session having ended.
func TestARecycledPIDEndsTheCopy(t *testing.T) {
	stubPID(t, true)
	old := procStart
	start := time.Unix(1000, 0)
	procStart = func(int) (time.Time, bool) { return start, true }
	t.Cleanup(func() { procStart = old })
	h := tuiHolder(t, focusedNow(), time.Minute)
	out := runHook(t, askHook)
	waitList(t, h)
	h.Reconcile(waitingAt("waiting", time.Now()))  // records pid 42 started at 1000
	h.Reconcile(map[string]sessions.LiveSession{}) // the file unreadable: unknown, kept
	if len(h.book.list("")) != 1 {
		t.Fatal("an unknown session with its process still running keeps the copy")
	}
	start = time.Unix(2000, 0) // pid 42 is now some other process
	h.Reconcile(map[string]sessions.LiveSession{})
	if len(h.book.list("")) != 0 {
		t.Fatal("a recycled pid ends the session")
	}
	select {
	case got := <-out:
		if got != "" {
			t.Fatalf("no decision: %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the hook was never let go")
	}
	h.Close("done")
}

// The waitSlack edges: a new copy arriving within 2s after its
// predecessor's wait was stamped mustn't bind to that wait (it would then
// be "answered" by its own wait and dropped); it binds to its own newer one.
func TestASecondCopyNeverBindsToItsPredecessorsWait(t *testing.T) {
	stubPID(t, true)
	for _, gap := range []time.Duration{0, time.Second, 2 * time.Second} {
		h := tuiHolder(t, focusedNow(), time.Minute)
		first := runHook(t, askHook)
		waitList(t, h)
		w1 := time.Now()
		h.Reconcile(waitingAt("waiting", w1)) // the first copy binds to w1
		// The first is answered in its tab; the second arrives gap after w1
		// while the file still shows w1.
		h.Reconcile(waitingAt("busy", w1.Add(gap/2)))
		<-first
		time.Sleep(gap)
		second := runHook(t, askHook)
		for len(h.book.list("")) == 0 {
			time.Sleep(5 * time.Millisecond)
		}
		h.Reconcile(waitingAt("waiting", w1)) // the stale wait
		if len(h.book.list("")) != 1 {
			t.Fatalf("gap %s: the second copy took its predecessor's wait", gap)
		}
		w2 := time.Now().Add(100 * time.Millisecond)
		h.Reconcile(waitingAt("waiting", w2)) // its own wait: binds, kept
		if len(h.book.list("")) != 1 {
			t.Fatalf("gap %s: the second copy was dropped on its own wait", gap)
		}
		h.Reconcile(waitingAt("busy", w2.Add(time.Second))) // answered in its tab
		if got := <-second; got != "" || len(h.book.list("")) != 0 {
			t.Fatalf("gap %s: %q", gap, got)
		}
		h.Close("done")
	}
}

// A timeout and a drop at the same moment: whichever wins, the hook gets no
// decision and nothing hangs (run with -race -count=3).
func TestTimeoutRacesDrop(t *testing.T) {
	stubPID(t, true)
	for range 20 {
		h := tuiHolder(t, focusedNow(), 30*time.Millisecond)
		out := runHook(t, askHook)
		waitList(t, h)
		h.Reconcile(waitingAt("waiting", time.Now()))
		time.Sleep(25 * time.Millisecond)
		h.Reconcile(waitingAt("busy", time.Now()))
		select {
		case got := <-out:
			if got != "" {
				t.Fatalf("no decision: %q", got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the handler hung after a drop raced the timeout")
		}
		h.Close("done")
	}
}

// A prompt arrives about 25ms after its session stamps the wait, and its
// hook sends that stamp, so it's bound at once. The live tick's scan was
// read a moment before, while the session was still busy on the call that
// asks, and lands after the prompt registered: that older status isn't an
// answer. Only a status stamped after the wait ends it.
func TestAScanFromBeforeItsWaitDoesntDropABoundPrompt(t *testing.T) {
	stubPID(t, true)
	wait := time.Now().Add(-25 * time.Millisecond)
	stubOwnFile(t, "waiting", wait)
	h := tuiHolder(t, focusedNow(), time.Minute)
	out := runHook(t, askHook)
	waitList(t, h)
	if got := h.book.list("")[0].waitAt.Load(); got != wait.UnixMilli() {
		t.Fatalf("bound to its hook's wait: %d, want %d", got, wait.UnixMilli())
	}
	h.Reconcile(waitingAt("busy", wait.Add(-3*time.Second))) // read before the wait
	h.Reconcile(waitingAt("idle", wait.Add(-time.Millisecond)))
	if len(h.List()) != 1 {
		t.Fatal("a status from before its wait dropped it")
	}
	h.Reconcile(waitingAt("waiting", wait)) // still on that very wait
	if len(h.List()) != 1 {
		t.Fatal("its own wait on show dropped it")
	}
	h.Reconcile(waitingAt("busy", wait.Add(time.Second))) // answered in its tab
	if len(h.List()) != 0 {
		t.Fatal("a status after its wait drops it")
	}
	if got := hookOutput(t, out); got != "" {
		t.Errorf("the hook prints nothing: %q", got)
	}
}

// The same after an update's restart: the hook dials the new holder with
// its wait, and a first scan read before that wait doesn't drop it.
func TestAReheldPromptSurvivesAScanFromBeforeItsWait(t *testing.T) {
	stubPID(t, true)
	wait := time.Now().Add(-25 * time.Millisecond)
	stubOwnFile(t, "waiting", wait)
	out := handedOff(t)
	b := tuiHolder(t, focusedNow(), time.Minute)
	waitList(t, b)
	if got := b.book.list("")[0].waitAt.Load(); got != wait.UnixMilli() {
		t.Fatalf("held again on its own wait: %d, want %d", got, wait.UnixMilli())
	}
	b.Reconcile(waitingAt("busy", wait.Add(-3*time.Second)))
	b.Reconcile(waitingAt("waiting", wait))
	if len(b.List()) != 1 {
		t.Fatal("dropped while its wait is still on show")
	}
	answerBlue(t, b, out)
}

func TestPhoneTabAnswerAtTheSameMoment(t *testing.T) {
	stubPID(t, true)
	s, _ := testServer(t, true, nil)
	p := &heldPrompt{id: "test", at: time.Now(), reply: make(chan hookReply, 1), drop: make(chan struct{})}
	if err := json.Unmarshal([]byte(askHook), &p.req); err != nil {
		t.Fatal(err)
	}
	s.prompts.add(p)
	since := time.Now()
	s.hold.Reconcile(waitingAt("waiting", since))
	calls := 0
	old := liveSessions
	t.Cleanup(func() { liveSessions = old })
	liveSessions = func() map[string]sessions.LiveSession {
		calls++
		if calls == 1 {
			return waitingAt("waiting", since)
		}
		return waitingAt("busy", time.Now())
	}
	w := postAct(t, s, url.Values{"action": {"prompt"}, "choice": {"answer"}, "prompt": {p.id}, "id": {"s-1"}, "name": {"worker"}, "q0": {"Red"}, "confirm": {"yes"}})
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "answered in its tab already") {
		t.Errorf("ignored tab answer, HTTP %d, checks %d", w.Code, calls)
	}
	select {
	case <-p.reply:
		t.Error("sent second answer")
	case <-p.drop:
	default:
		t.Error("hook left waiting")
	}
	if !s.answeredAt("s-1", "").IsZero() {
		t.Error("recorded a phone answer to a different wait")
	}
}

func TestServeStopReconcile(t *testing.T) {
	s, _ := testServer(t, true, nil)
	p := &heldPrompt{id: "in flight", at: time.Now(), reply: make(chan hookReply, 1), drop: make(chan struct{})}
	if err := json.Unmarshal([]byte(askHook), &p.req); err != nil {
		t.Fatal(err)
	}
	s.prompts.add(p)
	prev, period := liveSessions, reconcilePeriod
	entered, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	liveSessions = func() map[string]sessions.LiveSession {
		once.Do(func() { close(entered) })
		<-resume
		return waitingAt("waiting", time.Now())
	}
	reconcilePeriod = time.Millisecond
	t.Cleanup(func() { liveSessions, reconcilePeriod = prev, period })
	stop, err := s.listenHooks()
	if err != nil {
		t.Fatal(err)
	}
	release := s.hold.release()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		close(resume)
		stop()
		t.Fatal("no scan")
	}
	done := make(chan struct{})
	go func() { stop(); close(done) }()
	// Release the hooks promptly, even during a slow scan. Wait for
	// that scan to stop using the old holder before returning.
	select {
	case <-release:
	case <-time.After(3 * time.Second):
		close(resume)
		<-done
		t.Fatal("handoff blocked on scan")
	}
	select {
	case <-done:
		t.Error("returned with a scan running")
	case <-time.After(25 * time.Millisecond):
	}
	close(resume)
	<-done
	if p.waitAt.Load() != 0 {
		t.Error("applied the old scan after handing over")
	}
}

func TestServeStopIsBoundToOneOwner(t *testing.T) {
	s, _ := testServer(t, true, nil)
	stop, err := s.listenHooks()
	if err != nil {
		t.Fatal(err)
	}
	stop()
	next, err := s.listenHooks()
	if err != nil {
		t.Fatal(err)
	}
	defer next()
	stop()
	if !s.hold.Owns() {
		t.Fatal("old cleanup closed the replacement holder")
	}
}

func TestAnswerAfterSessionEnds(t *testing.T) {
	for _, source := range []string{"phone", "terminal"} {
		for _, mode := range []string{"ended", "ended after take", "replaced", "recycled", "scan missed", "unknown pid"} {
			t.Run(source+"/"+mode, func(t *testing.T) {
				s, _ := testServer(t, true, nil)
				p := &heldPrompt{id: "test", at: time.Now(), reply: make(chan hookReply, 1), drop: make(chan struct{})}
				if err := json.Unmarshal([]byte(askHook), &p.req); err != nil {
					t.Fatal(err)
				}
				s.prompts.add(p)
				old, oldStart := liveSessions, procStart
				t.Cleanup(func() { liveSessions, procStart = old, oldStart })
				start := time.Unix(1000, 0)
				procStart = func(int) (time.Time, bool) { return start, true }
				since := time.Now()
				if mode != "unknown pid" {
					s.hold.Reconcile(waitingAt("waiting", since))
				}
				stubPID(t, mode == "scan missed" || mode == "recycled")
				if mode == "ended after take" {
					pidAlive = func(int) bool { return s.prompts.get(p.id) != nil }
				}
				calls := 0
				liveSessions = func() map[string]sessions.LiveSession {
					calls++
					if mode == "ended after take" && s.prompts.get(p.id) != nil {
						return waitingAt("waiting", since)
					}
					if mode == "replaced" {
						live := waitingAt("waiting", since)
						other := live["s-1"]
						other.PID = 999
						live["s-1"] = other
						return live
					}
					if mode == "recycled" {
						start = time.Unix(2000, 0)
						return waitingAt("waiting", since)
					}
					return nil
				}
				var result string
				var ok bool
				switch source {
				case "phone":
					w := postAct(t, s, url.Values{"action": {"prompt"}, "choice": {"answer"}, "prompt": {p.id}, "id": {"s-1"}, "name": {"worker"}, "q0": {"Red"}, "confirm": {"yes"}})
					ok, result = w.Code == http.StatusOK, w.Body.String()
					if !ok && w.Code != http.StatusConflict {
						t.Errorf("status %d", w.Code)
					}
				case "terminal":
					reply := s.hold.control(controlRequest{Op: "answer", Prompt: p.id, Choice: "answer", Answers: map[string][]string{"q0": {"Red"}}}, "tui")
					ok, result = reply.Error == "", reply.Error
				}
				if mode == "scan missed" || mode == "unknown pid" {
					if !ok || len(p.reply) != 1 {
						t.Fatal("missing scan rejected a live or unknown session")
					}
					return
				}
				if ok || !strings.Contains(result, "session ended") || len(p.reply) != 0 || !s.answeredAt("s-1", "").IsZero() {
					t.Errorf("false answer, success %v, %d scans, %d replies", ok, calls, len(p.reply))
				}
				select {
				case <-p.drop:
				default:
					t.Error("still holding ended prompt")
				}
			})
		}
	}
}
