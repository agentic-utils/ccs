package tui

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func TestAnsiHTMLEscapesAndColours(t *testing.T) {
	got := ansiHTML("\033[1;31m<script>alert(1)</script>\033[0m & \"q\"")
	if strings.Contains(got, "<script>") || !strings.Contains(got, "&lt;script&gt;") {
		t.Fatalf("text must be escaped: %s", got)
	}
	if !strings.Contains(got, "color:var(--c1)") || !strings.Contains(got, "font-weight:bold") {
		t.Fatalf("bold red lost: %s", got)
	}
	if !strings.Contains(got, "&amp;") || !strings.Contains(got, "&#34;q&#34;") {
		t.Fatalf("& and quotes must be escaped: %s", got)
	}
	if got := ansiHTML("\033[38;5;196mx\033[48;2;1;2;3my"); !strings.Contains(got, "#ff0000") || !strings.Contains(got, "#010203") {
		t.Fatalf("256 and true colour: %s", got)
	}
}

func TestAnsiHTMLLinksAreHTTPOnly(t *testing.T) {
	ok := ansiHTML("\033]8;;https://example.com/a?b=1&c=\"x\"\033\\link\033]8;;\033\\ after")
	if !strings.Contains(ok, `<a href="https://example.com/a?b=1&amp;c=&#34;x&#34;" target="_blank" rel="noopener noreferrer">`) || !strings.Contains(ok, "link</a>") {
		t.Fatalf("an http link: %s", ok)
	}
	for _, bad := range []string{"javascript:alert(1)", "file:///etc/passwd", "data:text/html,x", "//evil"} {
		if got := ansiHTML("\033]8;;" + bad + "\033\\x\033]8;;\033\\"); strings.Contains(got, "<a") {
			t.Errorf("%s must not become a link: %s", bad, got)
		}
	}
}

func TestAnsiHTMLDropsOtherEscapes(t *testing.T) {
	got := ansiHTML("a\033[2Jb\033]0;title\007c\033(Bd\x07e\x08f")
	if got != "abcdef" {
		t.Fatalf("other escapes and controls must go: %q", got)
	}
}

func TestParseWebKey(t *testing.T) {
	for in, want := range map[string]string{"ctrl+x": "ctrl+x", "enter": "enter", "shift+tab": "shift+tab", "esc": "esc",
		"up": "up", "pgdown": "pgdown", "a": "a", "?": "?", " ": " ", "alt+b": "alt+b", "ctrl+]": "ctrl+]", "é": "é", "ctrl+z": "ctrl+z"} {
		k, err := parseWebKey(in)
		if err != nil || k.String() != want {
			t.Errorf("%q: got %q, %v; want %q", in, k.String(), err, want)
		}
	}
	for _, bad := range []string{"ctrl+c", "", "nonsense", "\x01"} {
		if _, err := parseWebKey(bad); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
}

func TestWebPresses(t *testing.T) {
	for in, want := range map[string][]string{"^X P": {"ctrl+x", "p"}, "^T V W": {"ctrl+t", "v", "w"}, "^F": {"ctrl+f"},
		"enter": {"enter"}, keyBackTab: {"shift+tab"}, "^R": {"ctrl+r"}} {
		if got := webPresses(in); !slices.Equal(got, want) {
			t.Errorf("%q: got %v, want %v", in, got, want)
		}
	}
	for _, none := range []string{"↑↓ ^P/N", "pgup/dn", "!cmd", "!! //", "Alt+↑↓", "type", "1-9"} {
		if got := webPresses(none); got != nil {
			t.Errorf("%q: got %v, want none", none, got)
		}
	}
}

func testWeb(t *testing.T) *webServer {
	t.Helper()
	return &webServer{addr: "127.0.0.1:7468", token: strings.Repeat("ab", 24), limit: newWebLimit(), prev: &previewCache{}}
}

func webReq(s *webServer, method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://127.0.0.1:7468"+path, strings.NewReader(body))
	r.Host = "127.0.0.1:7468"
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	s.handler().ServeHTTP(w, r)
	return w
}

func TestWebChecks(t *testing.T) {
	s := testWeb(t)
	base := "/p/" + s.token
	good := map[string]string{"Origin": "http://127.0.0.1:7468", "X-CCS-CSRF": s.csrfFor(), "Content-Type": "application/json", "Sec-Fetch-Site": "same-origin"}
	var sent []tea.Msg
	old := webSend
	webSend = func(m tea.Msg) { sent = append(sent, m) }
	t.Cleanup(func() { webSend = old })

	if w := webReq(s, "GET", "/", "", nil); w.Code != http.StatusNotFound {
		t.Errorf("no token: %d", w.Code)
	}
	if w := webReq(s, "GET", "/p/"+strings.Repeat("cd", 24)+"/", "", nil); w.Code != http.StatusNotFound {
		t.Errorf("wrong token: %d", w.Code)
	}
	w := webReq(s, "GET", base+"/", "", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), s.csrfFor()) {
		t.Fatalf("the page: %d", w.Code)
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "unsafe-eval") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("CSP: %s", csp)
	}
	r := httptest.NewRequest("GET", "http://evil.example"+base+"/", nil)
	r.Host = "evil.example"
	rw := httptest.NewRecorder()
	s.handler().ServeHTTP(rw, r)
	if rw.Code != http.StatusMisdirectedRequest {
		t.Errorf("DNS rebinding host: %d", rw.Code)
	}
	body := `{"keys":["ctrl+x","p"]}`
	for name, drop := range map[string]string{"origin": "Origin", "csrf": "X-CCS-CSRF"} {
		h := map[string]string{}
		for k, v := range good {
			if k != drop {
				h[k] = v
			}
		}
		if w := webReq(s, "POST", base+"/key", body, h); w.Code != http.StatusForbidden {
			t.Errorf("no %s: %d", name, w.Code)
		}
	}
	cross := map[string]string{}
	for k, v := range good {
		cross[k] = v
	}
	cross["Sec-Fetch-Site"] = "cross-site"
	if w := webReq(s, "POST", base+"/key", body, cross); w.Code != http.StatusForbidden {
		t.Errorf("cross-site: %d", w.Code)
	}
	if w := webReq(s, "PUT", base+"/key", body, good); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("PUT: %d", w.Code)
	}
	if len(sent) != 0 {
		t.Fatalf("a refused request reached ccs: %v", sent)
	}
	if w := webReq(s, "POST", base+"/key", `{"keys":["ctrl+c"]}`, good); w.Code != http.StatusBadRequest || len(sent) != 0 {
		t.Errorf("ctrl+c must be refused: %d %v", w.Code, sent)
	}
	if w := webReq(s, "POST", base+"/key", body, good); w.Code != http.StatusNoContent || len(sent) != 2 {
		t.Fatalf("keys: %d %v", w.Code, sent)
	}
	if k := sent[0].(webKeyMsg).key.String(); k != "ctrl+x" {
		t.Errorf("first key %q", k)
	}
	if w := webReq(s, "POST", base+"/select", `{"id":"s1"}`, good); w.Code != http.StatusNoContent || sent[2].(webSelectMsg).id != "s1" {
		t.Errorf("select: %d", w.Code)
	}
	if w := webReq(s, "POST", base+"/key", `{"keys":["enter"],"focus":"list:selected","activate":"s1"}`, good); w.Code != http.StatusNoContent || len(sent) != 4 || sent[3].(webKeyMsg).activate != "s1" {
		t.Errorf("double click lost its row: %d %v", w.Code, sent)
	}
}

func TestWebSendGoesThroughTheBox(t *testing.T) {
	s := testWeb(t)
	good := map[string]string{"Origin": "http://127.0.0.1:7468", "X-CCS-CSRF": s.csrfFor(), "Content-Type": "application/json"}
	var got webSendMsg
	old := webSend
	webSend = func(m tea.Msg) {
		if sm, ok := m.(webSendMsg); ok {
			got = sm
			sm.done <- webSendReply{}
		}
	}
	t.Cleanup(func() { webSend = old })
	b, _ := json.Marshal(map[string]string{"id": "live", "base": "held", "text": "  two\nlines  "})
	if w := webReq(s, "POST", "/p/"+s.token+"/send", string(b), good); w.Code != http.StatusNoContent {
		t.Fatalf("send: %d %s", w.Code, w.Body)
	}
	if got.id != "live" || got.base != "held" || got.text != "two lines" {
		t.Fatalf("got %+v", got)
	}
	if w := webReq(s, "POST", "/p/"+s.token+"/send", `{"id":"live","base":"","text":"a\u0007b"}`, good); w.Code != http.StatusBadRequest {
		t.Errorf("control characters: %d", w.Code)
	}
}

func TestWebSnapshotAndSelect(t *testing.T) {
	m := chatModel(t)
	if snap := m.webSnapshot(webSnapReq{gen: m.viewGen, clock: m.frameClock(frameNow())}); snap != nil {
		t.Fatal("nothing changed: no snapshot")
	}
	snap := m.webSnapshot(webSnapReq{force: true})
	if snap == nil || len(snap.rows) == 0 || snap.sel == "" || len(snap.keys) == 0 {
		t.Fatalf("snapshot: %+v", snap)
	}
	n, _ := m.Update(webSelectMsg{id: "live"})
	m = n.(model)
	if m.selectedSession() != "live" {
		t.Fatalf("selected %q", m.selectedSession())
	}
	snap = m.webSnapshot(webSnapReq{force: true})
	if snap.sel != "live" || !snap.live || !snap.box {
		t.Fatalf("a live session has its box: %+v", snap)
	}
	// A key from the page is that key.
	n, _ = m.Update(webKeyMsg{key: tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'?'}}})
	if m = n.(model); !m.helpOpen {
		t.Fatal("? from the page should do what ? does")
	}
}

