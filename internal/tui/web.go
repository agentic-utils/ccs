package tui

// The web UI (^T B): this ccs, in a browser on this Mac. It is served from
// inside the TUI's own process, so every action is the TUI's own: the page
// draws the list, the conversation, the bottom pane and any popup from the
// TUI's renderers, and sends its keys back as key presses. Nothing here
// decides what a key does, so the page can't drift from the TUI.
//
// It is as powerful as the terminal ccs runs in, so it is guarded as ccs
// serve --preview is (docs/remote.md): loopback only, a Host check against
// DNS rebinding, every route under a random /p/<token>/ path (a 404 without
// it, the token never logged), and every write a POST from this page alone
// (Origin, Sec-Fetch-Site and a CSRF token in a header). Ctrl+C is refused:
// it would quit the ccs serving the page.

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

//go:embed webui/index.html
var webIndexHTML string

//go:embed webui/app.js
var webAppJS []byte

//go:embed webui/app.css
var webAppCSS []byte

var webIndex = template.Must(template.New("index").Parse(webIndexHTML))

// webDefault is where the web UI listens unless that port is taken (ccs
// serve's is 7467); then any free loopback port. A var for tests.
var webDefault = "127.0.0.1:7468"

// Limits: streams at once, a POST's body, a pasted image's, and keys a second.
const (
	webMaxStreams = 3
	webMaxBody    = 64 << 10
	webMaxImage   = 10 << 20
	webTick       = 300 * time.Millisecond
	webFullEvery  = 30 * time.Second // a snapshot even when nothing changed (clocks, "5m ago")
	webSnapWait   = 2 * time.Second
	webListCols   = 46 // the list's width in cells, as the sidebar draws it
	webMinCols    = 40
	webMaxCols    = 240
)

// webSend hands a message to the running program; set by Main, nil in tests
// unless a test sets it.
var webSend func(tea.Msg)

// webSrv is the running web UI, if any.
var (
	webMu  sync.Mutex
	webSrv *webServer
)

type webServer struct {
	ln      net.Listener
	srv     *http.Server
	addr    string // host:port it listens on
	token   string
	csrf    string
	streams atomic.Int32
	limit   *webLimit

	prevMu sync.Mutex
	prev   *previewCache // the conversation at the page's width, apart from the TUI's own
}

// link is the page's secret address.
func (s *webServer) link() string { return "http://" + s.addr + "/p/" + s.token + "/" }

// webStart starts the web UI, on addr with token when given (an update's
// restart keeps the page's address), else on webDefault or any free
// loopback port with a new token. A running one is returned as it is.
func webStart(addr, token string) (*webServer, error) {
	webMu.Lock()
	defer webMu.Unlock()
	if webSrv != nil {
		return webSrv, nil
	}
	if addr == "" {
		addr = webDefault
	}
	if err := webLoopback(addr); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		if ln, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			return nil, err
		}
	}
	if token == "" || len(token) < 32 {
		token = webToken()
	}
	s := &webServer{ln: ln, addr: ln.Addr().String(), token: token, limit: newWebLimit(), prev: &previewCache{}}
	s.csrf = webToken()
	s.srv = &http.Server{
		Handler:           s.handler(),
		ReadHeaderTimeout: 10 * time.Second,
		// No ReadTimeout or WriteTimeout: the event stream lives as long as
		// the page (a read deadline cancels its request), so a POST gets its
		// own read deadline (handler) and each stream write its own (stream).
		MaxHeaderBytes: 64 << 10,
	}
	go s.srv.Serve(ln)
	webSrv = s
	state.LogActivity("web: started on %s", s.addr)
	return s, nil
}

// webStop stops the web UI, if it runs.
func webStop() {
	webMu.Lock()
	s := webSrv
	webSrv = nil
	webMu.Unlock()
	if s == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	s.srv.Shutdown(ctx)
	s.srv.Close()
	state.LogActivity("web: stopped")
}

