package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/stats"
)

// Review threads on the PR screen: in the diff, each in a frame of its own
// where it belongs, and in the conversation's activity.
//
//   - An unresolved thread is always drawn whole, under its line. A resolved
//     one is a line that says so, until t, Enter or a click opens it.
//   - One with no line in the diff as it is now (outdated, on the whole file,
//     on a line or a file GitHub gives no patch for) is at the top of its
//     file, unresolved ones first, with the code it was written on. A file
//     the diff no longer has gets a header after the others: no thread is
//     left out.
//   - The heading and each file's header count the unresolved ones, and } and
//     { go from one to the next.

// threadIndentMin is the pane width from which a thread in the diff starts
// under the code, clear of the line numbers; a narrower pane has no room.
const threadIndentMin = 80

// prHeadingWide is the pane width from which the diff's heading has room for
// the PR's address as well as its counts, file and hunk.
const prHeadingWide = 110

// threadIndent is where a thread's frame starts in a diff w wide.
func threadIndent(w int) int {
	if w >= threadIndentMin {
		return 12
	}
	return 2
}

// threadPlace is where a thread sits: path:line.
func threadPlace(t github.PRThread) string {
	line := t.Line
	if line == 0 {
		line = t.OriginalLine
	}
	if line == 0 || t.WholeFile {
		return t.Path
	}
	return t.Path + ":" + strconv.Itoa(line)
}

// threadWhere is where in its file a thread is, in words: "on lines 3-5",
// "on removed line 4", "outdated, was on line 12".
func threadWhere(t github.PRThread) string {
	if t.WholeFile {
		return "on the whole file"
	}
	line, start := t.Line, t.StartLine
	if line == 0 {
		line, start = t.OriginalLine, t.OriginalStart
	}
	s := ""
	switch {
	case line == 0:
	case start > 0 && start < line:
		s = fmt.Sprintf("on lines %d-%d", start, line)
	default:
		s = fmt.Sprintf("on line %d", line)
	}
	if s != "" && t.Side == "LEFT" {
		s += " of the old version"
	}
	if t.Outdated || t.Line == 0 {
		return strings.TrimSuffix("outdated, was "+s, ", was ")
	}
	return s
}

// threadOpen says whether a thread is drawn whole.
func (sc *prScreen) threadOpen(t github.PRThread) bool {
	return !t.Resolved || sc.showResolved != sc.threadFlips[t.Key()]
}

// flipThread opens or folds one resolved thread.
func (sc *prScreen) flipThread(key string) {
	if sc.threadFlips == nil {
		sc.threadFlips = map[string]bool{}
	}
	if sc.threadFlips[key] {
		delete(sc.threadFlips, key)
	} else {
		sc.threadFlips[key] = true
	}
}

