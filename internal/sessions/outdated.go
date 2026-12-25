package sessions

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// What restarting an idle session onto a newer Claude Code by itself needs
// (internal/mcp/outdated.go decides which and when): the version a new tab
// would run, whether the session's prompt holds unsent text, whether the
// resume would stop at a question, and a lock against closes under way.

var claudeVersionRe = regexp.MustCompile(`^\s*(\d+\.\d+\.\d+)\b`)

// installedClaude caches claude --version by the binary behind the name.
var installedClaude struct {
	sync.Mutex
	path    string
	size    int64
	mod     time.Time
	version string
}

// InstalledClaude is the version of the claude a launcher opens now: the
// same lookup as LaunchSession's, asked again only once the file behind it
// changes. Stubbed in tests.
var InstalledClaude = func() (string, error) {
	bin, err := LookBin("claude")
	if err != nil {
		return "", err
	}
	path, err := filepath.EvalSymlinks(bin)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	c := &installedClaude
	c.Lock()
	defer c.Unlock()
	if c.version != "" && c.path == path && c.size == info.Size() && c.mod.Equal(info.ModTime()) {
		return c.version, nil
	}
	out, err := proc.RunBounded(20*time.Second, nil, bin, "--version")
	if err != nil {
		return "", fmt.Errorf("claude --version: %w", err)
	}
	m := claudeVersionRe.FindStringSubmatch(string(out))
	if m == nil {
		return "", fmt.Errorf("claude --version said no version")
	}
	c.path, c.size, c.mod, c.version = path, info.Size(), info.ModTime(), m[1]
	return c.version, nil
}

// OlderVersion: a is an older x.y.z than b; false unless both are versions.
func OlderVersion(a, b string) bool {
	x, ok1 := versionParts(a)
	y, ok2 := versionParts(b)
	if !ok1 || !ok2 {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return x[i] < y[i]
		}
	}
	return false
}

