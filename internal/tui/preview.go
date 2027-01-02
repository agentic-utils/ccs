package tui

import (
	"cmp"
	"fmt"
	"hash/maphash"
	"math"
	neturl "net/url"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/decisions"
	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// previewCache memoises buildPreviewLines for the selected conversation so the
// preview isn't rebuilt (scanning every message) on every frame. It lives behind
// a pointer so it survives the value-receiver copies of model that View makes.
type previewCache struct {
	key    previewKey
	lines  []string
	stamps []previewStamp
	// prompts is where each user message starts in lines (promptStarts),
	// worked out once per build; promptsOK says it has been.
	prompts   []int
	promptsOK bool
	hits      []int
	hitsOK    bool
	// resume is where the last build without a search left off, so a
	// conversation that only grew is drawn from there (canResume) instead
	// of again from the start: a big busy session adds a message or tool
	// call every few seconds, and building one of 6,000 messages takes a
	// third of a second.
	resume *previewResume
	// recent keeps where the last few other sessions' builds left off,
	// newest first, so selecting one again resumes rather than starting over.
	recent []*previewResume
	// background: a big conversation that would be built from the start is
	// built off the UI goroutine (previewBuildCmd) while the preview shows
	// its header and a placeholder, so selecting it never holds up the keys.
	// Set by initialModel; a cache made bare builds everything in place.
	background bool
	// building is the background build running, zero when none.
	building previewKey
	// gen moves on each drop, so a build started before it (from a
	// transcript since changed) is never drawn.
	gen int
}

// recentPreviews is how many other sessions' builds recent keeps.
const recentPreviews = 3

// resumeFor is a build conv's preview can carry on from: the last one, or a
// recent one of the same session. Nil when it must start over.
func (c *previewCache) resumeFor(conv transcript.Conversation, query string, width int) *previewResume {
	if c.resume.canResume(conv, query, width) {
		return c.resume
	}
	for _, r := range c.recent {
		if r.canResume(conv, query, width) {
			return r
		}
	}
	return nil
}

// setResume makes next the cache's resume point, used the build that started
// from (nil: from the start). A resume point is used once, so used is
// dropped; the one it replaces is kept in recent for its session.
func (c *previewCache) setResume(used, next *previewResume) {
	if c.resume != nil && c.resume != used {
		c.remember(c.resume)
	}
	c.recent = slices.DeleteFunc(c.recent, func(r *previewResume) bool {
		return r == used || (next != nil && r.id == next.id)
	})
	c.resume = next
}

// remember keeps r in recent, in place of any older one of its session.
func (c *previewCache) remember(r *previewResume) {
	c.recent = slices.DeleteFunc(c.recent, func(o *previewResume) bool { return o.id == r.id })
	c.recent = slices.Insert(c.recent, 0, r)
	if len(c.recent) > recentPreviews {
		c.recent = c.recent[:recentPreviews]
	}
}

// drop forgets session id's preview, as a scan found its transcript changed:
// the current build, any recent one of it, and any background build running
// (its result is ignored when it lands). Other sessions' recent builds stay,
// each checked against its transcript before it's used (canResume).
func (c *previewCache) drop(id string) {
	if c == nil {
		return
	}
	c.key, c.lines, c.stamps, c.resume = previewKey{}, nil, nil, nil
	c.resetIndexes()
	c.recent = slices.DeleteFunc(c.recent, func(r *previewResume) bool { return r.id == id })
	c.building = previewKey{}
	c.gen++
}

// previewResume is buildPreview part way: what it has drawn up to message
// next and tool tools, and what drawing the rest depends on.
type previewResume struct {
	lines             []string
	stamps            []previewStamp
	lastShown, next   int
	tools             int
	lastRole, lastDay string
	id                string
	width             int
	// from is the first message drawn: a big conversation is built from its
	// newest messages back only as far as the view needs (lazyPreview), and
	// earlier parts are put above as it scrolls back (prependPreview).
	from int
	// above is about how many lines the messages before from would take,
	// so a scrollbar or a page can show the whole; 0 once from is 0.
	above    int
	peers    uint64             // fingerprint of the peer messages before next
	lastMsg  transcript.Message // the last message drawn, to check it's still there
	lastTool transcript.ToolUse
	// heads is the header line of each message drawn as one between
	// sessions, in order: the only lines a peer note (conv.PeerNotes)
	// changes, so a note that changes ("✓ arrived" once the other end has
	// it) rewrites that line rather than the whole conversation.
	heads []peerHead
	// fold is the fold state it was drawn with (foldSum): a resume needs the same.
	fold uint64
}

// peerHead is where a message between sessions has its "To"/"From" line,
// and what that line shows when the message has no peer note.
type peerHead struct {
	idx, line int // the message, and its header's line
	sent      bool
	fallback  string // the other end without a note: its short address, or the sender's own name
	note      string // a sent message's summary, cleaned
	drawn     string // the peer note the line was drawn with
}

// text is h's line with note (the other end as listed) in place of its
// fallback when there is one. marker is " " or a search's "▶".
func (h peerHead) text(marker, note, query string) string {
	if h.sent {
		head := fmt.Sprintf("\033[36m%s To %s\033[0m", marker, cmp.Or(note, h.fallback))
		if h.note != "" {
			head += " \033[90m· " + highlight(h.note, query) + "\033[0m"
		}
		return head
	}
	return fmt.Sprintf("\033[36m%s From %s\033[0m", marker, cmp.Or(note, h.fallback))
}

// canResume: conv is st's conversation with only messages and tools added
// after it, and none of what was drawn changed but peer notes, which
// buildPreviewFrom rewrites in place (heads).
func (st *previewResume) canResume(conv transcript.Conversation, query string, width int) bool {
	if st == nil || query != "" || conv.SessionID != st.id || width != st.width ||
		len(conv.Messages) < st.next || len(conv.Tools) < st.tools || st.fold != foldSum(conv) || st.peers != previewPeers(conv, st.next) {
		return false
	}
	if st.next > 0 {
		m := conv.Messages[st.next-1]
		if m.Ts != st.lastMsg.Ts || m.Role != st.lastMsg.Role || m.Text != st.lastMsg.Text || m.To != st.lastMsg.To || m.Note != st.lastMsg.Note {
			return false
		}
	}
	if st.tools > 0 && conv.Tools[st.tools-1] != st.lastTool {
		return false
	}
	for _, t := range conv.Tools[st.tools:] {
		if t.At < st.next { // would be drawn among messages already drawn
			return false
		}
	}
	return true
}

// patchHeads is st's lines and heads with each header line whose note
// changed drawn again. st's own are left as they were (copied on the first
// change), since the last frame may still hold them. A note on a message
// drawn as something else (no head) shows nowhere, so changes nothing.
func (st *previewResume) patchHeads(notes map[int]string) ([]string, []peerHead) {
	lines, heads := st.lines, st.heads
	copied := false
	for k, h := range st.heads {
		n := notes[h.idx]
		if n == h.drawn {
			continue
		}
		if !copied {
			lines, heads, copied = slices.Clone(lines), slices.Clone(heads), true
		}
		lines[h.line] = h.text(" ", n, "")
		heads[k].drawn = n
	}
	return lines, heads
}

// previewStamp says the preview lines from line on happened at when ("2026-09-29 21:45").
// renderPreview shows the top visible line's in the header.
type previewStamp struct {
	line int
	when string
}

// stampAt is when preview line happened, "" if nothing before it says.
func (c *previewCache) stampAt(line int) string {
	if c == nil {
		return ""
	}
	i := sort.Search(len(c.stamps), func(i int) bool { return c.stamps[i].line > line })
	if i == 0 {
		return ""
	}
	return c.stamps[i-1].when
}

// hitCounter memoises HITS (messages containing the query) per conversation for
// the current query, so sidebarRow doesn't rescan every visible row's
// messages on every frame. Pointer-held so it survives model value copies.
type hitCounter struct {
	query string
	byID  map[string]int
}

// countHits is the number of a conversation's messages containing query.
func countHits(conv transcript.Conversation, query string) int {
	matches := messageMatcher(query)
	n := 0
	for _, msg := range conv.Messages {
		if matches(transcript.StripArtifactNotice(msg.Text)) {
			n++
		}
	}
	return n
}

// hitCount returns the memoised hit count for item under the current query.
func (m model) hitCount(item listItem) int {
	query := m.freeQuery() // filters (is:busy) are no hits
	if query == "" {
		return 0
	}
	if m.hits == nil { // model built without initialModel (e.g. tests)
		return countHits(item.conv, query)
	}
	if m.hits.query != query {
		m.hits.query = query
		m.hits.byID = make(map[string]int)
	}
	id := item.conv.SessionID
	if h, ok := m.hits.byID[id]; ok {
		return h
	}
	h := countHits(item.conv, query)
	m.hits.byID[id] = h
	return h
}

// previewLines returns the preview lines for the selected conversation,
// rebuilding only when the selection or query changes. Keyed by SessionID (not
// cursor index) so it stays correct when the filtered list shifts.
func (m model) previewLines() []string {
	conv, query, width, ok := m.previewInput()
	if !ok {
		return nil // still scrolling through the list: the header alone
	}
	return cachedPreviewNeed(m.preview, conv, query, width, m.previewNeed())
}

// previewNeed is how many of the preview's lines the view needs built:
// what's scrolled back, a screen, and a screen more above, so scrolling back
// builds the next part before it's reached.
func (m model) previewNeed() int {
	return m.previewScroll + 2*max(m.height, 24)
}

// previewInput is what the selected conversation's preview is built from;
// !ok while the selection hasn't settled.
func (m model) previewInput() (conv transcript.Conversation, query string, width int, ok bool) {
	if len(m.filtered) == 0 || !m.previewSettled() {
		return conv, "", 0, false
	}
	conv = m.filtered[m.cursor].conv
	conv.PeerNotes = m.cachedPeerLabels(conv)                                 // the other ends, which other sessions' transcripts show
	conv.Queue = m.queuedShown(conv)                                          // what its queue holds now, drawn at the end
	conv.FoldSteps, conv.OpenSteps = m.foldSteps, m.openSteps[conv.SessionID] // steps.go
	return conv, m.previewQuery(), m.paneWidth() - 1, true                    // the last column is the scrollbar
}

// previewQuery is what the selected conversation's preview is searched for:
// freeQuery, or "" when none of its messages match, so a session found by its
// name or folder shows its whole conversation, not two excerpts of it.
func (m model) previewQuery() string {
	if len(m.filtered) == 0 || !m.hasFreeWords() || m.hitCount(m.filtered[m.cursor]) == 0 {
		return ""
	}
	return m.freeQuery()
}

// seekHit scrolls a conversation a search has just landed on to its chosen
// hit (otherwise the newest), unless that is in view already or you have scrolled. Once per search
// and session, when its preview is drawn, which a big one's isn't at first.
func (m *model) seekHit() {
	if m.chosenHits != nil && m.freeQuery() != m.chosenQuery {
		m.chosenHits = nil
	}
	query := m.previewQuery()
	if p := m.pendingScroll; p != nil && (p.id != m.selectedSession() || p.query != query) {
		m.pendingScroll = nil
	}
	if query == "" {
		m.hitSought = ""
		return
	}
	key := m.selectedSession() + "\x00" + query
	if key == m.hitSought || m.width == 0 {
		return
	}
	lines := m.previewLines()
	if len(lines) == 0 {
		return
	}
	m.hitSought = key
	hits := m.preview.hitsIn(lines)
	m.hitCur = len(hits) - 1
	if len(hits) == 0 || m.previewScroll != 0 {
		return
	}
	if i, ok := m.chosenHits[m.selectedSession()]; ok && i < len(hits) {
		m.hitCur = i
	}
	rows := m.previewMessageRows(m.filtered[m.cursor].conv)
	m.previewScroll = min(max(len(lines)-rows-hits[m.hitCur], 0), m.maxPreviewScroll())
}

// previewPending: the selected preview is being built in the background, so
// the preview shows a placeholder under its header.
func (m model) previewPending(conv transcript.Conversation) bool {
	return m.preview != nil && m.preview.building.id == conv.SessionID && m.previewSettled()
}

// bigPreview is a conversation whose preview takes long enough to build from
// the start (some 20µs a message) that a search of it, which needs all of
// it, is built in the background; without one it's built in parts
// (lazyPreview).
func bigPreview(conv transcript.Conversation) bool {
	return len(conv.Messages)+len(conv.Tools) >= backgroundPreviewMin
}

const backgroundPreviewMin = 1000

// previewBuilt is a preview built off the UI goroutine.
type previewBuilt struct {
	key    previewKey
	gen    int // the cache's gen when it started
	lines  []string
	stamps []previewStamp
	resume *previewResume
}

// previewBuildCmd starts building the selected preview in the background
// when drawing it would otherwise build a big conversation from the start.
// Called after every Update, which every change of what the preview shows
// (the selection settling, a search, the width, new messages) goes through.
func (m model) previewBuildCmd() tea.Cmd {
	c := m.preview
	if c == nil || !c.background {
		return nil
	}
	conv, query, width, ok := m.previewInput()
	if !ok || !bigPreview(conv) || query == "" { // without a search it's built in parts (lazyPreview)
		return nil
	}
	key := keyOf(conv, query, width)
	b := c.building
	if c.key == key || (b.id == key.id && b.query == key.query && b.width == key.width) ||
		c.resumeFor(conv, query, width) != nil {
		return nil // drawn, being drawn (it resumes once that lands), or quick to carry on
	}
	c.building = key
	gen := c.gen
	return func() tea.Msg {
		lines, stamps, next := buildPreviewFrom(conv, query, width, nil)
		return previewBuilt{key, gen, lines, stamps, next}
	}
}

type searchScroll struct {
	id, query string
	end       int // exclusive line at the bottom before the live update
}

// applyPreviewBuilt takes a background build: the selected session's becomes
// the preview (a newer state resumes from it as it's drawn), another's is
// kept in recent for when it's selected again.
func (m *model) applyPreviewBuilt(b previewBuilt) {
	c := m.preview
	if c == nil {
		return
	}
	if b.gen != c.gen {
		return // its transcript changed since it started (drop)
	}
	if c.building == b.key {
		c.building = previewKey{}
	}
	if b.key.id != m.selectedID {
		if b.resume != nil {
			c.remember(b.resume)
		}
		return
	}
	c.setResume(nil, b.resume)
	c.key, c.lines, c.stamps = b.key, b.lines, b.stamps
	c.resetIndexes()
	if p := m.pendingScroll; p != nil && p.id == b.key.id && p.query == b.key.query && p.query == m.previewQuery() {
		m.previewScroll = max(0, min(len(b.lines)-p.end, m.maxPreviewScroll()))
		m.pendingScroll = nil
	}
}

// queuedShown is what conv's queue holds now: only while it runs mid-turn
// (busy, or waiting on a prompt in a turn), since an idle session takes a
// message in as it arrives and an exited one has no queue.
func (m model) queuedShown(conv transcript.Conversation) []transcript.QueuedMessage {
	if st := m.chatStatus[conv.SessionID].Status; st != "busy" && st != "waiting" {
		return nil
	}
	return conv.QueuedNow()
}

// previewDebounce is how long the selection must rest before its
// conversation is built: scrolling through the list draws only each
// preview's header, so a big conversation passed on the way costs nothing.
var previewDebounce = 150 * time.Millisecond

// previewSettledMsg redraws once the selection has rested.
type previewSettledMsg struct{}

func (m model) previewSettled() bool { return time.Since(m.selectedAt) >= previewDebounce }

// noteSelection starts the rest period when the selected session changes.
func (m *model) noteSelection() tea.Cmd {
	id := ""
	if len(m.filtered) > 0 {
		id = m.filtered[min(m.cursor, len(m.filtered)-1)].conv.SessionID
	}
	if id == m.selectedID {
		return nil
	}
	first := m.selectedID == ""
	m.selectedID = id
	if first || previewDebounce == 0 {
		return nil // the first selection isn't scrolling past anything
	}
	m.selectedAt = time.Now()
	return tea.Tick(previewDebounce, func(time.Time) tea.Msg { return previewSettledMsg{} })
}

// cachedPreview is buildPreviewLines memoised in c, the whole conversation;
// a nil c (a model built without initialModel, e.g. tests) isn't memoised.
func cachedPreview(c *previewCache, conv transcript.Conversation, query string, width int) []string {
	return cachedPreviewNeed(c, conv, query, width, -1)
}

// cachedPreviewNeed is cachedPreview building, without a search, only the
// newest need lines or so of a big conversation (lazyPreview), and putting
// earlier parts above as need grows (scrolling back); need < 0 is all of it.
// A search is the matches, wherever they are, so it's built whole.
func cachedPreviewNeed(c *previewCache, conv transcript.Conversation, query string, width, need int) []string {
	if c == nil {
		lines, _, _ := buildPreviewFrom(conv, query, width, nil)
		return lines
	}
	if need < 0 {
		need = math.MaxInt
	}
	key := keyOf(conv, query, width)
	if c.key != key {
		from := c.resumeFor(conv, query, width)
		if from == nil && c.background && bigPreview(conv) && query != "" {
			return nil // previewBuildCmd builds it off the UI goroutine
		}
		start := 0
		if from == nil && query == "" && lazyPreview(conv) {
			start = cutBefore(conv, len(conv.Messages)-lazyChunk)
		}
		var next *previewResume
		c.lines, c.stamps, next = buildPreviewRange(conv, query, width, from, start, len(conv.Messages))
		if from == nil && next != nil && start > 0 {
			next.above = aboveGuess(len(next.lines), start, len(conv.Messages)-start)
		}
		c.resetIndexes()
		c.key = key
		c.setResume(from, next)
	}
	if query == "" {
		c.prependPreview(conv, width, need)
	}
	return c.lines
}

// lazyChunk is how many messages a part of a big conversation's preview
// holds: the first one built when it's selected, and each one put above it
// as it's scrolled back: some 20µs a message, so a part costs a few ms.
const lazyChunk = 100

// lazyPreview is a conversation big enough to build in parts, newest first.
func lazyPreview(conv transcript.Conversation) bool {
	return len(conv.Messages) >= 2*lazyChunk
}

// cutBefore is where a part may start, at or a little before message i:
// not on a note (a harness or channel line), since consecutive notes stack
// without a blank line and a part's first can't know the one above it.
//
// With steps folded (steps.go), a part starts just after an anchor instead,
// so no stretch of steps is split between parts (what one hides depends on
// all of it); with none before i, the whole conversation is one part.
func cutBefore(conv transcript.Conversation, i int) int {
	if i <= 0 {
		return 0
	}
	if conv.FoldSteps {
		for k := min(i, len(conv.Messages)); k > 0; k-- {
			if transcript.AnchorMsg(conv.Messages[k-1]) && (k == len(conv.Messages) || !transcript.ShellOutput(conv.Messages[k])) {
				return k
			}
		}
		return 0
	}
	for k := i; k > max(0, i-50); k-- {
		msg := conv.Messages[k]
		if msg.Role == "channel" || msg.Role == transcript.RoleCompact {
			continue
		}
		if _, _, note := transcript.HarnessNote(msg.Text); note && msg.Role == "user" {
			continue
		}
		return k
	}
	return i
}

// aboveGuess is about how many lines the first from messages would take,
// going by the lines the msgs after them took: something for a scrollbar.
func aboveGuess(lines, from, msgs int) int {
	if from <= 0 {
		return 0
	}
	return max(1, lines*from/max(msgs, 1))
}

// prependPreview puts earlier parts above the built preview of conv until it
// holds need lines or starts at the first message. Only on the build of
// conv now in the cache (its resume point), which is what it carries on.
func (c *previewCache) prependPreview(conv transcript.Conversation, width, need int) {
	for len(c.lines) < need {
		r := c.resume
		if r == nil || r.from <= 0 || r.id != conv.SessionID || r.width != width || !r.canResume(conv, "", width) {
			return
		}
		a := cutBefore(conv, r.from-lazyChunk)
		if a >= r.from {
			a = 0
		}
		part, _, seg := buildPreviewRange(conv, "", width, nil, a, r.from)
		joined := joinParts(part, seg, r)
		joined.above = 0
		if a > 0 {
			joined.above = max(r.above-(len(joined.lines)-len(r.lines)), 1)
		}
		var next *previewResume
		c.lines, c.stamps, next = buildPreviewFrom(conv, "", width, joined) // nothing new: the tail again
		c.resetIndexes()
		c.resume = next
	}
}

// joinParts is resume point r with part (seg's lines, messages seg.from to
// r.from) above it: r's "earlier messages" line gives way to the part, a
// new day between them gets its row, and every line number moves down.
func joinParts(part []string, seg, r *previewResume) *previewResume {
	body := r.lines
	shift := len(part)
	drop := 0
	if len(body) >= 2 && strings.Contains(body[0], " earlier messages") {
		drop = 2 // the "... N earlier messages" line and the blank after it
	}
	body = body[drop:]
	stamps := make([]previewStamp, 0, len(seg.stamps)+len(r.stamps))
	stamps = append(stamps, seg.stamps...)
	var dayRow []string
	dayAt := -1
	if len(r.stamps) > 0 && seg.lastDay != "" {
		if day, _, _ := strings.Cut(r.stamps[0].when, " "); day != "" && day != seg.lastDay {
			dayAt = r.stamps[0].line - drop
			dayRow = []string{"\033[90m  " + humanWhen(day, "Mon 2 Jan") + "\033[0m", ""}
		}
	}
	at := func(line int) int { // where an old line lands
		line -= drop
		if dayAt >= 0 && line >= dayAt {
			line += len(dayRow)
		}
		return line + shift
	}
	for i, st := range r.stamps {
		st.line = at(st.line)
		if i == 0 && dayAt >= 0 {
			st.line = dayAt + shift // the day row, as stamp puts it
		}
		stamps = append(stamps, st)
	}
	lines := make([]string, 0, len(part)+len(body)+len(dayRow))
	lines = append(lines, part...)
	if dayAt >= 0 {
		lines = append(lines, body[:dayAt]...)
		lines = append(lines, dayRow...)
		lines = append(lines, body[dayAt:]...)
	} else {
		lines = append(lines, body...)
	}
	heads := slices.Clone(seg.heads)
	for _, h := range r.heads {
		h.line = at(h.line)
		heads = append(heads, h)
	}
	j := *r
	j.lines, j.stamps, j.heads, j.from = lines, stamps, heads, seg.from
	return &j
}

// above is about how many lines the messages not built yet would take
// above c's lines of conv (0 when it's built from the first).
func (c *previewCache) above(conv transcript.Conversation) int {
	if c == nil || c.resume == nil || c.resume.id != conv.SessionID || c.key.id != conv.SessionID {
		return 0
	}
	return c.resume.above
}

// keyOf is the previewKey of conv's preview. Preview lines depend only on the
// messages and tool calls, and on the width they're wrapped to.
func keyOf(conv transcript.Conversation, query string, width int) previewKey {
	return previewKey{conv.SessionID, len(conv.Messages), len(conv.Tools), width, query, notesSum(conv.PeerNotes), queueSum(conv.Queue), foldSum(conv), previewPeers(conv, len(conv.Messages))}
}

// previewKey is what a built preview depends on. Asked on every frame, so
// it's made without formatting or sorting anything: an orchestrator's
// preview has a peer note on half its thousands of messages.
type previewKey struct {
	id                 string
	msgs, tools, width int
	query              string
	notes, queue       uint64
	fold               uint64 // foldSum: ^T S and the folds opened
	peers              uint64
}

// New receipts can patch the headings of an unchanged transcript only.
// A fold may resume before the last message, so compare just its prefix.
func previewPeers(conv transcript.Conversation, before int) uint64 {
	p := conv.Peers
	if len(p) > 0 && p[len(p)-1].Idx >= before {
		p = p[:sort.Search(len(p), func(i int) bool { return p[i].Idx >= before })]
	}
	h := fnvStart
	hashPeerTail(&h, p)
	return uint64(h)
}

var previewSeed = maphash.MakeSeed()

// notesSum stands for a conversation's peer notes, whatever order the map
// gives them in: the sum of each note's hash with its message's index.
func notesSum(notes map[int]string) uint64 {
	sum := uint64(len(notes))
	for i, n := range notes {
		var h maphash.Hash
		h.SetSeed(previewSeed)
		h.WriteString(strconv.Itoa(i))
		h.WriteByte(0)
		h.WriteString(n)
		sum += h.Sum64()
	}
	return sum
}

// queueSum stands for what a session's queue holds, in order.
func queueSum(q []transcript.QueuedMessage) uint64 {
	var h maphash.Hash
	h.SetSeed(previewSeed)
	for _, m := range q {
		h.WriteString(m.Text)
		h.WriteByte(0)
	}
	return h.Sum64() + uint64(len(q))
}

// scrollWindow is the [start, end) of n lines that rows rows show, scrolled
// back lines from the newest (clamped), so 0 shows the end.
func scrollWindow(n, rows, back int) (start, end int) {
	back = min(back, max(0, n-rows))
	start = max(0, n-rows-back)
	return start, min(start+rows, n)
}

// previewWindow is which of the preview's lines show in rows rows at the
// current scroll, and the user message pinned in the top row above them as
// Claude Code's terminal pins it (its first line's index, -1 for none): the
// last one whose ❯ row has scrolled off the top. The pinned row is reserved,
// never drawn over a line: the window gives up its top line to it and the
// bottom stays where previewScroll puts it. Never while a search is typed:
// that view is excerpts, and a hit jumped to (jumpHit) belongs at the top.
func (m model) previewWindow(lines []string, rows int) (start, end, sticky int) {
	start, end = scrollWindow(len(lines), rows, m.previewScroll)
	if m.previewQuery() != "" || rows < 4 {
		return start, end, -1
	}
	// A question on the top row (or the row the pin would leave on top) is
	// in view itself: pinning would only push it off.
	p := m.stickyAt(lines, start+2)
	if p < 0 || p >= start {
		return start, end, -1
	}
	start, end = scrollWindow(len(lines), rows-1, m.previewScroll)
	return start, end, p
}

// previewLead is how many empty rows sit over a conversation too short to
// fill rows rows, so its last line is right above the message box, where a
// long one's is too and a growing one's stays. A search's results start at
// the top.
func (m model) previewLead(lines []string, rows int) int {
	if len(lines) == 0 || m.previewQuery() != "" || len(m.filtered) == 0 || m.preview.above(m.filtered[m.cursor].conv) > 0 {
		return 0
	}
	return max(rows-len(lines), 0)
}

// stickyAt is the first line of the last user message that starts above
// line start, -1 when none does.
func (m model) stickyAt(lines []string, start int) int {
	prompts := m.preview.promptsIn(lines)
	i := sort.SearchInts(prompts, start)
	if i == 0 {
		return -1
	}
	return prompts[i-1]
}

// promptsIn is promptStarts of lines, worked out once per build when lines
// are the cache's own.
func (c *previewCache) promptsIn(lines []string) []int {
	if c == nil || len(lines) == 0 || len(c.lines) != len(lines) || &c.lines[0] != &lines[0] {
		return promptStarts(lines)
	}
	if !c.promptsOK {
		c.prompts, c.promptsOK = promptStarts(lines), true
	}
	return c.prompts
}

// promptStarts is the index of each user message's first row (❯, userRows)
// in lines, in order.
func promptStarts(lines []string) []int {
	var out []int
	for i, l := range lines {
		if l, _ := splitMark(l); strings.HasPrefix(l, userBg+"❯ ") {
			out = append(out, i)
		}
	}
	return out
}

// stickyRow is the pinned user message: its first row, width wide on the
// user's grey, with … when the message goes on past it.
func stickyRow(lines []string, p, width int) string {
	first, _ := splitMark(lines[p])
	text := strings.TrimRight(ansi.Strip(first), " ")
	if p+1 < len(lines) {
		if next, _ := splitMark(lines[p+1]); strings.HasPrefix(next, userBg) {
			text += " …"
		}
	}
	text = ansi.Truncate(text, width, "…")
	return userBg + text + strings.Repeat(" ", max(width-ansi.StringWidth(text), 0)) + "\033[0m"
}

// Jump to bottom: the bar on the preview's bottom row while it's scrolled
// back from the newest message, as Claude Code shows one (a dim reverse
// block); Shift+↓ or a click on it goes to the newest message.
const (
	jumpBarLong  = " Jump to bottom (shift+↓ or click) ↓ "
	jumpBarShort = " Jump to bottom ↓ "
)

// jumpBarText is the bar that fits a pane width wide, "" when none does.
func jumpBarText(width int) string {
	for _, t := range []string{jumpBarLong, jumpBarShort} {
		if ansi.StringWidth(t)+2 <= width {
			return t
		}
	}
	return ""
}

// withJumpBar draws the bar over the right end of line, width wide.
func withJumpBar(line string, width int) string {
	bar := jumpBarText(width)
	if bar == "" {
		return line
	}
	keep := width - ansi.StringWidth(bar) - 1
	left := ansi.Truncate(line, keep, "")
	left += "\033[0m\033]8;;\033\\" + strings.Repeat(" ", max(keep-ansi.StringWidth(left), 0)) // ends any style or link it cut
	return left + " \033[2;7m" + bar + "\033[0m"
}

// onJumpBar says screen cell (x, y) is on the Jump to bottom bar as drawn.
func (m model) onJumpBar(x, y int) bool {
	if len(m.filtered) == 0 {
		return false
	}
	top, rows, left := m.msgArea()
	lines := m.previewLines()
	_, end, _ := m.previewWindow(lines, rows)
	bar := jumpBarText(m.paneWidth() - 1)
	if end >= len(lines) || bar == "" || y != top+rows-1 {
		return false
	}
	from := left + m.paneWidth() - 1 - ansi.StringWidth(bar)
	return x >= from && x < from+ansi.StringWidth(bar)
}

// buildPreviewLines builds the scrollable message lines of a conversation
// preview (everything below the fixed header). Shared by renderPreview and
// maxPreviewScroll so the render and the scroll-clamp can never disagree on how
// far the preview can scroll.
func buildPreviewLines(conv transcript.Conversation, query string, width int) []string {
	lines, _ := buildPreview(conv, query, width)
	return lines
}

// Soft-wrap marks: a preview line that continues the line above it (wrapped
// to fit, not a newline in the text) starts with one of these bytes, which
// cleaned text never holds (CleanText drops C0 controls). renderPreview takes
// them off before drawing; copying a selection reads them to join the line
// back on, with the space the wrap dropped or with none (a word cut in two).
const (
	softSpace = '\x1e'
	softJoin  = '\x1f'
	softCut   = '\x1c' // code cut anywhere (wrapCode): joined with every space it has
)

// splitMark is l without its soft-wrap mark, and the mark (0 on a line of its own).
func splitMark(l string) (string, byte) {
	if len(l) > 0 && (l[0] == softSpace || l[0] == softJoin || l[0] == softCut) {
		return l[1:], l[0]
	}
	return l, 0
}

// unmarkAll is lines without their soft-wrap marks.
func unmarkAll(lines []string) []string {
	for i, l := range lines {
		lines[i], _ = splitMark(l)
	}
	return lines
}

// tabStop is how far apart a terminal's tab stops are.
const tabStop = 8

// expandTabs turns each tab in text into the spaces that reach the next tab
// stop, counted from the start of its line in display cells. Text keeps its
// tabs (CleanText lets them through, since code and tool output use them),
// but a tab can't be drawn: ansi.StringWidth counts it as no cell while the
// terminal jumps to the next stop without painting the cells it skips, so
// stale text shows through and the line runs wider than counted, wrapping
// and pushing every row under it down. Lay out text only after this.
func expandTabs(text string) string {
	if !strings.Contains(text, "\t") {
		return text
	}
	var b strings.Builder
	col := 0
	for _, r := range text {
		switch r {
		case '\t':
			n := tabStop - col%tabStop
			b.WriteString(strings.Repeat(" ", n))
			col += n
		case '\n':
			b.WriteRune(r)
			col = 0
		default:
			b.WriteRune(r)
			col += ansi.StringWidth(string(r))
		}
	}
	return b.String()
}

// softBreaks says, for each piece ansi.Wrap cut styled into, whether the wrap
// dropped spaces before it (true) or cut a word in two (false).
func softBreaks(styled string, pieces []string) []bool {
	plain := ansi.Strip(styled)
	out := make([]bool, len(pieces))
	pos := 0
	for j, p := range pieces {
		p = strings.TrimLeft(ansi.Strip(p), " ")
		k := pos
		for k < len(plain) && (plain[k] == ' ' || plain[k] == '\t') {
			k++
		}
		out[j] = k > pos
		switch i := strings.Index(plain[k:], p); {
		case i == 0:
			pos = k + len(p)
		case i > 0: // not where expected: say a space, the safer join
			out[j], pos = true, k+i+len(p)
		default:
			out[j] = true
		}
	}
	return out
}

// softMark is the mark for a continuation line: spaced when the wrap dropped a space.
func softMark(spaced bool) string {
	if spaced {
		return string(rune(softSpace))
	}
	return string(rune(softJoin))
}

// buildPreview is buildPreviewLines with when each message's lines happened.
func buildPreview(conv transcript.Conversation, query string, width int) ([]string, []previewStamp) {
	lines, stamps, _ := buildPreviewFrom(conv, query, width, nil)
	return unmarkAll(lines), stamps
}

// buildPreviewFrom is buildPreview carrying on from st (nil: from the start;
// only without a search, and only when st.canResume), and where it left off
// without a search, for the next one.
func buildPreviewFrom(conv transcript.Conversation, query string, width int, st *previewResume) ([]string, []previewStamp, *previewResume) {
	return buildPreviewRange(conv, query, width, st, 0, len(conv.Messages))
}

// buildPreviewRange is buildPreviewFrom drawing only messages [from, to)
// and the tool calls among them (from is ignored when resuming from st, and
// with a search, which is the matches wherever they are). A range that
// stops short of the end (to < len) is a part to put above what's built
// (prependPreview): it has no tail ("N more", the queue), and its resume
// point carries only its lines, stamps, heads and last day.
func buildPreviewRange(conv transcript.Conversation, query string, width int, st *previewResume, from, to int) ([]string, []previewStamp, *previewResume) {
	var msgLines []string
	end := len(conv.Messages)
	if query != "" || st != nil {
		from, to = 0, end
	}
	to = min(max(to, 0), end)
	from = min(max(from, 0), to)

	// Find messages containing the query
	query = strings.TrimSpace(query) // spaces alone are no search
	matches := messageMatcher(query)
	matchSet := make(map[int]bool)
	if query != "" {
		for i, msg := range conv.Messages {
			if matches(transcript.StripArtifactNotice(msg.Text)) {
				matchSet[i] = true
			}
		}
	}

	// Build set of indices to show. Without a search, the whole conversation
	// (scrolling reads it end to end), with no set built: a live session's
	// preview is built again for each message it adds. With one, the matches
	// in context.
	showSet := make(map[int]bool)
	shown := func(i int) bool { return query == "" || showSet[i] }

	// Always show first 2 and last 2 messages
	for i := 0; i < 2 && i < len(conv.Messages); i++ {
		showSet[i] = true
	}
	for i := len(conv.Messages) - 2; i < len(conv.Messages); i++ {
		if i >= 0 {
			showSet[i] = true
		}
	}

	// Add matches with context
	for idx := range matchSet {
		if idx > 0 {
			showSet[idx-1] = true
		}
		showSet[idx] = true
		if idx < len(conv.Messages)-1 {
			showSet[idx+1] = true
		}
	}

	// stamp notes when the lines about to be added happened, for the header,
	// and adds a row naming each new day after the first; true at a new day.
	var stamps []previewStamp
	lastDay := ""
	lastShown := -1
	lastRole := ""
	nextTool := 0
	start := from
	above := 0    // set by the caller for a part built (lazyPreview), kept by a resume
	if from > 0 { // tool calls before message from belong to the part above
		nextTool = sort.Search(len(conv.Tools), func(i int) bool { return conv.Tools[i].At >= from })
	}
	var heads []peerHead
	if st != nil { // st is used once (cachedPreview replaces it), so appends may fill its spare room
		stamps, lastDay, lastShown, lastRole, nextTool, start = st.stamps, st.lastDay, st.lastShown, st.lastRole, st.tools, st.next
		msgLines, heads = st.patchHeads(conv.PeerNotes)
	}
	// Folded steps (steps.go): never in a search, which unfolds every turn
	// it matches in, as it shows only matches and their context anyway.
	fold := conv.FoldSteps && query == ""
	var plan transcript.FoldPlan
	if fold {
		plan = transcript.PlanFolds(conv, start, nextTool, to)
	}
	// snap is the state where the last stretch, still open, begins: a build
	// carries on from there, since what that stretch hides changes as it grows.
	var snap *previewResume
	takeSnap := func(i int) {
		if fold && i == plan.OpenAt {
			snap = &previewResume{lines: slices.Clone(msgLines), stamps: slices.Clone(stamps), heads: slices.Clone(heads),
				lastShown: lastShown, next: i, tools: nextTool, lastRole: lastRole, lastDay: lastDay}
		}
	}
	stamp := func(ts string) bool {
		when := transcript.FormatTimestamp(ts)
		if when == "" {
			return false
		}
		stamps = append(stamps, previewStamp{len(msgLines), when})
		day, _, _ := strings.Cut(when, " ")
		if day == "" || day == lastDay {
			return false
		}
		if lastDay != "" {
			msgLines = append(msgLines, "\033[90m  "+humanWhen(day, "Mon 2 Jan")+"\033[0m", "")
		}
		lastDay = day
		return true
	}
	// folded draws the fold line before the item at place, if one goes
	// there, and says whether the item is hidden.
	folded := func(place int, ts string) bool {
		if !fold {
			return false
		}
		if mk, ok := plan.Marks[place]; ok {
			stamp(ts)
			msgLines = append(msgLines, foldLine(mk, width), "")
			lastRole = ""
		}
		return plan.Hide[place]
	}

	// Display messages with gaps. Tool calls and turn ends sit between them,
	// except in a search, which is the matches and their context.
	drawTools := func(upTo int) {
		for query == "" && nextTool < len(conv.Tools) && conv.Tools[nextTool].At <= upTo {
			t := conv.Tools[nextTool]
			if transcript.AskCall(conv, t) { // drawn only once answered, as Claude Code does
				nextTool++
				continue
			}
			if folded(upTo+nextTool, t.Ts) {
				nextTool++
				continue
			}
			stamp(t.Ts)
			if t.Took > 0 {
				msgLines = append(msgLines, turnEnd(conv, t), "")
			} else {
				msgLines = append(msgLines, renderToolIn(conv, t, width)...)
				msgLines = append(msgLines, "")
			}
			lastRole = ""
			nextTool++
		}
	}
	for i := start; i < to; i++ {
		takeSnap(i)
		if !shown(i) {
			continue
		}
		if lastShown >= 0 && i > lastShown+1 {
			lastRole = ""
		}

		if lastShown >= 0 && i > lastShown+1 {
			skipped := i - lastShown - 1
			msgLines = append(msgLines, fmt.Sprintf("\033[90m  ... %d messages ...\033[0m", skipped))
			msgLines = append(msgLines, "")
		} else if lastShown == -1 && i > 0 {
			msgLines = append(msgLines, fmt.Sprintf("\033[90m  ... %d earlier messages\033[0m", i))
			msgLines = append(msgLines, "")
		}

		drawTools(i)
		msg := conv.Messages[i]
		if folded(i+nextTool, msg.Ts) {
			lastShown = i
			continue
		}
		msg.Text = transcript.CleanText(msg.Text)
		if msg.Role == "user" || msg.Role == transcript.RoleCompact {
			// Received messages and compaction summaries: the artifact notice
			// is for the model, not a person reading the preview.
			msg.Text = transcript.StripArtifactNotice(msg.Text)
		}
		newDay := stamp(msg.Ts)
		marker := " " // ▶ marks a search match; hitLinesIn looks for it
		if matchSet[i] {
			marker = "▶"
		}
		if blocks := transcript.TeammateBlocks(msg.Text); blocks != nil && msg.Role == "user" {
			// Messages from teammate agents: each under its own "From" header,
			// JSON status reports unpacked; bare status pings are one dim line.
			for _, b := range blocks {
				if b.Body == "" {
					line := transcript.Truncate("▸ "+b.From+" · "+b.Note, max(width-2, 20))
					msgLines = append(append(msgLines, dimNote(marker, highlight(line, query), width)...), "")
					continue
				}
				head := fmt.Sprintf("\033[36m%s From %s\033[0m", marker, b.From)
				if b.Note != "" {
					head += " \033[90m· " + highlight(b.Note, query) + "\033[0m"
				}
				msgLines = append(msgLines, head)
				msgLines = append(msgLines, bodyLines(b.Body, query, width)...)
				msgLines = append(msgLines, "")
			}
			lastShown, lastRole = i, ""
			continue
		}
		if msg.Role == "sent" {
			// A message this session sent another (SendMessage): to whom, and
			// whether it shows in their transcript (peerLabels).
			h := peerHead{idx: i, line: len(msgLines), sent: true, fallback: transcript.ShortAddr(msg.To), note: transcript.CleanText(msg.Note), drawn: conv.PeerNotes[i]}
			heads = append(heads, h)
			msgLines = append(msgLines, h.text(marker, conv.PeerNotes[i], query))
			msgLines = append(msgLines, bodyLines(msg.Text, query, width)...)
			msgLines = append(msgLines, "")
			lastShown, lastRole = i, ""
			continue
		}
		if from, body, ok := transcript.PeerParts(msg.Text); ok && msg.Role == "user" {
			// A message sent from another session or ccs, not typed here; a
			// peer note names the sending session as listed, found by its copy.
			h := peerHead{idx: i, line: len(msgLines), fallback: from, drawn: conv.PeerNotes[i]}
			heads = append(heads, h)
			msgLines = append(msgLines, h.text(marker, conv.PeerNotes[i], query))
			msgLines = append(msgLines, bodyLines(body, query, width)...)
			msgLines = append(msgLines, "")
			lastShown, lastRole = i, ""
			continue
		}
		// note draws one dim note; consecutive notes stack without blank lines.
		note := func(line string) {
			if lastRole == "harness" && lastShown == i-1 {
				msgLines = msgLines[:len(msgLines)-1]
				if !newDay && len(stamps) > 0 && msg.Ts != "" {
					stamps[len(stamps)-1].line--
				}
			}
			msgLines = append(append(msgLines, dimNote(marker, line, width)...), "")
			lastShown, lastRole = i, "harness"
		}
		if ev, ok := transcript.ChannelParts(msg.Text); ok && msg.Role == "channel" {
			// Pushed in by a channel plugin (PR events, Slack): one dim line
			// as Claude Code draws it, its body shown only if a search hit it.
			line := ev.Line()
			if width > 0 {
				line = transcript.Truncate(line, width-2)
			}
			line = highlight(line, query)
			if ev.Link != "" {
				line = hyperlink(ev.Link, line)
			}
			note(line)
			if ev.Detail != "" && containsFold(ev.Detail, query) {
				msgLines = append(msgLines[:len(msgLines)-1], bodyLines(ev.Detail, query, width)...)
				msgLines = append(msgLines, "")
				lastRole = ""
			}
			continue
		}
		if msg.Role == transcript.RoleCompact {
			// A compaction's summary: nobody typed it, so one dim line as a
			// harness note, its body shown only if a search hit it.
			line := transcript.CompactNote
			if width > 0 {
				line = transcript.Truncate(line, width-2)
			}
			note(highlight(line, query))
			if query != "" && containsFold(msg.Text, query) {
				msgLines = append(msgLines[:len(msgLines)-1], bodyLines(msg.Text, query, width)...)
				msgLines = append(msgLines, "")
				lastRole = ""
			}
			continue
		}
		if run, ok := transcript.ShellParts(msg.Text); ok && msg.Role == "user" {
			if run.Cmd == "" && lastRole == "shell" && lastShown == i-1 { // its output, right under it
				msgLines = msgLines[:len(msgLines)-1]
				if !newDay && len(stamps) > 0 && msg.Ts != "" {
					stamps[len(stamps)-1].line--
				}
			}
			if run.Cmd != "" {
				msgLines = append(msgLines, shellCommand(run.Cmd, query, marker, width)...)
				marker = " "
			}
			if run.Ran {
				id := -1
				if fold {
					id = i + nextTool // its place, as a fold of steps has: this is an anchor, so no stretch starts here
				}
				msgLines = append(msgLines, shellOutput(run, query, marker, width, id, conv.OpenSteps[id])...)
			}
			msgLines = append(msgLines, "")
			lastShown, lastRole = i, "shell"
			continue
		}
		if tag, summary, ok := transcript.HarnessNote(msg.Text); ok && msg.Role == "user" {
			// Injected by the harness (task notifications, reminders, command
			// output): one dim line, so the real conversation stays readable.
			line := "▸ " + tag
			if summary != "" {
				line += " · " + summary
			}
			if width > 0 {
				line = transcript.Truncate(line, width-2) // truncate squeezes spaces, so add the indent after
			}
			note(highlight(line, query))
			continue
		}
		mark := "●"
		if msg.Role == "user" {
			mark = "❯"
			msg.Text = transcript.StripImageNote(msg.Text)
		}
		if matchSet[i] {
			mark = "\033[1m▶\033[22m"
		}
		body := markFirst(bodyLines(msg.Text, query, width), mark)
		if msg.Role == "user" {
			body = userRows(body, width)
		}
		lastRole = msg.Role
		msgLines = append(msgLines, body...)
		msgLines = append(msgLines, "")

		lastShown = i
	}
	if to < end { // a part to go above: the calls before message to are the next part's
		return msgLines, stamps, &previewResume{lines: msgLines, stamps: stamps, lastDay: lastDay, id: conv.SessionID, width: width, heads: heads, from: from, next: to}
	}
	takeSnap(end)
	drawTools(len(conv.Messages))

	var next *previewResume
	if query == "" {
		if st != nil {
			from, above = st.from, st.above
		}
		// Kept with their spare room, so the next resume appends rather than
		// copying thousands of lines. What's handed out below is clipped, so
		// the lines added after (the queue, "N more") are a copy the next
		// resume can't write over. A resume replaces the cache's lines as it
		// builds, so st is used once.
		next = &previewResume{lines: msgLines, stamps: stamps, lastShown: lastShown, next: len(conv.Messages),
			tools: nextTool, lastRole: lastRole, lastDay: lastDay, id: conv.SessionID, width: width, heads: heads, from: from, above: above}
		if n := len(conv.Messages); n > 0 {
			next.lastMsg = conv.Messages[n-1]
		}
		if nextTool > 0 {
			next.lastTool = conv.Tools[nextTool-1]
		}
		if snap != nil { // the open stretch is drawn again next time
			snap.id, snap.width, snap.from, snap.above = conv.SessionID, width, from, above
			snap.lastMsg, snap.lastTool = transcript.Message{}, transcript.ToolUse{}
			if snap.next > 0 {
				snap.lastMsg = conv.Messages[snap.next-1]
			}
			if snap.tools > 0 {
				snap.lastTool = conv.Tools[snap.tools-1]
			}
			next = snap
		}
		next.fold = foldSum(conv)
		next.peers = previewPeers(conv, next.next)
	}
	msgLines, stamps = slices.Clip(msgLines), slices.Clip(stamps)
	if lastShown < len(conv.Messages)-1 {
		remaining := len(conv.Messages) - lastShown - 1
		msgLines = append(msgLines, fmt.Sprintf("\033[90m  ... %d more messages\033[0m", remaining))
	}
	if query == "" { // a search is the matches and their context, as for tools
		msgLines = append(msgLines, queuedLines(conv.Queue, width)...)
	}

	return msgLines, stamps, next
}

// dimNote draws a one-line note dim, after marker. It is already cut to
// the pane; in a pane wider than prosePane it wraps there, so a narrower
// measure never costs it words.
func dimNote(marker, line string, width int) []string {
	pieces := []string{line}
	if p := prosePane(width); p < width {
		pieces = strings.Split(ansi.Wrap(line, p-2, ""), "\n")
	}
	if len(pieces) == 1 {
		return []string{"\033[90m" + marker + " " + line + "\033[0m"}
	}
	spaced := softBreaks(line, pieces)
	for i, l := range carryStyles(pieces) {
		pieces[i] = softMark(spaced[i]) + "\033[90m  " + l + "\033[0m"
		if i == 0 {
			pieces[i] = "\033[90m" + marker + " " + l + "\033[0m"
		}
	}
	return pieces
}

// queuedLines draws the messages a busy session has queued and not taken in
// yet, as Claude Code's terminal does under its prompt: each message, then a
// dim "⎿ Queued". Claude Code adds "ctrl+enter to send now", a key only its
// own tab has. Once taken in, a message is an ordinary one above.
func queuedLines(queue []transcript.QueuedMessage, width int) []string {
	var out []string
	for _, q := range queue {
		if from, body, ok := transcript.PeerParts(q.Text); ok && from != ccsSender {
			out = append(out, "\033[36m  From "+from+"\033[0m")
			out = append(out, bodyLines(body, "", width)...)
		} else {
			if ok {
				q.Text = body // typed in ccs: the user's own words
			}
			out = append(out, userRows(markFirst(bodyLines(transcript.StripImageNote(transcript.StripArtifactNotice(q.Text)), "", width), "❯"), width)...)
		}
		out = append(out, "\033[90m  ⎿ Queued\033[0m", "")
	}
	return out
}

// carryStyles makes each wrapped line self-contained: styles and a link still
// open at a line's end are closed there and reopened on the next line, so an
// underline or link never runs on into the rest of the screen.
func carryStyles(lines []string) []string {
	var sgr []string // SGR codes since the last reset
	link := ""       // open OSC 8 target
	for i, l := range lines {
		prefix := strings.Join(sgr, "")
		if link != "" {
			prefix += "\033]8;;" + link + "\033\\"
		}
		for _, seq := range ansiSeq.FindAllString(l, -1) {
			switch {
			case strings.HasPrefix(seq, "\x1b]8;"):
				link = strings.TrimSuffix(seq[strings.Index(seq[4:], ";")+5:], "\x1b\\")
			case seq == "\x1b[0m" || seq == "\x1b[m":
				sgr = sgr[:0]
			default:
				sgr = append(sgr, seq)
			}
		}
		suffix := ""
		if link != "" {
			suffix = "\033]8;;\033\\"
		}
		if len(sgr) > 0 {
			suffix += "\033[0m"
		}
		lines[i] = prefix + l + suffix
	}
	return lines
}

func (c *previewCache) resetIndexes() {
	c.prompts, c.promptsOK = nil, false
	c.hits, c.hitsOK = nil, false
}

// hitsIn shares the index across redraws and jumps, including empty results.
func (c *previewCache) hitsIn(lines []string) []int {
	if c == nil || len(lines) == 0 || len(c.lines) != len(lines) || &c.lines[0] != &lines[0] {
		return hitLinesIn(lines)
	}
	if !c.hitsOK {
		c.hits, c.hitsOK = hitLinesIn(lines), true
	}
	return c.hits
}

// hitLinesIn returns the preview line indexes of search matches: the lines
// buildPreviewLines marks with ▶ (headers and one-line notes, never body text,
// which is always indented).
func hitLinesIn(lines []string) []int {
	var hits []int
	for i, l := range lines {
		if strings.HasPrefix(skipLeadingANSI(l), "▶") {
			hits = append(hits, i)
		}
	}
	return hits
}

// skipLeadingANSI is l after the escape codes it starts with. Each build
// checks every preview line, so it looks only at the start, never the whole
// line.
func skipLeadingANSI(l string) string {
	for strings.HasPrefix(l, "\x1b") {
		loc := ansiSeq.FindStringIndex(l)
		if loc == nil || loc[0] != 0 {
			break
		}
		l = l[loc[1]:]
	}
	return l
}

func (m model) hitLines() []int { return m.preview.hitsIn(m.previewLines()) }

// currentHit is which of hits (their lines) ^] and ^\ step from, with lines
// [start, end) on screen: the one last stepped to or sought, or, scrolled
// out of view, the first in view. -1 when none is in view.
func (m model) currentHit(hits []int, start, end int) int {
	inView := func(i int) bool { return i >= 0 && i < len(hits) && hits[i] >= start && hits[i] < end }
	if inView(m.hitCur) {
		return m.hitCur
	}
	if i := sort.SearchInts(hits, start); inView(i) {
		return i
	}
	return -1
}

// jumpHit steps to the next (or previous) search hit, wrapping round at
// either end, and scrolls it to the top unless it's on screen already.
func (m *model) jumpHit(next bool) {
	if len(m.filtered) == 0 || !m.hasFreeWords() {
		return
	}
	lines := m.previewLines()
	hits := m.preview.hitsIn(lines)
	if len(hits) == 0 {
		return
	}
	rows := m.previewMessageRows(m.filtered[m.cursor].conv)
	start, end := scrollWindow(len(lines), rows, m.previewScroll)
	to := m.currentHit(hits, start, end)
	switch {
	case to >= 0 && next:
		to++
	case to >= 0:
		to--
	case next:
		to = sort.SearchInts(hits, end)
	default:
		to = sort.SearchInts(hits, start) - 1
	}
	m.hitCur = (to + len(hits)) % len(hits)
	if m.chosenHits == nil {
		m.chosenHits = make(map[string]int)
		m.chosenQuery = m.freeQuery()
	}
	m.chosenHits[m.selectedSession()] = m.hitCur
	if h := hits[m.hitCur]; h < start || h >= end {
		m.previewScroll = min(max(len(lines)-rows-h, 0), m.maxPreviewScroll())
	}
}

// previewRenderHeight is the height View gives renderPreview.
func (m model) previewRenderHeight() int {
	_, _, previewTop := m.listLayout()
	return m.paneEnd() - previewTop - m.chatRows()
}

type linkErrMsg struct{ err error }

func openLinkCmd(u string) tea.Cmd {
	return func() tea.Msg {
		if name, ok := strings.CutPrefix(u, sessionLink); ok { // here in the list, not through the system's link app
			return sessionLinkMsg{name}
		}
		if err := openURL(u); err != nil {
			return linkErrMsg{err}
		}
		return nil
	}
}

// linkItem is one row of the ^O popup: its address and text, or for a PR
// (no text) the child session it's listed under, from (childPRs). Rows with
// a section come after those without, under a dim heading naming it,
// drawn once before the first row of each section shown; within one, rows of
// a group (a list's items or the PRs from one child) come under a heading of
// their own naming it and counting its groupN items.
type linkItem struct {
	docID                    string
	disabled                 bool
	disclosure               bool
	url, text, from, section string
	group                    string           // the child's name, "(closed)" after it when it isn't running
	groupN                   int              // how many the child has
	item                     *listDetail      // a list tab's item, drawn in full while open or highlighted; nil on a link tab
	dec                      *decisions.Entry // a decision (dectab.go)
}

// visibleLinks lists the links in the preview as drawn now, top to bottom,
// each once, with the text it's shown as. A link hyperlink() split word by
// word, or wrapped across lines, is joined back into one.
func (m model) visibleLinks() []linkItem {
	if len(m.filtered) == 0 {
		return nil
	}
	var out []linkItem
	seen := map[string]bool{}
	cur, gap, last := "", "", "" // open link, plain text since last closed, last closed link
	var text strings.Builder
	finish := func() {
		if last != "" && !seen[last] && !strings.HasPrefix(last, foldScheme) { // a fold line is no link to open
			seen[last] = true
			out = append(out, linkItem{url: last, text: strings.TrimSpace(text.String())})
		}
		last, gap = "", ""
		text.Reset()
	}
	for _, line := range strings.Split(m.renderPreview(m.filtered[m.cursor], m.previewRenderHeight()), "\n") {
		if cur == "" {
			gap += " "
		}
		pos := 0
		plain := func(t string) {
			if cur != "" {
				text.WriteString(t)
			} else if last != "" {
				gap += t
			}
		}
		for _, loc := range ansiSeq.FindAllStringIndex(line, -1) {
			plain(line[pos:loc[0]])
			if seq := line[loc[0]:loc[1]]; strings.HasPrefix(seq, "\x1b]8;") {
				url := strings.TrimSuffix(seq[strings.Index(seq[4:], ";")+5:], "\x1b\\")
				switch {
				case url == "" && cur != "":
					last, cur, gap = cur, "", ""
				case url != "" && url == last && strings.TrimSpace(gap) == "":
					text.WriteString(" ") // the next word of the same link
					cur, last = url, ""
				case url != "":
					finish()
					cur = url
				}
			}
			pos = loc[1]
		}
		plain(line[pos:])
	}
	if cur != "" {
		last = cur
	}
	finish()
	return out
}

// linkText is what the ^O popup's filter matches of l besides its address:
// its text as shown, or for a PR everything its row stands for
// (prSearchText), from its status now, so a lookup that lands while the
// popup is open counts.
func (m model) linkText(l linkItem) string {
	if l.text == "" {
		return m.prSearchText(l)
	}
	return l.text
}

// linksShown is the ^O popup's links matching what's typed in it, by the
// search's word rule over the text as shown, the group it's under, the
// address and a list item's notes and completion details, drawn or not.
func (m model) linksShown() []linkItem {
	if m.linksTab == tabDecisions {
		out, _ := m.tabShown(m.links, m.linksInput.Value())
		return out
	}
	terms := strings.Fields(strings.ToLower(m.linksInput.Value()))
	if len(terms) == 0 {
		if isListTab(m.linksTab) && m.listPop != nil {
			return m.popupListRows(m.listViewKey(), true)
		}
		return m.tabItems()
	}
	var out []linkItem
	for _, l := range m.tabItems() {
		notes := ""
		if l.item != nil {
			item := l.item.item
			notes = item.Notes
			if !item.Open() {
				notes += " " + item.DoneBy + " " + item.CancelReason
			}
		}
		if transcript.QueryMatches(strings.ToLower(l.group+" "+ansi.Strip(m.linkText(l))+" "+l.url+" "+notes), "", terms) {
			out = append(out, l)
		}
	}
	return out
}

// tabItems is the shown tab's rows before filtering: a link tab's, taken
// when the popup opened, or a list's, read afresh (listTabRows) so a list
// tool call from any session shows while the popup is open.
func (m model) tabItems() []linkItem {
	if isListTab(m.linksTab) {
		if p := m.listPop; p != nil {
			return m.listTabRows(m.listViewKey())
		}
		return nil
	}
	return m.links
}

// linksLayout is the ^O popup as drawn: its text width, the screen rows the
// list has, the rows shown, the cursor (into shown) and the part of disp in
// view (start, end). disp is the list's screen rows: i >= 0 is shown[i],
// -(k+1) the heading heads[k]. A list tab's open items, and its
// highlighted one, are drawn in full (expandItem), as is a PR whose details
// are shown, and full[i] is shown[i]'s lines (nil for a one-line row), one disp
// row each from first[i] on, and linkLine[i] the one its link is on (-1 for
// none). at is first[cur].
// linksPopup draws from it and the mouse hit-tests against it, so they never
// disagree.
type linksLayout struct {
	width, rows, cur, start, end int
	shown                        []linkItem
	disp                         []int
	heads                        []string
	full                         [][]string
	first, linkLine              []int
	at                           int
	pad                          int // blank rows under the list, on a list tab whose items have notes
}

// dispRows is shown's screen rows, and the first of each: each row, taking
// as many as it has lines in full, with its section's heading before the
// first row of each section, then its group's before the first of each
// group, and a blank one before the finished row; a decision's are decLead's.
// heads is those headings as
// drawn. They start at the left edge, the rows under them two columns in.
func dispRows(shown []linkItem, full [][]string) (disp, first []int, heads []string) {
	disp, first = make([]int, 0, len(shown)), make([]int, len(shown))
	head := func(s string) {
		heads = append(heads, s)
		disp = append(disp, -len(heads))
	}
	for i, l := range shown {
		var prev linkItem
		if i > 0 {
			prev = shown[i-1]
		}
		if l.dec != nil {
			if i > 0 && l.group == prev.group && sameDay(l.dec.At, prev.dec.At) { // most: only the gap
				head("")
				first[i] = len(disp)
				for range full[i] {
					disp = append(disp, i)
				}
				continue
			}
			group, day := "", ""
			if i > 0 && l.group == prev.group {
				day = decDay(prev.dec.Decision)
			} else if l.group != "" {
				group = groupHeading(l)
			}
			for _, h := range decLead(decDay(l.dec.Decision), day, group, i == 0) {
				head(h)
			}
			first[i] = len(disp)
			for range full[i] {
				disp = append(disp, i)
			}
			continue
		}
		if l.disclosure && i > 0 {
			head("")
		}
		if l.section != "" && l.section != prev.section {
			head("\033[90m─ " + l.section + " ─")
		}
		if l.group != "" && (l.group != prev.group || l.section != prev.section) {
			head(groupHeading(l))
		}
		first[i] = len(disp)
		for range max(len(full[i]), 1) {
			disp = append(disp, i)
		}
	}
	return disp, first, heads
}

// groupHeading is the heading over l's group: the session's name in the lists'
// colour, then dim whether it's closed and how many open items it has. The
// session's own group (from is "") is its name alone.
func groupHeading(l linkItem) string {
	name := cmp.Or(l.from, l.group)
	return fmt.Sprintf("\033[%sm%s\033[90m%s · %d", todoColour, name, strings.TrimPrefix(l.group, name), l.groupN)
}

// lines is how many screen rows shown[i] takes.
func (l linksLayout) lines(i int) int {
	if i >= len(l.full) {
		return 1
	}
	return max(len(l.full[i]), 1)
}

// curLines is how many screen rows the highlighted row takes.
func (l linksLayout) curLines() int { return l.lines(l.cur) }

// overflows: the highlighted item is taller than the list's rows, so it
// scrolls within itself (linksSub).
func (l linksLayout) overflows() bool { return l.curLines() > l.rows }

// The ^O popup's content starts linksPadTop rows and linksPadLeft columns in
// from its corner (border and padding); in the content, the tabs are row
// linksTabRow, a link tab's filter box row linksFilterRow and its list
// starts at row linksListRow.
const (
	linksPadTop    = 1
	linksPadLeft   = 3
	linksTabRow    = 0
	linksFilterRow = 1
	linksListRow   = 3
)

// linksMaxWidth is the popup's widest text: past it a wrapped item's lines
// get hard to follow back to the left edge.
const linksMaxWidth = 120

// linksView works out linksLayout: the view starts at linksTop, moved only
// as far as it takes to keep the cursor in it.
func (m model) linksView() linksLayout {
	rows := max(m.height-9, 3) // a row clear above and below, the border, the tabs, filter and hints, a blank row either side of the list
	if readOnlyTab(m.linksTab) {
		rows = max(rows-1, 3) // listChangeHint, decisionTabFoot's note, or the PR actions' line (prActLine)
	}
	l := linksLayout{width: min(max(m.width-8, 30), linksMaxWidth), rows: rows} // border and padding, a column clear either side
	l.shown = m.linksShown()
	l.cur = min(max(m.linksCursor, 0), max(len(l.shown)-1, 0))
	l.full, l.linkLine = make([][]string, len(l.shown)), make([]int, len(l.shown))
	var words []string
	if m.linksTab == tabDecisions {
		words = decisions.ParseQuery(m.linksInput.Value()).Words()
	}
	more, moreCur := 0, 0 // lines notes add: the most any item's would, and the highlighted one's
	for i, it := range l.shown {
		if it.item != nil && !it.item.showNotes && it.item.item.Open() && it.item.item.Notes != "" && m.listPop != nil {
			n := m.listPop.openItemLines(it.item, l.width).more
			more = max(more, n)
			if i == l.cur {
				moreCur = n
			}
		}
		l.linkLine[i] = -1
		switch {
		case it.dec != nil && i == l.cur:
			l.full[i], l.linkLine[i] = m.decisionFull(it.dec.Decision, m.decRec.rows(it.dec.Decision, l.width), l.width, words)
		case it.dec != nil: // only its height: the ones in view are drawn below
			r := m.decRec.rows(it.dec.Decision, l.width)
			l.full[i] = blankRows(len(r.subject) + len(r.answer))
		case it.item != nil && i == l.cur:
			l.full[i], l.linkLine[i] = expandItem(it.item, l.width, true)
		case it.item != nil && it.item.item.Open():
			e := itemLines{}
			if m.listPop == nil {
				e.lines, e.link = expandItem(it.item, l.width, false)
			} else {
				e = m.listPop.openItemLines(it.item, l.width)
			}
			l.full[i], l.linkLine[i] = e.lines, e.link

		}
	}
	l.disp, l.first, l.heads = dispRows(l.shown, l.full)
	if l.cur < len(l.first) {
		l.at = l.first[l.cur]
	}
	last := l.at + l.curLines() - 1
	l.start = min(max(m.linksTop, 0), max(len(l.disp)-l.rows, 0))
	switch {
	case l.overflows(): // as far into it as linksSub has read
		l.start = l.at + min(max(m.linksSub, 0), l.curLines()-l.rows)
	case l.at < l.start:
		l.start = l.withHeadings(m.linksTab)
	case last >= l.start+l.rows: // every line of it in view
		l.start = last - l.rows + 1
	}
	l.end = min(l.start+l.rows, len(l.disp))
	for r, last := l.start, -1; r < l.end; r++ {
		if i := l.disp[r]; i >= 0 && i != last && i != l.cur && l.shown[i].dec != nil {
			d := l.shown[i].dec.Decision
			l.full[i], last = decisionRows(d, m.decRec.rows(d, l.width), words), i
		}
	}
	// As tall whichever item is highlighted, so the popup, centred on the
	// screen, doesn't move as notes come and go under the cursor.
	l.pad = max(min(len(l.disp)-moreCur+more, l.rows)-(l.end-l.start), 0)
	return l
}

// blankRows is n empty rows, shared, for a decision not drawn.
func blankRows(n int) []string {
	if n > len(noRows) {
		return make([]string, n)
	}
	return noRows[:n:n]
}

var noRows [8]string

// withHeadings includes the selected item's headings where they fit,
// leaving the gap above a new decision group off the top edge.
func (l linksLayout) withHeadings(tab string) int {
	start := l.at
	for start > 0 && l.disp[start-1] < 0 && l.at-start+l.curLines() < l.rows {
		start--
	}
	if tab == tabDecisions && start > 0 && start < l.at && l.heads[-l.disp[start]-1] == "" {
		start++
	}
	return start
}

// moveLinks moves the ^O popup's cursor by n, the view following it. A
// highlighted item taller than the list scrolls within itself a row at a
// time first (n of ±1: the arrows and the wheel), so all of it can be read.
func (m *model) moveLinks(n int) {
	m.linksNavigating = true
	if l := m.linksView(); l.overflows() && (n == 1 || n == -1) {
		sub := min(max(m.linksSub, 0), l.curLines()-l.rows)
		if sub+n >= 0 && sub+n <= l.curLines()-l.rows {
			m.linksSub = sub + n
			m.linksTop = m.linksView().start
			return
		}
	}
	m.linksCursor = min(max(m.linksCursor+n, 0), max(len(m.linksShown())-1, 0))
	m.linksSub = 0
	m.linksTop = m.linksView().start
}

// pageLinks moves the ^O popup a screenful down (dir 1) or up (-1).
// Read-only rows can expand on selection. Continue at the edge of what
// was actually visible rather than measuring from the cursor.
func (m *model) pageLinks(dir int) {
	l := m.linksView()
	if !readOnlyTab(m.linksTab) || len(l.shown) == 0 {
		m.moveLinks(dir * l.rows)
		return
	}
	m.linksNavigating = true
	if most := l.curLines() - l.rows; most > 0 {
		sub := min(max(m.linksSub, 0), most)
		if to := min(max(sub+dir*l.rows, 0), most); to != sub {
			m.linksSub = to
			m.linksTop = m.linksView().start
			return
		}
	}
	i := l.cur + dir
	if i < 0 || i >= len(l.shown) {
		return // keep the last page of a tall final item in view
	}
	if dir > 0 {
		for i+1 < len(l.shown) && l.first[i+1] <= l.end {
			i++
		}
	} else {
		for i > 0 && l.first[i-1]+l.lines(i-1) >= l.start {
			i--
		}
	}
	// Reflow once to account for the previous notes collapsing and the
	// new ones opening. Page up enters a tall item at its last line.
	m.linksCursor, m.linksSub = i, 0
	next := m.linksView()
	if dir > 0 {
		m.linksTop = min(next.withHeadings(m.linksTab), max(len(next.disp)-next.rows, 0))
	} else {
		m.linksSub = max(next.curLines()-next.rows, 0)
		m.linksTop = max(next.at+next.curLines()-next.rows, 0)
	}
}

// scrollLinksTo puts the ^O popup's view at screen row start, taking the
// cursor with it only as far as it takes to keep it in view: to the nearest
// row wholly in view, else the one with most of its lines there.
func (m *model) scrollLinksTo(start int) {
	defer m.holdRow(m.linksCursor, func() linksLayout {
		l := m.linksView()
		l.start = min(max(start, 0), max(len(l.disp)-l.rows, 0))
		return l
	}())
	l := m.linksView()
	l.start = min(max(start, 0), max(len(l.disp)-l.rows, 0))
	l.end = min(l.start+l.rows, len(l.disp))
	m.linksTop = l.start
	curEnd := l.at + l.curLines()
	fills := l.at <= l.start && curEnd >= l.end
	if l.overflows() && l.end > l.at && l.start < curEnd && (fills || !readOnlyTab(m.linksTab)) { // still on the long item: read it from there
		m.linksSub = min(max(l.start-l.at, 0), l.curLines()-l.rows)
		return
	}
	if l.at >= l.start && curEnd <= l.end {
		return
	}
	m.linksSub = 0
	whole, most, seen := -1, -1, 0
	for i := range l.shown {
		in := min(l.first[i]+l.lines(i), l.end) - max(l.first[i], l.start)
		if in <= 0 || i == l.cur {
			continue
		}
		if in == l.lines(i) && (whole < 0 || l.at >= l.end) { // the first, or coming up from below the last
			whole = i
		}
		if in > seen {
			most, seen = i, in
		}
	}
	switch {
	case whole >= 0:
		m.linksCursor = whole
	case most >= 0:
		m.linksCursor = most
		m.linksSub = min(max(l.start-l.first[most], 0), max(l.lines(most)-l.rows, 0))
	}
	m.linksTop = m.linksView().start
}

// holdRow, after the cursor moved from was by the mouse, keeps the row it is
// on now where before drew it, as far as the list's ends allow: a list
// item's notes are drawn only while it's highlighted, so the ones that went
// from above it would otherwise pull the row from under the pointer.
func (m *model) holdRow(was int, before linksLayout) {
	i := m.linksCursor
	if !readOnlyTab(m.linksTab) || i == was || i >= len(before.first) {
		return
	}
	at := before.first[i] - before.start
	if at < 0 {
		return
	}
	m.linksTop = max(m.linksView().at-at, 0)
	m.linksTop = m.linksView().start
}

// openLinkAt moves the ^O popup's cursor to row i as Enter does and returns
// its address to be opened, the popup staying open for the next. A list's
// rows are read only: the cursor moves and nothing opens.
func (m *model) openLinkAt(i int) string {
	shown := m.linksShown()
	if i < 0 || i >= len(shown) {
		return ""
	}
	if i != m.linksCursor {
		m.linksSub = 0
	}
	defer m.holdRow(m.linksCursor, m.linksView())
	m.linksCursor = i
	m.linksTop = m.linksView().start
	if readOnlyTab(m.linksTab) {
		return ""
	}
	return shown[i].url
}

// linksMouse is the mouse in the ^O popup, a shortcut for its keys: a
// click on a tab shows it as Tab does, the wheel moves the cursor a row a
// notch as ↑/↓ do, a click on a row does what Enter does (a link opens, a
// list's row only takes the cursor, but its link line opens the link), a
// click on the scrollbar scrolls there, a click in the filter box puts its
// cursor there, and a click outside the popup closes it. Positions come from
// the box as drawn and overlayOrigin, where overlayCentre puts it.
func (m model) linksMouse(msg tea.MouseMsg) model {
	if msg.Action != tea.MouseActionPress {
		return m
	}
	l := m.linksView()
	switch msg.Button {
	case tea.MouseButtonWheelUp: // as the session list's wheel does, the cursor moves first and the view follows it
		m.moveLinks(-1)
		return m
	case tea.MouseButtonWheelDown:
		m.moveLinks(1)
		return m
	case tea.MouseButtonLeft:
	default:
		return m
	}
	box := strings.Split(m.linksPopup(), "\n")
	boxW := 0
	for _, b := range box {
		boxW = max(boxW, ansi.StringWidth(b))
	}
	top, left := overlayOrigin(len(box), boxW, m.width, m.height)
	if msg.Y < top || msg.Y >= top+len(box) || msg.X < left || msg.X >= left+boxW {
		m.closePopup()
		return m
	}
	row, col := msg.Y-top-linksPadTop, msg.X-left-linksPadLeft
	if m.tabs != nil {
		row, col = msg.Y, msg.X
	}
	if r := row - linksListRow; col >= l.width && r >= 0 && r < l.end-l.start && len(l.disp) > l.end-l.start {
		// The scrollbar is the right border; the blank columns before it
		// count too, as it's one column wide.
		span := max(l.end-l.start-1, 1)
		m.scrollLinksTo((r*(len(l.disp)-l.rows) + span/2) / span)
		return m
	}
	if col < 0 || col >= l.width {
		return m // the border or padding
	}
	if row == linksTabRow {
		if t := m.tabAt(col); t != "" && t != m.linksTab {
			stats.Record("tui.popup_tab", stats.Mouse)
			m.switchTab(t)
		}
		return m
	}
	if isListTab(m.linksTab) && m.listPop == nil {
		return m // only why it has no lists
	}
	switch {
	case row == linksFilterRow:
		m.linksNavigating = false
		if p := col - ansi.StringWidth(m.linksInput.Prompt); p >= 0 && ansi.StringWidth(m.linksInput.Value()) < l.width-4-ansi.StringWidth(m.linksInput.Prompt) {
			m.linksInput.SetCursor(p) // the box isn't scrolled sideways, so a column is a character
		}
	case row >= linksListRow && row < linksListRow+l.end-l.start:
		r := row - linksListRow
		d := l.disp[l.start+r]
		if d < 0 {
			return m // a section's heading
		}
		if m.toggleFinished(l.shown, d) {
			return m
		}
		// Arrow keys should continue from the clicked row, even if it
		// was already highlighted while the filter still had focus.
		m.linksNavigating = true
		if m.linksTab == tabDocuments {
			m.documentPending = m.openDocumentRow(d, stats.Mouse)
			return m
		}
		if l.full[d] != nil && l.start+r-l.first[d] == l.linkLine[d] {
			stats.Record("tui.link_open", stats.Mouse)
			if d != l.cur {
				m.openLinkAt(d) // the cursor on it
			}
			m.linkPending = l.shown[d].url // its link, as Enter opens it
			return m
		}
		if d == l.cur && l.full[d] != nil {
			return m
		}
		if !readOnlyTab(m.linksTab) {
			stats.Record("tui.link_open", stats.Mouse)
		}
		if u := m.openLinkAt(d); u != "" {
			m.linkPending = u
		}
	}
	return m
}

// linkTabBody is a tab of the ^O popup under its tab row: a filter box over
// linksShown, the cursor on one row, each section's heading over its first
// row; a list taller than the screen scrolls with the cursor, linksPopup
// drawing its scrollbar on the border. A list's tab draws its open items in full (l.full), ends
// with listHint and offers Enter only for an item with a link.
func (m model) linkTabBody(l linksLayout) string {
	width, shown, cur, start, end := l.width, l.shown, l.cur, l.start, l.end
	list := isListTab(m.linksTab)
	var b strings.Builder
	in := fitBox(m.linksInput, width-4)
	// Blur only the copy so the next edit reaches the focused input.
	if m.linksNavigating {
		in.Blur()
	} else {
		in.Prompt = "\033[1;36m" + in.Prompt + "\033[0m"
	}
	b.WriteString(in.View() + "\n\n")
	for r := start; r < end; r++ {
		var row string
		if d := l.disp[r]; d < 0 {
			row = ansi.Truncate(l.heads[-d-1], width, "…") + "\033[0m"
		} else if l.full[d] != nil {
			row = l.full[d][r-l.first[d]]
		} else {
			it := shown[d]
			text := it.text
			addr := strings.TrimPrefix(strings.TrimPrefix(it.url, "https://"), "http://")
			if p, err := fileLinkPath(it.url); err == nil {
				addr = transcript.CleanText(p) // where enter reveals it, %20 decoded
			}
			row = text
			if plain := ansi.Strip(text); it.docID == "" && !it.disclosure && !list && plain != addr && plain != it.url && !transcript.PRURL.MatchString(it.url) {
				row += " \033[90m" + addr + "\033[39m"
			}
			row = ansi.Truncate(row, width-2, "…")
			if d == cur {
				row = cursorFill("› "+row, width, true)
			} else {
				row = "  " + row
			}
		}
		b.WriteString(row + "\033[0m\n")
	}
	switch {
	case len(shown) > 0:
	case list && m.listsStale && len(m.tabItems()) == 0:
		b.WriteString("\033[33mLists unavailable\033[0m\n")
	case list && len(m.tabItems()) == 0:
		b.WriteString("\033[90mnothing on it yet\033[0m\n")
	case list, m.linksTab == tabDecisions:
		b.WriteString("\033[90mnothing matches\033[0m\n")
	default:
		b.WriteString("\033[90mno links match\033[0m\n")
	}
	if list {
		b.WriteString(strings.Repeat("\n", l.pad))
		hint := listChangeHint
		if m.listsStale {
			hint = "Lists stale · links disabled"
			if len(m.tabItems()) == 0 {
				hint = "Retrying automatically"
			}
		} else if cur < len(shown) {
			hint = listHint(shown[cur])
		}
		b.WriteString("\n\033[90m" + ansi.Truncate(hint, width, "…") + "\033[0m\n")
		if cur < len(shown) && shown[cur].disclosure {
			b.WriteString(m.popHints("↑↓", "move", keyEnter, "toggle finished"))
		} else if cur < len(shown) && shown[cur].url != "" {
			b.WriteString(m.popHints("↑↓", "move", keyEnter, "open its link"))
		} else {
			b.WriteString(m.popHints("↑↓", "move"))
		}
		return b.String()
	}
	if m.linksTab == tabDecisions {
		return b.String() + m.decisionTabFoot(l)
	}
	if m.linksTab == tabDocuments && (cur >= len(shown) || shown[cur].disabled) {
		return b.String() + "\n" + m.popHints("↑↓", "move")
	}
	b.WriteString("\n" + m.popHints("↑↓", "move", keyEnter, "open"))
	return b.String()
}

// openURL opens a clicked link: a web address in the browser, a file:// one
// only revealed in Finder (the file selected, never opened), since a link in a
// transcript could name an app or a script that opening would run.
var openURL = func(u string) error {
	if strings.HasPrefix(u, "file://") {
		path, err := fileLinkPath(u)
		if err != nil {
			return err
		}
		return revealFile(path)
	}
	if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
		return fmt.Errorf("not a web address: %s", transcript.Truncate(u, 40))
	}
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	return proc.StartReaped(exec.Command(opener, u))
}

