package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
)

func TestChildrenIn(t *testing.T) {
	listing := "100 1 /bin/zsh\n200 100 claude -p --name reorg-0101-120000\n201 100 <defunct>\n300 200 node\n100 100 odd\n"
	if got := childrenIn(listing, 100); !slices.Equal(got, []int{200, 201}) {
		t.Errorf("only this pid's children, never itself: %v", got)
	}
}

// After an update's restart the old ccs's children are this process's, and
// nothing waits for them: reapInherited does, so one that has ended stops
// being a zombie (which kept a dead session looking live).
func TestReapInheritedEndsAZombie(t *testing.T) {
	cmd := exec.Command("true")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	deadline := time.Now().Add(5 * time.Second)
	for !state.Zombie(pid) && time.Now().Before(deadline) { // exited, not waited for: as after the exec
		time.Sleep(10 * time.Millisecond)
	}
	old := proc.PsTree
	proc.PsTree = func() (string, error) { return fmt.Sprintf("%d %d true\n", pid, os.Getpid()), nil }
	t.Cleanup(func() { proc.PsTree = old })
	reapInherited()
	for time.Now().Before(deadline) {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("pid %d still there (zombie %v)", pid, state.Zombie(pid))
}

// A planning call still running when ccs stops is killed (stopReorgRun),
// so it never runs on answering nobody.
func TestStopReorgRunKillsThePlanningCall(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\nexec sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	done := make(chan error, 1)
	go func() {
		_, err := reorgModel(context.Background(), "reorg-0101-120000", "made-up prompt")
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		reorgProc.Lock()
		running := reorgProc.p != nil
		reorgProc.Unlock()
		if running {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	stopReorgRun()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a killed run is an error")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the planning call outlived stopReorgRun")
	}
	reorgProc.Lock()
	defer reorgProc.Unlock()
	if reorgProc.p != nil {
		t.Error("no run registered once it ended")
	}
}
