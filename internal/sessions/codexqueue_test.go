package sessions

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func setupDirectInput(t *testing.T) {
	t.Helper()
	codexHomeFor(t)
	path, queue := state.SettingsPath, CodexQueue
	t.Cleanup(func() { state.SettingsPath, CodexQueue = path, queue })
	state.SettingsPath = filepath.Join(t.TempDir(), "settings.json")
	CodexQueue = func(string, string) error { return nil }
}

func TestDirectCodexInputArrival(t *testing.T) {
	setupDirectInput(t)
	const text = "please review /tmp/secret"
	codexRollout(t, "06-48-00", map[string]any{"id": cxMain, "source": "cli", "cwd": "/work"}, time.Now())
	add := func(at time.Time, kind, role, s string) {
		t.Helper()
		p := map[string]any{"type": "user_message", "message": s}
		if kind == "response_item" {
			p = map[string]any{"type": "message", "role": role, "content": []map[string]string{{"type": "input_text", "text": s}}}
		}
		f, err := os.OpenFile(transcript.CodexRollout(cxMain), os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := json.NewEncoder(f).Encode(map[string]any{"type": kind, "timestamp": at.UTC(), "payload": p}); err != nil {
			t.Fatal(err)
		}
	}
	add(time.Now().Add(-time.Minute), "event_msg", "", text)
	for _, id := range []string{cxMain, cxMain, cxSub} {
		if _, err := DeliverCodex(id, "sprout", text); err != nil {
			t.Fatal(err)
		}
	}
	if data, err := os.ReadFile(inputHoldsPath()); err != nil || bytes.Contains(data, []byte("secret")) {
		t.Fatalf("record contains message or cannot be read: %v", err)
	}
	if err := CheckCodexInputs(cxGuard); err != nil {
		t.Fatal(err)
	}
	blocked := func(id string) {
		t.Helper()
		if err := CheckCodexInputs(id); !errors.Is(err, errInputPending) {
			t.Fatalf("%s no longer protected: %v", id, err)
		}
	}
	blocked(cxMain)
	now := time.Now()
	add(now, "response_item", "assistant", text)
	add(now, "event_msg", "", text+"!")
	blocked(cxMain)
	add(now, "event_msg", "", text)
	add(now, "response_item", "user", text)
	blocked(cxMain)
	add(now, "event_msg", "", text)
	if err := CheckCodexInputs(cxMain); err != nil {
		t.Fatal(err)
	}
	blocked(cxSub)
	// Confirmation persists even if the transcript is later rotated.
	if err := os.Remove(transcript.CodexRollout(cxMain)); err != nil {
		t.Fatal(err)
	}
	if err := CheckCodexInputs(cxMain); err != nil {
		t.Fatal(err)
	}
}

func TestDirectCodexInputRefusal(t *testing.T) {
	setupDirectInput(t)
	calls := 0
	CodexQueue = func(_ string, text string) error {
		calls++
		if err := CheckCodexInputs(cxMain); !errors.Is(err, errInputPending) {
			t.Fatal(err)
		}
		if text == "first" {
			if _, err := DeliverCodex(cxMain, "renamed", "second"); !errors.Is(err, ErrQueueUnconfirmed) {
				t.Fatal(err)
			}
			return errors.New("refused")
		}
		return proc.ErrTimedOut
	}
	if _, err := DeliverCodex(cxMain, "sprout", "first"); !errors.Is(err, ErrUnsent) {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("%d calls", calls)
	}
	holds, err := inputHolds()
	if err != nil || len(holds) != 1 || holds[0].Sending || !bytes.Equal(holds[0].Digest, transcript.CodexInputDigest("second")) {
		t.Fatalf("remaining: %+v %v", holds, err)
	}
	holds[0].At = time.Now().Add(-holdLife)
	if err := state.SaveRecord(inputHoldsPath(), holds); err != nil {
		t.Fatal(err)
	}
	if err := CheckCodexInputs(cxMain); err != nil {
		t.Fatal(err)
	}
}

func TestDirectCodexInputDamagedRecord(t *testing.T) {
	setupDirectInput(t)
	CodexQueue = func(string, string) error { t.Fatal("dispatched without durable reservation"); return nil }
	for _, broken := range []string{"", "null", "{", "[{}]"} {
		if err := os.WriteFile(inputHoldsPath(), []byte(broken), 0600); err != nil {
			t.Fatal(err)
		}
		if err := CheckCodexInputs(cxMain); err == nil {
			t.Fatal("allowed automatic close")
		}
		if _, err := DeliverCodex(cxMain, "sprout", "hello"); !errors.Is(err, ErrUnsent) {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(inputHoldsPath()); err != nil || string(data) != broken {
			t.Fatalf("changed: %q %v", data, err)
		}
	}
}