// fileLinkPath is the local path a file:// link names, %20 and the like
// decoded; a link to another host, or not to an absolute path, is refused.
func fileLinkPath(u string) (string, error) {
	p, err := neturl.Parse(u)
	if err != nil || p.Scheme != "file" || (p.Host != "" && p.Host != "localhost") || !filepath.IsAbs(p.Path) {
		return "", fmt.Errorf("not a local file: %s", transcript.Truncate(u, 40))
	}
	return filepath.Clean(p.Path), nil
}

// revealFile shows path in the file manager without opening it: Finder's
// open -R on macOS; elsewhere the freedesktop FileManager1 ShowItems call
// (Nautilus, Dolphin, Nemo, Thunar…), which selects it, else xdg-open on the
// folder that holds it. Never the file itself. Runs off the UI goroutine
// (openLinkCmd). Stubbed in tests.
var revealFile = func(path string) error {
	if runtime.GOOS == "darwin" {
		return proc.StartReaped(exec.Command("open", "-R", path))
	}
	if _, err := proc.RunBounded(3*time.Second, nil, "dbus-send", showItemsArgs(path)...); err == nil {
		return nil
	}
	return proc.StartReaped(exec.Command("xdg-open", filepath.Dir(path)))
}

// showItemsArgs is dbus-send's arguments for FileManager1.ShowItems on path.
// dbus-send splits an array at commas, so they are escaped in the URI too.
func showItemsArgs(path string) []string {
	uri := strings.ReplaceAll((&neturl.URL{Scheme: "file", Path: path}).String(), ",", "%2C")
	return []string{"--session", "--print-reply", "--dest=org.freedesktop.FileManager1", "--type=method_call",
		"/org/freedesktop/FileManager1", "org.freedesktop.FileManager1.ShowItems", "array:string:" + uri, "string:"}
}

