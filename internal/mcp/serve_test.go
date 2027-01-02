package mcp

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

const (
	testTeam = "me.cloudflareaccess.com"
	testAUD  = "aud-tag"
	testHost = "ccs.example.com"
	testUser = "me@example.com"
)

var testKey, _ = rsa.GenerateKey(rand.Reader, 2048)

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// signJWT makes an Access-style token with these claims, signed by key.
func signJWT(t *testing.T, key *rsa.PrivateKey, alg string, claims map[string]any) string {
	t.Helper()
	head, _ := json.Marshal(map[string]string{"alg": alg, "kid": "k1", "typ": "JWT"})
	body, _ := json.Marshal(claims)
	signing := b64(head) + "." + b64(body)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return signing + "." + b64(sig)
}

func goodClaims() map[string]any {
	return map[string]any{
		"aud": []string{testAUD}, "iss": "https://" + testTeam, "email": "Me@Example.com",
		"exp": time.Now().Add(time.Hour).Unix(), "nbf": time.Now().Add(-time.Minute).Unix(),
	}
}

// testServer is a ccs serve over these sessions, Access's certs holding
// testKey, writes allowed or not.
func testServer(t *testing.T, write bool, convs []transcript.Conversation) (*server, *int) {
	t.Helper()
	fetches := 0
	v := newAccessVerifier("me", testAUD, []string{testUser})
	v.fetch = func(u string) ([]byte, error) {
		fetches++
		if u != "https://"+testTeam+"/cdn-cgi/access/certs" {
			return nil, errors.New("wrong certs url " + u)
		}
		e := big.NewInt(int64(testKey.E)).Bytes()
		return json.Marshal(map[string]any{"keys": []map[string]string{{"kid": "k1", "kty": "RSA", "alg": "RS256", "n": b64(testKey.N.Bytes()), "e": b64(e)}}})
	}
	load := func() ([]transcript.Conversation, error) { return convs, nil }
	return newServer(serveConfig{host: testHost, allowWrite: write, access: v, load: load}), &fetches
}