// webRunning is the running web UI's address and token, for an update's
// restart to carry over.
func webRunning() (addr, token string) {
	webMu.Lock()
	defer webMu.Unlock()
	if webSrv == nil {
		return "", ""
	}
	return webSrv.addr, webSrv.token
}

func webToken() string {
	b := make([]byte, 24)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// webLoopback refuses any address but a loopback one.
func webLoopback(addr string) error {
	h, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("bad address %q: %v", addr, err)
	}
	if ip := net.ParseIP(h); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("the web UI listens on loopback only, not %q", h)
	}
	return nil
}

// webLimit is a token bucket for POSTs: a burst of 120, then 30 a second,
// so a held key can't flood the program.
type webLimit struct {
	mu     sync.Mutex
	tokens float64
	last   time.Time
}

func newWebLimit() *webLimit { return &webLimit{tokens: 120, last: time.Now()} }

func (l *webLimit) allow(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.tokens = min(120, l.tokens+now.Sub(l.last).Seconds()*30)
	l.last = now
	if l.tokens < 1 {
		return false
	}
	l.tokens--
	return true
}

// handler checks every request, in order: the secret path, the Host, then
// for a POST its origin, its CSRF header and the rate limit.
func (s *webServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.index)
	mux.HandleFunc("GET /app.js", s.asset("text/javascript; charset=utf-8", webAppJS))
	mux.HandleFunc("GET /app.css", s.asset("text/css; charset=utf-8", webAppCSS))
	mux.HandleFunc("GET /events", s.stream)
	mux.HandleFunc("POST /key", s.postKey)
	mux.HandleFunc("POST /select", s.postSelect)
	mux.HandleFunc("POST /fold", s.postFold)
	mux.HandleFunc("POST /send", s.postSend)
	mux.HandleFunc("POST /image", s.postImage)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; connect-src 'self'; img-src 'self'; form-action 'none'; frame-ancestors 'none'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		h.Set("X-Frame-Options", "DENY")
		if !s.strip(r) {
			http.NotFound(w, r) // never logs the path: it may hold a mistyped token
			return
		}
		if !webLocalHost(r.Host) {
			http.Error(w, "wrong host", http.StatusMisdirectedRequest)
			state.LogActivity("web: refused %s for host %q", r.Method, r.Host)
			return
		}
		if r.Method == http.MethodPost {
			if why := s.postRefusal(r); why != "" {
				http.Error(w, "forbidden: "+why, http.StatusForbidden)
				state.LogActivity("web: refused %s %s: %s", r.Method, r.URL.Path, why)
				return
			}
			if !s.limit.allow(time.Now()) {
				http.Error(w, "too many requests, slow down", http.StatusTooManyRequests)
				return
			}
			max := int64(webMaxBody)
			if r.URL.Path == "/image" {
				max = webMaxImage
			}
			r.Body = http.MaxBytesReader(w, r.Body, max)
			http.NewResponseController(w).SetReadDeadline(time.Now().Add(30 * time.Second))
		} else if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// strip takes the secret /p/<token> off the path, compared in constant
// time, and says whether it was there.
func (s *webServer) strip(r *http.Request) bool {
	rest, ok := strings.CutPrefix(r.URL.Path, "/p/")
	if !ok {
		return false
	}
	tok, after, found := strings.Cut(rest, "/")
	if !found || !hmac.Equal([]byte(tok), []byte(s.token)) {
		return false
	}
	r.URL.Path = "/" + after
	r.URL.RawPath = ""
	return true
}

// webLocalHost: the Host is a loopback name, which stops DNS rebinding.
func webLocalHost(host string) bool {
	h := strings.ToLower(host)
	if hh, _, err := net.SplitHostPort(h); err == nil {
		h = hh
	}
	return h == "127.0.0.1" || h == "localhost" || h == "::1" || h == "[::1]"
}