func versionParts(v string) (out [3]int, ok bool) {
	f := strings.Split(v, ".")
	if len(f) != 3 {
		return out, false
	}
	for i, s := range f {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// promptMinWidth is the narrowest pane whose prompt is judged: narrower,
// Claude Code may leave out the note that a draft is stashed.
const promptMinWidth = 80

const promptPanesFormat = "#{pane_tty} #{pane_id} #{window_active} #{session_attached} #{pane_in_mode} #{cursor_x} #{cursor_y} #{pane_width}"

// PromptBlock says why the Claude Code on tty mustn't be stopped for its
// screen's sake: its window is the one in front, its prompt holds text
// nobody sent, or ccs can't tell. "" only for a prompt seen to be empty. It
// reads tmux panes only: elsewhere ccs can't see the cursor or tell typed
// text from Claude Code's own dim suggestion.
func PromptBlock(tty string) string {
	const unread = "its prompt can't be read, so it may hold unsent text"
	panes, err := TmuxRun("list-panes", "-a", "-F", promptPanesFormat)
	if err != nil {
		return unread + " (not in ccs's tmux)"
	}
	f := strings.Fields(TmuxPaneForTTY(panes, tty))
	if len(f) != 7 {
		return unread + " (not in ccs's tmux)"
	}
	n := make([]int, 6)
	for i, s := range f[1:] {
		if n[i], err = strconv.Atoi(s); err != nil {
			return unread
		}
	}
	active, attached, mode, x, y, width := n[0], n[1], n[2], n[3], n[4], n[5]
	switch {
	case active > 0 && attached > 0:
		return "its tmux window is in front"
	case mode > 0:
		return "its pane is scrolled back"
	case width < promptMinWidth:
		return "its pane is too narrow to tell whether its prompt is empty"
	}
	screen, err := TmuxRun("capture-pane", "-e", "-p", "-t", f[0])
	if err != nil {
		return unread
	}
	return promptText(screen, x, y)
}

// promptText judges a captured screen, its cursor at column x of row y.
// The prompt box is what lies between the last two rules. It is empty only
// as one row, "❯" with nothing after it but dim text (a suggestion), with
// the cursor at its start: a first row alone says nothing, since pasted or
// edited text can begin with an empty line, and typed spaces show only in
// where the cursor is. A stashed draft shows as a note beside the box.
func promptText(screen string, x, y int) string {
	rows := strings.Split(screen, "\n")
	rule := func(i int) bool { return strings.HasPrefix(strings.TrimSpace(ansi.Strip(rows[i])), "───") }
	bottom := len(rows) - 1
	for bottom >= 0 && !rule(bottom) {
		bottom--
	}
	top := bottom - 1
	for top >= 0 && !rule(top) {
		top--
	}
	if top < 0 {
		return "no empty prompt on its screen"
	}
	for i := max(top-3, 0); i < len(rows); i++ {
		if (i < top || i > bottom) && strings.Contains(strings.ToLower(ansi.Strip(rows[i])), "stash") {
			return "it has a stashed draft"
		}
	}
	if bottom-top != 2 {
		return "its prompt holds unsent text"
	}
	typed := strings.TrimSpace(notDim(rows[top+1]))
	switch {
	case !strings.HasPrefix(typed, "❯"):
		return "no empty prompt on its screen"
	case typed != "❯" || y != top+1 || x != 2:
		return "its prompt holds unsent text"
	}
	return ""
}

// notDim is a captured row's text without what is drawn dim.
func notDim(row string) string {
	var b strings.Builder
	dim := false
	for row != "" {
		if rest, ok := strings.CutPrefix(row, "\x1b["); ok {
			end := strings.IndexFunc(rest, func(r rune) bool { return r >= 0x40 && r <= 0x7e })
			if end < 0 {
				break
			}
			if rest[end] == 'm' {
				dim = dimAfter(rest[:end], dim)
			}
			row = rest[end+1:]
			continue
		}
		r, n := utf8.DecodeRuneInString(row)
		row = row[n:]
		if !dim {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// dimAfter is whether text is dim after an SGR sequence with params.
func dimAfter(params string, dim bool) bool {
	p := strings.Split(params, ";")
	for i := 0; i < len(p); i++ {
		switch p[i] {
		case "", "0", "22":
			dim = false
		case "2":
			dim = true
		case "38", "48", "58": // a colour's own numbers follow
			if i+1 < len(p) && p[i+1] == "5" {
				i += 2
			} else if i+1 < len(p) && p[i+1] == "2" {
				i += 4
			}
		}
	}
	return dim
}

// ResumeWouldAsk says why resuming conv in cwd on the default login might stop
// at a question in its new tab, "" when nothing says so: the folder is gone
// or not trusted, or the session runs on, or its conversation belongs to,
// another account than that login.
func ResumeWouldAsk(conv transcript.Conversation, cwd string) string {
	if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
		return "its folder is gone"
	}
	if ClaudeTrusts(DefaultClaudeJSON(), cwd) == TrustNo {
		return "its folder isn't trusted, so the resume would stop at that question"
	}
	o := ClaudeOwner(conv)
	l, ok := readLogin(DefaultClaudeJSON())
	switch {
	case o.Known() && ok && l.Owner != o:
		return "it runs on another account than claude's login now"
	case ok && l.Owner.Known() && conversationOwner(conv).Known() && conversationOwner(conv) != l.Owner:
		return "it belongs to another account than claude's login now, so the resume might stop at that question"
	case !o.Known():
		if _, err := LookCswap(); err == nil {
			return "which account it runs on isn't known"
		}
	}
	return ""
}

// closeLock opens name's close lock, nil when it can't be.
func closeLock(name string) *os.File {
	if !state.SessionName.MatchString(name) {
		return nil
	}
	dir := filepath.Join(state.LaunchDir(), name)
	if os.MkdirAll(dir, 0o700) != nil {
		return nil
	}
	f, err := os.OpenFile(filepath.Join(dir, "close.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil
	}
	return f
}

// HoldClosing marks a close of the named sessions (one being closed, and
// the parent it hands over to) as under way until the returned func runs,
// so no automatic restart stops either meanwhile. Closes don't exclude each
// other; one that finds an automatic restart under way waits for it.
func HoldClosing(names ...string) func() {
	var held []*os.File
	for _, n := range names {
		if f := closeLock(n); f != nil {
			syscall.Flock(int(f.Fd()), syscall.LOCK_SH)
			held = append(held, f)
		}
	}
	return func() {
		for _, f := range held {
			f.Close()
		}
	}
}

// lockAgainstCloses keeps closes of name, and of the sessions handing over
// to it, out until the returned func runs; an error when one is under way.
func lockAgainstCloses(name string) (func(), error) {
	f := closeLock(name)
	if f == nil {
		return nil, fmt.Errorf("couldn't take %s's close lock", name)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("%s, or a session under it, is being closed", name)
	}
	return func() { f.Close() }, nil
}