func request(s *server, method, path, token string, form url.Values, hdr map[string]string) *httptest.ResponseRecorder {
	var req *http.Request
	if form != nil {
		req = httptest.NewRequest(method, "https://"+testHost+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, "https://"+testHost+path, nil)
	}
	if token != "" {
		req.Header.Set("Cf-Access-Jwt-Assertion", token)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	s.handler().ServeHTTP(w, req)
	return w
}

func activityLog(t *testing.T) string {
	t.Helper()
	b, _ := os.ReadFile(state.ActivityLogPath)
	return string(b)
}

func TestLoopbackOnly(t *testing.T) {
	for addr, ok := range map[string]bool{"127.0.0.1:7467": true, "[::1]:7467": true, "localhost:1": true, "0.0.0.0:7467": false, ":7467": false, "192.168.1.2:80": false, "nonsense": false} {
		if err := loopbackOnly(addr); (err == nil) != ok {
			t.Errorf("loopbackOnly(%q) = %v, want ok=%v", addr, err, ok)
		}
	}
}

func TestServeRefusesWithoutAccess(t *testing.T) {
	var out, errb strings.Builder
	if code := RunServe([]string{"--host", "h"}, &out, &errb, nil); code != 2 || !strings.Contains(errb.String(), "never runs without Cloudflare Access") {
		t.Errorf("code %d: %s", code, errb.String())
	}
	if code := RunServe([]string{"--host", "h", "--team", "t", "--aud", "a", "--email", "e", "--addr", "0.0.0.0:1"}, &out, &errb, nil); code != 2 || !strings.Contains(errb.String(), "loopback") {
		t.Errorf("a public address must be refused: %d %s", code, errb.String())
	}
}

func TestAccessTokenChecks(t *testing.T) {
	s, fetches := testServer(t, false, nil)
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	with := func(k string, v any) map[string]any { c := goodClaims(); c[k] = v; return c }
	cases := map[string]string{
		"no token":       "",
		"garbage":        "a.b.c",
		"alg none":       signJWT(t, testKey, "none", goodClaims()),
		"wrong key":      signJWT(t, other, "RS256", goodClaims()),
		"wrong audience": signJWT(t, testKey, "RS256", with("aud", "someone-else")),
		"wrong issuer":   signJWT(t, testKey, "RS256", with("iss", "https://evil.cloudflareaccess.com")),
		"expired":        signJWT(t, testKey, "RS256", with("exp", time.Now().Add(-time.Hour).Unix())),
		"not yet":        signJWT(t, testKey, "RS256", with("nbf", time.Now().Add(time.Hour).Unix())),
		"no expiry":      signJWT(t, testKey, "RS256", with("exp", 0)),
		"someone else":   signJWT(t, testKey, "RS256", with("email", "stranger@example.com")),
		"no email":       signJWT(t, testKey, "RS256", with("email", "")),
	}
	for name, tok := range cases {
		if w := request(s, "GET", "/", tok, nil, nil); w.Code != http.StatusForbidden {
			t.Errorf("%s: got %d, want 403", name, w.Code)
		}
	}
	good := signJWT(t, testKey, "RS256", goodClaims())
	if w := request(s, "GET", "/", good, nil, nil); w.Code != http.StatusOK {
		t.Errorf("a good token: %d %s", w.Code, w.Body)
	}
	if *fetches != 1 {
		t.Errorf("certs fetched %d times, want once (cached, refetches rate-limited)", *fetches)
	}
	// The wrong host is refused before the token is even looked at.
	req := httptest.NewRequest("GET", "https://attacker.example/", nil)
	req.Header.Set("Cf-Access-Jwt-Assertion", good)
	w := httptest.NewRecorder()
	s.handler().ServeHTTP(w, req)
	if w.Code != http.StatusMisdirectedRequest {
		t.Errorf("wrong host: %d", w.Code)
	}
	if log := activityLog(t); !strings.Contains(log, "serve: refused GET / from -: 403") || !strings.Contains(log, "serve: me@example.com GET / 200") {
		t.Errorf("requests should be logged with who and how they went:\n%s", log)
	}
}

func TestServeTriageEscapesAndHasSecurityHeaders(t *testing.T) {
	convs := []transcript.Conversation{{SessionID: "s-1", Title: `<script>alert(1)</script>`, Cwd: "/r", LastTimestamp: time.Now().UTC().Format(time.RFC3339),
		Messages: []transcript.Message{{Role: "user", Text: "hello", Ts: time.Now().UTC().Format(time.RFC3339)}}}}
	s, _ := testServer(t, false, convs)
	liveSessions = func() map[string]sessions.LiveSession {
		return map[string]sessions.LiveSession{"s-1": {PID: 42, Stat: sessions.SessionStat{Status: "idle"}}}
	}
	defer func() { liveSessions = func() map[string]sessions.LiveSession { return nil } }()
	w := request(s, "GET", "/", signJWT(t, testKey, "RS256", goodClaims()), nil, nil)
	body := w.Body.String()
	if strings.Contains(body, "<script>alert") || !strings.Contains(body, "&lt;script&gt;") {
		t.Errorf("titles must be escaped:\n%s", body)
	}
	// Referrer-Policy must keep the page's own origin on its form posts
	// (no-referrer makes browsers send "Origin: null", which is refused).
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "default-src 'none'") || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "same-origin" {
		t.Errorf("security headers missing: %v", w.Header())
	}
	if strings.Contains(body, `action="/act"`) || !strings.Contains(body, "read-only") {
		t.Errorf("a read-only server shows no forms")
	}
	w = request(s, "GET", "/api/triage", signJWT(t, testKey, "RS256", goodClaims()), nil, nil)
	var rows []TriageRow
	if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil || len(rows) != 1 || rows[0].Session != "s-1" {
		t.Errorf("api/triage: %v %s", err, w.Body)
	}
}

// postAct posts an /act form the way the page does: same origin, with the
// CSRF token unless the form already has one.
func postAct(t *testing.T, s *server, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	if _, ok := form["csrf"]; !ok {
		form.Set("csrf", s.csrf(testUser))
	}
	return request(s, "POST", "/act", signJWT(t, testKey, "RS256", goodClaims()), form, map[string]string{"Origin": "https://" + testHost, "Sec-Fetch-Site": "same-origin"})
}

type sent struct{ socket, token, sender, note, text string }

func stubSend(t *testing.T, status string) *[]sent {
	t.Helper()
	var got []sent
	oldSend, oldRead, oldToken, oldLive := sendEnvelope, readSessionFile, peerToken, liveSessions
	sendEnvelope = func(path, token, sender, note, text string, replyTo bool) (string, error) {
		if replyTo {
			t.Error("ccs serve serves no receipts, so it must not ask for them")
		}
		got = append(got, sent{path, token, sender, note, text})
		return "id", nil
	}
	readSessionFile = func(pid int) (sessions.SessionFile, error) {
		return sessions.SessionFile{SessionID: "s-1", Status: status, Socket: "/tmp/cc-socks/42.sock"}, nil
	}
	peerToken = func(int, string) string { return "tok" }
	liveSessions = func() map[string]sessions.LiveSession {
		return map[string]sessions.LiveSession{"s-1": {PID: 42, Stat: sessions.SessionStat{Status: status}}}
	}
	t.Cleanup(func() { sendEnvelope, readSessionFile, peerToken, liveSessions = oldSend, oldRead, oldToken, oldLive })
	return &got
}

