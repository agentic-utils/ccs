package sessions

import (
	"strings"
	"testing"
	"time"
)

// Every notice ccs sends a session it is about to close puts settling its
// todos first, as a required step, before the handover or wrap-up: closed
// sessions used to leave finished items open, which then held their close.
func TestCloseNoticesSettleTodosFirst(t *testing.T) {
	p := HandoverParent{Name: "lead", File: SessionFile{Socket: "/tmp/lead.sock"}}
	notices := map[string]string{
		"close":             closeNoticeText(time.Minute, "r1", false),
		"close, held":       closeNoticeText(time.Minute, "r1", true),
		"handover":          handoverNoticeText(time.Minute, "r1", p, "lead", true),
		"handover, sibling": handoverNoticeText(time.Minute, "r1", p, "lead or a sibling better placed for it (other)", true),
		"switch":            switchNoticeText(time.Minute, "r1", "worker", Agent{Label: "Codex"}),
	}
	for what, n := range notices {
		step := strings.Index(n, "Step 1, required, before anything else")
		if step < 0 {
			t.Errorf("%s: no required first step: %s", what, n)
			continue
		}
		for _, want := range []string{"list_items", "list_done", "list_cancel"} {
			if i := strings.Index(n, want); i < step {
				t.Errorf("%s: %q missing or before step 1: %s", what, want, n)
			}
		}
		// Step 1 comes before any other step's instructions.
		for _, later := range []string{"Step 2", "Step 3", "commit", "SendMessage"} {
			if i := strings.Index(n, later); i >= 0 && i < step {
				t.Errorf("%s: %q comes before the todos step: %s", what, later, n)
			}
		}
		if s2 := strings.Index(n, "Step 2"); s2 < step {
			t.Errorf("%s: no step 2 after the todos step: %s", what, n)
		}
	}
	if h := notices["handover"]; !strings.Contains(h, "carry on to lead with send_message, then tick it") || !strings.Contains(h, "any todo you left open, with why") {
		t.Errorf("handover hands items to the parent and names what's left: %s", h)
	}
	if h := notices["handover, sibling"]; !strings.Contains(h, "a sibling better placed for it (other)") {
		t.Errorf("siblings are offered: %s", h)
	}
	if !strings.Contains(notices["close, held"], "keeps this session running") || strings.Contains(notices["close"], "keeps this session running") {
		t.Error("only a close that holds on open todos says so")
	}
	if !strings.Contains(notices["close"], "naming any todo you left open and why") {
		t.Errorf("the wrap-up names todos left open: %s", notices["close"])
	}
	if !strings.Contains(notices["switch"], "leave open only what the new session should carry on") {
		t.Errorf("switch keeps only work to carry on: %s", notices["switch"])
	}
}

// With no parent, the reaper's reason still opens the notice, and the
// todos step is the first step after it.
func TestGraceNoticeWithoutParentSettlesTodosFirst(t *testing.T) {
	why := "ccs watch is closing this session because it has sat idle."
	n := graceNoticeText(time.Minute, "r1", why, nil, "worker")
	if !strings.HasPrefix(n, why+" ") {
		t.Errorf("the reason opens it: %s", n)
	}
	step := strings.Index(n, "Step 1, required, before anything else")
	if step < 0 || strings.Index(n, "Step 2") < step || !strings.Contains(n, "no running parent to hand todo items to") || !strings.Contains(n, "keeps this session running") {
		t.Errorf("todos first, then the rest: %s", n)
	}
}

// Todos still open after a wrap-up turn are reported as not ticked, so it's
// clear they weren't left on purpose; with no turn nothing is claimed.
func TestOpenTodosErrorSaysTheyWerentTicked(t *testing.T) {
	items := []Item{{ID: 2, Text: "write the docs"}}
	e := &OpenTodosError{Name: "w", Items: items, How: "it went idle"}
	if got := e.Error(); !strings.Contains(got, "not closed: w still has 1 open todo(s) that it didn't tick, cancel, drop or hand over in its wrap-up turn (it went idle)") || !strings.Contains(got, "#2 write the docs") {
		t.Errorf("after a turn: %s", got)
	}
	e.How = ""
	if got := e.Error(); strings.Contains(got, "wrap-up turn") || !strings.Contains(got, "not closed: w still has 1 open todo(s): #2 write the docs") {
		t.Errorf("with no turn: %s", got)
	}
}
