package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/state"
)

// An action or a review on its way to GitHub holds a restart into an update:
// the restart would lose its outcome, and the sessions that own the PR would
// never be told.
func TestUpdateWaitsForAPRAction(t *testing.T) {
	defer func(v string) { state.Version = v }(state.Version)
	state.Version = "0.24.1"
	held, installs := 0, 0
	stubHeldCount(t, &held)
	for name, start := range map[string]func(m *model){
		"action": func(m *model) { m.prActing = map[string]prRun{hubPR: {act: github.ActMerge}} },
		"review": func(m *model) { m.prPosting = hubPR },
	} {
		t.Run(name, func(t *testing.T) {
			installs = 0
			m := autoModel(t, &installs)
			start(&m)
			res, _ := m.Update(autoUpdateTickMsg{})
			if m = res.(model); m.updating || m.quitting {
				t.Fatal("away, but GitHub hasn't answered: the update waits")
			}
			// One installed meanwhile, automatically or by hand, waits too.
			for _, auto := range []bool{true, false} {
				n := m
				n.updateTo, n.autoInstalling, n.updating = "v0.25.0", auto, true
				res, cmd := n.Update(upgradeDoneMsg{path: "/bin/ccs"})
				n = res.(model)
				if later := n.restartReady == "/bin/ccs"; n.quitting || later != auto || !auto && cmd == nil {
					t.Fatalf("auto %v: installed, the restart waits and is tried again: quitting %v, ready %q", auto, n.quitting, n.restartReady)
				}
			}
			m.prActing, m.prPosting = nil, ""
			if why := m.updateBlocker(); why != "" {
				t.Errorf("answered: nothing holds it, got %q", why)
			}
		})
	}
}

// Quitting (or a restart asked for by hand) sees an action through: ccs
// exits only once its outcome is known and logged.
func TestQuittingWaitsForAPRAction(t *testing.T) {
	stubPRAct(t, "MERGED", nil)
	started, hold := make(chan struct{}), make(chan struct{})
	prActRun = func(github.PRAction, string, github.MergeMethod, string) github.PRActResult {
		close(started)
		<-hold
		return github.PRActResult{Err: errors.New("a made-up refusal")}
	}
	m, cmd := chord(openPop(hubModel(t)), "m")
	if cmd == nil || !acting(m, hubPR) {
		t.Fatal("the merge starts")
	}
	ended := make(chan struct{})
	go func() { cmd(); close(ended) }()
	<-started
	var out strings.Builder
	exited := make(chan struct{})
	go func() { finishPRActions(&out); close(exited) }()
	select {
	case <-exited:
		t.Fatal("ccs exits while gh is merging")
	case <-time.After(50 * time.Millisecond):
	}
	close(hold)
	<-exited
	<-ended
	if s := out.String(); !strings.Contains(s, "couldn't merge r#7: a made-up refusal") {
		t.Errorf("its outcome is said on the way out: %q", s)
	}
	finishPRActions(&out) // nothing running: returns at once
}
