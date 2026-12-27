package mcp

import (
	"encoding/json"
	"errors"
	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
	"os"
	"strings"
	"testing"
	"time"
)

func TestCodexReapEligibility(t *testing.T) {
	c := reapContext{threads: func(string) []string { return nil }}
	r := idleRow("sprout")
	r.Status, r.Kind, r.PID, r.IdleSeconds = "idle", "codex", 123, 600
	for _, bucket := range []string{BucketIdle, BucketDone} {
		r.Bucket = bucket
		if why := reapBlock(r, c, DefaultReapAfter); why != "" {
			t.Fatal(why)
		}
	}
	for _, change := range []func(*TriageRow){
		func(x *TriageRow) { x.IdleSeconds-- },
		func(x *TriageRow) { x.Parent = "" },
		func(x *TriageRow) { x.Status = "waiting" },
		func(x *TriageRow) { x.Status = "busy" },
		func(x *TriageRow) { x.Tasks++ },
		func(x *TriageRow) { x.Subagents++ },
		func(x *TriageRow) { x.TodosOpen++ },
		func(x *TriageRow) { x.TodosOpen++; x.TodosBlocked++ },
		func(x *TriageRow) { x.OpenPRs = []TriagePR{{}} },
	} {
		x := r
		change(&x)
		if reapBlock(x, c, DefaultReapAfter) == "" {
			t.Fatalf("allowed %+v", x)
		}
	}
}

