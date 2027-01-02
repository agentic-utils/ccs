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
	"maps"
	"net"
	"net/http"
	"os"
	"slices"
	"sort"
	"strconv"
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

// webIcon is the tab's icon: "ccs" on a dark square, served under the
// secret path with the same checks, so the CSP's img-src 'self' covers it.
//
//go:embed webui/icon.svg
var webIcon []byte

var webIndex = template.Must(template.New("index").Parse(webIndexHTML))

// webProto is the event stream's protocol: raise it whenever what /events
// sends, or what the page posts, changes meaning, so a page from before is
// told to reload rather than misread it.
const webProto = 7

// webBuild names this ccs's page: its version, protocol and the page's own
// files. A page sends the build it was loaded with (b on /events, the
// X-CCS-Build header on a POST); any other build is an older or newer page
// than this server, and is told to reload. The assets' URLs carry it too,
// so a reload never runs a script the browser kept from before.
var webBuild = sync.OnceValue(func() string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%d\x00", state.Version, webProto)
	for _, b := range [][]byte{[]byte(webIndexHTML), webAppJS, webAppCSS} {
		h.Write(b)
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
})

// webReloadMsg is what a page of another build hears on /events. A page
// from before builds were checked knows only "stopped", which shows the
// text and stops reconnecting, so it never draws the new protocol.
func webReloadMsg() []byte {
	payload, _ := json.Marshal(map[string]any{"reload": webBuild(), "stopped": "ccs was updated: reload this page"})
	return payload
}

// webDefault is where the web UI listens unless that port is taken (ccs
// serve's is 7467); then any free loopback port. A var for tests.
var webDefault = "127.0.0.1:7468"

// webBoxMax is the message box's limit (chatInput.CharLimit): longer would
// be cut short there without a word.
const webBoxMax = 4000

// webReadWait is how long a request has to arrive whole, headers and body.
const webReadWait = 30 * time.Second

// Limits: streams at once, a POST's body, a pasted image's, and keys a second.
const (
	webMaxStreams  = 3
	webMaxBody     = 64 << 10
	webMaxImage    = 10 << 20
	webTick        = 300 * time.Millisecond
	webFullEvery   = 30 * time.Second // a snapshot even when nothing changed (clocks, "5m ago")
	webSnapWait    = 2 * time.Second
	webListCols    = 46  // the list's width in cells for a page that doesn't say (lcols)
	webMinListCols = 20  // the narrowest list a page may ask for
	webMaxListCols = 120 // and the widest
	webMinCols     = 40  // full page, including the list
	webMinPaneCols = 20  // the list and pane each need their own minimum
	webMaxCols     = 240
	webMaxTopCols  = 600 // the shared top line spans the whole page, a wide browser's included
)

// webSend hands a message to the running program; set by Main, nil in tests
// unless a test sets it.
var webSend func(tea.Msg)

// webSender is webSend, read under webMu: Main sets it once the program
// exists, while the server may already be answering a page left open.
func webSender() func(tea.Msg) {
	webMu.Lock()
	defer webMu.Unlock()
	return webSend
}

// setWebSend sets webSend under webMu.
func setWebSend(f func(tea.Msg)) {
	webMu.Lock()
	webSend = f
	webMu.Unlock()
}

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
	streams atomic.Int32
	limit   *webLimit
	bye     atomic.Bool // turned off (webTurnOff): each stream says so once, then ends

	prevMu sync.Mutex
	prev   *previewCache // the conversation at the page's width, apart from the TUI's own
	// bodyKey and raw are the selected preview's lines, built once per
	// change, html their HTML, converted only as a page asks for them
	// ("" not yet), pins its user messages' pinned rows (webPins), and
	// bodyGen counts the builds, so a stream knows its page has this one.
	bodyKey previewKey
	raw     []string
	html    []string
	pins    []webPin
	bodyGen uint64
	// above is about how many lines the conversation has before raw: a big
	// one is built only as far back as a page has asked for (blines), so a
	// page's bodyFrom counts these too and it asks for more as it scrolls.
	above int
}

// webBodyLines is how much of the conversation a page gets at first: its
// last lines, the most a screen shows many times over. The page asks for
// more (blines) as it scrolls up to the start of what it has. Sending a long
// session whole (an orchestrator's ran to 229k lines, 80MB a snapshot) froze
// the page for seconds each time it changed, so keys, Tab among them,
// seemed not to work.
const (
	webBodyLines    = 2000
	webMaxBodyLines = 1 << 20
)

// webBodySent is what a stream last sent of the conversation, so an
// unchanged one isn't sent again.
type webBodySent struct {
	gen   uint64
	lines int // the window asked for
	ok    bool
	parts webPartsSent // and of the PR screen's sections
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
		webSrv.bye.Store(false) // turned on again before it stopped
		return webSrv, nil
	}
	practice := os.Getenv("CCS_PLAYGROUND_WEB_PORT")
	if practice != "" {
		port, err := strconv.Atoi(practice)
		if err != nil || port < 1024 || port > 65535 {
			return nil, errors.New("invalid practice web port")
		}
		addr = net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	} else if addr == "" {
		addr = webDefault
	}
	if err := webLoopback(addr); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		if practice != "" {
			return nil, err
		}
		token = "" // The old address may now receive reconnects with the old token.
		if ln, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			return nil, err
		}
	}
	if token == "" || len(token) < 32 {
		token = webToken()
	}
	s := &webServer{ln: ln, addr: ln.Addr().String(), token: token, limit: newWebLimit(), prev: &previewCache{}}
	s.srv = &http.Server{
		Handler:           s.handler(),
		ReadHeaderTimeout: 10 * time.Second,
		// No ReadTimeout or WriteTimeout: the event stream lives as long as
		// the page (a read deadline cancels its request), so a POST gets its
		// own read deadline (handler) and each stream write its own (stream).
		MaxHeaderBytes: 64 << 10,
		IdleTimeout:    time.Minute,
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
	s.srv.Close() // at once: an open page's stream would hold Shutdown, on the program's goroutine
	state.LogActivity("web: stopped")
}