// postRefusal is why a POST isn't this page's own, or "".
func (s *webServer) postRefusal(r *http.Request) string {
	if r.Header.Get("Origin") != "http://"+r.Host {
		return "cross-site request (origin)"
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		return "cross-site request (sec-fetch-site)"
	}
	if !hmac.Equal([]byte(r.Header.Get("X-CCS-CSRF")), []byte(s.csrfFor())) {
		return "bad or missing page token (reload the page)"
	}
	return ""
}

// csrfFor is the page's CSRF token: a MAC of the path token, so it changes
// with it.
func (s *webServer) csrfFor() string {
	m := hmac.New(sha256.New, []byte(s.csrf))
	m.Write([]byte(s.token))
	return hex.EncodeToString(m.Sum(nil))
}

func (s *webServer) index(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	webIndex.Execute(w, map[string]string{"Base": "/p/" + s.token, "CSRF": s.csrfFor(), "Version": state.Version})
}

func (s *webServer) asset(ctype string, body []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", ctype)
		w.Write(body)
	}
}

// Messages from the page into the program. Each is applied in Update, on
// the program's own goroutine.
type (
	// webSnapReq asks for what the page draws; the reply is nil when nothing
	// changed since gen (and force isn't set).
	webSnapReq struct {
		gen   uint64
		force bool
		reply chan *webSnap
	}
	webKeyMsg    struct{ key tea.KeyMsg }
	webSelectMsg struct{ id string }
	webFoldMsg   struct{ id string }
	webSendMsg   struct {
		id, text string
		done     chan string // the error, or "" when it went to the message box's Enter
	}
	webImageMsg struct {
		id, path string
		done     chan string // the box's text after, or an error prefixed "!"
	}
)

// webSnap is what the program hands the page: its own drawing, still in
// terminal colours, turned into HTML off the program's goroutine.
type webSnap struct {
	gen     uint64
	top     []string // the title and search rows, or a pending chord's keys
	rows    []webRowSnap
	sel     string
	conv    *transcript.Conversation // the selected conversation, drawn at the page's width
	query   string
	head    []string // the conversation's summary line and details
	bottom  []string // the status line, a held question or a ! command's output
	box     bool     // the message box is there (a live session, nothing hiding it)
	boxText string   // what the TUI's message box holds (an image's [Image #N] lands here)
	live    bool
	modal   []string // the popup on top, or the usage screen
	usage   bool
	keys    [][2]string
}

type webRowSnap struct {
	id     string
	header string // a section's or folder's header, or a fold line
	fold   string // a fold line: the session whose closed sessions it opens
	lines  [2]string
	sel    bool
}

// webSnapshot is the page's view of m. It renders only what changed since
// gen, so a quiet page costs one comparison per tick.
func (m model) webSnapshot(req webSnapReq) *webSnap {
	if !req.force && req.gen == m.viewGen {
		return nil
	}
	s := &webSnap{gen: m.viewGen, query: m.textInput.Value(), keys: m.shortcuts(), usage: m.showUsage}
	if m.chording() {
		s.top = m.chordHint(max(m.width, 80))
	} else if m.width > 0 {
		s.top = m.topRows(m.width)
	}
	for _, r := range m.listRows() {
		if r.item < 0 {
			s.rows = append(s.rows, webRowSnap{header: r.header, fold: r.fold})
			continue
		}
		if r.part != 0 && !m.table {
			continue
		}
		it := m.filtered[r.item]
		lines := m.sidebarRow(it, r.item == m.cursor, webListCols)
		s.rows = append(s.rows, webRowSnap{id: it.conv.SessionID, lines: lines, sel: r.item == m.cursor})
	}
	if m.showUsage && m.width > 0 && m.height > 0 {
		s.modal = strings.Split(m.usageView(m.height-2), "\n")
	}
	for _, p := range m.overPopups() {
		if p.open {
			s.modal = strings.Split(p.draw(m), "\n")
		}
	}
	if len(m.filtered) > 0 && m.cursor < len(m.filtered) {
		it := m.filtered[m.cursor]
		conv := it.conv
		s.sel, s.conv = conv.SessionID, &conv
		s.head = m.previewHeader(conv, m.textInput.Value())
		s.live = m.selectedLive()
		if m.selectedLive() && !m.listOnly() && m.width > 0 {
			s.bottom = strings.Split(m.chatView(), "\n")
			s.box = !m.boxHidden()
			s.boxText = m.chatInput.Value()
		}
	}
	return s
}

