package mcp

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

const receiptChild = "11111111-1111-1111-1111-111111111111"
const receiptLead = "22222222-2222-2222-2222-222222222222"

func receiptTurn(at time.Time, answer string) string {
	var lines strings.Builder
	add := func(typ string, p any) {
		_ = json.NewEncoder(&lines).Encode(map[string]any{"timestamp": at, "type": typ, "payload": p})
	}
	add("session_meta", map[string]any{"id": receiptChild, "timestamp": at, "source": "cli", "runtime_workspace_roots": []string{state.LaunchDir() + "/sprout"}})
	add("event_msg", map[string]any{"type": "task_started", "turn_id": "turn"})
	add("event_msg", map[string]any{"type": "user_message", "message": "finish the work"})
	add("response_item", map[string]any{"type": "message", "role": "assistant", "phase": "final_answer", "content": []map[string]string{{"type": "output_text", "text": answer}}})
	add("token_usage_record", map[string]any{"turn_id": "turn", "usage": map[string]int{"tokens": 13}})
	add("event_msg", map[string]any{"type": "token_count"})
	add("event_msg", map[string]any{"type": "task_complete", "turn_id": "turn", "last_agent_message": answer})
	return lines.String()
}

func TestReceiveHandoverReadBeforeClose(t *testing.T) {
	for _, mode := range []string{"success", "full parent", "full still waiting", "full different report", "full then changed", "full then todo", "wrong parent", "parent process", "child process", "final guard inbox", "final guard claim", "final guard todo", "final guard pin", "final guard input", "transcript changed", "changed same length", "another handover", "receipt expired", "receipt superseded", "late caller", "late pin", "child renamed", "process copy", "late process", "late during triage", "final guard comments", "read during handover", "missing child id"} {
		t.Run(mode, func(t *testing.T) { testReceiveHandover(t, mode) })
	}
}
func TestDirectHandoverHint(t *testing.T) {
	for _, mode := range []string{"success", "full parent", "wrong parent", "read during handover", "missing child id", "final guard todo", "final guard claim", "final guard pin", "final guard inbox", "final guard comments", "process copy", "final guard input", "unverified parent", "unverified child", "new session"} {
		t.Run(mode, func(t *testing.T) { testReceiveHandover(t, "hint "+mode) })
	}
}

func TestReceiveClaudeHandover(t *testing.T) {
	for _, mode := range []string{"success", "no opt in", "wrong parent", "disconnected", "read during handover", "waiting first", "waiting single", "missing report", "new input", "late pin", "final guard inbox", "final guard claim", "final guard comments", "final guard todo", "final guard pin", "process copy", "child process", "late during triage", "late caller", "late process", "late pid reuse", "parent process", "duplicate notice", "receipt expired", "new request during notice", "fresh session", "transcript changed", "hint success", "hint late pin"} {
		t.Run(mode, func(t *testing.T) { testReceiveHandover(t, "claude "+mode) })
	}
}