func TestCodexReapClaims(t *testing.T) {
	old := state.SettingsPath
	state.SettingsPath = t.TempDir() + "/settings.json"
	t.Cleanup(func() { state.SettingsPath = old })
	for _, data := range []string{"{", `{"claims":{"pr":[{"thread":"sprout"}]}}`, `{"threads":{"topic":[{"session":"sprout"}]}}`} {
		if err := os.WriteFile(github.ClaimsPath(), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if codexClaims("sprout") == nil {
			t.Fatal(data)
		}
	}
}

func TestCodexWrap(t *testing.T) {
	if result, err := wrapResult(nil, "notice", "mark"); err != nil || result != "" {
		t.Fatal("queue acceptance alone")
	}
	for _, mode := range []string{"success", "notice timeout", "abort", "wrong turn", "other user", "no marker", "queue failed", "delivery failed", "unconfirmed receipt", "new work", "identity changed", "usage before", "usage after", "usage partial", "usage then work", "usage wrong file", "usage rewrite", "usage then lost identity", "usage then changed at stop", "usage and new response", "usage then bad record", "usage oversized"} {
		t.Run(mode, func(t *testing.T) {
			path := t.TempDir() + "/rollout"
			f, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			emit := func(kind, turn, msg, last string) {
				if err := json.NewEncoder(f).Encode(map[string]any{"type": "event_msg", "payload": map[string]string{"type": kind, "turn_id": turn, "message": msg, "last_agent_message": last}}); err != nil {
					t.Fatal(err)
				}
			}
			emit("task_complete", "old", "", "old answer")
			failed := errors.New("failed")
			queue := func(id, notice string) error {
				if mode == "queue failed" {
					return failed
				}
				_, tail, _ := strings.Cut(notice, "exactly ")
				answer := strings.Fields(tail)[0] + " all done"
				turn := "one"
				emit("task_started", turn, "", "")
				if mode == "other user" {
					notice = "new task"
				}
				emit("user_message", turn, notice, "")
				if mode == "abort" {
					emit("turn_aborted", turn, "", "")
				}
				if mode == "wrong turn" {
					turn = "two"
				}
				if mode == "no marker" {
					answer = "unable"
				}
				emit("task_complete", turn, "", answer)
				if mode == "usage before" {
					emit("token_count", turn, "", "")
				}
				if mode == "notice timeout" {
					return errors.Join(proc.ErrTimedOut, failed)
				}
				return nil
			}
			sent, closed := false, false
			checksAfterReceipt := 0
			check := func(d time.Duration, _ string) error {
				if sent {
					checksAfterReceipt++
				}
				if checksAfterReceipt == 2 && mode == "usage then changed at stop" {
					emit("task_started", "next", "", "")
				}
				if sent && (mode == "identity changed" || mode == "usage then lost identity" && checksAfterReceipt == 2) {
					return failed
				}
				return nil
			}
			send := func(body string, remaining time.Duration) error {
				sent = true
				if remaining <= 0 || body != "all done" {
					t.Fatal(body)
				}
				if mode == "unconfirmed receipt" {
					return errors.New("queue accepted but parent receipt missing")
				}
				if mode == "delivery failed" {
					return failed
				}
				if strings.HasPrefix(mode, "usage ") && mode != "usage before" {
					if mode == "usage rewrite" {
						if _, err := f.WriteAt([]byte(" "), 0); err != nil {
							t.Fatal(err)
						}
					}
					emit("token_count", "one", "", "")
					if mode == "usage wrong file" {
						if err := os.Rename(path, path+".old"); err != nil {
							t.Fatal(err)
						}
						data, err := os.ReadFile(path + ".old")
						if err != nil {
							t.Fatal(err)
						}
						if err = os.WriteFile(path, data, 0600); err != nil {
							t.Fatal(err)
						}
					}
					switch mode {
					case "usage and new response":
						if _, err := f.WriteString("{\"type\":\"response_item\",\"payload\":{\"type\":\"token_count\"}}\n"); err != nil {
							t.Fatal(err)
						}
					case "usage then bad record":
						if _, err := f.WriteString("{}\n"); err != nil {
							t.Fatal(err)
						}
					case "usage oversized":
						emit("token_count", "one", strings.Repeat("x", 1<<20), "")
					}
					if mode == "usage partial" {
						if _, err := f.WriteString("{"); err != nil {
							t.Fatal(err)
						}
					}
				}
				if mode == "new work" || mode == "usage then work" {
					emit("task_started", "two", "", "")
				}
				return nil
			}
			stop := func(guard func() error) (string, error) {
				if err := guard(); err != nil {
					return "", err
				}
				closed = true
				return "closed", nil
			}
			_, err = codexWrap(path, "sprout", "idle", "tree", queue, check, time.Minute, send, stop)
			if mode == "usage after" && checksAfterReceipt != 2 {
				t.Errorf("live guard ran %d times after receipt", checksAfterReceipt)
			}
			if closed != (mode == "success" || mode == "notice timeout" || mode == "usage before" || mode == "usage after") || closed != (err == nil) || closed && !sent {
				t.Fatalf("closed %v sent %v err %v", closed, sent, err)
			}
		})
	}
}

func TestReapCodexThroughFinalGuard(t *testing.T) {
	for _, tc := range []struct{ mode, want string }{
		{"damaged pin", "unreadable lists or marks"}, {"damaged todo", "unreadable lists or marks"}, {"late broken pin", "unreadable lists or marks"}, {"early inbox", "unread inbox"}, {"queued PR", "queued Codex message"}, {"verified pin", "pinned"},
		{"full parent queue", "parent refused handover"}, {"full child queue", "queue is full"},
		{"queued human", "queued"}, {"uncertain human", "queued"}, {"refused human", ""},
		{"parent busy", "parent"}, {"parent waiting", "parent"}, {"parent input", "queued"},
		{"replacement parent", "unverified or ambiguous parent process"}, {"merged", ""}, {"nothing left", ""}, {"still waiting", "external"}, {"late usage", ""}, {"early usage", ""}, {"user item", ""}, {"lost rollout", "unconfirmed"}, {"renamed blocked", "blocked todos"}, {"renamed open", "open todo"}, {"open", "PR claim"}, {"unknown", "PR claim"}, {"closed", "PR claim"}, {"copies", "ambiguous child"}, {"stale", "no newer"}, {"changed", "process identity changed"}, {"work", "thread claim"}, {"mismatch", "idle time differs"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			realPins := pinnedSessions
			stubReap(t)
			pinnedSessions = realPins
			home := t.TempDir()
			listSetup(t, sessions.Caller{}, false)
			t.Setenv("HOME", home)
			t.Setenv("CLAUDE_CONFIG_DIR", home)
			settings, marks, root := state.SettingsPath, state.MarksPath, transcript.CodexHome
			live, tty, queue, stop, prs := liveSessions, proc.TTYOf, sessions.CodexQueue, closeReapedCodex, ownedPRs
			t.Cleanup(func() {
				state.SettingsPath, state.MarksPath, transcript.CodexHome = settings, marks, root
				liveSessions, proc.TTYOf, sessions.CodexQueue, closeReapedCodex, ownedPRs = live, tty, queue, stop, prs
			})
			state.SettingsPath, state.MarksPath = home+"/settings.json", home+"/marks.json"
			transcript.CodexHome = func() string { return home }
			ownedPRs = func(time.Time) map[string][]github.PRRow { return nil }
			proc.TTYOf = func(int) string { return "tty1" }
			const id = "11111111-1111-1111-1111-111111111111"
			dir := home + "/sessions/2026/01/01"
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			path := dir + "/rollout-example-" + id + ".jsonl"
			write := func(path, data string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			const lead = "22222222-2222-2222-2222-222222222222"
			switch tc.mode {
			case "damaged pin":
				write(state.MarksPath, `{"pinned":["`+id+`",7]}`)
			case "verified pin":
				write(state.MarksPath, `{"pinned":["`+id+`"]}`)
			case "damaged todo":
				write(sessions.ListsPath(), `{"sessions":{"sprout":{"lists":{"todos":{"items":"bad"}}}}}`)
			}
			parentPath := dir + "/rollout-parent-" + lead + ".jsonl"
			write(parentPath, `{"type":"session_meta","payload":{"id":"`+lead+`","source":"cli"}}`+"\n")
			write(sessions.ParentsPath(), `{"parents":{"sprout":{"child":"sprout","parent":"garden","parent_id":"`+lead+`","parent_kind":"codex"}}}`)
			write(github.ClaimsPath(), `{"claims":{"pr":[{"thread":"`+id+`"}]}}`)
			status := "merged"
			if tc.mode == "open" || tc.mode == "closed" || tc.mode == "unknown" {
				status = tc.mode
			}
			write(github.PRWatchStatePath(), `{"prs":{"pr":{"state":"`+status+`"}}}`)
			f, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			at := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
			emit := func(kind string, payload map[string]any) {
				if err := json.NewEncoder(f).Encode(map[string]any{"timestamp": at, "type": kind, "payload": payload}); err != nil {
					t.Fatal(err)
				}
			}
			emit("session_meta", map[string]any{"id": id, "timestamp": at, "source": "cli", "runtime_workspace_roots": []string{state.LaunchDir() + "/sprout"}})
			emit("response_item", map[string]any{"type": "message", "role": "assistant", "content": []map[string]string{{"text": "Done."}}})
			emit("event_msg", map[string]any{"type": "task_complete", "turn_id": "old"})
			start := at.Add(-time.Hour).Format(time.ANSIC)
			sent, closed := false, false
			liveSessions = func() map[string]sessions.LiveSession {
				child := sessions.LiveSession{PID: 101, Start: start, Codex: true, Stat: sessions.CodexStat(path)}
				if tc.mode == "copies" {
					child.Copies = []int{103}
				}
				if tc.mode == "mismatch" {
					child.Stat.Since = child.Stat.Since.Add(time.Millisecond)
				}
				if sent && tc.mode == "changed" {
					child.Start = "different"
				}
				parentID := lead
				if tc.mode == "replacement parent" {
					parentID = "33333333-3333-3333-3333-333333333333"
				}
				parent := sessions.LiveSession{PID: 102, Start: start, Codex: true, Stat: sessions.SessionStat{Name: "garden", Status: "idle"}}
				switch tc.mode {
				case "parent busy":
					parent.Stat.Status = "busy"
				case "parent waiting":
					parent.Stat.Status = "waiting"
				}
				if sent {
					parent.Stat.Status = "busy" // Taking the handover starts a turn.
				}
				return map[string]sessions.LiveSession{id: child, parentID: parent}
			}
			oldLive, oldPs := sessions.LiveCodexSessions, proc.PsAll
			t.Cleanup(func() { sessions.LiveCodexSessions, proc.PsAll = oldLive, oldPs })
			sessions.LiveCodexSessions = liveSessions
			proc.PsAll = func() (string, error) {
				return "102 tty2 /bin/codex --add-dir " + state.LaunchDir() + "/garden task\n", nil
			}
			sessions.CodexQueue = func(target, msg string) error {
				if tc.mode == "replacement parent" || strings.HasPrefix(tc.mode, "parent ") {
					t.Fatal("queued despite unavailable parent")
				}
				if target == lead && tc.mode == "full parent queue" || target == id && tc.mode == "full child queue" {
					return sessions.ErrCodexQueueFull
				}
				if target == lead {
					if !strings.Contains(msg, "Agent data") {
						t.Fatal("missing agent label")
					}
					if tc.mode == "lost rollout" {
						return os.Truncate(parentPath, 0)
					}
					out, err := os.OpenFile(parentPath, os.O_WRONLY|os.O_APPEND, 0600)
					if err != nil {
						t.Fatal(err)
					}
					defer out.Close()
					receipt := map[string]any{"type": "event_msg", "payload": map[string]string{"type": "user_message", "message": msg}}
					if tc.mode == "user item" {
						receipt = map[string]any{"type": "response_item", "payload": map[string]any{
							"type": "message", "role": "user", "content": []map[string]string{{"type": "input_text", "text": msg}},
						}}
					}
					if err := json.NewEncoder(out).Encode(receipt); err != nil {
						t.Fatal(err)
					}
					sent = true
					if !strings.Contains(msg, "All done.") {
						t.Fatal("wrong handover")
					}
					if tc.mode == "late usage" {
						emit("event_msg", map[string]any{"type": "token_count"})
					}
					if tc.mode == "work" {
						write(github.ClaimsPath(), `{"threads":{"topic":[{"session":"`+id+`"}]}}`)
					}
					return nil
				}
				if target != id {
					t.Fatal(target)
				}
				_, tail, _ := strings.Cut(msg, "exactly ")
				answer := strings.Fields(tail)[0] + " All done."
				switch tc.mode {
				case "nothing left":
					answer += " Nothing for you to do."
				case "still waiting":
					answer += " Nothing for you to do. CI is running."
				}
				if tc.mode != "stale" {
					at = time.Now().UTC().Truncate(time.Millisecond)
				}
				emit("event_msg", map[string]any{"type": "task_started", "turn_id": "new"})
				emit("event_msg", map[string]any{"type": "user_message", "message": msg})
				emit("response_item", map[string]any{"type": "message", "role": "assistant", "phase": "final_answer", "content": []map[string]string{{"type": "output_text", "text": answer}}})
				emit("event_msg", map[string]any{"type": "task_complete", "turn_id": "new", "last_agent_message": answer})
				if tc.mode == "early usage" {
					emit("event_msg", map[string]any{"type": "token_count"})
				}
				return nil
			}
			closeReapedCodex = func(name string, pid int, thread string, guard func() error) (string, error) {
				if !sent || name != "sprout" || pid != 101 || thread != id {
					t.Fatal("wrong close target or order")
				}
				if strings.HasSuffix(tc.mode, " human") {
					sessions.CodexQueue = func(thread, text string) error {
						if thread != id || text != "more work" {
							t.Fatal("wrong human queue")
						}
						if e := guard(); e == nil || !strings.Contains(e.Error(), "queued") {
							t.Errorf("unprotected while queue runs: %v", e)
						}
						switch tc.mode {
						case "uncertain human":
							return proc.ErrTimedOut
						case "refused human":
							return errors.New("offline")
						}
						return nil
					}
					_, err := sessions.DeliverCodex(id, name, "more work")
					if (err == nil) != (tc.mode == "queued human") {
						t.Fatalf("queue result: %v", err)
					}
				}
				if tc.mode == "queued PR" {
					sessions.CodexQueue = func(thread, text string) error {
						if thread != id || !strings.Contains(text, "merged") {
							t.Fatal("wrong PR notice")
						}
						if err := checkInbox(id); err == nil {
							t.Error("could pass final check even during queue command")
						}
						return nil
					}
					if err := github.SendPRNotice(github.PRClaim{Session: id, Thread: id, Name: name, Kind: "codex"}, "merged"); err != nil {
						t.Fatal(err)
					}
				}
				if tc.mode == "late broken pin" {
					write(state.MarksPath, `{"pinned":["`+id+`",7]}`)
				}
				if err := guard(); err != nil {
					return "", err
				}
				closed = true
				return "closed", nil
			}
			r := idleRow("sprout")
			r.Kind, r.Session, r.Parent, r.PID = "codex", id, "garden", 101
			renamed := strings.HasPrefix(tc.mode, "renamed ")
			if renamed {
				item := sessions.Item{ID: 1, Text: "finish the review"}
				blocked := 0
				if tc.mode == "renamed blocked" {
					item.BlockedBy = []sessions.Blocker{{Text: "reviewer approval", At: time.Now()}}
					blocked = 1
				}
				owner := func(ownerID string, items ...sessions.Item) *sessions.SessionLists {
					return &sessions.SessionLists{OwnerID: ownerID, Lists: map[string]*sessions.List{sessions.DefaultList: {Items: items}}}
				}
				data, err := json.Marshal(sessions.ListsFile{Sessions: map[string]*sessions.SessionLists{
					"sprout": owner(id), "old-sprout": owner(id, item), "unrelated": owner("different", item),
				}})
				if err != nil {
					t.Fatal(err)
				}
				write(sessions.ListsPath(), string(data))
				convs := []transcript.Conversation{{SessionID: id, Kind: transcript.KindCodex, Title: "sprout", IsCustomTitle: true}}
				found := false
				for _, s := range SessionRows(convs, liveSessions(), false, time.Now()) {
					if s.Session != id {
						continue
					}
					found = true
					if s.TodosOpen != 1 || s.TodosBlocked != blocked {
						t.Errorf("session counts %d/%d, want 1/%d", s.TodosOpen, s.TodosBlocked, blocked)
					}
				}
				if !found {
					t.Fatal("worker missing from live sessions")
				}
				if got := sessions.LoadLists().OpenFor("sprout", id, sessions.DefaultList); got != 1 {
					t.Errorf("report has %d open items, want 1", got)
				}
			}
			if tc.mode == "early inbox" {
				if err := withMessages(func(s *msgStore) bool {
					s.Messages = []storedMsg{{ID: "m-new", At: time.Now(), To: msgParty{ID: id, Kind: "codex"}, Text: "new request"}}
					return true
				}); err != nil {
					t.Fatal(err)
				}
				sessions.CodexQueue = func(string, string) error { t.Fatal("sent a notice despite the inbox hold"); return nil }
			}
			if tc.mode == "parent input" {
				q := sessions.CodexQueue
				sessions.CodexQueue = func(string, string) error { return nil }
				if _, err := sessions.DeliverCodex(lead, r.Parent, "new work"); err != nil {
					t.Fatal(err)
				}
				sessions.CodexQueue = q
			}
			_, err = reapCodex(r, DefaultReapAfter, "idle")
			var refused *refusedReport
			if tc.mode == "full parent queue" {
				conv, parseErr := transcript.ParseCodexFile(path, time.Time{}, 0)
				if parseErr != nil || conv == nil || !errors.As(err, &refused) || refused.fingerprint != reportFingerprint(lastFrom(*conv)) {
					t.Fatalf("missing refused report fingerprint: %v, %v", err, parseErr)
				}
			} else if errors.As(err, &refused) {
				t.Fatal("marked an unverified report as refused")
			}
			if errors.Is(err, errParentQueueFull) != (tc.mode == "full parent queue") {
				t.Fatalf("wrong refusal for %s: %v", tc.mode, err)
			}
			preflightClaim := tc.mode == "open" || tc.mode == "unknown" || tc.mode == "closed"
			if errors.Is(err, errDeferredBeforeNotice) != (preflightClaim || tc.mode == "early inbox" || tc.mode == "replacement parent" || strings.HasPrefix(tc.mode, "parent ")) {
				t.Errorf("wrong retry decision for %s: %v", tc.mode, err)
			}
			if tc.mode == "nothing left" {
				saved, err := transcript.ParseCodexFile(path, time.Time{}, 0)
				if err != nil || saved == nil || !strings.HasPrefix(lastFrom(*saved), "HANDOVER-") {
					t.Error("classification changed the original transcript")
				}
			}
			if renamed && sent {
				t.Error("tried to close a renamed child with an outstanding todo")
			}
			if closed != (tc.want == "") || (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("closed=%v err=%v", closed, err)
			}
		})
	}
}
