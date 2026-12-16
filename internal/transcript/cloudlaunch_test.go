package transcript

import (
	"encoding/json"
	"testing"
)

// bashLines is a Bash call at ts and, when result isn't "", its result at rts.
func bashLines(id, ts, cmd, rts, result string) []string {
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	out := []string{`{"type":"assistant","timestamp":"` + ts + `","message":{"content":[{"type":"tool_use","id":"` + id + `","name":"Bash","input":{"command":` + q(cmd) + `}}]}}`}
	if result != "" {
		out = append(out, `{"type":"user","timestamp":"`+rts+`","message":{"content":[{"type":"tool_result","tool_use_id":"`+id+`","content":`+q(result)+`}]}}`)
	}
	return out
}

const (
	madeUpA = "https://claude.ai/code/session_01MadeUpAaaa1111"
	madeUpB = "https://claude.ai/code/session_01MadeUpBbbb2222"
	madeUpC = "https://claude.ai/code/session_01MadeUpCccc3333"
)

func TestCloudLaunchCommands(t *testing.T) {
	for cmd, want := range map[string]bool{
		`claude --cloud "fix the widget"`:                                        true,
		`script -q /tmp/x.log claude --cloud "$(cat brief.md)" --name made-up-1`: true,
		`/opt/made/up/claude --model opus --cloud=yes "x"`:                       true,
		`script -q /tmp/l.log zsh ~/bin/cloud-launch.sh example/widgets b.md`:    true,
		`claude -p "say hi"`:                     false,
		`grep -o https://claude.ai/code/x a.log`: false,
		`echo cloudy`:                            false,
	} {
		if got := IsCloudLaunchCmd(cmd); got != want {
			t.Errorf("IsCloudLaunchCmd(%q) = %v", cmd, got)
		}
	}
	for cmd, want := range map[string]string{
		`claude --cloud "x" --name made-up-1`:                                            "made-up-1",
		`script -q l.log zsh cloud-launch.sh example/widgets /tmp/briefs/fix-widgets.md`: "fix-widgets",
		`claude --cloud "x"`: "",
	} {
		if got := CloudLaunchName(cmd); got != want {
			t.Errorf("CloudLaunchName(%q) = %q, want %q", cmd, got, want)
		}
	}
}

func TestCloudLaunchesFromToolResults(t *testing.T) {
	var c Conversation
	parseAll(&c,
		// An address before any launch is only a link.
		bashLines("b0", "2026-10-01T09:00:00Z", "gh pr view 1", "2026-10-01T09:00:01Z", "made-up body, from "+madeUpC),
		// Launched in the background; its address read from the log later.
		bashLines("b1", "2026-10-01T10:00:00Z", `script -q /tmp/x/l.log zsh cloud-launch.sh example/widgets /tmp/x/fix-widgets.md </dev/null >/dev/null`, "2026-10-01T10:00:01Z", "Command running in background with ID: x1"),
		bashLines("b2", "2026-10-01T10:02:00Z", "cat /tmp/x/l.log", "2026-10-01T10:02:01Z", "View: "+madeUpA+"?from=cli"),
		// Its own output gives the second one's address.
		bashLines("b3", "2026-10-01T10:05:00Z", `claude --cloud "x" --name made-up-two`, "2026-10-01T10:05:30Z", "View: "+madeUpB+"?from=cli\nagain "+madeUpB),
		// The same address read again isn't a new launch.
		bashLines("b4", "2026-10-01T10:06:00Z", "cat /tmp/x/l.log", "2026-10-01T10:06:01Z", madeUpA),
	)
	if len(c.CloudLaunches) != 2 {
		t.Fatalf("launches: %+v", c.CloudLaunches)
	}
	if l := c.CloudLaunches[0]; l.ID != "session_01MadeUpAaaa1111" || l.Name != "fix-widgets" || l.At != "2026-10-01T10:00:00Z" {
		t.Errorf("first: %+v", l)
	}
	if l := c.CloudLaunches[1]; l.ID != "session_01MadeUpBbbb2222" || l.Name != "made-up-two" {
		t.Errorf("second: %+v", l)
	}
}

func TestCloudLaunchAddressPastTheWindowIsNotCredited(t *testing.T) {
	var c Conversation
	parseAll(&c,
		bashLines("b1", "2026-10-01T10:00:00Z", `claude --cloud "x" &`, "2026-10-01T10:00:01Z", "started"),
		// A link pasted into a result long after the launch.
		bashLines("b2", "2026-10-01T11:00:00Z", "cat notes.txt", "2026-10-01T11:00:01Z", madeUpC),
	)
	if len(c.CloudLaunches) != 0 {
		t.Errorf("credited %+v", c.CloudLaunches)
	}
	// One launch takes one address from a later result, not every one in it.
	var d Conversation
	parseAll(&d,
		bashLines("b1", "2026-10-01T10:00:00Z", `claude --cloud "x" &`, "2026-10-01T10:00:01Z", "started"),
		bashLines("b2", "2026-10-01T10:01:00Z", "ccs sessions", "2026-10-01T10:01:01Z", madeUpA+"\n"+madeUpB),
	)
	if len(d.CloudLaunches) != 1 || d.CloudLaunches[0].ID != "session_01MadeUpAaaa1111" {
		t.Errorf("launches: %+v", d.CloudLaunches)
	}
}
