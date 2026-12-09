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

	"github.com/charmbracelet/x/term"

	"github.com/agentic-utils/ccs/internal/proc"
)

// Showing the selected session's real tmux pane beside ccs's list (^T P,
// docs/design/real-session-pane.md). ccs's pane is split as its own screen is
// drawn: a band across the top that ccs draws its title and search rows
// into, and under it the list (ccs's own pane) beside a right-hand column: a
// thin header pane ccs draws its preview header into, over a slot held by a
// placeholder (the keeper, `ccs pane-keeper`). Borrowing a session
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
	band     string // the band across the top, over the list and the column
	bandTTY  string
	bandRows int
	header   string // the header pane above the slot
	headTTY  string
	headRows int
	borrowed string // the session pane in the slot, "" when the keeper is there
}

// BorrowState is what a Borrower shows after a call.
type BorrowState struct {
	Pane      string // the borrowed pane, "" when none
	BandTTY   string // the band's tty, for ccs to draw its title and search rows into
	BandCol   int    // the band's width
	HeaderTTY string // the header pane's tty, for ccs to draw into
	HeaderCol int    // the header pane's width
}

// Part is one of the panes ccs draws into: the band or the header.
type Part int

const (
	Band   Part = iota // across the top: ccs's title and search rows
	Header             // over the borrowed session: its preview header
)