// linkAt returns the OSC 8 link under screen column x of a rendered line, or "".
func linkAt(line string, x int) string {
	col, url := 0, ""
	for i := 0; i < len(line); {
		if line[i] == 0x1b {
			if loc := ansiSeq.FindStringIndex(line[i:]); loc != nil && loc[0] == 0 {
				seq := line[i : i+loc[1]]
				if strings.HasPrefix(seq, "\x1b]8;") {
					url = strings.TrimSuffix(seq[strings.Index(seq[4:], ";")+5:], "\x1b\\")
				}
				i += loc[1]
				continue
			}
		}
		r, size := utf8.DecodeRuneInString(line[i:])
		w := ansi.StringWidth(string(r))
		if x >= col && x < col+w {
			return url
		}
		col += w
		i += size
	}
	return ""
}

// humanWhen is a stamp's date ("2026-09-29 21:45", or the date alone) laid out
// as format, with the year when it isn't this one.
func humanWhen(when, format string) string {
	layout := "2006-01-02 15:04"
	if len(when) == len("2006-01-02") {
		layout = "2006-01-02"
	}
	t, err := time.ParseInLocation(layout, when, time.Local)
	if err != nil {
		return when
	}
	if t.Year() != time.Now().Year() {
		month := "2 Jan"
		if strings.Contains(format, "2 January") {
			month = "2 January"
		}
		format = strings.Replace(format, month, month+" 2006", 1)
	}
	return t.Format(format)
}