func TestWebStartIsLoopbackOnly(t *testing.T) {
	if _, err := webStart("0.0.0.0:0", ""); err == nil {
		webStop()
		t.Fatal("a non-loopback address must be refused")
	}
	s, err := webStart("127.0.0.1:0", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(webStop)
	if !strings.HasPrefix(s.link(), "http://127.0.0.1:") || len(s.token) != 48 {
		t.Fatalf("link %s", s.link())
	}
	if again, _ := webStart("", ""); again != s {
		t.Fatal("a running web UI is returned as it is")
	}
}

// webMenuWith is ^T B's menu with its rows as drawn, the test failing
// unless it opened.
func webMenuWith(t *testing.T, m model) (model, string) {
	t.Helper()
	m, _ = useSetting(m, "b")
	if !m.webMenuOpen {
		t.Fatal("^T B opens the web UI's menu")
	}
	return m, strip2(m.View())
}

func TestWebMenuTurnsOnOpensAndOff(t *testing.T) {
	m := chatModel(t)
	old, oldOpen, oldBye := webDefault, webOpen, webByeWait
	webDefault, webByeWait = "127.0.0.1:0", 0
	var opened []string
	webOpen = func(l string) { opened = append(opened, l) }
	t.Cleanup(func() { webDefault, webOpen, webByeWait = old, oldOpen, oldBye; webStop() })

	// Off: open, or on without opening; never off. The key alone changes nothing.
	m, v := webMenuWith(t, m)
	if !strings.Contains(v, "1 Open in browser (turns it on first)") || !strings.Contains(v, "2 Turn on without opening") || strings.Contains(v, "Turn off") {
		t.Fatalf("off, the menu offers open and on:\n%s", v)
	}
	if m.webOn {
		t.Fatal("^T B by itself turns nothing on")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.webMenuOpen || m.webOn {
		t.Fatal("esc leaves it as it is")
	}

	// Turn on without opening.
	m, _ = webMenuWith(t, m)
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("2")})
	if m.webMenuOpen || !m.webOn || !loadSettings().Web {
		t.Fatal("2 turns it on and saves it")
	}
	if a, _ := webRunning(); a == "" || len(opened) != 0 {
		t.Fatalf("on without opening: running %q, opened %v", a, opened)
	}
	if head := strip2(strings.Split(m.View(), "\n")[0]); strings.Contains(head, "^T B web: on") {
		t.Fatalf("the header should omit browser status: %s", head)
	}

	// On: open, or off; never on again.
	m, v = webMenuWith(t, m)
	if !strings.Contains(v, "1 Open in browser") || strings.Contains(v, "turns it on first") || !strings.Contains(v, "2 Turn off") || strings.Contains(v, "without opening") {
		t.Fatalf("on, the menu offers open and off:\n%s", v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter}) // the cursor starts on open
	if len(opened) != 1 || !strings.Contains(opened[0], "/p/") || !m.webOn {
		t.Fatalf("enter opens the page: %v", opened)
	}

	// Off: saved at once; the server closes once the pages are told.
	m, _ = webMenuWith(t, m)
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.webOn || loadSettings().Web || cmd == nil {
		t.Fatal("turn off saves it and stops the server after telling the pages")
	}
	cmd()
	if a, _ := webRunning(); a != "" {
		t.Fatal("still running")
	}

	// Open from off turns it on first.
	m, _ = webMenuWith(t, m)
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("1")})
	if !m.webOn || !loadSettings().Web || len(opened) != 2 {
		t.Fatalf("open from off turns it on and opens it: on %v, opened %v", m.webOn, opened)
	}
}

func TestWebTurnedOnAgainBeforeItStops(t *testing.T) {
	m := chatModel(t)
	old, oldBye := webDefault, webByeWait
	webDefault, webByeWait = "127.0.0.1:0", 0
	t.Cleanup(func() { webDefault, webByeWait = old, oldBye; webStop() })
	m.webTurnOn(false)
	cmd := m.webTurnOff()
	m.webTurnOn(false) // before the bye wait is over
	cmd()
	if a, _ := webRunning(); a == "" || !m.webOn {
		t.Fatal("turned on again before it stopped, it keeps serving")
	}
}

func TestWebStreamSaysTurnedOff(t *testing.T) {
	s := testWeb(t)
	s.bye.Store(true)
	w := webReq(s, "GET", "/p/"+s.token+"/events?b="+webBuild(), "", nil)
	if !strings.Contains(w.Body.String(), `"stopped"`) || !strings.Contains(w.Body.String(), "turned off") {
		t.Fatalf("a turned-off web UI tells the page: %q", w.Body.String())
	}
}

func TestWebMenuHelp(t *testing.T) {
	m := chatModel(t)
	for _, k := range m.shortcuts() {
		if k[0] == "^T B" {
			t.Fatal("retired browser shortcut")
		}
	}
	m, _ = useSetting(m, "b")
	if !m.webMenuOpen {
		t.Fatal("browser menu unavailable")
	}
}

func TestWebSendKeepsSpacing(t *testing.T) {
	s := testWeb(t)
	good := map[string]string{"Origin": "http://127.0.0.1:7468", "X-CCS-CSRF": s.csrfFor(), "Content-Type": "application/json"}
	var got webSendMsg
	old := webSend
	webSend = func(m tea.Msg) {
		if sm, ok := m.(webSendMsg); ok {
			got = sm
			sm.done <- webSendReply{}
		}
	}
	t.Cleanup(func() { webSend = old })
	b, _ := json.Marshal(map[string]string{"id": "live", "base": "", "text": `!ls -- "a  b"`})
	if w := webReq(s, "POST", "/p/"+s.token+"/send", string(b), good); w.Code != http.StatusNoContent {
		t.Fatalf("send: %d", w.Code)
	}
	if got.text != `!ls -- "a  b"` {
		t.Fatalf("spacing inside the line must stay: %q", got.text)
	}
}

func TestWebSendDoesNotReplaceNewerDraft(t *testing.T) {
	s := testWeb(t)
	m := boxModel(t, "idle", t.TempDir())
	m.chatInput.SetValue("new terminal text")
	type outcome struct {
		text    string
		sending bool
	}
	result := make(chan outcome, 1)
	old := webSend
	webSend = func(msg tea.Msg) {
		next, cmd, _ := m.updateWeb(msg)
		result <- outcome{next.chatInput.Value(), cmd != nil}
	}
	t.Cleanup(func() { webSend = old })
	headers := map[string]string{"Origin": "http://127.0.0.1:7468", "X-CCS-CSRF": s.csrfFor(), "Content-Type": "application/json"}
	body := `{"id":"live","base":"original draft","text":"browser submission"}`
	w := webReq(s, "POST", "/p/"+s.token+"/send", body, headers)
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), webDraftConflict) {
		t.Fatalf("stale send: HTTP %d: %s", w.Code, w.Body)
	}
	if got := <-result; got.text != "new terminal text" || got.sending {
		t.Fatalf("stale send: draft %q, sending %t", got.text, got.sending)
	}
	if strings.Contains(w.Body.String(), "new terminal text") || w.Header().Get("Content-Type") == "application/json" {
		t.Error("a stale send must not adopt the terminal draft")
	}
	// Leaving out the base is not a way to submit unconditionally.
	if w := webReq(s, "POST", "/p/"+s.token+"/send", `{"id":"live","text":"no base"}`, headers); w.Code != http.StatusBadRequest {
		t.Fatalf("missing base: HTTP %d", w.Code)
	}
	body = `{"id":"live","base":"new terminal text","text":"updated browser text"}`
	if w := webReq(s, "POST", "/p/"+s.token+"/send", body, headers); w.Code != http.StatusNoContent {
		t.Fatalf("matching send: HTTP %d: %s", w.Code, w.Body)
	}
	if got := <-result; got.text != "" || !got.sending {
		t.Fatalf("matching send: %+v", got)
	}
	s.bye.Store(true)
	if w := webReq(s, "POST", "/p/"+s.token+"/send", body, headers); w.Code != http.StatusForbidden {
		t.Fatalf("send after switch off: %d", w.Code)
	}
	select {
	case <-result:
		t.Fatal("send reached model")
	default:
	}
	s.bye.Store(false)
	m.sending = true
	w = webReq(s, "POST", "/p/"+s.token+"/send", body, headers)
	var refused webSendReply
	if w.Code != http.StatusUnprocessableEntity || w.Header().Get("Content-Type") != "application/json" || json.Unmarshal(w.Body.Bytes(), &refused) != nil || refused.Draft != "updated browser text" || refused.Error == "" {
		t.Fatalf("refused after saving draft: HTTP %d: %s", w.Code, w.Body)
	}
	if got := <-result; got.sending || got.text != refused.Draft {
		t.Fatalf("refusal: %+v", got)
	}
}

func TestWebSendAfterTemporaryRefusal(t *testing.T) {
	for _, base := range []string{"", "first draft"} {
		t.Run(base, func(t *testing.T) {
			m := boxModel(t, "idle", t.TempDir())
			m.chatInput.SetValue(base)
			m.sending = true
			post := func() (string, bool) {
				reply := make(chan webSendReply, 1)
				next, cmd, _ := m.updateWeb(webSendMsg{id: "live", text: "second", base: base, done: reply})
				m = next
				result := <-reply
				if result.Draft != "" {
					base = result.Draft
				}
				return result.Error, cmd != nil
			}
			if why, submitted := post(); why == "" || why == webDraftConflict || submitted {
				t.Fatalf("temporary refusal = %q, submitted %v", why, submitted)
			}
			m.sending = false
			if why, submitted := post(); why != "" || !submitted || m.pending["live"] != "second" {
				t.Fatalf("retry: %q, submitted %v, pending %q", why, submitted, m.pending["live"])
			}
		})
	}
}

func TestWebSendRefusedWhileSomethingHasTheKeyboard(t *testing.T) {
	m := chatModel(t)
	m.helpOpen = true
	ch := make(chan webSendReply, 1)
	n, _ := m.Update(webSendMsg{id: "live", text: "hello", done: ch})
	m = n.(model)
	if why := <-ch; why.Error == "" {
		t.Fatal("an Enter with help open must not be sent")
	}
	if !m.helpOpen || m.chatInput.Value() != "" {
		t.Fatal("nothing in ccs changes")
	}
	img := make(chan string, 1)
	n, _ = m.Update(webImageMsg{id: "live", path: filepath.Join(t.TempDir(), "x.png"), done: img})
	if r := <-img; !strings.HasPrefix(r, "!") {
		t.Fatalf("an image with help open: %q", r)
	}
}