// webDropPreview forgets the page's build of session id's preview, as the
// TUI's own is dropped when a scan finds its transcript changed.
func webDropPreview(id string) {
	webMu.Lock()
	s := webSrv
	webMu.Unlock()
	if s == nil {
		return
	}
	s.prevMu.Lock()
	s.prev.drop(id)
	s.bodyKey, s.raw, s.html, s.pins, s.above = previewKey{}, nil, nil, nil, 0
	s.bodyGen++
	s.prevMu.Unlock()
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
	mux.HandleFunc("GET /icon.svg", s.asset("image/svg+xml", webIcon))
	mux.HandleFunc("GET /events", s.stream)
	mux.HandleFunc("POST /key", s.postKey)
	mux.HandleFunc("POST /select", s.postSelect)
	mux.HandleFunc("POST /fold", s.postFold)
	mux.HandleFunc("POST /pane", s.postPane)
	mux.HandleFunc("POST /send", s.postSend)
	mux.HandleFunc("POST /image", s.postImage)
	mux.HandleFunc("POST /draft", s.postDraft)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; connect-src 'self'; img-src 'self'; form-action 'none'; frame-ancestors 'none'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		h.Set("X-Frame-Options", "DENY")
		rc := http.NewResponseController(w)
		rc.SetReadDeadline(time.Now().Add(webReadWait)) // before any check: a refused request can't hang on its body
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
			if staleBuild(r) { // 409 tells the page to reload
				http.Error(w, "ccs was updated: reload this page", http.StatusConflict)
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
		} else if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		} else if r.URL.Path == "/events" {
			// The stream lives as long as the page: a read deadline would
			// cancel its request when it passed.
			rc.SetReadDeadline(time.Time{})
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
	if s.bye.Load() {
		return "web UI off"
	}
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

// staleBuild: a POST from a page of another build (one that says; a page
// from before builds were checked sends none, and its stream has been
// stopped).
func staleBuild(r *http.Request) bool {
	b := r.Header.Get("X-CCS-Build")
	return b != "" && b != webBuild()
}

// csrfFor is the page's CSRF token: a MAC of the path token, so it changes
// with it and stays the same across an update's restart, which keeps the
// token (a page open then still posts).
func (s *webServer) csrfFor() string {
	m := hmac.New(sha256.New, []byte("ccs web csrf"))
	m.Write([]byte(s.token))
	return hex.EncodeToString(m.Sum(nil))
}

func (s *webServer) index(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	webIndex.Execute(w, map[string]string{"Base": "/p/" + s.token, "CSRF": s.csrfFor(), "Version": state.Version, "Build": webBuild()})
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
		clock int64 // frameClock: a busy session's spinner and time move without a message
		force bool
		// The page's own size in cells: topCols across the whole page (the
		// shared top line), paneCols across the conversation (its
		// summary line, details and the status line under it), listCols
		// across the list column, which the page sizes to exactly that many
		// cells so every row and the selection bar reach its divider. The
		// terminal keeps its own; these only shape what the page is sent.
		topCols, paneCols, listCols int
		rows                        int // the page's height, for the PR screen
		reply                       chan *webSnap
	}
	webKeyMsg struct {
		mouse    *webHeldEvent
		activate string          // a double-click is only for opening the selected row
		ctx      context.Context // acknowledged requests only
		reader   string
		done     chan bool
		after    string
		focus    string
		key      tea.KeyMsg
		size     webSize // the page it was pressed on
	}
	webSelectMsg struct{ id, tab string }
	webFoldMsg   struct{ id string }
	webDraftMsg  struct {
		id, text, base string
		done           chan bool
		ctx            context.Context
	}
	webSendMsg struct {
		ctx            context.Context // the request's: once it gave up, nothing is sent
		id, text, base string
		done           chan webSendReply
	}
	webSendReply struct {
		Error string `json:"error"`
		Draft string `json:"draft"` // nonempty only if Enter left the submitted text in this box
	}
	webImageMsg struct {
		ctx      context.Context
		id, path string
		base     [sha256.Size]byte // saved caption before this upload
		done     chan string       // the marker, or an error prefixed "!"
	}
)

// webTab is the clickable range in terminal cells, relative to the tab row.
type webTab struct {
	From, To   string
	Start, End int
}

// webSnap holds the terminal drawing for conversion to HTML off the UI goroutine.
type webSnap struct {
	empty     []string
	needsList bool
	focus     string
	tabs      []webTab
	listCols  int
	gen       uint64
	clock     int64
	top       []string // the shared top line, or a pending chord's keys

	rows     []webRowSnap
	sel      string
	conv     *transcript.Conversation // the selected conversation, drawn at the page's width
	query    string
	head     []string // the conversation's summary line and details
	bottom   []string // the status line, a held question or a ! command's output
	box      bool     // the message box is there (a live session, nothing hiding it)
	question string

	heldMouse bool
	runOutput bool
	exclusive bool

	promptPg bool   // a held prompt takes the page keys instead of the transcript
	boxFocus bool   // ccs's box has the keys: typing on the page belongs in the page's box
	boxName  string // label for a delayed edit or send reply
	boxText  string // what the TUI's message box holds (an image's [Image #N] lands here)
	live     bool

	popupToken string

	modal  []string // the popup on top
	keys   [][2]string
	screen *webScreen // the PR screen's right pane and foot while it's open (webscreen.go); conv is nil then

	hit       int // zero-based index in the shared search results
	boxReturn uint64
}

type webRowSnap struct {
	aside  string
	id     string
	header string // a section's or folder's header, or a fold line
	fold   string // a fold line: the session whose closed sessions it opens
	stick  bool   // a header that stays at the list's top: the PR screen's filter box
	lines  []string
	sel    bool
	pin    *[2]string // the selected row as pinned at the list's edge (pinnedItem), when it differs
}

// webSnapshot is the page's view of m. It renders only what changed since
// gen, so a quiet page costs one comparison per tick.
func (m model) webSnapshot(req webSnapReq) *webSnap {
	clock := m.frameClock(frameNow())
	hidden := m.webHidden()
	if hidden != "" && (req.topCols <= 0 || req.rows <= 0) { // the page draws the list (m is this call's copy) and says so
		m.needs, m.prScr = nil, nil
	}
	if !req.force && req.gen == m.viewGen && req.clock == clock {
		return nil
	}
	s := &webSnap{boxReturn: m.webBoxReturn, listCols: min(webMaxListCols, sidebarSized(req.topCols, m.sidebarOffset)), gen: m.viewGen, clock: clock, query: m.previewQuery(), keys: m.shortcuts()}
	if m.back != nil {
		s.keys = [][2]string{{"enter", "send"}, {"esc", "drop this message"}}
	} else if m.decs != nil {
		s.keys = [][2]string{
			{"^X B", "send this decision back"},
			{"^X O", "open its link"},
			{"↑↓ j k", "move through decisions"},
			{"pgup pgdn", "move a page"},
			{"tab shift+tab", "change tab"},
			{"enter", "go to its session"},
			{"esc", "close decisions"},
		}
	} else if m.prScr != nil && !m.prScr.filtering && !m.needsSession() {
		s.keys = append(s.keys, [2]string{"M", "mark or unmark all ready PRs"})
		if !m.prScr.pane {
			s.keys = append(s.keys, [2]string{"m", "mark or unmark this PR"})
		}
	}
	if hidden == "" {
		s.focus = m.webListFocus() + m.reviewSuffix(req.paneCols, req.rows)
		if m.prBatch != nil {
			m.width, m.height = max(req.topCols, 40), max(req.rows, 12)
			s.focus = m.webBatchFocus(m.width, m.height)
		}
	}
	if m.decs != nil && m.prScr == nil && req.topCols > 0 && req.rows > 0 {
		m.width, m.height = max(req.topCols, 40), max(req.rows, 12)
	}
	if m.tabs != nil && !m.chording() && !m.resizing && m.back == nil && m.prAsk == nil && (m.prScr == nil || m.webPRReader()) {
		_, s.tabs = m.tabHeader(max(req.topCols, 40))
		if !m.sessionScreen() {
			m.width, m.height = max(req.topCols, 40), max(req.rows, 12)
		}
	}
	if m.prScr == nil && m.sidebarWidth() == 0 {
		s.listCols = 0
	}
	if m.prScr != nil && req.topCols > 0 && req.rows > 0 {
		sc := m.prScr
		m.swapPlace(webSize{width: req.topCols, list: req.listCols, pane: req.paneCols, rows: req.rows})
		m.webScreenSnap(s)
		s.modal, s.popupToken = m.webModal()
		sc.prPlace, sc.web = sc.web, sc.prPlace
		// The page has now laid out its rows and restored the two cursors.
		s.screen.focus = m.webFocus() + m.reviewSuffix(req.paneCols, req.rows)
		return s
	}
	// Drawn at the page's size, not the terminal's: m is this call's copy,
	// so the terminal's own frame is untouched.
	topCols := m.width
	if req.topCols > 0 {
		topCols = req.topCols
	}
	if req.paneCols > 0 {
		m.paneCols = req.paneCols
	}
	if m.resizing {
		m.width = topCols
		s.top = m.resizeHint(topCols)
	} else if m.chording() {
		s.top = m.chordHint(max(topCols, 40))
	} else if topCols > 0 {
		s.top = m.topRows(topCols)
	}
	listCols := webListCols
	if req.listCols > 0 {
		listCols = req.listCols
	}
	for _, r := range m.listRows() {
		if r.item < 0 {
			s.rows = append(s.rows, webRowSnap{header: r.header, fold: r.fold})
			continue
		}
		if r.part != 0 {
			continue
		}
		it := m.filtered[r.item]
		lines := m.sidebarRow(it, r.item == m.cursor, listCols)
		row := webRowSnap{id: it.conv.SessionID, lines: lines[:], sel: r.item == m.cursor}
		if row.sel {
			// The page pins the selection at the list's edge while its own
			// row is scrolled off, drawn as the terminal's pin draws it.
			if pin := m.sidebarRow(m.pinnedItem(), true, listCols); pin != lines {
				row.pin = &pin
			}
		}
		s.rows = append(s.rows, row)
	}
	if m.popupOpen() && req.topCols > 0 && req.rows > 0 {
		page := m
		page.width, page.height = max(req.topCols, 40), max(req.rows, 12)
		s.modal, s.popupToken = page.webModal()
	} else {
		s.modal, s.popupToken = m.webModal()
	}
	if hidden != "" {
		s.popupToken = ""
		s.modal = []string{"The " + hidden + " screen is open in the terminal, and this page doesn't have it yet.", "Esc returns to sessions. ^G toggles PRs and ^Y toggles needs-you."}
	}
	if req.rows > 0 {
		m.height = req.rows
	}
	m.webSessionSnap(s)
	if len(m.filtered) == 0 {
		s.empty = m.noMatchLines(max(req.paneCols, 20), max(req.rows, 12))
	}
	return s
}