// formatTook is a length of time as Claude Code's terminal says it: 42s, 1m 4s, 1h 5m.
func formatTook(d time.Duration) string {
	return transcript.FormatDuration(d)
}

// turnEnd is the dim line after a finished turn: how long it took and when it
// ended, as Claude Code's terminal says it worked for.
func turnEnd(conv transcript.Conversation, t transcript.ToolUse) string {
	glyph, _ := transcript.AgentGlyph(conv)
	took := formatTook(t.Took)
	if _, clock, ok := strings.Cut(transcript.FormatTimestamp(t.Ts), " "); ok {
		took += " · " + clock
	}
	return "\033[90m  " + glyph + " " + took + "\033[0m"
}

// whenWidth is the room the header's date and time take, with their margin.
const whenWidth = len("Wed 28 Oct 21:51") + 2

// markFirst puts mark in the two-column indent of a message's first line, as
// Claude Code's terminal does, without the blank lines around it.
func markFirst(lines []string, mark string) []string {
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	for i, l := range lines {
		if strings.TrimSpace(l) == "" {
			lines[i] = ""
		}
	}
	if len(lines) > 0 {
		lines[0] = mark + " " + strings.TrimPrefix(lines[0], "  ")
	}
	return lines
}

// userBg is the row behind what the user typed, dark grey as in Claude Code's
// terminal. It sets the text colour too, so it reads on a light theme as well.
const userBg = "\033[48;5;237;38;5;252m"