func TestWebImageGoesOnlyToItsSession(t *testing.T) {
	m := chatModel(t)
	ch := make(chan string, 1)
	n, _ := m.Update(webImageMsg{id: "gone", path: filepath.Join(t.TempDir(), "x.png"), done: ch})
	m = n.(model)
	if r := <-ch; !strings.HasPrefix(r, "!") {
		t.Fatalf("a session not listed must be refused, not another's box: %q", r)
	}
	if m.pasted["live"] != nil || m.pasted["idle"] != nil {
		t.Fatal("attached to another session")
	}
}

func TestWebDraftIsKeptByCCS(t *testing.T) {
	m := chatModel(t)
	n, _ := m.Update(webSelectMsg{id: "live"})
	m = n.(model)
	n, _ = m.Update(webDraftMsg{id: "live", text: "half typed"})
	m = n.(model)
	if m.chatInput.Value() != "half typed" || m.lastKeyAt.IsZero() {
		t.Fatalf("draft %q", m.chatInput.Value())
	}
	n, _ = m.Update(webDraftMsg{id: "idle", text: "elsewhere"})
	if m = n.(model); m.chatInput.Value() != "half typed" {
		t.Fatal("a draft for a session not selected must not land in this box")
	}
	if snap := m.webSnapshot(webSnapReq{force: true}); snap.boxText != "half typed" {
		t.Fatalf("the page gets ccs's box back: %q", snap.boxText)
	}
}

func TestWebImageMustBeWhatItClaims(t *testing.T) {
	s := testWeb(t)
	hdr := map[string]string{"Origin": "http://127.0.0.1:7468", "X-CCS-CSRF": s.csrfFor(), "Content-Type": "image/webp", "X-CCS-Draft": fmt.Sprintf("%x", sha256.Sum256(nil))}
	if w := webReq(s, "POST", "/p/"+s.token+"/image?id=live", "\x00", hdr); w.Code != http.StatusBadRequest {
		t.Fatalf("a NUL byte isn't a WebP: %d", w.Code)
	}
}

func TestWebCSRFSurvivesARestart(t *testing.T) {
	a, b := testWeb(t), testWeb(t)
	if a.csrfFor() != b.csrfFor() {
		t.Fatal("the same token must give the same CSRF token, so a page open across an update still posts")
	}
}

func TestWebKeyNeverQuitsCCS(t *testing.T) {
	m := chatModel(t)
	m.items, m.filtered = nil, nil // no sessions at all: Enter quits ccs
	m.chatFocus = false
	n, cmd := m.Update(webKeyMsg{key: tea.KeyMsg{Type: tea.KeyEnter}})
	m = n.(model)
	if m.quitting || cmd != nil {
		t.Fatal("a key from the page must never quit the ccs serving it")
	}
	if m.errorMsg != webQuitNote {
		t.Fatalf("note %q", m.errorMsg)
	}
}

func TestWebClicksWaitWhileAPromptIsOpen(t *testing.T) {
	m := chatModel(t)
	m.helpOpen = true
	before := m.selectedSession()
	n, _ := m.Update(webSelectMsg{id: "live"})
	if m = n.(model); m.selectedSession() != before || m.errorMsg != webBusyNote {
		t.Fatalf("a click with a popup open moved the selection to %q", m.selectedSession())
	}
}

