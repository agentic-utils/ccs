package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
)

type sentNotice struct {
	pid      int
	parentID string
	text     string
}

// childTurnFixture: "kid" (k1, pid 11) launched by "boss" (b1, pid 10),
// both running; kid's transcript is written by the test. Returns the
// transcript path and the notices sent.
func childTurnFixture(t *testing.T) (string, *[]sentNotice) {
	t.Helper()
	dir := t.TempDir()
	oldParents, oldNotices, oldSend, oldSock, oldLive, oldCaller := sessions.ParentsPath, childNoticesPath, sendChildTurn, parentSocket, hookSessions, hookCallerName
	t.Cleanup(func() {
		sessions.ParentsPath, childNoticesPath, sendChildTurn, parentSocket, hookSessions, hookCallerName = oldParents, oldNotices, oldSend, oldSock, oldLive, oldCaller
		os.Remove(github.PREventsPath())
	})
	t.Cleanup(stubOwned(nil))
	sessions.ParentsPath = func() string { return filepath.Join(dir, "launch-parents.json") }
	childNoticesPath = func() string { return filepath.Join(dir, "child-notices.json") }
	hookCallerName = func(string) string { return "" }
	parentSocket = func(int) string { return "/tmp/cc-socks/10.sock" }
	var sent []sentNotice
	sendChildTurn = func(pid int, parentID, text string) error {
		sent = append(sent, sentNotice{pid, parentID, text})
		return nil
	}
	hookSessions = func() map[string]sessions.LiveSession {
		return map[string]sessions.LiveSession{
			"k1": {PID: 11, Stat: sessions.SessionStat{Status: "busy", Name: "kid"}},
			"b1": {PID: 10, Stat: sessions.SessionStat{Status: "idle", Name: "boss"}},
		}
	}
	data, _ := json.Marshal(sessions.ParentsFile{Parents: map[string]sessions.ParentRec{"kid": {Child: "kid", ChildID: "k1", Parent: "boss", ParentID: "b1"}}})
	os.WriteFile(sessions.ParentsPath(), data, 0o600)
	os.Remove(github.PREventsPath())
	return filepath.Join(dir, "k1.jsonl"), &sent
}

func turn(t *testing.T, path string, at time.Time, prompt string, said map[string]any, last ...map[string]any) {
	t.Helper()
	lines := []any{userLine(at, "earlier ask", false), assistantLine(at.Add(time.Second), say("earlier answer")), userLine(at.Add(time.Minute), prompt, false)}
	for _, b := range last {
		lines = append(lines, assistantLine(at.Add(70*time.Second), b))
	}
	lines = append(lines, assistantLine(at.Add(80*time.Second), said))
	writeLines(t, path, lines...)
}

func stop(path string) stopRequest {
	return stopRequest{SessionID: "k1", TranscriptPath: path, Event: "Stop"}
}

// told: childTurn decided to send a notice (delivered or not), not to skip.
func told(e ChildTurnEvent, ok bool) bool { return ok && e.Skipped == "" }

func childEvents(t *testing.T) []ChildTurnEvent {
	t.Helper()
	f, err := os.Open(github.PREventsPath())
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []ChildTurnEvent
	for s := bufio.NewScanner(f); s.Scan(); {
		var e ChildTurnEvent
		if json.Unmarshal(s.Bytes(), &e) == nil && e.Event == "child_turn" {
			out = append(out, e)
		}
	}
	return out
}

func TestChildTurnNotice(t *testing.T) {
	path, sent := childTurnFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	turn(t, path, now.Add(-2*time.Minute), "fix the login test", say("Fixed the flake. Should I also bump the timeout?"))

	stopHook(strings.NewReader(`{"session_id":"k1","transcript_path":"`+path+`","hook_event_name":"Stop"}`), now)
	if len(*sent) != 1 {
		t.Fatalf("one notice: %+v", *sent)
	}
	n := (*sent)[0]
	if n.pid != 10 || n.parentID != "b1" {
		t.Errorf("to boss's pid and id: %+v", n)
	}
	for _, want := range []string{"kid needs the user (its last message asks: Fixed the flake. Should I also bump the timeout?)\n", `last: "Fixed the flake. Should I also bump the timeout?"`} {
		if !strings.Contains(n.text, want) {
			t.Errorf("notice lacks %q:\n%s", want, n.text)
		}
	}
	evs := childEvents(t)
	if len(evs) != 1 || !evs[0].Delivered || evs[0].Parent != "boss" || evs[0].Session != "kid" || evs[0].Bucket != BucketWaitingOnUser {
		t.Errorf("one delivered child_turn event: %+v", evs)
	}

	// The same bucket again within the debounce: nothing. A new bucket: told.
	if e, ok := childTurn(stop(path), now.Add(10*time.Second)); told(e, ok) || !strings.HasPrefix(e.Skipped, "same as the notice") {
		t.Errorf("same bucket within 30s is skipped, and says so: %+v", e)
	}
	turn(t, path, now, "carry on", say("All done."))
	e, ok := childTurn(stop(path), now.Add(20*time.Second))
	if !told(e, ok) || e.Bucket != BucketDone {
		t.Errorf("a new bucket inside the window is told: %v %+v", ok, e)
	}
	turn(t, path, now, "and again", say("All done."))
	if e, ok := childTurn(stop(path), now.Add(80*time.Second)); !told(e, ok) {
		t.Error("past the window the same bucket is told again")
	}

	// stop_hook_active, or another event: nothing at all.
	*sent = nil
	stopHook(strings.NewReader(`{"session_id":"k1","transcript_path":"`+path+`","hook_event_name":"Stop","stop_hook_active":true}`), now.Add(5*time.Minute))
	stopHook(strings.NewReader(`{"session_id":"k1","hook_event_name":"SubagentStop"}`), now.Add(5*time.Minute))
	if len(*sent) != 0 {
		t.Errorf("stop_hook_active and other events send nothing: %+v", *sent)
	}
}

