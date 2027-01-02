package tui

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// The PR screen (^G) on the web page: whenever m.prScr is open, whatever its
// rows are, the page's list column holds the screen's list (prList) and the
// place of the conversation its right pane (prPaneParts), drawn by the
// screen's own code at the page's size. The browser scrolls each section and
// says where it is, so the keys carry on from there; a click goes in as the
// terminal's mouse, on the cell it landed on.
//
// The page's place is its own (prScreen.web), since rows wrap at its width.
// asPage puts it, and the page's size, in the terminal's stead for as long
// as something of the page's is drawn or handled, on the program's own
// goroutine, so nothing else ever sees it.

type webResizeMsg struct {
	width, cols int
	focus       string
}

// Save the offset from the page's default. The terminal keeps its own size.
func (m *model) webResize(msg webResizeMsg) {
	defer m.keepDiffLine()()
	width := msg.width
	def := sidebarCols(width)
	cols := msg.cols
	if cols == 0 || abs(cols-def) <= sidebarSnap {
		cols = def
	}
	m.sidebarOffset = sidebarSized(width, cols-def) - def
	m.chatInput.Width = chatInputWidth(m.paneWidth())
	m.usedAt = time.Now()
	saveSettings(m.settings())
}

// webSize is the page in cells: across all of it, its list column and its
// pane, and the rows it has over its footer. Zero for what it didn't say.
type webSize struct{ width, list, pane, rows int }

// Rows a page may ask to be drawn in.
const (
	webMinRows = 10
	webMaxRows = 400
)

// webSizeOf is the size a request's address gives (app.js's sizes), clamped.
func webSizeOf(q url.Values) webSize {
	get := func(name string, unsaid, lo, hi int) int {
		n, err := strconv.Atoi(q.Get(name))
		if err != nil {
			return unsaid
		}
		return min(max(n, lo), hi)
	}
	return webSize{
		width: get("tcols", 0, webMinCols, webMaxTopCols),
		list:  get("lcols", webListCols, webMinListCols, webMaxListCols),
		pane:  get("cols", 100, webMinPaneCols, webMaxCols),
		rows:  get("rows", 0, webMinRows, webMaxRows),
	}
}

// Messages from the page's PR screen, each with the page's size.
type (
	// webScrollMsg: the browser scrolled section part so that line at is
	// its first. by and n name the page and which of its scrolls this is, so
	// it can tell a place ccs has moved on to from one it has scrolled past.
	webScrollMsg struct {
		focus string
		size  webSize
		part  string
		at    int
		by    string
		n     int
		inner bool // under asPage already
	}
	// webClickMsg: a click on a section's line, at a column. i is which
	// section, part its name.
	webClickMsg struct {
		focus        string
		size         webSize
		i, line, col int
		part         string
	}
)

// webScrolled is the page's last scroll that reached ccs.
type webScrolled struct {
	by string
	n  int
}

// asPage runs do with the page's size and place in the terminal's stead,
// for the PR screen and popups which page at the browser dimensions.
func (m model) asPage(size webSize, do func(model) (tea.Model, tea.Cmd)) (model, tea.Cmd) {
	sc := m.prScr
	if sc == nil && (m.popupOpen() || m.linksOpen) && size.width > 0 && size.rows > 0 {
		w, h := m.width, m.height
		m.width, m.height = max(size.width, 40), max(size.rows, 12)
		res, cmd := do(m)
		after := res.(model)
		after.width, after.height = w, h
		return after, cmd
	}
	if sc == nil && m.resizing && size.width > 0 {
		width := m.width
		m.width = size.width
		res, cmd := do(m)
		after := res.(model)
		after.width = width
		after.chatInput.Width = chatInputWidth(after.paneWidth())
		return after, cmd
	}
	if sc == nil || size.width == 0 || size.rows == 0 {
		res, cmd := do(m)
		return res.(model), cmd
	}
	width, height := m.width, m.height
	m.swapPlace(size)
	res, cmd := do(m)
	after := res.(model)
	sc.prPlace, sc.web = sc.web, sc.prPlace
	after.width, after.height = width, height
	if after.prScr == nil { // closed: the list is drawn at the terminal's size again
		after.chatInput.Width = chatInputWidth(after.paneWidth())
		after.noteListTop()
	}
	return after, cmd
}

