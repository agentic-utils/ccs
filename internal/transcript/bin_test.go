package transcript

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// binFixture is a projects folder with one conversation, copied into two
// project folders, and a bin where the real one would be: beside it.
func binFixture(t *testing.T) (conv Conversation, projects string) {
	t.Helper()
	root := t.TempDir()
	projects = filepath.Join(root, "projects")
	oldP, oldB := GetProjectsDir, BinDir
	GetProjectsDir, BinDir = func() string { return projects }, realBinDir
	t.Cleanup(func() { GetProjectsDir, BinDir = oldP, oldB })
	for _, p := range []string{"-a", "-b"} {
		os.MkdirAll(filepath.Join(projects, p, "s1", "subagents"), 0o755)
		os.WriteFile(filepath.Join(projects, p, "s1.jsonl"), []byte("in "+p+"\n"), 0o644)
		os.WriteFile(filepath.Join(projects, p, "s1", "subagents", "x.jsonl"), []byte("sub\n"), 0o644)
	}
	return Conversation{SessionID: "s1", Title: "fix \x1b[31mlogin", Cwd: "/work/app", FilePath: filepath.Join(projects, "-a", "s1.jsonl")}, projects
}

func has(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func TestBinMovesEverythingAndRestorePutsItBack(t *testing.T) {
	conv, projects := binFixture(t)
	now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	old := now.Add(-90 * 24 * time.Hour)
	os.Chtimes(conv.FilePath, old, old)
	e, err := BinConversation(conv, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	if TranscriptPath("s1") != "" {
		t.Error("no copy of it is left to be listed")
	}
	if files, _ := filepath.Glob(filepath.Join(projects, "*", "*")); len(files) != 0 {
		t.Errorf("left behind: %v", files)
	}
	if strings.HasPrefix(e.Dir, projects+string(filepath.Separator)) {
		t.Errorf("the bin is outside the projects folder: %s", e.Dir)
	}
	for _, p := range []string{BinDir(), e.Dir} {
		if info, err := os.Stat(p); err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v %v, want 0700", p, info.Mode(), err)
		}
	}
	for _, p := range []string{"meta.json", "transcript-0", "transcript-1"} {
		if info, err := os.Stat(filepath.Join(e.Dir, p)); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v, want 0600", p, err)
		}
	}
	in, err := Bin()
	if err != nil || len(in) != 1 || in[0].SessionID != "s1" || in[0].Topic != "fix login" {
		t.Fatalf("listed as %+v, %v", in, err)
	}
	if err := in[0].Restore(nil); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"-a", "-b"} {
		if b, _ := os.ReadFile(filepath.Join(projects, p, "s1.jsonl")); string(b) != "in "+p+"\n" {
			t.Errorf("%s has %q", p, b)
		}
		if !has(filepath.Join(projects, p, "s1", "subagents", "x.jsonl")) {
			t.Errorf("%s lost its subagents", p)
		}
	}
	if info, _ := os.Stat(conv.FilePath); !info.ModTime().Equal(old) {
		t.Error("its time is as it was, so it sorts where it did")
	}
	if in, _ := Bin(); len(in) != 0 || has(e.Dir) {
		t.Error("nothing is left in the bin")
	}
}

func TestBinFailurePutsBackWhatMoved(t *testing.T) {
	conv, projects := binFixture(t)
	if os.Geteuid() == 0 {
		t.Skip("root ignores folder permissions")
	}
	b := filepath.Join(projects, "-b") // its files can't leave
	os.Chmod(b, 0o500)
	t.Cleanup(func() { os.Chmod(b, 0o700) })
	if _, err := BinConversation(conv, time.Now(), nil); err == nil {
		t.Fatal("it can't have worked")
	}
	if !has(conv.FilePath) || !has(filepath.Join(projects, "-a", "s1", "subagents", "x.jsonl")) {
		t.Error("what had moved is back")
	}
	if in, _ := Bin(); len(in) != 0 {
		t.Errorf("and the bin is empty: %+v", in)
	}
}