// updateWeb applies a message from the page; handled reports whether msg
// was one.
func (m model) updateWeb(msg tea.Msg) (model, tea.Cmd, bool) {
	switch msg := msg.(type) {
	case webSelectMsg:
		m.selectSession(msg.id)
		return m, nil, true
	case webFoldMsg:
		name := ""
		for _, it := range m.items {
			if it.conv.SessionID == msg.id {
				name = transcript.GetTopic(it.conv)
			}
		}
		m.toggleFold(msg.id, name)
		return m, nil, true
	case webImageMsg:
		if m.selectedSession() != msg.id {
			m.selectSession(msg.id)
			m.syncChatDraft()
		}
		m.attachImage(msg.path)
		if m.errorMsg != "" && !m.chatFocus {
			msg.done <- "!" + m.errorMsg
		} else {
			msg.done <- m.chatInput.Value()
		}
		return m, nil, true
	case webSendMsg:
		if m.selectedSession() != msg.id {
			m.selectSession(msg.id)
			m.syncChatDraft()
		}
		if m.selectedSession() != msg.id || !m.selectedLive() || m.boxHidden() {
			msg.done <- "that session has no message box now (not running, or its question is showing)"
			return m, nil, true
		}
		m.chatFocus = true
		m.chatInput.SetValue(msg.text)
		m.chatInput.CursorEnd()
		msg.done <- ""
		res, cmd := m.update(tea.KeyMsg{Type: tea.KeyEnter}) // the box's own Enter: !, /, !! and // as in the TUI
		return res.(model), cmd, true
	}
	return m, nil, false
}

// ask sends msg to the program and waits for its reply on ch, or gives up.
func webAsk[T any](ctx context.Context, msg tea.Msg, ch chan T) (T, error) {
	var zero T
	send := webSend
	if send == nil {
		return zero, errors.New("ccs isn't running")
	}
	go send(msg)
	select {
	case v := <-ch:
		return v, nil
	case <-ctx.Done():
		return zero, ctx.Err()
	case <-time.After(webSnapWait):
		return zero, errors.New("ccs didn't answer in time")
	}
}

// stream is the page's live feed: a snapshot whenever the TUI's frame
// changes, checked every webTick, as server-sent events.
func (s *webServer) stream(w http.ResponseWriter, r *http.Request) {
	if s.streams.Add(1) > webMaxStreams {
		s.streams.Add(-1)
		http.Error(w, "too many pages open: close one", http.StatusServiceUnavailable)
		return
	}
	defer s.streams.Add(-1)
	cols := webMaxCols
	if n, err := fmt.Sscan(r.URL.Query().Get("cols"), &cols); n != 1 || err != nil {
		cols = 100
	}
	cols = min(max(cols, webMinCols), webMaxCols)
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	var gen uint64
	last := time.Time{}
	tick := time.NewTicker(webTick)
	defer tick.Stop()
	for {
		force := time.Since(last) > webFullEvery
		ch := make(chan *webSnap, 1)
		got, err := webAsk(r.Context(), webSnapReq{gen: gen, force: force, reply: ch}, ch)
		if r.Context().Err() != nil {
			return
		}
		var payload []byte
		if err != nil {
			payload, _ = json.Marshal(map[string]string{"error": err.Error()})
		} else if got != nil {
			gen, last = got.gen, time.Now()
			payload, _ = json.Marshal(s.page(got, cols))
		}
		if payload != nil {
			rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if _, err := fmt.Fprintf(w, "data: %s\n\n", payload); err != nil {
				return
			}
			if rc.Flush() != nil {
				return
			}
		}
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
		}
	}
}