// flipped is threadFlips as part of a cache's key.
func (sc *prScreen) flipped() string {
	keys := make([]string, 0, len(sc.threadFlips))
	for k := range sc.threadFlips {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return strings.Join(keys, " ")
}

// toggleResolved is t: the resolved thread under the diff's cursor opened or
// folded, else all of them.
func (m *model) toggleResolved() {
	sc := m.prScr
	if m.showingDiff() && sc.pane && m.toggleThreadAt(sc.diffCur) {
		return
	}
	sc.showResolved, sc.threadFlips = !sc.showResolved, nil
}

// toggleThreadAt opens or folds the resolved thread on the diff's row i, the
// cursor on its first line then; false when there is none there.
func (m *model) toggleThreadAt(i int) bool {
	sc := m.prScr
	if !m.showingDiff() {
		return false
	}
	m.diffLines(m.prPaneWidth())
	key := sc.diffCache.threads[i]
	if t, ok := m.threadByKey(key); !ok || !t.Resolved {
		return false
	}
	sc.flipThread(key)
	return true
}

// prThreads is the selected PR's review threads as last read.
func (m model) prThreads() []github.PRThread {
	if st := m.prPages[m.prScr.sel]; st != nil {
		return st.page.Threads
	}
	return nil
}

func (m model) threadByKey(key string) (github.PRThread, bool) {
	ts := m.prThreads()
	if i := slices.IndexFunc(ts, func(t github.PRThread) bool { return t.Key() == key }); key != "" && i >= 0 {
		return ts[i], true
	}
	return github.PRThread{}, false
}

// openThreads is how many threads are unresolved, and whether older ones
// weren't read.
func (m model) openThreads() (n int, more bool) {
	for _, t := range m.prThreads() {
		if !t.Resolved {
			n++
		}
	}
	st := m.prPages[m.prScr.sel]
	return n, st != nil && st.page.MoreThreads > 0
}

// threadsHeading is what the diff's heading says of its threads: how many
// are unresolved, or that they aren't known.
func (m model) threadsHeading() string {
	st := m.prPages[m.prScr.sel]
	switch {
	case st == nil || st.page.URL == "" && st.busy:
		return " \033[90m· reading its threads…\033[0m"
	case st.page.URL == "":
		return " \033[31m· couldn't read its threads\033[0m"
	}
	n, more := m.openThreads()
	switch {
	case n > 0:
		return fmt.Sprintf(" \033[1;33m· %d%s unresolved\033[0m", n, map[bool]string{true: "+"}[more])
	case more:
		return " \033[33m· some threads only on GitHub\033[0m"
	}
	return ""
}

// nextThread is } and {: the diff's next or previous unresolved thread, with
// a few lines of what is over it. From the conversation it opens the diff
// first.
func (m *model) nextThread(forward bool) tea.Cmd {
	sc := m.prScr
	stats.Record("tui.pr_next_thread", stats.Key)
	if !m.showingDiff() {
		cmd := m.showPRView(partDiff)
		sc.diffScroll, sc.diffCur, sc.wantThread = 0, 0, true
		if cmd == nil {
			m.goToWantedThread()
		}
		return cmd
	}
	m.diffLines(m.prPaneWidth())
	stops := sc.diffCache.open
	at := nextStop(stops, sc.diffCur, forward)
	switch {
	case len(stops) == 0:
		m.prActNote, m.prActBad = "no unresolved threads", false
	case at == sc.diffCur:
		m.prActNote, m.prActBad = map[bool]string{true: "no unresolved thread below: { goes back", false: "no unresolved thread above: } goes on"}[forward], false
	default:
		m.goToRow(at)
	}
	return nil
}

// A fetch finishes outside asPage, after the terminal has regained
// its own cursor and width. Apply each request in the reader it came from.
func (m *model) finishThreadJumps() {
	sc := m.prScr
	if sc == nil {
		return
	}
	m.goToWantedThread()
	if sc.web.wantThread {
		*m, _ = m.asPage(sc.web.size, func(page model) (tea.Model, tea.Cmd) {
			page.goToWantedThread()
			return page, nil
		})
	}
}

// goToWantedThread goes to the first unresolved thread once both the files
// and the threads are read, when } or { asked for it from the conversation.
func (m *model) goToWantedThread() {
	sc := m.prScr
	if sc == nil || !sc.wantThread {
		return
	}
	fs, ps := m.prFiles[sc.sel], m.prPages[sc.sel]
	if fs == nil || fs.at.IsZero() || fs.busy || ps == nil || ps.busy || !m.showingDiff() {
		return
	}
	sc.wantThread = false
	m.diffLines(m.prPaneWidth())
	if stops := sc.diffCache.open; len(stops) > 0 {
		m.goToRow(stops[0])
	} else {
		m.prActNote, m.prActBad = "no unresolved threads", false
	}
}

// threadOver is the rows kept in view over a thread } goes to: the code it is
// on.
const threadOver = 5

// goToRow puts the diff's cursor on row at, a few rows of what is over it in
// view.
func (m *model) goToRow(at int) {
	m.prScr.diffCur = at
	m.prScr.diffScroll = max(at-min(threadOver, m.prBodyRows()/3), 0)
}

// commentLines is a thread's comments, each under its author and time, w
// wide after bar; one empty row between two when apart.
func commentLines(t github.PRThread, bar string, w int, apart bool) []string {
	var out []string
	if t.More > 0 {
		out = append(out, bar+fmt.Sprintf("\033[90m%d earlier on GitHub\033[0m", t.More))
	}
	for i, c := range t.Comments {
		if apart && (i > 0 || t.More > 0) {
			out = append(out, strings.TrimRight(bar, " "))
		}
		h := bar + textMark + "\033[1m" + c.Author + "\033[0m"
		if w := rfcWhen(c.At); w != "" {
			h += " \033[90m· " + w + "\033[0m"
		}
		out = append(out, ansi.Truncate(h, ansi.StringWidth(bar)+w, "…")+"\033[0m") // a date from another year is longer
		for _, l := range bodyLines(prBodyText(c.Body), "", max(w-2, 10)) {
			out = append(out, underGutter(bar+"  ", l))
		}
	}
	return out
}

// threadLines is a review thread in the activity, width wide: its place, then
// its comments; a resolved one folded is one line.
func (m model) threadLines(t github.PRThread, width int) []string {
	place := threadPlace(t)
	if t.Outdated {
		place += " · outdated"
	}
	if !m.prScr.threadOpen(t) {
		s := fmt.Sprintf("▸ resolved thread on %s · %s · t shows", place, plural(len(t.Comments)+t.More, "comment"))
		return []string{" \033[90m" + ansi.Truncate(s, width-2, "…") + "\033[0m"}
	}
	s := "thread on " + place
	if t.Resolved {
		s = "resolved " + s
	}
	return append([]string{" \033[33m▾\033[0m \033[33m" + ansi.Truncate(s, width-4, "…") + "\033[0m"},
		commentLines(t, " \033[33m┃\033[0m ", width-4, false)...)
}

// diffThread is a review thread in a diff w wide: a frame that says what it
// is and where, then with code the lines it was written on, then its
// comments; a resolved one folded is one line that starts what was said.
func (m model) diffThread(t github.PRThread, w int, code bool) []string {
	pad := strings.Repeat(" ", threadIndent(w))
	room := max(w-len(pad)-1, 10)
	count := plural(len(t.Comments)+t.More, "comment")
	if !m.prScr.threadOpen(t) {
		s := "▸ resolved · "
		if code {
			s += threadWhere(t) + " · "
		}
		tail := " · " + count + " · " + keyEnter + " opens"
		if len(t.Comments) > 0 {
			said := t.Comments[0].Author
			if body := strings.Join(strings.Fields(prBodyText(t.Comments[0].Body)), " "); body != "" {
				said += ": " + body
			}
			if left := room - ansi.StringWidth(s+tail); left >= 12 {
				s += ansi.Truncate(said, left, "…")
			} else {
				s = strings.TrimSuffix(s, " · ")
			}
		}
		return []string{pad + "\033[90m" + ansi.Truncate(s+tail, room, "…") + "\033[0m"}
	}
	colour, name := "\033[33m", "unresolved"
	if t.Resolved {
		colour, name = "\033[90m", "resolved"
	}
	said := " · " + threadWhere(t) + " · " + count
	if t.Resolved {
		said += " · " + keyEnter + " folds"
	}
	head := ansi.Truncate("\033[1m"+name+"\033[22m"+said, max(room-3, 4), "…")
	out := []string{pad + colour + "┌ " + head + " " + strings.Repeat("─", max(room-3-ansi.StringWidth(head), 0)) + "\033[0m"}
	bar := pad + colour + "│\033[0m "
	if code && t.Hunk != "" {
		out = append(out, hunkLines(t.Hunk, bar, room-2)...)
		out = append(out, strings.TrimRight(bar, " "))
	}
	out = append(out, commentLines(t, bar, room-2, true)...)
	return append(out, pad+colour+"└"+strings.Repeat("─", max(room-1, 0))+"\033[0m")
}

// hunkLines is the code a thread was written on, w wide after bar: each line
// with its number on the side it is from.
func hunkLines(h, bar string, w int) []string {
	raw := strings.Split(h, "\n")
	oldN, newN := hunkStart(raw[0])
	var out []string
	for _, l := range raw[1:] {
		n, colour := newN, "\033[90m"
		switch {
		case strings.HasPrefix(l, "+"):
			colour = "\033[32m"
			newN++
		case strings.HasPrefix(l, "-"):
			n, colour = oldN, "\033[31m"
			oldN++
		case strings.HasPrefix(l, `\`):
			continue
		default:
			oldN++
			newN++
		}
		out = append(out, fmt.Sprintf("%s\033[90m%5d\033[0m %s%s\033[0m", bar, n, colour, ansi.Truncate(expandTabs(l), max(w-6, 4), "…")))
	}
	return out
}

// diffBuild is the diff stream being drawn.
type diffBuild struct {
	*prDiffCache
	m model
	w int
}

func (b *diffBuild) add(lines ...string) { b.lines = append(b.lines, lines...) }

// thread draws t, noting its rows.
func (b *diffBuild) thread(t github.PRThread, code bool) {
	if !t.Resolved {
		b.open = append(b.open, len(b.lines))
	}
	for _, l := range b.m.diffThread(t, b.w, code) {
		b.threads[len(b.lines)] = t.Key()
		b.add(l)
	}
}

// diffLines is the selected PR's diff as one stream, every file in turn as
// GitHub's Files tab draws them, width wide (its last column the
// scrollbar's), with the lines its hunks and its files start on. Kept in
// prScreen.diffCache until anything it's drawn from changes.
func (m model) diffLines(width int) ([]string, []int, []int) {
	sc := m.prScr
	if sc == nil {
		return nil, nil, nil
	}
	if sc.diffCache == nil {
		sc.diffCache = &prDiffCache{}
	}
	st := m.prFiles[sc.sel]
	if st == nil || st.at.IsZero() {
		msg := "reading its files from GitHub…"
		if st != nil && st.err != "" && !st.busy {
			msg = "couldn't read its files: r tries again"
		}
		sc.diffCache = &prDiffCache{lines: []string{" \033[90m" + msg + "\033[0m"}}
		return sc.diffCache.lines, nil, nil
	}
	var page github.PRPage
	if ps := m.prPages[sc.sel]; ps != nil {
		page = ps.page
	}
	place := fmt.Sprint(sc.sel, width, st.at.UnixNano(), len(st.files))
	if sc.remaining {
		place += fmt.Sprint("/remaining/", st.markVersion)
	}
	key := fmt.Sprint(place, "/", st.markVersion, "/", page.Fetched.UnixNano(), page.URL, sc.showResolved, sc.flipped())
	old := sc.diffCache
	if old.key == key {
		return old.lines, old.hunks, old.files
	}
	c := &prDiffCache{key: key, place: place, targets: map[int]diffTarget{}, threads: map[int]string{}}
	b := &diffBuild{prDiffCache: c, m: m, w: width - 1}
	if len(st.files) == 0 {
		b.add(" \033[90mno files changed\033[0m")
	}
	byPath := map[string][]github.PRThread{}
	var paths []string
	for _, t := range page.Threads {
		if byPath[t.Path] == nil {
			paths = append(paths, t.Path)
		}
		byPath[t.Path] = append(byPath[t.Path], t)
	}
	start := func(name, header string) {
		if len(b.lines) > 0 {
			b.add("")
		}
		c.files, c.names = append(c.files, len(b.lines)), append(c.names, name)
		b.add(header)
	}
	for index, f := range st.files {
		threads := byPath[f.Path]
		if f.Previous != "" && f.Previous != f.Path { // written before the rename
			threads = append(threads, byPath[f.Previous]...)
			delete(byPath, f.Previous)
		}
		delete(byPath, f.Path)
		label := ""
		if mark := st.marks[github.ReviewKey(sc.sel, f.Path)]; mark.Patch != "" {
			if mark.Patch == f.ReviewID() {
				if sc.remaining {
					continue
				}
				label = " ✓ reviewed"
			} else {
				label = " changed"
			}
		}
		c.source = append(c.source, index)
		start(f.Path, fileHeader(f, unresolved(threads), width-1, label))
		b.file(f, threads)
	}
	if sc.remaining {
		paths = nil
		if len(b.lines) == 0 {
			b.add(" All files reviewed · V shows all files")
		}
	}
	for _, p := range paths { // files the diff no longer has
		if threads := byPath[p]; len(threads) > 0 {
			start(p, goneHeader(p, unresolved(threads), width-1))
			b.top(threads)
		}
	}
	sc.diffCache = c
	if old.place == place {
		sc.keepDiffPlace(old, c)
	}
	return c.lines, c.hunks, c.files
}

// keepDiffPlace keeps the diff's cursor on what it was on, on the same row of
// the screen, when threads came, went, opened or folded.
func (sc *prScreen) keepDiffPlace(old, c *prDiffCache) {
	if sc.diffCur >= len(old.lines) {
		return
	}
	to := -1
	if key := old.threads[sc.diffCur]; key != "" {
		first := func(c *prDiffCache) int {
			for i := range c.lines {
				if c.threads[i] == key {
					return i
				}
			}
			return -1
		}
		if to = first(c); to >= 0 {
			for i := sc.diffCur - first(old); i > 0 && c.threads[to+1] == key; i-- {
				to++
			}
		}
	}
	if to < 0 { // the same line of the diff: threads are all that changed
		n := 0
		for i := 0; i <= sc.diffCur; i++ {
			if old.threads[i] == "" {
				n++
			}
		}
		for i := 0; i < len(c.lines) && n > 0; i++ {
			if c.threads[i] == "" {
				to = i
				n--
			}
		}
	}
	to = max(to, 0)
	sc.diffScroll = max(sc.diffScroll+to-sc.diffCur, 0)
	sc.diffCur = to
}

// unresolved is how many of threads are.
func unresolved(threads []github.PRThread) int {
	n := 0
	for _, t := range threads {
		if !t.Resolved {
			n++
		}
	}
	return n
}

// fileHeader is a file's row in the diff stream: its status letter, its
// path (and the one it was renamed from), its counts, its unresolved
// threads, then a rule.
func fileHeader(f github.PRFile, open, width int, label string) string {
	letter, colour := prFileStatus(f.Status)
	name := f.Path
	if f.Previous != "" && f.Previous != f.Path {
		name = f.Previous + " → " + f.Path
	}
	return ruledHeader(colour+"\033[1m"+letter+label, name, fmt.Sprintf("\033[32m+%d\033[0m \033[31m−%d\033[0m", f.Additions, f.Deletions), open, width)
}

// goneHeader is fileHeader for a file only its threads are left of.
func goneHeader(path string, open, width int) string {
	return ruledHeader("\033[90m·", path, "\033[90mno longer in the diff\033[0m", open, width)
}

func ruledHeader(mark, name, said string, open, width int) string {
	if open > 0 {
		said += fmt.Sprintf(" \033[1;33m· %d unresolved\033[0m", open)
	}
	name = ansi.Truncate(name, max(width-6-ansi.StringWidth(said)-2, 8), "…")
	s := " " + mark + "\033[0m " + textMark + "\033[1m" + name + "\033[0m" + textMark + " " + said + " "
	return ansi.Truncate(s, width, "…") + "\033[90m" + strings.Repeat("─", max(width-ansi.StringWidth(s), 0)) + "\033[0m"
}

// top draws the threads that have no line in the diff, unresolved ones first,
// each with the code it was written on.
func (b *diffBuild) top(threads []github.PRThread) {
	for _, resolved := range []bool{false, true} {
		for _, t := range threads {
			if t.Resolved == resolved {
				b.thread(t, true)
			}
		}
	}
}

// file draws one file's patch: each line with its old and new line numbers,
// removed lines red, added green, hunk headers cyan, one too long wrapped
// onto rows with no numbers (wrapCode), its review threads under the line
// each is on, those on none at the top. A file with no patch, or one over
// diffMaxLines, is a summary and its threads.
func (b *diffBuild) file(f github.PRFile, threads []github.PRThread) {
	raw := strings.Split(strings.TrimRight(f.Patch, "\n"), "\n")
	summary := ""
	switch {
	case f.Patch == "":
		// Zero line counts also occur for binary changes. The file
		// header already gives the status, paths and counts.
		summary = "no text diff from GitHub · ^X O open PR"
	case len(raw) > diffMaxLines:
		summary = fmt.Sprintf("%d diff lines (+%d −%d): too large to draw here · ^X O opens it on GitHub", len(raw), f.Additions, f.Deletions)
	}
	if summary != "" {
		b.add(" \033[90m" + summary + "\033[0m")
		b.top(threads)
		return
	}
	shown := map[diffTarget]bool{} // the lines the patch has, by side
	walkPatch(raw, func(_ string, oldN, newN int) {
		shown[diffTarget{f.Path, oldN, "LEFT"}] = oldN > 0
		shown[diffTarget{f.Path, newN, "RIGHT"}] = newN > 0
	})
	at := map[diffTarget][]github.PRThread{}
	var top []github.PRThread
	for _, t := range threads {
		on := diffTarget{f.Path, t.Line, "RIGHT"}
		if t.Side == "LEFT" {
			on.side = "LEFT"
		}
		if t.Line > 0 && !t.WholeFile && shown[on] {
			at[on] = append(at[on], t)
		} else {
			top = append(top, t)
		}
	}
	b.top(top)
	num := func(n int) string {
		if n <= 0 {
			return "     "
		}
		return fmt.Sprintf("%5d", n)
	}
	walkPatch(raw, func(l string, oldN, newN int) {
		l = expandTabs(l)
		switch {
		case strings.HasPrefix(l, "@@"):
			b.hunks = append(b.hunks, len(b.lines))
			b.add(" \033[36m" + ansi.Truncate(l, b.w-1, "…") + "\033[0m") // its first column the cursor's
			return
		case oldN == 0 && newN == 0:
			b.add("\033[90m" + strings.Repeat(" ", 12) + ansi.Truncate(l, max(b.w-12, 4), "…") + "\033[0m")
			return
		}
		colour, on := "", diffTarget{f.Path, newN, "RIGHT"} // an unchanged line is commented on as it is now
		switch {
		case oldN == 0:
			colour = "\033[32m"
		case newN == 0:
			colour, on = "\033[31m", diffTarget{f.Path, oldN, "LEFT"}
		}
		nums := num(oldN) + " " + num(newN)
		for i, r := range wrapCode(l, max(b.w-12, 4)) {
			mark := ""
			if i > 0 {
				nums, mark = strings.Repeat(" ", 11), string(rune(softCut))
			}
			b.targets[len(b.lines)] = on // each of its rows is that line, to comment on
			sign := r[:min(len(r), 1)]
			b.add(mark + gutter("\033[90m"+nums+"\033[0m "+colour+sign, r[len(sign):]+"\033[0m"))
		}
		for _, side := range []diffTarget{{f.Path, newN, "RIGHT"}, {f.Path, oldN, "LEFT"}} {
			for _, t := range at[side] {
				b.thread(t, false)
			}
		}
	})
}

// walkPatch calls each with a patch's lines and the line numbers each has on
// the old and the new side, 0 for none: both 0 for a hunk header or a note.
func walkPatch(raw []string, each func(l string, oldN, newN int)) {
	oldN, newN := 0, 0
	for _, l := range raw {
		switch {
		case strings.HasPrefix(l, "@@"):
			oldN, newN = hunkStart(l)
			each(l, 0, 0)
		case strings.HasPrefix(l, "+"):
			each(l, 0, newN)
			newN++
		case strings.HasPrefix(l, "-"):
			each(l, oldN, 0)
			oldN++
		case strings.HasPrefix(l, `\`):
			each(l, 0, 0)
		default:
			each(l, oldN, newN)
			oldN++
			newN++
		}
	}
}