func TestWebSendAfterItsRequestGaveUp(t *testing.T) {
	m := chatModel(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ch := make(chan webSendReply, 1)
	n, _ := m.Update(webSendMsg{ctx: ctx, id: "live", text: "hello", done: ch})
	if m = n.(model); m.chatInput.Value() != "" || len(ch) != 0 {
		t.Fatal("a send the page was told failed must not go later")
	}
}

func TestParseWebKeyAltDoesntGetRoundRefusals(t *testing.T) {
	for _, k := range []string{"alt+ctrl+c"} {
		if _, err := parseWebKey(k); err == nil {
			t.Errorf("%s must be refused", k)
		}
	}
}

// ctrl+z from the page is the undo key, as in the terminal: it reaches the
// model as KeyCtrlZ and never suspends ccs.
func TestWebCtrlZUndoesAndDoesntSuspend(t *testing.T) {
	km, err := parseWebKey("ctrl+z")
	if err != nil || km.Type != tea.KeyCtrlZ {
		t.Fatalf("ctrl+z from the page: %v, %v", km, err)
	}
	m := historyModel(t)
	m = jump(m, "b")
	m, _ = chord(m, "p")
	if p := m.marks.Pinned; len(p) != 1 || p[0] != "b" {
		t.Fatalf("not pinned: %v", p)
	}
	n, cmd := m.Update(webKeyMsg{key: km})
	m = n.(model)
	if len(m.marks.Pinned) != 0 || !strings.Contains(m.noteMsg, "undid: pinned it") {
		t.Errorf("a web ctrl+z undoes the pin: %v %q", m.marks.Pinned, m.noteMsg)
	}
	if m.quitting {
		t.Error("a web ctrl+z must not quit ccs")
	}
	if cmd != nil {
		if _, ok := cmd().(tea.SuspendMsg); ok {
			t.Error("a web ctrl+z must not suspend ccs")
		}
	}
}

func TestAnsiHTMLDropsStringEscapes(t *testing.T) {
	if got := ansiHTML("a\033P1;2|secret\033\\b\033_apc\007c\033]0;t\033\\d"); got != "abcd" {
		t.Fatalf("DCS, APC and OSC strings must go whole: %q", got)
	}
}

func TestWebSendLimitIsTheBoxs(t *testing.T) {
	s := testWeb(t)
	good := map[string]string{"Origin": "http://127.0.0.1:7468", "X-CCS-CSRF": s.csrfFor(), "Content-Type": "application/json"}
	b, _ := json.Marshal(map[string]string{"id": "live", "base": "", "text": strings.Repeat("x", webBoxMax+1)})
	if w := webReq(s, "POST", "/p/"+s.token+"/send", string(b), good); w.Code != http.StatusBadRequest {
		t.Fatalf("over the box's limit must be refused, not cut short: %d", w.Code)
	}
}

// The page hides its message box while ccs hides its own (a question or a
// menu in the session's tab), which drops the browser's focus to the page.
// Seen by hand: typing carried on into ccs's search, where Enter opens the
// top match. The page must give the box the keys back when it returns for
// the same session, and forget that on Esc, a list click or a new
// selection. Keep this check available on machines without Node.
func TestWebBoxGetsTheKeysBackAfterHiding(t *testing.T) {
	js := string(webAppJS)
	for _, want := range []string{
		`if (!s.box && !form.hidden && document.activeElement === box) boxBack = true;`,
		`if (s.box && boxBack && !popup && !openingTabs) { boxBack = false; box.focus(); }`,
		`if (changedSel) { boxBack = false;`,
		`if (k === "esc" && modal.hidden) boxBack = false;`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
	if strings.Index(js, "boxBack = true") > strings.Index(js, "form.hidden = !s.box") {
		t.Error("app.js must note the box had focus before hiding it, since hiding moves the focus")
	}
}

// The page drew two message boxes for a live session: the TUI's bordered
// box inside the bottom pane, then its own textarea. It shows one, its own,
// so the bottom pane keeps the status line (and any ! output) and drops the
// box; a question in the box's place is drawn as in the TUI. The terminal
// keeps its box.
func TestWebBottomHasNoSecondMessageBox(t *testing.T) {
	m := chatModel(t)
	n, _ := m.Update(webSelectMsg{id: "live"})
	m = n.(model)
	m.chatFocus = true
	if !strings.Contains(m.chatView(), "╭") {
		t.Fatal("the terminal keeps its bordered box")
	}
	snap := m.webSnapshot(webSnapReq{force: true})
	if !snap.box || !snap.boxFocus {
		t.Fatalf("box %v boxFocus %v", snap.box, snap.boxFocus)
	}
	if len(snap.bottom) != 1 {
		t.Fatalf("only the status line under the conversation, got %q", snap.bottom)
	}
	for _, l := range snap.bottom {
		if strings.ContainsAny(l, "╭╰│") || strings.Contains(l, "message Busy one") {
			t.Fatalf("the TUI's box is drawn on the page: %q", snap.bottom)
		}
	}

	// The ! mode hint comes from the draft the page keeps in ccs's box.
	m.chatInput.SetValue("!ls")
	snap = m.webSnapshot(webSnapReq{force: true})
	if got := strings.TrimSpace(ansi.Strip(snap.bottom[0])); !strings.HasPrefix(got, "!") {
		t.Fatalf("the status line should say where !ls runs: %q", got)
	}

	// Not focused: the page leaves typing with ccs's search.
	m.chatInput.SetValue("")
	m.chatFocus = false
	if snap = m.webSnapshot(webSnapReq{force: true}); snap.boxFocus {
		t.Fatal("boxFocus while ccs's box doesn't have the keys")
	}

	// A question in the box's place: as the TUI draws it.
	m.chatStatus = map[string]sessions.SessionStat{"live": {Status: "waiting"}}
	snap = m.webSnapshot(webSnapReq{force: true})
	if snap.box || snap.boxFocus || !slices.Equal(snap.bottom, strings.Split(m.chatView(), "\n")) {
		t.Fatalf("a waiting session's bottom pane is the TUI's: %q", snap.bottom)
	}
}

// With ccs's box hidden from the page, typing meant for it goes to the
// textarea, and the textarea mirrors ccs's draft while it isn't being edited.
// Pin the served script even on machines without Node.
func TestWebTypingLandsInThePageBox(t *testing.T) {
	js := string(webAppJS)
	for _, want := range []string{
		`boxKeys = !!s.boxFocus;`,
		`sentRevision = revision;`,
		`s.boxReturn > lastReturn && sentRevision === boxRevision && s.boxText && document.activeElement === box`,
		"box.addEventListener(\"input\", () => {\n    boxRevision++;",
		`if (target === draft && edit === target.edit && box.value === text) {`,
		`if (boxKeys && !form.hidden && modal.hidden && !chord && [...k].length === 1 && !(k === "?" && !box.value)) {`,
		`box.setRangeText(k, box.value.length, box.value.length, "end");`,
		`else if ((document.activeElement !== box || (!box.value && !editedHere)) && !uploads.has(sel) && !draftT && !drafting && !draft.save && draft.held === undefined && typeof s.boxText === "string" && box.value !== s.boxText) {`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
	if strings.Index(js, "if (boxKeys && !form.hidden") > strings.Index(js, "press([k]);\n  });") {
		t.Error("text for the box must be caught before the key goes to ccs")
	}
}

// Rows join up as in a terminal: a background is a cell-high block, and the
// tree's guides are drawn by the page, not left to the font's glyphs.
func TestAnsiHTMLRowsJoin(t *testing.T) {
	got := ansiHTML("\033[90m│ ├ \033[0m\033[44mname\033[0m")
	if strings.Count(got, `<span class="bx" style="background:`) != 2 || !strings.Contains(got, ">│</span>") || !strings.Contains(got, ">├</span>") {
		t.Fatalf("box-drawing characters must be drawn by the page, keeping the character: %s", got)
	}
	if !strings.Contains(got, `<span class="bg" style="background:var(--c4)">name</span>`) {
		t.Fatalf("a background must be a cell-high block: %s", got)
	}
	if !strings.Contains(ansiHTML("\033[7mx"), `class="bg"`) {
		t.Fatal("reverse video is a background too")
	}
	if strings.Contains(ansiHTML("\033[31mx ▸ ✻ é"), "class=") {
		t.Fatal("only backgrounds and box-drawing characters get a class")
	}
	// ├ reaches the top, right and bottom edges and not the left.
	if css := boxCSS('├'); strings.Count(css, "linear-gradient") != 3 || strings.Contains(css, "0 50%/") {
		t.Fatalf("├: %s", css)
	}
	if boxCSS('a') != "" || boxCSS(utf8.RuneError) != "" {
		t.Fatal("other characters are text")
	}
	if got := ansiHTML("a\xe2\x94b"); got != "a\xe2\x94b" { // cut UTF-8 stays as it was
		t.Fatalf("a cut character: %q", got)
	}
}

// Every list row kind (a session's two lines, a section header, a fold line)
// is one box with one left edge, so column N sits at the same x on all of
// them and a tree's guides run straight through: app.js builds each as a
// div directly in the list, and only the one rule for those divs gives a
// row padding, a margin or a left border.
func TestWebListRowsShareOneGrid(t *testing.T) {
	css := string(webAppCSS)
	const grid = "nav#list > div { padding: 0 0 0 4px; margin: 0; border-left: 3px solid transparent; }"
	if !strings.Contains(css, grid) {
		t.Fatalf("the list's rows need one shared box: %s", grid)
	}
	bare := regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(css, "") // comments aren't rules
	for _, rule := range strings.Split(bare, "}") {
		sel, decl, ok := strings.Cut(rule, "{")
		if !ok || !strings.Contains(sel, "nav#list") || strings.TrimSpace(sel) == "nav#list > div" {
			continue
		}
		if strings.TrimSpace(sel) == "nav#list" || strings.HasPrefix(strings.TrimSpace(sel), "@media") {
			continue // the list itself, not its rows
		}
		for _, d := range strings.Split(decl, ";") {
			prop, _, _ := strings.Cut(strings.TrimSpace(d), ":")
			prop = strings.TrimSpace(prop)
			if strings.HasPrefix(prop, "padding") || strings.HasPrefix(prop, "margin") || prop == "border" ||
				prop == "border-left" || prop == "border-left-width" || prop == "border-width" || prop == "width" {
				t.Fatalf("%q sets %s: rows would no longer share one left edge", strings.TrimSpace(sel), prop)
			}
		}
	}
	js := string(webAppJS)
	_, rows, _ := strings.Cut(js, "for (const r of s.rows || [])")
	rows, _, _ = strings.Cut(rows, "const listHTML")
	if strings.Count(rows, `document.createElement("div")`) != 1 || !strings.Contains(js, `d.className = "row"`) ||
		!strings.Contains(js, `d.className = "hdr"`) {
		t.Fatal("app.js must build every list row kind as the same element")
	}
}

// The page is drawn at its own width, sent with the stream, not the
// terminal's: the shared top line across the page, the summary line
// across the conversation pane. The terminal's own frame doesn't change.
// The list column is sized to whole cells by the page (fitList), and every
// row, the selected one's bar included, is drawn exactly that many cells
// wide, so nothing stops short of the divider.
func TestWebListRowsFillTheColumn(t *testing.T) {
	m := chatModel(t)
	for _, lc := range []int{30, 46, 77} {
		snap := m.webSnapshot(webSnapReq{force: true, listCols: lc})
		sel := 0
		for _, r := range snap.rows {
			if r.id == "" {
				continue
			}
			for _, l := range r.lines {
				if w := ansi.StringWidth(l); r.sel && w != lc {
					t.Errorf("the selected row is %d wide, want the column's %d: %q", w, lc, l)
				} else if w > lc {
					t.Errorf("a row is %d wide, over the column's %d", w, lc)
				}
			}
			if r.sel {
				sel++
			}
		}
		if sel != 1 {
			t.Fatalf("%d selected rows", sel)
		}
	}
	js := string(webAppJS)
	if !strings.Contains(js, `"&lcols=" + lc`) || !strings.Contains(js, "function fitList()") {
		t.Fatal("the page must size its list to whole cells and send how many")
	}
}

// The tab says ccs: its title, and an icon served under the secret path,
// behind the same checks, which the CSP's img-src 'self' allows.
func TestWebPageHasTitleAndIcon(t *testing.T) {
	s := testWeb(t)
	base := "/p/" + s.token
	page := webReq(s, "GET", base+"/", "", nil)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "<title>ccs</title>") ||
		!strings.Contains(page.Body.String(), `<link rel="icon" href="`+base+`/icon.svg" type="image/svg+xml">`) {
		t.Fatalf("the page needs the ccs title and its icon: %d %s", page.Code, page.Body.String())
	}
	if csp := page.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "img-src 'self'") {
		t.Fatalf("the CSP must allow the page's own icon: %s", csp)
	}
	icon := webReq(s, "GET", base+"/icon.svg", "", nil)
	if icon.Code != http.StatusOK || icon.Header().Get("Content-Type") != "image/svg+xml" || !strings.Contains(icon.Body.String(), ">ccs</text>") {
		t.Fatalf("icon: %d %q %s", icon.Code, icon.Header().Get("Content-Type"), icon.Body.String())
	}
	if w := webReq(s, "GET", "/icon.svg", "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("outside the secret path the icon is a 404 like anything else: %d", w.Code)
	}
}

func TestWebDrawsAtThePagesWidth(t *testing.T) {
	m := chatModel(t)
	termW := m.width
	widest := func(ls []string) int {
		w := 0
		for _, l := range ls {
			w = max(w, ansi.StringWidth(l))
		}
		return w
	}
	snap := m.webSnapshot(webSnapReq{force: true, topCols: termW + 60, paneCols: 30})
	if w := widest(snap.top); w <= termW || w > termW+60 {
		t.Fatalf("top drawn %d wide, want the page's %d (terminal %d)", w, termW+60, termW)
	}
	if len(snap.head) == 0 || ansi.StringWidth(snap.head[0]) > 30 { // it is wider at the terminal's 120
		t.Fatalf("summary line drawn %q, want it cut to the pane's 30, not the terminal's width", snap.head)
	}
	if m.width != termW || m.paneCols != 0 {
		t.Fatal("the terminal's own size must stay as it was")
	}
	js := string(webAppJS)
	if !strings.Contains(js, `"&tcols=" + tcols()`) {
		t.Fatal("the page must send its own width")
	}
	// A click on the summary line does what the TUI's does: ^X F.
	if !strings.Contains(js, `head.addEventListener("click"`) || !strings.Contains(js, `press(["ctrl+x", "f"])`) {
		t.Fatal("a click on the summary line must show or hide the details")
	}
	if strings.Contains(js, "s.acct") {
		t.Fatal("obsolete account click target")
	}
	css := string(webAppCSS)
	for _, id := range []string{"header#top {", "#head {", "#body {", "#bottom {"} {
		_, rest, _ := strings.Cut(css, "\n"+id)
		rule, _, _ := strings.Cut(rest, "}")
		if strings.Contains(rule, "overflow-x: auto") || strings.Contains(rule, "overflow: auto") {
			t.Fatalf("%s must never scroll sideways: %s", id, rule)
		}
	}
}

// A popup sits in the middle of the browser window both ways, as it does in
// the terminal, at any window size: the page draws it as its own element,
// so CSS centres it on the viewport rather than ccs on its rows.
func TestWebPopupIsCentredOnThePage(t *testing.T) {
	css := string(webAppCSS)
	_, rest, ok := strings.Cut(css, "\n#modal {")
	if !ok {
		t.Fatal("app.css has no #modal rule")
	}
	rule, _, _ := strings.Cut(rest, "}")
	for _, want := range []string{"position: fixed", "inset: 50% 50% auto auto", "transform: translate(50%, -50%)", "max-height: 86vh"} {
		if !strings.Contains(rule, want) {
			t.Fatalf("#modal must be centred on the window (%s): %s", want, rule)
		}
	}
}

// The board, the divider and sticky rows remain mounted during a
// confirmation. A fixed element with an automatic stacking level loses
// to all of them, even though it is later in the document.
func TestWebPopupAboveInteractiveLayers(t *testing.T) {
	css := string(webAppCSS)
	level := func(selector string) int {
		rules := regexp.MustCompile("\n"+regexp.QuoteMeta(selector)+`\s*\{([^}]*)\}`).FindAllStringSubmatch(css, -1)
		if len(rules) == 0 {
			t.Fatalf("missing %s", selector)
		}
		declaration := regexp.MustCompile(`z-index:\s*([0-9]+)`)
		value := 0
		for _, rule := range rules {
			if z := declaration.FindStringSubmatch(rule[1]); z != nil {
				n, err := strconv.Atoi(z[1])
				if err != nil {
					t.Fatal(err)
				}
				value = n
			}
		}
		return value
	}
	modal := level("#modal")
	for _, under := range []string{"#sections", "#divider", "nav#list .row.sel", "#list .sticky", "#pin", "#jump"} {
		if behind := level(under); behind >= modal {
			t.Errorf("%s at %d can obscure an active confirmation at %d", under, behind, modal)
		}
	}
}

// The page pins the user message the part in view answers, as the terminal
// does: the server sends each message's first line and pinned row, none
// while a search is typed, and the page draws the last one above the top
// row in view.
func TestWebPinsUserMessages(t *testing.T) {
	lines := []string{
		userBg + "❯ first ask\033[0m",
		userBg + "  goes on\033[0m",
		"",
		"● a reply",
		"",
		userBg + "❯ second ask\033[0m",
		"● another reply",
	}
	pins := webPins(lines, "", 40)
	if len(pins) != 2 || pins[0].At != 0 || pins[1].At != 5 {
		t.Fatalf("pins = %+v, want the two user messages' first lines", pins)
	}
	if !strings.Contains(pins[0].Row, "first ask …") || !strings.Contains(pins[1].Row, "second ask") {
		t.Fatalf("pinned rows = %q, %q", pins[0].Row, pins[1].Row)
	}
	if webPins(lines, "ask", 40) != nil {
		t.Fatal("no pins while a search is typed: that view is excerpts")
	}
	js := string(webAppJS)
	for _, want := range []string{"function pinRow()", `body.addEventListener("scroll", pinRow`, "s.pins"} {
		if !strings.Contains(js, want) {
			t.Fatalf("app.js must pin the user message on scroll: missing %s", want)
		}
	}
	if !strings.Contains(webIndexHTML, `id="pin"`) || !strings.Contains(string(webAppCSS), "\n#pin {") {
		t.Fatal("the page needs its pinned row")
	}
}

// ccs wraps the conversation at the width the page sends, so the page sends
// it again whenever the pane's width changes, not only on a window resize
// (a scrollbar, the keys panel, a zoom): otherwise lines run past the pane.
func TestWebResendsItsSizeWhenThePaneChanges(t *testing.T) {
	js := string(webAppJS)
	for _, want := range []string{"new ResizeObserver(remeasure)", "ro.observe(body)", "sizes() !== sent", `window.addEventListener("resize", remeasure)`} {
		if !strings.Contains(js, want) {
			t.Fatalf("app.js must reconnect at the pane's new size: missing %s", want)
		}
	}
}

// Tab goes to ccs, which moves to the next session that needs you (Shift+Tab
// the one before), from wherever the browser's focus is: a capture-phase
// listener on the window takes it before any button, link or the message
// box, and keeps the browser's tab order from moving focus instead. There
// is no JS test runner, so this pins the served script.
func TestWebForwardsTab(t *testing.T) {
	js := string(webAppJS)
	_, capture, ok := strings.Cut(js, `window.addEventListener("keydown", (e) => {`)
	if !ok {
		t.Fatal("Tab must be taken by a keydown listener on the window")
	}
	capture, _, _ = strings.Cut(capture, "}, true);")
	for _, want := range []string{
		`if (e.key !== "Tab" || e.isComposing || e.metaKey) return;`, // an IME keeps it
		"e.preventDefault();",
		"e.stopImmediatePropagation();",
		`const k = e.shiftKey ? "shift+tab" : "tab";`,
		"if (e.target === box) press([k], syncDraft());", // the box's text first, as for its other keys
		"else press([k]);",
	} {
		if !strings.Contains(capture, want) {
			t.Fatalf("the window's Tab listener is missing %s", want)
		}
	}
	if strings.Index(js, `window.addEventListener("keydown"`) > strings.Index(js, `document.addEventListener("keydown"`) {
		t.Fatal("the Tab listener must be added before the page's other key listeners")
	}
	m := chatModel(t)
	before := m.cursor
	res, _ := m.Update(webKeyMsg{key: tea.KeyMsg{Type: tea.KeyTab}})
	after := res.(model)
	if after.cursor == before && after.errorMsg != "nothing needs you" {
		t.Fatal("Tab from the page must do what Tab does in ccs")
	}
	res, _ = m.Update(webKeyMsg{key: tea.KeyMsg{Type: tea.KeyShiftTab}})
	after = res.(model)
	if after.cursor == before && after.errorMsg != "nothing needs you" {
		t.Fatal("Shift+Tab from the page must do what it does in ccs")
	}
}

// A page gets the conversation's last lines, not all of it: a long session
// sent whole froze the page each time it changed, and keys waited behind it.
func TestWebSendsTheConversationsEnd(t *testing.T) {
	s := testWeb(t)
	for i := range 5000 {
		s.raw = append(s.raw, fmt.Sprintf("line %d", i))
	}
	s.html = make([]string, len(s.raw))
	s.pins = []webPin{{At: 10, Row: "a"}, {At: 2900, Row: "b"}, {At: 4000, Row: "c"}}
	body, from, pins := s.window(webBodyLines)
	if len(body) != webBodyLines || from != 3000 || body[0] != "line 3000" || body[len(body)-1] != "line 4999" {
		t.Fatalf("window: %d lines from %d, first %q", len(body), from, body[0])
	}
	if s.html[0] != "" {
		t.Fatal("lines before the window aren't converted")
	}
	// The pin in view, and the last one before it (pinned over the top).
	if len(pins) != 2 || pins[0] != (webPin{At: -100, Row: "b"}) || pins[1] != (webPin{At: 1000, Row: "c"}) {
		t.Fatalf("pins = %+v", pins)
	}
	if body, from, _ := s.window(webMaxBodyLines); len(body) != 5000 || from != 0 {
		t.Fatal("asking for more than there is gives it all")
	}
	js := string(webAppJS)
	for _, want := range []string{`"&blines=" + blines`, "s.bodySame", "s.bodyFrom", "blines *= 2; connect();"} {
		if !strings.Contains(js, want) {
			t.Fatalf("app.js must ask for the conversation's end and more as it scrolls up: missing %s", want)
		}
	}
}

// An unchanged conversation isn't sent again: the list ticking, a clock or
// the 30s refresh would otherwise resend all of it.
func TestWebDoesntResendAnUnchangedConversation(t *testing.T) {
	m := chatModel(t)
	snap := m.webSnapshot(webSnapReq{force: true, paneCols: 80})
	if snap == nil || snap.conv == nil {
		t.Fatal("no conversation in the snapshot")
	}
	s := testWeb(t)
	var sent webBodySent
	first := s.page(snap, 80, webBodyLines, &sent)
	if first.BodySame || len(first.Body) == 0 {
		t.Fatalf("the first snapshot carries the conversation: %+v", first.Body)
	}
	if again := s.page(snap, 80, webBodyLines, &sent); !again.BodySame || again.Body != nil {
		t.Fatal("the same conversation again must be left out")
	}
	// A board leaves the conversation in place. An empty search or a
	// session screen with no preview clears it, even if the same session
	// returns immediately. Other streams keep their own copy.
	untouched := sent
	for _, middle := range []*webSnap{{screen: &webScreen{}}, {}, {screen: &webScreen{session: true}}} {
		frame := s.page(middle, 80, webBodyLines, &sent)
		if frame.BodySame != (middle.screen != nil && !middle.screen.session) {
			t.Fatal("the page kept the wrong background")
		}
		next := s.page(snap, 80, webBodyLines, &sent)
		if frame.BodySame {
			if !next.BodySame {
				t.Error("resent an untouched background conversation")
			}
			continue
		}
		if next.BodySame || !slices.Equal(next.Body, first.Body) {
			t.Error("conversation stayed blank after the empty frame")
		}
		if !s.page(snap, 80, webBodyLines, &sent).BodySame {
			t.Error("resent a restored conversation twice")
		}
	}
	if !s.page(snap, 80, webBodyLines, &untouched).BodySame {
		t.Error("invalidated a different stream")
	}
	if more := s.page(snap, 80, 2*webBodyLines, &sent); more.BodySame {
		t.Fatal("a page asking for more lines gets them")
	}
	var other webBodySent // another page, or this one reconnected
	if p := s.page(snap, 80, webBodyLines, &other); p.BodySame {
		t.Fatal("a new stream gets the conversation")
	}
}

// The page scrolls the conversation itself, so ccs's own Jump to bottom bar
// (drawn into its preview window) never shows there: the page draws its own
// and handles Shift+↓ and Shift+↑ itself, outside popups. There is no JS
// test runner, so this pins the served script.
func TestWebJumpToBottom(t *testing.T) {
	if !strings.Contains(webIndexHTML, `<button id="jump"`) || !strings.Contains(string(webAppCSS), "\n#jump {") {
		t.Fatal("the page needs its Jump to bottom bar")
	}
	if !strings.Contains(webIndexHTML, strings.TrimSpace(jumpBarLong)) {
		t.Fatalf("the bar says what ccs's says: %q", jumpBarLong)
	}
	js := string(webAppJS)
	for _, want := range []string{
		"function jumpBar()",
		`body.addEventListener("scroll", jumpBar`,
		`jump.addEventListener("click", toEnd)`,
		`if ((k === "shift+down" || k === "shift+up") && modal.hidden && sections.hidden) {`,
		`if (k === "shift+down") toEnd(); else toStart();`,
		"toTop = true; blines = 1 << 20; connect();", // the oldest needs the whole conversation
		"if (toTop && !from) { toTop = false; body.scrollTop = 0; }",
	} {
		if !strings.Contains(js, want) {
			t.Fatalf("app.js is missing %s", want)
		}
	}
	// In the message box Shift+arrows select text: the box's own listener
	// runs, and the document's leaves the box's keys alone.
	_, doc, _ := strings.Cut(js, `document.addEventListener("keydown", (e) => {`)
	if !strings.HasPrefix(strings.TrimSpace(doc), "if (e.target === box) return;") {
		t.Fatal("the page's key listener must leave the message box's keys to it")
	}
}

// The page names its build and loads its script and style under it, so a
// reload after an update never runs a script the browser kept, and nothing
// it loads may be cached.
func TestWebPageLoadsVersionedAssets(t *testing.T) {
	s := testWeb(t)
	base := "/p/" + s.token
	page := webReq(s, "GET", base+"/", "", nil)
	html := page.Body.String()
	b := webBuild()
	if len(b) != 16 {
		t.Fatalf("build id %q", b)
	}
	for _, want := range []string{
		`<meta name="ccs-build" content="` + b + `">`,
		`<link rel="stylesheet" href="` + base + `/app.css?v=` + b + `">`,
		`<script src="` + base + `/app.js?v=` + b + `" defer></script>`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("the page must load %s: %s", want, html)
		}
	}
	for _, p := range []string{"/", "/app.js?v=" + b, "/app.css?v=" + b} {
		w := webReq(s, "GET", base+p, "", nil)
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %d, Cache-Control %q", p, w.Code, w.Header().Get("Cache-Control"))
		}
	}
	if js := webReq(s, "GET", base+"/app.js?v=old", "", nil); js.Body.String() != string(webAppJS) {
		t.Fatal("app.js is served whatever its v")
	}
}