// swapPlace puts the page's place and size in the terminal's stead. m is
// the caller's own copy; the places are swapped back by swapping again.
func (m *model) swapPlace(size webSize) {
	sc := m.prScr
	sc.prPlace, sc.web = sc.web, sc.prPlace
	if m.showingDiff() && sc.size.pane > 0 && sc.size.pane != size.pane {
		m.width, m.height = sc.size.width, sc.size.rows
		defer m.keepDiffLine()()
	}
	sc.size = size
	m.width, m.height = size.width, size.rows
	if m.showingDiff() {
		m.diffLines(m.prPaneWidth()) // drawn at this width before anything reads a row number
	}
}

// Every frame identifies the exact editor contents. Keys typed in
// quick succession by the same browser also share a prefix until
// something else edits the box or takes the keyboard. Keep just that
// prefix and the frame where the burst started, even for long pastes.
type webTyping struct {
	reader, source, prefix, current string
	opened                          bool // the source frame preceded this editor
}

// Only continue edits inside the same single-line editor. Vertical
// arrows can select a different PR. Shortcuts and actions need a fresh frame.
func webEditKey(k tea.KeyMsg) bool {
	if types(k) {
		return true
	}
	switch k.String() {
	case "left", "right", "home", "end", "backspace", "delete":
		return true
	}
	return false
}

func (sc *prScreen) webEditing() bool {
	if sc.review != nil {
		return !sc.review.asking
	}
	return sc.filtering
}

func (m *model) noteWebTyping(w webKeyMsg, before string, opening bool) {
	m.noteFormTyping(w, before)
	sc := m.prScr
	if sc == nil {
		return
	}
	b := &sc.typing
	if w.reader == "" || before == "" || !sc.webEditing() || !opening && !webEditKey(w.key) {
		*b = webTyping{}
		return
	}
	if opening || b.reader != w.reader || b.current != before {
		sum := sha256.Sum256([]byte(before))
		*b = webTyping{reader: w.reader, source: before, opened: opening, prefix: fmt.Sprintf("edit:%x:", sum[:16])}
	}
	b.current = m.webFocus()
}

func (m model) webContinues(msg webKeyMsg, current string) bool {
	sc := m.prScr
	if sc == nil || m.chording() || m.popupOpen() || m.resizing || m.prAsk != nil || m.prompting() {
		return false
	}
	b := sc.typing
	if msg.reader == "" || msg.reader != b.reader || msg.focus == "" || current != b.current {
		return false
	}
	if msg.focus != b.source && (b.prefix == "" || !strings.HasPrefix(msg.focus, b.prefix)) {
		return false
	}
	// A quick opening key can reveal a saved note. Only start deleting
	// or moving in it once this browser has actually seen the editor.
	edit := webEditKey(msg.key) && (!b.opened || msg.focus != b.source || types(msg.key))
	if sc.filtering && sc.review == nil {
		return edit && (msg.key.String() != "?" || sc.filter.Value() != "")
	}
	r := sc.review
	if r == nil || r.asking {
		return false
	}
	// Approval Enter only opens a second confirmation. No unseen frame
	// can post, drop a draft, or answer a question.
	return edit || msg.key.Type == tea.KeyEnter && r.post.Kind == github.ReviewApprove && strings.TrimSpace(r.box.Value()) != ""
}

// A fast second key can precede the frame showing its prefix. Only the
// indicated prefix may differ. A new box, question or selection still wins.
func (m model) webKeyMatches(msg webKeyMsg) bool {
	if !m.webBeforePrefix(msg.after) {
		return false
	}
	if m.prefs != nil && msg.size.width > 0 {
		// Width choices in the PR view are drawn at the page width.
		m.width = msg.size.width
	}
	current := m.webFocus()
	k := msg.key.String()
	reviewKey := m.fileReviewKey(k)
	if msg.focus != current {
		if m.hasWebForm() {
			return m.formContinues(msg, current)
		}
		if m.paletteOpen {
			return webPaletteEdit(msg, current)
		}
		if m.actionsVisible() && (msg.key.String() == "enter" || msg.key.String() == "o") {
			return false
		}
		if !sameWebReader(msg.focus, current) || k == "c" || k == "R" || k == "i" || reviewKey {
			return msg.after == "" && m.webContinues(msg, current)
		}
	}
	if reviewKey {
		return m.webDiffMatches(msg.size)
	}
	if sc := m.prScr; sc != nil && sc.pane && !sc.webEditing() && m.webPRReader() && !m.needsSession() {
		switch msg.key.String() {
		case "i":
			return !m.showingDiff() || m.webDiffMatches(msg.size)
		case "c", "R":
			if m.showingDiff() {
				return m.webDiffMatches(msg.size)
			}
			return m.webActivityMatches(msg.size, false)
		}
	}
	return true
}