// userRows paints the user's lines full width. Every code that ends a style
// inside them ends the background too, so it's set again after each.
func userRows(lines []string, width int) []string {
	for i, l := range lines {
		l, mark := splitMark(l)
		l = strings.ReplaceAll(l, "\033[0m", "\033[0m"+userBg)
		l = strings.ReplaceAll(l, "\033[49;39m", "\033[49;39m"+userBg)
		l = strings.ReplaceAll(l, "\033[39m", "\033[39m"+userBg)
		pad := strings.Repeat(" ", max(width-ansi.StringWidth(l), 0))
		lines[i] = userBg + l + pad + "\033[0m"
		if mark != 0 {
			lines[i] = string(rune(mark)) + lines[i]
		}
	}
	return lines
}

// renderTool draws a tool call as Claude Code's terminal does: "● Bash(cmd)",
// a command's lines kept as they are and indented under it.
func renderTool(t transcript.ToolUse, width int) []string {
	return unmarkAll(toolLines(t, width))
}

// toolLines is renderTool with soft-wrap marks, for the preview.
func toolLines(t transcript.ToolUse, width int) []string {
	return indentedToolLines(t, width, "")
}

func indentedToolLines(t transcript.ToolUse, width int, pad string) []string {
	width -= len(pad)
	text := t.Name
	if arg := transcript.CleanText(t.Arg); arg != "" {
		text += "(" + strings.ReplaceAll(arg, "\t", "    ") + ")"
	}
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if width <= 12 && pad == "" {
			out = append(out, pad+"  "+line)
			continue
		}
		pieces := strings.Split(ansi.Wrap(line, max(1, width-3), ""), "\n")
		spaced := softBreaks(line, pieces)
		for j, w := range pieces {
			if j > 0 {
				out = append(out, softMark(spaced[j])+pad+"  "+strings.TrimLeft(w, " "))
				continue
			}
			out = append(out, pad+"  "+w)
		}
	}
	if rest, ok := strings.CutPrefix(out[0], pad+"  "+t.Name); ok {
		out[0] = pad + "● \033[1m" + t.Name + "\033[22m" + rest
	} else { // a name too long for the line, wrapped
		out[0] = pad + "● " + strings.TrimPrefix(out[0], pad+"  ")
	}
	if t.Failed {
		out[len(out)-1] += " \033[31m· failed\033[39m"
	}
	return out
}