func (m model) webSessionSnap(s *webSnap) {
	if len(m.filtered) > 0 && m.cursor < len(m.filtered) {
		it := m.filtered[m.cursor]
		conv := it.conv
		s.needsList = m.needsSession() && !m.prScr.pane && !m.prompting() && !m.resizing && !m.chording() && !m.popupOpen()
		conv.FoldSteps, conv.OpenSteps = m.foldSteps, maps.Clone(m.openSteps[conv.SessionID])
		conv.PeerNotes = m.cachedPeerLabels(conv) // as previewInput: the other ends' labels
		conv.Queue = m.queuedShown(conv)          // and what its queue holds now
		s.sel, s.conv = conv.SessionID, &conv
		s.head = m.previewHeader(conv, m.freeQuery())
		s.hit = m.hitCur
		s.live = m.selectedLive()
		if m.selectedLive() && !m.listOnly() && m.width > 0 {
			s.question = m.webQuestion()
			s.promptPg = m.heldPaging()
			if menu := m.webReview(); menu != nil {
				top := menu.revTop
				menu.revTop = menu.webRevTop
				defer func() { menu.revTop = top }()
			}
			s.bottom = m.webBottom()
			_, _, s.heldMouse = m.heldDrawn()
			s.runOutput = m.runShown()
			s.exclusive = m.prompting() || m.runChoice()
			s.box = !m.boxHidden() && !m.hasWebForm() && !s.exclusive
			s.boxFocus = s.box && m.chatFocus
			s.boxName = m.sessionName(conv)
			s.boxText = m.chatInput.Value()
		}
	}
}

// Closing, handing over and switching can ask the same questions on
// the session list and in Needs You. A key sent before one appeared,
// or before its destination changed, must never answer it.
func (m model) webCloseFocus(h io.Writer) {
	if m.runShown() {
		fmt.Fprintf(h, " run %p %d %t %t %d", m.run, m.run.start.UnixNano(), m.run.running, m.run.asking, m.run.choice)
	}

	fmt.Fprintf(h, " close %q %q %p %p", m.confirmStop, m.confirmHandover, m.confirmSwitch, m.askTodos)
	if m.confirmStop != "" || m.confirmHandover != "" {
		fmt.Fprintf(h, " target %p", m.closeSelection)
	}
	if m.confirmHandover != "" {
		fmt.Fprintf(h, " parent %q", m.handoverTo)
	}
	if q := m.confirmSwitch; q != nil {
		fmt.Fprintf(h, " switch %d %t", q.idx, q.force)
	}
}

// Arrow keys can save a setting immediately. Bind the key to the row,
// current value and any choice the page showed. While editing a filter
// no key saves a setting, so quick typing can change the matches.
func (m model) webPreferencesFocus(h io.Writer) {
	p := m.prefs
	if p == nil {
		return
	}
	fmt.Fprintf(h, " settings %d %t %t", m.prefsRound, p.typing, p.choosing)
	if p.typing {
		return
	}
	rows := p.rows()
	if p.cursor < 0 || p.cursor >= len(rows) {
		return
	}
	r := rows[p.cursor]
	value := r.value(m)
	fmt.Fprintf(h, " row %q %q", r.id, value)
	if p.choosing {
		o := r.optionsFor(m, value)
		if o.count > 0 {
			fmt.Fprintf(h, " choice %q", o.at(min(max(0, p.pick), o.count-1)).value)
		}
	}
}

// Bind list input to its destination, independent of ticks and draft text.
func (m model) webListFocus() string {
	id := m.selectedSession()
	h := sha256.New()
	fmt.Fprintf(h, "undo %d ", m.undoTarget())
	fmt.Fprintf(h, "%q %d %q %t %d %t %t %t %t %t %t",
		id, m.livePIDs[id], m.webQuestion(),
		m.renaming, m.launchStep, m.chatFocus, m.chordX, m.chordT, m.chordOff, m.popChord, m.resizing)
	for i, p := range m.overPopups() {
		if p.open {
			fmt.Fprintf(h, " popup%d", i)
		}
	}
	if m.linksOpen {
		fmt.Fprintf(h, " tab %p %q", m.tabs, m.linksTab)
		if m.tabs != nil {
			fmt.Fprintf(h, " owner %q", m.tabs.id)
		}
	}
	if m.rcOpen {
		// W can mean setup, show the address, or start a service.
		fmt.Fprintf(h, " serve %t %t", m.serve.Installed, m.serve.Running)
	}
	if s := m.setup; s != nil {
		// In particular, the Enter that submits the form cannot also
		// accept a warning from the tunnel check.
		fmt.Fprintf(h, " setup %d %d %d %t %t %t", s.step, s.choice, s.focus, s.write, s.editing, s.wasRunning)
		if s.step == setupWarn {
			fmt.Fprintf(h, " warning %q %v", s.warn, s.setup())
		}
	}
	if m.acctOpen {
		// Enter follows the cursor, a number can choose any row, and
		// adding a login depends on the current Claude account. Changes
		// to usage alone leave each of those actions unchanged.
		fmt.Fprintf(h, " accounts %t %t %d %q", m.acctBusy, m.acctReadOnly, m.acctCursor, m.account)
		for _, a := range m.accts {
			fmt.Fprintf(h, " %d %q %q %t", a.Number, a.Email, a.OrganizationName, a.Active)
		}
	}
	m.webCloseFocus(h)
	m.webPreferencesFocus(h)
	prefix := "list:"
	if m.webSearchActive() {
		prefix += "search:"
	}
	base := m.webPaletteFocus(prefix + hex.EncodeToString(h.Sum(nil)[:16]))
	if m.hasWebForm() {
		return m.webFormFocus(base)
	}
	switch {
	case m.linksOpen && !m.sessionScreen():
		return m.webLinkFocus(base)
	case m.decs != nil, m.binPop != nil:
		return m.webRecordFocus(base)
	}
	return base
}