func TestChildTurnSkips(t *testing.T) {
	path, sent := childTurnFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	at := now.Add(-2 * time.Minute)

	// Started only by an automatic ccs notice: not told, so turns don't cascade up the tree.
	turn(t, path, at, strings.Replace(viaCCSMsg, "the user, via ccs", "ccs watch", 1), say("Fixed the failing check."))
	if e, ok := childTurn(stop(path), now); told(e, ok) {
		t.Error("a turn a ccs watch nudge started isn't told")
	}
	turn(t, path, at, "Another Claude session sent a message:\n<cross-session-message from-name=\"ccs hook\">\n[x]\n\nkid2 finished a turn\n</cross-session-message>", say("ok"))
	if e, ok := childTurn(stop(path), now); told(e, ok) {
		t.Error("a turn a child-turn notice started isn't told")
	}

	// Its last action told the parent itself: not told again.
	sendTo := func(to string) map[string]any {
		return map[string]any{"type": "tool_use", "name": "SendMessage", "input": map[string]any{"to": to, "message": "HANDOVER x"}}
	}
	for _, to := range []string{"boss", "boss [be0c4d]", "uds:/tmp/cc-socks/10.sock"} {
		turn(t, path, at, "open the PR", say("Sent."), sendTo(to))
		if e, ok := childTurn(stop(path), now); told(e, ok) {
			t.Errorf("SendMessage to the parent as %q isn't told", to)
		}
	}
	// ccs's own send_message tool counts as SendMessage does.
	for _, tool := range []string{"mcp__ccs__send_message", "mcp__plugin_tools_ccs__send_message"} {
		turn(t, path, at, "open the PR", say("Sent."), map[string]any{"type": "tool_use", "name": tool, "input": map[string]any{"to": "boss", "text": "HANDOVER x"}})
		if e, ok := childTurn(stop(path), now); told(e, ok) {
			t.Errorf("%s to the parent isn't told", tool)
		}
	}
	turn(t, path, at, "open the PR", say("Sent. Should I go on?"), sendTo("someone-else"))
	if e, ok := childTurn(stop(path), now); !told(e, ok) {
		t.Error("SendMessage to someone else is told")
	}

	// Turned off for boss: nothing; on again: told.
	if err := SetChildNotices("boss", false, now); err != nil {
		t.Fatal(err)
	}
	turn(t, path, at, "next", say("Should I go on?"))
	if e, ok := childTurn(stop(path), now.Add(time.Hour)); told(e, ok) {
		t.Error("off for boss: not told")
	}
	SetChildNotices("boss", true, now)
	if e, ok := childTurn(stop(path), now.Add(2*time.Hour)); !told(e, ok) {
		t.Error("on again: told")
	}
	if len(*sent) != 2 {
		t.Errorf("two notices sent in all: %d", len(*sent))
	}
}

func TestChildTurnNoParent(t *testing.T) {
	path, sent := childTurnFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	turn(t, path, now.Add(-2*time.Minute), "go", say("Should I go on?"))

	// The parent isn't running: an event saying so, nothing sent.
	hookSessions = func() map[string]sessions.LiveSession {
		return map[string]sessions.LiveSession{"k1": {PID: 11, Stat: sessions.SessionStat{Name: "kid"}}}
	}
	e, ok := childTurn(stop(path), now)
	if !ok || e.Delivered || e.Error != "parent not running" || len(*sent) != 0 {
		t.Errorf("parent closed: logged, not sent: %v %+v %+v", ok, e, *sent)
	}
	// Two running sessions named like the parent, neither its id: never guess.
	hookSessions = func() map[string]sessions.LiveSession {
		return map[string]sessions.LiveSession{
			"k1": {PID: 11, Stat: sessions.SessionStat{Name: "kid"}},
			"x1": {PID: 20, Stat: sessions.SessionStat{Name: "boss"}},
			"x2": {PID: 21, Stat: sessions.SessionStat{Name: "boss"}},
		}
	}
	if e, _ := childTurn(stop(path), now.Add(time.Hour)); e.Delivered || len(*sent) != 0 {
		t.Errorf("an ambiguous parent name gets nothing: %+v", e)
	}
	// Under a parent that /clear'ed: the one running by its name.
	hookSessions = func() map[string]sessions.LiveSession {
		return map[string]sessions.LiveSession{
			"k1": {PID: 11, Stat: sessions.SessionStat{Name: "kid"}},
			"b2": {PID: 30, Stat: sessions.SessionStat{Name: "boss"}},
		}
	}
	if e, _ := childTurn(stop(path), now.Add(2*time.Hour)); !e.Delivered || len(*sent) != 1 || (*sent)[0].pid != 30 || e.ParentID != "b2" {
		t.Errorf("a parent with a new id is found by name: %+v %+v", e, *sent)
	}
	// A session with no parent record: nothing.
	os.WriteFile(sessions.ParentsPath(), []byte(`{"parents":{}}`), 0o600)
	if e, ok := childTurn(stop(path), now.Add(3*time.Hour)); told(e, ok) {
		t.Error("no parent: nothing")
	}
}