func TestServeWritesNeedAllowWrite(t *testing.T) {
	s, _ := testServer(t, false, nil)
	got := stubSend(t, "idle")
	w := postAct(t, s, url.Values{"action": {"send"}, "id": {"s-1"}, "name": {"w"}, "text": {"hi"}, "confirm": {"yes"}})
	if w.Code != http.StatusForbidden || len(*got) != 0 {
		t.Errorf("read-only must refuse writes: %d, sent %v", w.Code, *got)
	}
	if w := request(s, "GET", "/launch", signJWT(t, testKey, "RS256", goodClaims()), nil, nil); w.Code != http.StatusForbidden {
		t.Errorf("read-only has no launch form: %d", w.Code)
	}
}

func TestServeSendChecksOriginCSRFAndConfirm(t *testing.T) {
	s, _ := testServer(t, true, nil)
	got := stubSend(t, "idle")
	form := func() url.Values {
		return url.Values{"action": {"send"}, "id": {"s-1"}, "name": {"worker"}, "text": {"ship it"}}
	}
	tok := signJWT(t, testKey, "RS256", goodClaims())
	// Cross-site: no origin, another origin, or a cross-site fetch.
	for _, hdr := range []map[string]string{{}, {"Origin": "https://evil.example"}, {"Origin": "https://" + testHost, "Sec-Fetch-Site": "cross-site"}} {
		f := form()
		f.Set("csrf", s.csrf(testUser))
		f.Set("confirm", "yes")
		if w := request(s, "POST", "/act", tok, f, hdr); w.Code != http.StatusForbidden {
			t.Errorf("%v: got %d, want 403", hdr, w.Code)
		}
	}
	f := form()
	f.Set("csrf", "forged")
	f.Set("confirm", "yes")
	if w := postAct(t, s, f); w.Code != http.StatusForbidden {
		t.Errorf("a bad CSRF token: %d", w.Code)
	}
	// Unconfirmed: shows what it would do, sends nothing.
	w := postAct(t, s, form())
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Send this message to worker") || len(*got) != 0 {
		t.Fatalf("an unconfirmed send must only ask: %d sent=%v\n%s", w.Code, *got, w.Body)
	}
	f = form()
	f.Set("confirm", "yes")
	w = postConfirmed(t, s, f)
	if w.Code != http.StatusOK || len(*got) != 1 {
		t.Fatalf("confirmed send: %d %v\n%s", w.Code, *got, w.Body)
	}
	if g := (*got)[0]; g.socket != "/tmp/cc-socks/42.sock" || g.token != "tok" || g.sender != remoteSender || g.note != transcript.CcsNote || g.text != "ship it" {
		t.Errorf("sent %+v", g)
	}
	if log := activityLog(t); !strings.Contains(log, "serve: me@example.com send worker: Sent to worker") {
		t.Errorf("a write must be logged with who did it:\n%s", log)
	}
	// Control characters never go.
	f = form()
	f.Set("text", "a\x1b[2Jb")
	f.Set("confirm", "yes")
	if w := postConfirmed(t, s, f); w.Code != http.StatusConflict || len(*got) != 1 {
		t.Errorf("control characters: %d", w.Code)
	}
}