// NewBorrower is nil outside tmux (no $TMUX_PANE). listCols gives the list's
// width out of ccs's pane that wide, the rest going to the session.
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
// ccs draws its own view. bandRows and headerRows are the band's and the
// header pane's heights when they are made.
func (b *Borrower) Show(pid, bandRows, headerRows int) (BorrowState, error) {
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
	if target == b.borrowed && (target == "" && b.slot == "" && b.header == "" && b.band == "" || target != "" && b.complete()) {
		return b.state(), nil
	}
	var args []string
	if b.borrowed != "" { // give the last one back first
		args = append(args, "set-option", "-p", "-u", "-t", b.slot, borrowedOpt, ";", "swap-pane", "-d", "-s", b.borrowed, "-t", b.slot, ";")
		b.borrowed = ""
	}
	if target == "" {
		args = append(args, b.killColumn()...)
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
	if err := b.makeColumn(bandRows, headerRows); err != nil {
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
	if _, ok := panes[b.band]; !ok && b.band != "" {
		b.band, b.bandTTY = "", ""
	}
}

// complete: the band, the header and the slot are all there.
func (b *Borrower) complete() bool { return b.band != "" && b.header != "" && b.slot != "" }

// killColumn is the tmux commands (each ending ";") that remove the slot,
// the header and the band, whichever are there, forgetting them. Only with
// nothing borrowed: the slot is then the keeper.
func (b *Borrower) killColumn() []string {
	var args []string
	for _, p := range []string{b.slot, b.header, b.band} {
		if p != "" {
			args = append(args, "kill-pane", "-t", p, ";")
		}
	}
	b.slot, b.header, b.headTTY, b.band, b.bandTTY = "", "", "", "", ""
	return args
}

// makeColumn splits ccs's pane into the band, the list and the column (the
// header over the slot), as ccs draws its own screen. Nothing is borrowed
// when it runs, so a part left from before is removed and all are made
// again: the band must be split off first to span the list and the column.
func (b *Borrower) makeColumn(bandRows, headerRows int) error {
	if b.complete() {
		return nil
	}
	if kill := b.killColumn(); len(kill) > 0 {
		if _, err := TmuxRun(kill[:len(kill)-1]...); err != nil {
			return fmt.Errorf("tmux kill-pane: %w", err)
		}
	}
	// ccs's own pane, not the window: ccs may share its window with other
	// panes, and the column is cut from ccs's pane alone.
	pw, err := TmuxRun("display-message", "-p", "-t", b.owner, "#{pane_width}")
	if err != nil {
		return fmt.Errorf("tmux display-message: %w", err)
	}
	w, _ := strconv.Atoi(strings.TrimSpace(pw))
	cols := w - b.listCols(w) - 1
	if cols < 20 {
		return errors.New("ccs's pane is too narrow for the session beside the list")
	}
	bandRows, headerRows = max(bandRows, 1), max(headerRows, 1)
	band, err := b.split(keeperBand, "-v", "-b", "-t", b.owner, "-l", strconv.Itoa(bandRows))
	if err != nil {
		return err
	}
	b.band, b.bandTTY, b.bandRows = band[0], band[1], bandRows
	slot, err := b.split(keeperSlot, "-h", "-t", b.owner, "-l", strconv.Itoa(cols))
	if err != nil {
		return err
	}
	b.slot = slot[0]
	head, err := b.split(keeperSummary, "-v", "-b", "-t", b.slot, "-l", strconv.Itoa(headerRows))
	if err != nil {
		return err
	}
	b.header, b.headTTY, b.headRows = head[0], head[1], headerRows
	return nil
}

// keeperRole is what a keeper pane is: the slot's placeholder, the band, or
// the header pane, whose first row is the summary line.
type keeperRole int

const (
	keeperSlot keeperRole = iota
	keeperBand
	keeperSummary
)

// split makes a keeper pane, returning its id and tty.
func (b *Borrower) split(role keeperRole, how ...string) ([]string, error) {
	args := append([]string{"split-window", "-d"}, how...)
	args = append(args, "-P", "-F", "#{pane_id} #{pane_tty}")
	out, err := TmuxRun(append(args, b.keeperArgs(role)...)...)
	if err != nil {
		return nil, fmt.Errorf("tmux split-window: %w", err)
	}
	f := strings.Fields(out)
	if len(f) < 2 {
		return nil, errors.New("tmux made no pane")
	}
	return f[:2], nil
}

func (b *Borrower) keeperArgs(role keeperRole) []string {
	args := []string{b.exe, "pane-keeper", "--owner", b.owner, "--owner-pid", strconv.Itoa(b.ownerPID)}
	if role != keeperSlot {
		args = append(args, "--header")
	}
	if role == keeperSummary {
		args = append(args, "--summary")
	}
	return args
}

func (b *Borrower) state() BorrowState {
	s := BorrowState{Pane: b.borrowed, BandTTY: b.bandTTY, HeaderTTY: b.headTTY}
	width := func(p string) int {
		if p == "" {
			return 0
		}
		out, err := TmuxRun("display-message", "-p", "-t", p, "#{pane_width}")
		if err != nil {
			return 0
		}
		n, _ := strconv.Atoi(strings.TrimSpace(out))
		return n
	}
	s.BandCol, s.HeaderCol = width(b.band), width(b.header)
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

// SetRows makes the band or the header pane rows tall.
func (b *Borrower) SetRows(part Part, rows int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	pane, have := b.header, &b.headRows
	if part == Band {
		pane, have = b.band, &b.bandRows
	}
	if pane == "" || rows == *have || rows < 1 {
		return nil
	}
	if _, err := TmuxRun("resize-pane", "-t", pane, "-y", strconv.Itoa(rows)); err != nil {
		return err
	}
	*have = rows
	return nil
}

// Draw writes lines over the band's or the header pane's screen. ccs writes
// to the pane's tty itself: the keeper there only waits.
func (b *Borrower) Draw(part Part, lines []string) error {
	b.mu.Lock()
	tty := b.headTTY
	if part == Band {
		tty = b.bandTTY
	}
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
	_, err := b.Show(0, 0, 0)
	return err
}

// RunPaneKeeper is `ccs pane-keeper`: the placeholder in the slot (or, with
// --header, the header pane ccs draws into). It waits while ccs runs. When
// ccs has gone it swaps back the pane it stands in for, if any, and exits,
// closing its own pane. When the pane it stands in for has gone (that
// session ended while borrowed), it exits too, as that pane would have.
func RunPaneKeeper(args []string) int {
	owner, ownerPID, header, summary := "", 0, false, false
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
		case "--summary":
			summary = true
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
	} else {
		go keeperInput(owner, summary)
	}
	for {
		if keeperStep(owner, ownerPID, self) {
			return 0
		}
		time.Sleep(keeperPoll)
	}
}

// keeperInput makes the band and the header pane part of ccs's screen: a
// click there gives that pane tmux's focus, so without this ccs's keys would
// go to the keeper and be lost. Anything that arrives (a click, a key) gives
// ccs's pane the focus back, keys are passed on to it, and a click on the
// header pane's first row (the summary line, with summary) is ^X F, as a
// click on that line is in ccs's own preview. Mouse reports need tmux's
// mouse on; without it a click never reaches the pane or moves the focus.
func keeperInput(owner string, summary bool) {
	fd := int(os.Stdin.Fd())
	if _, err := term.MakeRaw(uintptr(fd)); err != nil {
		return
	}
	fmt.Print("\033[?1000h\033[?1006h") // clicks, as SGR reports
	buf := make([]byte, 256)
	for {
		n, err := os.Stdin.Read(buf)
		if err != nil {
			return
		}
		if args := keeperAct(owner, summary, buf[:n]); args != nil {
			_, _ = TmuxRun(args...)
		}
	}
}

// keeperAct is the tmux command for what arrived in a band or header pane
// (nil for nothing): ccs's pane takes the focus, the keys go to it, and a
// left click on the summary row sends ^X F.
func keeperAct(owner string, summary bool, in []byte) []string {
	if len(in) == 0 {
		return nil
	}
	keys, rows := splitMouse(in)
	args := []string{"select-pane", "-t", owner}
	if len(keys) > 0 {
		args = append(args, ";", "send-keys", "-t", owner, "-H")
		for _, c := range keys {
			args = append(args, fmt.Sprintf("%02x", c))
		}
	}
	for _, r := range rows {
		if summary && r == 1 {
			args = append(args, ";", "send-keys", "-t", owner, "C-x", "f")
			break
		}
	}
	return args
}

// splitMouse takes the SGR mouse reports (ESC [ < b ; x ; y M|m) out of in,
// returning the rest and the row (from 1) of each left-button press.
func splitMouse(in []byte) (keys []byte, presses []int) {
	for i := 0; i < len(in); {
		if j, b, y, press, ok := sgrMouse(in[i:]); ok {
			if press && b == 0 {
				presses = append(presses, y)
			}
			i += j
			continue
		}
		keys = append(keys, in[i])
		i++
	}
	return keys, presses
}

// sgrMouse reads one SGR mouse report at the start of in: its length, its
// button code, its row, and whether it's a press.
func sgrMouse(in []byte) (n, button, row int, press, ok bool) {
	if len(in) < 9 || string(in[:3]) != "\033[<" {
		return 0, 0, 0, false, false
	}
	var nums [3]int
	k, i := 0, 3
	for ; i < len(in) && k < 3; i++ {
		c := in[i]
		switch {
		case c >= '0' && c <= '9':
			nums[k] = nums[k]*10 + int(c-'0')
		case c == ';' && k < 2:
			k++
		case (c == 'M' || c == 'm') && k == 2:
			return i + 1, nums[0], nums[2], c == 'M', true
		default:
			return 0, 0, 0, false, false
		}
	}
	return 0, 0, 0, false, false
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