// webPage is a snapshot as the page reads it: HTML for every drawn line.
type webPage struct {
	Top     []string  `json:"top"`
	Rows    []webRow  `json:"rows"`
	Sel     string    `json:"sel"`
	Head    []string  `json:"head"`
	Body    []string  `json:"body"`
	Bottom  []string  `json:"bottom"`
	Box     bool      `json:"box"`
	BoxText string    `json:"boxText"`
	Live    bool      `json:"live"`
	Modal   []string  `json:"modal"`
	Usage   bool      `json:"usage"`
	Keys    []webKeyH `json:"keys"`
}

type webRow struct {
	ID     string    `json:"id,omitempty"`
	Header string    `json:"header,omitempty"`
	Fold   string    `json:"fold,omitempty"`
	Lines  [2]string `json:"lines"`
	Sel    bool      `json:"sel,omitempty"`
}

// webKeyH is one entry of the help: a heading (no Key), or a key, what it
// does, and the key presses that do it when a click can (Press).
type webKeyH struct {
	Key   string   `json:"key,omitempty"`
	What  string   `json:"what"`
	Press []string `json:"press,omitempty"`
}

func (s *webServer) page(snap *webSnap, cols int) webPage {
	p := webPage{Sel: snap.sel, Box: snap.box, BoxText: snap.boxText, Live: snap.live, Usage: snap.usage}
	p.Top = ansiLines(snap.top)
	for _, r := range snap.rows {
		p.Rows = append(p.Rows, webRow{ID: r.id, Header: ansiHTML(r.header), Fold: r.fold, Lines: [2]string{ansiHTML(r.lines[0]), ansiHTML(r.lines[1])}, Sel: r.sel})
	}
	p.Head = ansiLines(snap.head)
	if snap.conv != nil {
		s.prevMu.Lock()
		body := slices.Clone(cachedPreview(s.prev, *snap.conv, snap.query, cols)) // the cache's own lines stay as built
		s.prevMu.Unlock()
		p.Body = ansiLines(unmarkAll(body))
	}
	p.Bottom = ansiLines(snap.bottom)
	p.Modal = ansiLines(snap.modal)
	for _, k := range snap.keys {
		p.Keys = append(p.Keys, webKeyH{Key: k[0], What: k[1], Press: webPresses(k[0])})
	}
	return p
}

func ansiLines(ls []string) []string {
	if len(ls) == 0 {
		return nil
	}
	out := make([]string, len(ls))
	for i, l := range ls {
		out[i] = ansiHTML(l)
	}
	return out
}

// webPresses is the key presses a help entry's key stands for, when it is
// one clear sequence a click can send: "^X P" is ctrl+x then p, "^T V W"
// ctrl+t, v, w, "^F" ctrl+f, "enter", "esc", "tab". Alternatives ("↑↓ ^P/N",
// "pgup/dn") and keys that take text ("!cmd") get none.
func webPresses(k string) []string {
	switch k {
	case keyEnter, keyEsc, keyTab:
		return []string{k}
	case keyBackTab:
		return []string{"shift+tab"}
	case "?":
		return []string{"?"}
	}
	f := strings.Fields(k)
	if len(f) == 0 || strings.ContainsAny(k, "/↑↓←→") {
		return nil
	}
	var out []string
	for i, w := range f {
		switch {
		case len(w) == 2 && w[0] == '^':
			out = append(out, "ctrl+"+strings.ToLower(w[1:]))
		case i > 0 && len(w) == 1 && out != nil:
			out = append(out, strings.ToLower(w))
		default:
			return nil
		}
	}
	return out
}