// A page of another build (an update restarted ccs under it, or a page
// from before builds were checked, which sends none) is told to reload on
// its stream and never gets a snapshot in a protocol it may misread; its
// posts are refused with 409, which makes it reload too.
func TestWebOtherBuildReloads(t *testing.T) {
	s := testWeb(t)
	base := "/p/" + s.token
	for _, q := range []string{"", "?b=0123456789abcdef", "?b=0123456789abcdef&cols=80"} {
		w := webReq(s, "GET", base+"/events"+q, "", nil)
		body := w.Body.String()
		if w.Code != http.StatusOK || !strings.HasPrefix(body, "data: ") || strings.Count(body, "data: ") != 1 {
			t.Fatalf("%q: %d %q", q, w.Code, body)
		}
		var got map[string]string
		if err := json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(body, "data: "))), &got); err != nil {
			t.Fatalf("%q: %v", q, err)
		}
		if got["reload"] != webBuild() || got["stopped"] == "" {
			t.Fatalf("%q: an old page must hear reload, and stopped for one that only knows that: %v", q, got)
		}
	}

	var sent []tea.Msg
	old := webSend
	webSend = func(m tea.Msg) { sent = append(sent, m) }
	t.Cleanup(func() { webSend = old })
	good := map[string]string{"Origin": "http://127.0.0.1:7468", "X-CCS-CSRF": s.csrfFor(), "Content-Type": "application/json", "Sec-Fetch-Site": "same-origin"}
	body := `{"keys":["j"]}`
	good["X-CCS-Build"] = "0123456789abcdef"
	if w := webReq(s, "POST", base+"/key", body, good); w.Code != http.StatusConflict || len(sent) != 0 {
		t.Fatalf("a post from another build: %d %v", w.Code, sent)
	}
	good["X-CCS-Build"] = webBuild()
	if w := webReq(s, "POST", base+"/key", body, good); w.Code != http.StatusNoContent || len(sent) != 1 {
		t.Fatalf("a post from this build, with the same CSRF token after a reload: %d %v", w.Code, sent)
	}

	js := string(webAppJS)
	for _, want := range []string{
		`meta[name="ccs-build"]`,
		`"/events?b=" + encodeURIComponent(build)`,
		`if (s.reload) { reloadForBuild(`,
		`"X-CCS-Build": build`,
		`r.status === 409`,
		`location.reload()`,
	} {
		if !strings.Contains(js, want) {
			t.Fatalf("app.js must send its build and reload on another: missing %s", want)
		}
	}
}