func TestServeQueueUnconfirmed(t *testing.T) {
	s, _ := testServer(t, true, nil)
	oldLive, oldDeliver := liveSessions, deliverCodex
	t.Cleanup(func() { liveSessions, deliverCodex = oldLive, oldDeliver })
	liveSessions = func() map[string]sessions.LiveSession {
		return map[string]sessions.LiveSession{"s-1": {PID: 42, Codex: true}}
	}
	calls := 0
	deliverCodex = func(id, name, text string) (string, error) {
		calls++
		if text == "refuse" {
			return "✗ no", sessions.ErrUnsent
		}
		return sessions.CodexQueueUnconfirmed, errors.Join(sessions.ErrQueueUnconfirmed, errors.New("timed out"))
	}
	form := url.Values{"action": {"send"}, "id": {"s-1"}, "name": {"worker"}, "text": {"please run tests"}, "confirm": {"yes"}}
	before := activityLog(t)
	w := postConfirmed(t, s, form)
	body := w.Body.String()
	if calls != 1 || !strings.Contains(body, "Delivery unconfirmed") || !strings.Contains(body, "/session?id=s-1") || !strings.Contains(body, "before retrying") || strings.Contains(body, "<h1>Done</h1>") {
		t.Errorf("need a warning and a way back to this session: calls=%d, HTTP %d", calls, w.Code)
	}
	if log := strings.TrimPrefix(activityLog(t), before); !strings.Contains(log, "delivery unconfirmed") || strings.Contains(log, "failed:") || strings.Contains(log, "please run tests") {
		t.Errorf("unexpected log: %s", log)
	}
	before = activityLog(t)
	form.Set("text", "refuse")
	if got := postConfirmed(t, s, form); got.Code != http.StatusConflict || !strings.Contains(strings.TrimPrefix(activityLog(t), before), "failed:") || calls != 2 {
		t.Errorf("lost rejection: HTTP %d calls=%d", got.Code, calls)
	}
}

func TestServeSendMultilineForm(t *testing.T) {
	s, _ := testServer(t, true, nil)
	got := stubSend(t, "idle")
	// A browser normalises every textarea line break to CRLF on submission.
	f := url.Values{"action": {"send"}, "id": {"s-1"}, "name": {"worker"}, "text": {"first\r\n\r\n\tsecond"}}
	if w := postAct(t, s, f); w.Code != http.StatusOK || len(*got) != 0 || !strings.Contains(w.Body.String(), "first\n\n\tsecond") {
		t.Errorf("the preview should show normalised line breaks before sending, got %d", w.Code)
	}
	f.Set("confirm", "yes")
	if w := postConfirmed(t, s, f); w.Code != http.StatusOK || len(*got) != 1 || (*got)[0].text != "first\n\n\tsecond" {
		t.Errorf("confirmed textarea gave HTTP %d, sent %v", w.Code, *got)
	}
	f.Set("text", "only\ra carriage return")
	if w := postConfirmed(t, s, f); w.Code != http.StatusConflict || len(*got) != 1 {
		t.Errorf("a lone carriage return gave HTTP %d, sent %v", w.Code, *got)
	}
}

func TestServeSendNeverTypes(t *testing.T) {
	s, _ := testServer(t, true, nil)
	stubSend(t, "idle")
	readSessionFile = func(int) (sessions.SessionFile, error) { return sessions.SessionFile{SessionID: "s-1"}, nil } // no socket
	typed := false
	stubTerminal(t, func(sessions.Terminal, string, bool) error { typed = true; return nil })
	w := postConfirmed(t, s, url.Values{"action": {"send"}, "id": {"s-1"}, "name": {"w"}, "text": {"hi"}, "confirm": {"yes"}})
	if w.Code != http.StatusConflict || typed || !strings.Contains(w.Body.String(), "never types") {
		t.Errorf("no socket must refuse, never type: %d typed=%v %s", w.Code, typed, w.Body)
	}
}

// ! and / lines are the TUI's alone: from the web page they're messages,
// sent as text over the socket, never run or typed.
func TestServeSendsCommandLinesAsText(t *testing.T) {
	s, _ := testServer(t, true, nil)
	got := stubSend(t, "idle")
	typed := false
	stubTerminal(t, func(sessions.Terminal, string, bool) error { typed = true; return nil })
	for _, text := range []string{"!touch ccs-remote-ran", "/compact"} {
		w := postConfirmed(t, s, url.Values{"action": {"send"}, "id": {"s-1"}, "name": {"w"}, "text": {text}, "confirm": {"yes"}})
		if w.Code != http.StatusOK && w.Code != http.StatusSeeOther {
			t.Fatalf("%s: %d %s", text, w.Code, w.Body)
		}
	}
	if typed || len(*got) != 2 || (*got)[0].text != "!touch ccs-remote-ran" || (*got)[1].text != "/compact" {
		t.Errorf("typed=%v sent %+v", typed, *got)
	}
	if _, err := os.Stat("ccs-remote-ran"); err == nil {
		os.Remove("ccs-remote-ran")
		t.Error("a remote ! line ran")
	}
}

