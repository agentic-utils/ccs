package mcp

import (
	"encoding/json"
	"errors"
	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/state"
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
		if noCodexClaims("sprout") {
			t.Fatal(data)
		}
	}
}

func TestCodexWrap(t *testing.T) {
	if result, err := wrapResult(nil, "notice", "mark"); err != nil || result != "" {
		t.Fatal("queue acceptance alone")
	}
	for _, mode := range []string{"success", "abort", "wrong turn", "other user", "no marker", "queue failed", "delivery failed", "unconfirmed receipt", "new work", "identity changed"} {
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
				return nil
			}
			sent, closed := false, false
			check := func(d time.Duration) error {
				if sent && mode == "identity changed" {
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
				if mode == "new work" {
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
			if closed != (mode == "success") || closed != (err == nil) || closed && !sent {
				t.Fatalf("closed %v sent %v err %v", closed, sent, err)
			}
		})
	}
}