// webKeyNames maps bubbletea's names for keys ("ctrl+x", "enter",
// "shift+tab", "pgup") to their types.
var webKeyNames = func() map[string]tea.KeyType {
	out := map[string]tea.KeyType{}
	for t := tea.KeyType(-200); t <= 127; t++ {
		if t == tea.KeyRunes {
			continue
		}
		if n := (tea.Key{Type: t}).String(); n != "" {
			if _, dup := out[n]; !dup {
				out[n] = t
			}
		}
	}
	return out
}()

// webRefusedKeys can't come from the page: ctrl+c quits the ccs serving it,
// ctrl+z would stop it.
var webRefusedKeys = map[string]bool{"ctrl+c": true, "ctrl+z": true}

// parseWebKey turns the page's name for a key into the key press, as
// bubbletea would have read it from the terminal.
func parseWebKey(s string) (tea.KeyMsg, error) {
	if webRefusedKeys[s] {
		return tea.KeyMsg{}, fmt.Errorf("%s isn't sent from the web page: it would stop ccs", s)
	}
	alt := false
	rest := s
	if r, ok := strings.CutPrefix(s, "alt+"); ok && r != "" {
		alt, rest = true, r
	}
	if rest == " " || rest == "space" {
		return tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}, Alt: alt}, nil
	}
	if t, ok := webKeyNames[rest]; ok {
		return tea.KeyMsg{Type: t, Alt: alt}, nil
	}
	if utf8.RuneCountInString(rest) == 1 {
		r, _ := utf8.DecodeRuneInString(rest)
		if r >= 0x20 && r != 0x7f {
			return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}, Alt: alt}, nil
		}
	}
	return tea.KeyMsg{}, fmt.Errorf("unknown key %q", s)
}

func webBody(r *http.Request, v any) error {
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		return errors.New("expected JSON")
	}
	return json.NewDecoder(r.Body).Decode(v)
}

