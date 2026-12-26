package mcp

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Install prints a heading with the settings path (home as ~), one row per
// hook saying what happened to it, the backup and the reload line; nothing
// changed is one line.
func TestHookInstallOutput(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".claude", "settings.json")
	os.MkdirAll(filepath.Dir(path), 0o700)
	os.WriteFile(path, []byte(`{"hooks":{"PermissionRequest":[{"matcher":"*","hooks":[{"type":"command","command":"/opt/homebrew/bin/ccs hook permission","timeout":1860}]}]}}`), 0o600)
	old := claudeSettingsPath
	claudeSettingsPath = func() string { return path }
	t.Cleanup(func() { claudeSettingsPath = old })
	stubReloads(t, nil)

	var out, errb bytes.Buffer
	if code := RunHook([]string{"install"}, nil, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	want := "ccs hooks in ~/.claude/settings.json\n" +
		"  ↻ PermissionRequest  updated\n" +
		"  + Stop               added\n" +
		"  + StopFailure        added\n" +
		"  + SessionStart       added\n" +
		"  + PreToolUse         added\n" +
		"  + ConfigChange       added\n" +
		"backup: ~/.claude/settings.json.before-ccs-hook\n" +
		reloadNote + "\n"
	if out.String() != want {
		t.Errorf("install printed:\n%s\nwant:\n%s", out.String(), want)
	}
	if strings.Contains(out.String(), "\x1b[") || strings.Contains(out.String(), "`") {
		t.Errorf("no colour or backticks off a terminal: %q", out.String())
	}

	out.Reset()
	RunHook([]string{"install"}, nil, &out, &errb)
	if out.String() != "ccs hooks are up to date in ~/.claude/settings.json\n" {
		t.Errorf("nothing changed is one line: %q", out.String())
	}

	out.Reset()
	RunHook([]string{"uninstall"}, nil, &out, &errb)
	if s := out.String(); !strings.HasPrefix(s, "ccs hooks in ~/.claude/settings.json\n  - PermissionRequest  removed\n") || !strings.HasSuffix(s, "backup: ~/.claude/settings.json.before-ccs-hook\n") {
		t.Errorf("uninstall printed:\n%s", s)
	}
	out.Reset()
	RunHook([]string{"uninstall"}, nil, &out, &errb)
	if out.String() != "ccs hooks aren't in ~/.claude/settings.json\n" {
		t.Errorf("nothing to remove is one line: %q", out.String())
	}
}

// A new settings file has nothing to back up, so no backup line.
func TestHookInstallOutputNoBackup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	msg, err := editHookSettings(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(msg, "backup:") || strings.Count(msg, "added") != len(ourHooks) {
		t.Errorf("fresh install: %s", msg)
	}
}

// Every line fits an 80-column terminal, so none wraps mid-word.
func TestHookOutputFitsTheTerminal(t *testing.T) {
	edit := hookEdit{Path: "/Users/someone/.claude/settings.json", Changed: []string{"Stop"}, Backup: true}
	for _, h := range ourHooks {
		edit.Hooks = append(edit.Hooks, hookChange{Event: h.Event, Change: hookUpdated})
	}
	text := formatHookEdit(edit, true, false) + reloadNote + "\n"
	status, _ := formatHookStatus(edit.Path, []HookState{{Event: "PermissionRequest"}, {Event: "Stop", Installed: true, Stale: true}}, false)
	for _, line := range strings.Split(text+status, "\n") {
		if n := len([]rune(line)); n > 80 {
			t.Errorf("%d columns: %q", n, line)
		}
	}
}

// Colour only when asked for, and the marks keep their text either way.
func TestHookOutputColour(t *testing.T) {
	edit := hookEdit{Path: "/x/settings.json", Changed: []string{"Stop"}, Hooks: []hookChange{{"Stop", hookAdded}, {"ConfigChange", hookUpToDate}}}
	plain, coloured := formatHookEdit(edit, true, false), formatHookEdit(edit, true, true)
	if strings.Contains(plain, "\x1b[") || !strings.Contains(coloured, "\x1b[36m+\x1b[0m Stop") || !strings.Contains(coloured, "\x1b[32m✓\x1b[0m ConfigChange") {
		t.Errorf("plain %q\ncoloured %q", plain, coloured)
	}
	t.Setenv("NO_COLOR", "1")
	if colourOut(os.Stdout) {
		t.Error("NO_COLOR turns colour off")
	}
	if colourOut(&bytes.Buffer{}) {
		t.Error("a pipe or buffer never gets colour")
	}
}

// Status: one row per hook with its state, and what to run when any needs it.
func TestHookStatusOutput(t *testing.T) {
	text, bad := formatHookStatus("/x/settings.json", []HookState{
		{Event: "PermissionRequest", Installed: true},
		{Event: "Stop"},
		{Event: "ConfigChange", Installed: true, Stale: true},
	}, false)
	want := "ccs hooks in /x/settings.json\n" +
		"  ✓ PermissionRequest  installed\n" +
		"  ✗ Stop               missing\n" +
		"  ↻ ConfigChange       out of date\n" +
		"run ccs hook install to add or update them\n"
	if bad != 2 || text != want {
		t.Errorf("%d bad, printed:\n%s", bad, text)
	}
}

func TestShortDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{31 * time.Minute: "31m", 90 * time.Minute: "1h30m", 2 * time.Hour: "2h", 45 * time.Second: "45s", 8 * time.Second: "8s"} {
		if got := shortDuration(d); got != want {
			t.Errorf("%v: %q, want %q", d, got, want)
		}
	}
}

func TestUnknownHookSuggestsHelp(t *testing.T) {
	var out, errb bytes.Buffer
	if code := RunHook([]string{"statsu"}, nil, &out, &errb); code != 2 || out.Len() != 0 || !strings.Contains(errb.String(), "statsu") || !strings.Contains(errb.String(), "ccs hook --help") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
}