func testReceiveHandover(t *testing.T, mode string) {
	claude := strings.HasPrefix(mode, "claude ")
	mode = strings.TrimPrefix(mode, "claude ")

	answer := "Fixed the bug.\nNo outstanding work."
	full := strings.HasPrefix(strings.TrimPrefix(mode, "hint "), "full ")
	const marker = "HANDOVER-A23456789EXAMPLEREPORT1234"
	if full {
		answer = marker + " All done. Nothing for you to do."
		if mode == "full still waiting" {
			answer += " CI is running."
		}
	}
	stubReap(t)
	home := t.TempDir()
	listSetup(t, sessions.Caller{}, false)
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	oldSettings, oldMarks, oldHome := state.SettingsPath, state.MarksPath, transcript.CodexHome
	oldLive, oldTTY, oldQueue, oldStop := liveSessions, proc.TTYOf, sessions.CodexQueue, closeReapedCodex
	oldCodex, oldPs, oldTree := sessions.LiveCodexSessions, proc.PsAll, proc.PsTree
	oldSeen := watchFirstSeen
	defer func() {
		state.SettingsPath, state.MarksPath, transcript.CodexHome = oldSettings, oldMarks, oldHome
		liveSessions, proc.TTYOf, sessions.CodexQueue, closeReapedCodex = oldLive, oldTTY, oldQueue, oldStop
		sessions.LiveCodexSessions, proc.PsAll, proc.PsTree = oldCodex, oldPs, oldTree
		watchFirstSeen = oldSeen
	}()
	defer stubOwned(nil)()
	watchFirstSeen = func() func(string) (time.Time, bool) {
		return func(string) (time.Time, bool) { return time.Time{}, true }
	}
	state.SettingsPath, state.MarksPath = home+"/settings.json", home+"/marks.json"
	transcript.CodexHome = func() string { return home }
	dir := filepath.Join(home, "sessions", "2026", "01", "01")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(p, data string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	path := dir + "/rollout-worker-" + receiptChild + ".jsonl"
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	start := at.Add(-time.Hour).Format(time.ANSIC)
	turn := receiptTurn(at, answer)
	if full {
		turn = strings.Replace(turn, "finish the work", "[ccs watch] idle Stop at a safe point and start nothing new. Review your todos. If ready to close, reply with exactly "+marker+" followed by a space and your handover for garden. Include completed work, PR URLs, outstanding reviews, todos, follow-ups, worktrees, branches, processes and temporary files needing cleanup. ccs forwards your reply. If anything prevents closing, omit the marker.", 1)
	}
	write(path, turn)
	write(dir+"/rollout-parent-"+receiptLead+".jsonl", `{"type":"session_meta","payload":{"id":"`+receiptLead+`","source":"cli","runtime_workspace_roots":["`+state.LaunchDir()+`/garden"]}}`+"\n")
	write(sessions.ParentsPath(), `{"parents":{"sprout":{"child":"sprout","child_id":"`+receiptChild+`","parent":"garden","parent_id":"`+receiptLead+`","parent_kind":"codex"}}}`)
	write(github.ClaimsPath(), `{"claims":{}}`)
	proc.TTYOf = func(int) string { return "tty1" }
	liveSessions = func() map[string]sessions.LiveSession {
		return map[string]sessions.LiveSession{
			receiptChild: {PID: 101, Start: start, Codex: true, Stat: sessions.CodexStat(path)},
			receiptLead:  {PID: 102, Start: start, Codex: true, Stat: sessions.SessionStat{Name: "garden", Status: "busy"}},
		}
	}
	sessions.LiveCodexSessions = liveSessions
	proc.PsAll = func() (string, error) {
		return "102 tty2 /bin/codex --add-dir " + state.LaunchDir() + "/garden task\n101 tty1 /bin/codex --add-dir " + state.LaunchDir() + "/sprout task\n", nil
	}
	sessions.CodexQueue = func(string, string) error { t.Fatal("a direct receipt must never queue"); return nil }
	stopped := 0
	pid := 101
	notices := 0
	if claude {
		pid = os.Getpid() // just a live PID. Both the stop and socket are stubbed.
		oldStart, oldSend, oldPoll := proc.ProcessStartTimes, sessions.SendCloseNotice, sessions.GracefulPoll
		defer func() {
			proc.ProcessStartTimes, sessions.SendCloseNotice, sessions.GracefulPoll = oldStart, oldSend, oldPoll
		}()
		sessions.GracefulPoll = 0
		proc.ProcessStartTimes = func(map[string]int) map[int]time.Time { return map[int]time.Time{pid: at.Add(-time.Hour)} }
		path = filepath.Join(transcript.GetProjectsDir(), "demo", receiptChild+".jsonl")
		for _, dir := range []string{filepath.Dir(path), sessions.GetSessionsDir()} {
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
		}
		stat := func(when time.Time) {
			write(filepath.Join(sessions.GetSessionsDir(), fmt.Sprint(pid)+".json"), fmt.Sprintf(`{"pid":%d,"name":"sprout","procStart":%q,"sessionId":%q,"status":"idle","statusUpdatedAt":%d,"messagingSocketPath":"/stub/socket"}`, pid, start, receiptChild, when.UnixMilli()))
		}
		line := func(at time.Time, role, text string) string {
			b, err := json.Marshal(map[string]any{"sessionId": receiptChild, "cwd": "/demo", "type": role, "timestamp": at, "message": map[string]any{"id": "one", "role": role, "stop_reason": "end_turn", "content": []map[string]string{{"type": "text", "text": text}}}})
			if err != nil {
				t.Fatal(err)
			}
			return string(b) + "\n"
		}
		history := line(at, "user", "finish the work") + line(at, "assistant", "Old answer.")
		write(path, history)
		stat(at)
		if mode == "fresh session" {
			stat(time.Now().Add(-time.Minute))
		}
		lead := liveSessions()[receiptLead]
		proc.PsAll = func() (string, error) {
			return "102 tty2 /bin/codex --add-dir " + state.LaunchDir() + "/garden task\n", nil
		}
		sessions.LiveCodexSessions = func() map[string]sessions.LiveSession { return map[string]sessions.LiveSession{receiptLead: lead} }
		liveSessions = func() map[string]sessions.LiveSession { return sessions.ScanSessions(nil) }
		sessions.SendCloseNotice = func(p int, f sessions.SessionFile, notice string) error {
			notices++
			if p != pid || f.SessionID != receiptChild || notices > 1 || !strings.Contains(notice, "garden") || strings.Contains(notice, "stopped as soon") {
				t.Fatalf("wrong wrap-up: %d, %v", p, notice)
			}
			if mode == "disconnected" {
				return fmt.Errorf("offline")
			}
			now := time.Now().UTC()
			history += line(now, "user", "<cross-session-message from-name=\"ccs close\">\n"+sessions.CloseNote+notice+"\n</cross-session-message>")
			switch mode {
			case "waiting first":
				history += strings.ReplaceAll(line(now, "assistant", "Waiting for CI."), `"stop_reason":"end_turn"`, `"stop_reason":null`)
				history += line(now, "assistant", "Implementation done.")
			case "waiting single":
				history += line(now, "assistant", "Waiting for CI.\nImplementation done.")
			case "missing report":
			default:
				history += line(now, "assistant", answer)
			}
			if mode == "new request during notice" {
				history += line(now, "user", "Please wait")
			}
			write(path, history)
			// Simulate an idle time after the request without any wall-clock wait.
			stat(time.Now().Add(time.Millisecond))
			return nil
		}
	}
	oldMessages := messagesPath
	messagesPath = func() string { return home + "/messages.json" }
	defer func() { messagesPath = oldMessages }()
	change := func() {
		switch mode {
		case "late pid reuse":
			proc.ProcessStartTimes = func(map[string]int) map[int]time.Time { return map[int]time.Time{pid: time.Now()} }
		case "wrong parent", "late caller":
			proc.PsTree = func() (string, error) { return "", nil }
		case "final guard pin", "late pin":
			pinnedSessions = func() map[string]bool { return map[string]bool{receiptChild: true} }
		case "final guard comments":
			const pr = "https://github.com/example/sample/pull/42"
			oldLog := state.UpdateLogPath
			state.UpdateLogPath = filepath.Join(home, "log")
			defer func() { state.UpdateLogPath = oldLog }()
			now := time.Now()
			if err := withEvents(receiptChild, func(b *eventBook) error {
				b.Subs = []*sessions.EventCursor{{Target: pr, Since: now.Add(-time.Minute)}}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			write(eventPath(pr), fmt.Sprintf("{\"event\":\"issue_comment\",\"pr\":%q,\"at\":%q,\"comment_id\":1}\n", pr, now.Format(time.RFC3339)))
			sessions.FinishPRs(map[string]string{pr: "merged"}, now)
		case "final guard claim":
			write(github.ClaimsPath(), `{"claims":{"pr":[{"thread":"`+receiptChild+`"}]}}`)
		case "final guard todo":
			write(sessions.ListsPath(), `{"sessions":{"sprout":{"lists":{"todos":{"items":[{"id":1,"text":"new work"}]}}}}}`)
		case "final guard inbox", "late during triage":
			if err := withMessages(func(s *msgStore) bool {
				s.Messages = []storedMsg{{ID: "m-new", At: time.Now(), To: msgParty{ID: receiptChild, Kind: "codex"}, Text: "new request"}}
				return true
			}); err != nil {
				t.Fatal(err)
			}
		case "final guard input":
			if _, err := sessions.DeliverCodex(receiptChild, "sprout", "sudden work"); err != nil {
				t.Fatal(err)
			}
		case "transcript changed":
			write(path, receiptTurn(at, answer)+"{}\n")
		case "changed same length":
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			write(path, strings.ReplaceAll(receiptTurn(at, answer), "Fixed", "Moved"))
			if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
				t.Fatal(err)
			}
		case "another handover", "read during handover":
			if ok, err := (reapAttempt{PID: pid, Parent: "garden", ParentID: receiptLead, At: time.Now()}).reserve(receiptChild); err != nil || !ok {
				t.Fatal("reservation", err)
			}
		case "child renamed":
			write(sessions.ParentsPath(), `{"parents":{}}`)
		case "parent process", "child process", "late process", "process copy":
			prior := liveSessions
			liveSessions = func() map[string]sessions.LiveSession {
				live := prior()
				id := receiptChild
				if mode == "parent process" {
					id = receiptLead
				}
				c := live[id]
				if mode == "process copy" {
					c.Copies = []int{213}
				} else {
					c.Start = at.Add(-time.Minute).Format(time.ANSIC)
				}
				live[id] = c
				return live
			}
			if !claude {
				sessions.LiveCodexSessions = liveSessions
			}
		}
	}

	childPID := pid
	closeReapedCodex = func(name string, pid int, id string, guard func() error) (string, error) {
		if name != "sprout" || pid != childPID || id != receiptChild || guard == nil {
			t.Fatal("wrong close target")
		}
		if strings.HasPrefix(mode, "final guard") || strings.HasPrefix(mode, "late ") {
			if mode == "final guard input" {
				sessions.CodexQueue = func(string, string) error { return nil }
			}
			if mode == "late during triage" {
				ownedPRs = func(time.Time) map[string][]github.PRRow { change(); return nil }
			} else {
				change()
			}
		}
		if err := guard(); err != nil {
			return "", err
		}
		stopped++
		return "closed sprout", nil
	}
	call := func(token string) (string, error) {
		args := map[string]any{"name": "sprout", "session_id": receiptChild}
		if claude && token == "" && mode != "no opt in" {
			args["wrap_up"] = true
		}
		if token != "" {
			args["close_with_receipt"] = token
		}
		raw, _ := json.Marshal(args)
		return Call("receive_handover", raw, func() ([]transcript.Conversation, error) { return nil, nil })
	}
	t.Setenv("CODEX_THREAD_ID", receiptLead)
	proc.PsTree = func() (string, error) { return "", nil }
	if _, err := call(""); err == nil {
		t.Fatal("environment alone received the report")
	}
	proc.PsTree = func() (string, error) { return fmt.Sprintf("%d 102 ccs mcp\n102 1 codex\n", os.Getppid()), nil }
	if !claude && mode == "success" {
		wrong, _ := json.Marshal(map[string]any{"name": "sprout", "session_id": receiptChild, "wrap_up": true})
		if _, err := receiveHandover(wrong); err == nil || !strings.Contains(err.Error(), "omit wrap_up") || stopped != 0 {
			t.Fatalf("missing Codex guidance: %v", err)
		}
	}
	if claude {
		if notices != 0 {
			t.Fatal("a caller lacking verified ancestry sent a notice")
		}
		if mode == "wrong parent" {
			proc.PsTree = func() (string, error) { return "", nil }
			if _, err := call(""); err == nil || notices != 0 || stopped != 0 {
				t.Fatal("wrong parent reached child")
			}
			return
		}
		if strings.HasPrefix(mode, "hint ") {
			if mode == "hint late pin" {
				pinnedSessions = func() map[string]bool { return map[string]bool{receiptChild: true} }
			}
			conv, err := transcript.ParseConversationFile(path, time.Time{}, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range callerTriage([]transcript.Conversation{*conv}, liveSessions(), time.Now(), DefaultStallAfter, func() string { return receiptLead }) {
				if row.Session == receiptChild {
					if strings.Contains(row.DirectHandover, "wrap_up") != (mode == "hint success") || notices != 0 || stopped != 0 || row.Reapable == nil || *row.Reapable {
						t.Fatalf("wrong hint: %+v", row)
					}
					return
				}
			}
			t.Fatal("missing Claude row")
		}
	}
	hint := strings.HasPrefix(mode, "hint ")
	mode = strings.TrimPrefix(mode, "hint ")
	receipts.Lock()
	before := len(receipts.byToken)
	receipts.Unlock()
	if strings.HasPrefix(mode, "full ") {
		// A different watcher recorded a confirmed refusal 11 minutes ago.
		refused := answer
		if mode == "full different report" {
			refused = marker + " Earlier report."
		}
		write(reapDelayPath(), fmt.Sprintf(`{"%s":{"pid":101,"parent":"garden","parent_id":"%s","at":%q,"refused_report":%q}}`, receiptChild, receiptLead, time.Now().Add(-11*time.Minute).Format(time.RFC3339Nano), reportFingerprint(refused)))
		if mode == "full parent" {
			mode = "success"
		}
	}
	if mode == "read during handover" {
		change()
	}
	if mode == "missing child id" {
		write(sessions.ParentsPath(), `{"parents":{"sprout":{"child":"sprout","parent":"garden","parent_id":"`+receiptLead+`","parent_kind":"codex"}}}`)
	}
	if hint {
		switch mode {
		case "unverified parent", "unverified child":
			old := liveSessions
			liveSessions = func() map[string]sessions.LiveSession {
				m := old()
				id := receiptChild
				if mode == "unverified parent" {
					id = receiptLead
				}
				r := m[id]
				r.Unverified = true
				m[id] = r
				return m
			}
		case "final guard input":
			sessions.CodexQueue = func(string, string) error { return nil }
		case "new session":
			watchFirstSeen = func() func(string) (time.Time, bool) {
				return func(string) (time.Time, bool) { return time.Now(), true }
			}
		}
		if mode != "success" && mode != "read during handover" && mode != "missing child id" {
			change()
		}
		conv, err := transcript.ParseCodexFile(path, time.Time{}, 0)
		if err != nil {
			t.Fatal(err)
		}
		lead := transcript.Conversation{SessionID: receiptLead, Kind: transcript.KindCodex, Title: "garden"}
		load := func() ([]transcript.Conversation, error) { return []transcript.Conversation{*conv, lead}, nil }
		if mode == "final guard input" {
			sessions.CodexQueue = func(string, string) error { t.Fatal("triage must not queue"); return nil }
		}
		out, err := Call("session_triage", json.RawMessage(`{"parent":"garden"}`), load)
		if err != nil {
			t.Fatal(err)
		}
		var response struct {
			Sessions []struct {
				Session       string
				Reapable      *bool
				ReapBlockedBy string `json:"reap_blocked_by"`
				Direct        string `json:"direct_handover"`
			}
		}
		if err := json.Unmarshal([]byte(out), &response); err != nil || len(response.Sessions) != 1 {
			t.Fatalf("triage %v: %s", err, out)
		}
		row := response.Sessions[0]
		if row.Session != receiptChild || row.Reapable == nil || *row.Reapable || row.ReapBlockedBy == "" {
			t.Fatalf("automatic close verdict changed: %s", out)
		}
		if got := strings.Contains(row.Direct, "receive_handover") && strings.Contains(row.Direct, "session_id"); got != (mode == "success") {
			t.Fatalf("direct hint for %s: %s", mode, out)
		}
		if mode == "success" || mode == "read during handover" {
			convs, _ := load()
			now := time.Now()
			// Caller-free views, including ccs serve, should never direct a human to an MCP tool.
			for _, r := range TriageRows(convs, liveSessions(), now, DefaultStallAfter) {
				if r.DirectHandover != "" {
					t.Fatal("caller-only hint in general triage")
				}
			}
			for _, tc := range []struct {
				at   time.Time
				want bool
			}{
				{at.Add(DefaultReapAfter - time.Second), false},
				{now.Add(reapRetry + time.Second), true},
			} {
				got := false
				for _, r := range callerTriage(convs, liveSessions(), tc.at, DefaultStallAfter, func() string { return receiptLead }) {
					if r.Session == receiptChild {
						got = r.DirectHandover != ""
					}
				}
				if got != tc.want {
					t.Errorf("direct handover at %s = %v, want %v", tc.at, got, tc.want)
				}
			}
		}
		receipts.Lock()
		pending := len(receipts.byToken)
		receipts.Unlock()
		if stopped != 0 || pending != before {
			t.Fatal("listing sessions started a handover")
		}
		return
	}
	out, err := call("")
	if claude {
		switch mode {
		case "no opt in", "fresh session", "read during handover":
			if mode == "no opt in" && (err == nil || !strings.Contains(err.Error(), "wrap_up=true")) {
				t.Fatalf("missing Claude guidance: %v", err)
			}
			if err == nil || notices != 0 || stopped != 0 {
				t.Fatalf("premature notice: %v %d", err, notices)
			}
			return
		case "disconnected", "missing report", "waiting first", "waiting single", "new request during notice":
			if err == nil || notices != 1 || stopped != 0 || strings.Contains(out, "close_with_receipt=") {
				t.Fatalf("unconfirmed: %v %d", err, notices)
			}
			return
		}
		if err != nil || notices != 1 || strings.Contains(out, "Old answer.") {
			t.Fatalf("missing fresh wrap-up: %v, %s", err, out)
		}
		if mode == "duplicate notice" {
			if _, err := call(""); err == nil || notices != 1 || stopped != 0 {
				t.Fatal("duplicate notice")
			}
			mode = "success"
		}
		if mode == "new input" {
			write(path, "{}\n")
		}
	}
	if mode == "full still waiting" || mode == "full different report" {
		want := "waiting on external"
		if mode == "full different report" {
			want = "refused report changed"
		}
		if err == nil || !strings.Contains(err.Error(), want) || stopped != 0 || strings.Contains(out, "close_with_receipt=") {
			t.Fatalf("unverified report %v, stopped %d", err, stopped)
		}
		return
	}
	if mode == "read during handover" || mode == "missing child id" {
		if err == nil || strings.Contains(out, "close_with_receipt=") {
			t.Fatalf("offered unusable handover: %s", out)
		}
		return
	}
	if err != nil || !strings.Contains(out, answer) || stopped != 0 {
		t.Fatalf("read %q: %v, stopped %d", out, err, stopped)
	}
	_, token, found := strings.Cut(out, "\nclose_with_receipt=")
	if !found || token == "" {
		t.Fatal("missing receipt after full report")
	}
	if claude && mode == "success" {
		mixed, _ := json.Marshal(map[string]any{"name": "sprout", "session_id": receiptChild, "wrap_up": true, "close_with_receipt": token})
		if _, err := receiveHandover(mixed); err == nil || stopped != 0 || notices != 1 {
			t.Fatal("requested and acknowledged in one call")
		}
	}
	if _, err := call("unrelated"); err == nil || stopped != 0 {
		t.Fatal("accepted an unknown receipt")
	}
	if mode != "success" {
		switch mode {
		case "full then changed":
			write(reapDelayPath(), fmt.Sprintf(`{"%s":{"pid":101,"parent":"garden","parent_id":"%s","at":%q}}`, receiptChild, receiptLead, time.Now().Format(time.RFC3339Nano)))
		case "full then todo":
			write(sessions.ListsPath(), `{"sessions":{"sprout":{"lists":{"todos":{"items":[{"id":1,"text":"new work"}]}}}}}`)
		case "receipt expired":
			receipts.Lock()
			old := receipts.byToken[token]
			old.expires = time.Now().Add(-time.Second)
			receipts.byToken[token] = old
			receipts.Unlock()
		case "receipt superseded":
			if _, err := call(""); err != nil {
				t.Fatal(err)
			}
		default:
			if !strings.HasPrefix(mode, "final guard") && !strings.HasPrefix(mode, "late ") {
				change()
			}
		}
		if _, err := call(token); err == nil || stopped != 0 {
			t.Fatalf("accepted stale handover, stopped %d", stopped)
		} else if mode == "final guard comments" && !strings.Contains(err.Error(), "PR comments") {
			t.Fatalf("held for wrong reason: %v", err)
		}
		if _, err := call(token); err == nil || stopped != 0 {
			t.Fatalf("accepted replay, stopped %d", stopped)
		}
		return
	}
	if _, err := call(token); err != nil || stopped != 1 {
		t.Fatalf("close %v, stopped %d", err, stopped)
	}
	if _, err := call(token); err == nil || stopped != 1 {
		t.Fatal("receipt replayed")
	}
}

func TestCompletedReport(t *testing.T) {
	at := time.Now().UTC().Truncate(time.Millisecond)
	data := receiptTurn(at, "Finish.")
	lines := strings.Split(strings.TrimSuffix(data, "\n"), "\n")
	after := func(s string) string {
		return strings.Join(lines[:len(lines)-1], "\n") + "\n" + s + "\n" + lines[len(lines)-1] + "\n"
	}
	abort := `{"type":"event_msg","payload":{"type":"turn_aborted"}}`
	count := `{"type":"event_msg","payload":{"type":"token_count"}}`
	input := `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_image"}]}}`
	for _, tc := range []struct {
		name, data string
		ok         bool
	}{
		{"done", data, true},
		{"trailing accounting", data + count + "\n", true},
		{"old interrupted turn", abort + "\n" + data, true},
		{"truncated", strings.TrimSuffix(data, "\n"), false},
		{"aborted after completion", data + abort + "\n", false},
		{"user item before completion", after(input), false},
		{"user item after completion", data + input + "\n", false},
		{"blank", receiptTurn(at, "  "), false},
		{"oversize", receiptTurn(at, strings.Repeat("x", 8193)), false},
		{"aborted", after(abort), false},
		{"error", after(`{"type":"event_msg","payload":{"type":"error"}}`), false},
		{"partial", data + "{", false},
		{"malformed", after("bad"), false},
		{"mismatched turn", strings.Replace(data, `"turn_id":"turn"`, `"turn_id":"stale"`, 1), false},
		{"mismatched report", strings.Replace(data, "Finish.", "Differ.", 1), false},
		{"no final", strings.Replace(data, "final_answer", "commentary", 1), false},
		{"no start", strings.Replace(data, "task_started", "token_count", 1), false},
		{"older process", data, false},
		{"old idle timestamp", data, false},
		{"interrupted", data + lines[1] + "\n", false},
		{"later shell", data + `{"type":"response_item","payload":{"type":"function_call"}}` + "\n", false},
		{"malformed accounting", data + `{"type":"token_usage_record","payload":null}` + "\n", false},
		{"unknown accounting", data + `{"type":"token_usage_record","payload":{"type":"message","role":"user"}}` + "\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := os.CreateTemp(t.TempDir(), "report")
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err = f.WriteString(tc.data); err != nil {
				t.Fatal(err)
			}
			start, idle := at.Add(-time.Hour), at
			if tc.name == "older process" {
				start = at.Add(time.Second)
			}
			if tc.name == "old idle timestamp" {
				idle = at.Add(-time.Second)
			}
			answer, err := completedReport(f, int64(len(tc.data)), start, idle)
			if (err == nil) != tc.ok || tc.ok && answer != "Finish." {
				t.Fatalf("answer %q, error %v", answer, err)
			}
		})
	}
}