func TestRestoreNeverWritesOverAnything(t *testing.T) {
	conv, _ := binFixture(t)
	e, err := BinConversation(conv, time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(conv.FilePath, []byte("newer\n"), 0o600)
	if err := e.Restore(nil); err == nil || !strings.Contains(err.Error(), "there already") {
		t.Errorf("restore over another: %v", err)
	}
	if b, _ := os.ReadFile(conv.FilePath); string(b) != "newer\n" {
		t.Error("it wrote over it")
	}
	os.Remove(conv.FilePath)
	if err := e.Restore(nil); err != nil {
		t.Errorf("it stayed in the bin for later: %v", err)
	}
	if err := e.Restore(nil); err != ErrNotInBin {
		t.Errorf("twice: %v", err)
	}
}

func TestSweepKeepsToTheDaysAndToItsOwnFolders(t *testing.T) {
	conv, _ := binFixture(t)
	then := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	if _, err := BinConversation(conv, then, nil); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(BinDir(), "notes")
	os.MkdirAll(other, 0o700)
	day := 24 * time.Hour
	SweepBin(then.Add(30*day - time.Minute))
	if in, _ := Bin(); len(in) != 1 {
		t.Fatal("swept too early")
	}
	for setting, days := range map[string]int{`{"bin_days":60}`: 60, `{"bin_days":0}`: 30, `{"bin_days":"x"}`: 30, `{}`: 30} {
		os.WriteFile(state.SettingsPath, []byte(setting), 0o600)
		if got := BinKeep(); got != time.Duration(days)*day {
			t.Errorf("%s keeps %v", setting, got)
		}
	}
	os.WriteFile(state.SettingsPath, []byte(`{"bin_days":60}`), 0o600)
	SweepBin(then.Add(31 * day))
	if in, _ := Bin(); len(in) != 1 {
		t.Error("60 days means 60")
	}
	os.Remove(state.SettingsPath)
	SweepBin(then.Add(30 * day))
	if in, _ := Bin(); len(in) != 0 {
		t.Error("30 days on, it goes")
	}
	if !has(other) {
		t.Error("a folder ccs didn't make is never touched")
	}
}

func TestRunBin(t *testing.T) {
	conv, _ := binFixture(t)
	now := time.Now()
	run := func(stdin string, args ...string) (string, int) {
		var out bytes.Buffer
		code := RunBin(args, strings.NewReader(stdin), &out, &out, now, nil)
		return out.String(), code
	}
	if out, code := run(""); code != 0 || !strings.Contains(out, "empty") {
		t.Errorf("an empty bin: %d %q", code, out)
	}
	if _, err := BinConversation(conv, now, nil); err != nil {
		t.Fatal(err)
	}
	if out, _ := run(""); !strings.Contains(out, "s1  deleted") || !strings.Contains(out, "30 days left") || !strings.Contains(out, "fix login") {
		t.Errorf("listed as %q", out)
	}
	if out, code := run("", "restore", "nope"); code != 1 || !strings.Contains(out, "nothing in the bin") {
		t.Errorf("an unknown one: %d %q", code, out)
	}
	if out, code := run("", "restore", "fix login"); code != 0 || !has(conv.FilePath) {
		t.Errorf("by name: %d %q", code, out)
	}
	BinConversation(conv, now.Add(time.Second), nil)
	if out, code := run("n\n", "empty"); code != 1 || !strings.Contains(out, "can't be undone") {
		t.Errorf("empty asks: %d %q", code, out)
	}
	if out, code := run("y\n", "empty"); code != 0 || !strings.Contains(out, "Deleted 1") {
		t.Errorf("empty: %d %q", code, out)
	}
	if in, _ := Bin(); len(in) != 0 || has(conv.FilePath) {
		t.Error("gone for good")
	}
	if _, code := run("", "restore"); code != 2 {
		t.Error("restore needs a name")
	}
}
