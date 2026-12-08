package sessions

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
)

// Showing the selected session's real tmux pane beside ccs's list (^T P,
// docs/design/real-session-pane.md). ccs's window gets a right-hand column:
// a thin header pane ccs draws its preview header into, and under it a slot
// held by a placeholder (the keeper, `ccs pane-keeper`). Borrowing a session
// swaps its pane with the placeholder (swap-pane), so the session sits in the
// slot and the placeholder in the session's own window; giving it back swaps
// them again. Nothing else moves: the session keeps its pane id, process,
// tty and scrollback, and its window keeps its name and place.
//
// The keeper puts a borrowed pane back by itself when ccs goes (quit, crash,
// SIGKILL, its pane killed), so a session is never left in ccs's window. The
// one thing nothing can undo is ccs's whole window or tmux session being
// killed while it holds a session: that kills the borrowed Claude too.

// borrowedOpt is the keeper pane's option naming the pane it stands in for,
// set and cleared in the same tmux command as each swap.
const borrowedOpt = "@ccs-borrowed"

// keeperPoll is how often a keeper checks that ccs and its borrowed pane are
// still there.
var keeperPoll = time.Second

// Borrower moves sessions' panes into ccs's window, one at a time. Its
// methods may be called from any goroutine; they run one at a time.
type Borrower struct {
	mu       sync.Mutex
	owner    string // ccs's own pane, $TMUX_PANE
	ownerPID int    // ccs's pid, which the keepers watch
	exe      string // this ccs, which the keepers run
	listCols func(windowWidth int) int
	slot     string // the right-hand pane: the keeper, or the session borrowed in its place
	header   string // the header pane above the slot
	headTTY  string
	headRows int
	borrowed string // the session pane in the slot, "" when the keeper is there
}

// BorrowState is what a Borrower shows after a call.
type BorrowState struct {
	Pane      string // the borrowed pane, "" when none
	HeaderTTY string // the header pane's tty, for ccs to draw into
	HeaderCol int    // the header pane's width
}

// NewBorrower is nil outside tmux (no $TMUX_PANE). listCols gives the list's
// width for a window that wide, the rest going to the session.
func NewBorrower(listCols func(int) int) *Borrower {
	pane := os.Getenv("TMUX_PANE")
	if os.Getenv("TMUX") == "" || pane == "" {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return nil
	}
	return &Borrower{owner: pane, ownerPID: os.Getpid(), exe: exe, listCols: listCols}
}

// tmuxPane is one line of borrowPanes' listing.
type tmuxPane struct{ tty, window string }

const borrowPanesFormat = "#{pane_id} #{pane_tty} #{window_id}"

// borrowPanes lists every pane on ccs's tmux server by id.
func borrowPanes() (map[string]tmuxPane, error) {
	out, err := TmuxRun("list-panes", "-a", "-F", borrowPanesFormat)
	if err != nil {
		return nil, fmt.Errorf("tmux list-panes: %w", err)
	}
	panes := make(map[string]tmuxPane)
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 3 {
			panes[f[0]] = tmuxPane{tty: f[1], window: f[2]}
		}
	}
	return panes, nil
}

// Show puts the pane of the claude process pid in the slot, giving back
// whatever was there; pid 0 gives it back and removes the column, so ccs
// has its whole pane again. A pid whose pane isn't on ccs's tmux server, or
// is already in ccs's window, isn't borrowed: the result's Pane is "" and
// ccs draws its own view. headerRows is the header pane's height when it is
// made.
func (b *Borrower) Show(pid, headerRows int) (BorrowState, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	panes, err := borrowPanes()
	if err != nil {
		return b.state(), err
	}
	b.forgetGone(panes)
	target := ""
	if pid > 0 {
		target = paneOfTTY(panes, proc.TTYOf(pid))
		if target == b.owner || target != "" && target != b.borrowed && panes[target].window == panes[b.owner].window {
			target = "" // ccs itself, or a pane already beside it
		}
	}
	if target == b.borrowed && (target == "" && b.slot == "" && b.header == "" || target != "" && b.header != "") {
		return b.state(), nil
	}
	var args []string
	if b.borrowed != "" { // give the last one back first
		args = append(args, "set-option", "-p", "-u", "-t", b.slot, borrowedOpt, ";", "swap-pane", "-d", "-s", b.borrowed, "-t", b.slot, ";")
		b.borrowed = ""
	}
	if target == "" {
		for _, p := range []string{b.slot, b.header} {
			if p != "" {
				args = append(args, "kill-pane", "-t", p, ";")
			}
		}
		b.slot, b.header, b.headTTY = "", "", ""
		if len(args) == 0 {
			return b.state(), nil
		}
		_, err := TmuxRun(args[:len(args)-1]...)
		return b.state(), err
	}
	if len(args) > 0 { // back before the column is checked or made
		if _, err := TmuxRun(args[:len(args)-1]...); err != nil {
			return b.state(), err
		}
	}
	if err := b.makeColumn(headerRows); err != nil {
		return b.state(), err
	}
	if _, err := TmuxRun("set-option", "-p", "-t", b.slot, borrowedOpt, target, ";", "swap-pane", "-d", "-s", target, "-t", b.slot); err != nil {
		return b.state(), fmt.Errorf("tmux swap-pane: %w", err)
	}
	b.borrowed = target
	return b.state(), nil
}