func TestChildTurnFastPath(t *testing.T) {
	path, sent := childTurnFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	turn(t, path, now.Add(-2*time.Minute), "go", say("Should I go on?"))
	scans := 0
	inner := hookSessions
	hookSessions = func() map[string]sessions.LiveSession { scans++; return inner() }

	// Records all carry child ids and none is this session's: no scan at all.
	os.WriteFile(sessions.ParentsPath(), []byte(`{"parents":{"other":{"child":"other","child_id":"o1","parent":"boss","parent_id":"b1"}}}`), 0o600)
	if _, ok := childTurn(stop(path), now); ok || scans != 0 {
		t.Errorf("not a child: no notice and no scan: %v %d", ok, scans)
	}
	// A record by name only (no child id yet): the scan finds it by name.
	os.WriteFile(sessions.ParentsPath(), []byte(`{"parents":{"kid":{"child":"kid","parent":"boss","parent_id":"b1"}}}`), 0o600)
	if e, ok := childTurn(stop(path), now); !ok || !e.Delivered || scans != 1 || len(*sent) != 1 {
		t.Errorf("matched by name after one scan: %v %+v %d", ok, e, scans)
	}
	// The hook's claude process names it: found without the id.
	hookCallerName = func(string) string { return "kid" }
	if e, ok := childTurn(stop(path), now.Add(time.Hour)); !ok || !e.Delivered {
		t.Errorf("named by its own process: %v %+v", ok, e)
	}
}

func TestChildNoticesCLIAndTool(t *testing.T) {
	childTurnFixture(t)
	var out, errb bytes.Buffer
	if code := RunHook([]string{"child-notices", "off", "--orchestrator", "boss"}, nil, &out, &errb); code != 0 || !strings.Contains(out.String(), "off for boss") {
		t.Fatalf("CLI off: %d %q %q", code, out.String(), errb.String())
	}
	data, _ := os.ReadFile(childNoticesPath())
	if !strings.Contains(string(data), `"boss"`) {
		t.Errorf("recorded off: %s", data)
	}
	if text, err := Call("child_notices", json.RawMessage(`{"enabled":true,"orchestrator":"boss"}`), nil); err != nil || text != "child-turn notices on for boss" {
		t.Errorf("tool on: %v %q", err, text)
	}
	if _, err := Call("child_notices", json.RawMessage(`{"orchestrator":"boss"}`), nil); err == nil {
		t.Error("enabled is required")
	}
	if code := RunHook([]string{"child-notices", "maybe"}, nil, &out, &errb); code != 2 {
		t.Error("bad argument: usage")
	}
}

