package mcp

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
)

// stubClose records each close_session's options; f answers it.
func stubClose(t *testing.T, f func(name string, o sessions.CloseOpts) (string, error)) *[]sessions.CloseOpts {
	t.Helper()
	oldW, oldTell, oldCaller := closeWith, tellCaller, sessions.CallingSession
	var mu sync.Mutex
	var got []sessions.CloseOpts
	var wg sync.WaitGroup
	closeWith = func(name string, o sessions.CloseOpts) (string, error) {
		wg.Add(1)
		defer wg.Done()
		mu.Lock()
		got = append(got, o)
		mu.Unlock()
		return f(name, o)
	}
	t.Cleanup(func() {
		wg.Wait()
		closeWith, tellCaller, sessions.CallingSession = oldW, oldTell, oldCaller
	})
	return &got
}

// A plain close_session gives the session its turn (sessions.Close, not
// forced), two minutes by default, at most 15; it answers once the notice
// is sent and the close carries on in the background.
func TestCloseSessionGivesATurn(t *testing.T) {
	got := stubClose(t, func(n string, o sessions.CloseOpts) (string, error) {
		return "closed " + n + ": it went idle", nil
	})
	text, err := Call("close_session", json.RawMessage(`{"name":"worker"}`), nil)
	if err != nil || text != "closed worker: it went idle" || len(*got) != 1 || (*got)[0].Force || (*got)[0].Timeout != 2*time.Minute {
		t.Fatalf("a turn, two minutes by default: %q %v %+v", text, err, *got)
	}
	Call("close_session", json.RawMessage(`{"name":"worker","graceful":true,"timeout_seconds":99999,"session_id":"s-1"}`), nil)
	if o := (*got)[1]; o.Timeout != 15*time.Minute || o.ID != "s-1" || o.Force {
		t.Errorf("graceful is the default; at most 15 minutes: %+v", o)
	}
	release, finished := make(chan struct{}), make(chan struct{})
	stubClose(t, func(n string, o sessions.CloseOpts) (string, error) {
		o.OnSent(4242)
		<-release
		defer close(finished)
		return "closed " + n, nil
	})
	start := time.Now()
	text, err = Call("close_session", json.RawMessage(`{"name":"worker","timeout_seconds":600}`), nil)
	if err != nil || !strings.Contains(text, "asked worker (pid 4242) to evaluate its todos") || !strings.Contains(text, "after 10m0s") || !strings.Contains(text, "open todos") || !strings.Contains(text, "Codex parent") || !strings.Contains(text, "receipt") || !strings.Contains(text, "duplicate") || time.Since(start) > time.Second {
		t.Errorf("answers once the notice is sent: %q %v", text, err)
	}
	close(release)
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Error("the close never finished in the background")
	}
}

// force goes through Close with Force, at once; the todos answer is passed
// on; a bad combination is refused before anything runs.
func TestCloseSessionForceAndTodos(t *testing.T) {
	got := stubClose(t, func(n string, o sessions.CloseOpts) (string, error) { return "closed " + n, nil })
	if text, err := Call("close_session", json.RawMessage(`{"name":"stuck","force":true,"todos":"leave"}`), nil); err != nil || text != "closed stuck" {
		t.Fatalf("force: %q %v", text, err)
	}
	if o := (*got)[0]; !o.Force || o.Todos != sessions.TodosLeave {
		t.Errorf("force and the answer reach Close: %+v", o)
	}
	if _, err := Call("close_session", json.RawMessage(`{"name":"stuck","force":true,"handover":true}`), nil); err == nil || len(*got) != 1 {
		t.Errorf("force with handover is refused: %v", err)
	}
	Call("close_session", json.RawMessage(`{"name":"w","handover":true,"todos":"move"}`), nil)
	if o := (*got)[1]; !o.RequireParent || o.Todos != sessions.TodosMove {
		t.Errorf("handover requires a parent; move passed on: %+v", o)
	}
}

// A close held by open todos after the notice went out tells the calling
// session (when it isn't the parent, which Close tells itself).
func TestCloseSessionHeldTellsTheCaller(t *testing.T) {
	told := make(chan string, 1)
	stubClose(t, func(n string, o sessions.CloseOpts) (string, error) {
		o.OnSent(7)
		time.Sleep(20 * time.Millisecond)
		return "", &sessions.OpenTodosError{Name: n, Items: []sessions.Item{{ID: 3, Text: "write the docs"}}, Parent: "lead"}
	})
	sessions.CallingSession = func() (sessions.Caller, bool) { return sessions.Caller{ID: "id-boss", Name: "boss"}, true }
	tellCaller = func(c sessions.Caller, text string) { told <- c.Name + ": " + text }
	if _, err := Call("close_session", json.RawMessage(`{"name":"worker"}`), nil); err != nil {
		t.Fatal(err)
	}
	select {
	case m := <-told:
		for _, want := range []string{"boss: not closed: worker still has 1 open todo(s)", "#3 write the docs", `"move"`, `"leave"`, "Ask the user"} {
			if !strings.Contains(m, want) {
				t.Errorf("the caller's notice lacks %q: %s", want, m)
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the caller was never told")
	}
	// A failure that comes back at once is the call's error.
	stubClose(t, func(string, sessions.CloseOpts) (string, error) {
		return "", errors.New("no running session named nobody")
	})
	if _, err := Call("close_session", json.RawMessage(`{"name":"nobody"}`), nil); err == nil || !strings.Contains(err.Error(), "no running session") {
		t.Errorf("a refusal comes straight back: %v", err)
	}
}

func TestCloseSessionReleasesOnlyTheWaitingCodexParent(t *testing.T) {
	for _, mode := range []string{"queued", "unknown", "different parent", "different provider", "unknown caller"} {
		t.Run(mode, func(t *testing.T) {
			deadline := time.Date(2026, 12, 26, 12, 0, 0, 123456789, time.UTC)
			caller := sessions.Caller{ID: "p", Kind: "codex", Name: "parent"}
			pending := true
			switch mode {
			case "different parent":
				caller.ID = "other"
				pending = false
			case "different provider":
				caller.Kind = "claude"
				pending = false
			case "unknown caller":
				caller.ID = ""
				pending = false
			}
			finish := make(chan struct{})
			release := make(chan struct{})
			stubClose(t, func(_ string, o sessions.CloseOpts) (string, error) {
				defer close(finish)
				if o.OnReceiptWait == nil {
					return "", errors.New("no progress handler")
				}
				o.OnReceiptWait(sessions.ReceiptWait{ParentID: "p", Deadline: deadline, Uncertain: mode == "unknown"})
				if pending {
					<-release
				}
				return "finished", nil
			})
			sessions.CallingSession = func() (sessions.Caller, bool) { return caller, caller.ID != "" }
			result, err := Call("close_session", json.RawMessage(`{"name":"worker"}`), nil)
			close(release)
			<-finish
			if err != nil {
				t.Fatal(err)
			}
			if !pending {
				if result != "finished" {
					t.Fatalf("caller lost the final outcome: %s", result)
				}
				return
			}
			want := "queued for this session"
			if mode == "unknown" {
				want = "did not confirm acceptance"
			}
			for _, text := range []string{want, "still open", "after this turn", deadline.Format(time.RFC3339Nano), "duplicate"} {
				if !strings.Contains(result, text) {
					t.Errorf("missing %q in %s", text, result)
				}
			}
			if mode == "unknown" && strings.Contains(result, "is queued") {
				t.Errorf("assumed acceptance: %s", result)
			}
		})
	}
}