// forgetGone drops panes that have gone. A borrowed pane whose keeper has
// gone (killed by hand) can't be swapped back: it's broken out into a window
// of its own, so it never stays in ccs's.
func (b *Borrower) forgetGone(panes map[string]tmuxPane) {
	if _, ok := panes[b.slot]; !ok && b.slot != "" {
		if _, alive := panes[b.borrowed]; alive && b.borrowed != "" {
			// The slot was the borrowed pane's place; with the keeper gone
			// there's nothing to swap with.
			_, _ = TmuxRun("break-pane", "-d", "-s", b.borrowed)
		}
		b.slot, b.borrowed = "", ""
	}
	if _, ok := panes[b.borrowed]; !ok && b.borrowed != "" {
		// It ended while borrowed: its keeper, in its window, exits on its own.
		b.slot, b.borrowed = "", ""
	}
	if _, ok := panes[b.header]; !ok && b.header != "" {
		b.header, b.headTTY = "", ""
	}
	if b.slot == "" && b.header != "" { // a header with no slot under it would be a column of its own
		_, _ = TmuxRun("kill-pane", "-t", b.header)
		b.header, b.headTTY = "", ""
	}
}

// makeColumn makes the slot and the header pane above it, whichever is
// missing.
func (b *Borrower) makeColumn(headerRows int) error {
	if b.slot == "" {
		ww, err := TmuxRun("display-message", "-p", "-t", b.owner, "#{window_width}")
		if err != nil {
			return fmt.Errorf("tmux display-message: %w", err)
		}
		w, _ := strconv.Atoi(strings.TrimSpace(ww))
		cols := w - b.listCols(w) - 1
		if cols < 20 {
			return errors.New("the window is too narrow for the session beside the list")
		}
		out, err := TmuxRun(append([]string{"split-window", "-d", "-h", "-t", b.owner, "-l", strconv.Itoa(cols), "-P", "-F", "#{pane_id}"}, b.keeperArgs(false)...)...)
		if err != nil {
			return fmt.Errorf("tmux split-window: %w", err)
		}
		b.slot = strings.TrimSpace(out)
	}
	if b.header == "" {
		out, err := TmuxRun(append([]string{"split-window", "-d", "-v", "-b", "-t", b.slot, "-l", strconv.Itoa(max(headerRows, 1)), "-P", "-F", "#{pane_id} #{pane_tty} #{pane_width}"}, b.keeperArgs(true)...)...)
		if err != nil {
			return fmt.Errorf("tmux split-window: %w", err)
		}
		f := strings.Fields(out)
		if len(f) < 2 {
			return errors.New("tmux made no header pane")
		}
		b.header, b.headTTY, b.headRows = f[0], f[1], max(headerRows, 1)
	}
	return nil
}

func (b *Borrower) keeperArgs(header bool) []string {
	args := []string{b.exe, "pane-keeper", "--owner", b.owner, "--owner-pid", strconv.Itoa(b.ownerPID)}
	if header {
		args = append(args, "--header")
	}
	return args
}

func (b *Borrower) state() BorrowState {
	s := BorrowState{Pane: b.borrowed, HeaderTTY: b.headTTY}
	if b.header != "" {
		if out, err := TmuxRun("display-message", "-p", "-t", b.header, "#{pane_width}"); err == nil {
			s.HeaderCol, _ = strconv.Atoi(strings.TrimSpace(out))
		}
	}
	return s
}

