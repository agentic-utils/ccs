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
	add := directInputFixture(t)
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

func directInputFixture(t *testing.T) func(time.Time, string, string, string) {
	t.Helper()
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

	return add
}

func TestDirectCodexInputRotation(t *testing.T) {
	for _, mode := range []string{"first", "second", "overlap", "replay", "event only"} {
		t.Run(mode, func(t *testing.T) {
			setupDirectInput(t)
			add := directInputFixture(t)
			first, second := "alpha", "beta"
			if mode == "second" {
				first, second = second, first
			}
			if mode == "replay" {
				second = first
			}
			for _, s := range []string{first, second} {
				if _, err := DeliverCodex(cxMain, "sprout", s); err != nil {
					t.Fatal(err)
				}
			}
			stamp := time.Now().UTC().Truncate(time.Millisecond)
			if mode == "overlap" {
				if err := changeInputHolds(func(h []codexInputHold) ([]codexInputHold, error) { h[1].Sending = true; return h, nil }); err != nil {
					t.Fatal(err)
				}
			}
			add(stamp, "event_msg", "", "alpha")
			add(stamp, "response_item", "user", "alpha")
			if err := CheckCodexInputs(cxMain); !errors.Is(err, errInputPending) {
				t.Fatalf("first receipt cleared both: %v", err)
			}
			if mode == "overlap" {
				if err := changeInputHolds(func(h []codexInputHold) ([]codexInputHold, error) {
					for i := range h {
						h[i].Sending = false
					}
					return h, nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			if mode != "replay" {
				holds, err := inputHolds()
				if err != nil || len(holds) != 1 || !bytes.Equal(holds[0].Digest, transcript.CodexInputDigest("beta")) {
					t.Fatalf("expected only beta to remain: %+v %v", holds, err)
				}
			}
			// A restarted watcher may now have only the second segment.
			add = directInputFixture(t)
			if mode == "replay" {
				if err := changeInputHolds(func(h []codexInputHold) ([]codexInputHold, error) { h[0].At = time.Now().Add(-holdLife); return h, nil }); err != nil {
					t.Fatal(err)
				}
				add(stamp, "response_item", "user", "alpha")
				add(stamp, "event_msg", "", "alpha")
				if err := CheckCodexInputs(cxMain); !errors.Is(err, errInputPending) {
					t.Fatalf("one replay cleared two sends: %v", err)
				}
				add(stamp, "event_msg", "", "alpha")
			} else {
				add(stamp, "event_msg", "", "beta")
				if mode != "event only" {
					add(stamp, "response_item", "user", "beta")
				}
			}
			if err := CheckCodexInputs(cxMain); err != nil {
				t.Fatalf("lost earlier confirmation: %v", err)
			}
			if mode == "event only" {
				if c, err := transcript.ParseCodexFile(transcript.CodexRollout(cxMain), time.Time{}, 0); err != nil || c != nil {
					t.Fatal("displayed an empty conversation", err)
				}
			}
			if holds, err := inputHolds(); err != nil || len(holds) != 0 {
				t.Fatalf("unneeded receipts still saved: %+v %v", holds, err)
			}
		})
	}
}

func TestDirectCodexInputNewerSnapshot(t *testing.T) {
	setupDirectInput(t)
	add := directInputFixture(t)
	send := func() {
		t.Helper()
		if err := queueDirectInput(cxMain, "hello"); err != nil {
			t.Fatal(err)
		}
	}
	send()
	old, err := inputHolds()
	if err != nil {
		t.Fatal(err)
	}
	send()
	stamp := time.Now()
	add(stamp, "event_msg", "", "hello")
	if err := checkCodexInputs(cxMain, old); !errors.Is(err, errInputPending) {
		t.Fatalf("stale check cleared a new send: %v", err)
	}
	if err := CheckCodexInputs(cxMain); !errors.Is(err, errInputPending) {
		t.Fatalf("one receipt counted twice: %v", err)
	}
	add(stamp, "event_msg", "", "hello")
	if err := CheckCodexInputs(cxMain); err != nil {
		t.Fatal(err)
	}
}

// A popular message should not retain a chain of every earlier receipt
// just because one more copy is still pending.
func TestDirectCodexInputOverlapWindow(t *testing.T) {
	at := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	expired := at.Add(-holdLife)
	h := func(key string, sent, receipt time.Time) codexInputHold {
		return codexInputHold{Key: key, Thread: cxMain, Digest: transcript.CodexInputDigest("next"), At: sent, Arrived: receipt}
	}
	var saved []codexInputHold
	for i := 1; i <= 1000; i++ {
		saved = append(saved, h("old", at.Add(-time.Minute), at.Add(-time.Duration(i)*time.Millisecond)))
	}
	// Preserve both occurrences at the exact millisecond of the oldest
	// pending input, even if the send they belonged to has aged out.
	saved = append(saved,
		h("later", at.Add(time.Second), time.Time{}),
		h("expired", expired, time.Time{}),
		h("first", expired, at),
		h("second", at.Add(-time.Minute), at),
		h("earliest", at.Add(998*time.Microsecond), time.Time{}),
		h("recent", at, at.Add(time.Minute)))
	unrelated := h("unrelated", at.Add(-2*time.Minute), time.Time{})
	unrelated.Thread = "other"
	saved = append(saved, unrelated)
	otherText := h("different", at.Add(-2*time.Minute), time.Time{})
	otherText.Digest = transcript.CodexInputDigest("other")
	saved = append(saved, otherText)
	kept := trimInputHolds(saved)
	want := []string{"later", "first", "second", "earliest", "recent", "unrelated", "different"}
	if len(kept) != len(want) {
		t.Fatalf("kept %d input records, want %d", len(kept), len(want))
	}
	for i, w := range want {
		if kept[i].Key != w {
			t.Fatalf("at %d got %q, want %q", i, kept[i].Key, w)
		}
	}
	kept[3].Arrived = at.Add(2 * time.Second)
	kept = trimInputHolds(kept)
	if len(kept) != 5 || kept[1].Key != "earliest" || kept[2].Key != "recent" {
		t.Fatalf("unchanged overlap after arrival: %v", kept)
	}
}

func TestDirectCodexPairedReceiptAfterRotation(t *testing.T) {
	for _, order := range []string{"event", "response", "separate", "same millisecond"} {
		t.Run(order, func(t *testing.T) {
			setupDirectInput(t)
			add := directInputFixture(t)
			for range 2 {
				if err := queueDirectInput(cxMain, "next"); err != nil {
					t.Fatal(err)
				}
			}
			at := time.Now().UTC().Add(time.Second).Truncate(time.Millisecond)
			later := at.Add(2 * time.Millisecond)
			first, last := "event_msg", "response_item"
			if order == "response" {
				first, last = last, first
			}
			if order == "same millisecond" {
				later = at
			}
			pending := func() {
				t.Helper()
				if err := CheckCodexInputs(cxMain); !errors.Is(err, errInputPending) {
					t.Fatalf("one input released both messages: %v", err)
				}
			}
			add(at, first, "user", "next")
			if order == "separate" {
				pending()
			}
			add(later, last, "user", "next")
			pending()
			add = directInputFixture(t)
			add(later, last, "user", "next")
			pending()
			add(later, last, "user", "next")
			if err := CheckCodexInputs(cxMain); err != nil {
				t.Fatalf("missed a genuine second occurrence: %v", err)
			}
		})
	}
}

func TestDirectCodexOverlapWithLaterCounterpart(t *testing.T) {
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	old := codexInputHold{Key: "seen", Thread: cxMain, At: at.Add(-holdLife), Digest: transcript.CodexInputDigest("ok"), Arrived: at.Add(-time.Second), Other: at}
	pending := codexInputHold{Key: "pending", Thread: cxMain, At: at.Add(500 * time.Microsecond), Digest: old.Digest}
	if got := trimInputHolds([]codexInputHold{old, pending}); len(got) != 2 {
		t.Fatal("lost a possible replay")
	}
	pending.At = at.Add(time.Millisecond)
	if got := trimInputHolds([]codexInputHold{old, pending}); len(got) != 1 || got[0].Key != "pending" {
		t.Fatal("kept an obsolete pair")
	}
}
