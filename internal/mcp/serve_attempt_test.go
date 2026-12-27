package mcp

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
)

func confirmAttempt(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	_, tail, ok := strings.Cut(w.Body.String(), `name="attempt" value="`)
	if !ok || w.Code != http.StatusOK {
		t.Errorf("no attempt on confirmation page (HTTP %d)", w.Code)
		return ""
	}
	id, _, _ := strings.Cut(tail, `"`)
	return id
}

func confirmedForm(t *testing.T, s *server, form url.Values) url.Values {
	t.Helper()
	f := url.Values{}
	for k, v := range form {
		f[k] = v
	}
	f.Del("confirm")
	f.Del("attempt")
	f.Set("attempt", confirmAttempt(t, postAct(t, s, f)))
	f.Set("confirm", "yes")
	return f
}

func postConfirmed(t *testing.T, s *server, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	return postAct(t, s, confirmedForm(t, s, form))
}

func TestServeConfirmationReplay(t *testing.T) {
	for _, mode := range []string{"success", "refused", "timeout", "concurrent"} {
		t.Run(mode, func(t *testing.T) {
			s, _ := testServer(t, true, nil)
			oldLive, oldDeliver := liveSessions, deliverCodex
			t.Cleanup(func() { liveSessions, deliverCodex = oldLive, oldDeliver })
			liveSessions = func() map[string]sessions.LiveSession {
				return map[string]sessions.LiveSession{"s-1": {PID: 42, Codex: true}}
			}
			entered, release := make(chan struct{}), make(chan struct{})
			var calls atomic.Int32
			deliverCodex = func(id, name, text string) (string, error) {
				if calls.Add(1) == 1 && mode == "concurrent" {
					close(entered)
					<-release
				}
				switch mode {
				case "refused":
					return "refused", errors.Join(sessions.ErrUnsent, errors.New("rejected by stub"))
				case "timeout":
					return sessions.CodexQueueUnconfirmed, sessions.ErrQueueUnconfirmed
				}
				return "Queued for worker", nil
			}
			f := confirmedForm(t, s, url.Values{"action": {"send"}, "id": {"s-1"}, "name": {"worker"}, "text": {"one\ntwo"}})
			f.Set("text", "one\r\ntwo")
			var orig *httptest.ResponseRecorder
			if mode == "concurrent" {
				ch := make(chan *httptest.ResponseRecorder, 1)
				go func() { ch <- postAct(t, s, f) }()
				select {
				case <-entered:
				case <-time.After(3 * time.Second):
					close(release)
					t.Fatal("first send did not start")
				}
				other := postAct(t, s, f)
				close(release)
				orig = <-ch
				if other.Code != http.StatusAccepted || !strings.Contains(other.Body.String(), "Already processing") {
					t.Errorf("second confirmation during send: %d", other.Code)
				}
			} else {
				orig = postAct(t, s, f)
			}
			replay := postAct(t, s, f)
			want, code := "Queued for worker", http.StatusOK
			if mode == "timeout" {
				want = "Delivery unconfirmed"
			}
			if mode == "refused" {
				want = "rejected by stub"
				code = http.StatusConflict
			}
			if calls.Load() != 1 || orig.Code != code || replay.Code != code || !strings.Contains(orig.Body.String(), want) || !strings.Contains(replay.Body.String(), want) {
				t.Fatalf("duplicate or changed outcome: %d calls, HTTP %d then %d", calls.Load(), orig.Code, replay.Code)
			}
			// The same text on a new confirmation is a separate request.
			postConfirmed(t, s, f)
			if calls.Load() != 2 {
				t.Fatalf("fresh send made %d calls in all", calls.Load())
			}
		})
	}
}