// A burst of arrows or scrolls can span multiple comments before the
// browser gets a new frame. Only a targeted action needs that frame.
func sameWebReader(a, b string) bool {
	left, _, ok := strings.Cut(a, ":pane:")
	right, _, seen := strings.Cut(b, ":pane:")
	return ok && seen && left == right
}

// A refresh can arrive before the next frame. A reply still belongs to
// the same author and text if only the layout changed. A click needs the
// original layout too, including the split between facts and description.
func (m model) webActivityMatches(size webSize, click bool) bool {
	sc := *m.prScr
	old := sc.web
	if old.cache == nil || old.cache.key == "" {
		return false
	}
	m.prScr = &sc
	m.swapPlace(size)
	target := m.selectedActivity()
	c := m.pageParts(m.prPaneWidth())
	if click {
		return c.key == old.cache.key && old.size.rows == size.rows
	}
	return m.selectedActivity() == target
}

// A click, comment or resolution must stay on the drawn diff. A new
// patch, discussion or width can put different code or another thread
// on the same row. Lay it out on a copy so a rejected action moves
// neither cursor. Scrolling and keyboard navigation keep their own pace.
func (m model) webDiffMatches(size webSize) bool {
	sc := *m.prScr
	before := sc.web.diffCache
	if before == nil || before.key == "" {
		return false
	}
	m.prScr = &sc
	m.swapPlace(size)
	return sc.diffCache != nil && sc.diffCache.key == before.key
}

// A batch owns all keys. On a short page y only scrolls, but on the
// last page it starts merging. Match the exact popup, phase and page
// that were drawn, including the size used to wrap the plan.
func (m model) webBatchFocus(width, rows int) string {
	b := m.prBatch
	sum := sha256.Sum256([]byte(fmt.Sprintf("%p %d %d %d %d %d", b, b.shown.UnixNano(), b.phase, b.top, width, rows)))
	return fmt.Sprintf("batch:%x", sum[:16])
}

// Enter in the command palette can act immediately. Bind it to the
// chosen action and this opening, both on the list and over PRs.
func (m model) webPaletteFocus(base string) string {
	if !m.paletteOpen {
		return base
	}
	choice := sha256.Sum256([]byte(fmt.Sprintf("%#v %q %d", m.palettePick, m.paletteInput.Value(), m.paletteInput.Position())))
	return fmt.Sprintf("%s:palette:%d:pick:%x", base, m.paletteRound, choice[:16])
}

// Plain edits can change the top match faster than the page renders.
// Only let them follow that change inside this same palette.
func webPaletteEdit(msg webKeyMsg, current string) bool {
	a, _, ok := strings.Cut(current, ":pick:")
	b, _, seen := strings.Cut(msg.focus, ":pick:")
	return ok && seen && a == b && msg.after == "" && webEditKey(msg.key)
}