// The page's list shows the selection pinned at its edge while its own row
// is scrolled off, as the terminal's listView does: the row is sticky to both
// edges, app.js marks which one for the dashed rule and scrolls back to it on
// a click or when the selection moves, and ccs sends the selection drawn as
// its pin (pinnedItem: no tree connectors) when that differs from its row.
func TestWebPinsTheSelectedRow(t *testing.T) {
	m := chatModel(t)
	snap := m.webSnapshot(webSnapReq{force: true, listCols: 40})
	for _, r := range snap.rows {
		if r.pin != nil {
			t.Fatalf("a row drawn as its pin needs no second copy: %+v", r)
		}
	}
	m.filtered[m.cursor].depth, m.filtered[m.cursor].lastKid = 1, true
	snap = m.webSnapshot(webSnapReq{force: true, listCols: 40})
	var sel *webRowSnap
	for i := range snap.rows {
		if snap.rows[i].sel {
			sel = &snap.rows[i]
		}
	}
	if sel == nil || sel.pin == nil {
		t.Fatalf("a nested selection needs its pin drawn apart: %+v", sel)
	}
	if strings.ContainsAny(strip2(sel.pin[0]+sel.pin[1]), "└├│") || !strings.ContainsAny(strip2(sel.lines[0]+sel.lines[1]), "└├") {
		t.Fatalf("the pin drops the tree's connectors, the row keeps them: pin %q row %q", sel.pin, sel.lines)
	}
	css := string(webAppCSS)
	for _, want := range []string{"nav#list .row.sel { position: sticky; top: -4px; bottom: -4px;", ".row.sel.pintop::after", ".row.sel.pinbot::before"} {
		if !strings.Contains(css, want) {
			t.Fatalf("app.css must pin the selected row with its rule: missing %s", want)
		}
	}
	js := string(webAppJS)
	for _, want := range []string{"function selPin()", `list.addEventListener("scroll", selPin`, "function revealSel()",
		`if (s.sel !== sel) revealSel()`, `row.classList.contains("pintop") || row.classList.contains("pinbot")`, "r.pin"} {
		if !strings.Contains(js, want) {
			t.Fatalf("app.js must pin the selection as the list scrolls: missing %s", want)
		}
	}
}

// A running session that its own open todos keep running shows ☐ N on its
// grey row in the page's list too, in the terminal's colour: the page draws
// the rows ccs's sidebarRow draws.
func TestWebListShowsKeptOpenMark(t *testing.T) {
	m := listModel(t)
	addAs(t, "boss", "", "one", "", "")
	addAs(t, "boss", "", "two", "", "")
	m.reloadLists()
	m.live = map[string]bool{"o": true}
	m.cursor = 1 // unselected rows are coloured
	snap := m.webSnapshot(webSnapReq{force: true, listCols: 40})
	for _, r := range snap.rows {
		if r.id != "o" {
			continue
		}
		html := ansiHTML(r.lines[1])
		if !strings.Contains(strip2(r.lines[1]), todoGlyph+" 2") || !strings.Contains(html, "color:"+ansi256(180)) {
			t.Fatalf("the page's row needs the todo mark in its colour: %q", html)
		}
		return
	}
	t.Fatal("no row for the running session")
}

func TestWebHiddenScreen(t *testing.T) {
	for _, needs := range []bool{false, true} {
		m := chatModel(t)
		m.openPRScreen()
		if needs {
			m.openNeeds()
		}
		for _, k := range []string{"ctrl+x", "ctrl+t", "m", "a", "c", "d", "r", "y", "enter", "tab", "ctrl+o"} {
			key, err := parseWebKey(k)
			if err != nil {
				t.Fatal(k, err)
			}
			if _, cmd, ok := m.updateWeb(webKeyMsg{key: key}); !ok || cmd != nil {
				t.Errorf("needs=%v: %s passes web guard", needs, k)
			}
		}
		for _, msg := range []tea.Msg{webSelectMsg{id: "live"}, webFoldMsg{"live"}, webDraftMsg{id: "live", text: "draft"}} {
			n, cmd, ok := m.updateWeb(msg)
			if !ok || cmd != nil || n.chatInput.Value() != "" || n.usedAt != m.usedAt {
				t.Errorf("needs=%v: %T acted", needs, msg)
			}
		}
		ch := make(chan string, 1)
		reply := make(chan webSendReply, 1)
		m.updateWeb(webSendMsg{id: "live", text: "hello", done: reply})
		m.updateWeb(webImageMsg{id: "live", path: filepath.Join(t.TempDir(), "fake.png"), done: ch})
		if (<-reply).Error != webBusyNote || <-ch != "!"+webBusyNote {
			t.Errorf("needs=%v: box accepted input", needs)
		}
		for _, k := range []string{"esc", "ctrl+g", "ctrl+y"} {
			key, _ := parseWebKey(k)
			res, _ := m.Update(webKeyMsg{key: key})
			n := res.(model)
			if (n.needs != nil) != (k == "ctrl+y" && !needs) || (n.prScr != nil) != (k == "ctrl+g" && needs || k == "ctrl+y" && !needs) {
				t.Errorf("needs=%v: %s", needs, k)
			}
		}
		if s := m.webSnapshot(webSnapReq{force: true}); !strings.Contains(strings.Join(s.modal, " "), "this page doesn't have it") {
			t.Error("missing notice")
		}
	}
}

func TestWebListWidthFollowsOffset(t *testing.T) {
	m := chatModel(t)
	m.sidebarOffset = 7
	req := webSnapReq{force: true, topCols: 170, listCols: 46, paneCols: 122, rows: 40}
	for _, pr := range []bool{false, true} {
		if pr {
			m.openPRScreen()
		}
		s := m.webSnapshot(req)
		p := new(webServer).page(s, 122, 2000, nil)
		raw, _ := json.Marshal(p)
		if !strings.Contains(string(raw), fmt.Sprintf(`"listCols":%d`, sidebarSized(170, 7))) {
			t.Errorf("pr=%v: missing shared width", pr)
		}
	}
}