// The decision to revisit or the file to restore must be the one seen
// by the browser. The filter itself can still take rapid edits.
func (m model) webRecordFocus(base string) string {
	h := sha256.New()
	if s := m.decs; s != nil {
		if s.chord {
			base += ":chord"
		}
		if s.cur >= 0 && s.cur < len(s.shown) {
			d := s.shown[s.cur]
			fmt.Fprintf(h, "decision %q %q %q", d.ID, d.SessionID, d.Link)
		}
	} else if b := m.binPop; b != nil {
		if rows := b.shown(); len(rows) > 0 {
			fmt.Fprintf(h, "bin %q", rows[min(b.cursor, len(rows)-1)].Dir)
		}
	}
	return base + ":row:" + hex.EncodeToString(h.Sum(nil)[:16])
}

// Enter acts on the highlighted item, which can change under an open
// tab on a refresh, in another window or while typing a filter.
func (m model) webLinkFocus(base string) string {
	h := sha256.New()
	if rows := m.linksShown(); len(rows) > 0 {
		i := min(max(m.linksCursor, 0), len(rows)-1)
		row := rows[i]
		fmt.Fprintf(h, "%d %q %q %t", i, row.from, row.url, row.disclosure)
		if row.docID != "" {
			fmt.Fprintf(h, " document %q %t", row.docID, row.disabled)
		}
		if row.item != nil {
			it := row.item.item
			fmt.Fprintf(h, " task %d %d", it.ID, it.Created.UnixNano())
		}
		if row.dec != nil {
			fmt.Fprintf(h, " decision %q", row.dec.ID)
		}
	}
	return base + ":row:" + hex.EncodeToString(h.Sum(nil)[:16])
}

func (m model) webSearchActive() bool {
	return !m.runChoice() && !m.chatFocus && !m.prompting() && !m.popupOpen() && !m.chording() && !m.chordOff && !m.resizing && !m.questionWaiting() && !m.tabQuestion() && !m.heldKeysActive()
}

// A double-click is a request to open that list row. Enter on a
// different surface can answer a question or submit a review instead.
func (m model) webOpenRow(w webKeyMsg) bool {
	if w.key.Type != tea.KeyEnter || w.after != "" || w.focus == "" || m.prBatch != nil {
		return false
	}
	if sc := m.prScr; sc != nil {
		return w.activate == m.screenSel() && m.webPRReader() && !sc.pane && !sc.filtering && sc.jobs == nil && !m.chordOff
	}
	return w.activate == m.selectedSession() && m.webSearchActive()
}

// webBeforePrefix rewinds a private model copy for the focus comparison.
// The real model still needs its prefix when Update receives the key.
func (m *model) webBeforePrefix(after string) bool {
	switch after {
	case "":
	case "ctrl+x":
		if m.decs != nil && m.decs.chord {
			// Compare the pre-prefix frame without consuming the real chord.
			copyDecs := *m.decs
			copyDecs.chord = false
			m.decs = &copyDecs
		} else if m.chordX {
			m.chordX = false
		} else {
			return false
		}
	case "ctrl+t":
		if !m.chordT {
			return false
		}
		m.chordT = false
	default:
		return false
	}
	return true
}

func (m model) webListMatches(w webKeyMsg) bool {
	if !m.webBeforePrefix(w.after) {
		return false
	}
	now := m.webListFocus()
	if m.hasWebForm() {
		return w.focus == now || m.formContinues(w, now)
	}
	if m.paletteOpen && w.focus != now {
		return webPaletteEdit(w, now)
	}
	if (m.linksOpen || m.decs != nil || m.binPop != nil) && w.after == "" && !m.chording() && !m.popChord && (m.decs == nil || !m.decs.chord) && w.focus != now {
		// A filter edit or arrow can move the cursor faster than the
		// page redraws. Only allow those keys inside this same tab.
		a, _, old := strings.Cut(w.focus, ":row:")
		b, _, fresh := strings.Cut(now, ":row:")
		if old && fresh && a == b {
			switch w.key.String() {
			case "up", "down", "pgup", "pgdown", "ctrl+n", "ctrl+p", "backspace", "delete":
				return true
			}
			return types(w.key)
		}
	}
	// Typing filters the list under the cursor. Only plain search edits
	// can follow a changed result, never a chord or a prompt answer.
	const search = "list:search:"
	return w.focus == now || w.after == "" && strings.HasPrefix(now, search) && strings.HasPrefix(w.focus, search) &&
		(types(w.key) && w.key.String() != "?" || w.key.Type == tea.KeyBackspace)
}

// The page may still be editing locally when a prompt replaces the terminal box.
// Bind keys to the prompt the page saw, including changes of focus.
func (m model) webQuestion() string {
	if !m.questionWaiting() {
		return ""
	}
	id := m.selectedSession()
	prompt := m.heldPrompt[id]
	focus := fmt.Sprintf("question:%s:%s:%t:%t", id, prompt.ID, m.chatFocus, m.heldFocus)
	menu := m.menus[prompt.ID]
	if menu == nil {
		return focus
	}
	// The same prompt can change what Enter or a letter will do. Bind
	// keys to its step, highlighted option, ticks and saved answers.
	// Keep typing in an open field stable until the field itself changes.
	h := sha256.New()
	fmt.Fprintf(h, "%d %d %d %t %t %t %#v %#v %#v", menu.step, menu.cursor, menu.editing,
		menu.readAt != 0, menu.revSeen, menu.sent, menu.picks, menu.other, menu.notes)
	fmt.Fprintf(h, " %d", menu.shownAt.UnixNano())
	return fmt.Sprintf("%s:%x", focus, h.Sum(nil)[:16])
}

// webBottom is chatView for the page: the page draws its own message box (a
// textarea, which takes a pasted image and several lines), so the TUI's
// bordered box is left out and the page shows one box. What sits above it
// stays: a ! command's output and the status line, which carries delivery
// status, the working line and the ! mode hint (from the draft the page
// keeps in ccs's box). A question in the box's place is drawn as in the TUI.
func (m model) webBottom() []string {
	if m.boxHidden() {
		return strings.Split(m.chatView(), "\n")
	}
	box := strings.Split(m.chatBox(m.filtered[m.cursor].conv, m.chatInput, m.chatFocus, m.paneWidth()), "\n")
	return append(m.runLines(), box[:len(box)-3]...) // less its box's border and line
}