// webFocus identifies the PR and input currently shown. A batch typed before
// a box, chord or question appeared must not answer it. A cursor move,
// a paste or a replacement editor also invalidates an old submission.
func (m model) webFocus() string {
	if m.prBatch != nil {
		return m.webBatchFocus(m.width, m.height)
	}
	sc := m.prScr
	if sc == nil {
		return m.webQuestion()
	}
	h := sha256.New()
	fmt.Fprintf(h, "undo %d ", m.undoTarget())
	if m.needs != nil {
		fmt.Fprintf(h, "needs %q %q ", m.screenSel(), m.webQuestion())
		m.webCloseFocus(h)
		if held, _, ok := m.heldOnPane(); ok {
			fmt.Fprintf(h, "held %q ", held.ID)
		}
	}
	fmt.Fprintf(h, "%q %t %t %s %t %t %t %t %t", sc.sel, sc.pane, sc.filtering, m.prView(), m.chordX, m.chordT, m.resizing, m.popupOpen(), m.needs != nil)
	if a := sc.actions; m.actionsVisible() && a != nil {
		fmt.Fprintf(h, " actions %p %d %d", a, a.id, a.layout)
	}
	fmt.Fprintf(h, " editor %p %d", sc, sc.editRev)
	if jobs := sc.jobs; jobs != nil {
		fmt.Fprintf(h, " jobs %p %d", jobs, jobs.at)
	}
	if sc.filtering {
		fmt.Fprintf(h, " filter %q %d", sc.filter.Value(), sc.filter.Position())
	}
	// The same key can mean close or reopen, or become a single
	// immediate merge when the last marked row is cleared.
	fmt.Fprintf(h, " action %#v", m.actionTarget())
	m.webPreferencesFocus(h)
	// Another browser can have drawn the resized diff already. A click
	// from the previous frame still carries its original layout and head.
	if c := sc.web.diffCache; m.showingDiff() && c != nil && !sc.webEditing() {
		fmt.Fprintf(h, " diff %q %q", c.key, m.pageHead(sc.sel))
	}
	// R toggles the highlighted thread immediately. Each reader has
	// its own cursor, even with the same PR open in both.
	if sc.review == nil && !sc.filtering && !m.needsSession() {
		if t, ok := m.threadAt(sc.web); ok {
			fmt.Fprintf(h, " thread %q %t %t %t %t", t.Key(), t.Resolved, t.CanResolve, t.CanReopen, t.CanReply)
		}
	}
	if r := sc.review; r != nil {
		if r.onCommit() {
			fmt.Fprintf(h, " review commit %q %q %q", r.post.Commit, m.reviewHead(r.post.URL), m.earlierReview(r))
		}
		if r.tell != nil {
			fmt.Fprintf(h, " tell %q %q %t %q", r.tell.id, r.tell.name, r.tell.runs, r.tell.dir)
		}
		fmt.Fprintf(h, " review %p %q %t %q %t %q %d %q", r, m.endedDraft(r), r.asComment, unsentKey(r.post), r.asking, r.post.Body, r.box.Position(), r.box.Value())
	}
	if q := m.prAsk; q != nil {
		fmt.Fprintf(h, " ask %p %q %q", q, q.url, q.text)
	}
	focus := fmt.Sprintf("%x", h.Sum(nil)[:16])
	if m.decs != nil {
		focus = m.webRecordFocus(focus)
	}
	if m.hasWebForm() {
		return m.webFormFocus(focus)
	}
	if m.paletteOpen {
		return m.webPaletteFocus(focus)
	}
	if sc.webEditing() {
		return sc.typing.prefix + focus
	}
	if m.webPRReader() && !m.needsSession() {
		// Cursor and rows here belong to the browser, independently of
		// where the terminal is reading. A wrapped line has one target.
		if m.actionsVisible() {
			fmt.Fprintf(h, " action row %d", sc.web.actionCur)
		} else if c := sc.web.diffCache; m.showingDiff() && c != nil {
			at := sc.web.diffScroll
			if sc.pane {
				at = sc.web.diffCur
				fmt.Fprintf(h, " code %#v", c.targets[at])
			}
			fmt.Fprintf(h, " file %d", stopIndex(c.files, at))
		} else if c := sc.web.cache; !m.showingDiff() && c != nil {
			fmt.Fprintf(h, " activity %q %d %t", c.key, sc.web.size.rows, m.showingDescription())
			if sc.pane && !m.showingDescription() {
				fmt.Fprintf(h, " %q", c.targets[sc.web.actCur].id)
			}
		} else {
			return focus
		}
		return fmt.Sprintf("%s:pane:%x", focus, h.Sum(nil)[:16])
	}
	return focus
}

type webScreen struct {
	session, needs bool
	focus          string
	parts          []prPart
	foot           []string
	scrolled       webScrolled
}