func waitingConv(t *testing.T, multi bool) transcript.Conversation {
	t.Helper()
	conv := transcript.Conversation{SessionID: "s-1", Title: "worker", Cwd: "/r", LastTimestamp: "2026-11-01T10:01:00Z"}
	ms := "false"
	if multi {
		ms = "true"
	}
	for _, l := range []string{
		`{"type":"user","timestamp":"2026-11-01T10:00:00Z","message":{"content":"go"}}`,
		`{"type":"assistant","timestamp":"2026-11-01T10:01:00Z","message":{"content":[{"type":"tool_use","id":"q1","name":"AskUserQuestion","input":{"questions":[{"question":"Merge now?","multiSelect":` + ms + `,"options":[{"label":"Merge"},{"label":"Wait"}]}]}}]}}`,
	} {
		if !transcript.ParseLine(&conv, []byte(l)) {
			t.Fatalf("unparsed: %s", l)
		}
	}
	return conv
}

// stubTerminal makes every session's terminal tmux pane %<pid> and sends its
// keys to send.
func stubTerminal(t *testing.T, send func(sessions.Terminal, string, bool) error) {
	t.Helper()
	oldFind, oldSend := sessions.FindTerminal, sessions.SendKeys
	sessions.FindTerminal = func(pid int) sessions.Terminal {
		return sessions.Terminal{Kind: "tmux pane", Target: "%" + strconv.Itoa(pid)}
	}
	sessions.SendKeys = send
	t.Cleanup(func() { sessions.FindTerminal, sessions.SendKeys = oldFind, oldSend })
}

// Requests at once share one scan of the transcripts.
// A waiting session's question is shown, never answered: no form, and an
// answer posted anyway is an unknown action that presses nothing.
func TestServeShowsQuestionsButNeverAnswers(t *testing.T) {
	s, _ := testServer(t, true, []transcript.Conversation{waitingConv(t, false)})
	stubSend(t, "waiting")
	stubTerminal(t, func(sessions.Terminal, string, bool) error { t.Error("pressed keys"); return nil })
	page := request(s, "GET", "/session?id=s-1", signJWT(t, testKey, "RS256", goodClaims()), nil, nil).Body.String()
	if !strings.Contains(page, "Merge now?") || !strings.Contains(page, "1. Merge") || !strings.Contains(page, "Answer it in its tab") {
		t.Errorf("the page should show the question and where to answer it:\n%s", page)
	}
	if strings.Contains(page, `value="answer"`) {
		t.Error("no answer form")
	}
	w := postAct(t, s, url.Values{"action": {"answer"}, "id": {"s-1"}, "name": {"worker"}, "ask": {"q1"}, "option": {"1"}, "confirm": {"yes"}})
	if w.Code != http.StatusBadRequest {
		t.Errorf("an answer posted anyway: %d", w.Code)
	}
}

func TestServeSharesOneLoad(t *testing.T) {
	s, _ := testServer(t, false, nil)
	release := make(chan struct{})
	var loads atomic.Int32
	s.cfg.load = func() ([]transcript.Conversation, error) {
		loads.Add(1)
		<-release
		return nil, nil
	}
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() { defer wg.Done(); s.load(context.Background()) }()
	}
	for loads.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond) // the others join the scan in flight
	close(release)
	wg.Wait()
	if n := loads.Load(); n != 1 {
		t.Errorf("%d scans for 3 requests at once, want 1", n)
	}
}

// A request whose client goes away stops waiting for the scan, freeing its
// slot; the scan finishes for whoever asks next.
func TestServeLoadStopsWaitingWhenTheClientLeaves(t *testing.T) {
	s, _ := testServer(t, false, nil)
	release := make(chan struct{})
	s.cfg.load = func() ([]transcript.Conversation, error) {
		<-release
		return []transcript.Conversation{{SessionID: "x"}}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := s.load(ctx); done <- err }()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("a cancelled request kept waiting for the scan")
	}
	close(release)
	if convs, err := s.load(context.Background()); err != nil || len(convs) != 1 {
		t.Errorf("the next request: %v %v", convs, err)
	}
}