// renderToolIn draws a tool call of conv: an AskUserQuestion's answer as
// Claude Code's terminal shows it, anything else through renderTool. The
// call itself draws nothing (transcript.AskCall), as in Claude Code, where the menu
// leaves no trace until it's answered.
func renderToolIn(conv transcript.Conversation, t transcript.ToolUse, width int) []string {
	if t.Ask > 0 && t.Ask <= len(conv.Asks) {
		if !t.Answer {
			return nil
		}
		switch conv.Kind {
		case transcript.KindAgy:
			return renderAskAnswerBy(conv.Asks[t.Ask-1], "agy", width)
		case transcript.KindCodex:
			return renderAskAnswerBy(conv.Asks[t.Ask-1], "Codex", width)
		}
		return renderAskAnswer(conv.Asks[t.Ask-1], width)
	}
	// Align with the count in "  ▾ N steps" even before a fold exists.
	return indentedToolLines(t, width, "    ")
}

// wrapUnder wraps text to width under indent, every line indented, each line
// in style (an SGR such as "\033[90m", or "").
func wrapUnder(text, indent, style string, width int) []string {
	return wrapHanging(text, indent, indent, style, width)
}

// wrapHanging wraps text to width: its first line after first, the rest
// under indent (a hanging indent when first is as wide), each line in style.
func wrapHanging(text, first, indent, style string, width int) []string {
	w := max(width-ansi.StringWidth(indent)-1, 10)
	var out []string
	for _, line := range strings.Split(expandTabs(transcript.CleanText(text)), "\n") {
		pieces := strings.Split(ansi.Wrap(line, w, ""), "\n")
		spaced := softBreaks(line, pieces)
		for j, l := range pieces {
			mark := ""
			if j > 0 {
				l, mark = strings.TrimLeft(l, " "), softMark(spaced[j])
			}
			if style != "" {
				l = style + l + "\033[0m"
			}
			lead := indent
			if len(out) == 0 {
				lead = first
			}
			out = append(out, mark+lead+l)
		}
	}
	return out
}

// askDim is the grey Claude Code draws an answered menu's bullet and lines in.
const askDim = "\033[90m"

// renderAskAnswer draws an AskUserQuestion's outcome as Claude Code's
// terminal does, where its result arrived:
//
//	● Answered Claude's questions:
//	  ⎿  · question → answer
//	     · question → answer
//	  ⎿  Allowed by PermissionRequest hook
//
// the ⎿ lines dim, each question wrapped under its text. Several choices
// read as Claude Code joins them (", "), your own text as written, and
// notes follow the answer. A declined menu is "Declined to answer Claude's
// questions:" with each question's options; a result without the answers
// (a pruned transcript) shows its text.
func renderAskAnswer(a transcript.Ask, width int) []string {
	return renderAskAnswerBy(a, "Claude", width)
}

// renderAskAnswerBy is renderAskAnswer for who asked: Claude, or agy, whose
// ask_question ccs keeps as an Ask too. One answered from ccs through its
// hook says so, as a Claude one allowed by the hook does.
func renderAskAnswerBy(a transcript.Ask, who string, width int) []string {
	width = prosePane(width)
	title, lines := transcript.AskAnswerText(a, who)
	hook := a.HookAllowed || a.InCCS // AskAnswerText's last line says so
	out := []string{askDim + "●\033[0m " + title}
	for i, l := range lines {
		first := "     "
		if i == 0 || (hook && i == len(lines)-1) {
			first = "  ⎿  "
		}
		indent := "     "
		if strings.HasPrefix(l, "· ") {
			indent = "       " // under the text, past "· "
		}
		out = append(out, wrapHanging(l, askDim+first+"\033[0m", indent, askDim, width)...)
	}
	return out
}

// maxPreviewScroll is the furthest the preview of the current selection can
// scroll - one line short of the rendered message-line count.
// It stops when the last line reaches the bottom of the preview, not the top,
// so scrolling never runs into empty space.
func (m model) maxPreviewScroll() int {
	if len(m.filtered) == 0 {
		return 0
	}
	return max(0, len(m.previewLines())-m.previewMessageRows(m.filtered[m.cursor].conv))
}

// previewMessageRows is how many message lines fit below the preview's fixed
// header, matching what View gives renderPreview.
func (m model) previewMessageRows(conv transcript.Conversation) int {
	_, _, previewTop := m.listLayout()
	return max(m.paneEnd()-previewTop-m.chatRows()-len(m.previewHeader(conv, m.freeQuery())), 1)
}

// previewHeader is the preview's fixed header (always visible above the
// scrolling messages). Its first line is always the one-line summary, the same text in the same
// place whether the details are shown or not. With the details hidden, the
// open PRs follow it (at most collapsedPRLines); showing them (^X F, or a
// click on that line) adds the detail rows beneath it, indented under its
// glyph, the PRs last. The summary already says the session's name, size and
// message count, so a detail row has them only when the summary had no room
// (beside the time, which renderPreview puts in).
func (m model) previewHeader(conv transcript.Conversation, query string) []string {
	return m.previewHeaderUsage(conv, query, m.sessionUsage(conv))
}
func (m model) previewHeaderUsage(conv transcript.Conversation, query string, usage usageLabels) []string {
	first, _, _ := m.headerSummaryCut(conv, query, "", usage.short)
	header := []string{first}
	width := m.paneWidth() - len(detailIndent)
	if why := m.noPaneWhy(conv); why != "" {
		header = append(header, detailIndent+"\033[90m"+ansi.Truncate("Can't show the live session: "+why, width, "…")+"\033[0m")
	}
	var rows []string
	if m.headerCollapsed {
		rows = m.prLines(conv, width, m.collapsedPRLines(), false)
	} else {
		_, nameCut, noSize := m.headerSummaryCut(conv, query, strings.Repeat("0", whenWidth), usage.short)
		if nameCut {
			rows = append(rows, "\033[1;33mName:\033[0m    "+highlight(ansi.Truncate(transcript.GetTopic(conv), max(width-9, 12), "…"), query))
		}
		rows = append(rows, "\033[1;33mProject:\033[0m "+highlight(conv.Cwd, query))
		rows = append(rows, "\033[1;33mSession:\033[0m "+highlight(conv.SessionID, query))
		if others := m.copies(conv.SessionID); len(others) > 0 {
			rows = append(rows, "\033[1;31mCopies:\033[0m "+mcp.CopiesText(m.livePIDs[conv.SessionID], others))
		}
		if conv.Kind != transcript.KindSubagent && !isCloudRow(conv) && !onDefaultLogin(conv) { // a subagent runs on its session's; the default login's goes without saying
			rows = append(rows, "\033[1;33mAccount:\033[0m "+accountOf(conv).String())
		}
		if cache := m.sessionCache(&conv); !cache.At.IsZero() {
			now := frameNow().Local()
			until, cold := cache.Expiry(now)
			ttl := "1h"
			if cache.Short > 0 {
				ttl = "5m"
			}
			until = until.Local()
			layout := "15:04"
			if until.Year() != now.Year() {
				layout = "Mon 2 Jan 2006 15:04"
			} else if until.YearDay() != now.YearDay() {
				layout = "Mon 2 Jan 15:04"
			}
			clock := until.Format(layout)
			detail := "warm until " + clock + " (" + ttl + ")"
			if cold > 0 {
				detail = "cold since " + clock + " · next message reloads about " + transcript.FormatTokens(cold)
			}
			rows = append(rows, "\033[1;33mCache:\033[0m   "+detail)
		}
		if u := usage.details; u != "" {
			rows = append(rows, "\033[1;33mUsage:\033[0m   "+u)
		}
		rows = append(rows, m.sessionStats(conv)...)
		if noSize {
			rows = append(rows, fmt.Sprintf("\033[1;33mSize:\033[0m    %s · %d msgs", transcript.FormatBytes(conv.Size), len(conv.Messages)))
		}
		rows = append(rows, artifactLines(conv, width)...)
		rows = append(rows, m.taskLines(conv, width)...)
		rows = append(rows, m.subagentLines(conv, width)...)
		rows = append(rows, m.todoLines(conv, width)...)
		rows = append(rows, m.prLines(conv, width, github.MaxPRLines, true)...) // last, so the PRs end the header
	}
	for _, r := range rows {
		header = append(header, detailIndent+r)
	}
	return append(header, "")
}

// collapsedPRLines is how many open PRs the hidden-details header lists:
// collapsedPRMax, fewer on a short screen (one per collapsedPRRows rows the
// preview has), so the PRs never push the transcript off it.
func (m model) collapsedPRLines() int {
	_, _, previewTop := m.listLayout()
	return max(1, min(collapsedPRMax, (m.paneEnd()-previewTop)/collapsedPRRows))
}

const collapsedPRMax, collapsedPRRows = 3, 8

// detailIndent puts the detail rows under the summary's text, past its glyph.
const detailIndent = "  "

// The summary line's disclosure glyph and hint: ▸ and "details" while the
// details are hidden, ▾ and "hide details" while shown, so the line says what
// clicking it or ^X F does.
const (
	foldedGlyph, openGlyph = "▸", "▾"
	foldedHint, openHint   = "^X F details", "^X F hide details"
)

// headerSummary is the header's first line: the session's name and where it
// is, then what the full header would make you look for: an API error, its
// model and context, its PRs, running tasks and subagents, and its size; then
// the ^X F hint and, given one, when at the right edge. It's the same in both
// states but for its glyph and hint, which are sized for the longer hint, so
// nothing else on the line moves when the details open or close. It fits
// paneWidth()-1; a narrow pane drops the hint first, then usage, cold, size and the
// model, so the name is the last thing cut before the other facts (under 40
// columns the time goes too), never the glyph.
func (m *model) headerSummary(conv transcript.Conversation, query, when string) string {
	line, _, _ := m.headerSummaryCut(conv, query, when, m.sessionUsage(conv).short)
	return line
}

// headerSummaryCut is headerSummary, and whether the name was cut or the
// size left out: the details then have them.
func (m *model) headerSummaryCut(conv transcript.Conversation, query, when, usage string) (line string, nameCut, noSize bool) {
	parts := []string{highlight(transcript.Truncate(filepath.Base(conv.Cwd), 24), query)}
	if conv.Kind != "" { // codex, or a Claude subagent
		glyph, colour := transcript.AgentGlyph(conv)
		parts = append(parts, "\033["+colour+"m"+glyph+"\033[0m "+conv.Kind)
	}
	pauseIndex := -1
	now := frameNow()
	if m.usagePaused(&conv, now) {
		pauseIndex = len(parts)
		parts = append(parts, "\033["+amber+"m"+transcript.UsagePauseText(conv.UsageReset, now)+"\033[0m")
	} else if conv.LastError != "" {
		parts = append(parts, "\033[1;31m! "+conv.LastError+"\033[0m")
	}
	if d := m.unanswered(conv); d > 0 {
		parts = append(parts, "\033[1;31m! "+mcp.UnansweredText(d)+"\033[0m")
	} else if conv.LastError == "" && m.isStuck(conv) { // hung
		parts = append(parts, "\033[1;31m! "+m.stuckShort(conv)+"\033[0m")
	}
	if _, ok := m.starting[conv.SessionID]; ok {
		parts = append(parts, "\033["+amber+"m"+startingText+"\033[0m")
	}
	if isLaunchRow(conv) {
		parts = append(parts, "\033["+amber+"m"+m.launchText(conv)+"\033[0m")
	}
	if n := len(m.copies(conv.SessionID)); n > 0 {
		parts = append(parts, "\033[1;31m"+copiesShort(n)+"\033[0m")
	}
	shortModel := transcript.ShortModel(conv)
	if shortModel != "" {
		parts = append(parts, shortModel)
	}
	if conv.ContextTokens > 0 {
		window := conv.WindowSize()
		code, _ := transcript.CtxColour(conv.ContextTokens, window)
		parts = append(parts, fmt.Sprintf("\033[%sm%d%%\033[0m ctx", code, conv.ContextTokens*100/window))
	}
	if usage != "" {
		parts = append(parts, usage)
	}
	coldLabel := ""
	if _, cold := m.sessionCache(&conv).Expiry(frameNow()); cold >= coldSummaryTokens {
		coldLabel = "\033[" + amber + "mcold\033[0m"
		parts = append(parts, coldLabel)
	}
	if cell := strings.TrimSpace(m.prCell(conv, true)); ansi.Strip(cell) != "" {
		parts = append(parts, "PRs "+cell)
	}
	if n := len(m.runningTasks(conv)); n > 0 {
		parts = append(parts, fmt.Sprintf("\033[%sm⧗%d\033[0m", transcript.TaskColour, n))
	}
	if n := m.runningSubagents(conv); n > 0 {
		parts = append(parts, fmt.Sprintf("\033[%sm◆%d\033[0m", transcript.SubagentColour, n))
	}
	if cell := m.todoCell(conv, true); cell != "" {
		parts = append(parts, cell)
	}
	size := fmt.Sprintf("%s · %d msgs", transcript.FormatBytes(conv.Size), len(conv.Messages))
	parts = append(parts, size)
	const sep = " \033[90m·\033[0m "
	glyph, hint := foldedGlyph, foldedHint
	if !m.headerCollapsed {
		glyph, hint = openGlyph, openHint
	}
	width := max(m.paneWidth()-1, 20)
	whenRoom := 0
	if when != "" && width-2-whenWidth >= 20 {
		whenRoom = whenWidth
	} else {
		when = "" // too narrow for it beside the facts
	}
	name := transcript.GetTopic(conv)
	longest := transcript.Truncate(name, 40)
	// fit lays out the topic and facts in what's left beside the glyph ("▸ "),
	// the time and extra columns: the topic gets what the facts leave, so a
	// long one can't push the counts off the line. ok says nothing was cut.
	fit := func(extra int) (body string, ok bool) {
		rest := strings.Join(parts, sep)
		room := width - 2 - whenRoom - extra
		topic := transcript.Truncate(name, min(max(room-ansi.StringWidth(sep+rest), 12), 40))
		nameCut = topic != name
		body = highlight(topic, query) + sep + rest
		return ansi.Truncate(body, max(room, 1), "…") + "\033[0m", topic == longest && ansi.StringWidth(body) <= room
	}
	// The hint takes the room of the longer one ("  ^X F hide details") in
	// both states, and only where the facts fit beside it: on a narrow pane it
	// gives way before the facts are cut. The choice
	// doesn't depend on the state, so the line never shifts when it changes.
	body, showHint := fit(2 + len(openHint))
	if !showHint {
		var ok bool
		body, ok = fit(0)
		if !ok && pauseIndex >= 0 {
			parts[pauseIndex] = "\033[" + amber + "m" + shortPause(conv.UsageReset, now) + "\033[0m"
			body, ok = fit(0)
		}
		for _, spare := range []string{usage, coldLabel, size, shortModel} { // in the details
			if i := slices.Index(parts, spare); !ok && i >= 0 {
				parts = slices.Delete(parts, i, i+1)
				noSize = noSize || spare == size
				body, ok = fit(0)
			}
		}
	}
	line = "\033[90m" + glyph + "\033[0m " + body
	if showHint {
		line += "  \033[90m" + hint + "\033[0m"
	}
	if when == "" {
		return line, nameCut, noSize
	}
	return line + strings.Repeat(" ", max(width-ansi.StringWidth(line)-len(when), 1)) + "\033[90m" + when + "\033[0m", nameCut, noSize
}

