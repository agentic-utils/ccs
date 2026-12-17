package sessions

import (
	"slices"
	"strings"
	"testing"
)

// stubTmux records each TmuxRun call and answers new-window with out.
func stubTmux(t *testing.T, out string) *[][]string {
	t.Helper()
	var calls [][]string
	old := TmuxRun
	TmuxRun = func(args ...string) (string, error) {
		calls = append(calls, args)
		if len(args) > 0 && args[0] == "new-window" {
			return out, nil
		}
		return "", nil
	}
	t.Cleanup(func() { TmuxRun = old })
	return &calls
}

func TestTmuxWindowNameIsSafe(t *testing.T) {
	for in, want := range map[string]string{
		"fix-login":                        "fix-login",
		"  two\twords\n":                   "two words",
		"#(touch /tmp/x) #{pane_tty}":      "##(touch /tmp/x) ##{pan...",
		"red \x1b[31mtext\x1b[0m\x07 bell": "red text bell",
		"\x1b[0m\n":                        "",
		"a very long session name that goes on and on": "a very long session n...",
	} {
		if got := TmuxWindowName(in); got != want {
			t.Errorf("TmuxWindowName(%q) = %q, want %q", in, got, want)
		}
	}
}

// A resumed session's window is named after it, and only that window (by
// the id new-window printed) stops tmux renaming it: never a global option.
func TestResumeWindowIsNamedAndKeepsItsName(t *testing.T) {
	t.Setenv("TMUX", "fake")
	calls := stubTmux(t, "@7\n")
	if handled, err := ResumeInTmuxWindow("/work/demo", "deploy-fix", []string{"claude", "--resume", "x"}); !handled || err != nil {
		t.Fatal(handled, err)
	}
	if len(*calls) != 2 {
		t.Fatalf("new-window then one set-option call: %q", *calls)
	}
	nw := (*calls)[0]
	if i := slices.Index(nw, "-n"); i < 0 || nw[i+1] != "deploy-fix" {
		t.Errorf("new-window names the window: %q", nw)
	}
	set := strings.Join((*calls)[1], " ")
	if set != "set-option -w -t @7 automatic-rename off ; set-option -w -t @7 allow-rename off" {
		t.Errorf("only the new window's options: %q", set)
	}
	for _, c := range *calls {
		if slices.Contains(c, "-g") || slices.Contains(c, "rename-window") {
			t.Errorf("never a global option or another window: %q", c)
		}
	}

	// No usable name: no -n, and nothing else touched.
	calls = stubTmux(t, "@8\n")
	ResumeInTmuxWindow("/work/demo", "\x1b[0m", []string{"claude"})
	if len(*calls) != 1 || slices.Contains((*calls)[0], "-n") {
		t.Errorf("no name, no -n and no set-option: %q", *calls)
	}
}

// A launch's window is named after the session its launcher is for (its
// launch folder's name), and keeps that name.
func TestLaunchWindowIsNamedAfterTheSession(t *testing.T) {
	args := tmuxWindowArgs("/home/u/launch/fix#1/launch.sh")
	if i := slices.Index(args, "-n"); i < 0 || args[i+1] != "fix##1" {
		t.Errorf("named after its folder, '#' escaped: %q", args)
	}
	if args := tmuxWindowArgs("/tmp/other.sh"); slices.Contains(args, "-n") {
		t.Errorf("a script that isn't a launch's has no name: %q", args)
	}

	t.Setenv("TMUX", "fake")
	calls := stubTmux(t, "/dev/ttys042 @12\n")
	tty, err := openLaunchTab("/home/u/launch/deploy-fix/launch.sh")
	if err != nil || tty != "/dev/ttys042" {
		t.Fatalf("tty %q, err %v", tty, err)
	}
	if len(*calls) != 2 || !slices.Contains((*calls)[1], "@12") {
		t.Errorf("the new window keeps its name: %q", *calls)
	}
}

func TestLaunchTmuxDiscovery(t *testing.T) {
	for _, key := range []string{"TMUX", "TERM_PROGRAM", "LC_TERMINAL", "ITERM_SESSION_ID"} {
		t.Setenv(key, "")
	}
	old := TmuxRun
	t.Cleanup(func() { TmuxRun = old })
	opts := LaunchOpts{DiscoverTmux: true}
	for _, out := range []string{"", "$2\n$3\n", "bad", "$2:1", "$2\n"} {
		TmuxRun = func(args ...string) (string, error) {
			if !slices.Equal(args, []string{"list-sessions", "-F", "#{session_id}"}) {
				t.Fatalf("unexpected discovery %v", args)
			}
			return out, nil
		}
		open, err := launchOpener(opts)
		if out != "$2\n" {
			if err == nil || open != nil {
				t.Fatalf("accepted %q", out)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		TmuxRun = func(args ...string) (string, error) {
			if len(args) < 3 || !slices.Equal(args[:3], []string{"new-window", "-t", "$2:"}) {
				t.Fatalf("unexpected launch %v", args)
			}
			return "/dev/ttys042", nil
		}
		if tty, err := open("/tmp/example/launch.sh"); err != nil || tty != "/dev/ttys042" {
			t.Fatalf("%q %v", tty, err)
		}
	}
	TmuxRun = old // TestMain refuses tmux
	if _, err := launchOpener(opts); err == nil {
		t.Fatal("ignored failed discovery")
	}
	TmuxRun = func(...string) (string, error) { t.Fatal("unexpected probe"); return "", nil }
	if _, err := launchOpener(LaunchOpts{}); err == nil {
		t.Fatal("ordinary launch opted into discovery")
	}
	for _, key := range []string{"TMUX", "ITERM_SESSION_ID"} {
		t.Setenv(key, "example")
		if _, err := launchOpener(opts); err != nil {
			t.Fatal(err)
		}
		t.Setenv(key, "")
	}
}