func TestServeSessionActionsGoThroughTheTools(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339)
	s, _ := testServer(t, true, []transcript.Conversation{
		{SessionID: "s-1", Title: "worker", Cwd: "/r", LastTimestamp: now},
		{SessionID: "s-2", Title: "other", Cwd: "/r", LastTimestamp: now},
	})
	oldLive := liveSessions
	liveSessions = func() map[string]sessions.LiveSession {
		return map[string]sessions.LiveSession{"s-1": {PID: 42}, "s-2": {PID: 43}}
	}
	defer func() { liveSessions = oldLive }()
	var calls []string
	old := serveCall
	serveCall = func(name string, raw json.RawMessage, _ mcpSource) (string, error) {
		calls = append(calls, name+" "+string(raw))
		return "ok", nil
	}
	defer func() { serveCall = old }()
	for _, f := range []url.Values{
		{"action": {"launch"}, "name": {"new"}, "cwd": {"/r"}, "brief": {"do it"}, "codex": {"on"}},
		{"action": {"close"}, "id": {"s-1"}, "name": {"worker"}, "graceful": {"on"}},
		{"action": {"restart"}, "id": {"s-1"}, "name": {"worker"}},
	} {
		s.limits = newRateLimits()
		confirm := confirmedForm(t, s, f)
		for range 2 {
			if w := postAct(t, s, confirm); w.Code != http.StatusOK {
				t.Errorf("%v: %d %s", f, w.Code, w.Body)
			}
		}
	}
	want := []string{
		`launch_session {"brief":"do it","codex":true,"cwd":"/r","name":"new"}`,
		`close_session {"force":false,"name":"worker","session_id":"s-1"}`,
		`restart_session {"name":"worker","session_id":"s-1"}`,
	}
	if strings.Join(calls, "\n") != strings.Join(want, "\n") {
		t.Errorf("calls:\n%s", strings.Join(calls, "\n"))
	}
	if w := postAct(t, s, url.Values{"action": {"rm -rf"}, "name": {"x"}, "confirm": {"yes"}}); w.Code != http.StatusBadRequest {
		t.Errorf("unknown action: %d", w.Code)
	}
	// A page for one session must never close another that took its name.
	s.limits = newRateLimits()
	for _, f := range []url.Values{
		{"action": {"close"}, "id": {"s-old"}, "name": {"worker"}},
		{"action": {"restart"}, "id": {"s-2"}, "name": {"worker"}},
	} {
		f.Set("confirm", "yes")
		if w := postConfirmed(t, s, f); w.Code != http.StatusConflict || len(calls) != 3 {
			t.Errorf("%v: %d, calls %d", f, w.Code, len(calls))
		}
	}
}

func TestAccessKeysExpire(t *testing.T) {
	s, fetches := testServer(t, false, nil)
	v := s.cfg.access
	clock := time.Now()
	v.now = func() time.Time { return clock }
	good := func() string {
		c := goodClaims()
		c["exp"], c["nbf"] = clock.Add(time.Hour).Unix(), clock.Add(-time.Minute).Unix()
		return signJWT(t, testKey, "RS256", c)
	}
	if _, err := v.verify(good()); err != nil || *fetches != 1 {
		t.Fatalf("first: %v, fetches %d", err, *fetches)
	}
	// Past accessKeysFresh the certs are fetched again; a key Cloudflare
	// dropped stops working.
	clock = clock.Add(accessKeysFresh + time.Minute)
	fetch := v.fetch
	v.fetch = func(string) ([]byte, error) {
		*fetches++
		other, _ := rsa.GenerateKey(rand.Reader, 2048)
		return json.Marshal(map[string]any{"keys": []map[string]string{{"kid": "k2", "kty": "RSA", "n": b64(other.N.Bytes()), "e": "AQAB"}}})
	}
	if _, err := v.verify(good()); err == nil || *fetches != 2 {
		t.Errorf("a retired key must be refused once the certs are refetched: %v, fetches %d", err, *fetches)
	}
	// A failing fetch keeps keys younger than accessKeysStale, then refuses.
	v.fetch = fetch
	clock = clock.Add(accessRefetch)
	v.verify(good()) // fetches k1 again
	v.fetch = func(string) ([]byte, error) { *fetches++; return nil, errors.New("down") }
	clock = clock.Add(accessKeysFresh + time.Minute)
	if _, err := v.verify(good()); err != nil {
		t.Errorf("keys under accessKeysStale should still work while Cloudflare is down: %v", err)
	}
	clock = clock.Add(accessKeysStale)
	if _, err := v.verify(good()); err == nil {
		t.Error("keys past accessKeysStale must be refused")
	}
}

func TestServeRateLimits(t *testing.T) {
	l := newRateLimits()
	now := time.Now()
	for i := range 5 {
		if !l.allow("a", true, now) {
			t.Fatalf("write %d refused within the burst", i)
		}
	}
	if l.allow("a", true, now) {
		t.Error("the sixth write at once should be refused")
	}
	if !l.allow("a", true, now.Add(12*time.Second)) {
		t.Error("a write 12s later should be allowed")
	}
	if !l.allow("b", true, now) || !l.allow("a", false, now) {
		t.Error("limits are per email and per kind")
	}
}