// toggleHeader shows or hides the detail rows under the summary line.
func (m *model) toggleHeader() {
	m.headerCollapsed = !m.headerCollapsed
	saveSettings(m.settings())
	m.previewScroll = max(0, min(m.previewScroll, m.maxPreviewScroll())) // more rows can mean less to scroll
}

func (m model) renderPreview(item listItem, height int) string {
	query := m.freeQuery()
	conv := item.conv

	usage := m.sessionUsage(conv)
	header := m.previewHeaderUsage(conv, query, usage)

	msgLines := m.previewLines() // memoised; item is always the selected conversation
	if isNewRow(conv) {
		header = append(header, "  \033[90mno message yet\033[0m")
	} else if len(msgLines) == 0 && m.previewPending(conv) {
		header = append(header, fmt.Sprintf("  \033[90mdrawing %d messages…\033[0m", len(conv.Messages)))
	}

	// Apply scroll to messages only (header stays fixed). Clamp locally for this
	// render; the persisted m.previewScroll is bounded in Update via
	// maxPreviewScroll (this method has a value receiver, so a write here would
	// be discarded).
	msgHeight := height - len(header)
	if msgHeight < 1 {
		msgHeight = 1
	}
	start, end, sticky := m.previewWindow(msgLines, msgHeight)
	visibleMsgLines := msgLines[start:end]

	// The header's first line says when the top visible message happened.
	if when := m.preview.stampAt(start); when != "" && len(visibleMsgLines) > 0 {
		header[0], _, _ = m.headerSummaryCut(conv, query, humanWhen(when, "Mon 2 Jan 15:04"), usage.short)
	}

	// While searching, where the view is among this conversation's hits.
	var hits []int
	if query != "" { // every frame: skip the scan when there can be no hits
		hits = m.preview.hitsIn(msgLines)
	}
	onHit := -1 // the current one's line
	if len(hits) > 0 {
		at := plural(len(hits), "hit") + ", none in view"
		if i := m.currentHit(hits, start, end); i >= 0 {
			at, onHit = fmt.Sprintf("hit %d/%d", i+1, len(hits)), hits[i]
		}
		header[len(header)-1] += "  \033[90m" + at + " · ^] next ^\\ prev\033[0m"
	}

	visibleMsgLines = slices.Clone(visibleMsgLines) // the cache's lines stay bare
	for i := range visibleMsgLines {
		visibleMsgLines[i], _ = splitMark(visibleMsgLines[i])
		if start+i == onHit { // reversed, so it stands out from the others without colour too
			visibleMsgLines[i] = strings.Replace(visibleMsgLines[i], "▶", "\033[7m▶\033[27m", 1)
		}
		if a, b, ok := m.sel.selCols(start + i); ok && m.sel.part == selMessages {
			visibleMsgLines[i] = highlightLine(visibleMsgLines[i], a, b)
		}
	}
	for i := range header {
		if a, b, ok := m.sel.selCols(i); ok && m.sel.part == selDetails {
			header[i] = highlightLine(header[i], a, b)
		}
	}
	if sticky >= 0 { // the reserved top row: what was asked for the part in view
		row := stickyRow(msgLines, sticky, m.paneWidth()-1)
		if a, b, ok := m.sel.selCols(sticky); ok && m.sel.pinned {
			row = highlightLine(row, a, b)
		}
		visibleMsgLines = append([]string{row}, visibleMsgLines...)
	}
	if n := len(visibleMsgLines); n > 0 && end < len(msgLines) { // scrolled back: the way down
		visibleMsgLines[n-1] = withJumpBar(visibleMsgLines[n-1], m.paneWidth()-1)
	}
	above := m.preview.above(conv) // the part not built yet, so the bar shows the whole
	if top, size, ok := scrollThumb(above+len(msgLines), above+start, len(visibleMsgLines)); ok {
		for i := range visibleMsgLines {
			visibleMsgLines[i] = withBar(visibleMsgLines[i], m.paneWidth(), barCell(i, top, size))
		}
	}

	// Combine header + the rows a short conversation leaves empty + scrolled messages
	allLines := append(header, make([]string, m.previewLead(msgLines, msgHeight))...)
	allLines = append(allLines, visibleMsgLines...)
	return strings.Join(allLines, "\n")
}

// sessionStats is the preview header's model, token and error lines.
func (m *model) sessionStats(conv transcript.Conversation) []string {
	var lines []string
	if conv.Kind != "" {
		glyph, colour := transcript.AgentGlyph(conv)
		lines = append(lines, "\033[1;33mAgent:\033[0m   \033["+colour+"m"+glyph+"\033[0m "+conv.Kind)
	}
	if conv.ActiveModel != "" || conv.ContextTokens > 0 {
		window := conv.WindowSize()
		code, _ := transcript.CtxColour(conv.ContextTokens, window)
		model := conv.ActiveModel
		if model == "" {
			model = "unknown"
		}
		if conv.Model != "" && conv.Model != conv.ActiveModel { // switched with /model since the last reply
			model += " \033[90m(switched; last reply " + conv.Model + ")\033[0m"
		}
		lines = append(lines, fmt.Sprintf("\033[1;33mModel:\033[0m   %s · context \033[%sm%s\033[0m of %s (%d%%)",
			model, code, transcript.FormatTokens(conv.ContextTokens), transcript.FormatTokens(window), conv.ContextTokens*100/window))
	}
	tok := func(n int64) string { // formatTokens leaves 0 blank, for the list
		if n <= 0 {
			return "0"
		}
		return transcript.FormatTokens(int(n))
	}
	if u := conv.Usage; u != (transcript.TokenUsage{}) && conv.Kind == transcript.KindCodex {
		out := tok(u.Output)
		if conv.Reasoning > 0 {
			out += " (reasoning " + tok(conv.Reasoning) + ")"
		}
		cost := fmt.Sprintf(" · ~$%.2f at API prices", conv.Cost)
		switch {
		case conv.Unpriced && conv.Cost > 0:
			cost += " (some usage on a model with no price)"
		case conv.Unpriced:
			cost = " · no price for " + conv.ActiveModel
		}
		lines = append(lines, fmt.Sprintf("\033[1;33mTokens:\033[0m  in %s · out %s · cache read %s · cache write %s%s",
			tok(u.Input), out, tok(u.CacheRead), tok(u.Cache5m), cost))
	} else if u != (transcript.TokenUsage{}) && conv.Kind == transcript.KindAgy {
		lines = append(lines, fmt.Sprintf("\033[1;33mTokens:\033[0m  in %s · out %s · cache read %s",
			tok(u.Input), tok(u.Output), tok(u.CacheRead)))
	} else if u != (transcript.TokenUsage{}) {
		eff := u.Effective()
		lines = append(lines, fmt.Sprintf("\033[1;33mTokens:\033[0m  in %s · out %s · cache read %s · cache write %s · effective %s (~$%.2f at API prices)",
			tok(u.Input), tok(u.Output), tok(u.CacheRead), tok(u.Cache5m+u.Cache1h), tok(int64(eff)), eff*transcript.PricePerMTok/1e6))
	}
	if conv.LastError != "" && !m.usagePaused(&conv, frameNow()) {
		lines = append(lines, fmt.Sprintf("\033[1;33mError:\033[0m   \033[1;31m%s\033[0m %s", conv.LastError, transcript.FormatAgo(conv.LastErrorTs, time.Now())))
	}
	return lines
}

// proseWidth is the most columns ordinary text (replies, what the user typed,
// lists, quotes, headings, notes, the words of a question) takes before it
// wraps, however wide the pane: longer lines are tiring to read. Code,
// drawings, tables and tool calls keep the pane's width.
const proseWidth = 100

// prosePane is the width to lay a message's ordinary text out for in a pane
// width wide: past the two-column indent and the last column, kept free, it
// leaves proseWidth. A narrower pane is unchanged.
func prosePane(width int) int { return min(width, proseWidth+3) }

// maxCodeLines is the longest fenced code block (a diff, a log) shown inline;
// longer ones collapse to a one-line summary unless the search matches inside
// or the block is a drawing (looksLikeDrawing).
const maxCodeLines = 8

// looksLikeDrawing says a fenced block is a diagram or text chart rather than
// code, a diff or a log, so it's shown whole as Claude Code shows it, and its
// lines are cut at the pane's edge rather than wrapped: a mermaid block, or a
// block with no language (or text) at least a third of whose lines are drawn
// (drawnLine).
func looksLikeDrawing(lang string, body []string) bool {
	switch strings.ToLower(firstField(lang)) {
	case "mermaid":
		return true
	case "", "text", "txt", "plain", "plaintext", "ascii":
	default:
		return false
	}
	drawn, lines := 0, 0
	for _, l := range body {
		if strings.TrimSpace(l) == "" {
			continue
		}
		lines++
		if drawnLine(l) {
			drawn++
		}
	}
	return drawn > 0 && drawn*3 >= lines
}

// drawnLine says a line is part of a picture: it has box-drawing, block,
// shape or arrow characters, ASCII box edges or arrows (+--, -->), or nothing
// but ASCII drawing characters (| + - = < > v ^ / \ _ . : * #).
func drawnLine(l string) bool {
	if strings.Contains(l, "+--") || strings.Contains(l, "--+") || strings.Contains(l, "-->") || strings.Contains(l, "<--") {
		return true
	}
	only := true
	for _, r := range l {
		if (r >= 0x2500 && r <= 0x25FF) || (r >= 0x2190 && r <= 0x21FF) {
			return true
		}
		if r != ' ' && !strings.ContainsRune("|+-=<>v^/\\_.:*#", r) {
			only = false
		}
	}
	return only
}

func containsFold(s, query string) bool {
	return messageMatcher(query)(s)
}

func messageMatcher(query string) func(string) bool {
	if p := patternFor(query); p != nil {
		return p.matches
	}
	return func(string) bool { return false }
}

var (
	mdBold   = regexp.MustCompile(`\*\*([^*\n]+?)\*\*`)
	mdCode   = regexp.MustCompile("`([^`\n]+)`")
	mdBullet = regexp.MustCompile(`^(\s*)([-*+]|\d+[.)])\s+`)
	mdHead   = regexp.MustCompile(`^(#{1,6})\s+`)
	// *italic* and _italic_: a marker not touching a word or another marker
	// outside, nor a space inside, so `2 * 3 * 4`, snake_case and a `* item`
	// bullet stay as they are
	mdItalic = regexp.MustCompile(`(^|[^*\w\\])\*([^\s*](?:[^*\n]*[^\s*])?)\*($|[^*\w])`)
	mdUnder  = regexp.MustCompile(`(^|[^_\w\\])_([^\s_](?:[^_\n]*[^\s_])?)_($|[^_\w])`)
	mdStrike = regexp.MustCompile(`~~([^~\n]+?)~~`)
	ansiSeq  = regexp.MustCompile(`\x1b\[[0-9;]*m|\x1b\]8;[^\x1b]*\x1b\\`)
	// a markdown link, or a bare address (trailing punctuation left out),
	// a session's ccs://session/<name> too
	anyLink = regexp.MustCompile(`\[([^\]\n]+)\]\(((?:https?|file)://[^)\s]+|ccs://session/[A-Za-z0-9._-]+)\)|ccs://session/[A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9_-])?|https?://[^\s<>()\[\]"'\x60\x1b]*[^\s<>()\[\]"'\x60\x1b.,;:!?*]`)
)

// renderBody lays out one message for the preview: common markdown rendered
// (bold, inline code, headings, bullets, fenced code), the search query
// highlighted, and every line wrapped to width with a hanging indent so
// nothing runs off the screen. width 0 means don't wrap.
func renderBody(text, query string, width int) []string {
	return unmarkAll(bodyLines(text, query, width))
}

// bodyLines is renderBody with soft-wrap marks, for the preview.
func bodyLines(text, query string, width int) []string {
	// Match the complete source before markdown or wrapping can split
	// a span or introduce false anchors inside a message.
	if p := patternFor(query); p != nil && p.matches(text) {
		if r := []rune(text); len(r) > transcript.MaxMessageRunes {
			text = string(r[:transcript.MaxMessageRunes]) + "…"
		}
		// Reset fully so carryStyles retains only the active match.
		styled := expandTabs(strings.ReplaceAll(p.highlight(text), "\033[49;39m", "\033[0m"))
		lines, marks := strings.Split(styled, "\n"), []string(nil)
		if width > 12 {
			lines, marks = wrapSource(lines, strings.Split(text, "\n"), width)
		}
		lines = carryStyles(lines)
		for i := range lines {
			// Restore the highlight terminator that userRows uses to
			// reapply its background after each match and wrapped line.
			lines[i] = "  " + strings.ReplaceAll(lines[i], "\033[0m", "\033[49;39m")
			if marks != nil {
				lines[i] = marks[i] + lines[i]
			}
		}
		return lines
	} else if p != nil {
		query = ""
	}
	text = expandTabs(text)
	if r := []rune(text); len(r) > transcript.MaxMessageRunes {
		text = string(r[:transcript.MaxMessageRunes]) + fmt.Sprintf("\n… (%d more characters)", len(r)-transcript.MaxMessageRunes)
	}
	const indent = "  "
	var out []string
	inCode := false
	drawing := false       // the open code block is a diagram: cut, never wrapped
	var spans [][]codeSpan // the open code block's colours, nil for one colour
	codeLine := 0          // the next line of the open code block
	var listIndents []int  // the indents of the list items above, for nesting
	lines := strings.Split(text, "\n")
	for li := 0; li < len(lines); li++ {
		line := lines[li]
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inCode = !inCode
			if inCode { // opening fence: collapse a long block (diffs, logs) to one line
				lang := strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
				end := li + 1
				for end < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[end]), "```") {
					end++
				}
				body := lines[li+1 : end]
				drawing = looksLikeDrawing(lang, body)
				spans, codeLine = nil, 0
				if len(body) > maxCodeLines && !drawing && !containsFold(strings.Join(body, "\n"), query) {
					if lang == "" {
						lang = "code"
					}
					out = append(out, indent+fmt.Sprintf("\033[90m▸ %s · %d lines\033[0m", lang, len(body)))
					li, inCode = end, false // skip to the closing fence
				} else if !drawing {
					spans = codeSpans(lang, body)
				}
			}
			continue // the fence itself carries no content
		}
		if !inCode && li+1 < len(lines) && tableStart(trimmed, strings.TrimSpace(lines[li+1])) {
			end := li + 2
			for end < len(lines) && tableRowLike(strings.TrimSpace(lines[end])) {
				end++
			}
			out = append(out, renderTable(lines[li:end], query, width-len(indent), indent)...)
			li = end - 1
			continue
		}
		var styled, hang string
		hangW := 0 // hang's width on screen: a quote's bars carry escape codes
		switch {
		case inCode:
			if codeLine < len(spans) {
				styled = colourCodeLine(spans[codeLine], query)
			} else {
				styled = "\033[36m" + highlightStyled(line, query) + "\033[39m"
			}
			codeLine++
			hang = "  "
			if drawing && width > len(indent)+1 {
				// A diagram keeps its shape: a line too wide is cut at the
				// pane's edge, never wrapped onto the next.
				out = append(out, indent+ansi.Truncate(styled, width-len(indent)-1, "…"))
				continue
			}
		case strings.HasPrefix(trimmed, ">"):
			// A blockquote, as Claude Code draws one: a dim ▎ for each level
			// down the left of every line, wrapped ones too, and the text in
			// italics (its own italics are part of that).
			depth, q := quoteDepth(trimmed)
			hang = strings.Repeat(quoteBar, depth)
			hangW = 2 * depth
			if q == "" {
				out = append(out, indent+strings.TrimSuffix(hang, " "))
				continue
			}
			styled = hang + "\033[3m" + highlightStyled(strings.ReplaceAll(inlineMarkdown(q), "\033[23m", ""), query) + "\033[23m"
		case mdHead.MatchString(trimmed):
			// Claude Code: a top-level heading bold, italic and underlined, the rest bold.
			m := mdHead.FindStringSubmatch(trimmed)
			style := "\033[1m"
			if len(m[1]) == 1 {
				style = "\033[1;3;4m"
			}
			styled = style + highlightStyled(inlineMarkdown(trimmed[len(m[0]):]), query) + "\033[0m"
		default:
			if m := mdBullet.FindStringSubmatch(line); m != nil {
				line, hang = listMarker(line, m, &listIndents)
			} else if trimmed != "" && line[0] != ' ' && line[0] != '\t' {
				listIndents = listIndents[:0] // a paragraph ends the list
			}
			styled = highlightStyled(inlineMarkdown(line), query)
		}
		if hangW == 0 {
			hangW = len(hang)
		}
		if width <= len(indent)+hangW+10 {
			out = append(out, indent+styled)
			continue
		}
		wrapAt := prosePane(width)
		if inCode {
			wrapAt = width
		}
		wrapped := strings.Split(ansi.Wrap(styled, wrapAt-len(indent)-hangW-1, ""), "\n")
		spaced := softBreaks(styled, wrapped)
		for j, w := range carryStyles(wrapped) {
			if j == 0 {
				out = append(out, indent+w)
			} else {
				out = append(out, softMark(spaced[j])+indent+hang+strings.TrimLeft(w, " "))
			}
		}
	}
	return out
}

