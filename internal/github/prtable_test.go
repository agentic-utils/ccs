package github

import (
	"encoding/json"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/state"
)

// gardenState saves a made-up watcher state: one PR of each kind, and one a
// renamed repo holds under both addresses, each claimed by a session.
func gardenState(t *testing.T) {
	t.Helper()
	settings, among := state.SettingsPath, LiveAmong
	t.Cleanup(func() { state.SettingsPath, LiveAmong = settings, among })
	state.SettingsPath = filepath.Join(t.TempDir(), "settings.json")
	now := time.Now()
	zero := 0
	prs := map[string]*WatchedPR{}
	add := func(repo string, n int, p WatchedPR) {
		p.Repo, p.Number, p.State, p.Threads = "example/"+repo, n, "open", &zero
		p.URL = gardenURL + repo + "/pull/" + strconv.Itoa(n)
		if p.FullAt.IsZero() {
			p.FullAt = now
		}
		prs[p.URL] = &p
	}
	add("garden-api", 7, WatchedPR{Title: "ABC-123/fix(watering): refuse a second watering", Checks: "failing", Failing: []string{"unit tests on the slow runner", "integration tests"}})
	add("garden-web", 4, WatchedPR{Title: "feat: show which beds need water", Checks: "success", Review: "approved"})
	add("garden-web", 9, WatchedPR{Title: "[DRAFT] feat: try a trellis", Draft: true})
	add("garden-docs", 3, WatchedPR{Title: "docs: say when to prune", Checks: "success", Review: "required", OpenedBy: &PRActor{Name: "docs-writer"}, Origin: "local"})
	shed := WatchedPR{Title: "feat: a shed door", Checks: "success", Review: "approved", CreatedAt: "2026-03-01T10:00:00Z", UpdatedAt: "2026-03-02T10:00:00Z", FullAt: now.Add(-48 * time.Hour)}
	add("Garden.Shed", 5, shed)
	shed.FullAt = now
	add("garden-shed", 5, shed)
	if err := SavePRWatchState(PRWatchState{Version: PRWatchVersion, Author: "me", Updated: now, PRs: prs}); err != nil {
		t.Fatal(err)
	}
	alpha := PRClaim{Session: "s-alpha", Name: "alpha", PID: 11}
	beta := PRClaim{Session: "s-beta", Name: "beta", PID: 12}
	LiveAmong = func([]int) map[int]PRClaim { return map[int]PRClaim{11: alpha, 12: beta} }
	if err := WithClaims(func(c *ClaimsFile) bool {
		c.Claims[gardenURL+"Garden.Shed/pull/5"] = []PRClaim{alpha}
		c.Claims[gardenURL+"garden-shed/pull/5"] = []PRClaim{beta}
		return true
	}); err != nil {
		t.Fatal(err)
	}
}

func prsOut(t *testing.T, width int, args ...string) string {
	t.Helper()
	old := terminalWidth
	defer func() { terminalWidth = old }()
	terminalWidth = func(io.Writer) int { return width }
	var out, errs strings.Builder
	if code := RunPRs(append([]string{"--offline"}, args...), &out, &errs); code != 0 {
		t.Fatalf("exit %d: %s", code, errs.String())
	}
	return out.String()
}

func TestPRsInATerminalLineUp(t *testing.T) {
	gardenState(t)
	t.Setenv("NO_COLOR", "")
	out := prsOut(t, 130)
	lines := strings.Split(strings.TrimSuffix(ansi.Strip(out), "\n"), "\n")
	want := []string{
		"✗ garden-api#7   Refuse a second watering   2 checks failing  unowned",
		"✓ garden-shed#5  A shed door                ready to merge    beta, alpha",
		"✓ garden-web#4   Show which beds need water ready to merge    unowned",
		"◷ garden-docs#3  Say when to prune          review required   unowned, from docs-writer",
		"◇ garden-web#9   Try a trellis              draft             unowned",
	}
	if len(lines) != len(want) {
		t.Fatalf("one line a PR:\n%s", ansi.Strip(out))
	}
	status := strings.Index(lines[0], "2 checks")
	for i, l := range lines {
		if got, w := strings.Fields(l), strings.Fields(want[i]); strings.Join(got, " ") != strings.Join(w, " ") {
			t.Errorf("line %d = %q, want %q", i, l, want[i])
		}
		if l[status-2:status] != "  " || l[status] == ' ' {
			t.Errorf("line %d's status isn't in its column: %q", i, l)
		}
	}
	if !strings.Contains(out, "\033]8;;"+gardenURL+"garden-api/pull/7\033\\garden-api#7") {
		t.Errorf("the name links to the PR: %q", out)
	}
	t.Setenv("NO_COLOR", "1")
	if plain := prsOut(t, 130); strings.Contains(plain, "\033[") || ansi.Strip(plain) != ansi.Strip(out) {
		t.Errorf("NO_COLOR leaves out colour alone: %q", plain)
	}
}

func TestPRsFitAnyTerminal(t *testing.T) {
	gardenState(t)
	for width := 30; width <= 200; width += 5 {
		out := prsOut(t, width)
		for _, l := range strings.Split(out, "\n") {
			if w := ansi.StringWidth(l); w > width {
				t.Fatalf("%d columns in %d: %q", w, width, ansi.Strip(l))
			}
		}
	}
	narrow := ansi.Strip(prsOut(t, 60))
	if !strings.Contains(narrow, "✗ Refuse a second watering\n  garden-api#7 · 2 checks failing · unowned\n") {
		t.Errorf("two lines a PR when narrow:\n%s", narrow)
	}
}

// Anything but a terminal gets every word, and no escape codes.
func TestPRsPipedAreWhole(t *testing.T) {
	gardenState(t)
	out := prsOut(t, 0)
	for _, want := range []string{
		"✗ garden-api#7  checks failing: unit tests on the slow runner, integration tests  [UNOWNED]  ABC-123/fix(watering): refuse a second watering\n   " + gardenURL + "garden-api/pull/7\n",
		"· garden-web#9  draft  [UNOWNED]  [DRAFT] feat: try a trellis\n",
		"· garden-docs#3  review required  [UNOWNED: docs-writer opened it and isn't running]  docs: say when to prune\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "\033") {
		t.Errorf("no escape codes: %q", out)
	}
}

func TestPRsListARenamedReposPROnce(t *testing.T) {
	gardenState(t)
	for name, args := range map[string][]string{
		"all": nil, "the old address's owner": {"--claude-session-id", "s-alpha"}, "the new one's": {"--claude-session-id", "s-beta"},
	} {
		var rep PRsReport
		if err := json.Unmarshal([]byte(prsOut(t, 0, append(args, "--json")...)), &rep); err != nil {
			t.Fatal(err)
		}
		var shed []PRRow
		for _, r := range rep.PRs {
			if r.Number == 5 {
				shed = append(shed, r)
			}
		}
		if len(shed) != 1 || shed[0].PR != gardenURL+"garden-shed/pull/5" || len(shed[0].Owners) != 2 || len(shed[0].OwnersDetail) != 2 || shed[0].Unowned {
			t.Errorf("%s: once, at the address still read, with both owners: %+v", name, shed)
		}
	}
	if out := prsOut(t, 0); strings.Contains(out, "Garden.Shed") {
		t.Errorf("the text too:\n%s", out)
	}
	if got := prsOut(t, 0, "--statusline"); got != "PRs 3 ready · 1 need you · 4 unowned\n" {
		t.Errorf("--statusline is as it was: %q", got)
	}
}