// --preview is for this Mac's browser: no Access token, only a loopback
// Host, everything under its link's secret path, and writes only with
// --allow-write, from its own pages.
func TestServePreview(t *testing.T) {
	var out, errb strings.Builder
	for _, args := range [][]string{
		{"--preview", "--host", "ccs.example.com"},
		{"--preview", "--team", "t"},
		{"--preview", "--addr", "0.0.0.0:7467"},
	} {
		if code := RunServe(args, &out, &errb, nil); code != 2 {
			t.Errorf("%v: code %d", args, code)
		}
	}
	convs := []transcript.Conversation{{SessionID: "s-1", Title: "worker", Cwd: "/r", LastTimestamp: time.Now().UTC().Format(time.RFC3339)}}
	load := func() ([]transcript.Conversation, error) { return convs, nil }
	// call requests path on s; "" for prefix means s's own /p/<token>.
	call := func(s *server, method, host, prefix, path string, form url.Values, hdr map[string]string) *httptest.ResponseRecorder {
		if prefix == "" {
			prefix = s.base()
		}
		var req *http.Request
		if form != nil {
			req = httptest.NewRequest(method, "http://"+host+prefix+path, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			req = httptest.NewRequest(method, "http://"+host+prefix+path, nil)
		}
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		s.handler().ServeHTTP(w, req)
		return w
	}
	ro := newServer(serveConfig{preview: true, token: "tokro", load: load})
	if ro.base() != "/p/tokro" {
		t.Fatalf("base %q", ro.base())
	}
	// Without the secret path (another user on this Mac, any local client,
	// a mistyped link): nothing at all, and the token never in the log.
	for _, prefix := range []string{"/", "/p/wrong", "/p/tokr", "/p/tokro0", "/p"} {
		w := call(ro, "GET", "127.0.0.1:7467", prefix, "", nil, nil)
		if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "worker") {
			t.Errorf("%q: %d", prefix, w.Code)
		}
	}
	if strings.Contains(activityLog(t), "/p/wrong") {
		t.Error("a refused path must not be logged: it may hold a mistyped token")
	}
	for _, host := range []string{"127.0.0.1:7467", "localhost:7467", "[::1]:7467"} {
		if w := call(ro, "GET", host, "", "/", nil, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "local preview, read-only") {
			t.Errorf("%s: %d", host, w.Code)
		}
	}
	if w := call(ro, "GET", "127.0.0.1:7467", "", "/session?id=s-1", nil, nil); w.Code != http.StatusOK {
		t.Errorf("a page under the path: %d", w.Code)
	}
	if strings.Contains(activityLog(t), "tokro") {
		t.Error("the token must never reach the activity log")
	}
	if w := call(ro, "GET", "evil.example", "", "/", nil, nil); w.Code != http.StatusMisdirectedRequest {
		t.Errorf("a rebound host: %d", w.Code)
	}
	if w := call(ro, "GET", "127.0.0.1:7467", "", "/", nil, nil); strings.Contains(w.Body.String(), "/act\"") {
		t.Error("a read-only preview shows no forms")
	}
	same := map[string]string{"Origin": "http://127.0.0.1:7467", "Sec-Fetch-Site": "same-origin"}
	send := url.Values{"action": {"send"}, "id": {"s-1"}, "name": {"worker"}, "text": {"hi"}, "confirm": {"yes"}, "csrf": {ro.csrf(previewUser)}}
	if w := call(ro, "POST", "127.0.0.1:7467", "", "/act", send, same); w.Code != http.StatusForbidden {
		t.Errorf("a write to a read-only preview: %d", w.Code)
	}

	rw := newServer(serveConfig{preview: true, allowWrite: true, token: "tokrw", load: load})
	got := stubSend(t, "idle")
	live := liveSessions
	liveSessions = func() map[string]sessions.LiveSession { return map[string]sessions.LiveSession{"s-1": {PID: 42}} }
	defer func() { liveSessions = live }()
	// Every link and form on every page carries the secret path.
	for _, page := range []string{"/", "/launch", "/session?id=s-1"} {
		body := call(rw, "GET", "127.0.0.1:7467", "", page, nil, nil).Body.String()
		if strings.Count(body, `href="/`) != strings.Count(body, `href="/p/tokrw/`) || strings.Count(body, `action="/`) != strings.Count(body, `action="/p/tokrw/`) {
			t.Errorf("%s has a link or form without the secret path:\n%.600s", page, body[strings.Index(body, "<nav"):])
		}
		if !strings.Contains(body, `href="/p/tokrw/`) {
			t.Errorf("%s: no link under the secret path", page)
		}
	}
	if w := call(rw, "GET", "127.0.0.1:7467", "", "/", nil, nil); !strings.Contains(w.Body.String(), "local preview, read and write") {
		t.Errorf("a read-write preview says so: %s", w.Body)
	}
	send.Set("csrf", rw.csrf(previewUser))
	for _, hdr := range []map[string]string{{}, {"Origin": "https://evil.example"}, {"Origin": "http://127.0.0.1:7467", "Sec-Fetch-Site": "cross-site"}} {
		if w := call(rw, "POST", "127.0.0.1:7467", "", "/act", send, hdr); w.Code != http.StatusForbidden || len(*got) != 0 {
			t.Errorf("%v: %d", hdr, w.Code)
		}
	}
	forged := url.Values{"action": {"send"}, "id": {"s-1"}, "name": {"worker"}, "text": {"hi"}, "confirm": {"yes"}, "csrf": {"forged"}}
	if w := call(rw, "POST", "127.0.0.1:7467", "", "/act", forged, same); w.Code != http.StatusForbidden || len(*got) != 0 {
		t.Errorf("a forged token: %d", w.Code)
	}
	if w := call(rw, "POST", "127.0.0.1:7467", "/", "act", send, same); w.Code != http.StatusNotFound || len(*got) != 0 {
		t.Errorf("a post without the secret path: %d", w.Code)
	}
	send.Del("confirm")
	before := call(rw, "POST", "127.0.0.1:7467", "", "/act", send, same)
	send.Set("attempt", confirmAttempt(t, before))
	send.Set("confirm", "yes")
	w := call(rw, "POST", "127.0.0.1:7467", "", "/act", send, same)
	if w.Code != http.StatusOK || len(*got) != 1 {
		t.Errorf("a same-origin confirmed send: %d %v", w.Code, *got)
	}
	if !strings.Contains(w.Body.String(), `href="/p/tokrw/`) {
		t.Error("the result page links back under the secret path")
	}
	again := call(rw, "POST", "127.0.0.1:7467", "", "/act", send, same)
	if len(*got) != 1 || again.Code != http.StatusOK || !strings.Contains(again.Body.String(), `href="/p/tokrw/session?id=s-1"`) {
		t.Error("preview did not replay the same result and link")
	}
}