func TestWebBoxRoutesSessionKeys(t *testing.T) {
	_, box, _ := strings.Cut(string(webAppJS), `box.addEventListener("keydown"`)
	box, _, _ = strings.Cut(box, "function isBash")
	for _, key := range []string{"ctrl+p", "ctrl+n", "ctrl+z", "alt+left", "alt+right", "?"} {
		if !strings.Contains(box, fmt.Sprintf("%q", key)) {
			t.Errorf("box swallows %s", key)
		}
	}
	if !strings.Contains(string(webAppCSS), "align-content: safe end") {
		t.Error("short conversations must sit above the box")
	}
}

func TestWebHideList(t *testing.T) {
	m := chatModel(t)
	m.hideSidebar = true
	req := webSnapReq{force: true, topCols: 150, listCols: 40, paneCols: 100, rows: 40}
	s := m.webSnapshot(req)
	if s.listCols != 0 {
		t.Fatal("hidden list still occupies space")
	}
	m.openPRScreen()
	if m.webSnapshot(req).listCols == 0 {
		t.Fatal("PR reader needs its list")
	}
}

func TestWebPaneChecks(t *testing.T) {
	s := testWeb(t)
	path := "/p/" + s.token + "/pane?tcols=150&rows=35"
	var sent []tea.Msg
	old := webSend
	webSend = func(msg tea.Msg) { sent = append(sent, msg) }
	t.Cleanup(func() { webSend = old })
	for _, action := range []string{"click", "scroll", "resize"} {
		body := fmt.Sprintf(`{"do":%q,"col":51}`, action)
		headers := map[string]string{"Origin": "http://127.0.0.1:7468", "X-CCS-CSRF": s.csrfFor(), "Content-Type": "application/json", "Sec-Fetch-Site": "same-origin"}
		for _, h := range []string{"Origin", "X-CCS-CSRF", "Sec-Fetch-Site"} {
			v := headers[h]
			headers[h] = "wrong"
			if w := webReq(s, "POST", path, body, headers); w.Code < 400 {
				t.Errorf("%s allowed bad %s", action, h)
			}
			headers[h] = v
		}
		if len(sent) != 0 {
			t.Fatal("untrusted input reached the TUI")
		}
		if w := webReq(s, "POST", path, body, headers); w.Code != 204 || len(sent) != 1 {
			t.Fatalf("%s: %d %v", action, w.Code, sent)
		}
		sent = nil
	}
}

func TestWebPracticePort(t *testing.T) {
	t.Setenv("CCS_PLAYGROUND_WEB_PORT", "bad")
	if _, err := webStart("", ""); err == nil {
		webStop()
		t.Fatal("accepted invalid practice port")
	}
}

func TestWebPracticePortBusy(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CCS_PLAYGROUND_WEB_PORT", port)
	if _, err := webStart("", ""); err == nil {
		webStop()
		t.Fatal("practice listener fell back to another port")
	}
}

// A second Enter before /send replies must not run the same command twice.
// Release the guard on failure too, so the user can retry.
func TestWebRepeatedEnterWhileSending(t *testing.T) {
	for _, want := range []string{
		"if (e.repeat) return;",
		`if (!text.trim()) { press(["enter"], syncDraft(true)); return; }`,
		"const submission = JSON.stringify([sel, text]);",
		"if (pendingSends.has(submission)) return;",
		"pendingSends.add(submission);",
		`post("/send", { id: at, text, base: target.base })`,
		`draft = {base: s.boxText}; box.value = s.boxText;`,
		".finally(() => pendingSends.delete(submission))",
	} {
		if !strings.Contains(string(webAppJS), want) {
			t.Errorf("missing send guard %q", want)
		}
	}
}