func (m *model) webHidden() string {
	if m.needs != nil {
		return "needs-you"
	}
	if m.prScr != nil {
		return "PR"
	}
	return ""
}

// updateWeb applies a message from the page; handled reports whether msg
// was one.
func (m model) updateWeb(msg tea.Msg) (model, tea.Cmd, bool) {
	hidden := m.webHidden()
	switch msg := msg.(type) {
	case webPopupEvent:
		n, cmd := m.asPage(msg.size, func(page model) (tea.Model, tea.Cmd) { return page.popupEvent(msg) })
		return n, cmd, true
	case webKeyMsg:
		if msg.activate != "" && !m.webOpenRow(msg) {
			return m, nil, true
		}
		if m.prBatch != nil || strings.HasPrefix(msg.focus, "batch:") {
			w, h := msg.size.width, msg.size.rows
			if m.prBatch == nil || w <= 0 || h <= 0 || msg.after != "" {
				return m, nil, true
			}
			if m.prScr == nil {
				w, h = max(w, 40), max(h, 12)
			}
			return m, nil, msg.focus != m.webBatchFocus(w, h)
		}
		if strings.HasPrefix(msg.focus, "list:") {
			return m, nil, hidden != "" || !m.webListMatches(msg)
		}
		if msg.focus != "" {
			if msg.size.width == 0 || msg.size.rows == 0 || !m.webKeyMatches(msg) {
				return m, nil, true
			}
			return m, nil, false
		}
		if hidden == "" {
			if msg.reader != "" || m.webQuestion() != "" {
				return m, nil, true
			}
			return m, nil, false
		}
		// A stale page must not drop a review opened in the terminal.
		if m.prScr != nil && m.prScr.review != nil {
			return m, nil, true
		}
		// Never route even the exit keys through a pending chord or question.
		k := msg.key.String()
		if k != "esc" && k != "ctrl+g" && k != "ctrl+y" {
			return m, nil, true
		}
		wasNeeds := m.needs != nil
		m.closeNeeds(false)
		m.closePRScreen()
		var cmd tea.Cmd
		if k == "ctrl+g" && wasNeeds {
			cmd = m.openPRScreen()
		}
		if k == "ctrl+y" && !wasNeeds {
			cmd = m.openNeeds()
		}
		m.syncChatDraft()
		m.viewGen++
		return m, cmd, true
	case webResizeMsg:
		if msg.width > 0 && (msg.focus == m.webFocus() || hidden == "" && msg.focus == m.webListFocus()) && !m.chording() && !m.popupOpen() && !m.prompting() && !m.resizing {
			m.webResize(msg)
		}
		return m, nil, true
	case webScrollMsg:
		if m.prScr != nil {
			m.webScroll(msg)
		}
		return m, nil, true
	case webSelectMsg:
		if msg.tab != "" {
			if m.tabs != nil && m.linksTab == msg.id && m.back == nil && m.prAsk == nil && !m.resizing && !m.chording() && (m.prScr == nil || m.webPRReader()) && slices.Contains(m.popTabs(), msg.tab) {
				m.switchTab(msg.tab)
				return m, m.startPRTab(), true
			}
			return m, nil, true
		}
		if hidden != "" && !m.webPRReader() {
			return m, nil, true
		}
		if m.prScr != nil {
			m.webSelectRow(msg.id)
			return m, nil, true
		}
		m.usedAt = time.Now()
		if !m.takesImages() {
			m.errorMsg = webBusyNote
			return m, nil, true
		}
		m.selectSession(msg.id)
		m.markUserPick() // auto-select doesn't move off what was just clicked
		return m, nil, true
	case webStepMsg:
		if msg.id == m.selectedSession() && msg.id != "" && m.foldSteps && m.previewQuery() == "" && !m.screenCovers() && !m.popupOpen() && !m.chording() {
			c := m.filtered[m.cursor].conv
			c.FoldSteps, c.OpenSteps = true, m.openSteps[msg.id]
			if msg.steps == webSteps(c) && msg.step >= 0 && msg.step < len(c.Messages)+len(c.Tools) {
				m.toggleStepFold(msg.step)
			}
		}
		return m, nil, true
	case webFoldMsg:
		if hidden != "" {
			return m, nil, true
		}
		m.usedAt = time.Now()
		if !m.takesImages() {
			m.errorMsg = webBusyNote
			return m, nil, true
		}
		name := ""
		for _, it := range m.items {
			if it.conv.SessionID == msg.id {
				name = transcript.GetTopic(it.conv)
			}
		}
		m.toggleFold(msg.id, name)
		return m, nil, true
	case webDraftMsg:
		accepted := !webGaveUp(msg.ctx) && !m.hasWebForm() && msg.base == m.chatInput.Value() && (hidden == "" || m.needsSession() && m.prScr.pane && m.takesImages()) && m.selectedSession() == msg.id && m.selectedLive()
		if accepted {
			m.chatInput.SetValue(msg.text)
			m.chatInput.CursorEnd()
			m.chatFor = msg.id
			m.lastKeyAt = time.Now()
		}
		if msg.done != nil {
			msg.done <- accepted
		}
		return m, nil, true
	case webImageMsg:
		if webGaveUp(msg.ctx) {
			os.Remove(msg.path)
			return m, nil, true
		}
		if why := m.webBoxRefusal(msg.id); why != "" {
			os.Remove(msg.path)
			msg.done <- "!" + why
			return m, nil, true
		}
		if msg.base != sha256.Sum256([]byte(m.chatInput.Value())) {
			os.Remove(msg.path)
			msg.done <- "!" + webDraftConflict
			return m, nil, true
		}
		// A cursor movement in the terminal must not change where a
		// browser upload appends its marker.
		position := m.chatInput.Position()
		m.chatInput.CursorEnd()
		if !m.attachImage(msg.path) {
			m.chatInput.SetCursor(position)
			msg.done <- "!" + m.errorMsg
		} else {
			// Return only the new marker. A whole draft may start with
			// the error prefix or have changed while the reply travels.
			msg.done <- fmt.Sprintf("[Image #%d]", m.pasted[msg.id].next-1)
		}
		return m, nil, true
	case webSendMsg:
		if webGaveUp(msg.ctx) { // the page was told it failed: sending now would send it twice
			return m, nil, true
		}
		if why := m.webBoxRefusal(msg.id); why != "" {
			msg.done <- webSendReply{Error: why}
			return m, nil, true
		}
		if msg.base != m.chatInput.Value() {
			msg.done <- webSendReply{Error: webDraftConflict}
			return m, nil, true
		}
		m.chatFocus = true
		m.errorMsg = ""
		m.chatInput.SetValue(msg.text)
		m.chatInput.CursorEnd()
		res, cmd := m.update(tea.KeyMsg{Type: tea.KeyEnter}) // the box's own Enter: !, /, !! and // as in the TUI
		after := res.(model)
		if after.chatInput.Value() != "" { // refused on the spot: the text stays in the box, as in the TUI
			why := after.errorMsg
			if why == "" {
				why = "not sent: it's still in the box"
			}
			// A quick Enter can beat the draft autosave. This draft is
			// now the base of the next edit even though Enter was refused.
			reply := webSendReply{Error: why}
			if after.selectedSession() == msg.id && after.chatInput.Value() == msg.text {
				reply.Draft = msg.text
			}
			msg.done <- reply
		} else {
			msg.done <- webSendReply{}
		}
		return after, cmd, true
	}
	return m, nil, false
}

