package sessions

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/proc"
)

// fakeTmux is a tmux server reduced to what the Borrower uses: panes with a
// tty and a window, split, swap, kill, break and pane options.
type fakeTmux struct {
	window map[string]string // pane id -> window id
	tty    map[string]string
	opts   map[string]string // pane id -> @ccs-borrowed
	next   int
	calls  []string
}

func newFakeTmux() *fakeTmux {
	f := &fakeTmux{window: map[string]string{}, tty: map[string]string{}, opts: map[string]string{}, next: 10}
	f.add("%0", "@0", "/dev/ttys000") // ccs
	f.add("%1", "@1", "/dev/ttys001") // a session in its own window
	f.add("%2", "@2", "/dev/ttys002") // another
	return f
}

func (f *fakeTmux) add(id, win, tty string) { f.window[id], f.tty[id] = win, tty }

func arg(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func (f *fakeTmux) run(args ...string) (string, error) {
	f.calls = append(f.calls, strings.Join(args, " "))
	var out strings.Builder
	cmd := []string{}
	for i := 0; i <= len(args); i++ {
		if i < len(args) && args[i] != ";" {
			cmd = append(cmd, args[i])
			continue
		}
		s, err := f.one(cmd)
		if err != nil {
			return out.String(), err
		}
		out.WriteString(s)
		cmd = nil
	}
	return out.String(), nil
}

func (f *fakeTmux) one(a []string) (string, error) {
	if len(a) == 0 {
		return "", nil
	}
	switch a[0] {
	case "list-panes":
		var b strings.Builder
		for id, w := range f.window {
			fmt.Fprintf(&b, "%s %s %s\n", id, f.tty[id], w)
		}
		return b.String(), nil
	case "display-message":
		return "200\n", nil
	case "split-window":
		t := arg(a, "-t")
		w, ok := f.window[t]
		if !ok {
			return "", errors.New("no pane " + t)
		}
		id := fmt.Sprintf("%%%d", f.next)
		f.next++
		f.add(id, w, "/dev/ttys"+id[1:])
		r := strings.NewReplacer("#{pane_id}", id, "#{pane_tty}", f.tty[id], "#{pane_width}", "100")
		return r.Replace(arg(a, "-F")) + "\n", nil
	case "swap-pane":
		s, t := arg(a, "-s"), arg(a, "-t")
		ws, ok1 := f.window[s]
		wt, ok2 := f.window[t]
		if !ok1 || !ok2 {
			return "", errors.New("can't find pane")
		}
		f.window[s], f.window[t] = wt, ws
		return "", nil
	case "kill-pane":
		delete(f.window, arg(a, "-t"))
		return "", nil
	case "break-pane":
		s := arg(a, "-s")
		f.window[s] = "@new" + s
		return "", nil
	case "set-option":
		if len(a) > 0 && a[len(a)-2] == borrowedOpt {
			f.opts[arg(a, "-t")] = a[len(a)-1]
		} else {
			delete(f.opts, arg(a, "-t"))
		}
		return "", nil
	case "show-options":
		return f.opts[arg(a, "-t")] + "\n", nil
	case "resize-pane", "select-pane":
		return "", nil
	}
	return "", errors.New("fake tmux: " + a[0])
}

func withFakeTmux(t *testing.T) *fakeTmux {
	t.Helper()
	f := newFakeTmux()
	oldRun, oldTTY := TmuxRun, proc.TTYOf
	TmuxRun = f.run
	proc.TTYOf = func(pid int) string { return fmt.Sprintf("/dev/ttys%03d", pid) }
	t.Cleanup(func() { TmuxRun, proc.TTYOf = oldRun, oldTTY })
	return f
}

func testBorrower() *Borrower {
	return &Borrower{owner: "%0", ownerPID: 1, exe: "/ccs", listCols: func(w int) int { return w / 4 }}
}

func TestBorrowSwapsTheSessionBesideCCS(t *testing.T) {
	f := withFakeTmux(t)
	b := testBorrower()
	st, err := b.Show(1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if st.Pane != "%1" || st.HeaderTTY == "" {
		t.Fatalf("state = %+v, want %%1 borrowed with a header pane", st)
	}
	if f.window["%1"] != "@0" {
		t.Errorf("%%1 is in %s, want ccs's window @0", f.window["%1"])
	}
	if f.window[b.slot] != "@1" || f.opts[b.slot] != "%1" {
		t.Errorf("keeper %s in %s naming %q, want in @1 naming %%1", b.slot, f.window[b.slot], f.opts[b.slot])
	}

	// The next one: the first goes home, the second comes in, one keeper.
	if st, err = b.Show(2, 2); err != nil || st.Pane != "%2" {
		t.Fatalf("Show(2) = %+v, %v", st, err)
	}
	if f.window["%1"] != "@1" || f.window["%2"] != "@0" || f.window[b.slot] != "@2" {
		t.Errorf("windows = %v, want %%1 home, %%2 in ccs's, the keeper in @2", f.window)
	}

	// None: home again, the column gone.
	if st, err = b.Show(0, 0); err != nil || st.Pane != "" {
		t.Fatalf("Show(0) = %+v, %v", st, err)
	}
	if f.window["%2"] != "@2" {
		t.Errorf("%%2 in %s, want home @2", f.window["%2"])
	}
	if len(f.window) != 3 {
		t.Errorf("panes left = %v, want only the three there before", f.window)
	}
}

func TestBorrowLeavesPanesItShouldnt(t *testing.T) {
	f := withFakeTmux(t)
	f.add("%5", "@0", "/dev/ttys005") // a session already beside ccs
	b := testBorrower()
	for _, pid := range []int{5, 0, 9} { // beside ccs, ccs itself, not on this server
		if st, err := b.Show(pid, 2); err != nil || st.Pane != "" {
			t.Errorf("Show(%d) = %+v, %v; want nothing borrowed", pid, st, err)
		}
	}
	if len(f.window) != 4 {
		t.Errorf("panes = %v, want none made", f.window)
	}
}

func TestBorrowForgetsAPaneThatEnded(t *testing.T) {
	f := withFakeTmux(t)
	b := testBorrower()
	if _, err := b.Show(1, 2); err != nil {
		t.Fatal(err)
	}
	header := b.header
	delete(f.window, "%1")   // the session ended while borrowed
	delete(f.window, b.slot) // and its keeper exited with it
	if _, err := b.Show(0, 0); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.window[header]; ok {
		t.Error("the header pane was left behind")
	}
	if b.slot != "" || b.borrowed != "" || b.header != "" {
		t.Errorf("borrower kept %+v", b)
	}
}

func TestBorrowBreaksOutAPaneWhoseKeeperWasKilled(t *testing.T) {
	f := withFakeTmux(t)
	b := testBorrower()
	if _, err := b.Show(1, 2); err != nil {
		t.Fatal(err)
	}
	delete(f.window, b.slot) // the keeper killed by hand
	if _, err := b.Show(0, 0); err != nil {
		t.Fatal(err)
	}
	if f.window["%1"] == "@0" {
		t.Error("the session stayed in ccs's window")
	}
}

func TestKeeperPutsItBackWhenCCSGoes(t *testing.T) {
	f := withFakeTmux(t)
	f.add("%9", "@1", "/dev/ttys009") // the keeper, in the session's window
	f.window["%1"] = "@0"             // the session, borrowed
	f.opts["%9"] = "%1"
	if keeperStep("%0", 1, "%9") { // ccs still there (pid 1 always runs)
		t.Fatal("keeper stopped while ccs runs")
	}
	delete(f.window, "%0") // ccs's pane closed
	if !keeperStep("%0", 1, "%9") {
		t.Fatal("keeper didn't stop once ccs went")
	}
	if f.window["%1"] != "@1" {
		t.Errorf("session in %s, want home @1", f.window["%1"])
	}
}

func TestKeeperGoesWhenItsSessionEnds(t *testing.T) {
	f := withFakeTmux(t)
	f.add("%9", "@1", "/dev/ttys009")
	f.opts["%9"] = "%1"
	f.window["%1"] = "@0"
	delete(f.window, "%1") // the borrowed session's pane closed
	if !keeperStep("%0", 1, "%9") {
		t.Error("keeper kept a window for a session that ended")
	}
}