func TestWebReturnedDraft(t *testing.T) {
	m := chatModel(t)
	n, _ := m.Update(webSelectMsg{id: "live"})
	m = n.(model)
	page := func() string {
		snap := m.webSnapshot(webSnapReq{force: true})
		b, err := json.Marshal(testWeb(t).page(snap, 80, 100, &webBodySent{}))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	m.giveBack("idle", "other")
	if strings.Contains(page(), `"boxReturn":1`) {
		t.Fatal("another session changed this box")
	}
	for _, want := range []string{`"boxReturn":1`, `"boxReturn":2`} {
		m.chatInput.SetValue("")
		m.giveBack("live", "retry")
		if got := page(); !strings.Contains(got, want) || !strings.Contains(got, `"boxText":"retry"`) {
			t.Errorf("missing returned text or %s", want)
		}
	}
}

func TestWebBoxUpload(t *testing.T) {
	m := moveTo(t, chatModel(t), "live")
	m.chatInput.SetValue("!echo example")
	ch := make(chan string, 1)
	next, _ := m.Update(webImageMsg{id: "live", path: filepath.Join(t.TempDir(), "x.png"), base: sha256.Sum256([]byte(m.chatInput.Value())), done: ch})
	if text := next.(model).chatInput.Value(); !strings.Contains(text, "!echo example [Image #1]") {
		t.Errorf("upload replaced command: %q", text)
	}
	if got := <-ch; strings.HasPrefix(got, "!") || !strings.Contains(got, "[Image #1]") {
		t.Errorf("command mistaken for upload error: %q", got)
	}
	js := string(webAppJS)
	for _, want := range []string{"uploads.set(at,", "if (uploads.has(sel))", "box.setRangeText(marker", "!box.value && !editedHere"} {
		if !strings.Contains(js, want) {
			t.Errorf("missing box safeguard %q", want)
		}
	}
	if !strings.Contains(string(webAppCSS), "footer .dim { opacity: .65; }") {
		t.Error("footer hint needs at least 4.5:1 on light backgrounds")
	}
}

func TestWebSearchHitMovesWithoutResendingBody(t *testing.T) {
	conv := transcript.Conversation{SessionID: "example", Messages: []transcript.Message{
		{Role: "user", Text: "find this"}, {Role: "assistant", Text: "find that"},
	}}
	m := initialModel(buildItems([]transcript.Conversation{conv}), "find", nil)
	m.width, m.height = 120, 40
	m.seekHit()
	s := testWeb(t)
	var sent webBodySent
	page := func() webPage {
		return s.page(m.webSnapshot(webSnapReq{force: true, paneCols: 60}), 60, webBodyLines, &sent)
	}
	first := page()
	if !strings.Contains(strings.Join(first.Head, " "), "hit 2/2") || strings.Count(strings.Join(first.Body, " "), `data-hit=`) != 2 {
		t.Fatalf("missing current hit or markers: %v", first.Head)
	}
	m.jumpHit(true)
	next := page()
	if !next.BodySame || next.Hit != 1 || first.Hit <= next.Hit || !strings.Contains(strings.Join(next.Head, " "), "hit 1/2") {
		t.Fatalf("step should change the counter alone: %v", next.Head)
	}
}

func TestWebEnterOnlyForVisibleOption(t *testing.T) {
	for _, focus := range []string{"list", "question"} {
		t.Run(focus, func(t *testing.T) {
			h := bashPrompt()
			m, calls, typed := permPane(t, h)
			m = keyType(keyType(m, tea.KeyDown), tea.KeyDown)
			seen := func() string {
				if focus == "list" {
					return m.webListFocus()
				}
				return m.webQuestion()
			}
			old := seen()             // No
			m = keyType(m, tea.KeyUp) // Always
			if mn(m, h).cursor != 1 {
				t.Fatal("expected the lasting choice")
			}
			enter := func(at string) bool {
				done := make(chan bool, 1)
				r, cmd := m.Update(webKeyMsg{key: tea.KeyMsg{Type: tea.KeyEnter}, size: webSize{170, 50, 118, 42}, reader: "page", focus: at, done: done})
				m = run(r.(model), cmd)
				return <-done
			}
			if enter(old) || len(*calls) > 0 || *typed {
				t.Fatalf("stale enter sent the new choice: %+v", *calls)
			}
			if !enter(seen()) || len(*calls) != 1 || (*calls)[0].choice != "always:1" {
				t.Fatalf("current enter did not choose the highlighted option: %+v", *calls)
			}
		})
	}
}

func TestWebPromptReadingDoesNotCrossBackToChoices(t *testing.T) {
	h := bashPrompt()
	h.Summary = strings.Repeat("example ", 70)
	m, calls, _ := permPane(t, h)
	m.width, m.height = 80, 24
	m = keyType(redraw(m), tea.KeyPgUp)
	seen := m.webListFocus()
	m = keyType(m, tea.KeyEsc)
	next, cmd := m.Update(webKeyMsg{reader: "page", key: tea.KeyMsg{Type: tea.KeyEnter}, focus: seen})
	run(next.(model), cmd)
	if len(*calls) != 0 {
		t.Fatalf("a key sent while reading became an answer: %+v", *calls)
	}
}

func TestWebStaleNoteKeyCannotBecomeApproval(t *testing.T) {
	h := bashPrompt()
	m, calls, _ := permPane(t, h)
	m = press(m, "3")
	if mn(m, h).editing != boxNote {
		t.Fatal("missing denial note")
	}
	before := m.webListFocus()
	m = keyType(m, tea.KeyEsc)
	r, cmd := m.Update(webKeyMsg{key: runes("a"), focus: before, reader: "page"})
	m = run(r.(model), cmd)
	if len(*calls) != 0 || mn(m, h).editing != boxNone {
		t.Fatalf("typing in retired note approved the prompt: %+v", *calls)
	}
}

func TestWebNeedsRecheckAnswer(t *testing.T) {
	at := time.Now()
	m, calls := openedNeeds(t, &at)
	m = goIn(t, m, &at)
	seen := m.webFocus()
	m = keyType(m, tea.KeyDown)
	enter := func(focus string) {
		res, cmd := m.Update(webKeyMsg{key: tea.KeyMsg{Type: tea.KeyEnter}, size: webSize{165, 48, 115, 40}, reader: "page", focus: focus})
		m = run(res.(model), cmd)
	}
	enter(seen)
	if len(*calls) != 0 {
		t.Fatalf("stale Enter sent an answer: %+v", *calls)
	}
	enter(m.webFocus())
	if len(*calls) != 1 || !slices.Equal((*calls)[0].labels[0], []string{"South"}) {
		t.Fatalf("current choice: %+v", *calls)
	}
}

func TestWebPromptTypingAndTicks(t *testing.T) {
	h := colour()
	h.Questions[0].Multi = true
	m, calls, _ := menuPane(t, h)
	old := m.webListFocus()
	m = press(m, " ")
	if old == m.webListFocus() {
		t.Error("a tick should require a new view before submission")
	}
	m = press(m, "n")
	seen := m.webListFocus()
	for _, letter := range "detail" {
		res, cmd := m.Update(webKeyMsg{reader: "page", focus: seen, key: runes(string(letter))})
		m = run(res.(model), cmd)
	}
	if got := mn(m, h).box.Value(); got != "detail" || len(*calls) != 0 {
		t.Fatalf("lost typing in the same note box: %q", got)
	}
}

func TestWebCloseAfterReopen(t *testing.T) {
	m, closes, _ := closeModel(t)
	m.chatStatus["one"] = sessions.SessionStat{Status: "busy"}
	list := m.webListFocus()
	m, _ = chord(m, "k")
	first := m.webListFocus()
	if first == list || m.confirmStop != "one" {
		t.Fatal("close question not shown")
	}
	m.closeAnswer("esc")
	if m.webListFocus() != list {
		t.Fatal("dismissed question still changes list focus")
	}
	m, _ = chord(m, "k")
	km, _ := parseWebKey("f")
	next, cmd := m.Update(webKeyMsg{reader: "page", key: km, focus: first})
	if cmd != nil || next.(model).confirmStop != "one" || len(*closes) != 0 {
		t.Fatal("old force answer applied to new confirmation")
	}
}

func TestWebListIntent(t *testing.T) {
	m, closes, _ := closeModel(t)
	seen := m.webSnapshot(webSnapReq{force: true}).focus
	dispatch := func(k, after string) tea.Cmd {
		km, _ := parseWebKey(k)
		next, cmd := m.Update(webKeyMsg{reader: "page", key: km, focus: seen, after: after})
		m = next.(model)
		return cmd
	}
	dispatch("ctrl+x", "")
	if !m.chordX {
		t.Fatal("prefix lost")
	}
	m = jump(m, "two")
	if dispatch("k", "ctrl+x") != nil || len(*closes) != 0 {
		t.Fatal("stale close")
	}
	m = jump(m, "one")
	m.chordX = false
	m.chatStatus["one"] = sessions.SessionStat{Status: "busy"}
	m, _ = chord(m, "k")
	if dispatch("f", "") != nil || m.confirmStop != "one" {
		t.Fatal("accepted unseen force")
	}
	m.confirmStop = ""
	m.chatStatus["one"] = sessions.SessionStat{Status: "idle"}
	dispatch("ctrl+x", "")
	cmd := dispatch("k", "ctrl+x")
	if cmd == nil {
		t.Fatal("rapid chord lost")
	}
	runCmd(t, m, cmd)
	if len(*closes) != 1 || (*closes)[0].ID != "one" {
		t.Fatal(*closes)
	}
}

func TestWebEmptyEnterCannotSendADifferentDraft(t *testing.T) {
	for _, text := range []string{"earlier message", "!pwd", "/help", ""} {
		t.Run(text, func(t *testing.T) {
			m := chatModel(t)
			m.selectSession("live")
			m.chatFocus = true
			m.syncChatDraft()
			seen := m.webListFocus()
			m.chatInput.SetValue(text)
			done := make(chan bool, 1)
			next, _ := m.Update(webKeyMsg{reader: "page", focus: seen, key: tea.KeyMsg{Type: tea.KeyEnter}, size: webSize{170, 50, 118, 42}, done: done})
			m = next.(model) // never run a command or open a live tab
			if ok := <-done; ok != (text == "") || m.sending || m.chatInput.Value() != text || m.run != nil {
				t.Fatalf("accepted=%t, sending=%t, command=%t, draft=%q", ok, m.sending, m.run != nil, m.chatInput.Value())
			}
		})
	}
}

func TestWebDraftOutOfOrder(t *testing.T) {
	m := jump(chatModel(t), "live")
	for _, text := range []string{"latest", "old"} {
		next, _ := m.Update(webDraftMsg{id: "live", text: text})
		m = next.(model)
	}
	if got := m.chatInput.Value(); got != "latest" {
		t.Fatalf("got %q", got)
	}
}

func TestWebRapidSearch(t *testing.T) {
	m := chatModel(t)
	seen := m.webListFocus()
	for _, r := range "busy" {
		n, _ := m.Update(webKeyMsg{reader: "page", focus: seen, key: runes(string(r))})
		m = n.(model)
	}
	if m.textInput.Value() != "busy" {
		t.Fatal(m.textInput.Value())
	}
}

func TestWebPagesLongHeldPromptAtPageWidth(t *testing.T) {
	h := bashPrompt()
	h.Summary = "deploy PRODUCTION " + strings.Repeat("--include=service ", 20)
	m, calls, _ := permPane(t, h)
	m.width, m.height = 190, 24
	m = redraw(m)
	termWidth, termPane := m.width, m.paneCols
	page := func(cols int) *webSnap {
		return m.webSnapshot(webSnapReq{force: true, paneCols: cols, topCols: cols + 40, rows: 24})
	}
	if page(150).promptPg {
		t.Fatal("short prompt should keep conversation scrolling")
	}
	s := page(42)
	if !s.promptPg {
		t.Fatal("page keys would miss the clipped prompt")
	}
	res, cmd := m.Update(webKeyMsg{reader: "page", focus: s.focus, key: tea.KeyMsg{Type: tea.KeyPgUp}, size: webSize{width: 82, pane: 42, rows: 24}})
	m = run(res.(model), cmd)
	if s := page(42); !strings.Contains(strip2(strings.Join(s.bottom, "\n")), "deploy PRODUCTION") || mn(m, h).readAt == 0 {
		t.Errorf("page did not reveal the command: %s", strip2(strings.Join(s.bottom, "\n")))
	}
	if len(*calls) > 0 || m.paneCols != termPane || m.width != termWidth {
		t.Errorf("paging sent %d answers or changed dimensions %d/%d to %d/%d", len(*calls), termWidth, termPane, m.width, m.paneCols)
	}
}

// A blur starts the save before the row click. Keep the rejected result
// available to navigation even though the next edit can retry.
func TestWebNavigationWaitsForTheActualDraft(t *testing.T) {
	for _, want := range []string{
		"target.save = saved;",
		"if (target.save !== saved) return;",
		"if (!draftT && !force) return draft.save || draftQueue;",
		"return trackSave(target, saved);",
		"trackSave(target, sent);",
		"function press(ks, ready = modal.hidden ? syncDraft() : null, activate)",
		"if (sel !== at || revision !== boxRevision) return;",
		"return row ? post(\"/select\", { id: row.dataset.id }) : post(\"/fold\", { id: fold.dataset.fold });",
	} {
		if !strings.Contains(string(webAppJS), want) {
			t.Errorf("missing draft guard %q", want)
		}
	}
}

// TestWebBoxEvents runs the browser script against a small, offline DOM.
// Keep the Go-only assertions too for machines without a current Node.
func TestWebBoxEvents(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node is unavailable")
	}
	version, err := exec.Command(node, "--version").Output()
	var major int
	if _, parseErr := fmt.Sscanf(string(version), "v%d", &major); err != nil || parseErr != nil || major < 18 {
		t.Skip("requires Node 18 or later")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if b, err := exec.CommandContext(ctx, node, "testdata/web_box.cjs").CombinedOutput(); err != nil {
		t.Fatalf("browser draft tests: %v\n%s", err, b)
	}
}

func TestWebImageNeedsItsOriginalCaption(t *testing.T) {
	const caption = "live caption 🌱"
	for _, tc := range []struct {
		name, caption, base string
		status              int
	}{
		{"missing", caption, "", http.StatusBadRequest},
		{"changed", caption, "old caption", http.StatusUnprocessableEntity},
		{"cleared", "", caption, http.StatusUnprocessableEntity},
		{"same", caption, caption, http.StatusOK},
		{"full", strings.Repeat("界", webBoxMax), strings.Repeat("界", webBoxMax), http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testWeb(t)
			m := moveTo(t, chatModel(t), "live")
			m.chatInput.SetValue(tc.caption)
			m.chatInput.CursorStart() // a move in the terminal should not move the browser attachment
			type outcome struct {
				text, path string
				attached   bool
				position   int
			}
			result := make(chan outcome, 1)
			old := webSend
			webSend = func(msg tea.Msg) {
				next, _, _ := m.updateWeb(msg)
				result <- outcome{next.chatInput.Value(), msg.(webImageMsg).path, next.pasted["live"] != nil, next.chatInput.Position()}
			}
			t.Cleanup(func() { webSend = old })
			h := map[string]string{"Origin": "http://127.0.0.1:7468", "X-CCS-CSRF": s.csrfFor(), "Content-Type": "image/png"}
			if tc.base != "" {
				h["X-CCS-Draft"] = fmt.Sprintf("%x", sha256.Sum256([]byte(tc.base)))
			}
			w := webReq(s, "POST", "/p/"+s.token+"/image?id=live", "\x89PNG\r\n\x1a\n", h)
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d", w.Code, tc.status)
			}
			if w.Code == http.StatusBadRequest {
				return
			}
			got := <-result
			if tc.status == http.StatusOK {
				if !got.attached || got.text != tc.caption+" [Image #1] " {
					t.Error("marker did not follow the original caption")
				}
				return
			}
			if got.attached || got.text != tc.caption || got.position != 0 {
				t.Error("an invalid upload changed the current box")
			}
			if _, err := os.Stat(got.path); !os.IsNotExist(err) {
				t.Error("abandoned upload retained")
			}
		})
	}
}

func TestWebFallbackToken(t *testing.T) {
	t.Setenv("CCS_PLAYGROUND_WEB_PORT", "")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	old := webToken()
	s, err := webStart(ln.Addr().String(), old)
	if err != nil {
		t.Fatal(err)
	}
	defer webStop()
	if s.token == old {
		t.Error("reused token on new address")
	}
}