// paneOfTTY is the pane whose tty is tty ("" or "??": none).
func paneOfTTY(panes map[string]tmuxPane, tty string) string {
	if tty == "" || tty == "??" {
		return ""
	}
	if !strings.HasPrefix(tty, "/dev/") {
		tty = "/dev/" + tty
	}
	for id, p := range panes {
		if p.tty == tty {
			return id
		}
	}
	return ""
}

// SetHeaderRows makes the header pane rows tall.
func (b *Borrower) SetHeaderRows(rows int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.header == "" || rows == b.headRows || rows < 1 {
		return nil
	}
	if _, err := TmuxRun("resize-pane", "-t", b.header, "-y", strconv.Itoa(rows)); err != nil {
		return err
	}
	b.headRows = rows
	return nil
}

// DrawHeader writes lines over the header pane's screen. ccs writes to the
// pane's tty itself: the keeper there only waits.
func (b *Borrower) DrawHeader(lines []string) error {
	b.mu.Lock()
	tty := b.headTTY
	b.mu.Unlock()
	if tty == "" {
		return nil
	}
	f, err := os.OpenFile(tty, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	var s strings.Builder
	s.WriteString("\033[?25l\033[H") // no cursor, from the top
	for i, l := range lines {
		if i > 0 {
			s.WriteString("\r\n")
		}
		s.WriteString(l + "\033[0m\033[K")
	}
	s.WriteString("\033[J")
	_, err = f.WriteString(s.String())
	return err
}

// Focus gives the borrowed pane tmux's focus, so keys go to the session.
func (b *Borrower) Focus() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.borrowed == "" {
		return errors.New("no session is shown beside the list")
	}
	_, err := TmuxRun("select-pane", "-t", b.borrowed)
	return err
}

// Release gives any borrowed pane back and removes the column: on quit, an
// update's restart, ^T P off.
func (b *Borrower) Release() error {
	if b == nil {
		return nil
	}
	_, err := b.Show(0, 0)
	return err
}

// RunPaneKeeper is `ccs pane-keeper`: the placeholder in the slot (or, with
// --header, the header pane ccs draws into). It waits while ccs runs. When
// ccs has gone it swaps back the pane it stands in for, if any, and exits,
// closing its own pane. When the pane it stands in for has gone (that
// session ended while borrowed), it exits too, as that pane would have.
func RunPaneKeeper(args []string) int {
	owner, ownerPID, header := "", 0, false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--owner":
			if i+1 < len(args) {
				i++
				owner = args[i]
			}
		case "--owner-pid":
			if i+1 < len(args) {
				i++
				ownerPID, _ = strconv.Atoi(args[i])
			}
		case "--header":
			header = true
		}
	}
	self := os.Getenv("TMUX_PANE")
	if owner == "" || ownerPID <= 0 || self == "" {
		fmt.Fprintln(os.Stderr, "ccs pane-keeper is started by ccs (^T P), with --owner and --owner-pid")
		return 2
	}
	signal.Ignore(os.Interrupt) // a stray ^C in its pane mustn't close it
	if !header {
		fmt.Print("\033[?25l\r\n  ccs is showing the session that lives here beside its list.\r\n  It comes back when you pick another session in ccs, turn ^T P off or quit ccs.\r\n")
	}
	for {
		if keeperStep(owner, ownerPID, self) {
			return 0
		}
		time.Sleep(keeperPoll)
	}
}

// keeperStep is one look: true when the keeper is done (and has put back
// what it stood in for).
func keeperStep(owner string, ownerPID int, self string) bool {
	panes, err := borrowPanes()
	if err != nil {
		return false // tmux busy or gone; if gone, so is this pane
	}
	if _, ok := panes[self]; !ok {
		return true
	}
	borrowed := ""
	if out, err := TmuxRun("show-options", "-p", "-v", "-t", self, borrowedOpt); err == nil {
		borrowed = strings.TrimSpace(out)
	}
	_, ownerPane := panes[owner]
	if !ownerPane || !proc.PIDAlive(ownerPID) {
		if _, ok := panes[borrowed]; ok && borrowed != "" {
			_, _ = TmuxRun("swap-pane", "-d", "-s", borrowed, "-t", self)
		}
		return true
	}
	if _, ok := panes[borrowed]; borrowed != "" && !ok {
		return true // the session's pane ended while borrowed
	}
	return false
}