func TestServeSocketConfirmationOutcome(t *testing.T) {
	for _, mode := range []string{"dial", "write", "close"} {
		t.Run(mode, func(t *testing.T) {
			s, _ := testServer(t, true, nil)
			stubSend(t, "idle")
			calls := 0
			sendEnvelope = func(path, token, sender, note, text string, replyTo bool) (string, error) {
				calls++
				if replyTo {
					t.Fatal("the phone must not request a receipt")
				}
				if mode == "dial" {
					return "", errors.Join(sessions.ErrNotConnected, errors.New("socket detail"))
				}
				return "synthetic-id", errors.New(mode + " socket detail")
			}
			form := confirmedForm(t, s, url.Values{"action": {"send"}, "id": {"s-1"}, "name": {"worker"}, "text": {"private words"}})
			before := activityLog(t)
			for range 2 {
				w := postAct(t, s, form)
				body := w.Body.String()
				if mode == "dial" {
					if w.Code != http.StatusConflict || !strings.Contains(body, "nothing was sent") {
						t.Errorf("lost dial refusal, HTTP %d", w.Code)
					}
				} else if w.Code != http.StatusOK || !strings.Contains(body, "Delivery unconfirmed") || !strings.Contains(body, "before retrying") || !strings.Contains(body, "/session?id=s-1") || strings.Contains(body, "<h1>Done</h1>") {
					t.Errorf("ambiguous %s presented as definitive, HTTP %d", mode, w.Code)
				}
				if strings.Contains(body, "socket detail") || strings.Contains(body, "private words") {
					t.Error("delivery response exposed private details")
				}
			}
			log := strings.TrimPrefix(activityLog(t), before)
			if calls != 1 || strings.Contains(log, "private words") || strings.Contains(log, "socket detail") || mode != "dial" && (!strings.Contains(log, "delivery unconfirmed") || strings.Contains(log, "failed:")) {
				t.Errorf("expected one redacted outcome, got %d calls", calls)
			}
		})
	}
}

func TestServeConfirmationIsBoundToTheRequest(t *testing.T) {
	for _, field := range []string{"missing", "unknown", "expired", "id", "name", "text", "action", "graceful", "codex", "brief", "cwd"} {
		t.Run(field, func(t *testing.T) {
			s, _ := testServer(t, true, nil)
			got := stubSend(t, "idle")
			base := time.Now()
			s.now = func() time.Time { return base }
			form := confirmedForm(t, s, url.Values{"action": {"send"}, "id": {"s-1"}, "name": {"worker"}, "text": {"hello"}})
			switch field {
			case "missing":
				form.Del("attempt")
			case "unknown":
				form.Set("attempt", "not found")
			case "expired":
				base = base.Add(phoneAttemptLife)
			case "action":
				form.Set("action", "restart")
			default:
				form.Set(field, "on")
			}
			w := postAct(t, s, form)
			if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Confirmation out of date") || len(*got) > 0 {
				t.Fatalf("accepted changed or expired confirmation: %d, %v", w.Code, *got)
			}
		})
	}
}

func TestServeConfirmationBounded(t *testing.T) {
	var b phoneAttempts
	at := time.Now()
	now := func() time.Time { return at }
	a := action{Kind: "send", Name: "demo", ID: "one", Text: "hello"}
	result := phoneResult{200, "Done", "OK"}
	never := func() phoneResult { t.Fatal("replayed confirmation"); return phoneResult{} }
	first := b.issue("one", a, at)
	if got := b.run(first, "other", a, now, never); got.status != http.StatusConflict {
		t.Error("another user got the attempt")
	}
	if got := b.run(first, "one", a, now, func() phoneResult {
		at = at.Add(2 * phoneAttemptLife)
		victim := b.issue("one", a, at)
		for range phoneAttemptLimit {
			at = at.Add(time.Millisecond)
			b.issue("one", a, at)
		}
		if len(b.entries) != phoneAttemptLimit {
			t.Fatal("unbounded attempts")
		}
		if got := b.run(victim, "one", a, now, never); got.status != http.StatusConflict {
			t.Error("evicted confirmation")
		}
		if got := b.run(first, "one", a, now, never); got.status != http.StatusAccepted {
			t.Error("evicted running attempt")
		}
		return result
	}); got != result {
		t.Fatal(got)
	}
	if got := b.run(first, "one", a, now, never); got != result {
		t.Fatal("lost result after a long operation")
	}
	at = at.Add(phoneAttemptLife)
	if got := b.run(first, "one", a, now, never); got.status != http.StatusConflict {
		t.Fatal("old result")
	}
	b.issue("one", a, at)
	if len(b.entries) != 1 {
		t.Fatal("retained expired confirmations")
	}
}