// webScreenSnap fills s with the PR screen, m being the call's own copy at
// the page's size.
func (m model) webScreenSnap(s *webSnap) {
	s.top = []string{ansi.Truncate(m.prScreenTitle(), m.width, "…") + "\033[0m"}
	if rows := m.boardChordRows(); len(rows) > 0 {
		s.top = rows
	}
	s.sel = m.screenSel()
	if m.resizing {
		s.top = m.resizeHint(m.width)
	} else if m.chording() && m.chordOver() {
		s.top = m.chordHint(m.width)
	} else if m.needs != nil && m.prompting() {
		s.top = m.topRows(m.width)
	}
	lw := m.prListWidth()
	for _, l := range m.prListHead(lw) {
		s.rows = append(s.rows, webRowSnap{header: l, stick: true})
	}
	rows, l := m.screenRows(), m.prList()
	layout := l.layout(lw)
	items := layout.items
	lines := l.draw(layout, 0, lw, len(items))
	for r := 0; r < len(items); r++ {
		i := items[r]
		if i < 0 {
			s.rows = append(s.rows, webRowSnap{header: lines[r]})
			continue
		}
		start := r
		for r+1 < len(items) && items[r+1] == i {
			r++
		}
		s.rows = append(s.rows, webRowSnap{id: rows[i].key, lines: lines[start : r+1], sel: i == l.cur})
		if i == l.cur && len(m.boardChordRows()) == 0 {
			s.rows[len(s.rows)-1].aside = m.asideLabel()
		}
	}
	foot := m.prFootLines()[1:] // the rule is the page's own border
	for i, f := range foot {
		foot[i] = ansi.Truncate(f, m.width-1, "…") + "\033[0m"
	}
	s.screen = &webScreen{session: m.needsSession(), needs: m.needs != nil, foot: foot, scrolled: m.webScrolled}
	if s.screen.session {
		m.paneCols = m.prPaneWidth()
		m.webSessionSnap(s)
		s.box = s.box && m.prScr.pane
	} else {
		s.screen.parts = m.prPaneParts(m.prPaneWidth(), m.sideRows())
	}
}

func (m model) webPRReader() bool {
	return m.prScr != nil && !m.prompting() && m.prScr.review == nil && m.prAsk == nil && !m.chording() && !m.popupOpen() && !m.resizing
}

// webScreenUpdate applies a scroll or a click of the page's PR screen.
func (m model) webScreenUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if !m.webPRReader() || m.needsSession() { // closed, or covered, since the page saw it
		return m, nil
	}
	switch msg := msg.(type) {
	case webScrollMsg:
		if current := m.webFocus(); msg.focus != current && !sameWebReader(msg.focus, current) {
			return m, nil
		}
		return m.asPage(msg.size, func(m model) (tea.Model, tea.Cmd) {
			msg.inner = true
			return m.Update(msg)
		})
	case webClickMsg:
		if msg.focus != m.webFocus() || msg.part == partDiff && m.showingDiff() && !m.webDiffMatches(msg.size) {
			return m, nil
		}
		if !m.showingDiff() && (msg.part == partAct || msg.part == partDesc) && !m.webActivityMatches(msg.size, true) {
			return m, nil
		}
		return m.asPage(msg.size, func(m model) (tea.Model, tea.Cmd) {
			y := sideHead
			for i, p := range m.prPaneParts(m.prPaneWidth(), m.sideRows()) {
				if i < msg.i {
					y += p.rows
					continue
				}
				if p.name != msg.part || msg.line < p.at || msg.line >= p.at+p.rows {
					return m, nil // drawn differently since
				}
				m.clickPRPane(m.prListWidth()+1+max(msg.col, 0), y+msg.line-p.at)
				m.viewGen++
				m.usedAt = time.Now()
				cmd := m.prScr.settle
				m.prScr.settle = nil
				return m, cmd
			}
			return m, nil
		})
	}
	return m, nil
}

// webScroll puts section part where the browser has it.
func (m *model) webScroll(msg webScrollMsg) {
	sc := m.prScr
	m.usedAt = time.Now()
	m.webScrolled = webScrolled{msg.by, msg.n}
	switch at := max(msg.at, 0); {
	case msg.part == partActions && m.actionsVisible():
		p := sc.actionPart(m.prBodyRows())
		sc.actionAt = min(at, max(0, len(p.lines)-p.rows))
		sc.actionCur = min(max(sc.actionCur, sc.actionAt), sc.actionAt+p.rows-1)
	case msg.part == partDiff && m.showingDiff():
		m.scrollDiff(at - sc.diffScroll)
	case msg.part == partDesc && m.showingDescription():
		m.scrollSection(at-sc.descScroll, true)
	case msg.part == partAct && m.prView() == partAct:
		m.scrollSection(at-sc.pageScroll, false)
	}
}

