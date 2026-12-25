package github

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// ccs prs says a PR's opener stopped only when it has: one still running
// that hasn't claimed it is "unclaimed", by name too after a /clear.
func TestPRsSayWhetherTheOpenerRuns(t *testing.T) {
	gardenState(t)
	old := runningNow
	t.Cleanup(func() { runningNow = old })

	out := prsOut(t, 0)
	if !strings.Contains(out, "[UNOWNED: docs-writer opened it and isn't running]") {
		t.Errorf("stopped:\n%s", out)
	}
	runningNow = func() map[string]string { return map[string]string{"a-new-id": "docs-writer"} }
	out = prsOut(t, 0)
	if !strings.Contains(out, "[UNCLAIMED: docs-writer opened it and is running]") || strings.Contains(out, "isn't running") {
		t.Errorf("running:\n%s", out)
	}
	if out = ansi.Strip(prsOut(t, 130)); !strings.Contains(out, "docs-writer, unclaimed") {
		t.Errorf("the table:\n%s", out)
	}
	if out = prsOut(t, 0, "--json"); !strings.Contains(out, `"opener_running": true`) || !strings.Contains(out, `"unowned": true`) {
		t.Errorf("json:\n%s", out)
	}
}

// Counting for a status line, which every session does all the time, looks
// for no running sessions.
func TestStatusLineLooksForNoOpeners(t *testing.T) {
	gardenState(t)
	old := runningNow
	t.Cleanup(func() { runningNow = old })
	runningNow = func() map[string]string { t.Error("looked"); return nil }
	prsOut(t, 0, "--statusline")
}

func TestOwnerWords(t *testing.T) {
	by := &PRActor{Name: "boss", Session: "o"}
	on := RunningIn(map[string]string{"o": "boss"})
	off := RunningIn(nil)
	for _, c := range []struct {
		r          PRRow
		live       Running
		short, why string
		session    bool
	}{
		{PRRow{Owners: []string{"alpha"}, OpenedBy: by}, off, "alpha", "alpha", true},
		{PRRow{OpenedBy: by}, on, "boss, unclaimed", "nobody yet: boss opened it and is running, but hasn't claimed it", true},
		{PRRow{OpenedBy: by}, off, "unowned, from boss", "nobody: boss opened it and isn't running", false},
		{PRRow{}, on, "unowned", "nobody: no running session claims it", false},
		{PRRow{OpenedBy: &PRActor{Name: "sky", Session: "session_1"}, Origin: OriginCloud, OpenerRunning: true}, off, "sky, unclaimed", "nobody yet: the session that started sky in the cloud is running, but hasn't claimed it", true},
	} {
		if s, w, on := c.r.Owner(c.live), c.r.OwnerWhy(c.live), c.r.SessionOn(c.live); s != c.short || w != c.why || on != c.session {
			t.Errorf("%+v: %q, %q, %v", c.r, s, w, on)
		}
	}
}