// The remote mode has no prefix: its pages and forms are at the root.
func TestServeRemoteHasNoPrefix(t *testing.T) {
	s, _ := testServer(t, true, nil)
	body := request(s, "GET", "/launch", signJWT(t, testKey, "RS256", goodClaims()), nil, nil).Body.String()
	if !strings.Contains(body, `action="/act"`) || !strings.Contains(body, `href="/prs"`) || strings.Contains(body, "/p/") {
		t.Errorf("remote pages:\n%s", body)
	}
}

func TestPhoneRefusalLog(t *testing.T) {
	s, _ := testServer(t, true, nil)
	before := activityLog(t)
	request(s, "GET", "/bad%0Aline%1B", "", nil, nil)
	log := strings.TrimPrefix(activityLog(t), before)
	if strings.Count(log, "\n") != 1 || strings.Contains(log, "\x1b") {
		t.Fatalf("%q", log)
	}
}

func TestPhoneCommand(t *testing.T) {
	s, _ := testServer(t, true, nil)
	p := &heldPrompt{id: "p", req: hookRequest{SessionID: "s", ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"echo  x\n\techo y\u001b"}`)}}
	s.prompts.add(p)
	_, confirm, err := promptDecision(p, choiceAllow, nil, nil, nil, "me")
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{s.promptViews("s", nil)[0].Summary, confirm} {
		if !strings.Contains(text, "echo  x\n\techo y\\x1b") {
			t.Errorf("%q", text)
		}
	}
}

func TestPhoneCloseChoices(t *testing.T) {
	s, _ := testServer(t, true, []transcript.Conversation{{SessionID: "s-1", Title: "worker", Cwd: "/r", LastTimestamp: time.Now().UTC().Format(time.RFC3339)}})
	old := liveSessions
	liveSessions = func() map[string]sessions.LiveSession { return map[string]sessions.LiveSession{"s-1": {PID: 42}} }
	defer func() { liveSessions = old }()
	got := stubClose(t, func(string, sessions.CloseOpts) (string, error) { return "ok", nil })
	for i, wrap := range []bool{false, true} {
		if _, err := s.do(t.Context(), action{Kind: "close", Name: "worker", ID: "s-1", Graceful: wrap}); err != nil {
			t.Fatal(err)
		}
		if o := (*got)[i]; o.ID != "s-1" || o.Force == wrap || o.Todos != "" {
			t.Errorf("wrap %t: %+v", wrap, o)
		}
	}
}