// webSelectRow is a click on a row of the page's list while the PR screen is
// open: what prScreenMouse does with one.
func (m *model) webSelectRow(key string) {
	sc := m.prScr
	if sc.jobs != nil || sc.review != nil || m.prAsk != nil || m.popupOpen() {
		m.errorMsg = webBusyNote
		return
	}
	rows := m.screenRows()
	if i := slices.IndexFunc(rows, func(r screenRow) bool { return r.key == key }); i >= 0 {
		m.clickPRRow(rows[i])
	}
}

// webPart is a section as the page reads it.
type webPart struct {
	From  int      `json:"from,omitempty"`
	Total int      `json:"total,omitempty"`
	Name  string   `json:"name,omitempty"`
	Lines []string `json:"lines,omitempty"`
	Same  bool     `json:"same,omitempty"` // Lines are what this page has already: kept, not sent again
	At    int      `json:"at"`
	Rows  int      `json:"rows"`
	Cur   int      `json:"cur"`
	Under int      `json:"under"`
	Box   []string `json:"box,omitempty"`
}

// webScreenJ is the PR screen as the page reads it.
type webScreenJ struct {
	Session bool      `json:"session,omitempty"`
	Needs   bool      `json:"needs,omitempty"`
	Focus   string    `json:"focus"`
	Parts   []webPart `json:"parts"`
	Foot    []string  `json:"foot"`
	By      string    `json:"by,omitempty"` // the last scroll that reached ccs: which page's, and which of its
	N       int       `json:"n,omitempty"`
}

// webPartsSent is what a stream last sent of each section that scrolls, so
// an unchanged diff isn't sent again with every key.
type webPartsSent map[string][]string

func (sc *webScreen) page(sent webPartsSent) *webScreenJ {
	out := &webScreenJ{Session: sc.session, Needs: sc.needs, Focus: sc.focus, Foot: ansiLines(sc.foot), By: sc.scrolled.by, N: sc.scrolled.n}
	for _, p := range sc.parts {
		w := webPart{Name: p.name, At: p.at, Rows: p.rows, Cur: p.cur, Under: p.under, Box: ansiLines(p.box)}
		if p.name == partActions && len(p.lines) > p.rows+256 {
			w.Total = len(p.lines)
			w.From = max(0, (p.at/64)*64-128)
			p.lines = p.lines[w.From:min(w.Total, w.From+p.rows+384)]
		}
		if was, ok := sent[p.name]; ok && p.name != "" && slices.Equal(was, p.lines) {
			w.Same = true
		} else {
			w.Lines = make([]string, len(p.lines))
			for i, line := range p.lines {
				w.Lines[i] = ansiHTML(cleanLine(line))
			}
			if p.name != "" {
				sent[p.name] = p.lines
			}
		}
		out.Parts = append(out.Parts, w)
	}
	return out
}

// postPane takes a scroll or a click of the page's PR screen.
func (s *webServer) postPane(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Do    string `json:"do"`
		Focus string `json:"focus"`
		Part  string `json:"part"`
		At    int    `json:"at"`
		By    string `json:"by"`
		N     int    `json:"n"`
		I     int    `json:"i"`
		Line  int    `json:"line"`
		Col   int    `json:"col"`
	}
	if err := webBody(r, &b); err != nil || len(b.By) > 32 || b.Do != "scroll" && b.Do != "click" && b.Do != "resize" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	send := webSender()
	if send == nil {
		http.Error(w, "ccs isn't running", http.StatusServiceUnavailable)
		return
	}
	size := webSizeOf(r.URL.Query())
	if b.Part == "viewing" && len(b.Focus) == 16 {
		send(webViewing{b.Focus, size.width, time.Time{}})
	} else if b.Part == "popup" {
		send(webPopupEvent{size, b.Focus, b.Line, b.Col, b.N})
	} else if b.Do == "resize" {
		send(webResizeMsg{size.width, min(max(b.Col, 0), webMaxListCols), b.Focus})
	} else if b.Do == "scroll" {
		send(webScrollMsg{focus: b.Focus, size: size, part: b.Part, at: b.At, by: strings.Clone(b.By), n: b.N})
	} else {
		send(webClickMsg{focus: b.Focus, size: size, i: b.I, part: b.Part, line: b.Line, col: b.Col})
	}
	w.WriteHeader(http.StatusNoContent)
}

func (m model) fileReviewKey(k string) bool {
	return m.prScr != nil && m.showingDiff() && !m.prScr.webEditing() && m.webPRReader() && !m.needsSession() && (k == "v" || k == "V")
}