func (s *webServer) postKey(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Keys []string `json:"keys"`
	}
	if err := webBody(r, &b); err != nil || len(b.Keys) == 0 || len(b.Keys) > 8 {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	msgs := make([]tea.KeyMsg, 0, len(b.Keys))
	for _, k := range b.Keys {
		km, err := parseWebKey(k)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		msgs = append(msgs, km)
	}
	if webSend == nil {
		http.Error(w, "ccs isn't running", http.StatusServiceUnavailable)
		return
	}
	for _, km := range msgs {
		webSend(webKeyMsg{key: km})
		// The key's name, never typed text: a letter is "a key".
		name := km.String()
		if km.Type == tea.KeyRunes {
			name = "a letter"
		}
		state.LogActivity("web: key %s", name)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *webServer) postSelect(w http.ResponseWriter, r *http.Request) {
	var b struct {
		ID string `json:"id"`
	}
	if err := webBody(r, &b); err != nil || b.ID == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if webSend == nil {
		http.Error(w, "ccs isn't running", http.StatusServiceUnavailable)
		return
	}
	webSend(webSelectMsg{id: b.ID})
	w.WriteHeader(http.StatusNoContent)
}

func (s *webServer) postFold(w http.ResponseWriter, r *http.Request) {
	var b struct {
		ID string `json:"id"`
	}
	if err := webBody(r, &b); err != nil || b.ID == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if webSend == nil {
		http.Error(w, "ccs isn't running", http.StatusServiceUnavailable)
		return
	}
	webSend(webFoldMsg{id: b.ID})
	w.WriteHeader(http.StatusNoContent)
}

// postSend puts the text in the session's message box and presses Enter
// there, as typing it in the TUI would: a message over its socket, !cmd and
// /cmd as the TUI runs them, !! and // as messages.
func (s *webServer) postSend(w http.ResponseWriter, r *http.Request) {
	var b struct {
		ID   string `json:"id"`
		Text string `json:"text"`
	}
	if err := webBody(r, &b); err != nil || b.ID == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	text := strings.TrimSpace(b.Text)
	switch {
	case text == "":
		http.Error(w, "the message is empty", http.StatusBadRequest)
		return
	case utf8.RuneCountInString(text) > 8000:
		http.Error(w, "the message is over 8000 characters", http.StatusBadRequest)
		return
	case strings.ContainsFunc(text, func(c rune) bool { return c < 0x20 && c != '\n' && c != '\t' || c == 0x7f }):
		http.Error(w, "the message contains control characters", http.StatusBadRequest)
		return
	}
	// The TUI's box is one line: newlines become spaces, as a paste into it does.
	text = strings.Join(strings.Fields(strings.ReplaceAll(text, "\t", " ")), " ")
	ch := make(chan string, 1)
	why, err := webAsk(r.Context(), webSendMsg{id: b.ID, text: text, done: ch}, ch)
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	if why != "" {
		http.Error(w, why, http.StatusConflict)
		return
	}
	state.LogActivity("web: message box enter in %s", b.ID)
	w.WriteHeader(http.StatusNoContent)
}

// postImage takes a pasted image (PNG, JPEG, GIF or WebP), saves it beside
// the TUI's pasted screenshots and attaches it to the session's message
// box as [Image #N], as ^V does.
func (s *webServer) postImage(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	ext := map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp"}[r.Header.Get("Content-Type")]
	if id == "" || ext == "" {
		http.Error(w, "bad request: an image for a session", http.StatusBadRequest)
		return
	}
	data, err := io.ReadAll(r.Body)
	if err != nil || len(data) == 0 {
		http.Error(w, "couldn't read the image (over 10MB?)", http.StatusBadRequest)
		return
	}
	if got := http.DetectContentType(data); got != r.Header.Get("Content-Type") && !(ext == ".webp" && got == "application/octet-stream") {
		http.Error(w, "that isn't the image it says it is", http.StatusBadRequest)
		return
	}
	dir := pastedDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		http.Error(w, "couldn't save it", http.StatusInternalServerError)
		return
	}
	path := filepath.Join(dir, "web-"+webToken()[:16]+ext)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		http.Error(w, "couldn't save it", http.StatusInternalServerError)
		return
	}
	ch := make(chan string, 1)
	box, err := webAsk(r.Context(), webImageMsg{id: id, path: path, done: ch}, ch)
	if err != nil { // not removed: ccs may still attach it once it answers (pastedDir is swept)
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	if why, bad := strings.CutPrefix(box, "!"); bad {
		http.Error(w, why, http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"box": box})
}

// toggleWeb is ^T B: start the web UI and open it, or stop it. The choice
// is saved, so ccs starts it with itself while on.
func (m *model) toggleWeb() {
	if m.webOn {
		webStop()
		m.webOn = false
		saveSettings(m.settings())
		m.note("Web UI stopped (^T B starts it again)")
		return
	}
	s, err := webStart("", "")
	if err != nil {
		m.errorMsg = "Couldn't start the web UI: " + err.Error()
		return
	}
	m.webOn = true
	saveSettings(m.settings())
	webOpen(s.link())
	m.note("Web UI on, this Mac only, opened in your browser: " + s.link() + " (it starts with ccs while on; ^T B stops it)")
}

// webOpen opens the page in the browser; stubbed in tests.
var webOpen = mcp.OpenSecretLink

// webResume is the address and token an update's restart carries over, so
// an open page reconnects to the new ccs.
var webResume struct{ addr, token string }

// startWebWith is ccs starting the web UI with itself, when ^T B left it on.
// It opens no browser: the page already open reconnects, and the header
// says it's on.
func startWebWith(m *model) {
	if !m.webOn {
		return
	}
	if _, err := webStart(webResume.addr, webResume.token); err != nil {
		m.errorMsg = "Couldn't start the web UI: " + err.Error()
	}
}