func TestHookInstallBoth(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	os.WriteFile(path, []byte(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"notify-me"}]}]}}`), 0o600)
	msg, err := editHookSettings(path, true)
	if err != nil || strings.Count(msg, " added\n") != len(ourHooks) {
		t.Fatalf("installs both: %v %q", err, msg)
	}
	var s struct {
		Hooks map[string][]map[string]any `json:"hooks"`
	}
	b, _ := os.ReadFile(path)
	json.Unmarshal(b, &s)
	stops := s.Hooks["Stop"]
	if len(stops) != 2 || !isOurHookFor(stops[1], "stop") || stops[1]["matcher"] != nil || len(s.Hooks["PermissionRequest"]) != 1 {
		t.Errorf("Stop keeps the user's own hook and gains ccs's, with no matcher: %s", b)
	}
	// Only the Stop hook missing (installed before it existed): just that is added.
	editHookSettings(path, false)
	editHookSettings(path, true)
	raw, _ := os.ReadFile(path)
	var m map[string]any
	json.Unmarshal(raw, &m)
	hooks := m["hooks"].(map[string]any)
	hooks["Stop"] = withoutOursFor(hooks["Stop"].([]any), "stop")
	out, _ := json.Marshal(m)
	os.WriteFile(path, out, 0o600)
	if msg, _ := editHookSettings(path, true); !strings.Contains(msg, "+ Stop               added") || !strings.Contains(msg, "✓ PermissionRequest  up to date") {
		t.Errorf("adds only the missing one: %q", msg)
	}
	if msg, _ := editHookSettings(path, true); !strings.Contains(msg, "up to date in") || strings.Count(msg, "\n") != 1 {
		t.Errorf("both there: one line: %q", msg)
	}
	if msg, _ := editHookSettings(path, false); strings.Count(msg, "removed") != len(ourHooks) {
		t.Errorf("removes both: %q", msg)
	}
	b, _ = os.ReadFile(path)
	if strings.Contains(string(b), "hook stop") || !strings.Contains(string(b), "notify-me") {
		t.Errorf("the user's Stop hook stays: %s", b)
	}
	var printed bytes.Buffer
	RunHook([]string{"install", "--print"}, nil, &printed, &printed)
	if !strings.Contains(printed.String(), "hooks.PermissionRequest") || !strings.Contains(printed.String(), "hooks.Stop") {
		t.Errorf("--print shows both: %s", printed.String())
	}
}

func TestStopHookDeadline(t *testing.T) {
	path, _ := childTurnFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	turn(t, path, now.Add(-2*time.Minute), "go", say("Should I go on?"))
	oldDeadline := stopHookDeadline
	defer func() { stopHookDeadline = oldDeadline }()
	stopHookDeadline = 50 * time.Millisecond
	release := make(chan struct{})
	sendChildTurn = func(int, string, string) error { <-release; return nil } // a socket that never answers
	start := time.Now()
	finished := stopHookTurn(strings.NewReader(`{"session_id":"k1","transcript_path":"`+path+`","hook_event_name":"Stop"}`), now)
	if d := time.Since(start); d > time.Second {
		t.Errorf("a stuck send holds the turn's end for %s", d)
	}
	// The abandoned worker still reads the stubs: let it end before the
	// fixture's cleanups put them back.
	close(release)
	<-finished
}

func TestChildTurnSkipsSentEarlierAndWaiting(t *testing.T) {
	path, sent := childTurnFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	at := now.Add(-2 * time.Minute)
	sendTo := func(to string) map[string]any {
		return map[string]any{"type": "tool_use", "name": "SendMessage", "input": map[string]any{"to": to, "message": "HANDOVER x"}}
	}

	// It told the parent earlier in the turn, then went on working: not told.
	turn(t, path, at, "open the PR", say("Watching CI."), sendTo("boss"), bash("gh pr checks 12"))
	if e, ok := childTurn(stop(path), now); told(e, ok) {
		t.Error("a SendMessage to the parent before the last tool call isn't told")
	}

	// A message queued mid-turn doesn't end the turn: what it sent before still counts.
	writeLines(t, path,
		userLine(at, "open the PR", false),
		assistantLine(at.Add(10*time.Second), sendTo("boss")),
		map[string]any{"type": "attachment", "timestamp": at.Add(20 * time.Second).Format(time.RFC3339Nano), "attachment": map[string]any{"type": "queued_command", "prompt": "also bump the version"}},
		assistantLine(at.Add(30*time.Second), bash("make bump")),
		assistantLine(at.Add(40*time.Second), say("Bumped.")))
	if e, ok := childTurn(stop(path), now); told(e, ok) {
		t.Error("a SendMessage to the parent before a queued message isn't told")
	}

	// It told the parent in an earlier turn only: told.
	writeLines(t, path,
		userLine(at, "open the PR", false),
		assistantLine(at.Add(10*time.Second), sendTo("boss")),
		assistantLine(at.Add(20*time.Second), say("Sent.")),
		userLine(at.Add(time.Minute), "now fix the docs", false),
		assistantLine(at.Add(70*time.Second), say("Should I also update the README?")))
	if e, ok := childTurn(stop(path), now); !told(e, ok) {
		t.Error("a SendMessage in an earlier turn doesn't stop this one being told")
	}

	// Waiting on CI: not told. The same turn with a question in it: told.
	stubOwned(map[string][]github.PRRow{ownerKey("claude", "k1"): {{PR: "https://github.com/o/r/pull/12", Group: "waiting", Status: "checks running"}}})
	turn(t, path, at, "push the fix", say("Pushed; waiting on CI."))
	if e, ok := childTurn(stop(path), now.Add(time.Hour)); told(e, ok) {
		t.Error("a child waiting_on_external isn't told")
	}
	turn(t, path, at, "push the fix", say("Pushed. Should I also bump the timeout?"))
	if e, ok := childTurn(stop(path), now.Add(2*time.Hour)); !ok || e.Bucket != BucketWaitingOnUser {
		t.Errorf("a question still gets through with CI running: %v %+v", ok, e)
	}
	if len(*sent) != 2 {
		t.Errorf("two notices sent in all: %d", len(*sent))
	}
}

// The bug this guards: a child merges its ready PRs and ends its turn before
// ccs watch's next pass. The notice must not say they need the user's go.
func TestChildTurnMergedSincePass(t *testing.T) {
	path, _ := childTurnFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	u := "https://github.com/o/app/pull/7"
	stubOwned(map[string][]github.PRRow{ownerKey("claude", "k1"): {{PR: u, Group: "ready", Status: "ready to merge"}}})
	asked := map[string]int{}
	t.Cleanup(stubEnded(nil, asked))
	turn(t, path, now.Add(-2*time.Minute), "merge it", say("Approved and green."))
	if e, ok := childTurn(stop(path), now); !ok || e.Bucket != BucketWaitingOnUser || !strings.Contains(e.Reason, "app#7 ready to merge") {
		t.Errorf("still open on GitHub: waits on the user's go: %v %+v", ok, e)
	}

	t.Cleanup(stubEnded(map[string]string{u: "merged"}, asked))
	turn(t, path, now.Add(-time.Minute), "merge it", say("Merged app#7."))
	e, ok := childTurn(stop(path), now.Add(time.Hour))
	if ok && (e.Bucket == BucketWaitingOnUser || strings.Contains(e.Reason, "ready to merge")) {
		t.Errorf("merged since the pass: not waiting on the user's go: %+v", e)
	}
	if asked[u] != 2 {
		t.Errorf("asked GitHub once each turn: %v", asked)
	}
}

func bashCall(id, cmd string) map[string]any {
	return map[string]any{"type": "tool_use", "id": id, "name": "Bash", "input": map[string]any{"command": cmd}}
}

func toolResultLine(at time.Time, id, out string, isErr bool) map[string]any {
	return map[string]any{"type": "user", "timestamp": at.Format(time.RFC3339Nano), "cwd": "/orch", "message": map[string]any{"role": "user", "content": []map[string]any{{"type": "tool_result", "tool_use_id": id, "is_error": isErr, "content": out}}}}
}

// Only a turn that ends somewhere worth telling is told; every decision is
// still a child_turn line, a skip saying why.
func TestChildTurnQuiet(t *testing.T) {
	path, sent := childTurnFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	at := now.Add(-2 * time.Minute)
	step := 0
	decide := func(lines ...any) (ChildTurnEvent, bool) {
		t.Helper()
		step++
		writeLines(t, path, append([]any{userLine(at, "earlier ask", false), assistantLine(at.Add(time.Second), say("earlier answer")), userLine(at.Add(time.Minute), "go on", false)}, lines...)...)
		return childTurn(stop(path), now.Add(time.Duration(step)*time.Hour))
	}

	// Idle after routine work: logged as skipped, nothing sent.
	e, ok := decide(assistantLine(at.Add(80*time.Second), say("Updated the docs to match.")))
	if told(e, ok) || !ok || e.Skipped != "routine turn: idle" || e.Bucket != BucketIdle {
		t.Errorf("a routine idle turn is logged as skipped: %v %+v", ok, e)
	}
	if len(*sent) != 0 {
		t.Fatalf("nothing sent for a routine turn: %+v", *sent)
	}

	// It opened a PR: told, the PR first, even though CI now runs.
	stubOwned(map[string][]github.PRRow{ownerKey("claude", "k1"): {{PR: "https://github.com/o/app/pull/12", Group: "waiting", Status: "checks running"}}})
	e, ok = decide(
		assistantLine(at.Add(65*time.Second), bashCall("t1", "gh pr create --fill")),
		toolResultLine(at.Add(70*time.Second), "t1", "https://github.com/o/app/pull/12\n", false),
		assistantLine(at.Add(80*time.Second), say("Opened the PR; waiting on CI.")))
	if !told(e, ok) || len(e.Why) != 1 || e.Why[0] != "opened app#12" || e.Bucket != BucketWaitingOnExternal {
		t.Errorf("a turn that opened a PR is told: %v %+v", ok, e)
	}
	if n := (*sent)[len(*sent)-1].text; !strings.HasPrefix(n, "kid opened app#12\nnow waiting_on_external (") {
		t.Errorf("the notice leads with why:\n%s", n)
	}
	stubOwned(nil)

	// A create beside another gh command: the addresses printed may be the other's.
	e, ok = decide(
		assistantLine(at.Add(65*time.Second), bashCall("t7", "gh pr list --author @me; gh pr create --fill")),
		toolResultLine(at.Add(70*time.Second), "t7", "https://github.com/o/app/pull/3\nhttps://github.com/o/app/pull/14\n", false),
		assistantLine(at.Add(80*time.Second), say("Opened it.")))
	if !told(e, ok) || len(e.Why) != 1 || e.Why[0] != "opened a PR" {
		t.Errorf("a mixed create is told without naming a PR: %v %+v", ok, e)
	}

	// A merge it ran: told by the command, gh printing nothing. --auto and
	// --disable-auto say what they did, or nothing.
	e, ok = decide(
		assistantLine(at.Add(65*time.Second), bashCall("t2", "gh pr merge https://github.com/o/app/pull/9 --merge")),
		toolResultLine(at.Add(70*time.Second), "t2", "", false),
		assistantLine(at.Add(80*time.Second), say("Merged.")))
	if !told(e, ok) || len(e.Why) != 1 || e.Why[0] != "merged app#9" {
		t.Errorf("a turn that merged a PR is told: %v %+v", ok, e)
	}
	e, ok = decide(
		assistantLine(at.Add(65*time.Second), bashCall("t3", "gh pr merge 9 --repo o/app --auto --merge")),
		toolResultLine(at.Add(70*time.Second), "t3", "", false),
		assistantLine(at.Add(80*time.Second), say("Auto-merge is on.")))
	if !told(e, ok) || len(e.Why) != 1 || e.Why[0] != "set auto-merge on app#9" {
		t.Errorf("auto-merge turned on is told: %v %+v", ok, e)
	}
	e, ok = decide(
		assistantLine(at.Add(65*time.Second), bashCall("t4", "gh pr merge 9 --disable-auto")),
		toolResultLine(at.Add(70*time.Second), "t4", "", false),
		assistantLine(at.Add(80*time.Second), say("Turned auto-merge off.")))
	if told(e, ok) {
		t.Errorf("turning auto-merge off isn't news: %+v", e)
	}

	// A create or merge that failed, or one in an earlier turn: nothing.
	e, ok = decide(
		assistantLine(at.Add(65*time.Second), bashCall("t5", "gh pr create --fill")),
		toolResultLine(at.Add(70*time.Second), "t5", "pull request create failed", true),
		assistantLine(at.Add(80*time.Second), say("Push the branch first, then retry.")))
	if told(e, ok) {
		t.Errorf("a failed create isn't told: %+v", e)
	}
	writeLines(t, path,
		userLine(at, "open it", false),
		assistantLine(at.Add(5*time.Second), bashCall("t6", "gh pr create --fill")),
		toolResultLine(at.Add(10*time.Second), "t6", "https://github.com/o/app/pull/13\n", false),
		assistantLine(at.Add(15*time.Second), say("Opened.")),
		userLine(at.Add(time.Minute), "tidy the docs", false),
		assistantLine(at.Add(80*time.Second), say("Tidied.")))
	if e, ok := childTurn(stop(path), now.Add(100*time.Hour)); told(e, ok) {
		t.Errorf("a PR opened in an earlier turn isn't this turn's news: %+v", e)
	}

	// An API error ended the turn: told.
	apiErr := map[string]any{"type": "assistant", "timestamp": at.Add(80 * time.Second).Format(time.RFC3339Nano), "isApiErrorMessage": true, "apiErrorStatus": 529, "error": "overloaded", "message": map[string]any{"role": "assistant", "content": []map[string]any{say("API Error: overloaded")}}}
	e, ok = decide(apiErr)
	if !told(e, ok) || len(e.Why) == 0 || !strings.HasPrefix(e.Why[0], "hit an API error: 529 overloaded") {
		t.Errorf("an API error is told: %v %+v", ok, e)
	}

	// Every decision is a line, the skips with why.
	stopHook(strings.NewReader(`{"session_id":"k1","transcript_path":"`+path+`","hook_event_name":"Stop"}`), now.Add(200*time.Hour))
	writeLines(t, path, userLine(at, "go", false), assistantLine(at.Add(time.Second), say("Renamed the helper.")))
	stopHook(strings.NewReader(`{"session_id":"k1","transcript_path":"`+path+`","hook_event_name":"Stop"}`), now.Add(201*time.Hour))
	evs := childEvents(t)
	if len(evs) != 2 || evs[0].Skipped != "" || !evs[0].Delivered || evs[1].Skipped != "routine turn: idle" || evs[1].Delivered {
		t.Errorf("a told line and a skipped line: %+v", evs)
	}
}

// failure is a StopFailure hook input for kid's turn, as Claude Code sends it.
func failure(path string, fields map[string]any) stopRequest {
	in := map[string]any{"session_id": "k1", "transcript_path": path, "hook_event_name": "StopFailure"}
	for k, v := range fields {
		in[k] = v
	}
	b, _ := json.Marshal(in)
	var req stopRequest
	json.Unmarshal(b, &req)
	return req
}

var rateLimited = map[string]any{"error": "rate_limit", "error_details": "429 Too Many Requests", "last_assistant_message": "API Error: Rate limit reached"}

func TestStopFailureNotice(t *testing.T) {
	path, sent := childTurnFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	// A turn that would be routine for Stop: ended on an API error, it's told.
	turn(t, path, now.Add(-2*time.Minute), "rename the helper", say("Renamed the helper."))

	in, _ := json.Marshal(map[string]any{"session_id": "k1", "transcript_path": path, "hook_event_name": "StopFailure", "error": "rate_limit", "error_details": "429 Too Many Requests", "last_assistant_message": "API Error: Rate limit reached"})
	var out, errb bytes.Buffer
	if code := RunHook([]string{"stop-failure"}, bytes.NewReader(in), &out, &errb); code != 0 || out.Len() != 0 || errb.Len() != 0 {
		t.Fatalf("exits 0 and prints nothing: %d %q %q", code, out.String(), errb.String())
	}
	if len(*sent) != 1 {
		t.Fatalf("one notice: %+v", *sent)
	}
	n := (*sent)[0]
	if n.pid != 10 || n.parentID != "b1" {
		t.Errorf("to boss's pid and id: %+v", n)
	}
	if want := "kid turn ended on an API error: rate_limit · API Error: Rate limit reached · 429 Too Many Requests\n"; !strings.HasPrefix(n.text, want) {
		t.Errorf("the notice names the error first:\n%s", n.text)
	}
	if strings.Contains(n.text, "now ") {
		t.Errorf("no triage bucket for a failed turn:\n%s", n.text)
	}
	evs := childEvents(t)
	if len(evs) != 1 || !evs[0].Failed || !evs[0].Delivered || evs[0].Skipped != "" ||
		evs[0].APIError != "rate_limit · API Error: Rate limit reached · 429 Too Many Requests" {
		t.Errorf("one delivered child_turn line marked failed: %+v", evs)
	}

	// The same failure within the debounce: skipped. Past it: told again.
	if e, ok := childTurn(failure(path, rateLimited), now.Add(10*time.Second)); told(e, ok) || !e.Failed || !strings.HasPrefix(e.Skipped, "same as the notice") {
		t.Errorf("a repeat within 30s is skipped: %+v", e)
	}
	if e, ok := childTurn(failure(path, rateLimited), now.Add(time.Minute)); !told(e, ok) {
		t.Errorf("past the window it's told again: %+v", e)
	}
	// A Stop notice in the window doesn't hide a failure: another key.
	turn(t, path, now, "carry on", say("All done."))
	if e, ok := childTurn(stop(path), now.Add(2*time.Minute)); !told(e, ok) {
		t.Fatalf("done is told: %+v", e)
	}
	if e, ok := childTurn(failure(path, rateLimited), now.Add(2*time.Minute+time.Second)); !told(e, ok) {
		t.Errorf("a failure after a done notice is told: %+v", e)
	}

	// Turned off for boss: skipped, and the line says so.
	SetChildNotices("boss", false, now)
	if e, ok := childTurn(failure(path, rateLimited), now.Add(time.Hour)); told(e, ok) || e.Skipped != "notices off for boss" || !e.Failed {
		t.Errorf("off for boss: skipped: %+v", e)
	}
	SetChildNotices("boss", true, now)

	// No running parent: the line says so, nothing sent.
	*sent = nil
	live := hookSessions
	hookSessions = func() map[string]sessions.LiveSession { return map[string]sessions.LiveSession{"k1": live()["k1"]} }
	if e, ok := childTurn(failure(path, rateLimited), now.Add(2*time.Hour)); !ok || e.Delivered || e.Error != "parent not running" || len(*sent) != 0 {
		t.Errorf("parent not running: %+v", e)
	}
}

func TestStopFailureTellsWhatStopSkips(t *testing.T) {
	path, sent := childTurnFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	at := now.Add(-2 * time.Minute)

	// Started by a ccs watch nudge: Stop skips it, a failure is told.
	turn(t, path, at, strings.Replace(viaCCSMsg, "the user, via ccs", "ccs watch", 1), say("Looking at the check."))
	if e, ok := childTurn(stop(path), now); told(e, ok) {
		t.Errorf("Stop: a nudge's turn isn't told: %+v", e)
	}
	if e, ok := childTurn(failure(path, rateLimited), now); !told(e, ok) {
		t.Errorf("StopFailure: a nudge's turn that failed is told: %+v", e)
	}
	// It messaged the parent, then failed: told, since the message can't say it failed.
	turn(t, path, at, "open the PR", say("Sent."), map[string]any{"type": "tool_use", "name": "SendMessage", "input": map[string]any{"to": "boss", "message": "on it"}})
	if e, ok := childTurn(failure(path, map[string]any{"error": "server_error"}), now.Add(time.Hour)); !told(e, ok) || e.APIError != "server_error" {
		t.Errorf("a turn that messaged the parent and failed is told: %+v", e)
	}
	// A close notice's turn: never told, failed or not.
	turn(t, path, at, "Another Claude session sent a message:\n<cross-session-message from-name=\"ccs close\">\n[x]\n\nwrap up\n</cross-session-message>", say("Wrapping up."))
	if e, ok := childTurn(failure(path, rateLimited), now.Add(2*time.Hour)); told(e, ok) {
		t.Errorf("a close notice's turn isn't told: %+v", e)
	}
	if len(*sent) != 2 {
		t.Errorf("two notices in all: %d", len(*sent))
	}
}

func TestFailureText(t *testing.T) {
	path, _ := childTurnFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	at := now.Add(-2 * time.Minute)
	// The payload names nothing: the transcript's last API error does.
	apiErr := map[string]any{"type": "assistant", "timestamp": at.Add(80 * time.Second).Format(time.RFC3339Nano), "isApiErrorMessage": true, "apiErrorStatus": 529, "error": "overloaded", "message": map[string]any{"role": "assistant", "content": []map[string]any{say("API Error: overloaded")}}}
	writeLines(t, path, userLine(at, "go", false), apiErr)
	tail, err := readTurnTail(path, "k1")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		fields map[string]any
		want   string
	}{
		{nil, tail.Conv.LastError},
		{map[string]any{"error": "server_error"}, "server_error · " + tail.Conv.LastError},
		{map[string]any{"error": "billing_error", "last_assistant_message": "API Error: \x1b[31mcredit\x1b]8;;https://x\x07 low\x1b[0m"}, "billing_error · API Error: credit low"},
		{map[string]any{"error": "invalid_request", "error_details": map[string]any{"status": 400}}, "invalid_request · " + tail.Conv.LastError + ` · {"status":400}`},
		{map[string]any{"last_assistant_message": "API Error: 529 Overloaded", "error_details": "529 Overloaded"}, "API Error: 529 Overloaded"},
	} {
		if got := failureText(failure(path, c.fields), tail); got != c.want {
			t.Errorf("%v: %q, want %q", c.fields, got, c.want)
		}
	}
	if tail.Conv.LastError == "" {
		t.Error("the fixture has an API error")
	}
	if got := failureText(failure(path, map[string]any{"error": 7}), turnTail{}); got != "7" {
		t.Errorf("a number: %q", got)
	}
	if got := failureText(failure(path, nil), turnTail{}); got != "unknown" {
		t.Errorf("nothing at all: %q", got)
	}
}

func TestStopFailureHookInstalled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if _, err := editHookSettings(path, true); err != nil {
		t.Fatal(err)
	}
	var s struct {
		Hooks map[string][]map[string]any `json:"hooks"`
	}
	b, _ := os.ReadFile(path)
	json.Unmarshal(b, &s)
	fails := s.Hooks["StopFailure"]
	if len(fails) != 1 || !isOurHookFor(fails[0], "stop-failure") || isOurHookFor(fails[0], "stop") || fails[0]["matcher"] != nil {
		t.Errorf("StopFailure runs ccs hook stop-failure for every error type: %s", b)
	}
	if stops := s.Hooks["Stop"]; len(stops) != 1 || isOurHookFor(stops[0], "stop-failure") {
		t.Errorf("Stop keeps its own: %s", b)
	}
	st, err := hookStatusIn(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range st {
		if h.Event == "StopFailure" && (!h.Installed || h.Stale) {
			t.Errorf("status: StopFailure installed: %+v", h)
		}
	}
	if _, err := editHookSettings(path, false); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); strings.Contains(string(b), "StopFailure") {
		t.Errorf("uninstall removes it: %s", b)
	}
}

// A renamed parent is told, and named in the event, as it is now; notices
// it turned off before the rename stay off; a session using its old name is
// neither told nor taken for it.
func TestChildTurnAfterTheParentIsRenamed(t *testing.T) {
	path, sent := childTurnFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	if err := SetChildNotices("boss", false, now); err != nil {
		t.Fatal(err)
	}
	hookSessions = func() map[string]sessions.LiveSession {
		return map[string]sessions.LiveSession{
			"k1": {PID: 11, Stat: sessions.SessionStat{Name: "kid"}},
			"b1": {PID: 10, Stat: sessions.SessionStat{Name: "boss-new"}},
			"x1": {PID: 20, Stat: sessions.SessionStat{Name: "boss"}},
		}
	}
	turn(t, path, now.Add(-2*time.Minute), "go", say("Should I go on?"), map[string]any{"type": "tool_use", "name": "SendMessage", "input": map[string]any{"to": "boss", "message": "hello"}})
	if e, _ := childTurn(stop(path), now); e.Skipped != "notices off for boss-new" || e.Parent != "boss-new" || len(*sent) != 0 {
		t.Errorf("still off after the rename: %+v", e)
	}
	if err := SetChildNotices("boss-new", true, now); err != nil {
		t.Fatal(err)
	}
	if err := SetChildNotices("boss", false, now); err != nil { // the other session's own
		t.Fatal(err)
	}
	e, _ := childTurn(stop(path), now.Add(time.Hour))
	if !e.Delivered || e.Parent != "boss-new" || e.ParentID != "b1" || len(*sent) != 1 || (*sent)[0].pid != 10 {
		t.Errorf("told under its name now: %+v %+v", e, *sent)
	}
}

// A session using a renamed child's old name isn't its parent's child.
func TestChildTurnOldNameReused(t *testing.T) {
	path, sent := childTurnFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	turn(t, path, now.Add(-2*time.Minute), "go", say("Should I go on?"))
	hookCallerName = func(string) string { return "kid" }
	hookSessions = func() map[string]sessions.LiveSession {
		return map[string]sessions.LiveSession{
			"k1": {PID: 11, Stat: sessions.SessionStat{Name: "kid-new"}},
			"k2": {PID: 12, Stat: sessions.SessionStat{Name: "kid"}},
			"b1": {PID: 10, Stat: sessions.SessionStat{Name: "boss"}},
		}
	}
	req := stop(path)
	req.SessionID = "k2"
	if e, ok := childTurn(req, now); ok || len(*sent) != 0 {
		t.Errorf("not boss's child: %+v %+v", e, *sent)
	}
}

// Claude Code often runs the Stop hook before the turn's reply is in the
// transcript: the reply in the hook's own input counts, and only once.
func TestChildTurnReplyNotWrittenYet(t *testing.T) {
	path, sent := childTurnFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	const reply = "Fixed the flake.\n\nShould I also bump the timeout?"
	in := func(text string) string {
		raw, _ := json.Marshal(map[string]any{"session_id": "k1", "transcript_path": path, "hook_event_name": "Stop", "last_assistant_message": text})
		return string(raw)
	}
	writeLines(t, path, userLine(now.Add(-time.Minute), "earlier ask", false), assistantLine(now.Add(-50*time.Second), say("Which test?")), userLine(now.Add(-30*time.Second), "the login test", false))
	stopHook(strings.NewReader(in(reply)), now)
	if len(*sent) != 1 || !strings.Contains((*sent)[0].text, "needs the user (its last message asks: Should I also bump the timeout?)") || !strings.Contains((*sent)[0].text, `last: "Fixed the flake. Should I also bump the timeout?"`) {
		t.Fatalf("judged by the reply, not the prompt: %+v", *sent)
	}

	tail := func(raw string) turnTail {
		tt, err := readTurnTail(path, "k1")
		if err != nil {
			t.Fatal(err)
		}
		tt.addReply(json.RawMessage(raw), now)
		return tt
	}
	n := len(tail(`null`).Conv.Messages)
	for _, raw := range []string{``, `""`, `{"text":"another shape"}`} {
		if got := len(tail(raw).Conv.Messages); got != n {
			t.Errorf("%q adds nothing: %d messages, want %d", raw, got, n)
		}
	}
	turn(t, path, now.Add(-2*time.Minute), "the login test", say(reply))
	written := len(tail(`null`).Conv.Messages)
	quoted, _ := json.Marshal(reply)
	if got := len(tail(string(quoted)).Conv.Messages); got != written {
		t.Errorf("a reply already written is not added again: %d messages, want %d", got, written)
	}
}
