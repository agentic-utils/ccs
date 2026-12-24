package sessions

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestOlderVersion(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"2.1.9", "2.1.10", true}, {"2.1.10", "2.1.9", false}, {"2.1.10", "2.1.10", false},
		{"1.9.9", "2.0.0", true}, {"", "2.1.10", false}, {"2.1", "2.1.10", false}, {"2.1.9", "unknown", false},
	} {
		if got := OlderVersion(c.a, c.b); got != c.want {
			t.Errorf("OlderVersion(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

// Screens as Claude Code 2.1.357 draws them in tmux.
func TestPromptText(t *testing.T) {
	const rule = "\x1b[38;5;244m────────────────────"
	screen := func(note string, box ...string) string {
		rows := append([]string{"● Done.", note, rule + " worker ─"}, box...)
		return strings.Join(append(rows, rule, "\x1b[39m  worker  auto mode on", ""), "\n")
	}
	for _, c := range []struct {
		name, screen string
		x, y         int
		empty        bool
	}{
		{"empty", screen("", "\x1b[39m❯\u00a0"), 2, 3, true},
		{"a dim suggestion", screen("", "\x1b[39m❯\u00a0\x1b[2mrun the tests\x1b[0m"), 2, 3, true},
		{"typed", screen("", "\x1b[39m❯\u00a0hello"), 7, 3, false},
		{"typed, cursor moved to the start", screen("", "\x1b[39m❯\u00a0hello"), 2, 3, false},
		{"typed in a colour whose number is 2", screen("", "\x1b[39m❯\u00a0\x1b[38;5;2mhello"), 2, 3, false},
		{"only spaces, seen by the cursor", screen("", "\x1b[39m❯\u00a0"), 5, 3, false},
		{"two lines, the first empty", screen("", "\x1b[39m❯\u00a0", "  second"), 2, 3, false},
		{"pasted, blank lines around it", screen("", "\x1b[39m❯\u00a0", "  short paste", ""), 2, 5, false},
		{"a long paste", screen("", "\x1b[39m❯\u00a0[Pasted text #1 +29 lines]"), 28, 3, false},
		{"shell mode", screen("", "\x1b[38;5;211m!\u00a0\x1b[39m"), 2, 3, false},
		{"a stashed draft", screen("      187 tokens · draft stashed", "\x1b[39m❯\u00a0"), 2, 3, false},
		{"no prompt", "● Do you trust this folder?\n❯ 1. Yes\n  2. No\n", 0, 1, false},
		{"nothing", "", 0, 0, false},
	} {
		if why := promptText(c.screen, c.x, c.y); (why == "") != c.empty {
			t.Errorf("%s: %q", c.name, why)
		}
	}
}

func TestPromptBlockReadsThePane(t *testing.T) {
	old := TmuxRun
	t.Cleanup(func() { TmuxRun = old })
	pane := "0 1 0 2 1 120"
	TmuxRun = func(args ...string) (string, error) {
		if args[0] == "list-panes" {
			return "/dev/ttys001 %1 1 1 0 0 0 200\n/dev/ttys050 %7 " + pane + "\n", nil
		}
		if args[len(args)-1] != "%7" {
			t.Errorf("captured %v", args)
		}
		return "─────\n❯\u00a0\n─────\n", nil
	}
	for _, c := range []struct{ pane, want string }{
		{"0 1 0 2 1 120", ""}, {"1 0 0 2 1 120", ""}, {"1 1 0 2 1 120", "in front"},
		{"0 1 1 2 1 120", "scrolled back"}, {"0 1 0 2 1 60", "too narrow"}, {"0 1 0 4 1 120", "unsent"},
	} {
		pane = c.pane
		if got := PromptBlock("/dev/ttys050"); (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", c.pane, got, c.want)
		}
	}
	if PromptBlock("/dev/ttys099") == "" {
		t.Error("a session outside tmux is held")
	}
	TmuxRun = func(...string) (string, error) { return "", errors.New("no server") }
	if PromptBlock("/dev/ttys050") == "" {
		t.Error("no tmux: held")
	}
}

func TestAutomaticRestartTakesNoTurnAndCanBeVetoed(t *testing.T) {
	r := newRestartFixture(t)
	if _, err := RestartSession(RestartOpts{Name: "worker", Check: func() error { return errors.New("it is selected") }}); err == nil || r.signalled != 0 || len(r.launches) != 0 {
		t.Fatalf("a veto leaves it running: %v, %d stops, %d launches", err, r.signalled, len(r.launches))
	}

	// A close of it, or of a session handing over to it, keeps it out.
	release := HoldClosing("child", "worker")
	if _, err := RestartSession(RestartOpts{Name: "worker", Check: func() error { return nil }}); err == nil || !strings.Contains(err.Error(), "being closed") || r.signalled != 0 {
		t.Errorf("during a close: %v, %d stops", err, r.signalled)
	}
	release()

	if _, err := RestartSession(RestartOpts{Name: "worker", Check: func() error {
		if r.signalled != 0 {
			t.Error("checked after the stop")
		}
		return nil
	}}); err != nil {
		t.Fatal(err)
	}
	if len(r.launches) != 1 || r.launches[0].Brief != "" || r.launches[0].Resume != r.id {
		t.Errorf("resumed with no message: %+v", r.launches)
	}
}

func TestACloseWaitsForAnAutomaticRestart(t *testing.T) {
	newRestartFixture(t)
	free, err := lockAgainstCloses("worker")
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan func(), 1)
	go func() { got <- HoldClosing("worker") }()
	select {
	case <-got:
		t.Fatal("a close went ahead during the restart")
	case <-time.After(50 * time.Millisecond):
	}
	free()
	(<-got)()
}