// webQuitNote is why a key from the page that would quit ccs did nothing.
const webQuitNote = "that would quit ccs, which serves this page: quit it in its own terminal"

// webBusyNote is why a click or a send from the page waits.
const webBusyNote = "something else in ccs has the keyboard (a popup, a prompt or a ^X/^T key): finish or close it first"

// webGaveUp says the request behind a message has already been answered
// with a failure, so the message mustn't act.
func webGaveUp(ctx context.Context) bool { return ctx != nil && ctx.Err() != nil }

// webBoxRefusal checks the box the page saw without changing selection.
// A delayed request from a different tab can arrive after the user has
// moved on. Only an explicit selection may switch the active draft.
func (m *model) webBoxRefusal(id string) string {
	if m.runChoice() || m.prScr != nil && (!m.needsSession() || id != m.selectedSession()) || !m.takesImages() {
		return webBusyNote
	}
	if m.selectedSession() != id {
		return "the selected session changed, return to that session and try again"
	}
	if m.clipPending != nil {
		return pasteWaiting
	}
	if !m.selectedLive() || m.questionWaiting() {
		return "that session has no message box now (not running, or its question is showing)"
	}
	return ""
}

// ask sends msg to the program and waits for its reply on ch, or gives up.
func webAsk[T any](ctx context.Context, msg tea.Msg, ch chan T) (T, error) {
	var zero T
	send := webSender()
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
	if r.URL.Query().Get("b") != webBuild() { // a page of another build: never feed it this protocol
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\n", webReloadMsg())
		return
	}
	size := webSizeOf(r.URL.Query())
	cols, topCols, listCols := size.pane, size.width, size.list // topCols 0: the terminal's, from a page that doesn't say
	bodyLines := webBodyLines                                   // the conversation's last lines, as many as the page asks for (blines)
	if n, err := fmt.Sscan(r.URL.Query().Get("blines"), &bodyLines); n != 1 || err != nil {
		bodyLines = webBodyLines
	}
	bodyLines = min(max(bodyLines, webBodyLines), webMaxBodyLines)
	var sent webBodySent
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	var gen uint64
	var clock int64
	last := time.Time{}
	tick := time.NewTicker(webTick)
	defer tick.Stop()
	for {
		if s.bye.Load() { // turned off: say so, so the page stops reconnecting
			payload, _ := json.Marshal(map[string]string{"stopped": "Web UI turned off: open Settings in ccs to turn it on again"})
			fmt.Fprintf(w, "data: %s\n\n", payload)
			rc.Flush()
			return
		}
		force := time.Since(last) > webFullEvery
		ch := make(chan *webSnap, 1)
		got, err := webAsk(r.Context(), webSnapReq{gen: gen, clock: clock, force: force, topCols: topCols, paneCols: cols, listCols: listCols, rows: size.rows, reply: ch}, ch)
		if r.Context().Err() != nil {
			return
		}
		var payload []byte
		if err != nil {
			payload, _ = json.Marshal(map[string]string{"error": err.Error()})
		} else if got != nil {
			gen, clock, last = got.gen, got.clock, time.Now()
			payload, _ = json.Marshal(s.page(got, cols, bodyLines, &sent))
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

type webStamp struct {
	At   int    `json:"at"`
	When string `json:"when"`
}

// webPage is a snapshot as the page reads it: HTML for every drawn line.
type webPage struct {
	Stamps    []webStamp `json:"stamps,omitempty"`
	NeedsList bool       `json:"needsList,omitempty"`
	Steps     string     `json:"steps,omitempty"`
	HitCount  int        `json:"hitCount,omitempty"`

	Focus    string   `json:"focus"`
	Tabs     []webTab `json:"tabs,omitempty"`
	ListCols int      `json:"listCols"`
	Top      []string `json:"top"`

	Rows     []webRow  `json:"rows"`
	Sel      string    `json:"sel"`
	Head     []string  `json:"head"`
	Body     []string  `json:"body"`
	BodyFrom int       `json:"bodyFrom,omitempty"` // lines before Body not sent (the page asks for more with blines)
	BodySame bool      `json:"bodySame,omitempty"` // Body and Pins are what this page has already: kept, not sent again
	Bottom   []string  `json:"bottom"`
	Box      bool      `json:"box"`
	Question string    `json:"question,omitempty"`
	PromptPg bool      `json:"promptPg,omitempty"`
	BoxFocus bool      `json:"boxFocus"`
	BoxName  string    `json:"boxName,omitempty"`
	BoxText  string    `json:"boxText"`
	Live     bool      `json:"live"`
	Pins     []webPin  `json:"pins,omitempty"` // the user messages' first lines, to pin as the terminal does
	Modal    []string  `json:"modal"`
	Keys     []webKeyH `json:"keys"`

	PopupToken string `json:"popupToken,omitempty"`
	HeldMouse  bool   `json:"heldMouse,omitempty"`
	RunOutput  bool   `json:"runOutput,omitempty"`
	Exclusive  bool   `json:"exclusive,omitempty"`

	Screen *webScreenJ `json:"screen,omitempty"` // the PR screen, while it's open: the page draws it in the conversation's place

	Hit       int    `json:"hit,omitempty"` // one-based line at this page's width
	BoxReturn uint64 `json:"boxReturn"`
}

// webPin is a user message the page pins at the top of the conversation
// once its ❯ row has scrolled off, as the terminal does (previewWindow): At
// is its first line in Body, Row the pinned row (stickyRow) as HTML.
type webPin struct {
	At  int    `json:"at"`
	Row string `json:"row"`
}

// webPins is the pinned row of every user message in the preview lines,
// before unmarkAll; none while a search is typed, whose view is excerpts.
func webPins(lines []string, query string, cols int) []webPin {
	if strings.TrimSpace(query) != "" {
		return nil
	}
	var out []webPin
	for _, p := range promptStarts(lines) {
		out = append(out, webPin{At: p, Row: ansiHTML(stickyRow(lines, p, max(cols, 1)))})
	}
	return out
}

type webRow struct {
	Aside  string     `json:"aside,omitempty"`
	ID     string     `json:"id,omitempty"`
	Header string     `json:"header,omitempty"`
	Fold   string     `json:"fold,omitempty"`
	Stick  bool       `json:"stick,omitempty"`
	Lines  []string   `json:"lines"`
	Sel    bool       `json:"sel,omitempty"`
	Pin    *[2]string `json:"pin,omitempty"` // the selected row as the page pins it at the list's edge, when it differs from Lines
}

// webKeyH is one entry of the help: a heading (no Key), or a key, what it
// does, and the key presses that do it when a click can (Press).
type webKeyH struct {
	Key   string   `json:"key,omitempty"`
	What  string   `json:"what"`
	Press []string `json:"press,omitempty"`
}

// page is the snapshot as the page reads it: the conversation's last
// bodyLines lines, left out (BodySame) when sent says the page has them.
func (s *webServer) page(snap *webSnap, cols, bodyLines int, sent *webBodySent) webPage {
	p := webPage{Focus: snap.focus, ListCols: snap.listCols, Sel: snap.sel, Box: snap.box, Question: snap.question, BoxFocus: snap.boxFocus, BoxText: snap.boxText, BoxReturn: snap.boxReturn, Live: snap.live}
	p.BoxName = snap.boxName
	p.Tabs = snap.tabs
	p.Top = ansiLines(snap.top)

	for _, r := range snap.rows {
		row := webRow{ID: r.id, Header: ansiHTML(r.header), Fold: r.fold, Stick: r.stick, Sel: r.sel, Aside: r.aside}
		for _, line := range r.lines {
			row.Lines = append(row.Lines, ansiHTML(line))
		}
		if r.pin != nil {
			row.Pin = &[2]string{ansiHTML(r.pin[0]), ansiHTML(r.pin[1])}
		}
		p.Rows = append(p.Rows, row)
	}
	if snap.screen != nil {
		if sent == nil {
			sent = &webBodySent{}
		}
		if sent.parts == nil {
			sent.parts = webPartsSent{}
		}
		p.Screen = snap.screen.page(sent.parts)
		p.BodySame = !snap.screen.session // the conversation under it stays as the page has it
	}
	p.Head = ansiLines(snap.head)
	p.NeedsList = snap.needsList
	p.Body = ansiLines(snap.empty)
	if snap.conv != nil {
		if snap.conv.FoldSteps && snap.query == "" {
			p.Steps = webSteps(*snap.conv)
		}
		s.prevMu.Lock()
		if s.prev == nil {
			s.prev = &previewCache{}
		}
		// Built only as far back as the page asks (one line more, so a
		// conversation with more before says so): a page that scrolls back
		// asks for more, and the rest is never built or held.
		built := cachedPreviewNeed(s.prev, *snap.conv, snap.query, cols, bodyLines+1)
		if k := keyOf(*snap.conv, snap.query, cols); k != s.bodyKey || s.raw == nil || len(built) != len(s.raw) {
			body := slices.Clone(built) // the cache's own lines stay as built
			s.pins = webPins(body, snap.query, cols)
			s.bodyKey, s.raw = k, unmarkAll(body)
			s.html = make([]string, len(s.raw))
			s.bodyGen++
		}
		if snap.query != "" {
			if hits := s.prev.hitsIn(built); len(hits) > 0 {
				i := snap.hit
				if i < 0 || i >= len(hits) {
					i = len(hits) - 1
				}
				p.Hit = hits[i] + 1
				p.HitCount = len(hits)
				// previewHeader leaves its last row for the hit counter.
				if len(p.Head) > 0 {
					p.Head[len(p.Head)-1] += fmt.Sprintf("  <span data-counter>hit %d/%d</span> · ^] next ^\\ prev", i+1, len(hits))
				}
			}
		}
		s.above = s.prev.above(*snap.conv)
		if sent != nil && sent.ok && sent.gen == s.bodyGen && sent.lines == bodyLines {
			p.BodySame = true
		} else {
			p.Body, p.BodyFrom, p.Pins = s.window(bodyLines)
			st := s.prev.stamps
			start := sort.Search(len(st), func(i int) bool { return st[i].line > p.BodyFrom })
			for _, v := range st[max(0, start-1):] {
				p.Stamps = append(p.Stamps, webStamp{v.line - p.BodyFrom, humanWhen(v.when, "Mon 2 Jan 15:04")})
			}
			p.BodyFrom += s.above
			if sent != nil {
				sent.gen, sent.lines, sent.ok = s.bodyGen, bodyLines, true
			}
		}
		s.prevMu.Unlock()
	} else if sent != nil && !p.BodySame {
		// An empty search clears this page's body. If the same session
		// returns, the page needs the lines again even on a cache hit.
		sent.ok = false
	}
	p.Bottom = ansiLines(snap.bottom)
	p.PromptPg = snap.promptPg
	p.PopupToken = snap.popupToken
	p.HeldMouse, p.RunOutput, p.Exclusive = snap.heldMouse, snap.runOutput, snap.exclusive
	p.Modal = ansiLines(snap.modal)
	for _, k := range snap.keys {
		labels := actionChoices[k[0]]
		if labels == nil {
			labels = []string{k[0]}
		}
		for _, label := range labels {
			p.Keys = append(p.Keys, webKeyH{Key: label, What: k[1], Press: webPresses(label)})
		}
	}
	return p
}

// window is the conversation's last n lines as HTML (converted now if not
// yet), how many come before them, and the pins counted from the first
// sent: the ones in it, and the last before it, which the page pins while
// it shows the window's top (its At is negative). Called with prevMu held.
func (s *webServer) window(n int) ([]string, int, []webPin) {
	from := max(0, len(s.raw)-n)
	for i := from; i < len(s.raw); i++ {
		if s.html[i] == "" && s.raw[i] != "" {
			s.html[i] = ansiHTML(s.raw[i])
			if id, ok := foldIn(s.raw[i]); ok && s.bodyKey.fold != 0 && s.bodyKey.query == "" {
				s.html[i] = fmt.Sprintf(`<span data-step="%d">%s</span>`, id, s.html[i])
			}
			if s.bodyKey.query != "" && strings.HasPrefix(skipLeadingANSI(s.raw[i]), "▶") {
				s.html[i] = strings.Replace(s.html[i], "▶", fmt.Sprintf(`<span data-hit="%d" data-index="%d">▶</span>`, i+1, sort.SearchInts(s.prev.hits, i)+1), 1)
			}
		}
	}
	var pins []webPin
	for i, pn := range s.pins {
		if pn.At >= from || i+1 == len(s.pins) || s.pins[i+1].At >= from {
			pins = append(pins, webPin{At: pn.At - from, Row: pn.Row})
		}
	}
	return s.html[from:], from, pins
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

// Validate the entire action before offering even its first key.
func webPresses(label string) []string {
	keys := actionKeys[label]
	if len(keys) > 1 && keys[0] == "ctrl+o" {
		return actionKeys["^O"]
	}
	for _, name := range keys {
		if _, err := parseWebKey(name); err != nil {
			return nil
		}
	}
	return keys
}

// webRefusedKeys can't come from the page: ctrl+c quits the ccs serving it.
// ctrl+z is allowed: bubbletea holds the terminal raw, so ctrl+z is only ever
// a key message (^Z undo), and ccs is suspended only by a tea.Suspend command,
// which it never returns.
var webRefusedKeys = map[string]bool{"ctrl+c": true}

// parseWebKey turns the page's name for a key into the key press, as
// bubbletea would have read it from the terminal.
func parseWebKey(s string) (tea.KeyMsg, error) {
	if webRefusedKeys[s] {
		return tea.KeyMsg{}, fmt.Errorf("%s isn't sent from the web page: it would stop ccs", s)
	}
	if rest, ok := strings.CutPrefix(s, "alt+"); ok && webRefusedKeys[rest] {
		return tea.KeyMsg{}, fmt.Errorf("%s isn't sent from the web page: it would stop ccs", s)
	}
	return parseKeyName(s)
}

func webBody(r *http.Request, v any) error {
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		return errors.New("expected JSON")
	}
	return json.NewDecoder(r.Body).Decode(v)
}

func (s *webServer) postKey(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Mouse *webHeldEvent `json:"mouse"`

		Keys     []string `json:"keys"`
		Focus    string   `json:"focus"`
		After    string   `json:"after"`
		Reader   string   `json:"reader"`
		Activate string   `json:"activate"`
	}
	if err := webBody(r, &b); err != nil || len(b.Reader) > 32 || (len(b.Keys) == 0) != (b.Mouse != nil) || len(b.Keys) > 8 {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	msgs := make([]tea.KeyMsg, 0, len(b.Keys))
	if b.Mouse != nil {
		msgs = append(msgs, tea.KeyMsg{})
	}
	for _, k := range b.Keys {
		km, err := parseWebKey(k)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		msgs = append(msgs, km)
	}
	send := webSender()
	if send == nil {
		http.Error(w, "ccs isn't running", http.StatusServiceUnavailable)
		return
	}
	size := webSizeOf(r.URL.Query())
	for _, km := range msgs {
		msg := webKeyMsg{mouse: b.Mouse, key: km, size: size, focus: b.Focus, after: b.After, reader: b.Reader, activate: b.Activate}
		if b.Reader == "" {
			// Legacy pages do not await a reply, but still need the focus guard.
			msg.reader = "legacy"
			send(msg)
		} else {
			msg.done = make(chan bool, 1)
			// Dispatch can be waiting on the TUI even after the
			// page received a timeout. Retire this key with its reply.
			ctx, cancel := context.WithTimeout(r.Context(), webSnapWait)
			msg.ctx = ctx
			accepted, err := webAsk(ctx, msg, msg.done)
			cancel()
			if err != nil {
				http.Error(w, err.Error(), http.StatusServiceUnavailable)
				return
			}
			if !accepted {
				http.Error(w, "The selection or prompt changed. Check the page and retype the remaining keys.", http.StatusUnprocessableEntity)
				return
			}
		}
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
		ID  string `json:"id"`
		Tab string `json:"tab"`
	}
	if err := webBody(r, &b); err != nil || b.ID == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	send := webSender()
	if send == nil {
		http.Error(w, "ccs isn't running", http.StatusServiceUnavailable)
		return
	}
	send(webSelectMsg{id: b.ID, tab: b.Tab})
	w.WriteHeader(http.StatusNoContent)
}

const webDraftConflict = "Draft changed elsewhere. Check the session before editing again."

// postDraft mirrors the page's message box into ccs's box for that session,
// as typing there would: ccs keeps it as the session's draft when the
// selection moves, and counts it as unsent text and as a key pressed.
func (s *webServer) postDraft(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Base *string `json:"base"`
		ID   string  `json:"id"`
		Text string  `json:"text"`
	}
	if err := webBody(r, &b); err != nil || b.Base == nil || b.ID == "" || utf8.RuneCountInString(b.Text) > webBoxMax {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	text := strings.Map(func(c rune) rune {
		if c == '\n' || c == '\r' || c == '\t' {
			return ' '
		}
		if c < 0x20 || c == 0x7f {
			return -1
		}
		return c
	}, b.Text)
	ctx, cancel := context.WithTimeout(r.Context(), webSnapWait)
	defer cancel()
	msg := webDraftMsg{id: b.ID, text: text, base: *b.Base, ctx: ctx, done: make(chan bool, 1)}
	ok, err := webAsk(ctx, msg, msg.done)
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	if !ok {
		http.Error(w, webDraftConflict, http.StatusUnprocessableEntity)
		return
	}
	json.NewEncoder(w).Encode(text)
}

type webStepMsg struct {
	id, steps string
	step      int
}

func webSteps(c transcript.Conversation) string {
	return fmt.Sprintf("%d-%d-%x", len(c.Messages), len(c.Tools), foldSum(c))
}

func (s *webServer) postFold(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Step  *int
		Steps string
		ID    string `json:"id"`
	}
	if err := webBody(r, &b); err != nil || b.ID == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	send := webSender()
	if send == nil {
		http.Error(w, "ccs isn't running", http.StatusServiceUnavailable)
		return
	}
	if b.Step != nil {
		send(webStepMsg{b.ID, b.Steps, *b.Step})
	} else {
		send(webFoldMsg{id: b.ID})
	}
	w.WriteHeader(http.StatusNoContent)
}

// postSend puts the text in the session's message box and presses Enter
// there, as typing it in the TUI would: a message over its socket, !cmd and
// /cmd as the TUI runs them, !! and // as messages.
func (s *webServer) postSend(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Base *string `json:"base"`
		ID   string  `json:"id"`
		Text string  `json:"text"`
	}
	if err := webBody(r, &b); err != nil || b.Base == nil || b.ID == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	text := strings.TrimSpace(b.Text)
	switch {
	case text == "":
		http.Error(w, "the message is empty", http.StatusBadRequest)
		return
	case utf8.RuneCountInString(text) > webBoxMax:
		http.Error(w, fmt.Sprintf("the message is over %d characters, the message box's limit", webBoxMax), http.StatusBadRequest)
		return
	case strings.ContainsFunc(text, func(c rune) bool { return c < 0x20 && c != '\n' && c != '\r' && c != '\t' || c == 0x7f }):
		http.Error(w, "the message contains control characters", http.StatusBadRequest)
		return
	}
	// The TUI's box is one line: a line break or tab becomes one space, as a
	// paste into it does. Spacing inside the line is kept (a quoted path in
	// a !command, say).
	text = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ", "\t", " ").Replace(text)
	ch := make(chan webSendReply, 1)
	ctx, cancel := context.WithTimeout(r.Context(), webSnapWait)
	defer cancel()
	reply, err := webAsk(ctx, webSendMsg{ctx: ctx, id: b.ID, text: text, base: *b.Base, done: ch}, ch)
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	if reply.Error != "" {
		if reply.Draft != "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			json.NewEncoder(w).Encode(reply)
		} else {
			http.Error(w, reply.Error, http.StatusUnprocessableEntity)
		}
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
	base, err := hex.DecodeString(r.Header.Get("X-CCS-Draft"))
	if id == "" || ext == "" || err != nil || len(base) != sha256.Size {
		http.Error(w, "bad request: an image for a session", http.StatusBadRequest)
		return
	}
	data, err := io.ReadAll(r.Body)
	if err != nil || len(data) == 0 {
		http.Error(w, "couldn't read the image (over 10MB?)", http.StatusBadRequest)
		return
	}
	if got := http.DetectContentType(data); got != r.Header.Get("Content-Type") {
		http.Error(w, "that isn't the image it says it is", http.StatusBadRequest)
		return
	}
	path, err := newPastedFile(ext) // swept after 30 days, as ^V's copies are
	if err != nil {
		http.Error(w, "couldn't save it", http.StatusInternalServerError)
		return
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		http.Error(w, "couldn't save it", http.StatusInternalServerError)
		return
	}
	ch := make(chan string, 1)
	ctx, cancel := context.WithTimeout(r.Context(), webSnapWait)
	defer cancel()
	box, err := webAsk(ctx, webImageMsg{ctx: ctx, id: id, path: path, base: [sha256.Size]byte(base), done: ch}, ch)
	if err != nil { // not removed: ccs may still attach it once it answers (pastedDir is swept)
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	if why, bad := strings.CutPrefix(box, "!"); bad {
		http.Error(w, why, http.StatusUnprocessableEntity)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"marker": box})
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