// wrapSource wraps a message drawn as written (a search match): styled is
// its lines highlighted, text the same lines without codes. Code and tables
// keep the pane's width, the rest prosePane's. marks holds each line's
// soft-wrap mark, "" for a line of its own.
func wrapSource(styled, text []string, width int) (lines, marks []string) {
	inCode, inTable := false, false
	for i, l := range styled {
		t := strings.TrimSpace(text[i])
		fence := strings.HasPrefix(t, "```")
		if fence {
			inCode = !inCode
		}
		inTable = !inCode && (inTable && tableRowLike(t) || i+1 < len(text) && tableStart(t, strings.TrimSpace(text[i+1])))
		w := prosePane(width) - 2
		if inCode || inTable {
			w = width - 2
		}
		pieces := strings.Split(ansi.Wrap(l, w, ""), "\n")
		lines = append(lines, pieces...)
		marks = append(marks, "")
		if len(pieces) > 1 {
			for _, spaced := range softBreaks(l, pieces)[1:] {
				marks = append(marks, softMark(spaced))
			}
		}
	}
	return lines, marks
}

var mdTableSep = regexp.MustCompile(`^\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)*\|?$`)

func isTableRow(s string) bool { return strings.HasPrefix(s, "|") && strings.Count(s, "|") >= 2 }

// tableStart says head and sep (both trimmed) begin a GFM table: a header
// row then its |---| line. Edge pipes are optional (`a | b` over `--- | ---`),
// but then the separator needs a pipe, or a plain `---` under a line of prose
// with a | in it would read as one.
func tableStart(head, sep string) bool {
	if !mdTableSep.MatchString(sep) {
		return false
	}
	if isTableRow(head) {
		return true
	}
	return strings.Contains(head, "|") && strings.Contains(sep, "|")
}

// tableRowLike says a trimmed line carries on a table: any non-blank line
// with a pipe, as GFM reads it.
func tableRowLike(s string) bool { return s != "" && strings.Contains(s, "|") }

// quoteBar is one level of a blockquote's left edge, as Claude Code draws it.
const quoteBar = "\033[2m▎\033[22m "

// quoteDepth reads a blockquote line's `>` markers (`> > x` and `>> x` alike)
// and returns how deep it is and its text.
func quoteDepth(trimmed string) (int, string) {
	depth := 0
	for strings.HasPrefix(trimmed, ">") {
		depth++
		trimmed = strings.TrimLeft(trimmed[1:], " ")
	}
	return depth, trimmed
}

// listMarker draws a list item's marker as Claude Code does: every bullet a
// `-`, and an ordered item one level down lettered (a. b. c.). indents holds
// the indents of the items above it in this list, which tell its level. It
// returns the line and the hang that lines its wrapped text up under the
// item's text.
func listMarker(line string, m []string, indents *[]int) (string, string) {
	ind := len(m[1])
	st := *indents
	for len(st) > 0 && st[len(st)-1] >= ind {
		st = st[:len(st)-1]
	}
	level := len(st)
	*indents = append(st, ind)
	marker := m[2]
	switch {
	case marker == "*" || marker == "+":
		marker = "-"
	case level == 1 && marker[0] >= '0' && marker[0] <= '9':
		if n, err := strconv.Atoi(marker[:len(marker)-1]); err == nil && n >= 1 && n <= 26 {
			marker = string(rune('a'+n-1)) + marker[len(marker)-1:]
		}
	}
	prefix := m[1] + marker + " "
	return prefix + line[len(m[0]):], strings.Repeat(" ", len(prefix))
}

func tableCells(row string) []string {
	row = strings.TrimSpace(row)
	row = strings.TrimSuffix(strings.TrimPrefix(row, "|"), "|")
	cells := strings.Split(row, "|")
	for i, c := range cells {
		cells[i] = strings.TrimSpace(c)
	}
	return cells
}

// renderTable draws a markdown table (header, separator, rows) as aligned
// columns. When it's wider than width, the widest columns wrap in place.
func renderTable(rows []string, query string, width int, indent string) []string {
	var cells [][]string
	for i, r := range rows {
		if i != 1 { // skip the |---| separator
			cells = append(cells, tableCells(r))
		}
	}
	cols := 0
	for _, r := range cells {
		cols = max(cols, len(r))
	}
	widths := make([]int, cols)
	for ri, r := range cells {
		for c, v := range r {
			v = inlineMarkdown(v)
			cells[ri][c] = v
			widths[c] = max(widths[c], ansi.StringWidth(v))
		}
	}
	// ponytail: shrinks the widest column one cell at a time; fine for chat-sized tables.
	if avail := width - 3*(cols-1); width > 0 {
		for sum(widths) > avail {
			w := slices.Index(widths, slices.Max(widths))
			if widths[w] <= 3 {
				break
			}
			widths[w]--
		}
	}
	var out []string
	for ri, r := range cells {
		wrapped := make([][]string, cols)
		height := 1
		for c, v := range r {
			wrapped[c] = []string{v}
			if ansi.StringWidth(v) > widths[c] {
				wrapped[c] = carryStyles(strings.Split(ansi.Wrap(v, widths[c], ""), "\n"))
			}
			height = max(height, len(wrapped[c]))
		}
		parts := make([]string, cols)
		for line := range height {
			for c, lines := range wrapped {
				v := ""
				if line < len(lines) {
					v = lines[line]
				}
				v = highlightStyled(v, query) + strings.Repeat(" ", max(0, widths[c]-ansi.StringWidth(v)))
				if ri == 0 {
					v = "\033[1m" + v + "\033[22m"
				}
				parts[c] = v
			}
			out = append(out, indent+strings.Join(parts, " \033[90m│\033[39m "))
		}
		if ri == 0 {
			seps := make([]string, cols)
			for c := range cols {
				seps[c] = strings.Repeat("─", widths[c])
			}
			out = append(out, indent+"\033[90m"+strings.Join(seps, "─┼─")+"\033[39m")
		}
	}
	return out
}

func sum(xs []int) int {
	t := 0
	for _, x := range xs {
		t += x
	}
	return t
}

// inlineMarkdown renders [links](url), **bold** and `code` spans. Links go
// last: bold or code markers matched across a link would put their codes
// inside its OSC 8 sequence, which terminals read differently (iTerm can show
// the address as text, so the row wraps and the screen scrolls). Until then the
// codes' own [ is hidden (styleOpen), or a link would start at it and take the
// text since then as its own.
func inlineMarkdown(s string) string {
	// Every link matched by anyLink contains ://, even a bare URL.
	// Keep the internal style opener on the full path too.
	if !strings.ContainsAny(s, "`*_~\x1b") && !strings.Contains(s, "://") {
		return s
	}
	return formatInlineMarkdown(s)
}

func formatInlineMarkdown(s string) string {
	const styleOpen = "\033\x02"
	s = mdCode.ReplaceAllString(s, styleOpen+codeSpanColour+"m$1"+styleOpen+"39m")
	s = mdBold.ReplaceAllString(s, styleOpen+"1m$1"+styleOpen+"22m")
	if strings.ContainsAny(s, "*_~") {
		s = emphasis(s, styleOpen)
	}
	// [text](url) -> underlined text, then a web address in grey without
	// https:// (a file:// link shows its text alone, as Claude Code does); a
	// bare address in full, scheme and all. All clickable.
	s = anyLink.ReplaceAllStringFunc(s, func(link string) string {
		m := anyLink.FindStringSubmatch(link)
		text, target := m[1], m[2]
		if target == "" { // a bare address
			text, target = link, link
		}
		url := strings.TrimPrefix(strings.TrimPrefix(target, "https://"), "http://")
		// blue as in Claude Code, and underlined, which says it's a link
		// where a terminal doesn't
		const on, off = "\033[94;4m", "\033[24;39m"
		switch {
		case text == target:
			return on + hyperlink(target, target) + off
		case text == url || strings.HasPrefix(target, "file://") || strings.HasPrefix(target, sessionLink):
			return on + hyperlink(target, text) + off
		}
		return on + hyperlink(target, text) + off + " \033[90m(" + hyperlink(target, url) + ")\033[39m"
	})
	return strings.ReplaceAll(s, styleOpen, "\033[")
}

// codeSpanColour is an inline `code` span's colour, Claude Code's light blue.
const codeSpanColour = "38;5;153"

// emphasis renders *italic*, _italic_ and ~~strikethrough~~ in s, whose code
// spans are already marked with open (inlineMarkdown). Code spans and web
// addresses are left alone, so `a*b*c` and https://x/_y_/ keep their markers.
// Bold went first, so ***x*** is bold and italic.
func emphasis(s, open string) string {
	codeOn, codeOff := open+codeSpanColour+"m", open+"39m"
	var b strings.Builder
	rest := s
	for rest != "" {
		// the next protected run: a code span, else an address
		lo, hi := len(rest), len(rest)
		if i := strings.Index(rest, codeOn); i >= 0 {
			if j := strings.Index(rest[i:], codeOff); j >= 0 {
				lo, hi = i, i+j+len(codeOff)
			}
		}
		if loc := anyLink.FindStringIndex(rest[:lo]); loc != nil {
			lo, hi = loc[0], loc[1]
		}
		b.WriteString(emphasise(rest[:lo], open))
		b.WriteString(rest[lo:hi])
		rest = rest[hi:]
	}
	return b.String()
}

// emphasise renders the emphasis in plain text. A marker's outside character
// is part of its match, so `*a* *b*` takes a second pass to reach *b*.
func emphasise(s, open string) string {
	if !strings.ContainsAny(s, "*_~") {
		return s
	}
	s = mdStrike.ReplaceAllString(s, open+"9m$1"+open+"29m")
	for range 2 {
		s = mdItalic.ReplaceAllString(s, "$1"+open+"3m$2"+open+"23m$3")
		s = mdUnder.ReplaceAllString(s, "$1"+open+"3m$2"+open+"23m$3")
	}
	return s
}

// hyperlink makes text a terminal link to url (OSC 8: iTerm2, kitty, WezTerm,
// Ghostty…; others just show the text). Each word is linked on its own so a
// link wrapped across lines never leaves one open.
func hyperlink(url, text string) string {
	words := strings.Split(text, " ")
	for i, w := range words {
		if w != "" {
			words[i] = "\033]8;;" + url + "\033\\" + w + "\033]8;;\033\\"
		}
	}
	return strings.Join(words, " ")
}

// highlightStyled highlights query in text that already carries ANSI
// styling, matching only within the plain runs between escape codes.
func highlightStyled(s, query string) string {
	if query == "" {
		return s
	}
	var b strings.Builder
	last := 0
	for _, loc := range ansiSeq.FindAllStringIndex(s, -1) {
		b.WriteString(highlight(s[last:loc[0]], query))
		b.WriteString(s[loc[0]:loc[1]])
		last = loc[1]
	}
	b.WriteString(highlight(s[last:], query))
	return b.String()
}

func highlight(text, query string) string {
	if p := patternFor(query); p != nil {
		return p.highlight(text)
	}
	return text
}

func padRight(s string, length int) string {
	if w := ansi.StringWidth(s); w < length { // screen cells, so emoji and CJK count double
		return s + strings.Repeat(" ", length-w)
	}
	return ansi.Truncate(s, max(length, 0), "")
}

// scrollThumb places a scrollbar's thumb on a track of h rows, for h of total
// lines in view from start: its size is the share in view, so a long
// conversation gets a short thumb. ok is false when everything fits.
func scrollThumb(total, start, h int) (top, size int, ok bool) {
	if h <= 0 || total <= h {
		return 0, 0, false
	}
	size = max(h*h/total, 1)
	return min(start*(h-size)/(total-h), h-size), size, true
}

// barCell is row r of a scrollbar whose thumb is size rows from top.
func barCell(r, top, size int) string {
	if r >= top && r < top+size {
		return "\033[37m┃\033[0m"
	}
	return "\033[90m│\033[0m"
}

// borderBar draws a scrollbar on the right border of box, a popup as
// rendered, beside its h rows from row from that show total lines from
// start: the thumb over the border, which is the track in its own colour.
// A box whose lines all fit is unchanged.
func borderBar(box string, from, total, start, h int) string {
	top, size, bar := scrollThumb(total, start, h)
	if !bar {
		return box
	}
	lines := strings.Split(box, "\n")
	for r := from + top; r < min(from+top+size, len(lines)); r++ {
		lines[r] = ansi.Truncate(lines[r], ansi.StringWidth(lines[r])-1, "") + "\033[0m" + barCell(0, 0, 1)
	}
	return strings.Join(lines, "\n")
}

// withBar puts cell in the last of w columns of line.
func withBar(line string, w int, cell string) string {
	line = ansi.Truncate(line, w-1, "")
	return line + "\033[0m" + strings.Repeat(" ", max(w-1-ansi.StringWidth(line), 0)) + cell
}

// artifactLines is the preview header's Artifacts line, width wide: how many
// claude.ai pages the session (or its subagents) published, opened or read,
// and the latest one as a link; ^O lists them all.
func artifactLines(conv transcript.Conversation, width int) []string {
	as := transcript.ArtifactsOf(conv)
	a, ok := transcript.LatestArtifact(as)
	if !ok {
		return nil
	}
	line := "\033[1;33mArtifacts:\033[0m " + hyperlink(a.URL, artifactTitle(a))
	if !a.Published {
		line += " \033[90m· opened\033[0m"
	}
	if more := len(as) - 1; more > 0 {
		line += fmt.Sprintf(" \033[90m· %d more · ^O all\033[0m", more)
	}
	return []string{ansi.Truncate(line, max(width, 20), "…") + "\033[0m"}
}

// artifactLinks is conv's artifacts for the ^O popup, newest first, each by
// its title; one it only opened or read says so.
func artifactLinks(conv transcript.Conversation) []linkItem {
	as := slices.Clone(transcript.ArtifactsOf(conv))
	slices.SortStableFunc(as, func(a, b transcript.Artifact) int { return strings.Compare(b.Ts, a.Ts) })
	var out []linkItem
	for _, a := range as {
		text := "◇ " + artifactTitle(a)
		if !a.Published {
			text += " \033[90m· opened\033[39m"
		}
		out = append(out, linkItem{url: a.URL, text: text})
	}
	return out
}

// artifactTitle is how an artifact is named: its title, else its address.
func artifactTitle(a transcript.Artifact) string {
	if t := strings.TrimSpace(transcript.CleanText(a.Title)); t != "" {
		return t
	}
	return strings.TrimPrefix(a.URL, "https://")
}

// Keep the disclosure selectable. Its gap uses the same non-selectable
// display slot as a section heading, shared by scrolling and hit testing.
func (m model) finishedRow(rows []linkItem, n int) ([]linkItem, bool) {
	tab := m.linkTabs[m.linksTab]
	expanded := tab != nil && tab.finishedOpen
	arrow := "▸"
	if expanded {
		arrow = "▾"
	}
	return append(rows, linkItem{disclosure: true, text: fmt.Sprintf("%s %d finished", arrow, n)}), expanded
}

func (m *model) toggleFinished(rows []linkItem, i int) bool {
	tab := m.linkTabs[m.linksTab]
	if !rows[i].disclosure || tab == nil {
		return false
	}
	tab.finishedOpen = !tab.finishedOpen
	m.linksCursor, m.linksSub, m.linksNavigating = i, 0, true
	m.linksTop = m.linksView().start
	return true
}

const coldSummaryTokens = 50_000

func (m *model) sessionCache(c *transcript.Conversation) transcript.PromptCache {
	if c.Kind != "" || m.chatStatus[c.SessionID].Status == "busy" {
		return transcript.PromptCache{}
	}
	return c.PromptCache
}

// Only a running session can resume when its usage limit resets.
func (m *model) usagePaused(c *transcript.Conversation, now time.Time) bool {
	return m.live[c.SessionID] && c.UsagePaused(now)
}

func shortPause(reset, now time.Time) string {
	if !now.Before(reset) {
		return "paused · awaiting resume"
	}
	layout := "15:04"
	if reset.Local().YearDay() != now.Local().YearDay() {
		layout = "Mon 15:04"
	}
	return "paused · " + reset.Local().Format(layout)
}
